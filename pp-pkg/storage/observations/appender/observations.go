package appender

import (
	"math/bits"
	"math/rand/v2"
	"reflect"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations"
)

const (
	// maxObservationStripes bounds accounting memory independently of append concurrency.
	maxObservationStripes = 64
	// loadMetricCount sizes the export for the seven lifecycle pairs and the remaining gauges and histograms.
	loadMetricCount = 29
	// loadStatePreparing is the metric state label for calls decoding input
	// or undergoing HA selection before admission.
	loadStatePreparing = "preparing"
	// loadStateInflight is the metric state label for admitted calls currently executing.
	loadStateInflight = "inflight"
	// loadStateWaiting is the metric state label for calls queued for admission.
	loadStateWaiting = "waiting"
)

//
// LoadCount
//

// LoadCount counts operations and their samples at one append boundary.
type LoadCount struct {
	Calls   uint64
	Samples uint64
}

//
// LoadSnapshot
//

// LoadSnapshot contains cumulative adapter observations, not a mixture of per-target metrics.
// Lifecycle sample counters count decoded input; AcceptedSamples counts successful relabeling output.
// A window crossing HeadEpoch must be discarded rather than interpreted as one head's throughput.
type LoadSnapshot struct {
	Offered   LoadCount
	Admitted  LoadCount
	Completed LoadCount
	Canceled  LoadCount
	Rejected  LoadCount
	Failed    LoadCount
	// HADropped counts known duplicate-replica input included in Offered but excluded from head workload.
	HADropped LoadCount

	// AcceptedSamples counts SamplesAdded reported by successful append calls, not WAL durability.
	AcceptedSamples uint64
	// CacheMissSeries counts successful append SeriesAdded, including relabel cache refill, not exact churn.
	CacheMissSeries uint64

	// UnknownSamples counts finished requests whose input sample count could not be decoded.
	UnknownSamples uint64
	// Undecoded counts outstanding calls not yet known to have decoded input eligible for admission.
	Undecoded       uint64
	Preparing       uint64
	Waiting         uint64
	Inflight        uint64
	WaitingSamples  uint64
	InflightSamples uint64

	// WaitingSeconds and InflightSeconds are concurrency integrals, not elapsed wall time or CPU usage.
	WaitingSeconds  float64
	InflightSeconds float64

	// HeadID and Generation identify the last admitted actual head; they are empty before admission.
	HeadID     string
	Generation uint64
	HeadEpoch  uint64
}

// PendingSamples returns decoded input still outstanding across preparation, admission and execution.
// The outcome totals and offered input are collected under the same stripe locks.
// Their difference remains exact across cumulative counter wrap if outstanding input fits in uint64.
func (s *LoadSnapshot) PendingSamples() uint64 {
	return s.Offered.Samples - s.Completed.Samples - s.Canceled.Samples - s.Rejected.Samples -
		s.Failed.Samples - s.HADropped.Samples
}

//
// Observations
//

// observationHead is the immutable actual-head identity shared by all observation stripes.
type observationHead struct {
	id         string
	generation uint64
	epoch      uint64
}

// Observations keeps a bounded, consistent in-process snapshot of active-head appends.
// Each call updates one stripe; snapshots lock all stripes in order.
type Observations struct {
	clock      clockwork.Clock
	origin     time.Time
	systemTime bool
	stripes    []observationStripe
	stripeMask uint32
	head       atomic.Pointer[observationHead]
	metrics    observations.MetricCache
}

// NewObservations initializes append observations using the supplied monotonic clock.
func NewObservations(clock clockwork.Clock) *Observations {
	count := 1 << bits.Len(uint(min(runtime.GOMAXPROCS(0), maxObservationStripes)-1))
	o := &Observations{
		clock:      clock,
		stripes:    make([]observationStripe, count),
		stripeMask: uint32(count - 1), // #nosec G115 // stripes <= maxStripes
		systemTime: reflect.TypeOf(clock) == reflect.TypeOf(clockwork.NewRealClock()),
	}
	o.head.Store(&observationHead{})
	now := clock.Now()
	o.origin = now

	for index := range o.stripes {
		o.stripes[index].owner = o
	}

	return o
}

