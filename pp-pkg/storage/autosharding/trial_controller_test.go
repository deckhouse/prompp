package autosharding

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/query"
	"github.com/prometheus/prometheus/pp/go/storage/head/keeper"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
)

// TrialControllerSuite drives the real proposal kernel, evaluator, and observers against rotation receipts.
type TrialControllerSuite struct {
	suite.Suite
	f *trialFixture
}

func TestTrialControllerSuite(t *testing.T) {
	suite.Run(t, new(TrialControllerSuite))
}

func (s *TrialControllerSuite) SetupTest() {
	s.f = newTrialFixture(s.T())
}

func (s *TrialControllerSuite) TestAcceptedProbeWaitsForCoverageAndKeepsActual() {
	// Arrange
	f := s.f
	f.propose()
	f.ackProbe(nil)
	f.coverage.Warmed = 0

	// Act: append volume alone is insufficient while an active target is not warm.
	f.healthy()
	f.healthy()
	s.Equal(TrialWarmup, f.report.Phase)
	f.coverage.Warmed = f.coverage.Active
	f.healthy()
	s.Equal(TrialEvaluate, f.report.Phase)
	f.healthy()

	// Assert
	s.Equal(TrialObserve, f.report.Phase)
	s.Equal(EvaluationAccepted, f.report.Evaluation.Outcome)
	s.Equal(uint16(3), f.report.Actual.Shards)
	s.Equal([]*services.ReturnReservation{f.rotations.token}, f.rotations.released)
	s.Empty(f.rotations.returns)
}

func (s *TrialControllerSuite) TestAppliedCleanupFailureStopsFurtherProbes() {
	// Arrange
	f := s.f
	f.propose()
	cleanupErr := errors.New("cleanup failed after publication")

	// Act
	f.ackProbe(cleanupErr)

	// Assert
	s.Equal(TrialDegraded, f.report.Phase)
	s.Equal(uint16(3), f.report.Actual.Shards)
	s.Require().ErrorIs(f.report.Err, cleanupErr)
	s.Empty(f.rotations.returns)
}

func (s *TrialControllerSuite) TestCPUChangeKeepsActualAndReleasesReturn() {
	// Arrange
	f := s.f
	f.propose()
	f.ackProbe(nil)
	f.healthy()

	// Act: the candidate can no longer be compared with the baseline on a different CPU budget.
	f.process.Budget.QuotaCPUs = 2
	f.healthy()

	// Assert
	s.Equal(TrialObserve, f.report.Phase)
	s.Equal(reasonProfile, f.report.Reason)
	s.Equal(uint16(3), f.report.Actual.Shards)
	s.Equal([]*services.ReturnReservation{f.rotations.token}, f.rotations.released)
	s.Empty(f.rotations.returns)
}

func (s *TrialControllerSuite) TestConfirmedHarmReturnsOnceBeforeWarmup() {
	// Arrange
	f := s.f
	f.propose()
	f.ackProbe(nil)
	f.coverage.Warmed = 0
	f.healthy()

	// Act: a confirmed absolute query breach warrants compensation without warmup coverage.
	f.sample(time.Millisecond, 300*time.Millisecond)
	f.ackReturn(nil)

	// Assert
	s.Equal([]*services.ReturnReservation{f.rotations.token}, f.rotations.returns)
	s.Equal(TrialObserve, f.report.Phase)
	s.Equal(uint16(2), f.report.Actual.Shards)
	s.Equal(EvaluationRejected, f.report.Evaluation.Outcome)
	s.Equal(uint16(3), f.controller.rejected[0].Target)
}

func (s *TrialControllerSuite) TestDeadlineKeepsActualAndExhaustsExploration() {
	// Arrange
	f := s.f
	f.propose()
	f.ackProbe(nil)
	f.coverage.Warmed = 0

	// Act
	f.clock.Advance(f.controller.trial.evaluateBefore.Sub(f.clock.Now()))
	f.controller.sample(s.T().Context())

	// Assert
	s.Equal(TrialObserve, f.report.Phase)
	s.Equal(reasonTrialDeadline, f.report.Reason)
	s.Equal(uint16(3), f.report.Actual.Shards)
	s.Equal([]*services.ReturnReservation{f.rotations.token}, f.rotations.released)
	s.Empty(f.rotations.returns)

	f.sample(96*time.Millisecond, 8*time.Millisecond)
	f.sample(96*time.Millisecond, 8*time.Millisecond)
	s.Equal(reasonTrialExploration, f.report.Reason)
	s.Len(f.rotations.probes, 1)
}

