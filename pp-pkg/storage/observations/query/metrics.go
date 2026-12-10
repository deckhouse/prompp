package query

import "github.com/prometheus/client_golang/prometheus"

// queryTypeLabelName identifies the bounded query kind on exported metrics.
const queryTypeLabelName = "query_type"

// queryTypeLabelNames lists the variable labels shared by query distribution and inflight metrics.
// Its contents must not be modified after initialization.
var queryTypeLabelNames = []string{queryTypeLabelName}

// operationsDesc exports bounded execution outcomes without expression labels.
var operationsDesc = prometheus.NewDesc(
	"prompp_query_operations_total", "PromQL Exec operations by query kind and outcome.",
	[]string{queryTypeLabelName, "state"}, nil,
)

// inflightDesc includes engine admission waiting and evaluation.
var inflightDesc = prometheus.NewDesc(
	"prompp_query_inflight", "PromQL Exec calls waiting or executing.", queryTypeLabelNames, nil,
)

// latencyDesc measures Exec, not individual storage calls or HTTP response serialization.
var latencyDesc = prometheus.NewDesc(
	"prompp_query_exec_duration_seconds", "Complete PromQL Exec duration in seconds.", queryTypeLabelNames, nil,
)

// windowDesc measures the requested evaluation span, not selector lookback or offset windows.
var windowDesc = prometheus.NewDesc(
	"prompp_query_evaluation_window_seconds", "Requested PromQL evaluation span in seconds.", queryTypeLabelNames, nil,
)

// seriesDesc measures final vector/matrix rows; scalar and string results contain zero series.
var seriesDesc = prometheus.NewDesc(
	"prompp_query_result_series", "Series in successful PromQL vector or matrix results.", queryTypeLabelNames, nil,
)

// samplesDesc exports the existing evaluator sample count without claiming unique storage series.
var samplesDesc = prometheus.NewDesc(
	"prompp_query_evaluated_samples", "Samples accounted by the evaluator, including partial failed executions.",
	queryTypeLabelNames, nil,
)
