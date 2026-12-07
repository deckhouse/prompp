package autosharding

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jonboulle/clockwork"

	"github.com/prometheus/prometheus/pp/go/storage/head/keeper"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
)

const (
	// reasonTrialSchedule means there is not enough time before the next ordinary rotation.
	reasonTrialSchedule Reason = "trial_schedule"
	// reasonTrialDeadline means the trial ran out of time without proving its value.
	reasonTrialDeadline Reason = "trial_deadline"
	// reasonTrialExploration means the run exhausted its finite automatic probe budget.
	reasonTrialExploration Reason = "trial_exploration_budget"
	// reasonTrialAdmission means the owner refused to publish a probe.
	reasonTrialAdmission Reason = "trial_admission"
	// reasonTrialReturn means a requested safety return could not be completed.
	reasonTrialReturn Reason = "trial_return_failed"
	// reasonTrialReturnUnsafe means evidence cannot establish safe appends on the previous shard count.
	reasonTrialReturnUnsafe Reason = "trial_previous_shards_unsafe"
	// reasonTrialCompletion means a publication succeeded but cleanup or acknowledgement failed.
	reasonTrialCompletion Reason = "trial_completion_failed"
	// reasonTrialAcceptedPending means an operation has been submitted but has no receipt yet.
	reasonTrialAcceptedPending Reason = "trial_submitted"
	// reasonTrialScope means the current observation does not match the registered trial scope.
	reasonTrialScope Reason = "outside_trial_scope"
)

// TrialPhase identifies the current phase of an experimental run.
type TrialPhase uint8

const (
	// TrialObserve collects baseline evidence without holding a reservation.
	TrialObserve TrialPhase = iota
	// TrialPending waits for the probe's publication receipt.
	TrialPending
	// TrialWarmup monitors safety while waiting for the new head to be ready.
	TrialWarmup
	// TrialEvaluate compares a post-warmup interval with the frozen baseline.
	TrialEvaluate
	// TrialReturning waits for the one allowed compensating publication.
	TrialReturning
	// TrialDegraded prevents further automatic transitions until the run is restarted.
	TrialDegraded
)

// RunTrialController runs one explicit experimental controller until ctx is canceled or the owner stops.
// It drains an accepted request and drops any unused return reservation before returning.
func RunTrialController(ctx context.Context, policy *TrialPolicy, source *TrialSource) error {
	if policy == nil || !source.configured() {
		return fmt.Errorf("%w: missing trial policy or source", ErrPolicy)
	}
	if err := policy.validate(); err != nil {
		return err
	}

	startedAt := source.Now()
	core, err := New(&policy.Evaluation.Core, startedAt)
	if err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := source.Rotations.ConfigureReshardInterval(policy.Evaluation.Core.MinReshardInterval); err != nil {
		return fmt.Errorf("configure trial rotation interval: %w", err)
	}

	c := trialController{
		policy: *policy, source: *source, core: core, evaluator: Evaluator{policy: policy.Evaluation},
	}

	return c.run(ctx)
}

//
// TrialPolicy
//

// TrialPolicy gives an experimental run explicit timing, exploration, and evaluation bounds.
// MaxProbes bounds queued probes, excluding refusals that did not publish because keeper had no slots.
type TrialPolicy struct {
	Evaluation     EvaluationPolicy
	Warmup         WarmupPolicy
	SampleInterval time.Duration
	PublishTimeout time.Duration
	TrialTimeout   time.Duration
	ReturnTimeout  time.Duration
	Cooldown       time.Duration
	MaxProbes      uint32
}

// validate checks the component policies and the limits of the experimental run.
func (p *TrialPolicy) validate() error {
	if err := p.Evaluation.validate(); err != nil {
		return err
	}
	if err := p.Warmup.validate(); err != nil {
		return err
	}

	return p.validateLimits()
}

// validateLimits checks the exploration budget and leaves time for evaluation after warmup.
func (p *TrialPolicy) validateLimits() error {
	minAge := max(p.Warmup.MinAge, p.Evaluation.MinHeadAge)
	window := p.Evaluation.Core.Window
	if p.SampleInterval <= 0 || p.SampleInterval > window.MaxDuration ||
		p.PublishTimeout <= 0 || p.ReturnTimeout <= 0 || p.Cooldown <= 0 || p.MaxProbes == 0 ||
		p.TrialTimeout <= minAge || p.TrialTimeout-minAge <= window.MinDuration {
		return fmt.Errorf("%w: trial timing or exploration budget", ErrPolicy)
	}

	return nil
}

//
// TrialRotations
//