func (s *TrialControllerSuite) TestFailedReturnDegradesWithoutLosingActual() {
	// Arrange
	f := s.f
	f.propose()
	f.ackProbe(nil)
	f.healthy()
	f.sample(time.Millisecond, 300*time.Millisecond)

	// Act
	f.ackReturn(services.ErrRotationBudget)

	// Assert
	s.Equal(TrialDegraded, f.report.Phase)
	s.Require().ErrorIs(f.report.Err, services.ErrRotationBudget)
	s.Equal(uint16(3), f.report.Actual.Shards)
	s.Equal([]*services.ReturnReservation{f.rotations.token}, f.rotations.returns)
}

func (s *TrialControllerSuite) TestOwnerIntervalHoldsQualifiedProbe() {
	// Arrange
	f := s.f
	f.rotations.status = services.ReshardStatus{Publications: 1, Remaining: time.Second}
	f.controller.sample(s.T().Context())

	// Act
	f.sample(96*time.Millisecond, 32*time.Millisecond)

	// Assert
	s.Equal(TrialObserve, f.report.Phase)
	s.Equal(reasonInterval, f.report.Reason)
	s.Equal(f.rotations.status, f.report.Reshard)
	s.Empty(f.rotations.probes)
}

func (s *TrialControllerSuite) TestKeeperRefusalsLeaveProbeBudgetAvailable() {
	f := s.f
	f.propose()
	source := f.report.Actual
	refusal := fmt.Errorf("reserve probe and return: %w", keeper.ErrorNoSlots)

	for range 3 {
		f.acknowledge(&services.RotationResult{Actual: source, Err: refusal})
		s.Require().ErrorIs(f.report.Err, keeper.ErrorNoSlots)
		s.Equal(TrialObserve, f.report.Phase)
		s.Equal(source, f.report.Actual)
		s.Zero(f.report.Reshard.Publications)

		f.sample(96*time.Millisecond, 32*time.Millisecond)
		s.Require().Equal(TrialPending, f.report.Phase)
	}

	f.ackProbe(nil)
	s.Equal(TrialWarmup, f.report.Phase)
	s.Equal(source.Generation+1, f.report.Actual.Generation)
	s.Equal(uint64(1), f.report.Reshard.Publications)
}

func (s *TrialControllerSuite) TestResourceRefusalConsumesProbeBudget() {
	f := s.f
	f.propose()
	source := f.report.Actual

	f.acknowledge(&services.RotationResult{Actual: source, Err: services.ErrRotationBudget})
	s.Require().ErrorIs(f.report.Err, services.ErrRotationBudget)
	f.sample(96*time.Millisecond, 32*time.Millisecond)

	s.Equal(reasonTrialExploration, f.report.Reason)
	s.Equal(source, f.report.Actual)
	s.Len(f.rotations.probes, 1)
}

func (s *TrialControllerSuite) TestPreparingAppendDoesNotTriggerReturnButCancellationDoes() {
	// Arrange: establish a candidate observation, then leave one append in preparation.
	f := s.f
	f.propose()
	f.ackProbe(nil)
	f.coverage.Warmed = 0
	f.healthy()
	call := f.append.Begin()
	f.healthy()
	s.Equal(TrialWarmup, f.report.Phase)
	s.Empty(f.rotations.returns)

	// Act: the same call enters admission and fails instead of finishing normally.
	call.SetInput(f.inputSamples, 1)
	call.Wait()
	call.Finish(0, 0, 0, context.DeadlineExceeded)
	f.healthy()

	// Assert
	s.Equal(TrialReturning, f.report.Phase)
	s.Equal(reasonTrialInput, f.report.Reason)
	s.Equal([]*services.ReturnReservation{f.rotations.token}, f.rotations.returns)
}

