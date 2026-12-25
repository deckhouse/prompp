package observations

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/prometheus/prometheus/pp/go/util/stagestats"
)

// metricCacheInterval bounds export refresh frequency independently of the number of scrapers.
const metricCacheInterval = int64(15 * time.Second)

// cachedMetrics holds immutable constant metrics; readers keep their own reference during delivery.
type cachedMetrics struct {
	builtAt int64
	metrics []prometheus.Metric
}

// MetricCache coalesces collection and reuses immutable exported metrics for 15 seconds after each build.
// Its zero value is ready for use. In-process observation snapshots bypass this export-only cache.
type MetricCache struct {
	mu    sync.Mutex
	value atomic.Pointer[cachedMetrics]
}

// Collect sends cached metrics without holding a lock while the receiver consumes them.
// Build must return owned immutable metrics, safe for concurrent [prometheus.Metric.Write] calls.
func (c *MetricCache) Collect(
	ch chan<- prometheus.Metric,
	clock stagestats.Clock,
	build func() []prometheus.Metric,
) {
	now := clock.Now()
	value := c.value.Load()

	if value == nil || now < value.builtAt || now-value.builtAt >= metricCacheInterval {
		value = c.refresh(clock, build)
	}

	for _, metric := range value.metrics {
		ch <- metric
	}
}

// refresh serializes cache rebuilds and rechecks freshness after acquiring the lock.
// It reuses a concurrent refresh or publishes new immutable metrics with TTL starting after build completes.
func (c *MetricCache) refresh(clock stagestats.Clock, build func() []prometheus.Metric) *cachedMetrics {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := clock.Now()
	value := c.value.Load()

	if value != nil && now >= value.builtAt && now-value.builtAt < metricCacheInterval {
		return value
	}

	metrics := build()
	value = &cachedMetrics{builtAt: clock.Now(), metrics: metrics}
	c.value.Store(value)

	return value
}
