package autosharding

import (
	"github.com/prometheus/prometheus/pp-pkg/storage/observations"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/appender"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/query"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/resource"
)

const (
	// latencyPercentile selects the policy's nearest-rank p95 without interpolation.
	latencyPercentile = 95
	// queryShapeBoundCount is the number of lower and upper bounds stored per query shape.
	queryShapeBoundCount = 2
	// rangeQueryMask identifies range exposure independently of the other query classes.
	rangeQueryMask = 1 << query.Range
)

const (
	// queryShapeEvaluationWindow identifies the requested evaluation span histogram.
	queryShapeEvaluationWindow = iota
	// queryShapeResultSeries identifies the result series histogram.
	queryShapeResultSeries
	// queryShapeEvaluatedSamples identifies the evaluated samples histogram.
	queryShapeEvaluatedSamples
	// queryShapeExposure identifies whether a query type had sufficient observations.
	queryShapeExposure
	// queryShapeComponentCount sizes the per-type change flags.
	queryShapeComponentCount
	// queryShapeHistogramCount excludes the exposure flag from the histogram bounds.
	queryShapeHistogramCount = queryShapeExposure
)

// queryShapeChanges marks differences in exposure and individual histograms by query type.
type queryShapeChanges [query.TypeCount][queryShapeComponentCount]bool

//
// queryIncompleteCause
//

// queryIncompleteCause is a bounded diagnostic for a rejected query window.
type queryIncompleteCause string

const (
	// queryIncompleteCounterReset means a cumulative query count moved backwards.
	queryIncompleteCounterReset queryIncompleteCause = "counter_reset"
	// queryIncompleteFailed means at least one query failed in the interval.
	queryIncompleteFailed queryIncompleteCause = "failed"
	// queryIncompleteCanceled means a query was canceled or timed out in the interval.
	queryIncompleteCanceled queryIncompleteCause = "canceled"
	// queryIncompleteInflight means a query was still executing at a boundary.
	queryIncompleteInflight queryIncompleteCause = "inflight"
	// queryIncompleteOutcomeMismatch means starts and completions cannot be reconciled.
	queryIncompleteOutcomeMismatch queryIncompleteCause = "outcome_mismatch"
	// queryIncompleteLatencyHistogram means the latency distribution does not match the completions.
	queryIncompleteLatencyHistogram queryIncompleteCause = "latency_histogram"
	// queryIncompleteShapeHistogram means a shape distribution does not match the completions.
	queryIncompleteShapeHistogram queryIncompleteCause = "shape_histogram"
)

//
// queryAttribution
//

// queryAttribution selects which calls make up the latency and shape cohort.
type queryAttribution uint8

const (
	// queryIdleBoundaries requires every measured query to start and finish inside the window.
	queryIdleBoundaries queryAttribution = iota
	// queryByCompletion counts the full execution in the window where it finished.
	queryByCompletion
)

//
// queryIncompleteDiagnostic
//

// queryIncompleteDiagnostic identifies the class and cause responsible for a query_incomplete decision.
type queryIncompleteDiagnostic struct {
	kind  query.Type
	cause queryIncompleteCause
}

//
// windowProfile
//

// windowProfile bounds observable input/query shapes without retaining individual operations.
type windowProfile struct {
	samplesLower float64
	samplesUpper float64
	seriesLower  float64
	seriesUpper  float64
	queryTypes   uint8
	queries      [query.TypeCount][queryShapeHistogramCount][queryShapeBoundCount]float64
}

// queryChanges reports exposure and shape changes for the query classes included in a reset.
func (p *windowProfile) queryChanges(previous *windowProfile, ignored uint8) queryShapeChanges {
	var changes queryShapeChanges
	changedTypes := p.queryTypes ^ previous.queryTypes

	for _, kind := range [...]query.Type{query.Instant, query.Range} {
		if ignored&(1<<kind) != 0 {
			continue
		}

		changes[kind][queryShapeExposure] = changedTypes&(1<<kind) != 0
		for component := range queryShapeHistogramCount {
			changes[kind][component] = p.queries[kind][component] != previous.queries[kind][component]
		}
	}

	return changes
}