func (s *TrialControllerSuite) TestScheduleMustFitEntireProbeAndReturn() {
	// Arrange
	f := s.f
	f.controller.sample(s.T().Context())
	point := f.prepare(96*time.Millisecond, 8*time.Millisecond, 32*time.Millisecond)
	policy := &f.controller.policy
	f.next = f.clock.Now().Add(policy.PublishTimeout).Add(policy.TrialTimeout).Add(policy.ReturnTimeout)

	// Act: admission is exclusive of the timer boundary.
	f.controller.observe(s.T().Context(), &TrialSample{Input: point}, trialSampleTiming{})

	// Assert
	s.Equal(TrialObserve, f.report.Phase)
	s.Equal(reasonTrialSchedule, f.report.Reason)
	s.Empty(f.rotations.probes)
}

func (s *TrialControllerSuite) TestWatchdogDetectsLateQueryBreachWithoutAppendExposure() {
	// Arrange
	f := s.f
	f.expireIdleProbe()
	f.queryWindow(8*time.Millisecond, 1)
	s.Equal(reasonQueryExposure, f.report.Reason, "one returned query is not enough")
	f.queryWindow(8*time.Millisecond, 0)
	s.Equal(reasonQueryExposure, f.report.Reason, "an empty tick is not idle again")

	// Act: range queries exceed budget while the instant class still lacks exposure.
	f.queryKind = query.Range
	f.queryWindow(300*time.Millisecond, 2)

	// Assert: keep actual S and report the breach without a reserved return or a new probe.
	s.Equal(reasonTrialReturnUnsafe, f.report.Reason)
	s.Equal(reasonQueryBudget, f.report.Evaluation.Reason)
	s.False(f.report.Evaluation.QueriesObserved)
	s.Equal(uint16(3), f.report.Actual.Shards)
	s.Equal([]*services.ReturnReservation{f.rotations.token}, f.rotations.released)
	s.Empty(f.rotations.returns)
	s.Empty(f.rotations.lateReturns)
	s.Len(f.rotations.probes, 1)
}

func (s *TrialControllerSuite) TestWatchdogFailedLateReturnDoesNotRetry() {
	for _, tc := range []struct {
		name           string
		rejectOnSubmit bool
	}{
		{name: "submission rejection", rejectOnSubmit: true},
		{name: "acknowledgement failure"},
	} {
		s.Run(tc.name, func() {
			// Arrange
			f := newTrialFixture(s.T())
			f.expireIdleProbe()
			f.emitQueries = true
			f.queryError = context.DeadlineExceeded
			if tc.rejectOnSubmit {
				f.rotations.lateReturnErr = services.ErrRotationBudget
			}

			// Act
			f.sample(time.Millisecond, 8*time.Millisecond)
			if !tc.rejectOnSubmit {
				s.Equal(reasonTrialQueries, f.report.Reason)
				f.ackReturn(services.ErrRotationBudget)
			}
			f.sample(time.Millisecond, 8*time.Millisecond)

			// Assert
			s.Require().ErrorIs(f.report.Err, services.ErrRotationBudget)
			s.Equal(TrialDegraded, f.report.Phase)
			s.Equal(reasonTrialReturn, f.report.Reason)
			s.Equal(uint16(3), f.report.Actual.Shards)
			s.Len(f.rotations.probes, 1)
			s.Len(f.rotations.lateReturns, 1)
			s.Empty(f.rotations.returns)
			s.Zero(f.controller.rejected[0].Target)
		})
	}
}

