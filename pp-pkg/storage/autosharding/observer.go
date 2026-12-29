package autosharding

import (
	"context"
	"runtime/debug"
	"time"

	"github.com/go-kit/log"
	"github.com/go-kit/log/level"
	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
)

// observerModeObserveOnly identifies observation without head publication in metrics and logs.
const observerModeObserveOnly = "observe_only"

// observerStateSamplerFailed identifies an observer that stopped permanently after a panic.
const observerStateSamplerFailed = "sampler_failed"

//
// Source
//

// Source binds fresh snapshots and scheduling to the owner's append clock domain.
// Read must honor cancellation; it must never publish a head or modify a shard target.
type Source struct {
	Clock  clockwork.Clock
	Now    func() int64
	Read   func(context.Context) Input
	Logger log.Logger
}

//
// Observer
//

// Observer owns one serial observe-only loop and joins it before its sources are released.
// Configuration is immutable for its lifetime; a blocked or disabled observer never reads its source.
// A sampling panic stops the observer permanently rather than resuming with partial policy state.
type Observer struct {
	core      *Core
	downscale *Core
	source    Source
	config    Config
	metrics   *observerMetrics
	cancel    context.CancelFunc
	done      chan struct{}
}

// NewObserver starts sampling only when the entire explicit configuration is valid.
// It copies cfg, which must not be nil, and does not retain the caller's pointer.
// Close cancels an in-progress read and waits for the loop; no publication API is held.
func NewObserver(ctx context.Context, cfg *Config, source Source, registerer prometheus.Registerer) *Observer {
	ctx, cancel := context.WithCancel(ctx)
	o := &Observer{
		source:  source,
		config:  *cfg,
		metrics: newObserverMetrics(registerer),
		cancel:  cancel,
		done:    make(chan struct{}),
	}

	if o.config.Observe && o.config.Err == nil {
		o.config.Err = NewConfig(&o.config.Policy, o.config.Interval).Err
	}

	if o.config.Err != nil {
		o.metrics.state.WithLabelValues("blocked_config").Set(1)
		cancel()
		close(o.done)

		return o
	}

	if !o.config.Observe {
		o.metrics.state.WithLabelValues("disabled").Set(1)
		cancel()
		close(o.done)

		return o
	}

	if err := o.initCores(source.Now()); err != nil {
		o.metrics.state.WithLabelValues("blocked_config").Set(1)
		cancel()
		close(o.done)

		return o
	}

	o.metrics.state.WithLabelValues(observerModeObserveOnly).Set(1)
	ticker := source.Clock.NewTicker(o.config.Interval)
	go o.run(ctx, ticker)

	return o
}

// Close cancels scheduled and in-progress sampling and joins the loop; repeated calls are safe.
func (o *Observer) Close() {
	o.cancel()
	<-o.done
}

// observe uses the short window for calibration and combines decisions without publishing either one.
func (o *Observer) observe(input *Input) (Decision, confirmationReset) {
	observed := observationResult{estimateProfile: o.config.estimate}
	if o.downscale != nil && o.core.policy.hasDownscaleNeighbor(input.Observation.Resource.Head().Shards) {
		observed.skipAction = Decrease
	}

	if observed.estimateProfile != nil {
		observed.estimateAt = o.source.Clock.Now()
	}

	decision := o.core.observe(input, &observed)
	if observed.estimateProfile != nil {
		o.metrics.recordEstimate(observed.estimatedShards, observed.estimateAt)
	}

	if o.downscale != nil {
		decision = o.observeDownscale(input, decision, &observed)
	}

	if observed.incompleteQuery.cause != "" {
		issue := observed.incompleteQuery
		o.metrics.queryIncomplete.WithLabelValues(issue.kind.String(), string(issue.cause)).Inc()
	}

	return decision, observed.reset
}

