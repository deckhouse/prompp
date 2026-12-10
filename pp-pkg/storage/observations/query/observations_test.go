package query_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/suite"
	"golang.org/x/sync/errgroup"

	queryobservations "github.com/prometheus/prometheus/pp-pkg/storage/observations/query"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/testutil"
	"github.com/prometheus/prometheus/promql"
)

// ObservationsSuite verifies full-Exec accounting independently of storage/head fan-out.
type ObservationsSuite struct {
	suite.Suite
	clock  *queryClock
	load   *queryobservations.Observations
	engine *promql.Engine
}

func TestObservationsSuite(t *testing.T) {
	suite.Run(t, new(ObservationsSuite))
}

func (s *ObservationsSuite) SetupTest() {
	s.clock = &queryClock{}
	s.load = queryobservations.NewObservations(s.clock)
	s.engine = promql.NewEngine(promql.EngineOpts{
		MaxSamples: 1000000, Timeout: time.Minute, QueryObserver: s.load,
	})
	s.T().Cleanup(func() { s.NoError(s.engine.Close()) })
}

//revive:disable-next-line:cyclomatic // this is test.
func (s *ObservationsSuite) TestConcurrentExecSnapshotsPreserveOutcomeCensus() {
	// Arrange
	const writers, calls = 8, 30
	start := make(chan struct{})
	done := make(chan error, 1)
	ctx := s.T().Context()
	engine, load := s.engine, s.load
	var workers errgroup.Group

	for range writers {
		workers.Go(func() error {
			<-start

			for index := range calls {
				var failure error

				switch index % 3 {
				case 1:
					failure = context.Canceled
				case 2:
					failure = errors.New("query failed")
				}

				query := engine.NewTestQuery(func(context.Context) error { return failure })
				query.Exec(ctx)
				query.Close()
				snapshot := load.Snapshot()
				p := snapshot.Profile(queryobservations.Unknown)
				terminal := p.Completed() + p.Canceled() + p.Failed()
				latency := p.Latency()
				samples := p.EvaluatedSamples()
				series := p.ResultSeries()

				if p.Started() != p.Inflight()+terminal ||
					testutil.Histogram(s.T(), &latency).GetSampleCount() != terminal ||
					testutil.Histogram(s.T(), &samples).GetSampleCount() != terminal ||
					testutil.Histogram(s.T(), &series).GetSampleCount() != p.Completed() {
					return errors.New("incoherent query profile snapshot")
				}
			}

			return nil
		})
	}

	go func() { done <- workers.Wait() }()

	// Act
	close(start)

	// Assert
	select {
	case err := <-done:
		s.Require().NoError(err)
	case <-time.After(10 * time.Second):
		s.FailNow("concurrent Exec observations did not finish")
	}

	snapshot := load.Snapshot()
	p := snapshot.Profile(queryobservations.Unknown)
	s.Equal(uint64(writers*calls), p.Started())
	s.Equal(uint64(writers*calls/3), p.Completed())
	s.Equal(uint64(writers*calls/3), p.Canceled())
	s.Equal(uint64(writers*calls/3), p.Failed())
	s.Zero(p.Inflight())
}

func (s *ObservationsSuite) TestEngineHookIncludesInflightAndCancellation() {
	// Arrange
	entered := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	done := make(chan *promql.Result, 1)
	clock := s.clock
	query := s.engine.NewTestQuery(func(context.Context) error {
		close(entered)
		<-release
		clock.value.Add(int64(3 * time.Second))

		return context.Canceled
	})
	s.T().Cleanup(query.Close)
	var worker sync.WaitGroup
	worker.Add(1)

	defer func() {
		unblock()
		worker.Wait()
	}()

	// Act
	go func() {
		defer worker.Done()
		done <- query.Exec(s.T().Context())
	}()

	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		s.FailNow("Exec did not reach the query body")
	}

	// Assert
	snapshot := s.load.Snapshot()
	oldest, active := snapshot.OldestStarted()
	s.True(active)
	s.Zero(oldest)
	pending := snapshot.Profile(queryobservations.Unknown)
	s.Equal(uint64(1), pending.Started())
	s.Equal(uint64(1), pending.Inflight())
	latency := pending.Latency()
	s.Zero(testutil.Histogram(s.T(), &latency).GetSampleCount())
	unblock()

	select {
	case result := <-done:
		s.Require().ErrorIs(result.Err, context.Canceled)
	case <-time.After(10 * time.Second):
		s.FailNow("Exec did not finish")
	}

	snapshot = s.load.Snapshot()
	_, active = snapshot.OldestStarted()
	s.False(active)
	finished := snapshot.Profile(queryobservations.Unknown)
	s.Equal(uint64(1), finished.Canceled())
	s.Zero(finished.Completed())
	s.Zero(finished.Inflight())
	latency = finished.Latency()
	samples := finished.EvaluatedSamples()
	series := finished.ResultSeries()
	s.Equal(float64(3*time.Second), testutil.Histogram(s.T(), &latency).GetSampleSum())
	s.Equal(uint64(1), testutil.Histogram(s.T(), &samples).GetSampleCount())
	s.Zero(testutil.Histogram(s.T(), &series).GetSampleCount())
}

