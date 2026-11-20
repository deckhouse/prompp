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
)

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
	queries      [query.TypeCount][6]float64
}

//
// window
//

// window contains one non-overlapping, qualified interval and conservative latency bounds.
type window struct {
	before       appender.LoadSnapshot
	current      appender.LoadSnapshot
	latency      observations.Bounds
	wait         observations.Bounds
	queryLatency [query.TypeCount]observations.Bounds
	profile      windowProfile
	duration     float64
}

// newWindow combines append evidence with independently qualified query evidence.
// Both observations must be non-nil and are read without modification.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func newWindow(previous, current *Observation, now int64, policy *Policy) (window, Reason) {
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

	result, reason := measureAppendWindow(&previous.Resource, &current.Resource)
	if reason != reasonQualified {
		return window{}, reason
	}

	return result, result.qualifyQueries(previous, current, policy)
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
		w.current.Offered.Samples-w.before.Offered.Samples <= w.current.Completed.Samples-w.before.Completed.Samples {
		return Decrease
	}

	return Hold
}

// qualifyQueries preserves missing/error/inflight outcomes and checks only observed absolute query budgets.
// Both observations must be non-nil and are read without modification.
// Relative candidate evaluation is performed by [Evaluator].
//
//revive:disable-next-line:function-length // this is a complex algorithm.
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
//revive:disable-next-line:cognitive-complexity // this is a complex algorithm.
func (w *window) qualifyQueries(previous, current *Observation, policy *Policy) Reason {
	for kind := range query.TypeCount {
		before, after := previous.Queries.Profile(kind), current.Queries.Profile(kind)
		if after.Started() < before.Started() || after.Completed() < before.Completed() ||
			after.Failed() < before.Failed() || after.Canceled() < before.Canceled() {
			return reasonQueryIncomplete
		}

		if before.Inflight() != 0 || after.Inflight() != 0 ||
			before.Failed() != after.Failed() || before.Canceled() != after.Canceled() {
			return reasonQueryIncomplete
		}

		completed := after.Completed() - before.Completed()
		if after.Started()-before.Started() != completed {
			return reasonQueryIncomplete
		}

		if completed == 0 {
			continue
		}

		if kind == query.Unknown {
			return reasonQueryProfile
		}

		if completed < policy.MinQueryCalls {
			return reasonQueryExposure
		}

		bounds, reason := qualifyQueryLatency(&before, &after, completed, policy)
		if reason != reasonQualified {
			return reason
		}

		w.queryLatency[kind] = bounds

		previousShapes := [...]observations.Histogram{
			before.EvaluationWindow(), before.ResultSeries(), before.EvaluatedSamples(),
		}
		shapes := [...]observations.Histogram{
			after.EvaluationWindow(), after.ResultSeries(), after.EvaluatedSamples(),
		}

		for index := range shapes {
			shape, shapeValid := shapes[index].Delta(&previousShapes[index])
			shapeBounds, shapeKnown := shape.Quantile(latencyPercentile)
			if !shapeValid || !shapeKnown || shapeBounds.Count != completed {
				return reasonQueryIncomplete
			}

			w.profile.queries[kind][index*queryShapeBoundCount] = shapeBounds.Lower
			w.profile.queries[kind][index*queryShapeBoundCount+1] = shapeBounds.Upper
		}

		w.profile.queryTypes |= 1 << kind
	}

	if w.profile.queryTypes == 0 && !policy.AllowQueryIdle {
		return reasonQueryIdle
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
