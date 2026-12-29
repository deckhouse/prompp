package autosharding

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

const (
	// accelerationTestStrongExecute puts append p95 above the strong threshold and below the safety ceiling.
	accelerationTestStrongExecute = 200 * time.Millisecond
	// accelerationTestDifferentPolicy names cases where feedback belongs to another policy epoch.
	accelerationTestDifferentPolicy = "different policy"
	// accelerationTestDifferentWorkload names cases where feedback belongs to another workload profile.
	accelerationTestDifferentWorkload = "different workload"
	// accelerationTestDifferentCPU names cases where feedback belongs to a different CPU budget.
	accelerationTestDifferentCPU = "different cpu"
)

// AccelerationSuite drives accelerated proposals with fake-clock telemetry and explicit trial feedback.
type AccelerationSuite struct {
	suite.Suite
	acceleration AccelerationPolicy
}

func TestAccelerationSuite(t *testing.T) {
	suite.Run(t, new(AccelerationSuite))
}

func (s *AccelerationSuite) SetupTest() {
	s.acceleration = AccelerationPolicy{
		MaxJump:             4,
		StrongAppendP95:     128 * time.Millisecond,
		MinAcceptedUpscales: 2,
		CoarseDownWindows:   4,
	}
}

func (s *AccelerationSuite) TestCoarseDownWaitsForLongerHeadroom() {
	cases := []struct {
		name      string
		shards    uint16
		minimum   uint16
		candidate uint16
		reason    Reason
		windows   uint32
	}{
		{name: "odd count rounds down", shards: 7, minimum: 1, candidate: 3, reason: reasonCoarseDown, windows: 4},
		{name: "minimum clips half", shards: 7, minimum: 4, candidate: 4, reason: reasonCoarseDown, windows: 4},
		{name: "half is already adjacent", shards: 2, minimum: 1, candidate: 1, reason: reasonHeadroom, windows: 3},
		{name: "half exceeds jump limit", shards: 9, minimum: 1, candidate: 8, reason: reasonHeadroom, windows: 3},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			f.head.Shards, f.policy.MinShards = tc.shards, tc.minimum
			s.start(f, s.acceleration)

			// Act
			for range tc.windows - 1 {
				s.assertHold(f.low(), reasonConfirmingDown, tc.shards)
			}

			got := f.low()

			// Assert
			s.assertProposal(f, got, tc.reason, tc.candidate)
		})
	}
}

func (s *AccelerationSuite) TestGeometricDoublesActualDeltaAndClipsBeforeNarrowing() {
	cases := []struct {
		name      string
		previous  uint16
		current   uint16
		maxJump   uint16
		maxShards uint16
		candidate uint16
	}{
		{
			name:     "doubles the last actual delta rather than the shard count",
			previous: 4, current: 6, maxJump: 8, maxShards: 64, candidate: 10,
		},
		{
			name:     "clips to maximum jump",
			previous: 10, current: 12, maxJump: 2, maxShards: 64, candidate: 14,
		},
		{
			name:     "clips to shard bound before either arithmetic operation can wrap",
			previous: 2, current: 32771, maxJump: math.MaxUint16, maxShards: math.MaxUint16, candidate: math.MaxUint16,
		},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			f.head.Shards, f.policy.MaxShards = tc.previous, tc.maxShards
			acceleration := s.acceleration
			acceleration.MaxJump = tc.maxJump
			s.start(f, acceleration)
			s.publishAcceptedUpscale(f, tc.current)

			// Act
			first := s.strong(f)
			got := s.strong(f)

			// Assert
			s.assertHold(first, reasonConfirmingUp, tc.current)
			s.assertProposal(f, got, reasonGeometricUp, tc.candidate)
		})
	}
}

