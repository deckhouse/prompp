package autosharding

import (
	"fmt"
	"math"
	"math/bits"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/appender"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/query"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/resource"
)

// evaluationPairSize is the number of baseline and candidate values in a comparison pair.
const evaluationPairSize = 2

// EvaluationOutcome describes evidence about an already published trial, not permission to rotate.
type EvaluationOutcome uint8

const (
	// EvaluationInconclusive preserves actual S without requesting a return for missing or incomparable evidence.
	EvaluationInconclusive EvaluationOutcome = iota
	// EvaluationAccepted confirms a useful partial upscale or sufficient service at the candidate S.
	EvaluationAccepted
	// EvaluationRejected reports proven harm or a proven absence of upscale benefit.
	// A transition owner must separately decide whether one reserved safety return is still admissible.
	EvaluationRejected
)

const (
	// reasonTrialIdentity rejects windows that do not describe distinct heads with different shard counts.
	reasonTrialIdentity Reason = "trial_identity"
	// reasonTrialStale rejects an expired pre-publication baseline.
	reasonTrialStale Reason = "trial_baseline_stale"
	// reasonTrialWarmup waits for both age and cardinality exposure before judging benefit.
	reasonTrialWarmup Reason = "trial_warmup"
	// reasonTrialLayout preserves unknown benefit when the retained-head layout is outside calibrated tolerance.
	reasonTrialLayout Reason = "trial_layout_changed"
	// reasonTrialLoad rejects comparisons across different offered-load or cache-refill rates.
	reasonTrialLoad Reason = "trial_load_changed"
	// reasonTrialShape rejects changed append or query histogram shapes.
	reasonTrialShape Reason = "trial_shape_changed"
	// reasonTrialQueryRegression reports a proven relative query ceiling violation.
	reasonTrialQueryRegression Reason = "trial_query_regression"
	// reasonTrialQueryUncertain preserves overlapping query latency bounds as inconclusive.
	reasonTrialQueryUncertain Reason = "trial_query_uncertain"
	// reasonTrialInput reports unsuccessful append input during the candidate interval.
	reasonTrialInput Reason = "trial_input_failed"
	// reasonTrialQueries reports failed or canceled queries during the candidate interval.
	reasonTrialQueries Reason = "trial_queries_failed"
	// reasonTrialBacklog reports growing pending input or incomplete service after a downscale.
	reasonTrialBacklog Reason = "trial_backlog_growing"
	// reasonTrialAppend reports a proven target-budget violation after a downscale.
	reasonTrialAppend Reason = "trial_append_budget"
	// reasonTrialPartial confirms useful upscale progress without claiming target attainment.
	reasonTrialPartial Reason = "trial_partial_improvement"
	// reasonTrialTarget confirms target service without increasing pending input.
	reasonTrialTarget Reason = "trial_target_met"
	// reasonTrialReserve confirms service with the stricter downscale reserve.
	reasonTrialReserve Reason = "trial_downscale_reserve"
	// reasonTrialNoBenefit reports an upscale that provably improves none of the pressure signals.
	reasonTrialNoBenefit Reason = "trial_no_benefit"
	// reasonTrialUncertain preserves insufficient resolution for the trial's benefit or reserve.
	reasonTrialUncertain Reason = "trial_benefit_uncertain"
)

// EvaluationWindow brackets one immutable interval using the append observer's monotonic clock.
// Now is the qualification time of After; a stored baseline is qualified at its original time.
// Before and After must belong to one head and one policy/workload epoch.
type EvaluationWindow struct {
	Before Observation
	After  Observation
	Now    int64
}

// Trial contains a frozen baseline and one post-publication candidate interval.
// It does not acknowledge publication or retain any native head resources.
type Trial struct {
	Baseline  EvaluationWindow
	Candidate EvaluationWindow
}

// Evaluation separates operational target attainment from partial improvement and unknown query exposure.
// RelativeQueriesObserved is false for an explicitly permitted query-idle baseline.
// No outcome changes actual S, authorizes publication or bypasses the owner's exploration budget.
type Evaluation struct {
	Outcome                 EvaluationOutcome
	Reason                  Reason
	TargetMet               bool
	QueriesObserved         bool
	RelativeQueriesObserved bool
}