// Begin records a call before decoding or admission.
func (o *Observations) Begin() Observation {
	stripe := &o.stripes[rand.Uint32()&o.stripeMask] // #nosec G404 // Nonsecurity stripe selection.
	stripe.mu.Lock()
	stripe.load.Offered.Calls++
	stripe.load.Preparing++
	stripe.load.Undecoded++
	now := o.Now()
	stripe.mu.Unlock()

	return Observation{stripe: stripe, started: now}
}

// Collect implements [prometheus.Collector] with a shared export cache lasting 15 seconds.
func (o *Observations) Collect(ch chan<- prometheus.Metric) {
	o.metrics.Collect(ch, o, o.collectMetrics)
}

// Describe implements [prometheus.Collector].
func (*Observations) Describe(ch chan<- *prometheus.Desc) {
	ch <- loadOperationsDesc
	ch <- loadSamplesDesc
	ch <- loadAcceptedSamplesDesc
	ch <- loadGaugesDesc
	ch <- loadOutstandingSamplesDesc
	ch <- loadConcurrencyTimeDesc
	ch <- loadUnknownSamplesDesc
	ch <- loadSizeSamplesDesc
	ch <- loadSizeSeriesDesc
	ch <- loadLatencyDesc
}

// Now returns monotonic nanoseconds since construction using the injected clock.
// It shares the domain of the boundaries returned by [Observation.Wait], [Observation.Admit] and [Observation.Finish].
func (o *Observations) Now() int64 {
	// Only clockwork's exact real-clock type delegates Now to time.Now.
	// Wrappers and injected clocks must retain their own clock domain.
	if o.systemTime {
		return int64(time.Since(o.origin))
	}

	return int64(o.clock.Now().Sub(o.origin))
}

// Snapshot returns lifecycle counters and distributions from one locked observation boundary.
// It includes time spent by currently outstanding requests.
//
//revive:disable-next-line:function-length // this is a complex algorithm.
func (o *Observations) Snapshot() ProfileSnapshot {
	for index := range o.stripes {
		o.stripes[index].mu.Lock()
	}

	now := o.Now()
	snapshot := ProfileSnapshot{observedAt: now}

	for index := range o.stripes {
		stripe := &o.stripes[index]
		stripe.integrate(now)
		snapshot.load.Offered.Calls += stripe.load.Offered.Calls
		snapshot.load.Offered.Samples += stripe.load.Offered.Samples
		snapshot.load.Admitted.Calls += stripe.load.Admitted.Calls
		snapshot.load.Admitted.Samples += stripe.load.Admitted.Samples
		snapshot.load.Completed.Calls += stripe.load.Completed.Calls
		snapshot.load.Completed.Samples += stripe.load.Completed.Samples
		snapshot.load.Canceled.Calls += stripe.load.Canceled.Calls
		snapshot.load.Canceled.Samples += stripe.load.Canceled.Samples
		snapshot.load.Rejected.Calls += stripe.load.Rejected.Calls
		snapshot.load.Rejected.Samples += stripe.load.Rejected.Samples
		snapshot.load.Failed.Calls += stripe.load.Failed.Calls
		snapshot.load.Failed.Samples += stripe.load.Failed.Samples
		snapshot.load.HADropped.Calls += stripe.load.HADropped.Calls
		snapshot.load.HADropped.Samples += stripe.load.HADropped.Samples
		snapshot.load.AcceptedSamples += stripe.load.AcceptedSamples
		snapshot.load.CacheMissSeries += stripe.load.CacheMissSeries
		snapshot.load.UnknownSamples += stripe.load.UnknownSamples
		snapshot.load.Undecoded += stripe.load.Undecoded
		snapshot.load.Preparing += stripe.load.Preparing
		snapshot.load.Waiting += stripe.load.Waiting
		snapshot.load.Inflight += stripe.load.Inflight
		snapshot.load.WaitingSamples += stripe.load.WaitingSamples
		snapshot.load.InflightSamples += stripe.load.InflightSamples
		snapshot.load.WaitingSeconds += stripe.load.WaitingSeconds
		snapshot.load.InflightSeconds += stripe.load.InflightSeconds

		snapshot.distributions.Merge(&stripe.profile)
	}

	head := o.head.Load()
	snapshot.load.HeadID, snapshot.load.Generation, snapshot.load.HeadEpoch = head.id, head.generation, head.epoch

	for index := len(o.stripes) - 1; index >= 0; index-- {
		o.stripes[index].mu.Unlock()
	}

	return snapshot
}

