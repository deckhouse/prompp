package autosharding

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/query"
	"github.com/prometheus/prometheus/promql/parser"
)

// evaluationTestSeries is the synthetic cardinality of each warmed head, not an estimated target coverage.
const evaluationTestSeries = 100

// EvaluationSuite uses real observers and one fake clock to compare independently qualified head intervals.
type EvaluationSuite struct {
	suite.Suite
	f        *coreFixture
	policy   EvaluationPolicy
	duration time.Duration
}

func TestEvaluationSuite(t *testing.T) {
	suite.Run(t, new(EvaluationSuite))
}

func (s *EvaluationSuite) SetupTest() {
	s.f = newCoreFixture(s.T())
	s.duration = 4 * time.Second
	s.policy = EvaluationPolicy{
		Core: s.f.policy, MaxQueryRegressionPct: 25, MinImprovementPct: 5,
		MaxRateDriftPct: 10, MaxSeriesDriftPct: 10,
		MinHeadAge: 5 * time.Second, MinHeadSeries: 50,
		MaxHeadAgeDifference: time.Second, MaxBaselineAge: time.Minute, MaxRetainedHeadsDifference: 1,
	}
}

func (s *EvaluationSuite) TestAbsoluteGuardsApplyBeforeWarmupOrBaselineComparison() {
	cases := []struct {
		name     string
		change   func()
		wait     time.Duration
		query    time.Duration
		expected Reason
	}{
		{
			name: "append safety", change: func() {}, wait: 600 * time.Millisecond,
			query: 8 * time.Millisecond, expected: reasonSafety,
		},
		{
			name: "query safety", change: func() {}, wait: time.Millisecond,
			query: 300 * time.Millisecond, expected: reasonQueryBudget,
		},
		{
			name: "resources", change: func() { s.f.process.RSSBytes = s.policy.Core.MaxRSSBytes + 1 },
			wait: time.Millisecond, query: 8 * time.Millisecond, expected: reasonResource,
		},
		{
			name: "append safety with uncertain query", change: func() {}, wait: 600 * time.Millisecond,
			query: 100 * time.Millisecond, expected: reasonSafety,
		},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			s.SetupTest()
			baseline := s.interval(
				2,
				192*time.Millisecond,
				16*time.Millisecond,
				32*time.Millisecond,
			)
			s.policy.MinHeadAge = time.Hour
			tc.change()
			trial := Trial{Baseline: baseline, Candidate: s.interval(
				3,
				tc.wait,
				8*time.Millisecond,
				tc.query,
			)}

			// Act
			result := s.evaluate(&trial)

			// Assert
			s.Equal(EvaluationRejected, result.Outcome)
			s.Equal(tc.expected, result.Reason)
			s.False(result.TargetMet)
		})
	}
}

func (s *EvaluationSuite) TestAcceptedDownscaleDoesNotRequireFasterAppend() {
	// Arrange
	trial := Trial{
		Baseline: s.interval(
			4,
			0,
			time.Millisecond,
			32*time.Millisecond,
		),
		Candidate: s.interval(
			2,
			time.Millisecond,
			7*time.Millisecond,
			8*time.Millisecond,
		),
	}

	// Act
	result := s.evaluate(&trial)

	// Assert
	s.Equal(EvaluationAccepted, result.Outcome)
	s.Equal(reasonTrialReserve, result.Reason)
	s.True(result.TargetMet)
}