// TrialRotations is the storage owner's publication and return contract.
// Each accepted submission must complete exactly once, even after cancellation.
// ConfigureReshardInterval binds an explicit positive interval before the first probe.
type TrialRotations interface {
	// ConfigureReshardInterval binds one explicit positive interval to this rotation owner.
	// Repeating the same interval is safe; replacing it requires a new owner.
	ConfigureReshardInterval(time.Duration) error

	// PolicyEpoch is the current configuration revision to bind into a [services.RotationRequest].
	PolicyEpoch() uint64

	// ReleaseReturn accepts the trial as-is and releases its unused return reserve.
	// A stale or foreign reservation has no effect.
	ReleaseReturn(*services.ReturnReservation)

	// ReshardStatus returns the current publication count and remaining minimum interval.
	ReshardStatus() services.ReshardStatus

	// SubmitLateReturn enqueues one compensation for the given committed shard-count publication.
	// It admits only the directed return budget and does not reserve resources for a second operation.
	SubmitLateReturn(
		context.Context,
		*services.RotationRequest,
		*services.RotationBudget,
		uint64,
	) (<-chan *services.RotationResult, error)

	// Submit enqueues an experimental probe with an explicit peak resource budget.
	// The owner must have a configured minimum interval.
	// It copies request and budget before returning and retains neither pointer.
	// Each accepted request sends one non-nil result, then closes its channel.
	// The owner does not mutate the result after sending it.
	Submit(
		context.Context,
		*services.RotationRequest,
		*services.RotationBudget,
	) (<-chan *services.RotationResult, error)

	// SubmitReturn enqueues the one compensating transition for a live trial.
	// An expired reservation is stale and releases its unused slot without enqueueing a return.
	// Cancellation before publication does not permit a second return attempt.
	SubmitReturn(context.Context, *services.ReturnReservation) (<-chan *services.RotationResult, error)
}

//
// TrialSample
//

// TrialSample contains one coherent observation and coverage for its head generation.
// Coverage with no active targets cannot qualify a warmup.
type TrialSample struct {
	Input    Input
	Coverage TargetCoverage
}

//
// TrialReport
//

// TrialReport records controller phase and the last known actual head, not the desired target.
// Evaluation is meaningful for reports emitted after receiving post-publication samples.
type TrialReport struct {
	Phase      TrialPhase
	Actual     services.RotationHead
	Reshard    services.ReshardStatus
	Reason     Reason
	Evaluation Evaluation
	Err        error
}

//
// TrialSource
//

// TrialSource supplies an experimental workload, budget and real timer schedule to one serial run.
// Now and Read use the append observer's monotonic nanosecond clock; Clock is the rotation owner's wall clock.
// Budget must synchronously measure peak increments for the exact source/candidate pair.
// Its Probe increment describes that direction even when the transition is a late return.
// Report runs synchronously; copy its argument to retain it after the call.
type TrialSource struct {
	Clock     clockwork.Clock
	Now       func() int64
	Read      func(context.Context) TrialSample
	NextTimer func() time.Time
	Rotations TrialRotations
	Budget    func(from, target uint16) (services.RotationBudget, error)
	Report    func(*TrialReport)
	// InScope limits proposals and benefit evaluation without suppressing safety returns.
	InScope func(*TrialSample) bool
}

// configured reports whether the source supplies all dependencies for a trial run.
func (s *TrialSource) configured() bool {
	return s != nil && s.Clock != nil && s.Now != nil && s.Read != nil &&
		s.NextTimer != nil && s.Rotations != nil && s.Budget != nil && s.Report != nil
}

//
// activeTrial
//

// activeTrial retains only copied evidence and the owner's opaque return reservation.
type activeTrial struct {
	trial                 Trial
	first                 Observation
	actual                services.RotationHead
	request               services.RotationRequest
	token                 *services.ReturnReservation
	evaluateBefore        time.Time
	publication           uint64
	checkReturningQueries bool
	haveFirst             bool
}

//
// trialController
//

// trialController owns pending receipts and trial evidence; no other goroutine mutates it.
type trialController struct {
	policy    TrialPolicy
	source    TrialSource
	core      *Core
	evaluator Evaluator
	trial     *activeTrial
	watchdog  *queryWatchdog
	pending   <-chan *services.RotationResult
	actual    services.RotationHead
	reported  TrialReport
	rejected  [2]Rejection
	readyAt   int64
	probes    uint32
	phase     TrialPhase
}

// trialSampleTiming records when the read started and the reshard interval remaining before it.
// The remaining interval is sampled only while the watchdog is waiting to confirm a breach.
type trialSampleTiming struct {
	startedAt        int64
	reshardRemaining time.Duration
}