func (s *TrialControllerSuite) TestWatchdogInvalidatesOnControlAndCPUEpochs() {
	for _, tc := range []struct {
		name   string
		change func(*trialFixture)
		reason Reason
	}{
		{"reload", func(f *trialFixture) { f.rotations.epoch++ }, reasonPolicy},
		{"pin", func(f *trialFixture) { f.input.PinnedShards = f.head.Shards }, reasonPinned},
		{"cpu_quota", func(f *trialFixture) { f.process.Budget.QuotaCPUs /= 2 }, reasonProfile},
		{"reshard_round_trip", func(f *trialFixture) { f.rotations.status.Publications += 2 }, reasonTrialIdentity},
	} {
		s.Run(tc.name, func() {
			// Arrange
			f := newTrialFixture(s.T())
			f.expireIdleProbe()

			// Act
			tc.change(f)
			f.queryWindow(300*time.Millisecond, 2)

			// Assert
			s.Equal(tc.reason, f.report.Reason)
			s.Nil(f.controller.watchdog)
			s.Len(f.rotations.probes, 1)
			s.Empty(f.rotations.returns)
		})
	}
}

func (s *TrialControllerSuite) TestWatchdogRejectsUnsafePreviousShards() {
	for _, tc := range []struct {
		name   string
		change func(*trialFixture)
		reason Reason
	}{
		{
			name:   "stale baseline",
			change: func(f *trialFixture) { f.controller.policy.Evaluation.MaxBaselineAge = time.Second },
			reason: reasonTrialStale,
		},
		{
			name:   "different input shape",
			change: func(f *trialFixture) { f.inputSamples *= 4 },
			reason: reasonTrialReturnUnsafe,
		},
		{
			name:   "previous count outside policy",
			change: func(f *trialFixture) { f.controller.policy.Evaluation.Core.MinShards = f.head.Shards },
			reason: reasonTrialReturnUnsafe,
		},
	} {
		s.Run(tc.name, func() {
			// Arrange
			f := newTrialFixture(s.T())
			f.expireIdleProbe()
			f.emitQueries = true
			tc.change(f)

			// Act
			f.sample(time.Millisecond, 300*time.Millisecond)

			// Assert
			s.Equal(TrialObserve, f.report.Phase)
			s.Equal(tc.reason, f.report.Reason)
			s.Equal(reasonQueryBudget, f.report.Evaluation.Reason)
			s.False(f.report.Evaluation.QueriesObserved)
			s.Empty(f.rotations.lateReturns)
			s.Len(f.rotations.probes, 1)
		})
	}
}

func (s *TrialControllerSuite) TestWatchdogRejectsPreviousShardsWithGrowingBacklog() {
	// Arrange: the previous count handled completed calls below the hard ceiling, but left input waiting.
	f := s.f
	f.allowIdleProbe()
	f.controller.sample(s.T().Context())
	waiting := f.append.Begin()
	waiting.SetInput(f.inputSamples, 1)
	waiting.Wait()
	f.sample(96*time.Millisecond, 0)
	s.Require().Equal(TrialPending, f.report.Phase)
	f.ackProbe(nil)
	waiting.Finish(0, 0, 0, context.Canceled)
	f.expirePublishedIdleProbe()
	f.emitQueries = true

	// Act
	f.sample(time.Millisecond, 300*time.Millisecond)

	// Assert
	s.Equal(reasonTrialReturnUnsafe, f.report.Reason)
	s.Equal(reasonQueryBudget, f.report.Evaluation.Reason)
	s.Empty(f.rotations.lateReturns)
}