func (s *AccelerationSuite) TestGeometricRequiresComparableAcceptedPublication() {
	cases := []struct {
		name   string
		change func(*Input)
	}{
		{name: "too few accepted steps", change: func(i *Input) { i.Acceleration.Upscale.AcceptedSteps-- }},
		{name: "old publication time", change: func(i *Input) { i.Acceleration.Upscale.PublicationAt-- }},
		{name: "different actual shard count", change: func(i *Input) { i.Acceleration.Upscale.CurrentShards++ }},
		{name: "last change was down", change: func(i *Input) { i.Acceleration.Upscale.PreviousShards = 8 }},
		{name: accelerationTestDifferentPolicy, change: func(i *Input) { i.Acceleration.Upscale.Profile.Epoch++ }},
		{name: accelerationTestDifferentWorkload, change: func(i *Input) { i.Acceleration.Upscale.Profile.Profile++ }},
		{name: accelerationTestDifferentCPU, change: func(i *Input) { i.Acceleration.Upscale.Profile.CPU.QuotaCPUs-- }},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			s.start(f, s.acceleration)
			s.publishAcceptedUpscale(f, 5)
			tc.change(&f.input)
			s.assertHold(s.strong(f), reasonConfirmingUp, 5)

			// Act
			got := s.strong(f)

			// Assert
			s.assertProposal(f, got, reasonPressure, 6)
		})
	}
}

func (s *AccelerationSuite) TestGeometricRequiresConsecutiveStrongLowerBounds() {
	// Arrange
	f := newCoreFixture(s.T())
	f.policy.UpWindows = 3
	s.start(f, s.acceleration)
	s.publishAcceptedUpscale(f, 5)
	s.assertHold(s.strong(f), reasonConfirmingUp, 5)
	// Total latency (131ms) straddles the 128ms strong threshold but still proves ordinary pressure.
	straddling := f.step(time.Millisecond, 130*time.Millisecond, 8*time.Millisecond)

	// Act
	got := s.strong(f)

	// Assert
	s.assertHold(straddling, reasonConfirmingUp, 5)
	s.assertProposal(f, got, reasonPressure, 6)
}

func (s *AccelerationSuite) TestHintRequiresFreshComparableInBoundsEvidence() {
	cases := []struct {
		name      string
		change    func(*Input)
		maxShards uint16
		candidate uint16
		reason    Reason
	}{
		{name: "matching and fresh", maxShards: 64, candidate: 6, reason: reasonProfileHint},
		{
			name: "expires exactly now", maxShards: 64, candidate: 3, reason: reasonPressure,
			change: func(i *Input) { i.Acceleration.Hint.ValidUntil = i.Now },
		},
		{
			name: "different starting count", maxShards: 64, candidate: 3, reason: reasonPressure,
			change: func(i *Input) { i.Acceleration.Hint.From++ },
		},
		{
			name: accelerationTestDifferentPolicy, maxShards: 64, candidate: 3, reason: reasonPressure,
			change: func(i *Input) { i.Acceleration.Hint.Profile.Epoch++ },
		},
		{
			name: accelerationTestDifferentWorkload, maxShards: 64, candidate: 3, reason: reasonPressure,
			change: func(i *Input) { i.Acceleration.Hint.Profile.Profile++ },
		},
		{
			name: accelerationTestDifferentCPU, maxShards: 64, candidate: 3, reason: reasonPressure,
			change: func(i *Input) { i.Acceleration.Hint.Profile.CPU.QuotaCPUs-- },
		},
		{
			name: "target not upward", maxShards: 64, candidate: 3, reason: reasonPressure,
			change: func(i *Input) { i.Acceleration.Hint.Target = 1 },
		},
		{
			name: "oversized jump", maxShards: 64, candidate: 3, reason: reasonPressure,
			change: func(i *Input) { i.Acceleration.Hint.Target++ },
		},
		{name: "target above shard bound", maxShards: 5, candidate: 3, reason: reasonPressure},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			f.policy.MaxShards = tc.maxShards
			s.start(f, s.acceleration)
			s.setHint(f, 6)
			s.assertHold(f.high(), reasonConfirmingUp, 2)
			input := f.prepare(64*time.Millisecond, 8*time.Millisecond, 8*time.Millisecond)

			if tc.change != nil {
				tc.change(&input)
			}

			// Act
			got := f.core.Observe(&input)

			// Assert
			s.assertProposal(f, got, tc.reason, tc.candidate)
		})
	}
}