func (s *EvaluationSuite) TestHeadAgeDifferenceAfterKeeperRetention() {
	for _, step := range []struct {
		name       string
		source     uint16
		target     uint16
		wait       time.Duration
		acceptance Reason
	}{
		{"upscale", 2, 3, 192 * time.Millisecond, reasonTrialTarget},
		{"downscale", 3, 2, time.Millisecond, reasonTrialReserve},
	} {
		s.Run(step.name, func() {
			const ageLimit = time.Minute
			const keeperRetention = 5 * time.Minute
			for _, tc := range []struct {
				name    string
				gap     time.Duration
				outcome EvaluationOutcome
				reason  Reason
			}{
				{"at the age limit", ageLimit, EvaluationAccepted, step.acceptance},
				{"just over the age limit", ageLimit + time.Nanosecond, EvaluationInconclusive, reasonTrialWarmup},
				{"after keeper retention", keeperRetention, EvaluationInconclusive, reasonTrialWarmup},
			} {
				s.Run(tc.name, func() {
					// Arrange: hold the exposure, cardinality and input constant; only source age changes.
					s.SetupTest()
					s.policy.MaxHeadAgeDifference = ageLimit
					s.policy.MaxBaselineAge = 30 * time.Second
					s.f.head.Shards = step.source
					s.f.head.Series = evaluationTestSeries
					s.f.head.CreatedAt = s.f.clock.Now().Add(-tc.gap)
					trial := Trial{
						Baseline:  s.intervalOfCurrentHead(step.wait, time.Millisecond, 32*time.Millisecond),
						Candidate: s.interval(step.target, time.Millisecond, 7*time.Millisecond, 8*time.Millisecond),
					}

					// Act.
					result := s.evaluate(&trial)

					// Assert: insufficient comparability is not evidence that the new shard count is harmful.
					s.Equal(tc.outcome, result.Outcome)
					s.Equal(tc.reason, result.Reason)
					s.Equal(tc.outcome == EvaluationAccepted, result.TargetMet)
				})
			}
		})
	}
}

func (s *EvaluationSuite) TestAppendFailureIsNotLowLatencySuccess() {
	// Arrange
	trial := s.upscale()
	call := s.f.append.Begin()
	call.SetInput(16, 4)
	call.Wait()
	call.Admit(s.f.head.ID, s.f.head.Generation)
	call.Finish(0, 0, 0, errors.New("append failed"))
	point := s.f.capture()
	trial.Candidate.After, trial.Candidate.Now = point.Observation, point.Now

	// Act
	result := s.evaluate(&trial)

	// Assert
	s.Equal(EvaluationRejected, result.Outcome)
	s.Equal(reasonTrialInput, result.Reason)
}

func (s *EvaluationSuite) TestChangedEvidenceDoesNotRequestACompensatingRotation() {
	cases := []struct {
		name     string
		change   func(*Trial)
		expected Reason
	}{
		{coreTestPolicyCase, func(t *Trial) {
			t.Candidate.Before.Epoch++
			t.Candidate.After.Epoch++
		}, reasonPolicy},
		{"workload", func(t *Trial) {
			t.Candidate.Before.Profile++
			t.Candidate.After.Profile++
		}, reasonProfile},
		{"stale baseline", func(*Trial) { s.policy.MaxBaselineAge = time.Second }, reasonTrialStale},
		{"negative clock", func(t *Trial) { t.Candidate.Now = -1 }, reasonClock},
		{"epoch inside window", func(t *Trial) { t.Candidate.After.Epoch++ }, reasonPolicy},
		{"warmup age", func(*Trial) { s.policy.MinHeadAge = time.Hour }, reasonTrialWarmup},
		{"warmup series", func(*Trial) { s.policy.MinHeadSeries = evaluationTestSeries + 1 }, reasonTrialWarmup},
		{"same shards", func(t *Trial) { t.Candidate = t.Baseline }, reasonTrialIdentity},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			s.SetupTest()
			trial := s.upscale()
			tc.change(&trial)

			// Act
			result := s.evaluate(&trial)

			// Assert
			s.Equal(EvaluationInconclusive, result.Outcome)
			s.Equal(tc.expected, result.Reason)
		})
	}
}

