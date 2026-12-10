package autosharding

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

// GuardsSuite checks control-plane facts without performing or fabricating a publication.
type GuardsSuite struct {
	suite.Suite
	f *coreFixture
}

func TestGuardsSuite(t *testing.T) {
	suite.Run(t, new(GuardsSuite))
}

func (s *GuardsSuite) SetupTest() {
	s.f = newCoreFixture(s.T())
}

func (s *GuardsSuite) TestBackoffRequiresTheSameCandidateAndProfile() {
	cases := []struct {
		name   string
		change func(*Input, *Policy)
		action Action
		reason string
	}{
		{"matching", func(*Input, *Policy) {}, Hold, "candidate_backoff"},
		{"other_target", func(i *Input, _ *Policy) { i.Rejected[0].Target = 4 }, Increase, coreTestPressure},
		{"other_epoch", func(i *Input, _ *Policy) { i.Rejected[0].Epoch++ }, Increase, coreTestPressure},
		{"other_profile", func(i *Input, _ *Policy) { i.Rejected[0].Profile++ }, Increase, coreTestPressure},
		{"other_cpu", func(i *Input, _ *Policy) { i.Rejected[0].CPU.QuotaCPUs = 2 }, Increase, coreTestPressure},
		{"exact_expiry", func(i *Input, p *Policy) { i.Rejected[0].At -= int64(p.Backoff) }, Increase, coreTestPressure},
		{"second_record", func(i *Input, _ *Policy) {
			i.Rejected[1], i.Rejected[0] = i.Rejected[0], Rejection{}
		}, Hold, "candidate_backoff"},
		{"negative_feedback_time", func(i *Input, _ *Policy) { i.Rejected[0].At = -1 }, Hold, coreTestClockChanged},
		{"future_feedback", func(i *Input, _ *Policy) { i.Rejected[0].At++ }, Hold, coreTestClockChanged},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			f.policy.UpWindows, f.policy.DownWindows = 1, 1
			f.restart()
			input := f.prepare(64*time.Millisecond, 8*time.Millisecond, 8*time.Millisecond)
			input.Rejected[0] = Rejection{
				Target: 3, At: input.Now, Epoch: input.Observation.Epoch, Profile: input.Observation.Profile,
				CPU: input.Observation.Resource.Process().Budget,
			}
			tc.change(&input, &f.policy)

			// Act
			got := f.core.Observe(&input)

			// Assert
			s.Equal(tc.action, got.Action)
			s.Equal(tc.reason, string(got.Reason))
		})
	}
}

func (s *GuardsSuite) TestClockAndControlTimestampsCannotMoveBackwardOrIntoTheFuture() {
	cases := []struct {
		name   string
		change func(*Input)
	}{
		{"backward", func(i *Input) { i.Now = 0 }},
		{"future_publication", func(i *Input) { i.LastReshardAt = i.Now + 1 }},
		{"negative_publication", func(i *Input) { i.LastReshardAt = -1 }},
		{"negative_ready", func(i *Input) { i.ReadyAt = -1 }},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			input := f.prepare(64*time.Millisecond, 8*time.Millisecond, 8*time.Millisecond)
			tc.change(&input)

			// Act
			got := f.core.Observe(&input)

			// Assert
			s.Equal(Hold, got.Action)
			s.Equal(coreTestClockChanged, string(got.Reason))
		})
	}
}

func (s *GuardsSuite) TestCooldownWaitsForTheExternalReadyBoundary() {
	// Arrange
	s.f.policy.UpWindows, s.f.policy.DownWindows = 1, 1
	s.f.restart()
	s.f.input.ReadyAt = s.f.append.Now() + int64(3*time.Second)
	first, second := s.f.high(), s.f.high()

	// Act
	got := s.f.high()

	// Assert
	s.Equal("cooldown", string(first.Reason))
	s.Equal(Hold, second.Action)
	s.Equal(Increase, got.Action)
}

func (s *GuardsSuite) TestManualPinAndPendingRotationDiscardEvidence() {
	cases := []struct {
		name   string
		change func(*Input)
		reason string
	}{
		{"manual_pin", func(i *Input) { i.PinnedShards = 5 }, "pinned"},
		{"rotation", func(i *Input) { i.RotationPending = true }, "rotation_pending"},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			s.Equal(Hold, f.high().Action)
			tc.change(&f.input)
			blocked := f.high()
			f.input.PinnedShards, f.input.RotationPending = 0, false

			// Act
			got := f.high()

			// Assert
			s.Equal(tc.reason, string(blocked.Reason))
			s.Equal(Hold, blocked.Action)
			s.Equal(Hold, got.Action)
			s.Equal(coreTestConfirmingUp, string(got.Reason))
		})
	}
}

func (s *GuardsSuite) TestMissingEpochsCannotBecomeAQualifiedBaseline() {
	cases := []struct {
		name   string
		change func(*Input)
		reason string
	}{
		{coreTestPolicyCase, func(i *Input) { i.Observation.Epoch = 0 }, "policy_changed"},
		{"profile", func(i *Input) { i.Observation.Profile = 0 }, "profile_changed"},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			f.policy.UpWindows, f.policy.DownWindows = 1, 1
			tc.change(&f.input)
			f.restart()

			// Act
			got := f.high()

			// Assert
			s.Equal(Hold, got.Action)
			s.Equal(tc.reason, string(got.Reason))
		})
	}
}