// shapeChange classifies append and query shape differences, ignoring the query classes in the supplied mask.
func (p *windowProfile) shapeChange(previous *windowProfile, ignored uint8) Reason {
	appendChanged := !appendShapesComparable(previous, p)
	queryChanged := !p.sameQueryShape(previous, ignored)

	switch {
	case appendChanged && queryChanged:
		return reasonAppendAndQueryShapeChanged
	case appendChanged:
		return reasonAppendShapeChanged
	case queryChanged:
		return reasonQueryShapeChanged
	default:
		return reasonQualified
	}
}

// sameQueryShape compares qualified types and p95 buckets outside the ignored mask.
func (p *windowProfile) sameQueryShape(previous *windowProfile, ignored uint8) bool {
	if ignored == 0 {
		return queryShapesComparable(previous, p)
	}

	if (p.queryTypes^previous.queryTypes)&^ignored != 0 {
		return false
	}

	for kind := range query.TypeCount {
		if ignored&(1<<kind) == 0 && p.queries[kind] != previous.queries[kind] {
			return false
		}
	}

	return true
}

//
// window
//

// window contains one non-overlapping, qualified interval and conservative latency bounds.
type window struct {
	before          appender.LoadSnapshot
	current         appender.LoadSnapshot
	latency         observations.Bounds
	wait            observations.Bounds
	queryLatency    [query.TypeCount]observations.Bounds
	profile         windowProfile
	duration        float64
	querySparse     bool
	incompleteQuery queryIncompleteDiagnostic
	appendAction    Action
	queryMode       queryAttribution
}

// newWindow measures a trial window without permitting queries to cross its boundaries.
func newWindow(previous, current *Observation, now int64, policy *Policy) (window, Reason) {
	result, reason := measureObservationWindow(previous, current, now, policy)
	if reason != reasonQualified {
		return result, reason
	}

	reason = result.qualifyQueries(previous, current, policy)

	return result, reason
}

// measureObservationWindow qualifies resource, append and query timestamps before measuring query outcomes.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func measureObservationWindow(previous, current *Observation, now int64, policy *Policy) (window, Reason) {
	if reason := current.Resource.Qualify(&previous.Resource, now, policy.Window); reason != string(reasonQualified) {
		return window{}, Reason(reason)
	}

	if current.QueryStartedAt < previous.QueryFinishedAt ||
		current.QueryStartedAt < 0 || current.QueryStartedAt > now ||
		now-current.QueryStartedAt > int64(policy.Window.MaxStaleness) {
		return window{}, reasonQueryTiming
	}

	for _, point := range [...]*Observation{previous, current} {
		at := point.Resource.ObservedAt()
		if !validAppendBoundary(&point.Resource, policy) {
			return window{}, reasonAppendTiming
		}

		if at < 0 || point.QueryStartedAt < 0 || point.QueryStartedAt > point.QueryFinishedAt ||
			point.QueryFinishedAt > now ||
			!queryNearResource(point, policy) ||
			point.QueryFinishedAt-point.QueryStartedAt > int64(policy.MaxQuerySkew) {
			return window{}, reasonQueryTiming
		}
	}

	return measureAppendWindow(&previous.Resource, &current.Resource)
}

// newAppendWindow qualifies input without requiring query exposure or timing.
func newAppendWindow(previous, current *resource.Snapshot, now int64, policy *Policy) (window, Reason) {
	if reason := current.Qualify(previous, now, policy.Window); reason != string(reasonQualified) {
		return window{}, Reason(reason)
	}

	if !validAppendBoundary(previous, policy) || !validAppendBoundary(current, policy) {
		return window{}, reasonAppendTiming
	}

	return measureAppendWindow(previous, current)
}

