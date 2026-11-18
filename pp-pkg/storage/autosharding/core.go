package autosharding

import (
	"fmt"
	"time"
)

// Core is a single-owner, fixed-memory decision kernel with no I/O, goroutines or head publication.
// It retains one baseline and confirmation counters. All clock values share the append observer's origin.
// Actual publication history survives observation/profile resets and is never inferred from a proposal.
type Core struct {
	policy           Policy
	previous         Observation
	lastProfile      windowProfile
	up               uint32
	down             uint32
	lastNow          int64
	lastReshard      int64
	havePrevious     bool
	haveProfile      bool
	publicationKnown bool
}

// New constructs a kernel with explicit policy and a nonnegative startup timestamp.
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

// Observe consumes each qualified non-overlapping interval once and returns an intention.
// It does not modify input, which must not be nil.
// Warmup, candidate evaluation, relative query guards, reservations and application belong to the later owner.
//
//revive:disable-next-line:function-length // this is a complex algorithm.
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (c *Core) Observe(input *Input) Decision {
	point := &input.Observation
	if input.Now < c.lastNow || input.ReadyAt < 0 ||
		(input.PublicationKnown && (input.LastReshardAt < 0 || input.LastReshardAt > input.Now)) {
		return c.resetAndHold(input, reasonClock)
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
		return c.resetAndHold(input, reason)
	}

	measured, reason := newWindow(&c.previous, point, input.Now, &c.policy)
	switch reason {
	case reasonQualified:
	case reasonExposure, reasonQueryExposure:
		return c.hold(input, reason)
	default:
		return c.resetAndHold(input, reason)
	}

	if c.haveProfile && measured.profile != c.lastProfile {
		c.up, c.down = 0, 0
	}

	c.previous, c.lastProfile, c.haveProfile = *point, measured.profile, true
	if reason := c.qualifyResources(input, &measured); reason != reasonQualified {
		return c.resetAndHold(input, reason)
	}

	decision := c.candidate(input, &measured)
	if decision.Action == Hold {
		return decision
	}

	switch reason := c.qualifyProposal(input, decision.CandidateShards); reason {
	case reasonQualified:
		c.up, c.down = 0, 0

		return decision
	case reasonClock:
		return c.resetAndHold(input, reason)
	default:
		return c.hold(input, reason)
	}
}

// candidate advances directional confirmations and selects an in-bounds neighboring shard count.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
//revive:disable-next-line:function-length // this is a complex algorithm.
func (c *Core) candidate(input *Input, measured *window) Decision {
	shards := input.Observation.Resource.Head().Shards
	action := measured.pressure(&c.policy)
	reason := reasonQualified
	var target uint16

	switch action {
	case Hold:
		c.up, c.down = 0, 0

		if measured.latency.Lower < float64(c.policy.AppendP95) &&
			measured.latency.Upper > float64(c.policy.AppendP95) ||
			measured.wait.Lower < float64(c.policy.WaitP95) && measured.wait.Upper > float64(c.policy.WaitP95) {
			return c.hold(input, reasonLatencyUncertain)
		}

		return c.hold(input, reasonStable)
	case Increase:
		c.down = 0
		if c.up < c.policy.UpWindows {
			c.up++
		}

		if c.up < c.policy.UpWindows {
			return c.hold(input, reasonConfirming)
		}

		if shards == c.policy.MaxShards {
			return c.hold(input, reasonUpper)
		}

		target, reason = shards+1, reasonPressure
	case Decrease:
		c.up = 0
		if c.down < c.policy.DownWindows {
			c.down++
		}

		if c.down < c.policy.DownWindows {
			return c.hold(input, reasonConfirming)
		}

		if shards == c.policy.MinShards {
			return c.hold(input, reasonLower)
		}

		target, reason = shards-1, reasonHeadroom
	}

	return Decision{
		Action: action, Reason: reason, CurrentShards: shards, CandidateShards: target,
		QueriesObserved: measured.profile.queryTypes != 0,
	}
}

// hold preserves directional evidence and publication history.
func (*Core) hold(input *Input, reason Reason) Decision {
	return Decision{Reason: reason, CurrentShards: input.Observation.Resource.Head().Shards}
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

// qualifyProposal checks publication spacing, external readiness and comparable candidate rejections.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (c *Core) qualifyProposal(input *Input, target uint16) Reason {
	if !elapsed(input.Now, c.lastReshard, c.policy.MinReshardInterval) {
		return reasonInterval
	}

	if input.Now < input.ReadyAt {
		return reasonCooldown
	}

	point := &input.Observation
	budget := point.Resource.Process().Budget
	for _, rejected := range input.Rejected {
		if rejected.Target != target || rejected.Epoch != point.Epoch ||
			rejected.Profile != point.Profile || rejected.CPU != budget {
			continue
		}

		if rejected.At < 0 || rejected.At > input.Now {
			return reasonClock
		}

		if !elapsed(input.Now, rejected.At, c.policy.Backoff) {
			return reasonBackoff
		}
	}

	return reasonQualified
}

// qualifyResources checks actual shard bounds, current headroom and conservative append safety.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (c *Core) qualifyResources(input *Input, measured *window) Reason {
	head, process := input.Observation.Resource.Head(), input.Observation.Resource.Process()
	if head.Shards < c.policy.MinShards || head.Shards > c.policy.MaxShards {
		return reasonBounds
	}

	if process.RSSBytes > c.policy.MaxRSSBytes || process.MemoryAvailableBytes < c.policy.MinAvailableBytes ||
		process.OpenFDs > process.MaxFDs || process.MaxFDs-process.OpenFDs < c.policy.MinFreeFDs ||
		head.RetainedHeads < 0 || head.RetainedHeads > c.policy.MaxRetainedHeads {
		return reasonResource
	}

	if measured.latency.Upper > float64(c.policy.AppendSafetyP95) {
		if measured.latency.Lower >= float64(c.policy.AppendSafetyP95) {
			return reasonSafety
		}

		return reasonSafetyUncertain
	}

	return reasonQualified
}

// resetAndHold replaces the baseline and discards directional evidence without discarding publication history.
func (c *Core) resetAndHold(input *Input, reason Reason) Decision {
	c.previous, c.havePrevious, c.haveProfile = input.Observation, true, false
	c.up, c.down = 0, 0

	return c.hold(input, reason)
}

// elapsed compares nonnegative monotonic timestamps without constructing an overflowing deadline.
func elapsed(now, before int64, duration time.Duration) bool {
	return now >= before && now-before >= int64(duration)
}
