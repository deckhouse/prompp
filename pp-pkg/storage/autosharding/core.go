package autosharding

import (
	"fmt"
	"time"
)

// confirmationMode selects query attribution and shape comparison for the caller's role.
type confirmationMode uint8

const (
	// confirmationExact compares every query class and its exposure exactly.
	confirmationExact confirmationMode = iota
	// confirmationObserveOnly permits the read-only query exceptions for two-to-one recommendations.
	confirmationObserveOnly
)

//
// observationResult
//

// observationResult carries optional diagnostics for a single observe-only sample.
type observationResult struct {
	estimateProfile *estimateProfile
	estimateAt      time.Time
	estimatedShards uint16
	reset           confirmationReset
	incompleteQuery queryIncompleteDiagnostic
	// skipAction delegates one direction to a different kernel without skipping window qualification.
	skipAction Action
	// windowStatus is empty while evidence is pending, qualified on success, or a short-window veto.
	windowStatus Reason
}

//
// confirmationReset
//

// confirmationReset describes which direction lost accumulated evidence and why.
// The zero value means no evidence was discarded.
type confirmationReset struct {
	direction    Action
	reason       Reason
	queryChanges queryShapeChanges
}

//
// completionScope
//

// completionScope identifies observations that can share a query completion baseline.
type completionScope struct {
	headID      string
	generation  uint64
	appendEpoch uint64
	policy      uint64
	profile     uint64
}

//
// Core
//

// Core is a single-owner, fixed-memory decision kernel with no I/O, goroutines or head publication.
// It retains one baseline and confirmation counters. All clock values share the append observer's origin.
// Actual publication history survives observation/profile resets and is never inferred from a proposal.
type Core struct {
	lastProfile      windowProfile
	up               uint32
	down             uint32
	strongUp         uint32
	haveProfile      bool
	mode             confirmationMode
	policy           Policy
	acceleration     AccelerationPolicy
	previous         Observation
	queryScope       completionScope
	queryScopeStart  int64
	lastNow          int64
	lastReshard      int64
	havePrevious     bool
	publicationKnown bool
}

// New constructs a neighbor-only kernel with explicit policy and a nonnegative startup timestamp.
// It copies policy, which must not be nil.
// Until actual publication history is supplied, startup begins a full minimum reshard interval.
func New(policy *Policy, startedAt int64) (*Core, error) {
	return newCore(policy, startedAt, confirmationExact)
}

// newCore constructs a kernel with the caller's confirmation comparison.
func newCore(policy *Policy, startedAt int64, mode confirmationMode) (*Core, error) {
	if err := policy.validate(); err != nil {
		return nil, fmt.Errorf("construct auto-sharding core: %w", err)
	}

	if startedAt < 0 {
		return nil, fmt.Errorf("%w: negative startup clock", ErrPolicy)
	}

	return &Core{
		mode: mode, policy: *policy, lastNow: startedAt, lastReshard: startedAt,
	}, nil
}

// NewAccelerated enables bounded non-neighbor proposals with explicit experimental thresholds.
// It does not install calibration data or grant access to head publication.
func NewAccelerated(policy *Policy, acceleration AccelerationPolicy, startedAt int64) (*Core, error) {
	if err := acceleration.validate(policy); err != nil {
		return nil, err
	}

	core, err := New(policy, startedAt)
	if err != nil {
		return nil, err
	}

	core.acceleration = acceleration

	return core, nil
}

// Observe consumes each qualified non-overlapping interval once and returns an intention.
// It does not modify input, which must not be nil.
// Candidate comparison is available through [Evaluator]; the kernel never publishes a head.
func (c *Core) Observe(input *Input) Decision {
	return c.trialObserve(input, c.qualifyTiming, nil, nil)
}

