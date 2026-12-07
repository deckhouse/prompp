package autosharding

import (
	"fmt"
	"time"
)

// observationResult carries optional diagnostics for a single observe-only sample.
type observationResult struct {
	estimateProfile *estimateProfile
	estimateAt      time.Time
	estimatedShards uint16
	reset           confirmationReset
}

// confirmationReset describes which direction lost accumulated evidence and why.
// The zero value means no evidence was discarded.
type confirmationReset struct {
	direction Action
	reason    Reason
}

// Core is a single-owner, fixed-memory decision kernel with no I/O, goroutines or head publication.
// It retains one baseline and confirmation counters. All clock values share the append observer's origin.
// Actual publication history survives observation/profile resets and is never inferred from a proposal.
type Core struct {
	policy           Policy
	acceleration     AccelerationPolicy
	previous         Observation
	lastProfile      windowProfile
	lastNow          int64
	lastReshard      int64
	up               uint32
	down             uint32
	strongUp         uint32
	havePrevious     bool
	haveProfile      bool
	publicationKnown bool
}

// New constructs a neighbor-only kernel with explicit policy and a nonnegative startup timestamp.
// It copies policy, which must not be nil.
// Until actual publication history is supplied, startup begins a full minimum reshard interval.
func New(policy *Policy, startedAt int64) (*Core, error) {
	if err := policy.validate(); err != nil {
		return nil, fmt.Errorf("construct auto-sharding core: %w", err)
	}

	if startedAt < 0 {
		return nil, fmt.Errorf("%w: negative startup clock", ErrPolicy)
	}

	return &Core{policy: *policy, lastNow: startedAt, lastReshard: startedAt}, nil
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
		return c.resetAndHold(input, reasonClock, observed)
	}

	c.lastNow = input.Now
	if input.PublicationKnown && (!c.publicationKnown || input.LastReshardAt > c.lastReshard) {
		c.lastReshard, c.publicationKnown = input.LastReshardAt, true
	}

	switch reason := c.qualifyObservation(input); reason {
	case reasonQualified:
	case reasonDuplicate:
		return c.hold(input, reason)
	default:
		return c.resetAndHold(input, reason, observed)
	}

	measured, reason := newWindow(&c.previous, point, input.Now, &c.policy)
	switch reason {
	case reasonQualified:
	case reasonExposure, reasonQueryExposure:
		return c.hold(input, reason)
	default:
		return c.resetAndHold(input, reason, observed)
	}

	if observed != nil && observed.estimateProfile != nil {
		interval := estimateInterval{previous: &c.previous, current: point, window: &measured}
		observed.estimatedShards = observed.estimateProfile.estimate(&c.policy, observed.estimateAt, &interval)
	}

	decision := c.consumeWindow(input, &measured, qualifyTiming, observed)
	if onProposal != nil && decision.Action != Hold {
		onProposal(&c.previous, &decision)
	}
	c.previous = *point

	return decision
}

// consumeWindow updates confirmations and selects a probe without overwriting the baseline.
func (c *Core) consumeWindow(
	input *Input, measured *window, qualifyTiming func(*Input) Reason, observed *observationResult,
) Decision {
	if c.haveProfile {
		if reason := measured.profile.shapeChange(&c.lastProfile); reason != reasonQualified {
			c.discardConfirmations(observed, reason)
		}
	}

	c.lastProfile, c.haveProfile = measured.profile, true
	if reason := c.qualifyResources(input, measured); reason != reasonQualified {
		return c.resetAndHold(input, reason, observed)
	}

	decision := c.candidate(input, measured, observed)
	if decision.Action == Hold {
		return decision
	}

	if reason := qualifyTiming(input); reason != reasonQualified {
		return c.hold(input, reason)
	}

	decision, reason := c.selectProbe(input, decision)
	switch reason {
	case reasonQualified:
		c.resetConfirmations()

		return decision
	case reasonClock:
		return c.resetAndHold(input, reason, observed)
	default:
		return c.hold(input, reason)
	}
}

// candidate advances directional confirmations and selects an in-bounds adjacent starting point.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
//revive:disable-next-line:function-length // this is a complex algorithm.
//revive:disable-next-line:cognitive-complexity // this is a complex algorithm.
func (c *Core) candidate(input *Input, measured *window, observed *observationResult) Decision {
	shards := input.Observation.Resource.Head().Shards
	action := measured.pressure(&c.policy)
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

		c.discardConfirmations(observed, reason)

		return c.hold(input, reason)
	case Increase:
		if c.down != 0 {
			c.discardConfirmations(observed, reasonDirectionChanged)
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
			c.discardConfirmations(observed, reasonDirectionChanged)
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
	c.discardConfirmations(observed, reason)

	return c.hold(input, reason)
}

// discardConfirmations records the first loss of existing evidence within the sample, then resets it.
func (c *Core) discardConfirmations(observed *observationResult, reason Reason) {
	if observed != nil && observed.reset.direction == Hold {
		switch {
		case c.up != 0:
			observed.reset = confirmationReset{direction: Increase, reason: reason}
		case c.down != 0:
			observed.reset = confirmationReset{direction: Decrease, reason: reason}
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