func (s *AccelerationSuite) TestHintStillHonorsIndependentPinAndInterval() {
	cases := []struct {
		name   string
		change func(*coreFixture)
		reason Reason
	}{
		{name: "manual pin", change: func(f *coreFixture) { f.input.PinnedShards = 4 }, reason: reasonPinned},
		{
			name: "recent actual publication", reason: reasonInterval,
			change: func(f *coreFixture) { f.input.LastReshardAt = f.append.Now() },
		},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			tc.change(f)
			s.start(f, s.acceleration)
			s.setHint(f, 6)
			s.Require().Equal(Hold, f.high().Action)

			// Act
			got := f.high()

			// Assert
			s.assertHold(got, tc.reason, 2)
		})
	}
}

func (s *AccelerationSuite) TestLegacyCoreRemainsNeighborOnly() {
	// Arrange
	f := newCoreFixture(s.T())
	f.head.Shards = 7
	f.restart()
	s.setHint(f, 11)
	s.assertHold(f.high(), reasonConfirmingUp, 7)

	// Act
	up := f.high()
	s.assertHold(f.low(), reasonConfirmingDown, 7)
	s.assertHold(f.low(), reasonConfirmingDown, 7)
	down := f.low()

	// Assert
	s.assertProposal(f, up, reasonPressure, 8)
	s.assertProposal(f, down, reasonHeadroom, 6)
}

func (s *AccelerationSuite) TestProposalsNeverSupplyAcceptedUpscales() {
	// Arrange
	f := newCoreFixture(s.T())
	s.start(f, s.acceleration)
	s.setHint(f, 6)
	s.assertHold(s.strong(f), reasonConfirmingUp, 2)
	s.assertProposal(f, s.strong(f), reasonProfileHint, 6)
	f.input.Acceleration = nil

	// Act
	var proposals [3]Decision
	for i := range proposals {
		s.assertHold(s.strong(f), reasonConfirmingUp, 2)
		proposals[i] = s.strong(f)
	}

	actual := f.capture()

	// Assert
	for _, got := range proposals {
		s.assertProposal(f, got, reasonPressure, 3)
	}

	s.Equal(uint16(2), actual.Observation.Resource.Head().Shards)
	s.Zero(actual.LastReshardAt)
}

