package autosharding

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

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

func (s *TrialControllerSuite) TestScheduleMustFitEntireProbeAndReturn() {
	// Arrange
	f := s.f
	f.controller.sample(s.T().Context())
	point := f.prepare(96*time.Millisecond, 8*time.Millisecond, 32*time.Millisecond)
	policy := &f.controller.policy
	f.next = f.clock.Now().Add(policy.PublishTimeout).Add(policy.TrialTimeout).Add(policy.ReturnTimeout)

	// Act: admission is exclusive of the timer boundary.
	f.controller.observe(s.T().Context(), &point)

	// Assert
	s.Equal(TrialObserve, f.report.Phase)
	s.Equal(reasonTrialSchedule, f.report.Reason)
	s.Empty(f.rotations.probes)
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
func (f *trialFixture) sample(wait, query time.Duration) {
	f.prepare(wait, 7*time.Millisecond, query)
	f.controller.sample(f.tb.Context())
}

// trialTestRotations records requested operations and controls when publication acknowledgements arrive.
type trialTestRotations struct {
	epoch      uint64
	token      *services.ReturnReservation
	completion chan *services.RotationResult
	probes     []services.RotationRequest
	returns    []*services.ReturnReservation
	released   []*services.ReturnReservation
	status     services.ReshardStatus
	interval   time.Duration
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

// SubmitReturn records which reservation was used for a compensating transition.
func (r *trialTestRotations) SubmitReturn(
	_ context.Context,
	reservation *services.ReturnReservation,
) (<-chan *services.RotationResult, error) {
	r.returns = append(r.returns, reservation)
	r.completion = make(chan *services.RotationResult, 1)

	return r.completion, nil
}