// admitProposal checks trial-specific limits before asking the rotation owner to act.
func (c *trialController) admitProposal(ctx context.Context, input *Input, before *Observation, decision *Decision) {
	if c.probes >= c.policy.MaxProbes {
		c.report(reasonTrialExploration, Evaluation{}, nil)

		return
	}

	point := &input.Observation
	if !c.baselineReady(before, point) {
		c.report(reasonTrialWarmup, Evaluation{}, nil)

		return
	}

	c.submitProbe(ctx, input, before, decision)
}

// baselineReady avoids starting a trial against a head that could not qualify for comparison.
func (c *trialController) baselineReady(before, after *Observation) bool {
	return before.Resource.Age() >= c.policy.Evaluation.MinHeadAge &&
		after.Resource.Age() >= c.policy.Evaluation.MinHeadAge &&
		before.Resource.Head().Series >= c.policy.Evaluation.MinHeadSeries &&
		after.Resource.Head().Series >= c.policy.Evaluation.MinHeadSeries
}

// complete keeps the actual head and starts fresh observation after cooling down.
func (c *trialController) complete(now int64, evaluation Evaluation) {
	c.retainQueryWatchdog(now)
	c.releaseTrial()
	c.phase = TrialObserve
	c.readyAt = afterDuration(now, c.policy.Cooldown)
	c.core.havePrevious = false
	c.core.resetConfirmations()
	c.report(evaluation.Reason, evaluation, nil)
}

// degrade releases the lease and prevents further automatic publications.
func (c *trialController) degrade(reason Reason, err error) {
	c.releaseTrial()
	c.phase = TrialDegraded
	c.report(reason, Evaluation{}, err)
}

// evaluate looks for proven harm during warmup, but only compares benefit after warmup.
//
//revive:disable-next-line:function-length // this is a complex algorithm.
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
//revive:disable-next-line:cognitive-complexity // this is a complex algorithm.
func (c *trialController) evaluate(ctx context.Context, sample *TrialSample) {
	point, trial := &sample.Input.Observation, c.trial
	if qualifyHeadroom(&point.Resource, &c.policy.Evaluation.Core) == reasonResource {
		c.submitReturn(ctx, evaluationForSafety(reasonResource))

		return
	}

	head := point.Resource.Head()
	load := head.Append.Load()
	if load.HeadEpoch == 0 || load.HeadID != head.ID || load.Generation != head.Generation {
		return
	}

	if !trial.haveFirst {
		trial.first, trial.trial.Candidate.Before, trial.haveFirst = *point, *point, true

		return
	}

	interval := &trial.trial.Candidate
	if point.Resource.ObservedAt() <= interval.Before.Resource.ObservedAt() {
		return
	}

	interval.After, interval.Now = *point, sample.Input.Now
	evaluation := c.evaluator.Evaluate(&trial.trial)
	inScope := c.source.InScope == nil || c.source.InScope(sample)
	if inScope && evaluation.QueriesObserved && (!c.policy.Evaluation.Core.AllowSparseQueries ||
		evaluation.Outcome == EvaluationAccepted) {
		trial.checkReturningQueries = false
	}

	if evaluation.Outcome == EvaluationRejected &&
		(trialSafetyFailure(evaluation.Reason) || inScope && c.phase == TrialEvaluate) {
		c.submitReturn(ctx, evaluation)

		return
	}

	if !inScope {
		c.complete(sample.Input.Now, Evaluation{Reason: reasonTrialScope})

		return
	}

	maxWindow := int64(c.policy.Evaluation.Core.Window.MaxDuration)
	if c.phase == TrialWarmup {
		if point.Resource.Age() >= c.evaluator.policy.MinHeadAge &&
			point.Resource.Head().Series >= c.evaluator.policy.MinHeadSeries &&
			warmupReady(&c.policy.Warmup, &trial.first, point, sample.Coverage) {
			c.phase = TrialEvaluate
			interval.Before = *point
			c.report(reasonTrialWarmup, Evaluation{}, nil)
		} else if sample.Input.Now-interval.Before.Resource.ObservedAt() >= maxWindow {
			interval.Before = *point
		}

		return
	}

	if evaluation.Outcome == EvaluationAccepted {
		c.complete(sample.Input.Now, evaluation)

		return
	}

	switch evaluation.Reason {
	case reasonExposure, reasonQueryExposure, reasonQueryIdle, reasonQueryIncomplete, reasonQueryTiming:
		if sample.Input.Now-interval.Before.Resource.ObservedAt() >= maxWindow {
			interval.Before = *point
		}
	case reasonTrialWarmup:
		interval.Before = *point
	default:
		c.complete(sample.Input.Now, evaluation)
	}
}