func (s *AccelerationSuite) TestRejectedCoarseDownFallsBackWithoutIgnoringNeighborFeedback() {
	cases := []struct {
		name      string
		change    func(*Input)
		candidate uint16
		reason    Reason
	}{
		{name: "active coarse rejection", candidate: 6, reason: reasonHeadroom},
		{
			name: "neighbor also rejected", reason: reasonBackoff,
			change: func(i *Input) {
				i.Rejected[1] = i.Rejected[0]
				i.Rejected[1].Target = 6
			},
		},
		{
			name: "future matching coarse feedback", reason: reasonClock,
			change: func(i *Input) { i.Rejected[0].At++ },
		},
		{
			name: "future matching coarse feedback after active feedback", reason: reasonClock,
			change: func(i *Input) {
				i.Rejected[1] = i.Rejected[0]
				i.Rejected[1].At++
			},
		},
		{
			name: "future matching neighbor feedback", reason: reasonClock,
			change: func(i *Input) {
				i.Rejected[1] = i.Rejected[0]
				i.Rejected[1].Target = 6
				i.Rejected[1].At++
			},
		},
		{
			name: "same target uphill", candidate: 6, reason: reasonHeadroom,
			change: func(i *Input) { i.Rejected[0].From = 1 },
		},
		{
			name: "same direction with a different target", candidate: 6, reason: reasonHeadroom,
			change: func(i *Input) { i.Rejected[0].Target = 4 },
		},
		{
			name: "different direction and target", candidate: 3, reason: reasonCoarseDown,
			change: func(i *Input) {
				i.Rejected[0].From = 1
				i.Rejected[0].Target = 4
			},
		},
		{
			name: accelerationTestDifferentPolicy, candidate: 3, reason: reasonCoarseDown,
			change: func(i *Input) { i.Rejected[0].Epoch++ },
		},
		{
			name: accelerationTestDifferentWorkload, candidate: 3, reason: reasonCoarseDown,
			change: func(i *Input) { i.Rejected[0].Profile++ },
		},
		{
			name: accelerationTestDifferentCPU, candidate: 3, reason: reasonCoarseDown,
			change: func(i *Input) { i.Rejected[0].CPU.QuotaCPUs-- },
		},
		{
			name: "exact expiry", candidate: 3, reason: reasonCoarseDown,
			change: func(i *Input) { i.Rejected[0].At -= int64(experimentalPolicy().Backoff) },
		},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			f.head.Shards = 7
			s.start(f, s.acceleration)

			for range s.acceleration.CoarseDownWindows - 1 {
				s.assertHold(f.low(), reasonConfirmingDown, 7)
			}

			input := f.prepare(time.Millisecond, 7*time.Millisecond, 8*time.Millisecond)
			input.Rejected[0] = s.rejection(f, input.Now, 3)

			if tc.change != nil {
				tc.change(&input)
			}

			// Act
			got := f.core.Observe(&input)

			// Assert
			if tc.candidate == 0 {
				s.assertHold(got, tc.reason, 7)
			} else {
				s.assertProposal(f, got, tc.reason, tc.candidate)
			}
		})
	}
}

func (s *AccelerationSuite) TestRejectedGeometricJumpNeedsNewAcceptedHistory() {
	// Arrange
	f := newCoreFixture(s.T())
	s.start(f, s.acceleration)
	s.publishAcceptedUpscale(f, 5)
	s.assertHold(s.strong(f), reasonConfirmingUp, 5)
	s.assertProposal(f, s.strong(f), reasonGeometricUp, 9)
	f.input.Rejected[0] = s.rejection(f, f.append.Now(), 9)

	// Act
	s.assertHold(s.strong(f), reasonConfirmingUp, 5)
	expired := s.strong(f)
	s.assertProposal(f, expired, reasonPressure, 6)
	s.publishAcceptedUpscale(f, 6)
	f.input.Acceleration.Upscale.AcceptedSteps = 1
	s.assertHold(s.strong(f), reasonConfirmingUp, 6)
	s.assertProposal(f, s.strong(f), reasonPressure, 7)
	s.publishAcceptedUpscale(f, 7)
	s.assertHold(s.strong(f), reasonConfirmingUp, 7)
	restarted := s.strong(f)

	// Assert
	s.assertProposal(f, restarted, reasonGeometricUp, 9)
}

func (s *AccelerationSuite) TestRejectedHintReturnsToAnUntestedNeighbor() {
	// Arrange
	f := newCoreFixture(s.T())
	s.start(f, s.acceleration)
	s.setHint(f, 6)
	s.assertHold(f.high(), reasonConfirmingUp, 2)
	input := f.prepare(64*time.Millisecond, 8*time.Millisecond, 8*time.Millisecond)
	input.Rejected[0] = s.rejection(f, input.Now, 6)
	f.input.Rejected = input.Rejected

	// Act
	active := f.core.Observe(&input)
	f.clock.Advance(f.policy.Backoff - f.interval)
	s.assertHold(f.high(), reasonConfirmingUp, 2)
	expired := f.high()

	// Assert
	s.assertProposal(f, active, reasonPressure, 3)
	s.assertProposal(f, expired, reasonPressure, 3)
}