func (s *EvaluationSuite) TestChangedHeadProfileCannotMasqueradeAsShardBenefit() {
	cases := []struct {
		name     string
		change   func()
		expected Reason
	}{
		{"offered rate", func() { s.duration = 3 * time.Second }, reasonTrialLoad},
		{"input size", func() { s.f.inputSamples = 32 }, reasonTrialShape},
		{"query shape", func() { s.f.querySeries = 32 }, reasonTrialShape},
		{"cpu", func() { s.f.process.Budget.GOMAXPROCS++ }, "cpu_changed"},
		{"cardinality", func() { s.f.head.Series = 2 * evaluationTestSeries }, reasonTrialShape},
		{"layout", func() { s.f.head.RetainedHeads = 2 }, reasonTrialLayout},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			s.SetupTest()
			baseline := s.interval(
				2,
				192*time.Millisecond,
				16*time.Millisecond,
				32*time.Millisecond,
			)
			tc.change()
			trial := Trial{Baseline: baseline, Candidate: s.interval(
				3,
				time.Millisecond,
				7*time.Millisecond,
				8*time.Millisecond,
			)}

			// Act
			result := s.evaluate(&trial)

			// Assert
			s.Equal(EvaluationInconclusive, result.Outcome)
			s.Equal(tc.expected, result.Reason)
		})
	}
}

func (s *EvaluationSuite) TestCheaperAdmissionCannotHideSlowerAppend() {
	// Arrange
	s.policy.Core.AppendSafetyP95 = time.Second
	trial := Trial{
		Baseline: s.interval(
			2,
			192*time.Millisecond,
			16*time.Millisecond,
			32*time.Millisecond,
		),
		Candidate: s.interval(
			3,
			time.Millisecond,
			300*time.Millisecond,
			8*time.Millisecond,
		),
	}

	// Act
	result := s.evaluate(&trial)

	// Assert
	s.Equal(EvaluationInconclusive, result.Outcome)
	s.Equal(reasonTrialUncertain, result.Reason)
}

func (s *EvaluationSuite) TestDownscaleCannotAcceptGrowingBacklog() {
	// Arrange
	trial := Trial{
		Baseline: s.interval(
			4,
			time.Millisecond,
			7*time.Millisecond,
			32*time.Millisecond,
		),
		Candidate: s.interval(
			2,
			time.Millisecond,
			7*time.Millisecond,
			8*time.Millisecond,
		),
	}
	pending := s.f.append.Begin()
	pending.SetInput(16, 4)
	pending.Wait()
	s.policy.MaxRateDriftPct = 60
	point := s.f.capture()
	trial.Candidate.After, trial.Candidate.Now = point.Observation, point.Now

	// Act
	result := s.evaluate(&trial)

	// Assert
	s.Equal(EvaluationRejected, result.Outcome)
	s.Equal(reasonTrialBacklog, result.Reason)
}

func (s *EvaluationSuite) TestDownscaleRejectsConfirmedTargetViolation() {
	// Arrange
	trial := Trial{
		Baseline: s.interval(
			4,
			time.Millisecond,
			7*time.Millisecond,
			32*time.Millisecond,
		),
		Candidate: s.interval(
			2,
			128*time.Millisecond,
			8*time.Millisecond,
			8*time.Millisecond,
		),
	}

	// Act
	result := s.evaluate(&trial)

	// Assert
	s.Equal(EvaluationRejected, result.Outcome)
	s.Equal(reasonTrialAppend, result.Reason)
}

func (s *EvaluationSuite) TestDownscaleRequiresReserveNotJustTarget() {
	// Arrange
	trial := Trial{
		Baseline: s.interval(
			4,
			time.Millisecond,
			7*time.Millisecond,
			32*time.Millisecond,
		),
		Candidate: s.interval(
			2,
			8*time.Millisecond,
			16*time.Millisecond,
			8*time.Millisecond,
		),
	}

	// Act
	result := s.evaluate(&trial)

	// Assert
	s.Equal(EvaluationInconclusive, result.Outcome)
	s.Equal(reasonTrialUncertain, result.Reason)
}

func (s *EvaluationSuite) TestEvaluatorDoesNotRetainOrModifyTrial() {
	// Arrange
	trial := s.upscale()
	before := trial
	evaluator, err := NewEvaluator(&s.policy)
	s.Require().NoError(err)
	s.policy.Core.AppendP95 = time.Nanosecond

	// Act
	first := evaluator.Evaluate(&trial)
	second := evaluator.Evaluate(&trial)

	// Assert
	s.Equal(EvaluationAccepted, first.Outcome)
	s.Equal(first, second)
	s.Equal(before, trial)
}