func (s *TrialControllerSuite) TestWatchdogReturnsAfterReconfirmationOutsideInterval() {
	// Arrange
	f := s.f
	f.expireIdleProbe()
	f.emitQueries = true
	f.rotations.status.Remaining = time.Second
	probeIncrement := services.RotationResources{MemoryBytes: coreTestMiB, FDs: 1, WALBytes: coreTestMiB}
	directionBudget := services.RotationBudget{Probe: probeIncrement, MaxRSSBytes: 1024 * coreTestMiB, MaxBacklog: 4}
	f.controller.source.Budget = func(from, target uint16) (services.RotationBudget, error) {
		s.Equal(uint16(3), from)
		s.Equal(uint16(2), target)

		return directionBudget, nil
	}

	// Act: no late return can use a breach detected before the interval or on a different head.
	f.sample(time.Millisecond, 300*time.Millisecond)
	s.Equal(reasonInterval, f.report.Reason)
	s.Equal(reasonQueryBudget, f.report.Evaluation.Reason)
	f.rotations.status.Remaining = 0
	f.head.Generation++
	f.sample(time.Millisecond, 300*time.Millisecond)
	s.Equal(reasonQueryExposure, f.report.Reason)
	s.Empty(f.rotations.lateReturns)
	f.next = f.clock.Now().Add(2 * time.Second)
	f.sample(time.Millisecond, 300*time.Millisecond)

	// Assert: one directed request, no lease, and actual changes only on the receipt.
	s.Equal(TrialReturning, f.report.Phase)
	s.Equal(reasonQueryBudget, f.report.Reason)
	s.Equal(uint16(3), f.report.Actual.Shards)
	s.Equal([]*services.ReturnReservation{f.rotations.token}, f.rotations.released)
	s.Empty(f.rotations.returns)
	s.Require().Len(f.rotations.lateReturns, 1)
	attempt := &f.rotations.lateReturns[0]
	s.Equal(f.report.Actual, attempt.request.Source)
	s.Equal(f.head.Generation, attempt.request.Source.Generation)
	s.Equal(uint16(2), attempt.request.Target)
	s.Equal(f.rotations.epoch, attempt.request.PolicyEpoch)
	s.Equal(f.rotations.status.Publications, attempt.publication)
	s.True(attempt.request.ProbeBefore.IsZero())
	s.Equal(f.next, attempt.request.PublishBefore)
	directionBudget.Probe, directionBudget.Return = services.RotationResources{}, probeIncrement
	s.Equal(directionBudget, attempt.budget)

	f.ackReturn(nil)
	s.Equal(TrialObserve, f.report.Phase)
	s.Equal(uint16(2), f.report.Actual.Shards)
	s.Equal(reasonBackoff, f.report.Reason)
	s.Equal(EvaluationRejected, f.report.Evaluation.Outcome)
	s.Equal(uint16(3), f.controller.rejected[0].Target)
	s.Equal(uint64(2), f.report.Reshard.Publications)
}

func (s *TrialControllerSuite) TestWatchdogSurvivesSameShardRotationWithoutReusingQueryWindow() {
	// Arrange
	f := s.f
	f.expireIdleProbe()
	f.queryWindow(8*time.Millisecond, 1)

	// Act: same-S changes generation only; the new window cannot count the old generation.
	f.head.Generation++
	f.queryWindow(8*time.Millisecond, 1)
	s.Equal(reasonQueryExposure, f.report.Reason)
	f.queryWindow(8*time.Millisecond, 1)
	s.Equal(reasonQueryExposure, f.report.Reason)
	f.queryWindow(8*time.Millisecond, 1)

	// Assert: sufficient fresh exposure clears the watchdog without publishing a head.
	s.Equal(reasonQualified, f.report.Reason)
	s.True(f.report.Evaluation.QueriesObserved)
	s.False(f.report.Evaluation.RelativeQueriesObserved)
	s.Equal(f.head.Generation, f.report.Actual.Generation)
	s.Nil(f.controller.watchdog)
	s.Len(f.rotations.probes, 1)
	s.Empty(f.rotations.returns)
}

func (s *TrialControllerSuite) TestWatchdogWaitsAfterAcceptingAnIdleProbe() {
	// Arrange
	f := s.f
	f.allowIdleProbe()
	f.propose()
	f.ackProbe(nil)

	// Act: the candidate improves appends while queries remain absent.
	f.healthy()
	f.healthy()
	f.healthy()

	// Assert: append acceptance releases the keeper slot but does not pass the query guard.
	s.Equal(EvaluationAccepted, f.report.Evaluation.Outcome)
	s.False(f.report.Evaluation.QueriesObserved)
	s.Equal([]*services.ReturnReservation{f.rotations.token}, f.rotations.released)
	f.sample(96*time.Millisecond, 0)
	f.sample(96*time.Millisecond, 0)
	s.Equal(reasonQueryIdle, f.report.Reason)
	s.Len(f.rotations.probes, 1)
}

