package resource

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/appender"
)

const (
	// snapshotTestHeadChanged is the expected reason for a window spanning head identities or epochs.
	snapshotTestHeadChanged = "head_changed"
	// snapshotTestCPUChanged is the expected reason for a changed CPU budget.
	snapshotTestCPUChanged = "cpu_changed"
	// snapshotTestStaleWindow is the expected reason for invalid observation timing.
	snapshotTestStaleWindow = "stale_window"
	// snapshotTestInsufficientExposure is the expected reason for insufficient calls, samples or elapsed time.
	snapshotTestInsufficientExposure = "insufficient_exposure"
	// snapshotTestCounterReset is the expected reason for regressed cumulative measurements.
	snapshotTestCounterReset = "counter_reset"
	// snapshotTestIncompleteInput is the expected reason for unfinished, unknown or unsuccessful input.
	snapshotTestIncompleteInput = "incomplete_input"
)

// SnapshotSuite uses real append observations to exercise window eligibility without OS timing noise.
type SnapshotSuite struct {
	suite.Suite
	clock        *clockwork.FakeClock
	append       *appender.Observations
	before       Snapshot
	current      Snapshot
	requirements Requirements
}

func TestSnapshotSuite(t *testing.T) {
	suite.Run(t, new(SnapshotSuite))
}

func (s *SnapshotSuite) SetupTest() {
	s.clock = clockwork.NewFakeClockAt(time.Unix(0, 0))
	s.append = appender.NewObservations(s.clock)
	s.record("head", 1)
	s.before = s.capture()
	s.clock.Advance(10 * time.Second)

	for range 5 {
		s.record("head", 1)
	}

	s.current = s.capture()
	s.requirements = Requirements{
		MinDuration: time.Second, MaxDuration: 20 * time.Second, MaxStaleness: 5 * time.Second,
		MinCalls: 5, MinSamples: 20,
	}
}

func (s *SnapshotSuite) TestAcceptsExactMinimumExposureWithOutstandingKnownInput() {
	// Arrange
	waiting := s.append.Begin()
	waiting.SetInput(4, 1)
	waiting.Wait()
	s.current = s.capture()

	// Act
	reason := s.current.Qualify(&s.before, s.current.observedAt, s.requirements)

	// Assert
	s.Equal("qualified", reason)
	s.Equal(uint64(1), s.current.head.Append.Load().Waiting)
}

func (s *SnapshotSuite) TestDecodedPreparationWithZeroSamplesQualifies() {
	// Arrange: the call is still preparing, but zero is a measured size.
	call := s.append.Begin()
	call.SetInput(0, 0)
	s.current = s.capture()

	// Act
	reason := s.current.Qualify(&s.before, s.current.observedAt, s.requirements)

	// Assert
	s.Equal("qualified", reason)
}

