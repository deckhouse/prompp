package observations_test

import (
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations"
)

// cacheTestDesc exposes the source build sequence independently of cache state.
var cacheTestDesc = prometheus.NewDesc("cache_test_sequence", "Source sequence.", nil, nil)

// metricCacheClock supplies explicit monotonic nanoseconds without depending on scheduling.
type metricCacheClock struct {
	value atomic.Int64
}

func (c *metricCacheClock) Now() int64 {
	return c.value.Load()
}

// MetricCacheSuite tests bounded refresh, coalescing and delivery with immutable constant metrics.
type MetricCacheSuite struct {
	suite.Suite
	cache observations.MetricCache
	clock metricCacheClock
	calls atomic.Int64
}

func TestMetricCacheSuite(t *testing.T) {
	suite.Run(t, new(MetricCacheSuite))
}

func (s *MetricCacheSuite) SetupTest() {
	s.cache = observations.MetricCache{}
	s.clock = metricCacheClock{}
	s.calls.Store(0)
}

func (s *MetricCacheSuite) TestClockRewindRefreshesInsteadOfKeepingFutureEntry() {
	// Arrange
	s.clock.value.Store(int64(10 * time.Second))
	s.Equal(float64(1), s.collect())
	s.clock.value.Store(int64(5 * time.Second))

	// Act
	value := s.collect()

	// Assert
	s.Equal(float64(2), value)
	s.Equal(value, s.collect())
	s.Equal(int64(2), s.calls.Load())
}

func (s *MetricCacheSuite) TestConcurrentColdCollectBuildsOnce() {
	synctest.Test(s.T(), func(*testing.T) {
		// Arrange
		const readers = 32
		started := make(chan struct{})
		release := make(chan struct{})
		metrics := make(chan prometheus.Metric, readers)
		var startOnce sync.Once
		build := func() []prometheus.Metric {
			result := s.build()
			startOnce.Do(func() { close(started) })
			<-release

			return result
		}
		var workers sync.WaitGroup
		workers.Go(func() { s.cache.Collect(metrics, &s.clock, build) })
		<-started
		var ready sync.WaitGroup
		ready.Add(readers - 1)

		for range readers - 1 {
			workers.Go(func() {
				ready.Done()
				s.cache.Collect(metrics, &s.clock, build)
			})
		}

		ready.Wait()

		// Act
		close(release)
		workers.Wait()
		close(metrics)

		// Assert
		s.Equal(int64(1), s.calls.Load())

		for metric := range metrics {
			value := &dto.Metric{}
			s.Require().NoError(metric.Write(value))
			s.Equal(float64(1), value.GetGauge().GetValue())
		}
	})
}

func (s *MetricCacheSuite) TestExpiryDoesNotSlideWithScrapeFrequency() {
	// Arrange
	s.Equal(float64(1), s.collect())
	s.clock.value.Store(int64(15 * time.Second / 2))
	s.Equal(float64(1), s.collect())
	s.clock.value.Store(int64(15*time.Second - time.Nanosecond))
	s.Equal(float64(1), s.collect())
	s.clock.value.Store(int64(15 * time.Second))

	// Act
	value := s.collect()

	// Assert
	s.Equal(float64(2), value)
	s.Equal(int64(2), s.calls.Load())
}

func (s *MetricCacheSuite) TestSlowBuildDoesNotCauseQueuedReadersToRefreshAgain() {
	// Arrange
	metrics := make(chan prometheus.Metric, 1)
	s.cache.Collect(metrics, &s.clock, func() []prometheus.Metric {
		s.clock.value.Store(int64(20 * time.Second))

		return s.build()
	})
	<-metrics
	s.clock.value.Store(int64(35*time.Second - time.Nanosecond))

	// Act
	value := s.collect()

	// Assert
	s.Equal(float64(1), value)
	s.Equal(int64(1), s.calls.Load())
}

func (s *MetricCacheSuite) TestSlowReceiverDoesNotBlockRefreshOrChangeItsOldMetrics() {
	synctest.Test(s.T(), func(*testing.T) {
		// Arrange
		old := make(chan prometheus.Metric)
		done := make(chan struct{})
		go func() {
			s.cache.Collect(old, &s.clock, s.build)
			close(done)
		}()
		synctest.Wait()
		s.clock.value.Store(int64(15 * time.Second))

		// Act
		current := s.collect()
		metric := <-old
		<-done

		// Assert
		value := &dto.Metric{}
		s.Require().NoError(metric.Write(value))
		s.Equal(float64(1), value.GetGauge().GetValue())
		s.Equal(float64(2), current)
	})
}

func (s *MetricCacheSuite) build() []prometheus.Metric {
	return []prometheus.Metric{
		prometheus.MustNewConstMetric(cacheTestDesc, prometheus.GaugeValue, float64(s.calls.Add(1))),
	}
}

func (s *MetricCacheSuite) collect() float64 {
	metrics := make(chan prometheus.Metric, 1)
	s.cache.Collect(metrics, &s.clock, s.build)
	value := &dto.Metric{}
	s.Require().NoError((<-metrics).Write(value))

	return value.GetGauge().GetValue()
}
