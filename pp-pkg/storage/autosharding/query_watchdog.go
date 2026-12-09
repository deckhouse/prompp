package autosharding

import (
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/query"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/resource"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
)

// queryWatchdog follows one idle publication without retaining a keeper lease or resource budget.
// The append baseline is evidence for a possible return, not proof that the previous count is safe.
type queryWatchdog struct {
	baselineBefore  resource.Snapshot
	baselineAfter   resource.Snapshot
	baselineNow     int64
	baselineQueries window
	baselineProfile uint64
	previousShards  uint16
	shards          uint16
	seen            uint8
	relativeBreach  uint8
	epoch           uint64
	publication     uint64
	before          query.Snapshot
	started         int64
	finished        int64
	head            services.RotationHead
	queryProfile    uint64
	appendBefore    resource.Snapshot
	appendHead      services.RotationHead
	appendProfile   uint64
	breach          Reason
	intervalBreach  Reason
}

// checkClasses requires exposure for all seen classes; a proven breach is not masked by a sparse class.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (w *queryWatchdog) checkClasses(
	current *query.Snapshot,
	duration float64,
	policy *EvaluationPolicy,
) (Reason, bool) {
	if w.seen == 0 {
		return reasonQueryIdle, true
	}

	reason := reasonQualified
	var rebase bool
	measured := window{duration: duration}
	for kind := range query.TypeCount {
		if w.seen&(1<<kind) == 0 {
			continue
		}

		before, after := w.before.Profile(kind), current.Profile(kind)
		result, reset := checkWatchdogClass(kind, &before, &after, &policy.Core)
		if result == reasonQualified && (w.baselineQueries.profile.queryTypes|w.relativeBreach)&(1<<kind) != 0 {
			result = w.checkRelativeClass(&measured, kind, &before, &after, policy)
		}

		if queryBreach(result) {
			return result, true
		}

		if reason == reasonQualified || reason == reasonQueryExposure && result != reasonQualified {
			reason = result
		}

		rebase = rebase || reset
	}

	return reason, rebase
}

// checkRelativeClass uses only comparable query classes from the pre-publication reference.
func (w *queryWatchdog) checkRelativeClass(
	measured *window,
	kind query.Type,
	before, after *query.Profile,
	policy *EvaluationPolicy,
) Reason {
	if reason, _ := measured.measureQueryClass(kind, before, after, &policy.Core); reason != reasonQualified {
		return reason
	}

	baseline := &w.baselineQueries
	if !comparableQueryClass(baseline, measured, kind, policy.MaxRateDriftPct) {
		if w.relativeBreach&(1<<kind) != 0 {
			return reasonTrialQueryUncertain
		}

		return reasonQualified
	}

	reason := checkRelativeQueryLatency(
		baseline.queryLatency[kind],
		measured.queryLatency[kind],
		policy.MaxQueryRegressionPct,
	)
	switch reason {
	case reasonTrialQueryRegression:
		w.relativeBreach |= 1 << kind
	case reasonQualified:
		w.relativeBreach &^= 1 << kind
	}

	return reason
}

// observe checks fresh query windows independently of append exposure and preserves sparse classes across rebases.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (w *queryWatchdog) observe(
	point *Observation,
	head services.RotationHead,
	now int64,
	policy *EvaluationPolicy,
) Reason {
	started := point.QueryStartedAt
	if !freshQueryBoundary(point, now, &policy.Core) || started < w.finished {
		return reasonQueryTiming
	}

	w.observeClasses(&point.Queries)
	age := started - w.started
	if head != w.head || point.Profile != w.queryProfile || age > int64(policy.Core.Window.MaxDuration) {
		w.setBoundary(point, head)

		return reasonQueryExposure
	}

	if age < int64(policy.Core.Window.MinDuration) {
		return reasonQueryExposure
	}

	if now-w.baselineAfter.ObservedAt() > int64(policy.MaxBaselineAge) || point.Profile != w.baselineProfile {
		w.baselineQueries.profile.queryTypes = 0
	}

	reason, rebase := w.checkClasses(&point.Queries, float64(age), policy)
	if rebase || age == int64(policy.Core.Window.MaxDuration) {
		w.setBoundary(point, head)
	}

	return reason
}

// observeClasses remembers activity even when a head boundary prevents counting its latency.
func (w *queryWatchdog) observeClasses(current *query.Snapshot) {
	for kind := range query.TypeCount {
		before, after := w.before.Profile(kind), current.Profile(kind)
		if after.Started() > before.Started() || after.Inflight() != 0 {
			w.seen |= 1 << kind
		}
	}
}

// setBoundary starts the next query window without forgetting that queries returned.
func (w *queryWatchdog) setBoundary(point *Observation, head services.RotationHead) {
	w.before = point.Queries
	w.started, w.finished, w.head = point.QueryStartedAt, point.QueryFinishedAt, head
	w.queryProfile = point.Profile
}

// trackAppend keeps a bounded append boundary independently of query timing, activity or qualification.
func (w *queryWatchdog) trackAppend(point *Observation, head services.RotationHead, policy *Policy) {
	current := &point.Resource
	appendSnapshot := current.Head().Append
	load := appendSnapshot.Load()
	observed := load.HeadEpoch != 0 && load.HeadID == head.ID && load.Generation == head.Generation
	if !observed || !validAppendBoundary(current, policy) {
		w.appendHead = services.RotationHead{}

		return
	}

	expired := current.ObservedAt()-w.appendBefore.ObservedAt() > int64(policy.Window.MaxDuration)
	if w.appendHead != head || w.appendProfile != point.Profile || expired {
		w.appendBefore, w.appendHead, w.appendProfile = *current, head, point.Profile
	}
}

// checkWatchdogClass separates missing exposure from completed failures and histogram evidence.
func checkWatchdogClass(kind query.Type, before, after *query.Profile, policy *Policy) (Reason, bool) {
	if watchdogCountersReset(before, after) {
		return reasonQueryIncomplete, true
	}

	if after.Failed() > before.Failed() || after.Canceled() > before.Canceled() {
		return reasonTrialQueries, true
	}

	if before.Inflight() != 0 || after.Inflight() != 0 {
		return reasonQueryIncomplete, before.Inflight() != 0 && after.Inflight() == 0
	}

	completed := after.Completed() - before.Completed()
	if after.Started()-before.Started() != completed {
		return reasonQueryIncomplete, true
	}

	if kind == query.Unknown {
		return reasonQueryProfile, false
	}

	if completed < policy.MinQueryCalls {
		return reasonQueryExposure, false
	}

	_, reason := qualifyQueryLatency(before, after, completed, policy)

	return reason, reason == reasonQueryIncomplete
}

// freshQueryBoundary checks that the watchdog can use this query sample as a fresh boundary.
func freshQueryBoundary(point *Observation, now int64, policy *Policy) bool {
	started, finished := point.QueryStartedAt, point.QueryFinishedAt

	return started >= 0 && started <= finished && finished <= now &&
		finished-started <= int64(policy.MaxQuerySkew) && now-started <= int64(policy.Window.MaxStaleness)
}

// watchdogCountersReset rejects inconsistent input before outcome deltas are interpreted as new failures.
func watchdogCountersReset(before, after *query.Profile) bool {
	return after.Started() < before.Started() || after.Completed() < before.Completed() ||
		after.Failed() < before.Failed() || after.Canceled() < before.Canceled()
}
