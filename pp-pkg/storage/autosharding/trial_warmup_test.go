package autosharding

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

const (
	// warmupTestInput is the completed input at the exposure threshold.
	warmupTestInput = 8
	// warmupTestAccepted is the accepted output in the qualifying append.
	warmupTestAccepted = 4
	// warmupTestActive is the known active target count in the qualifying sample.
	warmupTestActive = 4
	// warmupTestWarmed is the warmed count at the configured coverage threshold.
	warmupTestWarmed = 3
)

// WarmupSuite tests warmup against real append and resource snapshots with a fake clock.
type WarmupSuite struct {
	suite.Suite
	policy   WarmupPolicy
	coverage TargetCoverage
}

func TestWarmupSuite(t *testing.T) {
	suite.Run(t, new(WarmupSuite))
}

func (s *WarmupSuite) SetupTest() {
	s.policy = WarmupPolicy{
		MinAge: 11 * time.Second, MinSeries: 10, MinCoverage: 0.75,
		MinCompletedSamples: warmupTestInput, MaxCacheMissFraction: 0.25,
	}
	s.coverage = TargetCoverage{Active: warmupTestActive, Warmed: warmupTestWarmed}
}

func (s *WarmupSuite) TestCounterResetIsNotWarm() {
	// Arrange
	f := newCoreFixture(s.T())
	s.recordAppend(f, warmupTestInput, warmupTestAccepted, 1)
	baseline := f.capture().Observation

	// The replacement has the same head identity and initial head epoch. Its cache counter is lower,
	// but the other counters advance enough to satisfy exposure relative to the original baseline.
	replacement := newCoreFixture(s.T())
	replacement.clock.Advance(time.Second)
	replacement.head.Series = s.policy.MinSeries
	for range 2 {
		s.recordAppend(replacement, warmupTestInput, warmupTestAccepted, 0)
	}
	current := replacement.capture().Observation

	// Act
	ready := warmupReady(
		&s.policy,
		&baseline,
		&current,
		s.coverage,
	)

	// Assert
	s.False(ready)
}

func (s *WarmupSuite) TestCoverage() {
	f := newCoreFixture(s.T())
	baseline := f.capture().Observation
	s.prepareReadySample(f)
	current := f.capture().Observation

	cases := []struct {
		name      string
		minimum   float64
		coverage  TargetCoverage
		wantReady bool
	}{
		{name: "meets threshold", minimum: s.policy.MinCoverage, coverage: s.coverage, wantReady: true},
		{name: "no coverage evidence", minimum: s.policy.MinCoverage},
		{name: "no warmed targets", minimum: s.policy.MinCoverage, coverage: TargetCoverage{Active: warmupTestActive}},
		{name: "fewer warmed targets than required", minimum: s.policy.MinCoverage, coverage: TargetCoverage{
			Active: warmupTestActive, Warmed: warmupTestWarmed - 1,
		}},
		{name: "more warmed than active", minimum: s.policy.MinCoverage, coverage: TargetCoverage{
			Active: warmupTestActive, Warmed: warmupTestActive + 1,
		}},
		{name: "full coverage", minimum: 1, wantReady: true, coverage: TargetCoverage{
			Active: warmupTestActive, Warmed: warmupTestActive,
		}},
		{name: "not all targets warmed despite float rounding", minimum: 1, coverage: TargetCoverage{
			Active: math.MaxUint64, Warmed: math.MaxUint64 - 1,
		}},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			policy := s.policy
			policy.MinCoverage = tc.minimum

			// Act
			ready := warmupReady(
				&policy,
				&baseline,
				&current,
				tc.coverage,
			)

			// Assert
			s.Equal(tc.wantReady, ready)
		})
	}
}

func (s *WarmupSuite) TestDiscontinuousHeadEvidence() {
	cases := []struct {
		name   string
		change func(*coreFixture)
	}{
		{name: "policy epoch changed", change: func(f *coreFixture) { f.input.Observation.Epoch++ }},
		{name: "workload profile changed", change: func(f *coreFixture) { f.input.Observation.Profile++ }},
		{name: "head generation changed without matching append", change: func(f *coreFixture) { f.head.Generation++ }},
		{name: "head shards changed", change: func(f *coreFixture) { f.head.Shards++ }},
		{name: "resource telemetry unavailable", change: func(f *coreFixture) { f.headError = context.Canceled }},
		{name: "append epoch changed despite matching head", change: func(f *coreFixture) {
			f.head.Generation++
			s.recordAppend(f, warmupTestInput, warmupTestAccepted, 0)
			f.head.Generation--
			s.recordAppend(f, warmupTestInput, warmupTestAccepted, 0)
		}},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			baseline := f.capture().Observation
			s.prepareReadySample(f)
			tc.change(f)
			current := f.capture().Observation

			// Act
			ready := warmupReady(
				&s.policy,
				&baseline,
				&current,
				s.coverage,
			)

			// Assert
			s.False(ready)
		})
	}
}