// finishLateReturn keeps the owner-reported actual count on failure and never makes another attempt.
func (c *trialController) finishLateReturn(result *services.RotationResult) {
	if !result.Applied || result.Err != nil {
		c.degrade(lateReturnFailureReason(result.Err), result.Err)

		return
	}

	w := c.watchdog
	c.watchdog = nil
	c.recordReturn(Rejection{
		From: w.previousShards, Target: w.shards, Epoch: w.epoch,
		Profile: w.baselineProfile, CPU: w.baselineAfter.Process().Budget,
	})
}

// finishReturn feeds the unsuccessful target back to the proposal kernel only after compensation applies.
func (c *trialController) finishReturn(result *services.RotationResult) {
	if !result.Applied || result.Err != nil {
		if !result.Applied && errors.Is(result.Err, services.ErrStaleRotation) &&
			c.source.Rotations.PolicyEpoch() != c.trial.request.PolicyEpoch {
			c.complete(c.source.Now(), Evaluation{Reason: reasonPolicy})

			return
		}

		c.degrade(reasonTrialReturn, result.Err)

		return
	}

	request := &c.trial.request
	before := &c.trial.trial.Baseline.After
	c.recordReturn(Rejection{
		From: request.Source.Shards, Target: request.Target, Epoch: before.Epoch,
		Profile: before.Profile, CPU: before.Resource.Process().Budget,
	})
}

// handleReceipt records actual unequal-S publication before acting on its cleanup status.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
//revive:disable-next-line:function-length // this is a complex algorithm.
func (c *trialController) handleReceipt(result *services.RotationResult) error {
	c.pending = nil
	if result == nil {
		c.degrade(reasonTrialCompletion, errors.New("missing rotation receipt"))

		return nil
	}

	c.actual = result.Actual
	if errors.Is(result.Err, services.ErrRotationStopped) && !result.Applied {
		if c.phase == TrialReturning && c.watchdog != nil {
			c.finishLateReturn(result)
		}

		return result.Err
	}

	if c.phase == TrialReturning {
		if c.watchdog != nil {
			c.finishLateReturn(result)
		} else {
			c.finishReturn(result)
		}

		return nil
	}

	// A full keeper prevents a probe from starting; a published head always consumes the budget.
	if result.Applied || !errors.Is(result.Err, keeper.ErrorNoSlots) {
		c.probes++
	}

	if !result.Applied {
		if errors.Is(result.Err, services.ErrRotationDegraded) {
			c.degrade(reasonTrialCompletion, result.Err)
		} else {
			c.releaseTrial()
			c.phase = TrialObserve
			c.report(probeFailureReason(result.Err), Evaluation{}, result.Err)
		}

		return nil
	}

	c.watchdog = nil
	c.trial.token, c.trial.actual = result.Return, result.Actual
	switch {
	case result.Err != nil:
		c.degrade(reasonTrialCompletion, result.Err)
	case result.Return == nil:
		// Reload/pin may supersede the trial after the swap but before this receipt.
		c.complete(c.source.Now(), Evaluation{Reason: reasonPolicy})
	default:
		c.trial.publication = c.source.Rotations.ReshardStatus().Publications
		c.phase = TrialWarmup
		c.report(reasonTrialWarmup, Evaluation{}, nil)
	}

	return nil
}

// observe consumes a qualified proposal window and admits a probe only when the whole trial fits the schedule.
func (c *trialController) observe(ctx context.Context, sample *TrialSample, timing trialSampleTiming) {
	input := &sample.Input
	c.recordActual(input)
	if c.watchdog != nil && !c.observeLateQueries(ctx, input, timing) {
		c.core.havePrevious = false
		c.core.resetConfirmations()

		return
	}

	point := &input.Observation
	if c.source.InScope != nil && point.Resource.Err() == nil && !c.source.InScope(sample) {
		c.core.havePrevious, c.core.haveProfile = false, false
		c.core.resetConfirmations()
		c.report(reasonTrialScope, Evaluation{}, nil)

		return
	}

	input.PublicationKnown = false
	input.ReadyAt = max(input.ReadyAt, c.readyAt)
	input.Rejected = c.rejected
	decision := c.core.trialObserve(input, c.qualifyTiming, func(before *Observation, proposal *Decision) {
		c.admitProposal(ctx, input, before, proposal)
	}, nil)
	if decision.Action == Hold {
		c.report(decision.Reason, Evaluation{}, nil)
	}
}

