package resource

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/appender"
)

// ResourceCollectSuite uses a failing head source to test retry bounds independently of host support.
type ResourceCollectSuite struct {
	suite.Suite
	clock     *clockwork.FakeClock
	observer  *Observations
	registry  *prometheus.Registry
	headReads atomic.Int64
	headError error
}

func TestResourceCollectSuite(t *testing.T) {
	suite.Run(t, new(ResourceCollectSuite))
}

func (s *ResourceCollectSuite) SetupTest() {
	s.clock = clockwork.NewFakeClockAt(time.Unix(0, 0))
	s.headReads.Store(0)
	s.headError = errors.New("head unavailable")
	s.observer = NewObservations(
		s.clock, appender.NewObservations(s.clock), func(ctx context.Context) (Head, error) {
			s.headReads.Add(1)

			if err := ctx.Err(); err != nil {
				return Head{}, err
			}

			return Head{}, s.headError
		},
		ReadProcess,
	)
	s.registry = prometheus.NewPedanticRegistry()
	s.Require().NoError(s.registry.Register(s.observer))
}

func (s *ResourceCollectSuite) TestConcurrentScrapersShareOneFailedProbe() {
	// Arrange
	var workers sync.WaitGroup
	results := make(chan *httptest.ResponseRecorder, 32)
	handler := promhttp.HandlerFor(s.registry, promhttp.HandlerOpts{})

	// Act
	for range cap(results) {
		workers.Go(func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", http.NoBody))
			results <- response
		})
	}

	workers.Wait()
	close(results)

	// Assert
	for response := range results {
		s.Equal(http.StatusOK, response.Code)
		s.Contains(response.Body.String(), "prompp_observer_resources_valid 0\n")
	}

	s.Equal(int64(1), s.headReads.Load())
	s.collect()
	s.Equal(int64(1), s.headReads.Load())
}

func (s *ResourceCollectSuite) TestFailureRetriesOnlyAfterExpiry() {
	// Arrange
	s.collect()
	s.clock.Advance(15*time.Second - time.Nanosecond)
	s.collect()
	s.Equal(int64(1), s.headReads.Load())
	s.clock.Advance(time.Nanosecond)

	// Act
	s.collect()

	// Assert
	s.Equal(int64(2), s.headReads.Load())
}

func (s *ResourceCollectSuite) TestFreshSnapshotBypassesCacheWithoutReplacingExport() {
	// Arrange
	s.collect()
	s.clock.Advance(500 * time.Millisecond)

	// Act
	snapshot := s.observer.Snapshot(s.T().Context())
	s.collect()

	// Assert
	s.Require().ErrorIs(snapshot.Err(), s.headError)
	s.Equal(int64(500*time.Millisecond), snapshot.ObservedAt())
	s.Equal(int64(2), s.headReads.Load())
}

func (s *ResourceCollectSuite) TestSnapshotCancellationDoesNotRefreshExportCache() {
	// Arrange
	s.collect()
	ctx, cancel := context.WithCancel(s.T().Context())
	cancel()

	// Act
	snapshot := s.observer.Snapshot(ctx)
	s.collect()

	// Assert
	s.Require().ErrorIs(snapshot.Err(), context.Canceled)
	s.Equal(int64(2), s.headReads.Load())
}

func (s *ResourceCollectSuite) collect() {
	s.T().Helper()
	families, err := s.registry.Gather()
	s.Require().NoError(err)
	s.Require().Len(families, 1)
	s.Equal("prompp_observer_resources_valid", families[0].GetName())
	s.Equal(float64(0), families[0].GetMetric()[0].GetGauge().GetValue())
}
