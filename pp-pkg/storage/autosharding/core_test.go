package autosharding

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/query"
	"github.com/prometheus/prometheus/promql/parser"
)

// CoreSuite drives directional evidence through real append/query/resource observations.
type CoreSuite struct {
	suite.Suite
	f *coreFixture
}

func TestCoreSuite(t *testing.T) {
	suite.Run(t, new(CoreSuite))
}

func (s *CoreSuite) SetupTest() {
	s.f = newCoreFixture(s.T())
}

func (s *CoreSuite) TestBurstDoesNotSupplyConsecutivePressure() {
	// Arrange
	s.Equal(Hold, s.f.high().Action)
	s.Equal(Hold, s.f.low().Action)

	// Act
	got := s.f.high()

	// Assert
	s.Equal(Hold, got.Action)
	s.Equal(coreTestConfirmingUp, string(got.Reason))
}

func (s *CoreSuite) TestConsecutivePressureProposesOddNeighborWithoutChangingActual() {
	// Arrange
	first := s.f.high()

	// Act
	got := s.f.high()
	actual := s.f.capture()

	// Assert
	s.Equal(Hold, first.Action)
	s.Equal(Increase, got.Action)
	s.Equal(uint16(2), got.CurrentShards)
	s.Equal(uint16(3), got.CandidateShards)
	s.True(got.QueriesObserved)
	s.Equal(uint16(2), actual.Observation.Resource.Head().Shards)
}

// TestObserveOnlyDefaults covers directional decisions at the default sampling cadence.
func (s *CoreSuite) TestObserveOnlyDefaults() {
	cases := []struct {
		name       string
		calls      int
		samples    uint64
		wait       time.Duration
		ticks      int
		queryEvery int
		action     Action
		candidate  uint16
	}{
		{
			name: "busy_without_queries", calls: 80, samples: 1024, wait: 32 * time.Millisecond,
			ticks: 2, action: Increase, candidate: 3,
		},
		{
			name: "light_with_sparse_queries", calls: 5, samples: 160, wait: time.Millisecond,
			ticks: 6, queryEvery: 3, action: Decrease, candidate: 1,
		},
		{name: "idle_without_appends", ticks: 8, action: Hold},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Fix only the upper shard bound so the cases don't depend on GOMAXPROCS.
			cfg := ParseConfig(map[string]string{configTestMaxShards: "4"})
			s.Require().NoError(cfg.Err)
			f := newCoreFixture(s.T())
			f.inputSamples, f.policy = tc.samples, cfg.Policy
			// A large but healthy process must not be blocked by the old benchmark RSS cap.
			f.process.RSSBytes = 4096 * coreTestMiB
			f.restart()

			var got Decision
			for tick := 1; tick <= tc.ticks; tick++ {
				next := f.clock.Now().Add(cfg.Interval)
				for range tc.calls {
					f.recordAppend(tc.wait, time.Millisecond)
				}
				if tc.queryEvery != 0 && tick%tc.queryEvery == 0 {
					f.recordQuery(time.Millisecond)
				}
				f.clock.Advance(next.Sub(f.clock.Now()))

				input := f.capture()
				got = f.core.Observe(&input)
				if tick < tc.ticks {
					s.Require().Equal(Hold, got.Action, "unexpected proposal at tick %d", tick)
				}
			}

			s.Equal(tc.action, got.Action, "last decision reason: %s", got.Reason)
			s.Equal(tc.candidate, got.CandidateShards)
			s.Equal(uint16(2), got.CurrentShards)
			s.False(got.QueriesObserved)
		})
	}
}

func (s *CoreSuite) TestDuplicateSnapshotsDoNotConsumeOrDiscardEvidence() {
	// Arrange
	s.Equal(Hold, s.f.high().Action)
	repeated := s.f.capture()
	duplicate := s.f.core.Observe(&repeated)

	// Act
	got := s.f.high()

	// Assert
	s.Equal(Hold, duplicate.Action)
	s.Equal("duplicate_observation", string(duplicate.Reason))
	s.Equal(Increase, got.Action)
}