// measureAppendWindow extracts distributions from resource snapshots already eligible for comparison.
func measureAppendWindow(previous, current *resource.Snapshot) (window, Reason) {
	oldProfile, profile := previous.Head().Append, current.Head().Append
	oldDistributions, distributions := oldProfile.Distributions(), profile.Distributions()
	latency, latencyOK := distributions.Latency.Delta(&oldDistributions.Latency)
	wait, waitOK := distributions.AdmissionWait.Delta(&oldDistributions.AdmissionWait)
	samples, samplesOK := distributions.InputSamples.Delta(&oldDistributions.InputSamples)
	series, seriesOK := distributions.InputSeries.Delta(&oldDistributions.InputSeries)
	if !latencyOK || !waitOK || !samplesOK || !seriesOK {
		return window{}, reasonHistogram
	}

	result := window{
		before: oldProfile.Load(), current: profile.Load(),
		duration: float64(current.ObservedAt() - previous.ObservedAt()),
	}
	var latencyKnown, waitKnown, samplesKnown, seriesKnown bool
	result.latency, latencyKnown = latency.Quantile(latencyPercentile)
	result.wait, waitKnown = wait.Quantile(latencyPercentile)
	inputSamples, samplesKnown := samples.Quantile(latencyPercentile)
	inputSeries, seriesKnown := series.Quantile(latencyPercentile)
	if !latencyKnown || !waitKnown || !samplesKnown || !seriesKnown ||
		result.latency.Count != result.current.Completed.Calls-result.before.Completed.Calls {
		return window{}, reasonHistogram
	}

	result.profile = windowProfile{
		samplesLower: inputSamples.Lower, samplesUpper: inputSamples.Upper,
		seriesLower: inputSeries.Lower, seriesUpper: inputSeries.Upper,
	}

	return result, reasonQualified
}

// headOffered returns offered input in a qualified window, excluding expected HA duplicate drops.
func (w *window) headOffered() appender.LoadCount {
	before, after := &w.before, &w.current

	return appender.LoadCount{
		Calls: (after.Offered.Calls - before.Offered.Calls) - (after.HADropped.Calls - before.HADropped.Calls),
		Samples: (after.Offered.Samples - before.Offered.Samples) -
			(after.HADropped.Samples - before.HADropped.Samples),
	}
}

// pressure distinguishes proven overload from the stricter reserve required before a downscale trial.
func (w *window) pressure(policy *Policy) Action {
	beforeAdmissionBacklog := w.before.WaitingSamples + w.before.InflightSamples
	admissionBacklog := w.current.WaitingSamples + w.current.InflightSamples
	if w.latency.Lower >= float64(policy.AppendP95) || w.wait.Lower >= float64(policy.WaitP95) ||
		(admissionBacklog > policy.PendingSamples && admissionBacklog > beforeAdmissionBacklog) {
		return Increase
	}

	pending := w.current.PendingSamples()

	if w.latency.Upper <= float64(policy.DownAppendP95) && w.wait.Upper <= float64(policy.DownWaitP95) &&
		pending <= policy.DownPendingSamples && pending <= w.before.PendingSamples() &&
		w.headOffered().Samples <= w.current.Completed.Samples-w.before.Completed.Samples {
		return Decrease
	}

	return Hold
}

// qualifyQueries preserves missing/error/inflight outcomes and checks only observed absolute query budgets.
// Both observations must be non-nil and are read without modification.
// Relative candidate evaluation is performed by [Evaluator].
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (w *window) qualifyQueries(previous, current *Observation, policy *Policy) Reason {
	reason := reasonQualified
	var incomplete queryIncompleteDiagnostic
	for kind := range query.TypeCount {
		before, after := previous.Queries.Profile(kind), current.Queries.Profile(kind)
		result, cause := w.measureQueryClass(kind, &before, &after, policy)
		if queryBreach(result) {
			return result
		}

		switch result {
		case reasonQualified:
		case reasonQueryExposure:
			w.querySparse = true
		default:
			if reason == reasonQualified {
				reason = result
				incomplete = queryIncompleteDiagnostic{kind: kind, cause: cause}
			}
		}
	}

	switch {
	case reason != reasonQualified:
		w.incompleteQuery = incomplete
		return reason
	case policy.AllowSparseQueries:
		w.querySparse = w.querySparse || w.profile.queryTypes == 0
	case w.querySparse:
		return reasonQueryExposure
	case w.profile.queryTypes == 0 && !policy.AllowQueryIdle:
		return reasonQueryIdle
	}

	return reasonQualified
}