// observeLateQueries permits a fresh proposal only when append-driven policy allows the missing exposure.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (c *trialController) observeLateQueries(ctx context.Context, input *Input, timing trialSampleTiming) bool {
	w, status := c.watchdog, c.source.Rotations.ReshardStatus()
	if reason := c.watchdogContinuity(w, input, status.Publications); reason != reasonQualified {
		if reason != reasonPending && reason != reasonTelemetry {
			c.watchdog = nil
		}
		c.report(reason, Evaluation{}, nil)

		return false
	}

	point, policy := &input.Observation, &c.policy.Evaluation.Core
	if w.intervalBreach != "" && timing.reshardRemaining <= 0 && status.Remaining <= 0 &&
		point.QueryStartedAt >= timing.startedAt {
		if !freshQueryBoundary(point, input.Now, policy) {
			c.report(reasonQueryTiming, evaluationForSafety(w.intervalBreach), nil)

			return false
		}

		// A fresh confirmation window must not count activity before the interval elapsed.
		w.observeClasses(&point.Queries)
		w.setBoundary(point, c.actual)
		w.appendHead, w.intervalBreach = services.RotationHead{}, ""
		w.trackAppend(point, c.actual, policy)
		c.report(reasonQueryExposure, Evaluation{Reason: reasonQueryExposure}, nil)

		return false
	}

	w.trackAppend(point, c.actual, policy)
	reason := w.observe(point, c.actual, input.Now, &c.policy.Evaluation)
	c.consumeLateQueryReason(ctx, input, status, reason)

	return policy.AllowSparseQueries && w.breach == "" &&
		(reason == reasonQualified || reason == reasonQueryIdle || reason == reasonQueryExposure)
}

// consumeLateQueryReason either resolves the watchdog or gates a proven breach before submission.
func (c *trialController) consumeLateQueryReason(
	ctx context.Context, input *Input, status services.ReshardStatus, reason Reason,
) {
	w := c.watchdog
	switch reason {
	case reasonQualified:
		c.watchdog = nil
		c.report(reason, Evaluation{Reason: reason, QueriesObserved: true}, nil)
	case reasonQueryBudget, reasonTrialQueries, reasonTrialQueryRegression:
		w.breach = reason
		evaluation := evaluationForSafety(reason)
		if status.Remaining > 0 || w.intervalBreach != "" {
			w.intervalBreach = reason
			c.report(reasonInterval, evaluation, nil)

			return
		}

		if hold := c.lateReturnSafety(input); hold != reasonQualified {
			c.report(hold, evaluation, nil)

			return
		}

		c.submitLateReturn(ctx, input, evaluation)
	default:
		if w.intervalBreach != "" {
			c.report(reasonInterval, evaluationForSafety(w.intervalBreach), nil)

			return
		}

		if w.breach != "" && c.policy.Evaluation.Core.AllowSparseQueries {
			c.report(w.breach, evaluationForSafety(w.breach), nil)

			return
		}

		c.report(reason, Evaluation{Reason: reason}, nil)
	}
}

// lateReturnSafety needs fresh input evidence, not a comparable query baseline or renewed append pressure.
func (c *trialController) lateReturnSafety(input *Input) Reason {
	w, point := c.watchdog, &input.Observation
	policy := &c.policy.Evaluation
	baselineAt := w.baselineAfter.ObservedAt()
	if input.Now < baselineAt {
		return reasonClock
	}

	if input.Now-baselineAt > int64(policy.MaxBaselineAge) {
		return reasonTrialStale
	}

	allowed := w.previousShards >= policy.Core.MinShards && w.previousShards <= policy.Core.MaxShards
	sameProfile := point.Profile != 0 && point.Profile == w.baselineProfile
	contemporaneous := w.appendHead == c.actual && w.appendBefore.ObservedAt() >= baselineAt &&
		queryNearResource(point, &policy.Core)
	if !allowed || !sameProfile || !contemporaneous {
		return reasonTrialReturnUnsafe
	}

	return c.lateReturnAppendSafety(input)
}

// lateReturnAppendSafety compares the previous count with a bounded append-only window ending now.
func (c *trialController) lateReturnAppendSafety(input *Input) Reason {
	w, current := c.watchdog, &input.Observation.Resource
	policy := &c.policy.Evaluation.Core
	candidate, reason := newAppendWindow(&w.appendBefore, current, input.Now, policy)
	if reason != reasonQualified {
		return reasonTrialReturnUnsafe
	}

	previous, reason := newAppendWindow(&w.baselineBefore, &w.baselineAfter, w.baselineNow, policy)
	safe := previous.latency.Upper <= float64(policy.AppendSafetyP95) && evaluationServed(&previous)
	if reason != reasonQualified || !safe {
		return reasonTrialReturnUnsafe
	}

	if reason := c.evaluator.headsComparable(
		&w.baselineBefore,
		&w.baselineAfter,
		&w.appendBefore,
		current,
	); reason != reasonQualified {
		return reasonTrialReturnUnsafe
	}

	if !appendShapesComparable(&previous.profile, &candidate.profile) {
		return reasonTrialReturnUnsafe
	}

	if c.evaluator.appendRatesComparable(&previous, &candidate) != reasonQualified {
		return reasonTrialReturnUnsafe
	}

	return reasonQualified
}