func (s *CoreSuite) TestExplicitIdlePolicyProposesWithoutClaimingQueryLatency() {
	// Arrange
	s.f.emitQueries = false
	s.f.policy.AllowQueryIdle = true
	s.f.policy.UpWindows, s.f.policy.DownWindows = 1, 1
	s.f.restart()

	// Act
	got := s.f.high()

	// Assert
	s.Equal(Increase, got.Action)
	s.False(got.QueriesObserved)
}

func (s *CoreSuite) TestFailedInitialProbeDoesNotBecomeAnAvailableBaseline() {
	// Arrange
	s.f.processError = errors.New("process unavailable")
	core, err := New(&s.f.policy, s.f.append.Now())
	s.Require().NoError(err)
	input := s.f.capture()

	// Act
	got := core.Observe(&input)

	// Assert
	s.Equal(Hold, got.Action)
	s.Equal("telemetry_unavailable", string(got.Reason))
	s.Zero(got.CandidateShards)
}

func (s *CoreSuite) TestIdentityChangesResetConsecutiveEvidence() {
	cases := []struct {
		name       string
		change     func(*coreFixture)
		nextAction Action
		lastAction Action
	}{
		{coreTestPolicyCase, func(f *coreFixture) { f.input.Observation.Epoch++ }, Hold, Increase},
		{"external_profile", func(f *coreFixture) { f.input.Observation.Profile++ }, Hold, Increase},
		{"head", func(f *coreFixture) { f.head.ID = "next-head" }, Hold, Increase},
		{"generation", func(f *coreFixture) { f.head.Generation++ }, Hold, Increase},
		{"cpu_affinity", func(f *coreFixture) { f.process.Budget.AllowedCPUs = "4-7" }, Hold, Increase},
		{"quota", func(f *coreFixture) { f.process.Budget.QuotaCPUs = 2 }, Hold, Increase},
		{"append_shape", func(f *coreFixture) { f.inputSamples = 256 }, Increase, Hold},
		{"query_shape", func(f *coreFixture) { f.querySeries = 128 }, Increase, Hold},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			s.Equal(Hold, f.high().Action)
			tc.change(f)

			// Act
			got := f.high()
			next, last := f.high(), f.high()

			// Assert
			s.Equal(Hold, got.Action)
			s.Zero(got.CandidateShards)
			s.Equal(tc.nextAction, next.Action)
			s.Equal(tc.lastAction, last.Action)
		})
	}
}

func (s *CoreSuite) TestInvalidSameTimestampObservationBreaksEvidence() {
	cases := []struct {
		name   string
		change func(*coreFixture)
		reason string
	}{
		{"failed_probe", func(f *coreFixture) { f.processError = errors.New("probe unavailable") }, "telemetry_unavailable"},
		{"cpu_change", func(f *coreFixture) { f.process.Budget.AllowedCPUs = "4-7" }, "cpu_changed"},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			s.Equal(Hold, f.high().Action)
			budget := f.process.Budget
			tc.change(f)
			input := f.capture()

			// Act
			invalid := f.core.Observe(&input)
			f.processError, f.process.Budget = nil, budget
			next := f.high()

			// Assert
			s.Equal(tc.reason, string(invalid.Reason))
			s.Equal(Hold, next.Action)
		})
	}
}

func (s *CoreSuite) TestKnownPendingSamplesRemainPressureDespiteFastCompletedCalls() {
	// Arrange
	for range 6 {
		call := s.f.append.Begin()
		call.SetInput(16, 4)
		call.Wait()
	}
	s.Equal(Hold, s.f.low().Action)

	// Act
	for range 6 {
		call := s.f.append.Begin()
		call.SetInput(16, 4)
		call.Wait()
	}
	got := s.f.low()

	// Assert
	s.Equal(Increase, got.Action)
	s.Equal(uint16(3), got.CandidateShards)
	s.Equal(coreTestPressure, string(got.Reason))
}

func (s *CoreSuite) TestNeutralWindowBreaksDirectionalEvidence() {
	// Arrange
	s.Equal(Hold, s.f.high().Action)
	neutral := s.f.step(time.Millisecond, 23*time.Millisecond, 8*time.Millisecond)

	// Act
	got := s.f.high()

	// Assert
	s.Equal(Hold, neutral.Action)
	s.Equal("within_hysteresis", string(neutral.Reason))
	s.Equal(Hold, got.Action)
}

