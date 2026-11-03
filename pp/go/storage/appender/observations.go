package appender

import (
	"sync"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
)

const (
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

	// AcceptedSamples counts SamplesAdded reported by successful append calls, not WAL durability.
	AcceptedSamples uint64

	// UnknownSamples counts finished requests whose input sample count could not be decoded.
	UnknownSamples  uint64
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

//
// Observations
//

// Observations keeps a bounded, consistent in-process snapshot of active-head appends.
// One mutex protects lifecycle transitions and their time integrals; no target or series map is retained.
type Observations struct {
	mu       sync.Mutex
	clock    clockwork.Clock
	lastTime time.Time
	load     LoadSnapshot
}

// NewObservations initializes append observations using the supplied monotonic clock.
func NewObservations(clock clockwork.Clock) *Observations {
	return &Observations{clock: clock, lastTime: clock.Now()}
}

// Begin records a call before decoding or admission.
func (o *Observations) Begin() Observation {
	o.mu.Lock()
	o.load.Offered.Calls++
	o.load.Preparing++
	o.mu.Unlock()

	return Observation{owner: o}
}

// Collect implements [prometheus.Collector] using the same snapshot consumed in-process.
func (o *Observations) Collect(ch chan<- prometheus.Metric) {
	s := o.Snapshot()

	emitCount := func(state string, count LoadCount) {
		ch <- prometheus.MustNewConstMetric(
			loadOperationsDesc, prometheus.CounterValue, float64(count.Calls), state,
		)
		ch <- prometheus.MustNewConstMetric(
			loadSamplesDesc, prometheus.CounterValue, float64(count.Samples), state,
		)
	}

	emitCount("offered", s.Offered)
	emitCount("admitted", s.Admitted)
	emitCount("completed", s.Completed)
	emitCount("canceled", s.Canceled)
	emitCount("rejected", s.Rejected)
	emitCount("failed", s.Failed)

	ch <- prometheus.MustNewConstMetric(loadGaugesDesc, prometheus.GaugeValue, float64(s.Preparing), loadStatePreparing)
	ch <- prometheus.MustNewConstMetric(loadGaugesDesc, prometheus.GaugeValue, float64(s.Waiting), loadStateWaiting)
	ch <- prometheus.MustNewConstMetric(loadGaugesDesc, prometheus.GaugeValue, float64(s.Inflight), loadStateInflight)
	ch <- prometheus.MustNewConstMetric(
		loadOutstandingSamplesDesc, prometheus.GaugeValue, float64(s.WaitingSamples), loadStateWaiting,
	)
	ch <- prometheus.MustNewConstMetric(
		loadOutstandingSamplesDesc, prometheus.GaugeValue, float64(s.InflightSamples), loadStateInflight,
	)
	ch <- prometheus.MustNewConstMetric(
		loadConcurrencyTimeDesc, prometheus.CounterValue, s.WaitingSeconds, loadStateWaiting,
	)
	ch <- prometheus.MustNewConstMetric(
		loadConcurrencyTimeDesc, prometheus.CounterValue, s.InflightSeconds, loadStateInflight,
	)
	ch <- prometheus.MustNewConstMetric(loadAcceptedSamplesDesc, prometheus.CounterValue, float64(s.AcceptedSamples))
	ch <- prometheus.MustNewConstMetric(loadUnknownSamplesDesc, prometheus.CounterValue, float64(s.UnknownSamples))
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
}

// Snapshot returns one consistent snapshot, including time spent by currently outstanding requests.
func (o *Observations) Snapshot() LoadSnapshot {
	o.mu.Lock()
	o.integrate()
	snapshot := o.load
	o.mu.Unlock()

	return snapshot
}

// integrate accumulates waiting and inflight concurrency multiplied by elapsed seconds since the last update.
// It advances the integration timestamp; the caller must hold the mutex.
func (o *Observations) integrate() {
	now := o.clock.Now()
	elapsed := now.Sub(o.lastTime).Seconds()
	o.load.WaitingSeconds += elapsed * float64(o.load.Waiting)
	o.load.InflightSeconds += elapsed * float64(o.load.Inflight)
	o.lastTime = now
}