// Evaluator compares immutable trial windows with fixed memory and no clock reads, I/O or publication API.
// It is stateless after construction; repeated evaluation does not create trial confirmations or consume budgets.
type Evaluator struct {
	policy EvaluationPolicy
}

// NewEvaluator copies explicit experimental policy. Nil or incomplete policy returns [ErrPolicy].
func NewEvaluator(policy *EvaluationPolicy) (*Evaluator, error) {
	if err := policy.validate(); err != nil {
		return nil, fmt.Errorf("construct trial evaluator: %w", err)
	}

	return &Evaluator{policy: *policy}, nil
}

// Evaluate judges one non-nil trial without retaining or modifying its observations.
// Absolute safety applies before warmup and baseline comparison. Unknown benefit never requests a rollback.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (e *Evaluator) Evaluate(trial *Trial) Evaluation {
	candidate, reason := e.qualify(&trial.Candidate)
	if candidate.latency.Count != 0 {
		headroomReason := qualifyHeadroom(&trial.Candidate.Before.Resource, &e.policy.Core)
		if headroomReason != reasonQualified {
			return evaluationForSafety(headroomReason)
		}

		if safetyReason := e.safety(&trial.Candidate.After, &candidate); safetyReason != reasonQualified {
			return evaluationForSafety(safetyReason)
		}
	}

	if reason != reasonQualified {
		return e.unqualified(&trial.Candidate, reason)
	}

	baseline, reason := e.qualify(&trial.Baseline)
	if reason != reasonQualified {
		return Evaluation{Reason: reason}
	}

	if reason = e.comparable(trial, &baseline, &candidate); reason != reasonQualified {
		return Evaluation{Reason: reason}
	}

	result := Evaluation{
		QueriesObserved:         candidate.profile.queryTypes != 0,
		RelativeQueriesObserved: baseline.profile.queryTypes != 0,
	}
	if reason = e.queryGuard(&baseline, &candidate); reason != reasonQualified {
		result.Reason = reason
		if reason == reasonTrialQueryRegression {
			result.Outcome = EvaluationRejected
		}

		return result
	}

	if trial.Candidate.After.Resource.Head().Shards < trial.Baseline.After.Resource.Head().Shards {
		result.Outcome, result.Reason = e.downscale(&candidate)
	} else {
		result.Outcome, result.Reason = e.upscale(trial, &baseline, &candidate)
	}

	result.TargetMet = result.Outcome == EvaluationAccepted && e.targetMet(&candidate)

	return result
}

// comparable requires calibrated age/cardinality/layout and stable input, CPU, policy and query shapes.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (e *Evaluator) comparable(trial *Trial, baseline, candidate *window) Reason {
	before, after := &trial.Baseline, &trial.Candidate
	oldHead, newHead := before.After.Resource.Head(), after.After.Resource.Head()
	if oldHead.Shards == newHead.Shards || oldHead.ID == newHead.ID && oldHead.Generation == newHead.Generation {
		return reasonTrialIdentity
	}

	if after.Before.Resource.ObservedAt() < before.After.Resource.ObservedAt() || after.Now < before.Now {
		return reasonClock
	}

	if after.Now-before.After.Resource.ObservedAt() > int64(e.policy.MaxBaselineAge) {
		return reasonTrialStale
	}

	if before.After.Epoch != after.After.Epoch {
		return reasonPolicy
	}

	if before.After.Profile != after.After.Profile {
		return reasonProfile
	}

	if before.After.Resource.Process().Budget != after.After.Resource.Process().Budget {
		return "cpu_changed"
	}

	if reason := e.headsComparable(
		&before.Before.Resource,
		&before.After.Resource,
		&after.Before.Resource,
		&after.After.Resource,
	); reason != reasonQualified {
		return reason
	}

	if !appendShapesComparable(&baseline.profile, &candidate.profile) {
		return reasonTrialShape
	}

	oldProfile, newProfile := &baseline.profile, &candidate.profile
	// Query activity may resume after a truly idle baseline only under the explicit absolute-budget policy.
	allowNewQueries := oldProfile.queryTypes == 0 && e.policy.Core.AllowQueryIdle
	if !allowNewQueries &&
		(oldProfile.queryTypes != newProfile.queryTypes || oldProfile.queries != newProfile.queries) {
		return reasonTrialShape
	}

	if reason := e.appendRatesComparable(baseline, candidate); reason != reasonQualified {
		return reason
	}

	return e.queryRatesComparable(trial, baseline, candidate)
}

