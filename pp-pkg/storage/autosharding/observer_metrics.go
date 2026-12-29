package autosharding

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/query"
	"github.com/prometheus/prometheus/pp/go/util"
)

// observerMetrics exposes bounded reasons and numeric shard targets without head or workload labels.
type observerMetrics struct {
	state              *prometheus.GaugeVec
	decisions          *prometheus.CounterVec
	confirmationResets *prometheus.CounterVec
	queryShapeResets   *prometheus.CounterVec
	queryIncomplete    *prometheus.CounterVec
	actual             *prometheus.GaugeVec
	pinned             *prometheus.GaugeVec
	candidate          prometheus.Gauge
	lastCandidate      *prometheus.GaugeVec
	lastProposalTime   *prometheus.GaugeVec
	estimated          *prometheus.GaugeVec
	lastEstimate       *prometheus.GaugeVec
	lastEstimateTime   *prometheus.GaugeVec
	queries            prometheus.Gauge
	duration           prometheus.Summary
}

// newObserverMetrics registers observe-only state and decision telemetry.
//
//revive:disable-next-line:function-length // this is constructor.
func newObserverMetrics(registerer prometheus.Registerer) *observerMetrics {
	factory := util.NewUnconflictRegisterer(registerer)

	return &observerMetrics{
		state: factory.NewGaugeVec(prometheus.GaugeOpts{
			Name: "prompp_auto_sharding_state", Help: "Auto-sharding mode; observe-only never applies a target.",
		}, []string{"state"}),
		decisions: factory.NewCounterVec(prometheus.CounterOpts{
			Name: "prompp_auto_sharding_decisions_total", Help: "Observation decisions by bounded action and reason.",
		}, []string{"action", "reason"}),
		confirmationResets: factory.NewCounterVec(prometheus.CounterOpts{
			Name: "prompp_auto_sharding_confirmation_resets_total",
			Help: "Lost confirmation streaks by direction and reason.",
		}, []string{"direction", "reason"}),
		queryShapeResets: factory.NewCounterVec(prometheus.CounterOpts{
			Name: "prompp_auto_sharding_query_shape_resets_total",
			Help: "PromQL component changes that reset confirmations.",
		}, []string{"direction", "query_type", "component"}),
		queryIncomplete: factory.NewCounterVec(prometheus.CounterOpts{
			Name: "prompp_auto_sharding_query_incomplete_total",
			Help: "Observe-only query_incomplete decisions by blocking query class and cause.",
		}, []string{"query_type", "cause"}),
		actual: factory.NewGaugeVec(prometheus.GaugeOpts{
			Name: "prompp_auto_sharding_actual_shards", Help: "Actual shard count, absent when the head is unknown.",
		}, nil),
		pinned: factory.NewGaugeVec(prometheus.GaugeOpts{
			Name: "prompp_auto_sharding_pinned_shards",
			Help: "Configured manual shard count, or zero when not pinned; absent when not sampled.",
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
		lastEstimate: factory.NewGaugeVec(prometheus.GaugeOpts{
			Name: "prompp_auto_sharding_last_estimated_shards",
			Help: "Shard count of the last matching estimate, absent before the first matching window.",
		}, nil),
		lastEstimateTime: factory.NewGaugeVec(prometheus.GaugeOpts{
			Name: "prompp_auto_sharding_last_estimate_timestamp_seconds",
			Help: "Unix time in seconds of the last matching estimate, absent before the first matching window.",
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

// clearDecision removes the live result after a sampler failure without discarding history.
func (m *observerMetrics) clearDecision() {
	m.actual.Reset()
	m.candidate.Set(0)
	m.queries.Set(0)
}

// record exports the result of one serial sample; a Hold clears the previous candidate.
func (m *observerMetrics) record(decision Decision, duration time.Duration) {
	m.decisions.WithLabelValues(decisionActionLabel(decision.Action), string(decision.Reason)).Inc()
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

// recordConfirmationReset counts evidence loss, excluding successful proposals and empty streaks.
func (m *observerMetrics) recordConfirmationReset(reset confirmationReset) {
	direction := confirmationDirectionLabel(reset.direction)
	if direction == "" {
		return
	}

	m.confirmationResets.WithLabelValues(direction, string(reset.reason)).Inc()

	labels := [...]string{
		queryShapeEvaluationWindow: "evaluation_window",
		queryShapeResultSeries:     "result_series",
		queryShapeEvaluatedSamples: "evaluated_samples",
		queryShapeExposure:         "exposure",
	}

	for _, kind := range [...]query.Type{query.Instant, query.Range} {
		for component, changed := range reset.queryChanges[kind] {
			if changed {
				m.queryShapeResets.WithLabelValues(direction, kind.String(), labels[component]).Inc()
			}
		}
	}
}

// recordEstimate clears only the current estimate when no calibration applies.
func (m *observerMetrics) recordEstimate(shards uint16, at time.Time) {
	if shards == 0 {
		m.estimated.Reset()

		return
	}

	m.estimated.WithLabelValues().Set(float64(shards))
	m.lastEstimate.WithLabelValues().Set(float64(shards))
	m.lastEstimateTime.WithLabelValues().Set(float64(at.UnixNano()) / float64(time.Second))
}

// recordProposal retains the last non-Hold target and its wall-clock time across samples.
func (m *observerMetrics) recordProposal(shards uint16, at time.Time) {
	m.lastCandidate.WithLabelValues().Set(float64(shards))
	m.lastProposalTime.WithLabelValues().Set(float64(at.UnixNano()) / float64(time.Second))
}

// confirmationDirectionLabel identifies the discarded streak, or reports that no streak was lost.
func confirmationDirectionLabel(action Action) string {
	switch action {
	case Increase:
		return "up"
	case Decrease:
		return "down"
	default:
		return ""
	}
}

// decisionActionLabel returns the bounded action exported with each decision.
func decisionActionLabel(action Action) string {
	switch action {
	case Increase:
		return "increase"
	case Decrease:
		return "decrease"
	default:
		return "hold"
	}
}