// collectMetrics builds immutable lifecycle and distribution metrics from one fresh [Observations.Snapshot].
func (o *Observations) collectMetrics() []prometheus.Metric {
	profile := o.Snapshot()
	s := profile.Load()
	d := profile.Distributions()
	metrics := make([]prometheus.Metric, 0, loadMetricCount)
	emitCount := func(state string, count LoadCount) {
		metrics = append(metrics,
			prometheus.MustNewConstMetric(loadOperationsDesc, prometheus.CounterValue, float64(count.Calls), state),
			prometheus.MustNewConstMetric(loadSamplesDesc, prometheus.CounterValue, float64(count.Samples), state),
		)
	}

	emitCount("offered", s.Offered)
	emitCount("admitted", s.Admitted)
	emitCount("completed", s.Completed)
	emitCount("canceled", s.Canceled)
	emitCount("rejected", s.Rejected)
	emitCount("failed", s.Failed)
	emitCount("ha_dropped", s.HADropped)

	return append(metrics,
		prometheus.MustNewConstMetric(loadGaugesDesc, prometheus.GaugeValue, float64(s.Preparing), loadStatePreparing),
		prometheus.MustNewConstMetric(loadGaugesDesc, prometheus.GaugeValue, float64(s.Waiting), loadStateWaiting),
		prometheus.MustNewConstMetric(loadGaugesDesc, prometheus.GaugeValue, float64(s.Inflight), loadStateInflight),
		prometheus.MustNewConstMetric(
			loadOutstandingSamplesDesc, prometheus.GaugeValue, float64(s.WaitingSamples), loadStateWaiting,
		),
		prometheus.MustNewConstMetric(
			loadOutstandingSamplesDesc, prometheus.GaugeValue, float64(s.InflightSamples), loadStateInflight,
		),
		prometheus.MustNewConstMetric(loadConcurrencyTimeDesc, prometheus.CounterValue, s.WaitingSeconds, loadStateWaiting),
		prometheus.MustNewConstMetric(loadConcurrencyTimeDesc, prometheus.CounterValue, s.InflightSeconds, loadStateInflight),
		prometheus.MustNewConstMetric(loadAcceptedSamplesDesc, prometheus.CounterValue, float64(s.AcceptedSamples)),
		prometheus.MustNewConstMetric(loadUnknownSamplesDesc, prometheus.CounterValue, float64(s.UnknownSamples)),
		d.InputSamples.Metric(loadSizeSamplesDesc, 1, "input"),
		d.AcceptedSamples.Metric(loadSizeSamplesDesc, 1, "accepted"),
		d.InputSeries.Metric(loadSizeSeriesDesc, 1, "input"),
		d.AcceptedSeries.Metric(loadSizeSeriesDesc, 1, "accepted"),
		d.AdmissionWait.Metric(loadLatencyDesc, 1/float64(time.Second), "admission_wait"),
		d.Latency.Metric(loadLatencyDesc, 1/float64(time.Second), "total"),
	)
}
