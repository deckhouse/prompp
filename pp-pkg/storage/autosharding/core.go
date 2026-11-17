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
// Until actual publication history is supplied, startup begins a full minimum reshard interval.
func New(policy Policy, startedAt int64) (*Core, error) {
	if err := policy.validate(); err != nil {
		return nil, fmt.Errorf("construct auto-sharding core: %w", err)
	}

	if startedAt < 0 {
		return nil, fmt.Errorf("%w: negative startup clock", ErrPolicy)
	}

	return &Core{policy: policy, lastNow: startedAt, lastReshard: startedAt}, nil
}

// Observe consumes each qualified non-overlapping interval once and returns an intention.
// Warmup, candidate evaluation, relative query guards, reservations and application belong to the later owner.
func (c *Core) Observe(input Input) Decision {
	point := &input.Observation
	if input.Now < c.lastNow || input.ReadyAt < 0 ||
		(input.PublicationKnown && (input.LastReshardAt < 0 || input.LastReshardAt > input.Now)) {
		return c.hold(&input, reasonClock, true)
	}

	c.lastNow = input.Now
	if input.PublicationKnown && (!c.publicationKnown || input.LastReshardAt > c.lastReshard) {
		c.lastReshard, c.publicationKnown = input.LastReshardAt, true
	}

	if input.PinnedShards != 0 {
		return c.hold(&input, reasonPinned, true)
	}

	if input.RotationPending {
		return c.hold(&input, reasonPending, true)
	}

	if point.Epoch == 0 {
		return c.hold(&input, reasonPolicy, true)
	}

	if point.Profile == 0 {
		return c.hold(&input, reasonProfile, true)
	}

	if !c.havePrevious {
		return c.hold(&input, reasonBaseline, true)
	}

	if point.Epoch != c.previous.Epoch {
		return c.hold(&input, reasonPolicy, true)
	}

	if point.Profile != c.previous.Profile {
		return c.hold(&input, reasonProfile, true)
	}

	// Only an unchanged, fresh, error-free snapshot is a replay rather than new evidence.
	// Checking both errors first also makes value comparison safe for non-comparable error types.
	if point.Resource.Err() == nil && c.previous.Resource.Err() == nil &&
		*point == c.previous && input.Now >= point.Resource.ObservedAt() &&
		input.Now-point.Resource.ObservedAt() <= int64(c.policy.Window.MaxStaleness) {
		return c.hold(&input, reasonDuplicate, false)
	}

	measured, reason := newWindow(c.previous, *point, input.Now, &c.policy)
	if reason != reasonQualified {
		return c.hold(&input, reason, reason != reasonExposure && reason != reasonQueryExposure)
	}

	if c.haveProfile && measured.profile != c.lastProfile {
		c.up, c.down = 0, 0
	}

	c.previous, c.lastProfile, c.haveProfile = *point, measured.profile, true
	head, process := point.Resource.Head(), point.Resource.Process()
	if head.Shards < c.policy.MinShards || head.Shards > c.policy.MaxShards {
		return c.hold(&input, reasonBounds, true)
	}

	if process.RSSBytes > c.policy.MaxRSSBytes || process.MemoryAvailableBytes < c.policy.MinAvailableBytes ||
		process.OpenFDs > process.MaxFDs || process.MaxFDs-process.OpenFDs < c.policy.MinFreeFDs ||
		head.RetainedHeads < 0 || head.RetainedHeads > c.policy.MaxRetainedHeads {
		return c.hold(&input, reasonResource, true)
	}

	if measured.latency.Upper > float64(c.policy.AppendSafetyP95) {
		if measured.latency.Lower >= float64(c.policy.AppendSafetyP95) {
			return c.hold(&input, reasonSafety, true)
		}

		return c.hold(&input, reasonSafetyUncertain, true)
	}

	action := measured.pressure(&c.policy)
	var target uint16

	switch action {
	case Hold:
		c.up, c.down = 0, 0

		if measured.latency.Lower < float64(c.policy.AppendP95) &&
			measured.latency.Upper > float64(c.policy.AppendP95) ||
			measured.wait.Lower < float64(c.policy.WaitP95) && measured.wait.Upper > float64(c.policy.WaitP95) {
			return c.hold(&input, reasonLatencyUncertain, false)
		}

		return c.hold(&input, reasonStable, false)
	case Increase:
		c.down = 0
		if c.up < c.policy.UpWindows {
			c.up++
		}

		if c.up < c.policy.UpWindows {
			return c.hold(&input, reasonConfirming, false)
		}

		if head.Shards == c.policy.MaxShards {
			return c.hold(&input, reasonUpper, false)
		}

		target, reason = head.Shards+1, reasonPressure
	case Decrease:
		c.up = 0
		if c.down < c.policy.DownWindows {
			c.down++
		}

		if c.down < c.policy.DownWindows {
			return c.hold(&input, reasonConfirming, false)
		}

		if head.Shards == c.policy.MinShards {
			return c.hold(&input, reasonLower, false)
		}

		target, reason = head.Shards-1, reasonHeadroom
	}

	if !elapsed(input.Now, c.lastReshard, c.policy.MinReshardInterval) {
		return c.hold(&input, reasonInterval, false)
	}

	if input.Now < input.ReadyAt {
		return c.hold(&input, reasonCooldown, false)
	}

	for _, rejected := range input.Rejected {
		if rejected.Target != target || rejected.Epoch != point.Epoch ||
			rejected.Profile != point.Profile || rejected.CPU != process.Budget {
			continue
		}

		if rejected.At < 0 || rejected.At > input.Now {
			return c.hold(&input, reasonClock, true)
		}

		if !elapsed(input.Now, rejected.At, c.policy.Backoff) {
			return c.hold(&input, reasonBackoff, false)
		}
	}

	c.up, c.down = 0, 0

	return Decision{
		Action: action, Reason: reason, CurrentShards: head.Shards, CandidateShards: target,
		QueriesObserved: measured.profile.queryTypes != 0,
	}
}

// hold optionally discards directional evidence without discarding publication history.
func (c *Core) hold(input *Input, reason Reason, reset bool) Decision {
	if reset {
		c.previous, c.havePrevious, c.haveProfile = input.Observation, true, false
		c.up, c.down = 0, 0
	}

	return Decision{Reason: reason, CurrentShards: input.Observation.Resource.Head().Shards}
}

// elapsed compares nonnegative monotonic timestamps without constructing an overflowing deadline.
func elapsed(now, before int64, duration time.Duration) bool {
	return now >= before && now-before >= int64(duration)
}