// trialObserve exposes qualified windows for observation and proposal baselines for the trial owner.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (c *Core) trialObserve(
	input *Input,
	qualifyTiming func(*Input) Reason,
	onProposal func(*Observation, *Decision),
	observed *observationResult,
) Decision {
	point := &input.Observation
	if input.Now < c.lastNow || input.ReadyAt < 0 ||
		(input.PublicationKnown && (input.LastReshardAt < 0 || input.LastReshardAt > input.Now)) {
		c.queryScope = completionScope{}
		return c.resetAndHold(input, reasonClock, observed)
	}

	c.lastNow = input.Now
	if input.PublicationKnown && (!c.publicationKnown || input.LastReshardAt > c.lastReshard) {
		c.lastReshard, c.publicationKnown = input.LastReshardAt, true
	}

	c.trackCompletionScope(input)
	switch reason := c.qualifyObservation(input); reason {
	case reasonQualified:
	case reasonDuplicate:
		return c.hold(input, reason)
	default:
		return c.resetAndHold(input, reason, observed)
	}

	measured, reason := c.measureWindow(input)
	switch reason {
	case reasonQualified:
	case reasonExposure, reasonQueryExposure:
		return c.hold(input, reason)
	default:
		if observed != nil && reason == reasonQueryIncomplete {
			observed.incompleteQuery = measured.incompleteQuery
		}
		return c.resetAndHold(input, reason, observed)
	}

	if observed != nil && observed.estimateProfile != nil {
		interval := estimateInterval{previous: &c.previous, current: point, window: &measured}
		observed.estimatedShards = observed.estimateProfile.estimate(&c.policy, observed.estimateAt, &interval)
	}

	decision := c.consumeWindow(input, &measured, observed)
	if decision.Action != Hold {
		decision = c.qualifyProposal(input, decision, qualifyTiming, observed)
	}

	if onProposal != nil && decision.Action != Hold {
		onProposal(&c.previous, &decision)
	}
	c.previous = *point

	return decision
}

// consumeWindow updates confirmations for a qualified window before checking proposal timing and backoff.
func (c *Core) consumeWindow(input *Input, measured *window, observed *observationResult) Decision {
	resourceReason := c.qualifyResources(input, measured)
	action := measured.appendAction
	if resourceReason != reasonQualified {
		action = Hold
	}

	var reset *confirmationReset
	if observed != nil {
		reset = &observed.reset
		observed.windowStatus = resourceReason
		if action == Increase {
			observed.windowStatus = reasonPressure
		}
	}

	if c.haveProfile {
		c.discardChangedShape(&measured.profile, input.Observation.Resource.Head().Shards, action, reset)
	}

	c.lastProfile, c.haveProfile = measured.profile, true
	if resourceReason != reasonQualified {
		c.haveProfile = false
		c.discardConfirmations(reset, resourceReason)

		return c.hold(input, resourceReason)
	}

	if observed != nil && action != Hold && action == observed.skipAction {
		c.discardConfirmations(reset, reasonDirectionChanged)

		return c.hold(input, reasonStable)
	}

	return c.candidate(input, measured, action, reset)
}

// qualifyProposal checks timing and backoff without consuming a streak on a transient hold.
func (c *Core) qualifyProposal(
	input *Input, decision Decision, qualifyTiming func(*Input) Reason, observed *observationResult,
) Decision {
	if reason := qualifyTiming(input); reason != reasonQualified {
		return c.hold(input, reason)
	}

	decision, reason := c.selectProbe(input, decision)
	switch reason {
	case reasonQualified:
		c.resetConfirmations()

		return decision
	case reasonClock:
		var reset *confirmationReset
		if observed != nil {
			observed.windowStatus = reasonClock
			reset = &observed.reset
		}

		c.haveProfile = false
		c.discardConfirmations(reset, reason)

		return c.hold(input, reason)
	default:
		return c.hold(input, reason)
	}
}

// measureWindow lets only an observe-only two-to-one window use query completions across boundaries.
func (c *Core) measureWindow(input *Input) (window, Reason) {
	point := &input.Observation
	measured, reason := measureObservationWindow(&c.previous, point, input.Now, &c.policy)
	completionEligible := c.queryScope.headID != ""
	if reason != reasonQualified {
		if reason == reasonExposure && completionEligible && c.inflightOverBudget(input) {
			return measured, reasonQueryInflightOverBudget
		}

		return measured, reason
	}

	measured.appendAction = measured.pressure(&c.policy)
	if completionEligible && measured.appendAction == Decrease {
		reason = c.qualifyCompletionWindow(input, &measured)
	} else {
		reason = measured.qualifyQueries(&c.previous, point, &c.policy)
	}

	return measured, reason
}

// qualifyCompletionWindow excludes cross-epoch completions and protects against an overdue active query.
func (c *Core) qualifyCompletionWindow(input *Input, measured *window) Reason {
	if c.previous.QueryFinishedAt < c.queryScopeStart {
		return reasonBaseline
	}
	if oldest, active := c.previous.Queries.OldestStarted(); active && oldest <= c.queryScopeStart {
		return reasonQueryEpochCarryover
	}

	measured.queryMode = queryByCompletion
	reason := measured.qualifyQueries(&c.previous, &input.Observation, &c.policy)
	if (reason == reasonQualified || reason == reasonQueryExposure) && c.inflightOverBudget(input) {
		return reasonQueryInflightOverBudget
	}

	return reason
}