func (s *CoreSuite) TestExpectedHADropsDoNotBlockDownscale() {
	// Arrange
	f := s.f
	f.policy.UpWindows, f.policy.DownWindows = 1, 1
	f.restart()
	duplicate := f.append.Begin()
	f.clock.Advance(2 * f.policy.AppendP95)
	duplicate.DropHA(f.policy.PendingSamples + 1)

	// Act
	got := f.low()

	// Assert
	s.Equal(Decrease, got.Action, "decision reason: %s", got.Reason)
	s.Equal(uint16(1), got.CandidateShards)
}

func (s *CoreSuite) TestDecodedPreparationKeepsDownscaleOnHold() {
	// Arrange: keep a decoded packet above the reserve limit at both boundaries.
	f := s.f
	f.policy.UpWindows, f.policy.DownWindows = 1, 1
	call := f.append.Begin()
	call.SetInput(f.policy.DownPendingSamples+1, 4)
	f.restart()

	// Act
	got := f.low()

	// Assert
	s.Equal(Hold, got.Action)
	s.Zero(got.CandidateShards)
}

func (s *CoreSuite) TestPendingCallsNeverBecomeDownscaleHeadroom() {
	// Arrange
	s.f.policy.UpWindows, s.f.policy.DownWindows = 1, 1
	s.f.restart()
	for range 2 {
		call := s.f.append.Begin()
		call.SetInput(16, 4)
		call.Wait()
	}

	// Act
	got := s.f.low()

	// Assert
	s.NotEqual(Decrease, got.Action)
	s.Zero(got.CandidateShards)
}

func (s *CoreSuite) TestQualifiedPressureSurvivesDecodedPreparationAcrossWindows() {
	// Arrange: the baseline includes a decoded call that has not entered admission.
	f := s.f
	call := f.append.Begin()
	call.SetInput(f.inputSamples, 4)
	f.restart()

	// Act
	first := f.high()
	second := f.high()

	// Assert
	s.Equal(coreTestConfirmingUp, string(first.Reason))
	s.Equal(Increase, second.Action)
	s.Equal(coreTestPressure, string(second.Reason))
}

func (s *CoreSuite) TestShortSnapshotsAccumulateOneWindowAtATime() {
	// Arrange
	s.f.interval = 0
	var first, second Decision

	// Act
	for range 7 {
		first = s.f.high()
	}
	for range 7 {
		second = s.f.high()
	}

	// Assert
	s.Equal(Hold, first.Action)
	s.Equal(coreTestConfirmingUp, string(first.Reason))
	s.Equal(Increase, second.Action)
}

func (s *CoreSuite) TestSparseRangeDownscaleDoesNotChangePlainCore() {
	// Arrange
	f := s.f
	f.policy.DownWindows, f.policy.AllowSparseQueries = 2, true
	f.queryKind = query.Range
	f.restart()
	s.Require().Equal(reasonConfirmingDown, f.low().Reason)

	// Act
	f.emitQueries = false
	got := f.low()

	// Assert
	s.Equal(Hold, got.Action)
	s.Equal(reasonConfirmingDown, got.Reason)
}

func (s *CoreSuite) TestCompletionDownscaleRejectsOldActiveQueryBeforeAppendExposure() {
	// Arrange
	f := s.f
	f.head.Shards = 4
	f.policy.DownWindows = 2
	f.restartInMode(confirmationObserveOnly)
	s.Require().Equal(reasonConfirmingDown, f.low().Reason)
	token := f.queries.BeginQuery(&parser.EvalStmt{})
	f.clock.Advance(f.policy.QueryP95)
	short := f.capture()

	// Act
	beforeExposure := f.core.Observe(&short)
	afterExposure := f.low()
	f.finishQuery(token)

	// Assert: reaching the budget blocks downscale even before the next qualified append window.
	s.Equal(reasonQueryInflightOverBudget, beforeExposure.Reason)
	s.Equal(reasonQueryInflightOverBudget, afterExposure.Reason)
}