func (s *AccelerationSuite) TestValidatesAccelerationBoundaries() {
	policy := experimentalPolicy()
	cases := []struct {
		name   string
		change func(*AccelerationPolicy)
	}{
		{name: "single shard jump", change: func(a *AccelerationPolicy) { a.MaxJump = 1 }},
		{name: "one accepted upscale", change: func(a *AccelerationPolicy) { a.MinAcceptedUpscales = 1 }},
		{
			name:   "strong equals ordinary threshold",
			change: func(a *AccelerationPolicy) { a.StrongAppendP95 = policy.AppendP95 },
		},
		{
			name:   "strong equals safety ceiling",
			change: func(a *AccelerationPolicy) { a.StrongAppendP95 = policy.AppendSafetyP95 },
		},
		{
			name:   "coarse confirmation equals neighbor confirmation",
			change: func(a *AccelerationPolicy) { a.CoarseDownWindows = policy.DownWindows },
		},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			acceleration := s.acceleration
			tc.change(&acceleration)

			// Act
			_, err := NewAccelerated(&policy, acceleration, 0)

			// Assert
			s.Error(err)
		})
	}
}

func (s *AccelerationSuite) assertHold(got Decision, reason Reason, current uint16) {
	s.T().Helper()
	s.Equal(Decision{Action: Hold, Reason: reason, CurrentShards: current}, got)
}

func (s *AccelerationSuite) assertProposal(f *coreFixture, got Decision, reason Reason, candidate uint16) {
	s.T().Helper()

	action := Increase
	if candidate < f.head.Shards {
		action = Decrease
	}

	s.Equal(Decision{
		Action: action, Reason: reason, CurrentShards: f.head.Shards, CandidateShards: candidate, QueriesObserved: true,
	}, got)
}

func (*AccelerationSuite) profile(f *coreFixture) ProbeProfile {
	return ProbeProfile{Epoch: f.input.Observation.Epoch, Profile: f.input.Observation.Profile, CPU: f.process.Budget}
}

func (s *AccelerationSuite) publishAcceptedUpscale(f *coreFixture, current uint16) {
	s.T().Helper()

	previous := f.head.Shards
	f.head.Generation++
	f.head.Shards = current
	f.head.CreatedAt = f.clock.Now()
	f.input.LastReshardAt = f.append.Now()
	f.recordAppend(0, 0)
	published := f.capture()
	s.Require().Equal(Hold, f.core.Observe(&published).Action)

	f.input.Acceleration = &AccelerationInput{Upscale: UpscaleProgress{
		Profile: s.profile(f), PublicationAt: f.input.LastReshardAt, PreviousShards: previous,
		CurrentShards: current, AcceptedSteps: s.acceleration.MinAcceptedUpscales,
	}}
	f.interval = 2 * time.Second // Two measured windows complete after the minimum publication interval.
}

func (s *AccelerationSuite) rejection(f *coreFixture, at int64, target uint16) Rejection {
	profile := s.profile(f)

	return Rejection{
		From: f.head.Shards, Target: target, At: at, Epoch: profile.Epoch, Profile: profile.Profile, CPU: profile.CPU,
	}
}

func (s *AccelerationSuite) setHint(f *coreFixture, target uint16) {
	f.input.Acceleration = &AccelerationInput{Hint: ProfileHint{
		Profile: s.profile(f), From: f.head.Shards, Target: target, ValidUntil: f.append.Now() + int64(time.Minute),
	}}
}

func (s *AccelerationSuite) start(f *coreFixture, acceleration AccelerationPolicy) {
	s.T().Helper()

	core, err := NewAccelerated(&f.policy, acceleration, f.append.Now())
	s.Require().NoError(err)
	f.core = core
	input := f.capture()
	s.Require().Equal(Hold, core.Observe(&input).Action)
}

func (*AccelerationSuite) strong(f *coreFixture) Decision {
	return f.step(time.Millisecond, accelerationTestStrongExecute, 8*time.Millisecond)
}