func (s *EvaluationSuite) TestExpiredOrUnavailableCandidateIsNotARejection() {
	cases := []struct {
		name   string
		change func(*Trial)
	}{
		{"stale", func(t *Trial) { t.Candidate.Now += int64(2 * time.Second) }},
		{"telemetry", func(t *Trial) {
			s.f.processError = errors.New("proc unavailable")
			point := s.f.capture()
			t.Candidate.After, t.Candidate.Now = point.Observation, point.Now
		}},
		{"inflight query", func(t *Trial) {
			s.f.queries.BeginQuery(&parser.EvalStmt{})
			point := s.f.capture()
			t.Candidate.After, t.Candidate.Now = point.Observation, point.Now
		}},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			s.SetupTest()
			trial := s.upscale()
			tc.change(&trial)

			// Act
			result := s.evaluate(&trial)

			// Assert
			s.Equal(EvaluationInconclusive, result.Outcome)
			s.False(result.TargetMet)
		})
	}
}

func (s *EvaluationSuite) TestIdleAndReturningQueriesDoNotManufactureRelativeLatency() {
	cases := []struct {
		name     string
		returned bool
	}{
		{"idle", false},
		{"returned", true},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			s.SetupTest()
			s.policy.Core.AllowQueryIdle = true
			s.f.emitQueries = false
			baseline := s.interval(
				2,
				192*time.Millisecond,
				16*time.Millisecond,
				0,
			)
			s.f.emitQueries = tc.returned
			trial := Trial{Baseline: baseline, Candidate: s.interval(
				3,
				time.Millisecond,
				7*time.Millisecond,
				8*time.Millisecond,
			)}

			// Act
			result := s.evaluate(&trial)

			// Assert
			s.Equal(EvaluationAccepted, result.Outcome)
			s.Equal(tc.returned, result.QueriesObserved)
			s.False(result.RelativeQueriesObserved)
		})
	}
}

func (s *EvaluationSuite) TestMissingQueryClassIsNotAnIdleExemption() {
	// Arrange
	s.policy.Core.AllowQueryIdle = true
	baseline := s.interval(
		2,
		192*time.Millisecond,
		16*time.Millisecond,
		32*time.Millisecond,
	)
	s.f.emitQueries = false
	trial := Trial{Baseline: baseline, Candidate: s.interval(
		3,
		time.Millisecond,
		7*time.Millisecond,
		0,
	)}

	// Act
	result := s.evaluate(&trial)

	// Assert
	s.Equal(EvaluationInconclusive, result.Outcome)
	s.Equal(reasonTrialShape, result.Reason)
}

func (s *EvaluationSuite) TestNoiseMarginCannotBeReplacedByAVisiblePointDifference() {
	// Arrange
	s.policy.MinImprovementPct = 95
	trial := Trial{
		Baseline: s.interval(
			2,
			192*time.Millisecond,
			16*time.Millisecond,
			32*time.Millisecond,
		),
		Candidate: s.interval(
			3,
			48*time.Millisecond,
			16*time.Millisecond,
			8*time.Millisecond,
		),
	}

	// Act
	result := s.evaluate(&trial)

	// Assert
	s.Equal(EvaluationInconclusive, result.Outcome)
	s.Equal(reasonTrialUncertain, result.Reason)
}

func (s *EvaluationSuite) TestOverlappingRelativeQueryBucketsAreInconclusive() {
	// Arrange
	trial := Trial{
		Baseline: s.interval(
			2,
			192*time.Millisecond,
			16*time.Millisecond,
			8*time.Millisecond,
		),
		Candidate: s.interval(
			3,
			time.Millisecond,
			7*time.Millisecond,
			8*time.Millisecond,
		),
	}

	// Act
	result := s.evaluate(&trial)

	// Assert
	s.Equal(EvaluationInconclusive, result.Outcome)
	s.Equal(reasonTrialQueryUncertain, result.Reason)
}