func (s *TrialControllerSuite) TestAppendDrivenWatchdogBlocksNextProbeOnRelativeRegression() {
	f := s.f
	f.controller.core.policy.AllowSparseQueries = true
	f.controller.policy.Evaluation.Core.AllowSparseQueries = true
	f.controller.evaluator.policy.Core.AllowSparseQueries = true
	f.controller.evaluator.policy.MaxQueryRegressionPct = 25
	f.controller.policy.Evaluation.MaxQueryRegressionPct = 25
	f.controller.policy.MaxProbes = 2
	f.controller.sample(f.tb.Context())
	f.sample(96*time.Millisecond, 8*time.Millisecond)
	s.Require().Equal(TrialPending, f.report.Phase)
	f.ackProbe(nil)
	f.emitQueries = false
	f.healthy()
	f.healthy()
	f.healthy()
	s.Equal(EvaluationAccepted, f.report.Evaluation.Outcome)
	s.False(f.report.Evaluation.QueriesObserved)

	f.queryWindow(0, 0)
	f.queryWindow(64*time.Millisecond, 2)
	s.Equal(reasonTrialQueryRegression, f.report.Evaluation.Reason)
	s.Equal(EvaluationRejected, f.report.Evaluation.Outcome)

	// Sparse windows do not erase the proven breach or make a previous count safe to return to.
	for range 4 {
		f.healthy()
	}
	s.Equal(reasonTrialQueryRegression, f.report.Reason)
	s.Len(f.rotations.probes, 1)
	s.Empty(f.rotations.lateReturns)
}

func (s *TrialControllerSuite) TestWorkloadChangeDoesNotTriggerReturn() {
	// Arrange
	f := s.f
	f.propose()
	f.ackProbe(nil)
	f.healthy()

	// Act
	f.input.Observation.Profile++
	f.sample(time.Millisecond, 300*time.Millisecond)

	// Assert
	s.Equal(TrialObserve, f.report.Phase)
	s.Equal(reasonProfile, f.report.Reason)
	s.Equal(uint16(3), f.report.Actual.Shards)
	s.Equal([]*services.ReturnReservation{f.rotations.token}, f.rotations.released)
	s.Empty(f.rotations.returns)
}

func (s *TrialControllerSuite) TestPublishedTrialOutsideScopeKeepsSafetyChecks() {
	for _, test := range []struct {
		name       string
		queryTime  time.Duration
		wantPhase  TrialPhase
		wantReason Reason
	}{
		{
			name: "unknown_benefit", queryTime: 8 * time.Millisecond,
			wantPhase: TrialObserve, wantReason: reasonTrialScope,
		},
		{
			name: "known_breach", queryTime: 300 * time.Millisecond,
			wantPhase: TrialReturning, wantReason: reasonQueryBudget,
		},
	} {
		s.Run(test.name, func() {
			f := newTrialFixture(s.T())
			f.propose()
			f.ackProbe(nil)
			f.healthy()
			f.controller.source.InScope = func(*TrialSample) bool { return false }

			f.sample(time.Millisecond, test.queryTime)

			s.Equal(test.wantPhase, f.report.Phase)
			s.Equal(test.wantReason, f.report.Reason)
		})
	}
}

// trialFixture combines real observation windows with deterministic owner acknowledgements.
type trialFixture struct {
	*coreFixture
	controller *trialController
	rotations  trialTestRotations
	coverage   TargetCoverage
	next       time.Time
	report     TrialReport
}