func (s *CoreSuite) TestCompletionDownscaleDiscardsQueryAcrossIdentityChange() {
	for _, tc := range []struct {
		name   string
		change func(*coreFixture)
		reason Reason
	}{
		{"head", func(f *coreFixture) { f.head.Generation++ }, "head_changed"},
		{coreTestPolicyCase, func(f *coreFixture) { f.input.Observation.Epoch++ }, reasonPolicy},
		{"profile", func(f *coreFixture) { f.input.Observation.Profile++ }, reasonProfile},
	} {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			f.policy.DownWindows = 2
			f.restartInMode(confirmationObserveOnly)
			s.Require().Equal(reasonConfirmingDown, f.low().Reason)
			old := f.queries.BeginQuery(&parser.EvalStmt{})

			// Act
			tc.change(f)
			boundary := f.low()
			f.finishQuery(old)
			drained := f.low()
			firstClean, secondClean := f.low(), f.low()

			// Assert: the window in which the old request finished does not seed a new confirmation.
			s.Equal(tc.reason, boundary.Reason)
			s.Equal(reasonQueryEpochCarryover, drained.Reason)
			s.Equal(reasonConfirmingDown, firstClean.Reason)
			s.Equal(Decrease, secondClean.Action)
		})
	}
}

func (s *CoreSuite) TestCompletionDownscaleChecksCrossingQueryOutcomes() {
	for _, tc := range []struct {
		name    string
		elapsed time.Duration
		err     error
		reason  Reason
		cause   queryIncompleteCause
	}{
		{"slow", 300 * time.Millisecond, nil, reasonQueryBudget, ""},
		{"canceled", 8 * time.Millisecond, context.Canceled, reasonQueryIncomplete, queryIncompleteCanceled},
	} {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			f.policy.DownWindows = 2
			f.restartInMode(confirmationObserveOnly)
			f.prepare(time.Millisecond, 7*time.Millisecond, 8*time.Millisecond)
			a, b := f.queries.BeginQuery(&parser.EvalStmt{}), f.queries.BeginQuery(&parser.EvalStmt{})
			point := f.capture()
			s.Require().Equal(reasonConfirmingDown, f.core.Observe(&point).Reason)

			// Act
			f.clock.Advance(tc.elapsed)
			f.queryError = tc.err
			f.finishQuery(a)
			f.finishQuery(b)
			f.queryError = nil
			var observed observationResult
			decision := s.observeLow(f, &observed)

			// Assert
			s.Equal(Hold, decision.Action)
			s.Equal(tc.reason, decision.Reason)
			s.Equal(tc.cause, observed.incompleteQuery.cause)
			s.Equal(reasonConfirmingDown, f.low().Reason)
		})
	}
}

func (s *CoreSuite) TestSparseRangeDownscaleKeepsOtherGuards() {
	cases := []struct {
		name        string
		setup       func(*coreFixture)
		change      func(*coreFixture)
		resetReason Reason
		rangeReset  bool
	}{
		{
			name:        "enough range in both windows",
			change:      func(f *coreFixture) { f.querySeries = 2 },
			resetReason: reasonQueryShapeChanged,
			rangeReset:  true,
		},
		{
			name:        "append shape changes while range disappears",
			change:      func(f *coreFixture) { f.emitQueries, f.inputSamples = false, 256 },
			resetReason: reasonAppendShapeChanged,
		},
		{
			name:        "adjacent instant buckets",
			setup:       func(f *coreFixture) { f.queryKind = query.Instant },
			change:      func(f *coreFixture) { f.querySeries = 2 },
			resetReason: reasonQueryShapeChanged,
		},
		{
			name:        "instant replaces range",
			change:      func(f *coreFixture) { f.queryKind = query.Instant },
			resetReason: reasonQueryShapeChanged,
		},
		{
			name:  "failed range appears",
			setup: func(f *coreFixture) { f.emitQueries = false },
			change: func(f *coreFixture) {
				f.emitQueries = true
				f.queryError = errors.New("query failed")
			},
			resetReason: reasonQueryIncomplete,
		},
		{
			name: "range exceeds latency budget",
			setup: func(f *coreFixture) {
				f.emitQueries = false
				f.policy.QueryP95 = time.Millisecond
			},
			change:      func(f *coreFixture) { f.emitQueries = true },
			resetReason: reasonQueryBudget,
		},
		{
			name:        "at lower bound",
			setup:       func(f *coreFixture) { f.policy.MinShards = f.head.Shards },
			change:      func(f *coreFixture) { f.emitQueries = false },
			resetReason: reasonQueryShapeChanged,
			rangeReset:  true,
		},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			f.policy.DownWindows, f.policy.AllowSparseQueries = 2, true
			f.queryKind = query.Range
			if tc.setup != nil {
				tc.setup(f)
			}
			f.restartInMode(confirmationObserveOnly)
			s.Require().Equal(reasonConfirmingDown, f.low().Reason)

			// Act
			tc.change(f)
			var observed observationResult
			got := s.observeLow(f, &observed)

			// Assert
			s.Equal(Hold, got.Action)
			s.Equal(Decrease, observed.reset.direction)
			s.Equal(tc.resetReason, observed.reset.reason)
			s.Equal(tc.rangeReset, observed.reset.queryChanges[query.Range] != [queryShapeComponentCount]bool{})
		})
	}
}