// inflightOverBudget prevents fresh downscale evidence from hiding a slow, still running execution.
func (c *Core) inflightOverBudget(input *Input) bool {
	oldest, active := input.Observation.Queries.OldestStarted()

	return active && oldest <= input.Now && input.Now-oldest >= int64(c.policy.QueryP95)
}

// trackCompletionScope fixes the query cutoff at the first valid snapshot after an identity change.
func (c *Core) trackCompletionScope(input *Input) {
	if c.mode != confirmationObserveOnly {
		return
	}

	point := &input.Observation
	head := point.Resource.Head()
	eligible := point.Resource.Err() == nil && head.Shards == observeDownscaleSourceShards &&
		point.Epoch != 0 && point.Profile != 0
	if input.RotationPending || !eligible || !freshQueryBoundary(point, input.Now, &c.policy) {
		c.queryScope = completionScope{}

		return
	}

	scope := completionScope{
		headID:      head.ID,
		generation:  head.Generation,
		appendEpoch: head.Append.Load().HeadEpoch,
		policy:      point.Epoch,
		profile:     point.Profile,
	}
	if scope != c.queryScope {
		c.queryScope, c.queryScopeStart = scope, point.QueryFinishedAt
	}
}

// candidate advances directional confirmations and selects an in-bounds adjacent starting point.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
//revive:disable-next-line:function-length // this is a complex algorithm.
//revive:disable-next-line:cognitive-complexity // this is a complex algorithm.
func (c *Core) candidate(input *Input, measured *window, action Action, reset *confirmationReset) Decision {
	shards := input.Observation.Resource.Head().Shards
	reason := reasonQualified
	var target uint16

	switch action {
	case Hold:
		reason = reasonStable
		if measured.latency.Lower < float64(c.policy.AppendP95) &&
			measured.latency.Upper > float64(c.policy.AppendP95) ||
			measured.wait.Lower < float64(c.policy.WaitP95) && measured.wait.Upper > float64(c.policy.WaitP95) {
			reason = reasonLatencyUncertain
		}

		c.discardConfirmations(reset, reason)

		return c.hold(input, reason)
	case Increase:
		if c.down != 0 {
			c.discardConfirmations(reset, reasonDirectionChanged)
		}

		if c.up < c.policy.UpWindows {
			c.up++
		}

		c.observeStrongPressure(measured)

		if c.up < c.policy.UpWindows {
			return c.hold(input, reasonConfirmingUp)
		}

		if shards == c.policy.MaxShards {
			return c.hold(input, reasonUpper)
		}

		target, reason = shards+1, reasonPressure
	case Decrease:
		if c.up != 0 {
			c.discardConfirmations(reset, reasonDirectionChanged)
		}

		if c.down < max(c.policy.DownWindows, c.acceleration.CoarseDownWindows) {
			c.down++
		}

		if c.down < c.policy.DownWindows {
			return c.hold(input, reasonConfirmingDown)
		}

		if shards == c.policy.MinShards {
			return c.hold(input, reasonLower)
		}

		target, reason = shards-1, reasonHeadroom
	}

	return Decision{
		Action: action, Reason: reason, CurrentShards: shards, CandidateShards: target,
		QueriesObserved: measured.queriesObserved(),
	}
}

// hold preserves directional evidence and publication history.
func (*Core) hold(input *Input, reason Reason) Decision {
	return Decision{Reason: reason, CurrentShards: input.Observation.Resource.Head().Shards}
}

// observeStrongPressure counts consecutive windows whose lower p95 bound proves high append pressure.
func (c *Core) observeStrongPressure(measured *window) {
	if c.acceleration.MaxJump == 0 {
		return
	}

	if measured.latency.Lower < float64(c.acceleration.StrongAppendP95) {
		c.strongUp = 0

		return
	}

	if c.strongUp < c.policy.UpWindows {
		c.strongUp++
	}
}

// qualifyObservation checks control gates, baseline identity and replay eligibility before window formation.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (c *Core) qualifyObservation(input *Input) Reason {
	point := &input.Observation
	if input.PinnedShards != 0 {
		return reasonPinned
	}

	if input.RotationPending {
		return reasonPending
	}

	if point.Epoch == 0 {
		return reasonPolicy
	}

	if point.Profile == 0 {
		return reasonProfile
	}

	if point.Resource.Err() != nil {
		return reasonTelemetry
	}

	if !c.havePrevious {
		return reasonBaseline
	}

	if point.Epoch != c.previous.Epoch {
		return reasonPolicy
	}

	if point.Profile != c.previous.Profile {
		return reasonProfile
	}

	// Only an unchanged, fresh, error-free snapshot is a replay rather than new evidence.
	// Checking both errors first also makes value comparison safe for non-comparable error types.
	if point.Resource.Err() == nil && c.previous.Resource.Err() == nil &&
		*point == c.previous && input.Now >= point.Resource.ObservedAt() &&
		input.Now-point.Resource.ObservedAt() <= int64(c.policy.Window.MaxStaleness) {
		return reasonDuplicate
	}

	return reasonQualified
}