// newTrialFixture supplies an explicit short policy without using production defaults.
func newTrialFixture(t *testing.T) *trialFixture {
	t.Helper()
	f := &trialFixture{
		coreFixture: newCoreFixture(t),
		rotations:   trialTestRotations{token: new(services.ReturnReservation), epoch: 1},
		coverage:    TargetCoverage{Active: 1, Warmed: 1},
	}
	f.next = f.clock.Now().Add(time.Hour)
	f.head.Series = evaluationTestSeries
	f.policy.UpWindows = 1
	f.policy.MinReshardInterval = time.Second
	policy := TrialPolicy{
		Evaluation: EvaluationPolicy{
			Core: f.policy, MaxRateDriftPct: 50, MinImprovementPct: 5,
			MinHeadAge: time.Second, MinHeadSeries: 50, MaxHeadAgeDifference: time.Minute,
			MaxBaselineAge: time.Minute, MaxRetainedHeadsDifference: 1,
		},
		Warmup: WarmupPolicy{
			MinAge: time.Second, MinSeries: 50, MinCoverage: 1,
			MinCompletedSamples: 16, MaxCacheMissFraction: 0.1,
		},
		SampleInterval: time.Second, PublishTimeout: time.Second, TrialTimeout: 15 * time.Second,
		ReturnTimeout: time.Second, Cooldown: time.Second, MaxProbes: 1,
	}
	core, err := New(&policy.Evaluation.Core, f.append.Now())
	require.NoError(t, err)
	require.NoError(t, policy.validate())
	f.controller = &trialController{
		policy: policy, core: core, evaluator: Evaluator{policy: policy.Evaluation},
		source: TrialSource{
			Clock: f.clock, Now: f.append.Now, Rotations: &f.rotations,
			Read:      func(context.Context) TrialSample { return TrialSample{Input: f.capture(), Coverage: f.coverage} },
			NextTimer: func() time.Time { return f.next },
			Budget: func(_, _ uint16) (services.RotationBudget, error) {
				return services.RotationBudget{MaxRSSBytes: 1024 * coreTestMiB}, nil
			},
			Report: func(report *TrialReport) { f.report = *report },
		},
	}

	return f
}

// ackProbe publishes the experimental candidate as a distinct generation with a reset admission epoch.
func (f *trialFixture) ackProbe(cleanupErr error) {
	f.tb.Helper()
	f.head.ID = "trial-head"
	f.head.Generation++
	f.head.Shards = f.rotations.probes[0].Target
	f.head.CreatedAt = f.clock.Now()
	f.head.RetainedHeads++
	point := f.capture()
	f.acknowledge(&services.RotationResult{
		Actual: trialHead(&point.Observation), Applied: true, PublishedAt: f.clock.Now(), Return: f.rotations.token,
		Err: cleanupErr,
	})
}

// ackReturn simulates the owner's one permitted compensating receipt.
func (f *trialFixture) ackReturn(returnErr error) {
	f.tb.Helper()
	require.Equal(f.tb, TrialReturning, f.report.Phase)
	applied := returnErr == nil
	if applied {
		f.head.ID = "return-head"
		f.head.Generation++
		f.head.Shards = f.rotations.probes[0].Source.Shards
	}
	point := f.capture()
	f.acknowledge(&services.RotationResult{
		Actual: trialHead(&point.Observation), Applied: applied, PublishedAt: f.clock.Now(), Err: returnErr,
	})
}

// acknowledge delivers the owner's receipt after the operation and cleanup.
func (f *trialFixture) acknowledge(result *services.RotationResult) {
	f.tb.Helper()
	if result.Applied {
		f.rotations.status.Publications++
	}

	f.rotations.completion <- result
	close(f.rotations.completion)
	require.NoError(f.tb, f.controller.handleReceipt(<-f.controller.pending))
}

// healthy records enough append/query activity for one qualified trial interval.
func (f *trialFixture) healthy() {
	f.sample(time.Millisecond, 8*time.Millisecond)
}

// propose supplies a qualified high-pressure baseline and receives one probe submission.
func (f *trialFixture) propose() {
	f.tb.Helper()
	f.controller.sample(f.tb.Context())
	f.sample(96*time.Millisecond, 32*time.Millisecond)
	require.Equal(f.tb, TrialPending, f.report.Phase)
	require.Len(f.tb, f.rotations.probes, 1)
}

// sample advances the real observer counters before stepping the serial owner.
func (f *trialFixture) sample(wait, q time.Duration) {
	f.prepare(wait, 7*time.Millisecond, q)
	f.controller.sample(f.tb.Context())
}