// measureQueryClass qualifies the class without turning a sparse sample into a latency claim.
func (w *window) measureQueryClass(
	kind query.Type, before, after *query.Profile, policy *Policy,
) (Reason, queryIncompleteCause) {
	mode := w.queryMode
	if kind == query.Unknown {
		mode = queryIdleBoundaries
	}

	completed, cause := queryExposure(before, after, mode)
	if cause != "" {
		return reasonQueryIncomplete, cause
	}
	if completed == 0 {
		return reasonQualified, ""
	}
	if kind == query.Unknown {
		return reasonQueryProfile, ""
	}

	sparse := completed < policy.MinQueryCalls
	bounds, reason := qualifyQueryLatency(before, after, completed, policy)
	if reason == reasonQueryIncomplete {
		return reason, queryIncompleteLatencyHistogram
	}
	if !sparse && reason != reasonQualified {
		return reason, ""
	}

	if reason := w.measureQueryShape(kind, before, after, completed); reason != reasonQualified {
		return reason, queryIncompleteShapeHistogram
	}

	if sparse {
		return reasonQueryExposure, ""
	}

	w.queryLatency[kind] = bounds
	w.profile.queryTypes |= 1 << kind

	return reasonQualified, ""
}

// measureQueryShape stores comparable bounds only for valid query distributions.
func (w *window) measureQueryShape(kind query.Type, before, after *query.Profile, completed uint64) Reason {
	var beforeWindow, afterWindow observations.Histogram
	if w.queryMode == queryByCompletion {
		beforeWindow, afterWindow = before.CompletedEvaluationWindow(), after.CompletedEvaluationWindow()
	} else {
		beforeWindow, afterWindow = before.EvaluationWindow(), after.EvaluationWindow()
	}

	beforeShapes := [queryShapeHistogramCount]observations.Histogram{
		queryShapeEvaluationWindow: beforeWindow,
		queryShapeResultSeries:     before.ResultSeries(),
		queryShapeEvaluatedSamples: before.EvaluatedSamples(),
	}
	afterShapes := [queryShapeHistogramCount]observations.Histogram{
		queryShapeEvaluationWindow: afterWindow,
		queryShapeResultSeries:     after.ResultSeries(),
		queryShapeEvaluatedSamples: after.EvaluatedSamples(),
	}
	for i := range afterShapes {
		delta, valid := afterShapes[i].Delta(&beforeShapes[i])
		bounds, known := delta.Quantile(latencyPercentile)
		if !valid || !known || bounds.Count != completed {
			return reasonQueryIncomplete
		}

		w.profile.queries[kind][i] = [queryShapeBoundCount]float64{bounds.Lower, bounds.Upper}
	}

	return reasonQualified
}

// queriesObserved requires complete absolute evidence, not just one qualified class.
func (w *window) queriesObserved() bool {
	return !w.querySparse && w.profile.queryTypes != 0
}

// appendShapesComparable checks the p95 input samples and series buckets.
func appendShapesComparable(before, after *windowProfile) bool {
	return before.samplesLower == after.samplesLower && before.samplesUpper == after.samplesUpper &&
		before.seriesLower == after.seriesLower && before.seriesUpper == after.seriesUpper
}

// balancedQueryCounts reconciles successful outcomes with outstanding calls without unsigned underflow.
func balancedQueryCounts(started, completed, before, after uint64) bool {
	if after >= before {
		return started >= completed && started-completed == after-before
	}

	return completed >= started && completed-started == before-after
}

// queryBreach identifies query outcomes carrying proven harm.
func queryBreach(reason Reason) bool {
	return reason == reasonQueryBudget || reason == reasonTrialQueries || reason == reasonTrialQueryRegression
}

