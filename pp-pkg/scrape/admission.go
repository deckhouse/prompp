package scrape

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/sync/semaphore"
)

// PROMPP_SCRAPE_MAX_INFLIGHT limits simultaneous target scrapes across
// all jobs of one Manager. Unset, empty and zero preserve the ordinary
// unlimited path. Change it at restart, not via configuration reload.
const scrapeMaxInflightEnv = "PROMPP_SCRAPE_MAX_INFLIGHT"

// When a shard is busy, many concurrent appends can retain HTTP bodies
// and native parsers at the same time. Bound that backlog before fetching
// the body. One permit covers one target, irrespective of its byte size.
// A low limit can delay samples and skip ticks. Monitor the queue together
// with prometheus_target_interval_length_seconds. Time spent waiting is
// intentionally separate from the target's HTTP timeout and scrape duration.
type scrapeAdmission struct {
	slots    *semaphore.Weighted
	limit    prometheus.Gauge
	inflight prometheus.Gauge
	waiting  prometheus.Gauge
	queued   prometheus.Counter
	canceled prometheus.Counter
	wait     prometheus.Histogram
}

func newScrapeAdmission(raw string) (*scrapeAdmission, error) {
	if raw == "" {
		return nil, nil
	}
	n, err := strconv.ParseUint(raw, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("%s must be a non-negative integer: %w", scrapeMaxInflightEnv, err)
	}
	if n == 0 {
		return nil, nil
	}
	a := &scrapeAdmission{
		slots: semaphore.NewWeighted(int64(n)),
		limit: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "prompp_scrape_inflight_limit",
			Help: "Configured maximum number of simultaneous target scrapes across all jobs.",
		}),
		inflight: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "prompp_scrape_inflight",
			Help: "Target scrapes currently fetching, processing or reporting samples.",
		}),
		waiting: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "prompp_scrape_waiting",
			Help: "Target scrapes waiting for an available slot.",
		}),
		queued: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "prompp_scrape_queued_total",
			Help: "Target scrapes that could not start immediately, counted on entering the queue.",
		}),
		canceled: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "prompp_scrape_queue_canceled_total",
			Help: "Queued target scrapes canceled before starting.",
		}),
		wait: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "prompp_scrape_queue_wait_seconds",
			Help: "Queue wait for target scrapes that could not start immediately, including canceled waits.",
			Buckets: []float64{
				0.0001, 0.0005, 0.001, 0.005, 0.01, 0.025, 0.05,
				0.1, 0.25, 0.5, 1, 2.5, 5, 10, 15, 30, 60,
			},
		}),
	}
	a.limit.Set(float64(n))
	return a, nil
}

// Register the metrics as a single collector only for an enabled manager.
func (a *scrapeAdmission) Describe(ch chan<- *prometheus.Desc) {
	prometheus.DescribeByCollect(a, ch)
}

func (a *scrapeAdmission) Collect(ch chan<- prometheus.Metric) {
	ch <- a.limit
	ch <- a.inflight
	ch <- a.waiting
	ch <- a.queued
	ch <- a.canceled
	ch <- a.wait
}

func (a *scrapeAdmission) acquire(ctx context.Context) bool {
	if a == nil {
		return true
	}
	if ctx.Err() != nil {
		return false
	}
	// Avoid timers and queue metrics on the unsaturated path. TryAcquire
	// respects existing waiters, so a busy target cannot jump the queue.
	if !a.slots.TryAcquire(1) {
		start := time.Now()
		a.queued.Inc()
		a.waiting.Inc()
		// Only a successful Acquire transfers a permit to the scrape loop.
		// A reload can cancel a queued target while another job is waiting.
		// Count the wait even on cancellation. Calling Release after a
		// failed Acquire could free another target's permit or panic.
		err := a.slots.Acquire(ctx, 1)
		a.waiting.Dec()
		a.wait.Observe(time.Since(start).Seconds())
		if err != nil {
			a.canceled.Inc()
			return false
		}
	}
	a.inflight.Inc()
	return true
}

func (a *scrapeAdmission) release() {
	if a != nil {
		a.inflight.Dec()
		a.slots.Release(1)
	}
}
