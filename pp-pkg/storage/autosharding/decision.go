package autosharding

//
// Action
//

// Action describes an intention, never an applied transition.
type Action uint8

const (
	// Hold leaves the shard count unchanged without proposing a candidate.
	Hold Action = iota
	// Increase proposes a larger integer shard count.
	Increase
	// Decrease proposes a smaller integer shard count.
	Decrease
)

//
// Reason
//

// Reason is a bounded explanation, including the existing resource window qualification labels.
type Reason string

const (
	// reasonQualified identifies a successfully qualified window.
	reasonQualified Reason = "qualified"
	// reasonTelemetry preserves failed probes as unavailable, including the first baseline.
	reasonTelemetry Reason = "telemetry_unavailable"
	// reasonExposure retains the baseline while accumulating a short or lightly exposed window.
	reasonExposure Reason = "insufficient_exposure"
	// reasonShortWindow blocks a downscale proposal without a fresh qualified short window.
	reasonShortWindow Reason = "short_window_unqualified"
	// reasonBaseline requests an initial observation before forming a window.
	reasonBaseline Reason = "baseline"
	// reasonPinned preserves the explicit manual shard count.
	reasonPinned Reason = "pinned"
	// reasonPending prevents proposals during another rotation.
	reasonPending Reason = "rotation_pending"
	// reasonClock rejects a reversed or invalid control clock.
	reasonClock Reason = "clock_changed"
	// reasonPolicy rejects windows crossing a policy epoch.
	reasonPolicy Reason = "policy_changed"
	// reasonProfile rejects windows crossing an external profile identity.
	reasonProfile Reason = "profile_changed"
	// reasonDuplicate prevents repeated observations from manufacturing confirmations.
	reasonDuplicate Reason = "duplicate_observation"
	// reasonQueryTiming rejects stale or skewed query snapshots.
	reasonQueryTiming Reason = "query_timing"
	// reasonAppendTiming rejects cached append data under a fresh resource probe timestamp.
	reasonAppendTiming Reason = "append_timing"
	// reasonQueryIncomplete preserves unfinished or unsuccessful query outcomes.
	reasonQueryIncomplete Reason = "query_incomplete"
	// reasonQueryInflightOverBudget blocks observe-only downscale while a running query has reached the budget.
	reasonQueryInflightOverBudget Reason = "query_inflight_over_budget"
	// reasonQueryEpochCarryover rejects completions of queries carried into a new observation scope.
	reasonQueryEpochCarryover Reason = "query_epoch_carryover"
	// reasonQueryProfile rejects executions with an unknown query type.
	reasonQueryProfile Reason = "query_profile_unknown"
	// reasonQueryExposure requests enough completed queries of every observed type.
	reasonQueryExposure Reason = "query_exposure"
	// reasonQueryIdle blocks unobserved query latency unless explicitly permitted.
	reasonQueryIdle Reason = "query_unobserved"
	// reasonQueryBudget reports a proven absolute query latency violation.
	reasonQueryBudget Reason = "query_budget"
	// reasonQueryUncertain preserves a percentile bucket straddling the query budget.
	reasonQueryUncertain Reason = "query_budget_uncertain"
	// reasonHistogram rejects a reset or unavailable append distribution.
	reasonHistogram Reason = "append_distribution_unavailable"
	// reasonResource reports insufficient current process/head headroom.
	reasonResource Reason = "resource_headroom"
	// reasonBounds reports an actual shard count outside the explicit policy.
	reasonBounds Reason = "outside_shard_bounds"
	// reasonSafety leaves proven hard safety violations to the transition owner's safety path.
	reasonSafety Reason = "append_safety"
	// reasonSafetyUncertain refuses to prove safety from a bucket straddling its ceiling.
	reasonSafetyUncertain Reason = "append_safety_uncertain"
	// reasonLatencyUncertain refuses to infer pressure from a bucket straddling its threshold.
	reasonLatencyUncertain Reason = "append_budget_uncertain"
	// reasonStable keeps the current count without qualified directional evidence.
	reasonStable Reason = "within_hysteresis"
	// reasonConfirmingUp requests more consecutive windows with qualified append pressure.
	reasonConfirmingUp Reason = "confirming_up"
	// reasonConfirmingDown requests more consecutive windows with qualified spare capacity.
	reasonConfirmingDown Reason = "confirming_down"
	// reasonDirectionChanged discards evidence for the opposite direction.
	reasonDirectionChanged Reason = "direction_changed"
	// reasonAppendShapeChanged identifies a change in append input size only.
	reasonAppendShapeChanged Reason = "append_shape_changed"
	// reasonQueryShapeChanged identifies a change in PromQL query shape only.
	reasonQueryShapeChanged Reason = "query_shape_changed"
	// reasonAppendAndQueryShapeChanged identifies a change in both shapes within the same window.
	reasonAppendAndQueryShapeChanged Reason = "append_and_query_shape_changed"
	// reasonUpper preserves the upper bound without overflowing uint16.
	reasonUpper Reason = "upper_shard_bound"
	// reasonLower preserves the lower bound without unsigned underflow.
	reasonLower Reason = "lower_shard_bound"
	// reasonInterval preserves the minimum interval after an actual publication or startup.
	reasonInterval Reason = "minimum_interval"
	// reasonCooldown waits for external warmup/cleanup/cooldown completion.
	reasonCooldown Reason = "cooldown"
	// reasonBackoff blocks the same rejected candidate under a comparable profile.
	reasonBackoff Reason = "candidate_backoff"
	// reasonPressure proposes a larger count after sustained pressure.
	reasonPressure Reason = "append_pressure"
	// reasonHeadroom proposes a smaller count after sustained spare capacity.
	reasonHeadroom Reason = "downscale_headroom"
	// reasonProfileHint marks a bounded proposal from a current calibrated profile.
	reasonProfileHint Reason = "profile_hint"
	// reasonGeometricUp marks an accelerated proposal after evaluated upward progress.
	reasonGeometricUp Reason = "geometric_up"
	// reasonCoarseDown marks a bounded halving proposal after sustained reserve.
	reasonCoarseDown Reason = "coarse_down"
)

//
// Decision
//

// Decision reports actual shards and an optional candidate; CandidateShards is zero for Hold.
// For a non-Hold decision, QueriesObserved=false denotes permitted missing exposure, not a passed latency guard.
// A non-Hold result still requires admission, publication acknowledgement and post-transition evaluation.
type Decision struct {
	Reason          Reason
	CurrentShards   uint16
	CandidateShards uint16
	Action          Action
	QueriesObserved bool
}