// downscale requires target service and stricter reserve, without requiring a faster append than baseline.
func (e *Evaluator) downscale(candidate *window) (EvaluationOutcome, Reason) {
	if !evaluationServed(candidate) {
		return EvaluationRejected, reasonTrialBacklog
	}

	if candidate.latency.Lower >= float64(e.policy.Core.AppendP95) {
		return EvaluationRejected, reasonTrialAppend
	}

	pending, carry := bits.Add64(candidate.current.WaitingSamples, candidate.current.InflightSamples, 0)
	hasReserve := candidate.latency.Upper <= float64(e.policy.Core.DownAppendP95) &&
		candidate.wait.Upper <= float64(e.policy.Core.DownWaitP95) &&
		carry == 0 && pending <= e.policy.Core.DownPendingSamples
	if hasReserve {
		return EvaluationAccepted, reasonTrialReserve
	}

	return EvaluationInconclusive, reasonTrialUncertain
}

// headsComparable checks warmup exposure and calibrated age, cardinality and retained-head tolerances.
// These bounded proxies do not establish equivalence of the complete queryable layout.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (e *Evaluator) headsComparable(oldBefore, oldAfter, newBefore, newAfter *resource.Snapshot) Reason {
	for _, point := range [...]*resource.Snapshot{oldBefore, oldAfter, newBefore, newAfter} {
		if point.Age() < e.policy.MinHeadAge || point.Head().Series < e.policy.MinHeadSeries {
			return reasonTrialWarmup
		}
	}

	for _, pair := range [...][evaluationPairSize]*resource.Snapshot{
		{oldBefore, newBefore}, {oldAfter, newAfter},
	} {
		oldHead, newHead := pair[0].Head(), pair[1].Head()
		ageDifference := pair[0].Age() - pair[1].Age()
		if ageDifference > e.policy.MaxHeadAgeDifference || -ageDifference > e.policy.MaxHeadAgeDifference {
			return reasonTrialWarmup
		}

		if !evaluationNear(float64(oldHead.Series), float64(newHead.Series), e.policy.MaxSeriesDriftPct) {
			return reasonTrialShape
		}

		layoutDifference := oldHead.RetainedHeads - newHead.RetainedHeads
		if layoutDifference > e.policy.MaxRetainedHeadsDifference ||
			-layoutDifference > e.policy.MaxRetainedHeadsDifference {
			return reasonTrialLayout
		}
	}

	return reasonQualified
}

// qualify rejects intervals crossing policy/workload epochs before applying observation-window eligibility.
func (e *Evaluator) qualify(interval *EvaluationWindow) (window, Reason) {
	if interval.Before.Epoch == 0 || interval.Before.Epoch != interval.After.Epoch {
		return window{}, reasonPolicy
	}

	if interval.Before.Profile == 0 || interval.Before.Profile != interval.After.Profile {
		return window{}, reasonProfile
	}

	if interval.Now < 0 {
		return window{}, reasonClock
	}

	return newWindow(&interval.Before, &interval.After, interval.Now, &e.policy.Core)
}

// queryGuard compares per-type p95 bounds and preserves unresolved relative regression as inconclusive.
func (e *Evaluator) queryGuard(baseline, candidate *window) Reason {
	if baseline.profile.queryTypes == 0 {
		return reasonQualified
	}

	reason := reasonQualified
	for kind := range query.TypeCount {
		if baseline.profile.queryTypes&(1<<kind) == 0 {
			continue
		}

		before, after := baseline.queryLatency[kind], candidate.queryLatency[kind]
		if before.Upper > 0 && evaluationRegression(after.Lower, before.Upper) >= e.policy.MaxQueryRegressionPct &&
			after.Lower > before.Upper {
			return reasonTrialQueryRegression
		}

		if before.Lower <= 0 || evaluationRegression(after.Upper, before.Lower) > e.policy.MaxQueryRegressionPct {
			reason = reasonTrialQueryUncertain
		}
	}

	return reason
}