// queryExposure rejects resets, failures and incompatible starts/completions before counting successes.
func queryExposure(before, after *query.Profile, mode queryAttribution) (uint64, queryIncompleteCause) {
	switch {
	case watchdogCountersReset(before, after):
		return 0, queryIncompleteCounterReset
	case before.Failed() != after.Failed():
		return 0, queryIncompleteFailed
	case before.Canceled() != after.Canceled():
		return 0, queryIncompleteCanceled
	case mode == queryIdleBoundaries && (before.Inflight() != 0 || after.Inflight() != 0):
		return 0, queryIncompleteInflight
	}

	started, completed := after.Started()-before.Started(), after.Completed()-before.Completed()
	if !balancedQueryCounts(started, completed, before.Inflight(), after.Inflight()) {
		return 0, queryIncompleteOutcomeMismatch
	}

	return completed, ""
}

// queryShapesComparable checks the qualified query kinds and their p95 shape buckets.
func queryShapesComparable(before, after *windowProfile) bool {
	return before.queryTypes == after.queryTypes && before.queries == after.queries
}

// comparableQueryClass requires a shared class with compatible shape and rate.
func comparableQueryClass(baseline, candidate *window, kind query.Type, maxRateDriftPct float64) bool {
	return baseline.profile.queryTypes&candidate.profile.queryTypes&(1<<kind) != 0 &&
		baseline.profile.queries[kind] == candidate.profile.queries[kind] &&
		evaluationNear(float64(baseline.queryLatency[kind].Count)/baseline.duration,
			float64(candidate.queryLatency[kind].Count)/candidate.duration, maxRateDriftPct)
}

// checkRelativeQueryLatency compares p95 intervals without assuming a point estimate.
func checkRelativeQueryLatency(before, after observations.Bounds, maxRegressionPct float64) Reason {
	if before.Upper > 0 && evaluationRegression(after.Lower, before.Upper) >= maxRegressionPct &&
		after.Lower > before.Upper {
		return reasonTrialQueryRegression
	}

	if before.Lower <= 0 || evaluationRegression(after.Upper, before.Lower) > maxRegressionPct {
		return reasonTrialQueryUncertain
	}

	return reasonQualified
}

// qualifyQueryLatency distinguishes a proven ceiling breach from a bucket straddling the ceiling.
func qualifyQueryLatency(
	before, after *query.Profile,
	completed uint64,
	policy *Policy,
) (observations.Bounds, Reason) {
	oldLatency, latency := before.Latency(), after.Latency()
	delta, valid := latency.Delta(&oldLatency)
	bounds, known := delta.Quantile(latencyPercentile)
	if !valid || !known || bounds.Count != completed {
		return observations.Bounds{}, reasonQueryIncomplete
	}

	if bounds.Upper <= float64(policy.QueryP95) {
		return bounds, reasonQualified
	}

	if bounds.Lower >= float64(policy.QueryP95) {
		return bounds, reasonQueryBudget
	}

	return bounds, reasonQueryUncertain
}

// qualifyHeadroom checks current bounds and resources, not the owner's probe/return reservation.
func qualifyHeadroom(snapshot *resource.Snapshot, policy *Policy) Reason {
	head, process := snapshot.Head(), snapshot.Process()
	if head.Shards < policy.MinShards || head.Shards > policy.MaxShards {
		return reasonBounds
	}

	if process.RSSBytes > policy.MaxRSSBytes || process.MemoryAvailableBytes < policy.MinAvailableBytes ||
		process.OpenFDs > process.MaxFDs || process.MaxFDs-process.OpenFDs < policy.MinFreeFDs ||
		head.RetainedHeads < 0 || head.RetainedHeads > policy.MaxRetainedHeads {
		return reasonResource
	}

	return reasonQualified
}

// queryNearResource establishes that the query and resource snapshots describe the same sampling boundary.
func queryNearResource(point *Observation, policy *Policy) bool {
	at, skew := point.Resource.ObservedAt(), int64(policy.MaxQuerySkew)

	return point.QueryStartedAt-at <= skew && at-point.QueryFinishedAt <= skew
}

// validAppendBoundary rejects cached append data under a fresh resource probe timestamp.
func validAppendBoundary(point *resource.Snapshot, policy *Policy) bool {
	at := point.ObservedAt()
	appendAt := point.Head().Append
	observed := appendAt.ObservedAt()

	return observed >= 0 && observed <= at && at-observed <= int64(policy.Window.MaxStaleness)
}