func (s *CoreSuite) TestSparseRangeDownscaleMaintainsConfirmationAcrossExposureChanges() {
	cases := []struct {
		name   string
		first  int
		second int
	}{
		{"qualified to idle", 2, 0},
		{"idle to qualified", 0, 2},
		{"qualified to sparse", 2, 1},
		{"sparse to idle", 1, 0},
	}
	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			f.policy.DownWindows, f.policy.AllowSparseQueries = 2, true
			f.queryKind, f.emitQueries = query.Range, false
			f.restartInMode(confirmationObserveOnly)
			for range tc.first {
				f.recordQuery(8 * time.Millisecond)
			}
			s.Require().Equal(reasonConfirmingDown, f.low().Reason)

			// Act
			for range tc.second {
				f.recordQuery(8 * time.Millisecond)
			}
			var observed observationResult
			got := s.observeLow(f, &observed)

			// Assert
			s.Equal(Decrease, got.Action)
			s.Equal(uint16(1), got.CandidateShards)
			s.Equal(tc.second >= int(f.policy.MinQueryCalls), got.QueriesObserved)
			s.Zero(observed.reset)
		})
	}
}

func (s *CoreSuite) TestSparseRangeUpscaleKeepsShapeGuard() {
	// Arrange
	f := s.f
	f.policy.AllowSparseQueries = true
	f.queryKind = query.Range
	f.restartInMode(confirmationObserveOnly)
	s.Require().Equal(reasonConfirmingUp, f.high().Reason)

	// Act
	f.emitQueries = false
	got := f.high()

	// Assert
	s.Equal(Hold, got.Action)
	s.Equal(reasonConfirmingUp, got.Reason)
}

func (s *CoreSuite) TestSpareCapacityRequiresLongerConfirmationThanGrowth() {
	// Arrange
	first := s.f.low()
	second := s.f.low()

	// Act
	got := s.f.low()

	// Assert
	s.Equal(Hold, first.Action)
	s.Equal(Hold, second.Action)
	s.Equal(coreTestConfirmingDown, string(first.Reason))
	s.Equal(coreTestConfirmingDown, string(second.Reason))
	s.Equal(Decrease, got.Action)
	s.Equal(uint16(1), got.CandidateShards)
}

func (s *CoreSuite) TestStraddlingAppendBucketDoesNotProvePressureOrReserve() {
	// Arrange
	s.f.policy.UpWindows, s.f.policy.DownWindows = 1, 1
	s.f.restart()

	// Act
	got := s.f.step(time.Millisecond, 39*time.Millisecond, 8*time.Millisecond)

	// Assert
	s.Equal(Hold, got.Action)
	s.Equal("append_budget_uncertain", string(got.Reason))
	s.Zero(got.CandidateShards)
}

// observeLow drives an observe-only comparison with a real low-pressure window.
func (*CoreSuite) observeLow(f *coreFixture, observed *observationResult) Decision {
	input := f.prepare(time.Millisecond, 7*time.Millisecond, 8*time.Millisecond)

	return f.core.trialObserve(&input, f.core.qualifyTiming, nil, observed)
}