func (s *GuardsSuite) TestProposalsDoNotAdvancePublicationHistory() {
	// Arrange
	s.f.policy.UpWindows, s.f.policy.DownWindows = 1, 1
	s.f.restart()
	first := s.f.high()

	// Act
	got := s.f.high()

	// Assert
	s.Equal(Increase, first.Action)
	s.Equal(Increase, got.Action)
	s.Equal(uint16(2), got.CurrentShards)
	s.Equal(uint16(3), got.CandidateShards)
}

func (s *GuardsSuite) TestPublicationPauseSurvivesEpochResets() {
	// Arrange
	s.f.policy.UpWindows, s.f.policy.DownWindows = 1, 1
	s.f.policy.Window.MaxDuration = 20 * time.Second
	s.f.policy.MinReshardInterval = 10 * time.Second
	s.f.restart()
	s.f.clock.Advance(6 * time.Second)
	s.f.input.LastReshardAt = s.f.append.Now()
	s.Equal(Hold, s.f.high().Action)
	s.f.input.PublicationKnown = false
	s.f.input.Observation.Epoch++
	s.f.input.Observation.Profile++
	s.Equal(Hold, s.f.high().Action)
	s.Equal(Hold, s.f.high().Action)
	s.f.clock.Advance(time.Second)
	blocked := s.f.high()
	s.f.clock.Advance(5 * time.Second)

	// Act
	got := s.f.high()

	// Assert
	s.Equal(Hold, blocked.Action)
	s.Equal(coreTestInterval, string(blocked.Reason))
	s.Equal(Increase, got.Action)
}

func (s *GuardsSuite) TestSafetyCeilingCannotBeProvenByAStraddlingBucket() {
	cases := []struct {
		name    string
		execute time.Duration
		reason  string
	}{
		{"uncertain", 300 * time.Millisecond, "append_safety_uncertain"},
		{"exceeded", 600 * time.Millisecond, "append_safety"},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			f.policy.UpWindows, f.policy.DownWindows = 1, 1
			f.restart()

			// Act
			got := f.step(time.Millisecond, tc.execute, 8*time.Millisecond)

			// Assert
			s.Equal(Hold, got.Action)
			s.Equal(tc.reason, string(got.Reason))
		})
	}
}

func (s *GuardsSuite) TestResourceHeadroomIsRequiredBeforeAProposal() {
	cases := []struct {
		name   string
		change func(*coreFixture)
	}{
		{"rss", func(f *coreFixture) { f.process.RSSBytes = f.policy.MaxRSSBytes + 1 }},
		{"available_memory", func(f *coreFixture) { f.process.MemoryAvailableBytes = f.policy.MinAvailableBytes - 1 }},
		{"fd_reserve", func(f *coreFixture) { f.process.OpenFDs = f.process.MaxFDs - f.policy.MinFreeFDs + 1 }},
		{"invalid_fd_count", func(f *coreFixture) { f.process.OpenFDs = f.process.MaxFDs + 1 }},
		{"retained_heads", func(f *coreFixture) { f.head.RetainedHeads = f.policy.MaxRetainedHeads + 1 }},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			f.policy.UpWindows, f.policy.DownWindows = 1, 1
			f.restart()
			tc.change(f)

			// Act
			got := f.high()

			// Assert
			s.Equal(Hold, got.Action)
			s.Equal("resource_headroom", string(got.Reason))
		})
	}
}

func (s *GuardsSuite) TestShardBoundsAndOddIntegersDoNotWrap() {
	cases := []struct {
		name   string
		shards uint16
		step   func(*coreFixture) Decision
		action Action
		target uint16
	}{
		{"minimum", 1, (*coreFixture).low, Hold, 0},
		{"down_to_minimum", 2, (*coreFixture).low, Decrease, 1},
		{"odd_down", 5, (*coreFixture).low, Decrease, 4},
		{"above_64", 65, (*coreFixture).high, Increase, 66},
		{"up_to_uint16_maximum", math.MaxUint16 - 1, (*coreFixture).high, Increase, math.MaxUint16},
		{"maximum", math.MaxUint16, (*coreFixture).high, Hold, 0},
		{"unobserved_zero", 0, (*coreFixture).high, Hold, 0},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			f.policy.UpWindows, f.policy.DownWindows, f.policy.MaxShards = 1, 1, math.MaxUint16
			f.head.Shards = tc.shards
			f.restart()

			// Act
			got := tc.step(f)

			// Assert
			s.Equal(tc.action, got.Action)
			s.Equal(tc.target, got.CandidateShards)
		})
	}
}

func (s *GuardsSuite) TestUnknownPublicationHistoryWaitsFromStartup() {
	// Arrange
	s.f.policy.UpWindows, s.f.policy.DownWindows = 1, 1
	s.f.input.PublicationKnown = false
	s.f.restart()
	blocked := s.f.high()
	s.f.clock.Advance(3 * time.Second)

	// Act
	got := s.f.high()

	// Assert
	s.Equal(coreTestInterval, string(blocked.Reason))
	s.Equal(Hold, blocked.Action)
	s.Equal(Increase, got.Action)
}