func (s *EvaluationSuite) TestPartialUpscaleCanContinueAboveTarget() {
	// Arrange
	trial := Trial{
		Baseline: s.interval(
			2,
			192*time.Millisecond,
			16*time.Millisecond,
			32*time.Millisecond,
		),
		Candidate: s.interval(
			3,
			48*time.Millisecond,
			16*time.Millisecond,
			8*time.Millisecond,
		),
	}

	// Act
	result := s.evaluate(&trial)

	// Assert
	s.Equal(EvaluationAccepted, result.Outcome)
	s.Equal(reasonTrialPartial, result.Reason)
	s.False(result.TargetMet)
	s.True(result.QueriesObserved)
	s.True(result.RelativeQueriesObserved)
}

func (s *EvaluationSuite) TestPolicyRejectsMissingOrNonFiniteThresholds() {
	cases := []struct {
		name   string
		change func()
	}{
		{"nan", func() { s.policy.MaxRateDriftPct = math.NaN() }},
		{"infinity", func() { s.policy.MaxQueryRegressionPct = math.Inf(1) }},
		{"negative", func() { s.policy.MaxSeriesDriftPct = -1 }},
		{"impossible improvement", func() { s.policy.MinImprovementPct = evaluationPercentScale }},
		{"no warmup", func() { s.policy.MinHeadAge = 0 }},
		{"no cardinality", func() { s.policy.MinHeadSeries = 0 }},
		{"no baseline expiry", func() { s.policy.MaxBaselineAge = 0 }},
		{"negative layout tolerance", func() { s.policy.MaxRetainedHeadsDifference = -1 }},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			s.SetupTest()
			tc.change()

			// Act
			_, err := NewEvaluator(&s.policy)

			// Assert
			s.ErrorIs(err, ErrPolicy)
		})
	}
}

func (s *EvaluationSuite) TestQueryClassesAreGuardedIndependently() {
	// Arrange
	baseline := s.interval(
		2,
		192*time.Millisecond,
		16*time.Millisecond,
		32*time.Millisecond,
	)
	s.f.queryKind = query.Range
	s.f.recordQuery(8 * time.Millisecond)
	s.f.recordQuery(8 * time.Millisecond)
	point := s.f.capture()
	baseline.After, baseline.Now = point.Observation, point.Now
	s.f.queryKind = query.Instant
	candidate := s.interval(
		3,
		time.Millisecond,
		7*time.Millisecond,
		8*time.Millisecond,
	)
	s.f.queryKind = query.Range
	s.f.recordQuery(32 * time.Millisecond)
	s.f.recordQuery(32 * time.Millisecond)
	point = s.f.capture()
	candidate.After, candidate.Now = point.Observation, point.Now
	trial := Trial{Baseline: baseline, Candidate: candidate}

	// Act
	result := s.evaluate(&trial)

	// Assert
	s.Equal(EvaluationRejected, result.Outcome)
	s.Equal(reasonTrialQueryRegression, result.Reason)
}

func (s *EvaluationSuite) TestQueryErrorsAndCancellationAreSafetyFailures() {
	for _, queryError := range []error{errors.New("query failed"), context.Canceled} {
		s.Run(queryError.Error(), func() {
			// Arrange
			s.SetupTest()
			baseline := s.interval(
				2,
				192*time.Millisecond,
				16*time.Millisecond,
				32*time.Millisecond,
			)
			s.f.queryError = queryError
			trial := Trial{Baseline: baseline, Candidate: s.interval(
				3,
				time.Millisecond,
				7*time.Millisecond,
				8*time.Millisecond,
			)}

			// Act
			result := s.evaluate(&trial)

			// Assert
			s.Equal(EvaluationRejected, result.Outcome)
			s.Equal(reasonTrialQueries, result.Reason)
		})
	}
}

func (s *EvaluationSuite) TestRelativeQueryRegressionRejectsAnOtherwiseUsefulUpscale() {
	// Arrange
	trial := Trial{
		Baseline: s.interval(
			2,
			192*time.Millisecond,
			16*time.Millisecond,
			8*time.Millisecond,
		),
		Candidate: s.interval(
			3,
			time.Millisecond,
			7*time.Millisecond,
			32*time.Millisecond,
		),
	}

	// Act
	result := s.evaluate(&trial)

	// Assert
	s.Equal(EvaluationRejected, result.Outcome)
	s.Equal(reasonTrialQueryRegression, result.Reason)
	s.False(result.TargetMet)
}