func (s *ObservationsSuite) TestExportKeepsBoundedKindsAndNoExpressionLabels() {
	// Arrange
	query := s.newInstant()
	finish := s.begin(query)
	finish(&promql.Result{Value: promql.Vector{{}, {}}})
	registry := prometheus.NewPedanticRegistry()
	s.Require().NoError(registry.Register(s.load))

	// Act
	families, err := registry.Gather()

	// Assert
	s.Require().NoError(err)
	s.Require().Len(families, 6)
	var seriesSum float64

	for _, family := range families {
		for _, metric := range family.Metric {
			for _, label := range metric.Label {
				s.Contains([]string{"query_type", "state"}, label.GetName())

				if label.GetName() == "query_type" {
					s.Contains([]string{"instant", "range", "unknown"}, label.GetValue())

					if family.GetName() == "prompp_query_result_series" && label.GetValue() == "instant" {
						seriesSum = metric.GetHistogram().GetSampleSum()
					}
				}
			}
		}
	}

	s.Equal(float64(2), seriesSum)
}

func (s *ObservationsSuite) TestRangeWindowAndSuccessfulSizesAreIndependent() {
	// Arrange
	query, err := s.engine.NewRangeQuery(
		s.T().Context(), nil, nil, "vector(1)", time.Unix(0, 0), time.Unix(300, 0), 15*time.Second,
	)
	s.Require().NoError(err)
	s.T().Cleanup(query.Close)
	query.Stats().Samples.TotalSamples = 7
	finish := s.begin(query)
	pending := s.load.Snapshot()
	s.clock.value.Add(int64(2 * time.Second))

	// Act
	finish(&promql.Result{Value: promql.Matrix{{}, {}, {}}})
	snapshot := s.load.Snapshot()
	profile := snapshot.Profile(queryobservations.Range)

	// Assert
	s.Equal(uint64(1), profile.Started())
	s.Equal(uint64(1), profile.Completed())
	s.Zero(profile.Inflight())
	window := profile.EvaluationWindow()
	completedWindow := profile.CompletedEvaluationWindow()
	unfinished := pending.Profile(queryobservations.Range)
	unfinishedWindow := unfinished.CompletedEvaluationWindow()
	s.Zero(testutil.Histogram(s.T(), &unfinishedWindow).GetSampleCount())
	s.Equal(float64(300*time.Second), testutil.Histogram(s.T(), &completedWindow).GetSampleSum())
	latency := profile.Latency()
	series := profile.ResultSeries()
	samples := profile.EvaluatedSamples()
	s.Equal(float64(300*time.Second), testutil.Histogram(s.T(), &window).GetSampleSum())
	s.Equal(float64(2*time.Second), testutil.Histogram(s.T(), &latency).GetSampleSum())
	s.Equal(float64(3), testutil.Histogram(s.T(), &series).GetSampleSum())
	s.Equal(float64(7), testutil.Histogram(s.T(), &samples).GetSampleSum())
	snapshot = s.load.Snapshot()
	instant := snapshot.Profile(queryobservations.Instant)
	s.Zero(instant.Started())
}

func (s *ObservationsSuite) TestReturnedErrorsAndAbortsNeverBecomeCompletedZeroResults() {
	// Arrange
	query := s.newInstant()
	query.Stats().Samples.TotalSamples = 3
	failures := []error{
		context.Canceled, context.DeadlineExceeded,
		promql.ErrQueryCanceled("evaluation"), promql.ErrQueryTimeout("evaluation"), errors.New("query failed"),
	}

	// Act
	for _, err := range failures {
		finish := s.begin(query)
		finish(&promql.Result{Err: err})
	}

	s.begin(query)(nil)
	snapshot := s.load.Snapshot()
	profile := snapshot.Profile(queryobservations.Instant)

	// Assert
	s.Equal(uint64(6), profile.Started())
	s.Equal(uint64(4), profile.Canceled())
	s.Equal(uint64(2), profile.Failed())
	s.Zero(profile.Completed())
	s.Zero(profile.Inflight())
	latency := profile.Latency()
	samples := profile.EvaluatedSamples()
	series := profile.ResultSeries()
	s.Equal(uint64(6), testutil.Histogram(s.T(), &latency).GetSampleCount())
	s.Equal(uint64(6), testutil.Histogram(s.T(), &samples).GetSampleCount())
	s.Equal(float64(18), testutil.Histogram(s.T(), &samples).GetSampleSum())
	s.Zero(testutil.Histogram(s.T(), &series).GetSampleCount())
}

func (s *ObservationsSuite) begin(query promql.Query) func(*promql.Result) {
	token := s.load.BeginQuery(query.Statement())
	samples := query.Stats().Samples

	return func(result *promql.Result) { s.load.EndQuery(token, result, samples) }
}

func (s *ObservationsSuite) newInstant() promql.Query {
	query, err := s.engine.NewInstantQuery(s.T().Context(), nil, nil, "vector(1)", time.Unix(0, 0))
	s.Require().NoError(err)
	s.T().Cleanup(query.Close)

	return query
}

//
// queryClock
//

// queryClock supplies deterministic monotonic nanoseconds to concurrent observers.
type queryClock struct {
	value atomic.Int64
}

// Now implementation [stagestats.Clock].
func (c *queryClock) Now() int64 {
	return c.value.Load()
}