// allowIdleProbe enables the policy in both the proposal kernel and the candidate evaluator.
func (f *trialFixture) allowIdleProbe() {
	f.emitQueries = false
	f.controller.core.policy.AllowQueryIdle = true
	f.controller.policy.Evaluation.Core.AllowQueryIdle = true
	f.controller.evaluator.policy.Core.AllowQueryIdle = true
	f.controller.policy.MaxProbes = 2
}

// expireIdleProbe publishes an idle probe and lets its evaluation deadline expire.
func (f *trialFixture) expireIdleProbe() {
	f.tb.Helper()
	f.allowIdleProbe()
	f.propose()
	f.ackProbe(nil)
	f.expirePublishedIdleProbe()
}

// expirePublishedIdleProbe leaves the actual count live and starts the watchdog windows.
func (f *trialFixture) expirePublishedIdleProbe() {
	f.tb.Helper()
	f.healthy()
	f.clock.Advance(f.controller.trial.evaluateBefore.Sub(f.clock.Now()))
	f.controller.sample(f.tb.Context())
	require.Equal(f.tb, reasonTrialDeadline, f.report.Reason)
	require.Equal(f.tb, []*services.ReturnReservation{f.rotations.token}, f.rotations.released)
	f.queryWindow(0, 0)
}

// queryWindow advances the query observer without providing any new append exposure.
func (f *trialFixture) queryWindow(latency time.Duration, calls int) {
	f.clock.Advance(f.interval)
	for range calls {
		f.recordQuery(latency)
	}
	f.controller.sample(f.tb.Context())
}

// trialTestLateReturn records the request, exact budget and bound publication without granting a lease.
type trialTestLateReturn struct {
	request     services.RotationRequest
	budget      services.RotationBudget
	publication uint64
}

// trialTestRotations records requested operations and controls when publication acknowledgements arrive.
type trialTestRotations struct {
	epoch         uint64
	token         *services.ReturnReservation
	completion    chan *services.RotationResult
	probes        []services.RotationRequest
	returns       []*services.ReturnReservation
	lateReturns   []trialTestLateReturn
	lateReturnErr error
	released      []*services.ReturnReservation
	status        services.ReshardStatus
	interval      time.Duration
}

// ConfigureReshardInterval records the interval bound by the controller startup.
func (r *trialTestRotations) ConfigureReshardInterval(interval time.Duration) error {
	r.interval = interval

	return nil
}

// PolicyEpoch returns the epoch the test owner currently admits.
func (r *trialTestRotations) PolicyEpoch() uint64 {
	return r.epoch
}

// ReleaseReturn records which live token was relinquished without changing the active head.
func (r *trialTestRotations) ReleaseReturn(reservation *services.ReturnReservation) {
	r.released = append(r.released, reservation)
}

// ReshardStatus returns the publication evidence supplied to the test owner.
func (r *trialTestRotations) ReshardStatus() services.ReshardStatus {
	return r.status
}

// Submit records a proposed transition but does not claim it has published.
func (r *trialTestRotations) Submit(
	_ context.Context,
	request *services.RotationRequest,
	_ *services.RotationBudget,
) (<-chan *services.RotationResult, error) {
	r.probes = append(r.probes, *request)
	r.completion = make(chan *services.RotationResult, 1)

	return r.completion, nil
}

// SubmitLateReturn records a one-shot attempt including attempts refused synchronously.
func (r *trialTestRotations) SubmitLateReturn(
	_ context.Context,
	request *services.RotationRequest,
	budget *services.RotationBudget,
	publication uint64,
) (<-chan *services.RotationResult, error) {
	r.lateReturns = append(r.lateReturns, trialTestLateReturn{
		request: *request, budget: *budget, publication: publication,
	})
	if r.lateReturnErr != nil {
		return nil, r.lateReturnErr
	}

	r.completion = make(chan *services.RotationResult, 1)

	return r.completion, nil
}

// SubmitReturn records which reservation was used for a compensating transition.
func (r *trialTestRotations) SubmitReturn(
	_ context.Context,
	reservation *services.ReturnReservation,
) (<-chan *services.RotationResult, error) {
	r.returns = append(r.returns, reservation)
	r.completion = make(chan *services.RotationResult, 1)

	return r.completion, nil
}