func (s *EvaluationSuite) TestResourceCounterResetCannotMasqueradeAsDecreasedLoad() {
	// Arrange
	trial := s.upscale()
	s.f.process.CPUSeconds = 0
	point := s.f.capture()
	trial.Candidate.After, trial.Candidate.Now = point.Observation, point.Now

	// Act
	result := s.evaluate(&trial)

	// Assert
	s.Equal(EvaluationInconclusive, result.Outcome)
	s.Equal(Reason("counter_reset"), result.Reason)
}

func (s *EvaluationSuite) TestUpscaleReachesTargetWithNoSideEffects() {
	// Arrange
	trial := s.upscale()
	actual := s.f.head

	// Act
	result := s.evaluate(&trial)

	// Assert
	s.Equal(EvaluationAccepted, result.Outcome)
	s.Equal(reasonTrialTarget, result.Reason)
	s.True(result.TargetMet)
	s.Equal(actual, s.f.head)
}

func (s *EvaluationSuite) TestWorseUpscaleWithoutBenefitIsRejected() {
	// Arrange
	s.policy.Core.AppendSafetyP95 = time.Second
	trial := Trial{
		Baseline: s.interval(
			2,
			64*time.Millisecond,
			8*time.Millisecond,
			32*time.Millisecond,
		),
		Candidate: s.interval(
			3,
			256*time.Millisecond,
			16*time.Millisecond,
			8*time.Millisecond,
		),
	}

	// Act
	result := s.evaluate(&trial)

	// Assert
	s.Equal(EvaluationRejected, result.Outcome)
	s.Equal(reasonTrialNoBenefit, result.Reason)
}

func (s *EvaluationSuite) TestZeroQueryBaselineDoesNotDivideByZero() {
	// Arrange
	trial := Trial{
		Baseline: s.interval(
			2,
			192*time.Millisecond,
			16*time.Millisecond,
			0,
		),
		Candidate: s.interval(
			3,
			time.Millisecond,
			7*time.Millisecond,
			8*time.Millisecond,
		),
	}

	// Act
	result := s.evaluate(&trial)

	// Assert
	s.Equal(EvaluationInconclusive, result.Outcome)
	s.Equal(reasonTrialQueryUncertain, result.Reason)
}

func (s *EvaluationSuite) evaluate(trial *Trial) Evaluation {
	s.T().Helper()
	evaluator, err := NewEvaluator(&s.policy)
	s.Require().NoError(err)

	return evaluator.Evaluate(trial)
}

func (s *EvaluationSuite) interval(shards uint16, wait, execute, queryLatency time.Duration) EvaluationWindow {
	s.T().Helper()
	s.f.head.Generation++
	s.f.head.Shards = shards
	s.f.head.CreatedAt = s.f.clock.Now()
	if s.f.head.Series == 0 {
		s.f.head.Series = evaluationTestSeries
	}

	return s.intervalOfCurrentHead(wait, execute, queryLatency)
}

// intervalOfCurrentHead keeps the existing generation and creation time while recording a fresh window.
func (s *EvaluationSuite) intervalOfCurrentHead(wait, execute, queryLatency time.Duration) EvaluationWindow {
	s.T().Helper()

	s.f.clock.Advance(20 * time.Second)
	s.f.recordAppend(0, 0)
	before := s.f.capture().Observation
	queryDuration := time.Duration(0)
	if s.f.emitQueries {
		queryDuration = queryLatency
	}

	s.f.interval = s.duration - 2*(wait+execute+queryDuration)
	s.Require().Positive(s.f.interval)
	point := s.f.prepare(wait, execute, queryLatency)

	return EvaluationWindow{Before: before, After: point.Observation, Now: point.Now}
}

func (s *EvaluationSuite) upscale() Trial {
	return Trial{
		Baseline: s.interval(
			2,
			192*time.Millisecond,
			16*time.Millisecond,
			32*time.Millisecond,
		),
		Candidate: s.interval(
			3,
			time.Millisecond,
			7*time.Millisecond,
			8*time.Millisecond,
		),
	}
}