// recordActual incorporates a stable snapshot without inferring publication timing.
func (c *trialController) recordActual(input *Input) {
	if input.Observation.Resource.Err() != nil || input.RotationPending {
		return
	}

	c.actual = trialHead(&input.Observation)
}

// recordReturn backs off the failed count only after a successful compensating receipt.
func (c *trialController) recordReturn(rejection Rejection) {
	rejection.At = c.source.Now()
	c.rejected[1], c.rejected[0] = c.rejected[0], rejection
	c.complete(rejection.At, Evaluation{Outcome: EvaluationRejected, Reason: reasonBackoff})
}

// qualifyTiming checks the owner's interval before evaluating the controller's cooldown.
func (c *trialController) qualifyTiming(input *Input) Reason {
	if c.source.Rotations.ReshardStatus().Remaining > 0 {
		return reasonInterval
	}

	return qualifyCooldown(input)
}

// releaseTrial releases any unconsumed reservation; stopped or superseded tokens are harmless.
func (c *trialController) releaseTrial() {
	if c.trial != nil && c.trial.token != nil {
		c.source.Rotations.ReleaseReturn(c.trial.token)
	}
	c.trial = nil
}

// report emits one observation or transition with the current actual head.
func (c *trialController) report(reason Reason, evaluation Evaluation, err error) {
	c.reported = TrialReport{
		Phase: c.phase, Actual: c.actual, Reshard: c.source.Rotations.ReshardStatus(),
		Reason: reason, Evaluation: evaluation, Err: err,
	}
	c.source.Report(&c.reported)
}

// run owns sampling and acknowledgements, joining any accepted action before releasing the source.
func (c *trialController) run(ctx context.Context) error {
	ticker := c.source.Clock.NewTicker(c.policy.SampleInterval)
	defer ticker.Stop()
	defer c.shutdown()

	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case result := <-c.pending:
			if err := c.handleReceipt(result); err != nil {
				return err
			}
		case <-ticker.Chan():
			c.sample(ctx)
		}
	}

	return ctx.Err()
}

// retainQueryWatchdog follows an unresolved query budget without retaining a lease.
func (c *trialController) retainQueryWatchdog(now int64) {
	trial := c.trial
	if trial == nil || trial.token == nil || !trial.checkReturningQueries || c.phase == TrialReturning {
		return
	}

	baseline := &trial.trial.Baseline
	w := &queryWatchdog{
		baselineBefore: baseline.Before.Resource, baselineAfter: baseline.After.Resource, baselineNow: baseline.Now,
		baselineProfile: baseline.After.Profile, epoch: trial.request.PolicyEpoch,
		publication: trial.publication, previousShards: trial.request.Source.Shards, shards: trial.actual.Shards,
		before: baseline.After.Queries,
	}
	if c.policy.Evaluation.Core.AllowSparseQueries {
		w.baselineQueries, _ = c.evaluator.qualify(baseline)
		w.seen = w.baselineQueries.profile.queryTypes
	}

	if trial.haveFirst {
		w.observeClasses(&trial.first.Queries)
		policy := &c.policy.Evaluation.Core
		if freshQueryBoundary(&trial.first, now, policy) {
			w.setBoundary(&trial.first, trial.actual)
		}
		if c.watchdogResourceFreshAt(&trial.first, now) {
			w.trackAppend(&trial.first, trial.actual, policy)
		}
	}
	c.watchdog = w
}

// sample never uses a window crossing publication, pin or a workload/CPU epoch for a return decision.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
//revive:disable-next-line:function-length // this is a complex algorithm.
func (c *trialController) sample(ctx context.Context) {
	if c.pending != nil || c.phase == TrialDegraded {
		return
	}

	// Check before sampling so the new query boundary cannot straddle the interval.
	var timing trialSampleTiming
	if c.watchdog != nil && c.watchdog.intervalBreach != "" {
		timing.reshardRemaining = c.source.Rotations.ReshardStatus().Remaining
	}
	timing.startedAt = c.source.Now()
	readCtx, cancel := context.WithTimeout(ctx, c.policy.Evaluation.Core.Window.MaxStaleness)
	sample := c.source.Read(readCtx)
	cancel()
	if ctx.Err() != nil {
		return
	}

	now := c.source.Now()
	fresh := timing.startedAt >= 0 && sample.Input.Now >= timing.startedAt && sample.Input.Now <= now &&
		now-timing.startedAt <= int64(c.policy.Evaluation.Core.Window.MaxStaleness)

	if c.phase == TrialObserve {
		if fresh {
			c.observe(ctx, &sample, timing)
		}

		return
	}

	if fresh {
		c.recordActual(&sample.Input)
	}

	wallNow, next := c.source.Clock.Now(), c.source.NextTimer()
	if next.IsZero() || !wallNow.Before(c.trial.evaluateBefore) || !wallNow.Add(c.policy.ReturnTimeout).Before(next) {
		c.complete(now, Evaluation{Reason: reasonTrialDeadline})

		return
	}

	if !fresh {
		return
	}

	if reason := c.trialContinuity(&sample.Input); reason != reasonQualified {
		if reason != reasonTelemetry && reason != reasonPending {
			c.complete(sample.Input.Now, Evaluation{Reason: reason})
		}

		return
	}

	c.evaluate(ctx, &sample)
}

