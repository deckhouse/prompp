package autosharding

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/query"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/resource"
	"github.com/prometheus/prometheus/promql/parser"
)

// windowTestIncomplete pins the public explanation for unsuccessful or unfinished query data.
const windowTestIncomplete = "query_incomplete"

// WindowSuite checks the extra query/distribution boundary beyond resource snapshot eligibility.
type WindowSuite struct {
	suite.Suite
	f *coreFixture
}

func TestWindowSuite(t *testing.T) {
	suite.Run(t, new(WindowSuite))
}

func (s *WindowSuite) SetupTest() {
	s.f = newCoreFixture(s.T())
}

func (s *WindowSuite) TestAbsoluteQueryGuardUsesBoundsAndPreservesUnknownOutcomes() {
	cases := []struct {
		name     string
		change   func(*coreFixture)
		duration time.Duration
		reason   string
		cause    queryIncompleteCause
	}{
		{"normal", func(*coreFixture) {}, 8 * time.Millisecond, "qualified", ""},
		{"idle", func(f *coreFixture) { f.emitQueries = false }, 0, "query_unobserved", ""},
		{
			"unknown_type", func(f *coreFixture) { f.queryKind = query.Unknown },
			8 * time.Millisecond, "query_profile_unknown", "",
		},
		{
			"failed", func(f *coreFixture) { f.queryError = errors.New("query failed") },
			8 * time.Millisecond, windowTestIncomplete, queryIncompleteFailed,
		},
		{
			"canceled", func(f *coreFixture) { f.queryError = context.Canceled },
			8 * time.Millisecond, windowTestIncomplete, queryIncompleteCanceled,
		},
		{"few_queries", func(f *coreFixture) { f.policy.MinQueryCalls = 3 }, 8 * time.Millisecond, "query_exposure", ""},
		{"over_budget", func(*coreFixture) {}, 300 * time.Millisecond, "query_budget", ""},
		{"straddling_bucket", func(*coreFixture) {}, 100 * time.Millisecond, "query_budget_uncertain", ""},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			tc.change(f)
			before := f.capture().Observation
			after := f.prepare(64*time.Millisecond, 8*time.Millisecond, tc.duration)

			// Act
			measured, reason := newWindow(&before, &after.Observation, after.Now, &f.policy)

			// Assert
			s.Equal(tc.reason, string(reason))
			s.Equal(tc.cause, measured.incompleteQuery.cause)
		})
	}
}

func (s *WindowSuite) TestInflightQueriesAreNotAnIdleWindow() {
	// Arrange
	before := s.f.capture().Observation
	s.f.policy.AllowQueryIdle = true
	s.f.queries.BeginQuery(&parser.EvalStmt{})
	after := s.f.prepare(64*time.Millisecond, 8*time.Millisecond, 8*time.Millisecond)

	// Act
	measured, reason := newWindow(&before, &after.Observation, after.Now, &s.f.policy)

	// Assert
	s.Equal(windowTestIncomplete, string(reason))
	s.Equal(queryIncompleteDiagnostic{kind: query.Instant, cause: queryIncompleteInflight}, measured.incompleteQuery)
}

func (s *WindowSuite) TestUnqualifiedClassDoesNotHideAnotherClassBreach() {
	for _, name := range []string{"sparse", "inflight"} {
		s.Run(name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			f.policy.AllowSparseQueries = true
			f.emitQueries = false
			before := f.capture().Observation
			f.prepare(64*time.Millisecond, 8*time.Millisecond, 0)
			if name == "inflight" {
				f.queries.BeginQuery(&parser.EvalStmt{})
			} else {
				f.recordQuery(8 * time.Millisecond)
			}
			f.queryKind = query.Range
			f.recordQuery(300 * time.Millisecond)
			f.recordQuery(300 * time.Millisecond)
			after := f.capture()

			// Act
			measured, reason := newWindow(&before, &after.Observation, after.Now, &f.policy)

			// Assert
			s.Equal(reasonQueryBudget, reason)
			s.Zero(measured.incompleteQuery)
		})
	}
}

func (s *WindowSuite) TestQueryResetReportsCounterReset() {
	// Arrange
	f := s.f
	f.recordQuery(time.Millisecond)
	before := f.capture().Observation
	f.queries = query.NewObservations(f.append)
	f.emitQueries = false
	after := f.prepare(time.Millisecond, 8*time.Millisecond, 0)

	// Act
	measured, reason := newWindow(&before, &after.Observation, after.Now, &f.policy)

	// Assert
	s.Equal(reasonQueryIncomplete, reason)
	s.Equal(queryIncompleteDiagnostic{kind: query.Instant, cause: queryIncompleteCounterReset}, measured.incompleteQuery)
}