func (s *WarmupSuite) TestHeadAgeAndCardinality() {
	cases := []struct {
		name      string
		change    func(*WarmupPolicy)
		wantReady bool
	}{
		{name: "both thresholds met", wantReady: true},
		{name: "head too young", change: func(p *WarmupPolicy) { p.MinAge += time.Nanosecond }},
		{name: "too few active head series", change: func(p *WarmupPolicy) { p.MinSeries++ }},
	}
	f := newCoreFixture(s.T())
	baseline := f.capture().Observation
	s.prepareReadySample(f)
	current := f.capture().Observation

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			policy := s.policy
			if tc.change != nil {
				tc.change(&policy)
			}

			// Act
			ready := warmupReady(
				&policy,
				&baseline,
				&current,
				s.coverage,
			)

			// Assert
			s.Equal(tc.wantReady, ready)
		})
	}
}

func (s *WarmupSuite) TestPolicyFractionEndpoints() {
	for _, maxMisses := range [...]float64{0, 1} {
		// Arrange
		policy := s.policy
		policy.MinCoverage = 1
		policy.MaxCacheMissFraction = maxMisses

		// Act
		err := policy.validate()

		// Assert
		s.NoError(err)
	}
}

func (s *WarmupSuite) TestPolicyValidation() {
	cases := []struct {
		name   string
		change func(*WarmupPolicy)
	}{
		{name: "zero age", change: func(p *WarmupPolicy) { p.MinAge = 0 }},
		{name: "negative age", change: func(p *WarmupPolicy) { p.MinAge = -time.Second }},
		{name: "zero series", change: func(p *WarmupPolicy) { p.MinSeries = 0 }},
		{name: "zero exposure", change: func(p *WarmupPolicy) { p.MinCompletedSamples = 0 }},
		{name: "zero required coverage", change: func(p *WarmupPolicy) { p.MinCoverage = 0 }},
		{name: "coverage above one", change: func(p *WarmupPolicy) { p.MinCoverage = 2 }},
		{name: "non numeric coverage", change: func(p *WarmupPolicy) { p.MinCoverage = math.NaN() }},
		{name: "infinite coverage", change: func(p *WarmupPolicy) { p.MinCoverage = math.Inf(1) }},
		{name: "negative max miss fraction", change: func(p *WarmupPolicy) { p.MaxCacheMissFraction = -1 }},
		{name: "max miss fraction above one", change: func(p *WarmupPolicy) { p.MaxCacheMissFraction = 2 }},
		{name: "non numeric miss fraction", change: func(p *WarmupPolicy) { p.MaxCacheMissFraction = math.NaN() }},
		{name: "infinite miss fraction", change: func(p *WarmupPolicy) { p.MaxCacheMissFraction = math.Inf(1) }},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			policy := s.policy
			tc.change(&policy)

			// Act
			err := policy.validate()

			// Assert
			s.ErrorIs(err, ErrPolicy)
		})
	}
}

func (s *WarmupSuite) TestPostBaselineExposure() {
	cases := []struct {
		name      string
		input     uint64
		accepted  uint64
		misses    uint64
		wantReady bool
	}{
		{
			name: "meets exposure and miss limits", input: warmupTestInput, accepted: warmupTestAccepted, misses: 1,
			wantReady: true,
		},
		{name: "no misses with accepted samples", input: warmupTestInput, accepted: warmupTestAccepted, wantReady: true},
		{name: "empty exposure despite earlier appends"},
		{name: "insufficient completed input", input: warmupTestInput - 1, accepted: warmupTestAccepted},
		{name: "input completed but all samples dropped", input: warmupTestInput},
		{name: "too many misses per accepted output", input: warmupTestInput, accepted: warmupTestAccepted, misses: 2},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			baseline := f.capture().Observation
			f.clock.Advance(time.Second)
			f.head.Series = s.policy.MinSeries
			s.recordAppend(f, tc.input, tc.accepted, tc.misses)
			current := f.capture().Observation

			// Act
			ready := warmupReady(
				&s.policy,
				&baseline,
				&current,
				s.coverage,
			)

			// Assert
			s.Equal(tc.wantReady, ready)
		})
	}
}

func (s *WarmupSuite) prepareReadySample(f *coreFixture) {
	f.clock.Advance(time.Second)
	f.head.Series = s.policy.MinSeries
	s.recordAppend(f, warmupTestInput, warmupTestAccepted, 1)
}

func (s *WarmupSuite) recordAppend(f *coreFixture, input, accepted, misses uint64) {
	s.T().Helper()
	call := f.append.Begin()
	call.SetInput(input, min(input, 2))
	call.Wait()
	call.Admit(f.head.ID, f.head.Generation)
	call.Finish(
		accepted,
		min(accepted, 2),
		misses,
		nil,
	)
}