// shutdown drains the accepted operation and never leaves a reservation behind on controller exit.
func (c *trialController) shutdown() {
	if c.pending != nil {
		if result := <-c.pending; result != nil && result.Return != nil {
			c.source.Rotations.ReleaseReturn(result.Return)
		}
	}
	c.releaseTrial()
}

// submitLateReturn binds one new owner operation to the current head without any retained lease.
func (c *trialController) submitLateReturn(ctx context.Context, input *Input, evaluation Evaluation) {
	w := c.watchdog
	budget, err := c.source.Budget(c.actual.Shards, w.previousShards)
	if err != nil {
		c.degrade(reasonTrialReturn, err)

		return
	}

	cutoff, reason := c.lateReturnCutoff(input)
	if reason != reasonQualified {
		c.report(reason, evaluation, nil)

		return
	}

	request := services.RotationRequest{
		Source: c.actual, Target: w.previousShards, PolicyEpoch: w.epoch,
		Reason: string(evaluation.Reason), PublishBefore: cutoff,
	}
	budget.Probe, budget.Return = services.RotationResources{}, budget.Probe

	pending, err := c.source.Rotations.SubmitLateReturn(ctx, &request, &budget, w.publication)
	if err != nil {
		c.degrade(lateReturnFailureReason(err), err)

		return
	}

	c.pending, c.phase = pending, TrialReturning
	c.report(evaluation.Reason, evaluation, nil)
}

// lateReturnCutoff rechecks evidence after the budget lookup and caps the request at the armed timer.
func (c *trialController) lateReturnCutoff(input *Input) (time.Time, Reason) {
	now := c.source.Now()
	point, policy := &input.Observation, &c.policy.Evaluation
	clockFresh := now >= input.Now && now-input.Now <= int64(policy.Core.Window.MaxStaleness)
	if !clockFresh || !c.watchdogResourceFreshAt(point, now) || !freshQueryBoundary(point, now, &policy.Core) {
		return time.Time{}, reasonTelemetry
	}

	if now-c.watchdog.baselineAfter.ObservedAt() > int64(policy.MaxBaselineAge) {
		return time.Time{}, reasonTrialStale
	}

	wallNow, next := c.source.Clock.Now(), c.source.NextTimer()
	if next.IsZero() || !wallNow.Before(next) {
		return time.Time{}, reasonTrialSchedule
	}
	if deadline := wallNow.Add(c.policy.ReturnTimeout); deadline.Before(next) {
		return deadline, reasonQualified
	}

	return next, reasonQualified
}

// submitProbe binds the frozen baseline and keeps a full return window ahead of the real timer.
func (c *trialController) submitProbe(ctx context.Context, input *Input, before *Observation, decision *Decision) {
	budget, err := c.source.Budget(decision.CurrentShards, decision.CandidateShards)
	if err != nil {
		c.report(reasonTrialAdmission, Evaluation{}, err)

		return
	}

	observedNow := c.source.Now()
	if observedNow < input.Now || observedNow-input.Now > int64(c.policy.Evaluation.Core.Window.MaxStaleness) {
		c.report(reasonTelemetry, Evaluation{}, nil)

		return
	}

	now, next := c.source.Clock.Now(), c.source.NextTimer()
	probeBefore := now.Add(c.policy.PublishTimeout)
	evaluateBefore := probeBefore.Add(c.policy.TrialTimeout)
	returnBefore := evaluateBefore.Add(c.policy.ReturnTimeout)
	if next.IsZero() || !returnBefore.Before(next) {
		c.report(reasonTrialSchedule, Evaluation{}, nil)

		return
	}

	request := services.RotationRequest{
		Source: trialHead(&input.Observation), PolicyEpoch: input.Observation.Epoch,
		Target: decision.CandidateShards, Reason: string(decision.Reason),
		ProbeBefore: probeBefore, PublishBefore: returnBefore,
	}
	c.pending, err = c.source.Rotations.Submit(ctx, &request, &budget)
	if err != nil {
		c.report(probeFailureReason(err), Evaluation{}, err)

		return
	}

	c.trial = &activeTrial{
		trial: Trial{
			Baseline: EvaluationWindow{Before: *before, After: input.Observation, Now: input.Now},
		},
		request:               request,
		evaluateBefore:        evaluateBefore,
		checkReturningQueries: !decision.QueriesObserved || c.policy.Evaluation.Core.AllowSparseQueries,
	}

	c.phase = TrialPending
	c.report(reasonTrialAcceptedPending, Evaluation{}, nil)
}