// appendRatesComparable checks offered-input and cache-refill rates against the drift tolerance.
func (e *Evaluator) appendRatesComparable(baseline, candidate *window) Reason {
	oldDuration, newDuration := baseline.duration, candidate.duration
	oldSamples := float64(baseline.current.Completed.Samples - baseline.before.Completed.Samples)
	newSamples := float64(candidate.current.Completed.Samples - candidate.before.Completed.Samples)
	for _, rates := range [...][evaluationPairSize]float64{
		{
			float64(baseline.current.Offered.Calls-baseline.before.Offered.Calls) / oldDuration,
			float64(candidate.current.Offered.Calls-candidate.before.Offered.Calls) / newDuration,
		},
		{
			float64(baseline.current.Offered.Samples-baseline.before.Offered.Samples) / oldDuration,
			float64(candidate.current.Offered.Samples-candidate.before.Offered.Samples) / newDuration,
		},
		{
			float64(baseline.current.CacheMissSeries-baseline.before.CacheMissSeries) / oldSamples,
			float64(candidate.current.CacheMissSeries-candidate.before.CacheMissSeries) / newSamples,
		},
	} {
		if !evaluationNear(rates[0], rates[1], e.policy.MaxRateDriftPct) {
			return reasonTrialLoad
		}
	}

	return reasonQualified
}

// queryRatesComparable compares exposure only if the baseline observed queries.
func (e *Evaluator) queryRatesComparable(trial *Trial, baseline, candidate *window) Reason {
	if baseline.profile.queryTypes == 0 {
		return reasonQualified
	}

	oldDuration, newDuration := baseline.duration, candidate.duration
	for kind := range query.TypeCount {
		oldBefore := trial.Baseline.Before.Queries.Profile(kind)
		oldAfter := trial.Baseline.After.Queries.Profile(kind)
		newBefore := trial.Candidate.Before.Queries.Profile(kind)
		newAfter := trial.Candidate.After.Queries.Profile(kind)
		oldQueries := oldAfter.Completed() - oldBefore.Completed()
		newQueries := newAfter.Completed() - newBefore.Completed()
		if !evaluationNear(float64(oldQueries)/oldDuration, float64(newQueries)/newDuration, e.policy.MaxRateDriftPct) {
			return reasonTrialLoad
		}
	}

	return reasonQualified
}

// safety checks current resource headroom and distinguishes proven from uncertain append ceiling violations.
func (e *Evaluator) safety(point *Observation, measured *window) Reason {
	if reason := qualifyHeadroom(&point.Resource, &e.policy.Core); reason != reasonQualified {
		return reason
	}

	if measured.latency.Upper > float64(e.policy.Core.AppendSafetyP95) {
		if measured.latency.Lower >= float64(e.policy.Core.AppendSafetyP95) {
			return reasonSafety
		}

		return reasonSafetyUncertain
	}

	return reasonQualified
}

// targetMet requires bounded append p95 and complete offered-input service without growing pending input.
func (e *Evaluator) targetMet(candidate *window) bool {
	return candidate.latency.Upper <= float64(e.policy.Core.AppendP95) && evaluationServed(candidate)
}

// unqualified distinguishes proven append/query failures from unavailable or insufficient trial evidence.
func (*Evaluator) unqualified(candidate *EvaluationWindow, reason Reason) Evaluation {
	if reason == reasonQueryBudget {
		return evaluationForSafety(reason)
	}

	if reason == "incomplete_input" {
		oldHead, newHead := candidate.Before.Resource.Head(), candidate.After.Resource.Head()
		before, after := oldHead.Append.Load(), newHead.Append.Load()
		if after.Failed.Calls > before.Failed.Calls || after.Canceled.Calls > before.Canceled.Calls ||
			after.Rejected.Calls > before.Rejected.Calls {
			return evaluationForSafety(reasonTrialInput)
		}
	}

	if reason == reasonQueryIncomplete {
		for kind := range query.TypeCount {
			before, after := candidate.Before.Queries.Profile(kind), candidate.After.Queries.Profile(kind)
			if after.Failed() > before.Failed() || after.Canceled() > before.Canceled() {
				return evaluationForSafety(reasonTrialQueries)
			}
		}
	}

	return Evaluation{Reason: reason}
}