func (s *SnapshotSuite) TestHoldsInvalidOrInsufficientWindows() {
	cases := []struct {
		name   string
		change func()
		reason string
	}{
		{"missing_policy", func() { s.requirements.MinSamples = 0 }, "invalid_requirements"},
		{"missing_telemetry", func() { s.current.err = errors.New("probe failed") }, "telemetry_unavailable"},
		{"previous_missing", func() { s.before.err = errors.New("probe failed") }, "telemetry_unavailable"},
		{"publication_without_admission", func() { s.current.head.ID = "published" }, "unobserved_head"},
		{"no_admission", func() {
			empty := appender.NewObservations(s.clock)
			s.current.head.Append = empty.Snapshot()
		}, "unobserved_head"},
		{snapshotTestHeadChanged, func() {
			s.record("published", 1)
			s.current = s.capture()
		}, snapshotTestHeadChanged},
		{"generation_changed", func() {
			s.record("head", 2)
			s.current = s.capture()
		}, snapshotTestHeadChanged},
		{"head_round_trip", func() {
			s.record("temporary", 1)
			s.record("head", 1)
			s.current = s.capture()
		}, snapshotTestHeadChanged},
		{"affinity_changed", func() { s.current.process.Budget.AllowedCPUs = "4-7" }, snapshotTestCPUChanged},
		{"quota_changed", func() { s.current.process.Budget.QuotaCPUs = 2.5 }, snapshotTestCPUChanged},
		{"gomaxprocs_changed", func() { s.current.process.Budget.GOMAXPROCS = 2 }, snapshotTestCPUChanged},
		{"stale", func() { s.current.observedAt = -1 }, snapshotTestStaleWindow},
		{"too_long", func() { s.requirements.MaxDuration = 9 * time.Second }, snapshotTestStaleWindow},
		{"slow_probe", func() { s.current.startedAt -= int64(6 * time.Second) }, snapshotTestStaleWindow},
		{"overlapping_probes", func() {
			s.requirements.MaxStaleness = time.Minute
			s.current.startedAt = -1
		}, snapshotTestStaleWindow},
		{"zero_exposure", func() { s.before.observedAt = s.current.observedAt }, snapshotTestStaleWindow},
		{"short_window", func() { s.requirements.MinDuration = 11 * time.Second }, snapshotTestInsufficientExposure},
		{"few_calls", func() { s.requirements.MinCalls = 6 }, snapshotTestInsufficientExposure},
		{"few_samples", func() { s.requirements.MinSamples = 21 }, snapshotTestInsufficientExposure},
		{snapshotTestCounterReset, func() {
			s.before.head.Append, s.current.head.Append = s.current.head.Append, s.before.head.Append
		}, snapshotTestCounterReset},
		{"cardinality_reset", func() { s.current.head.Series = 0 }, snapshotTestCounterReset},
		{"cpu_reset", func() { s.before.process.CPUSeconds = 1 }, snapshotTestCounterReset},
		{"clock_changed", func() { s.before.age = time.Second }, "clock_changed"},
		{"unknown_input", func() {
			call := s.append.Begin()
			call.Reject()
			s.current = s.capture()
		}, snapshotTestIncompleteInput},
		{"preparing", func() {
			s.append.Begin()
			s.current = s.capture()
		}, snapshotTestIncompleteInput},
		{"preparing_at_start", func() {
			call := s.append.Begin()
			s.before.head.Append = s.append.Snapshot()
			call.SetInput(0, 0)
			s.current = s.capture()
		}, snapshotTestIncompleteInput},
		{"canceled", func() {
			call := s.append.Begin()
			call.SetInput(4, 1)
			call.Wait()
			call.Finish(0, 0, 0, context.Canceled)
			s.current = s.capture()
		}, snapshotTestIncompleteInput},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			s.SetupTest()
			tc.change()

			// Act
			reason := s.current.Qualify(&s.before, s.current.observedAt, s.requirements)

			// Assert
			s.Equal(tc.reason, reason)
		})
	}
}

func (s *SnapshotSuite) TestRejectsStaleOrFutureReadBoundary() {
	for _, now := range []int64{
		s.current.observedAt - 1, s.current.observedAt + int64(5*time.Second) + 1,
	} {
		// Arrange
		snapshot := s.current

		// Act
		reason := snapshot.Qualify(&s.before, now, s.requirements)

		// Assert
		s.Equal(snapshotTestStaleWindow, reason)
	}
}

func (s *SnapshotSuite) capture() Snapshot {
	profile := s.append.Snapshot()
	load := profile.Load()

	return Snapshot{
		startedAt: profile.ObservedAt(), observedAt: profile.ObservedAt(),
		head:    Head{ID: load.HeadID, Generation: load.Generation, Shards: 2, Series: 1, Append: profile},
		process: Process{Budget: CPUBudget{GOMAXPROCS: 4, AllowedCPUs: "0-3", EffectiveCPUs: 4}},
	}
}

func (s *SnapshotSuite) record(id string, generation uint64) {
	call := s.append.Begin()
	call.SetInput(4, 1)
	call.Wait()
	call.Admit(id, generation)
	call.Finish(4, 1, 1, nil)
}