func (s *WindowSuite) TestOverlappingQueryReadsCannotQualify() {
	// Arrange
	s.f.interval = 0
	s.f.policy.Window.MinDuration = 10 * time.Millisecond
	s.f.policy.MaxQuerySkew = time.Second
	before := s.f.capture().Observation
	after := s.f.prepare(64*time.Millisecond, 8*time.Millisecond, 8*time.Millisecond)
	after.Observation.QueryStartedAt = before.QueryFinishedAt - 1
	after.Observation.QueryFinishedAt = after.Observation.QueryStartedAt

	// Act
	_, reason := newWindow(&before, &after.Observation, after.Now, &s.f.policy)

	// Assert
	s.Equal("query_timing", string(reason))
}

func (s *WindowSuite) TestPreviousSlowProbeCannotSeedAQualifiedWindow() {
	// Arrange
	s.f.resources = resource.NewObservations(s.f.clock, s.f.append, s.f.readHead,
		func(context.Context) (resource.Process, error) {
			s.f.clock.Advance(2 * time.Second)

			return s.f.process, nil
		})
	before := s.f.capture().Observation
	s.f.resources = resource.NewObservations(s.f.clock, s.f.append, s.f.readHead, s.f.readProcess)
	after := s.f.prepare(64*time.Millisecond, 8*time.Millisecond, 8*time.Millisecond)

	// Act
	_, reason := newWindow(&before, &after.Observation, after.Now, &s.f.policy)

	// Assert
	s.Equal("stale_window", string(reason))
}

func (s *WindowSuite) TestQueryReadFreshnessAndSkewAreIndependent() {
	cases := []struct {
		name   string
		change func(*Input, *Policy)
	}{
		{"future", func(i *Input, _ *Policy) { i.Observation.QueryFinishedAt = i.Now + 1 }},
		{"slow_read", func(i *Input, p *Policy) {
			i.Observation.QueryStartedAt = i.Now - int64(p.MaxQuerySkew) - 1
		}},
		{"earlier_skew", func(i *Input, p *Policy) {
			i.Observation.QueryStartedAt = i.Now - int64(p.MaxQuerySkew) - 1
			i.Observation.QueryFinishedAt = i.Observation.QueryStartedAt
		}},
		{"later_skew", func(i *Input, p *Policy) {
			i.Observation.QueryStartedAt = i.Now + int64(p.MaxQuerySkew) + 1
			i.Now, i.Observation.QueryFinishedAt = i.Observation.QueryStartedAt, i.Observation.QueryStartedAt
		}},
		{"stale_query_fresh_resource", func(i *Input, _ *Policy) {
			i.Observation.QueryStartedAt = i.Now - int64(50*time.Millisecond)
			i.Observation.QueryFinishedAt = i.Observation.QueryStartedAt
			i.Now += int64(975 * time.Millisecond)
		}},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			f := newCoreFixture(s.T())
			before := f.capture().Observation
			after := f.prepare(64*time.Millisecond, 8*time.Millisecond, 8*time.Millisecond)
			tc.change(&after, &f.policy)

			// Act
			_, reason := newWindow(&before, &after.Observation, after.Now, &f.policy)

			// Assert
			s.Equal("query_timing", string(reason))
		})
	}
}

func (s *WindowSuite) TestResetQueryCountersAreNotZeroLatency() {
	// Arrange
	for range 4 {
		s.f.recordQuery(time.Millisecond)
	}
	before := s.f.capture().Observation
	s.f.queries = query.NewObservations(s.f.append)
	after := s.f.prepare(64*time.Millisecond, 8*time.Millisecond, 8*time.Millisecond)

	// Act
	_, reason := newWindow(&before, &after.Observation, after.Now, &s.f.policy)

	// Assert
	s.Equal(windowTestIncomplete, string(reason))
}

func (s *WindowSuite) TestResourceEligibilityCannotBeBypassed() {
	// Arrange
	before := s.f.capture().Observation
	s.f.processError = errors.New("process unavailable")
	after := s.f.prepare(64*time.Millisecond, 8*time.Millisecond, 8*time.Millisecond)

	// Act
	_, reason := newWindow(&before, &after.Observation, after.Now, &s.f.policy)

	// Assert
	s.Equal("telemetry_unavailable", string(reason))
}

func (s *WindowSuite) TestStaleAppendDataCannotBorrowFreshProbeTimestamp() {
	// Arrange
	before := s.f.capture().Observation
	s.f.prepare(64*time.Millisecond, 8*time.Millisecond, 8*time.Millisecond)
	stale := s.f.append.Snapshot()
	s.f.clock.Advance(2 * time.Second)
	s.f.resources = resource.NewObservations(s.f.clock, s.f.append, func(context.Context) (resource.Head, error) {
		head := s.f.head
		head.Append = stale

		return head, nil
	}, s.f.readProcess)
	after := s.f.capture()

	// Act
	_, reason := newWindow(&before, &after.Observation, after.Now, &s.f.policy)

	// Assert
	s.Equal("append_timing", string(reason))
}

// newWindow exercises shared qualification with queries started and finished inside the window.
func newWindow(previous, current *Observation, now int64, policy *Policy) (window, Reason) {
	result, reason := measureObservationWindow(previous, current, now, policy)
	if reason != reasonQualified {
		return result, reason
	}

	reason = result.qualifyQueries(previous, current, policy)

	return result, reason
}