// initCores adds a separate kernel when a neighboring downscale needs a longer window.
func (o *Observer) initCores(startedAt int64) error {
	policy := &o.config.Policy
	var err error
	o.core, err = New(policy, startedAt)
	if err != nil {
		return err
	}

	if policy.MinShards == policy.MaxShards || policy.Window.MinDuration >= observeDownscaleWindowMinDur {
		return nil
	}

	wide := *policy
	wide.Window.MinDuration = observeDownscaleWindowMinDur
	wide.Window.MaxDuration = max(wide.Window.MaxDuration, observeDownscaleWindowMaxDur)
	o.downscale, err = New(&wide, startedAt)

	return err
}

// observeDownscale gives the current short-window veto priority over any accumulated long-window evidence.
func (o *Observer) observeDownscale(input *Input, short Decision, observed *observationResult) Decision {
	wide := o.downscale
	if !wide.policy.hasDownscaleNeighbor(short.CurrentShards) {
		if wide.havePrevious {
			wide.havePrevious, wide.haveProfile = false, false
			wide.discardConfirmations(&observed.reset, short.Reason)
		}

		return short
	}

	wide.queryScope, wide.queryScopeStart = o.core.queryScope, o.core.queryScopeStart
	status := observed.windowStatus
	if status != "" && status != reasonQualified {
		wide.resetAndHold(input, status, observed)

		return short
	}

	evidence := observationResult{
		skipAction: Increase, reset: observed.reset, shortWindowPending: status != reasonQualified,
	}
	decision := wide.observe(input, &evidence)
	if decision.Reason == reasonShortWindow {
		decision = wide.resetAndHold(input, reasonShortWindow, &evidence)
	}

	observed.reset, observed.incompleteQuery = evidence.reset, evidence.incompleteQuery

	return decision
}

// run serializes collection and decisions without a queue of overdue samples.
func (o *Observer) run(ctx context.Context, ticker clockwork.Ticker) {
	defer close(o.done)

	defer func() {
		failure := recover()
		o.cancel()
		ticker.Stop()

		if o.config.estimate != nil {
			o.metrics.estimated.Reset()
		}

		o.metrics.pinned.Reset()
		o.metrics.state.WithLabelValues(observerModeObserveOnly).Set(0)
		if failure != nil {
			o.metrics.clearDecision()
			o.metrics.state.WithLabelValues(observerStateSamplerFailed).Set(1)
			_ = level.Error(o.source.Logger).Log(
				"msg", "Auto-sharding sampler stopped after panic",
				"panic", failure,
				"stack", string(debug.Stack()),
			)
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.Chan():
			if ctx.Err() != nil {
				return
			}

			o.sample(ctx)
		}
	}
}

// sample limits admission waiting and records a proposal without applying it.
func (o *Observer) sample(ctx context.Context) {
	started := o.source.Now()
	probeCtx, cancel := context.WithTimeout(ctx, o.config.Policy.Window.MaxStaleness)
	input := o.source.Read(probeCtx)
	cancel()
	if ctx.Err() != nil {
		return
	}

	// The pin is reported but does not stop read-only recommendations.
	pinnedShards := input.PinnedShards
	decision, reset := o.observe(&input)
	o.metrics.pinned.WithLabelValues().Set(float64(pinnedShards))
	o.metrics.recordConfirmationReset(reset)
	o.metrics.record(decision, time.Duration(o.source.Now()-started))
	if decision.CandidateShards != 0 {
		o.metrics.recordProposal(decision.CandidateShards, o.source.Clock.Now())
	}

	_ = level.Debug(o.source.Logger).Log(
		"msg", "Auto-sharding observation",
		"mode", observerModeObserveOnly,
		"source_shards", decision.CurrentShards,
		"pinned_shards", pinnedShards,
		"candidate_shards", decision.CandidateShards,
		"epoch", input.Observation.Epoch,
		"profile", input.Observation.Profile,
		"action", decision.Action,
		"reason", decision.Reason,
		"queries_observed", decision.QueriesObserved,
	)
}
