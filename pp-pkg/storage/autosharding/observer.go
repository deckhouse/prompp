package autosharding

import (
	"context"
	"sync"
	"time"

	"github.com/go-kit/log"
	"github.com/go-kit/log/level"
	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
)

// observerModeObserveOnly identifies observation without head publication in metrics and logs.
const observerModeObserveOnly = "observe_only"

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
type Observer struct {
	core      *Core
	downscale *Core
	source    Source
	config    Config
	metrics   *observerMetrics
	cancel    context.CancelFunc
	done      chan struct{}
	stop      sync.Once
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
	go func() {
		defer cancel()
		o.run(ctx, ticker)
	}()

	return o
}

// Close cancels scheduled and in-progress sampling and joins the loop; repeated calls are safe.
func (o *Observer) Close() {
	o.stop.Do(o.cancel)
	<-o.done
}

// observe uses the short window for calibration and combines decisions without publishing either one.
func (o *Observer) observe(input *Input) (Decision, confirmationReset) {
	observed := observationResult{estimateProfile: o.config.estimate}
	if o.downscale != nil && input.Observation.Resource.Head().Shards == observeDownscaleSourceShards {
		observed.skipAction = Decrease
	}

	if observed.estimateProfile != nil {
		observed.estimateAt = o.source.Clock.Now()
	}

	decision := o.core.trialObserve(input, o.core.qualifyTiming, nil, &observed)
	if observed.estimateProfile != nil {
		o.metrics.recordEstimate(observed.estimatedShards)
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

// initCores adds a separate downscale kernel only when a two-to-one recommendation needs a longer window.
func (o *Observer) initCores(startedAt int64) error {
	policy := &o.config.Policy
	var err error
	o.core, err = newCore(policy, startedAt, confirmationObserveOnly)
	if err != nil {
		return err
	}

	if policy.MinShards >= observeDownscaleSourceShards || policy.MaxShards < observeDownscaleSourceShards ||
		policy.Window.MinDuration >= observeDownscaleWindowMinDur {
		return nil
	}

	wide := *policy
	wide.Window.MinDuration = observeDownscaleWindowMinDur
	wide.Window.MaxDuration = max(wide.Window.MaxDuration, observeDownscaleWindowMaxDur)
	o.downscale, err = newCore(&wide, startedAt, confirmationObserveOnly)

	return err
}

// observeDownscale gives the current short-window veto priority over any accumulated long-window evidence.
func (o *Observer) observeDownscale(input *Input, short Decision, observed *observationResult) Decision {
	wide := o.downscale
	if short.CurrentShards != observeDownscaleSourceShards {
		if wide.havePrevious {
			wide.havePrevious, wide.haveProfile = false, false
			wide.discardConfirmations(&observed.reset, short.Reason)
		}

		return short
	}

	wide.queryScope, wide.queryScopeStart = o.core.queryScope, o.core.queryScopeStart
	wide.lastReshard, wide.publicationKnown = o.core.lastReshard, o.core.publicationKnown
	status := observed.windowStatus
	if status != "" && status != reasonQualified {
		wide.resetAndHold(input, status, observed)

		return short
	}

	evidence := observationResult{skipAction: Increase, reset: observed.reset}
	timing := wide.qualifyTiming
	if status != reasonQualified {
		timing = func(input *Input) Reason {
			if reason := wide.qualifyTiming(input); reason != reasonQualified {
				return reason
			}

			return reasonShortWindow
		}
	}

	decision := wide.trialObserve(input, timing, nil, &evidence)
	if decision.Reason == reasonShortWindow {
		decision = wide.resetAndHold(input, reasonShortWindow, &evidence)
	}

	observed.reset, observed.incompleteQuery = evidence.reset, evidence.incompleteQuery

	return decision
}

// run serializes collection and decisions without a queue of overdue samples.
func (o *Observer) run(ctx context.Context, ticker clockwork.Ticker) {
	defer func() {
		if o.config.estimate != nil {
			o.metrics.estimated.Reset()
		}

		o.metrics.pinned.Reset()
		o.metrics.state.WithLabelValues(observerModeObserveOnly).Set(0)
		ticker.Stop()
		close(o.done)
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

	// The pin prevents publication, not recommendations from this read-only observer.
	pinnedShards := input.PinnedShards
	input.PinnedShards = 0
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
