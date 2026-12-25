package resource

import (
	"context"
	"errors"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/appender"
)

const (
	// collectTimeout bounds waiting for admission during a scrape; it is not a controller policy budget.
	collectTimeout = time.Second
	// validityAndCacheMissMetricCount reserves entries for the validity gauge and cache-miss counter.
	validityAndCacheMissMetricCount = 2
)

var (
	// resourceDesc exports bounded resource names without head, target or series labels.
	resourceDesc = prometheus.NewDesc(
		"prompp_observer_resource", "In-process resource snapshot; values have resource-specific units.",
		[]string{"resource"}, nil,
	)
	// validDesc reports whether the complete resource probe succeeded.
	validDesc = prometheus.NewDesc(
		"prompp_observer_resources_valid", "Whether all resource snapshot inputs are available.", nil, nil,
	)
	// cacheMissDesc is a cache refill proxy, not exact unique-series growth.
	cacheMissDesc = prometheus.NewDesc(
		"prompp_head_append_cache_miss_series_total",
		"SeriesAdded of successful appends, including cache refill; not exact churn.", nil, nil,
	)
	// errHeadAge prevents a future catalog timestamp from being interpreted as a new, idle head.
	errHeadAge = errors.New("head creation timestamp is in the future")
)

//
// Observations
//

// Observations samples process and head resources only on demand; it adds no periodic goroutine.
type Observations struct {
	clock       clockwork.Clock
	append      *appender.Observations
	readHead    func(context.Context) (Head, error)
	readProcess func(context.Context) (Process, error)
	metrics     observations.MetricCache
}

// NewObservations binds the sampler to explicit process/head probes and the owner's monotonic clock domain.
func NewObservations(
	clock clockwork.Clock,
	appendObserver *appender.Observations,
	readHead func(context.Context) (Head, error),
	readProcess func(context.Context) (Process, error),
) *Observations {
	return &Observations{clock: clock, append: appendObserver, readHead: readHead, readProcess: readProcess}
}

// Collect shares resource probes across scrapers for 15 seconds, including unavailable results.
func (o *Observations) Collect(ch chan<- prometheus.Metric) {
	o.metrics.Collect(ch, o.append, o.collectMetrics)
}

// Describe implements [prometheus.Collector].
func (*Observations) Describe(ch chan<- *prometheus.Desc) {
	ch <- resourceDesc
	ch <- validDesc
	ch <- cacheMissDesc
}

// Snapshot returns fresh resource telemetry together with actual-head append observations.
// It bypasses the export cache for explicit in-process reads.
func (o *Observations) Snapshot(ctx context.Context) Snapshot {
	startedAt := o.append.Now()
	process, processErr := o.readProcess(ctx)
	head, headErr := o.readHead(ctx)
	age := o.clock.Now().Sub(head.CreatedAt)
	err := errors.Join(processErr, headErr)

	if headErr == nil && age < 0 {
		err = errors.Join(err, errHeadAge)
	}

	return Snapshot{
		startedAt: startedAt, observedAt: o.append.Now(), process: process, head: head, age: age, err: err,
	}
}

// collectMetrics builds immutable metrics from a fresh resource probe for the export cache.
// An unavailable probe produces only the validity gauge with value zero.
func (o *Observations) collectMetrics() []prometheus.Metric {
	ctx, cancel := context.WithTimeout(context.Background(), collectTimeout)
	defer cancel()
	snapshot := o.Snapshot(ctx)

	if snapshot.err != nil {
		return []prometheus.Metric{prometheus.MustNewConstMetric(validDesc, prometheus.GaugeValue, 0)}
	}

	values := [...]struct {
		name  string
		value float64
	}{
		{"process_cpu_seconds", snapshot.process.CPUSeconds},
		{"process_rss_bytes", float64(snapshot.process.RSSBytes)},
		{"process_open_fds", float64(snapshot.process.OpenFDs)},
		{"process_max_fds", float64(snapshot.process.MaxFDs)},
		{"memory_limit_bytes", float64(snapshot.process.MemoryLimitBytes)},
		{"memory_usage_bytes", float64(snapshot.process.MemoryUsageBytes)},
		{"memory_available_bytes", float64(snapshot.process.MemoryAvailableBytes)},
		{"effective_cpu_cores", snapshot.process.Budget.EffectiveCPUs},
		{"gomaxprocs", float64(snapshot.process.Budget.GOMAXPROCS)},
		{"head_age_seconds", snapshot.age.Seconds()},
		{"head_epoch", float64(snapshot.head.Append.Load().HeadEpoch)},
		{"head_shards", float64(snapshot.head.Shards)},
		{"head_series", float64(snapshot.head.Series)},
		{"head_native_bytes", float64(snapshot.head.NativeBytes)},
		{"head_wal_bytes", float64(snapshot.head.WALBytes)},
		{"retained_heads", float64(snapshot.head.RetainedHeads)},
	}

	metrics := make([]prometheus.Metric, 0, len(values)+validityAndCacheMissMetricCount)
	metrics = append(metrics, prometheus.MustNewConstMetric(validDesc, prometheus.GaugeValue, 1))

	for _, value := range values {
		metrics = append(
			metrics,
			prometheus.MustNewConstMetric(resourceDesc, prometheus.GaugeValue, value.value, value.name),
		)
	}

	return append(metrics, prometheus.MustNewConstMetric(
		cacheMissDesc, prometheus.CounterValue, float64(snapshot.head.Append.Load().CacheMissSeries),
	))
}
