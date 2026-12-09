package query

import (
	"context"
	"errors"
	"math/bits"
	"math/rand/v2"
	"runtime"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/sys/cpu"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations"
	"github.com/prometheus/prometheus/pp/go/util/stagestats"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/util/stats"
)

// maxStripes bounds the number of independently locked query observation stripes.
const maxStripes = 64

// metricsPerQueryType is the number of metrics emitted for each query type.
const metricsPerQueryType = 9

//
// Observations
//

// Observations implements full-Exec observation with striped counters and timestamps for active calls.
// It never retains a query expression, result label set or head identity.
type Observations struct {
	clock   stagestats.Clock
	stripes []stripe
	mask    uint32
	metrics observations.MetricCache
}

// NewObservations initializes a fixed number of stripes in clock's monotonic domain.
func NewObservations(clock stagestats.Clock) *Observations {
	count := 1 << bits.Len(uint(min(runtime.GOMAXPROCS(0), maxStripes)-1))

	return &Observations{
		clock:   clock,
		stripes: make([]stripe, count),
		mask:    uint32(count - 1), // #nosec G115 // stripes <= maxStripes
	}
}

// BeginQuery implements [promql.QueryObserver] and returns the call's monotonic value token.
func (o *Observations) BeginQuery(statement parser.Statement) promql.QueryObservation {
	kind := Unknown
	var window uint64

	if statement, ok := statement.(*parser.EvalStmt); ok {
		kind = Instant
		window = uint64(statement.End.Sub(statement.Start)) // #nosec G115 // Engine validates End >= Start.

		if statement.Interval > 0 {
			kind = Range
		}
	}

	index := rand.Uint32() & o.mask // #nosec G404 // Nonsecurity stripe selection.
	stripe := &o.stripes[index]
	stripe.mu.Lock()
	start := o.clock.Now()
	profile := &stripe.profiles[kind]
	profile.started++
	profile.inflight++
	if stripe.starts == nil {
		stripe.starts = make(map[int64]uint64)
	}
	stripe.starts[start]++

	if kind != Unknown {
		profile.evaluationWindow.Observe(window)
	}

	stripe.mu.Unlock()

	return promql.QueryObservation{Started: start, EvaluationWindow: window, Type: uint8(kind), Stripe: index}
}

// Collect exports consistent profiles through a shared cache lasting 15 seconds.
func (o *Observations) Collect(ch chan<- prometheus.Metric) {
	o.metrics.Collect(ch, o.clock, o.collectMetrics)
}

// Describe implements [prometheus.Collector].
func (*Observations) Describe(ch chan<- *prometheus.Desc) {
	ch <- operationsDesc
	ch <- inflightDesc
	ch <- latencyDesc
	ch <- windowDesc
	ch <- seriesDesc
	ch <- samplesDesc
}

// EndQuery records the outcome and partial evaluator accounting of one completed or aborted Exec.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (o *Observations) EndQuery(token promql.QueryObservation, result *promql.Result, sampleStats *stats.QuerySamples) {
	stripe := &o.stripes[token.Stripe]
	stripe.mu.Lock()
	profile := &stripe.profiles[token.Type]
	profile.inflight--
	if stripe.starts[token.Started] == 1 {
		delete(stripe.starts, token.Started)
	} else {
		stripe.starts[token.Started]--
	}
	profile.latency.Observe(uint64(o.clock.Now() - token.Started))     // #nosec G115 // Monotonic elapsed time.
	profile.evaluatedSamples.Observe(uint64(sampleStats.TotalSamples)) // #nosec G115 // Nonnegative engine count.
	switch {
	case result == nil:
		profile.failed++
	case result.Err != nil:
		_, canceled := errors.AsType[promql.ErrQueryCanceled](result.Err)
		_, timeout := errors.AsType[promql.ErrQueryTimeout](result.Err)

		if canceled || timeout || errors.Is(result.Err, context.Canceled) ||
			errors.Is(result.Err, context.DeadlineExceeded) {
			profile.canceled++
		} else {
			profile.failed++
		}
	default:
		profile.completed++
		if Type(token.Type) != Unknown {
			profile.completedEvaluationWindow.Observe(token.EvaluationWindow)
		}

		var series uint64

		switch value := result.Value.(type) {
		case promql.Vector:
			series = uint64(len(value))
		case promql.Matrix:
			series = uint64(len(value))
		}

		profile.resultSeries.Observe(series)
	}

	stripe.mu.Unlock()
}

// Snapshot returns all operation counts and distributions from one locked observation.
func (o *Observations) Snapshot() Snapshot {
	for index := range o.stripes {
		o.stripes[index].mu.Lock()
	}

	var snapshot Snapshot

	for index := range o.stripes {
		for kind := range TypeCount {
			snapshot.profiles[kind].Merge(&o.stripes[index].profiles[kind])
		}

		for start := range o.stripes[index].starts {
			if !snapshot.hasInflight || start < snapshot.oldestStarted {
				snapshot.oldestStarted, snapshot.hasInflight = start, true
			}
		}
	}

	for index := len(o.stripes) - 1; index >= 0; index-- {
		o.stripes[index].mu.Unlock()
	}

	return snapshot
}

// collectMetrics builds immutable metrics for all query kinds from one fresh [Observations.Snapshot].
func (o *Observations) collectMetrics() []prometheus.Metric {
	snapshot := o.Snapshot()
	metrics := make([]prometheus.Metric, 0, int(TypeCount)*metricsPerQueryType)

	for kind := range TypeCount {
		profile := snapshot.Profile(kind)
		name := kind.String()
		latency := profile.Latency()
		window := profile.EvaluationWindow()
		series := profile.ResultSeries()
		samples := profile.EvaluatedSamples()
		metrics = append(metrics,
			prometheus.MustNewConstMetric(
				operationsDesc, prometheus.CounterValue, float64(profile.Started()), name, "started",
			),
			prometheus.MustNewConstMetric(
				operationsDesc, prometheus.CounterValue, float64(profile.Completed()), name, "completed",
			),
			prometheus.MustNewConstMetric(
				operationsDesc, prometheus.CounterValue, float64(profile.Canceled()), name, "canceled",
			),
			prometheus.MustNewConstMetric(
				operationsDesc, prometheus.CounterValue, float64(profile.Failed()), name, "failed",
			),
			prometheus.MustNewConstMetric(inflightDesc, prometheus.GaugeValue, float64(profile.Inflight()), name),
			latency.Metric(latencyDesc, 1/float64(time.Second), name),
			window.Metric(windowDesc, 1/float64(time.Second), name),
			series.Metric(seriesDesc, 1, name),
			samples.Metric(samplesDesc, 1, name),
		)
	}

	return metrics
}

//
// stripe
//

// stripe owns query profiles and a census of active start times under one mutex.
type stripe struct {
	mu       sync.Mutex
	profiles [TypeCount]Profile
	starts   map[int64]uint64
	_        cpu.CacheLinePad
}