// submitReturn uses the published probe's lease once; any non-superseded failure blocks further probes.
func (c *trialController) submitReturn(ctx context.Context, evaluation Evaluation) {
	pending, err := c.source.Rotations.SubmitReturn(ctx, c.trial.token)
	if err != nil {
		if errors.Is(err, services.ErrStaleRotation) &&
			c.source.Rotations.PolicyEpoch() != c.trial.request.PolicyEpoch {
			c.complete(c.source.Now(), Evaluation{Reason: reasonPolicy})
		} else {
			c.degrade(reasonTrialReturn, err)
		}

		return
	}

	c.pending, c.phase = pending, TrialReturning
	c.report(evaluation.Reason, evaluation, nil)
}

// trialContinuity distinguishes an invalidated trial from a sample that was only unavailable or busy.
func (c *trialController) trialContinuity(input *Input) Reason {
	point, trial := &input.Observation, c.trial
	before := &trial.trial.Baseline.After
	if input.PinnedShards != 0 || point.Epoch != trial.request.PolicyEpoch ||
		c.source.Rotations.PolicyEpoch() != trial.request.PolicyEpoch {
		return reasonPolicy
	}

	if input.RotationPending {
		return reasonPending
	}

	if point.Resource.Err() != nil {
		return reasonTelemetry
	}

	if trialHead(point) != trial.actual || point.Profile != before.Profile ||
		point.Resource.Process().Budget != before.Resource.Process().Budget {
		return reasonProfile
	}

	return reasonQualified
}

// afterDuration computes an observer deadline without overflowing monotonic nanoseconds.
func afterDuration(now int64, duration time.Duration) int64 {
	return min(now, math.MaxInt64-int64(duration)) + int64(duration)
}

// watchdogContinuity uses publication count to catch changed-S round trips, not same-S rotations.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (c *trialController) watchdogContinuity(w *queryWatchdog, input *Input, publication uint64) Reason {
	point := &input.Observation
	switch {
	case input.PinnedShards != 0:
		return reasonPinned
	case point.Epoch != w.epoch || c.source.Rotations.PolicyEpoch() != w.epoch:
		return reasonPolicy
	case publication != w.publication:
		return reasonTrialIdentity
	case input.RotationPending:
		return reasonPending
	case point.Resource.Err() != nil || c.actual.ID == "" || !c.watchdogResourceFreshAt(point, input.Now):
		return reasonTelemetry
	case c.actual.Shards != w.shards:
		return reasonTrialIdentity
	case point.Resource.Process().Budget != w.baselineAfter.Process().Budget:
		return reasonProfile
	default:
		return reasonQualified
	}
}

// watchdogResourceFreshAt prevents a cached CPU budget from validating a query window.
func (c *trialController) watchdogResourceFreshAt(point *Observation, now int64) bool {
	at := point.Resource.ObservedAt()

	return at >= 0 && at <= now && now-at <= int64(c.policy.Evaluation.Core.Window.MaxStaleness)
}

// lateReturnFailureReason distinguishes an authoritative interval rejection from other return failures.
func lateReturnFailureReason(err error) Reason {
	if errors.Is(err, services.ErrRotationInterval) {
		return reasonInterval
	}

	return reasonTrialReturn
}

// probeFailureReason reports an owner-side timing rejection as an interval hold.
func probeFailureReason(err error) Reason {
	if errors.Is(err, services.ErrRotationInterval) {
		return reasonInterval
	}

	return reasonTrialAdmission
}

// trialHead extracts the identity needed to bind an operation to the observed generation.
func trialHead(point *Observation) services.RotationHead {
	head := point.Resource.Head()

	return services.RotationHead{ID: head.ID, Generation: head.Generation, Shards: head.Shards}
}

// trialSafetyFailure identifies hard guards that remain active even before warmup completes.
func trialSafetyFailure(reason Reason) bool {
	switch reason {
	case reasonSafety,
		reasonResource,
		reasonQueryBudget,
		reasonTrialInput,
		reasonTrialQueries,
		reasonTrialQueryRegression:
		return true
	default:
		return false
	}
}