// upscale accepts target service or progress beyond the noise margin without worsening backlog growth.
// A faster admission stage alone cannot justify a slower full append.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (e *Evaluator) upscale(trial *Trial, baseline, candidate *window) (EvaluationOutcome, Reason) {
	if baseline.pressure(&e.policy.Core) != Increase {
		return EvaluationInconclusive, reasonTrialUncertain
	}

	if e.targetMet(candidate) {
		return EvaluationAccepted, reasonTrialTarget
	}

	minimumRatio := 1 - e.policy.MinImprovementPct/evaluationPercentScale
	oldGrowth := evaluationGrowth(baseline) /
		float64(trial.Baseline.After.Resource.ObservedAt()-trial.Baseline.Before.Resource.ObservedAt())
	newGrowth := evaluationGrowth(candidate) /
		float64(trial.Candidate.After.Resource.ObservedAt()-trial.Candidate.Before.Resource.ObservedAt())
	latencyImproved := candidate.latency.Upper < baseline.latency.Lower*minimumRatio
	waitImproved := candidate.wait.Upper < baseline.wait.Lower*minimumRatio &&
		candidate.latency.Upper <= baseline.latency.Lower
	backlogImproved := oldGrowth > 0 && newGrowth < oldGrowth*minimumRatio
	if (latencyImproved || waitImproved || backlogImproved) && newGrowth <= oldGrowth {
		return EvaluationAccepted, reasonTrialPartial
	}

	if candidate.latency.Lower >= baseline.latency.Upper && candidate.wait.Lower >= baseline.wait.Upper &&
		newGrowth >= oldGrowth {
		return EvaluationRejected, reasonTrialNoBenefit
	}

	return EvaluationInconclusive, reasonTrialUncertain
}

// appendShapesComparable checks the p95 input samples and series buckets.
func appendShapesComparable(before, after *windowProfile) bool {
	return before.samplesLower == after.samplesLower && before.samplesUpper == after.samplesUpper &&
		before.seriesLower == after.seriesLower && before.seriesUpper == after.seriesUpper
}

// evaluationForSafety marks only proven safety failures as rejected, without authorizing a compensating rotation.
func evaluationForSafety(reason Reason) Evaluation {
	outcome := EvaluationInconclusive
	switch reason {
	case reasonSafety, reasonResource, reasonQueryBudget, reasonTrialInput, reasonTrialQueries:
		outcome = EvaluationRejected
	}

	return Evaluation{Outcome: outcome, Reason: reason}
}

// evaluationGrowth returns the approximate change in pending samples for pressure-rate comparisons.
func evaluationGrowth(measured *window) float64 {
	return evaluationPending(&measured.current) - evaluationPending(&measured.before)
}

// evaluationNear checks relative drift in percentage points; a zero baseline permits only a zero candidate.
func evaluationNear(before, after, percent float64) bool {
	if before == 0 {
		return after == 0
	}

	return math.Abs(after/before-1)*evaluationPercentScale <= percent
}

// evaluationPending returns an approximate pending-sample total without overflowing an integer sum.
func evaluationPending(load *appender.LoadSnapshot) float64 {
	return float64(load.WaitingSamples) + float64(load.InflightSamples)
}

// evaluationRegression returns relative growth in percentage points and requires a positive baseline.
func evaluationRegression(after, before float64) float64 {
	return (after/before - 1) * evaluationPercentScale
}

// evaluationServed requires completed input to cover offered input and compares pending totals without overflow.
func evaluationServed(measured *window) bool {
	before, beforeCarry := bits.Add64(measured.before.WaitingSamples, measured.before.InflightSamples, 0)
	current, currentCarry := bits.Add64(measured.current.WaitingSamples, measured.current.InflightSamples, 0)
	notGrowing := currentCarry < beforeCarry || currentCarry == beforeCarry && current <= before

	return notGrowing &&
		measured.current.Offered.Samples-measured.before.Offered.Samples <=
			measured.current.Completed.Samples-measured.before.Completed.Samples
}
