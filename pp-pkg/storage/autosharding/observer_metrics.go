package autosharding

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/prometheus/prometheus/pp/go/util"
)

// observerMetrics exposes bounded reasons and numeric shard targets without head or workload labels.
type observerMetrics struct {
	state            *prometheus.GaugeVec
	decisions        *prometheus.CounterVec
	actual           *prometheus.GaugeVec
	candidate        prometheus.Gauge
	lastCandidate    *prometheus.GaugeVec
	lastProposalTime *prometheus.GaugeVec
	estimated        *prometheus.GaugeVec
	queries          prometheus.Gauge
	duration         prometheus.Summary
}

// newObserverMetrics registers observe-only state and decision telemetry.
func newObserverMetrics(registerer prometheus.Registerer) *observerMetrics {
	factory := util.NewUnconflictRegisterer(registerer)

	return &observerMetrics{
		state: factory.NewGaugeVec(prometheus.GaugeOpts{
			Name: "prompp_auto_sharding_state", Help: "Auto-sharding mode; observe-only never applies a target.",
		}, []string{"state"}),
		decisions: factory.NewCounterVec(prometheus.CounterOpts{
			Name: "prompp_auto_sharding_decisions_total", Help: "Observation decisions by bounded action and reason.",
		}, []string{"action", "reason"}),
		actual: factory.NewGaugeVec(prometheus.GaugeOpts{
			Name: "prompp_auto_sharding_actual_shards", Help: "Actual shard count, absent when the head is unknown.",
		}, nil),
		candidate: factory.NewGauge(prometheus.GaugeOpts{
			Name: "prompp_auto_sharding_candidate_shards", Help: "Proposed shard count, or zero when holding.",
		}),
		lastCandidate: factory.NewGaugeVec(prometheus.GaugeOpts{
			Name: "prompp_auto_sharding_last_candidate_shards",
			Help: "Shard count of the last proposal, absent before the first proposal.",
		}, nil),
		lastProposalTime: factory.NewGaugeVec(prometheus.GaugeOpts{
			Name: "prompp_auto_sharding_last_proposal_timestamp_seconds",
			Help: "Unix time in seconds of the last proposal, absent before the first proposal.",
		}, nil),
		estimated: factory.NewGaugeVec(prometheus.GaugeOpts{
			Name: "prompp_auto_sharding_estimated_shards",
			Help: "Smallest calibrated shard count for the observed workload; absent without a matching profile.",
		}, nil),
		queries: factory.NewGauge(prometheus.GaugeOpts{
			Name: "prompp_auto_sharding_queries_observed",
			Help: "Whether the last proposal had observed query exposure.",
		}),
		duration: util.MustRegisterOrGet(registerer, prometheus.NewSummary(prometheus.SummaryOpts{
			Name: "prompp_auto_sharding_sample_duration_seconds", Help: "Fresh snapshot and decision duration.",
		})),
	}
}

// record exports the result of one serial sample; a Hold clears the previous candidate.
func (m *observerMetrics) record(decision Decision, duration time.Duration) {
	action := "hold"

	switch decision.Action {
	case Hold:
	case Increase:
		action = "increase"
	case Decrease:
		action = "decrease"
	}

	m.decisions.WithLabelValues(action, string(decision.Reason)).Inc()
	if decision.CurrentShards == 0 {
		m.actual.Reset()
	} else {
		m.actual.WithLabelValues().Set(float64(decision.CurrentShards))
	}

	m.candidate.Set(float64(decision.CandidateShards))
	m.queries.Set(0)

	if decision.QueriesObserved {
		m.queries.Set(1)
	}

	m.duration.Observe(duration.Seconds())
}

// recordEstimate removes the series rather than reporting zero when no calibration applies.
func (m *observerMetrics) recordEstimate(shards uint16) {
	if shards == 0 {
		m.estimated.Reset()

		return
	}

	m.estimated.WithLabelValues().Set(float64(shards))
}

// recordProposal retains the last non-Hold target and its wall-clock time across samples.
func (m *observerMetrics) recordProposal(shards uint16, at time.Time) {
	m.lastCandidate.WithLabelValues().Set(float64(shards))
	m.lastProposalTime.WithLabelValues().Set(float64(at.UnixNano()) / float64(time.Second))
}
