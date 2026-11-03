package observations

import (
	"math/bits"
	"math/rand/v2"
	"reflect"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
)

const (
	// maxObservationStripes bounds accounting memory independently of append concurrency.
	maxObservationStripes = 64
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
}

// NewObservations initializes append observations using the supplied monotonic clock.
func NewObservations(clock clockwork.Clock) *Observations {
	count := 1 << bits.Len(uint(min(runtime.GOMAXPROCS(0), maxObservationStripes)-1))
	o := &Observations{
		clock: clock, stripes: make([]observationStripe, count), stripeMask: uint32(count - 1),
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
	stripe.mu.Unlock()

	return Observation{stripe: stripe}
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

// Snapshot returns one consistent snapshot, including time spent by currently outstanding requests.
func (o *Observations) Snapshot() LoadSnapshot {
	for index := range o.stripes {
		o.stripes[index].mu.Lock()
	}

	now := o.Now()
	var snapshot LoadSnapshot

	for index := range o.stripes {
		stripe := &o.stripes[index]
		stripe.integrate(now)
		load := &stripe.load
		snapshot.Offered.Calls += load.Offered.Calls
		snapshot.Offered.Samples += load.Offered.Samples
		snapshot.Admitted.Calls += load.Admitted.Calls
		snapshot.Admitted.Samples += load.Admitted.Samples
		snapshot.Completed.Calls += load.Completed.Calls
		snapshot.Completed.Samples += load.Completed.Samples
		snapshot.Canceled.Calls += load.Canceled.Calls
		snapshot.Canceled.Samples += load.Canceled.Samples
		snapshot.Rejected.Calls += load.Rejected.Calls
		snapshot.Rejected.Samples += load.Rejected.Samples
		snapshot.Failed.Calls += load.Failed.Calls
		snapshot.Failed.Samples += load.Failed.Samples
		snapshot.AcceptedSamples += load.AcceptedSamples
		snapshot.UnknownSamples += load.UnknownSamples
		snapshot.Preparing += load.Preparing
		snapshot.Waiting += load.Waiting
		snapshot.Inflight += load.Inflight
		snapshot.WaitingSamples += load.WaitingSamples
		snapshot.InflightSamples += load.InflightSamples
		snapshot.WaitingSeconds += load.WaitingSeconds
		snapshot.InflightSeconds += load.InflightSeconds
	}

	head := o.head.Load()
	snapshot.HeadID, snapshot.Generation, snapshot.HeadEpoch = head.id, head.generation, head.epoch

	for index := len(o.stripes) - 1; index >= 0; index-- {
		o.stripes[index].mu.Unlock()
	}

	return snapshot
}