// qualifyResources checks actual shard bounds, current headroom and conservative append safety.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (c *Core) qualifyResources(input *Input, measured *window) Reason {
	if reason := qualifyHeadroom(&input.Observation.Resource, &c.policy); reason != reasonQualified {
		return reason
	}

	if measured.latency.Upper > float64(c.policy.AppendSafetyP95) {
		if measured.latency.Lower >= float64(c.policy.AppendSafetyP95) {
			return reasonSafety
		}

		return reasonSafetyUncertain
	}

	return reasonQualified
}

// qualifyTarget checks exact-target backoff after common timing guards.
func (c *Core) qualifyTarget(input *Input, target uint16) Reason {
	reason := reasonQualified
	for i := range input.Rejected {
		rejected := &input.Rejected[i]
		if rejected.Target != target || !rejected.matches(&input.Observation) {
			continue
		}

		if rejected.At < 0 || rejected.At > input.Now {
			return reasonClock
		}

		if !elapsed(input.Now, rejected.At, c.policy.Backoff) {
			reason = reasonBackoff
		}
	}

	return reason
}

// qualifyTiming checks actual publication spacing and external readiness for every probe.
func (c *Core) qualifyTiming(input *Input) Reason {
	if !elapsed(input.Now, c.lastReshard, c.policy.MinReshardInterval) {
		return reasonInterval
	}

	return qualifyCooldown(input)
}

// qualifyCooldown keeps evaluation cooldown separate from the minimum publication interval.
func qualifyCooldown(input *Input) Reason {
	if input.Now < input.ReadyAt {
		return reasonCooldown
	}

	return reasonQualified
}

// resetAndHold replaces the baseline and discards directional evidence without discarding publication history.
func (c *Core) resetAndHold(input *Input, reason Reason, observed *observationResult) Decision {
	c.previous, c.havePrevious, c.haveProfile = input.Observation, true, false
	var reset *confirmationReset
	if observed != nil {
		reset = &observed.reset
		observed.windowStatus = reason
	}

	c.discardConfirmations(reset, reason)

	return c.hold(input, reason)
}

// ignoredQueryTypes excludes sparse range evidence only during an observe-only two-to-one confirmation.
func (c *Core) ignoredQueryTypes(profile *windowProfile, shards uint16, action Action) uint8 {
	if c.mode == confirmationObserveOnly && c.down != 0 && action == Decrease &&
		shards == observeDownscaleSourceShards && profile.queryTypes&c.lastProfile.queryTypes&rangeQueryMask == 0 {
		return rangeQueryMask
	}

	return 0
}

// discardChangedShape resets incomparable windows and records only shape changes that contributed to the reset.
func (c *Core) discardChangedShape(profile *windowProfile, shards uint16, action Action, reset *confirmationReset) {
	ignored := c.ignoredQueryTypes(profile, shards, action)
	reason := profile.shapeChange(&c.lastProfile, ignored)
	if reason == reasonQualified {
		return
	}

	c.discardConfirmations(reset, reason)
	if reset == nil || reset.direction == Hold {
		return
	}

	switch reason {
	case reasonQueryShapeChanged, reasonAppendAndQueryShapeChanged:
		reset.queryChanges = profile.queryChanges(&c.lastProfile, ignored)
	}
}

// discardConfirmations records the first loss of existing evidence within the sample, then resets it.
func (c *Core) discardConfirmations(reset *confirmationReset, reason Reason) {
	if reset != nil && reset.direction == Hold {
		switch {
		case c.up != 0:
			*reset = confirmationReset{direction: Increase, reason: reason}
		case c.down != 0:
			*reset = confirmationReset{direction: Decrease, reason: reason}
		}
	}

	c.resetConfirmations()
}

// resetConfirmations discards directional evidence without changing the actual publication clock.
func (c *Core) resetConfirmations() {
	c.up, c.down, c.strongUp = 0, 0, 0
}

// elapsed compares nonnegative monotonic timestamps without constructing an overflowing deadline.
func elapsed(now, before int64, duration time.Duration) bool {
	return now >= before && now-before >= int64(duration)
}
