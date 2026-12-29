package appender

import "github.com/prometheus/client_golang/prometheus"

// loadBoundaryLabelNames lists the variable labels shared by append distribution metrics.
// Its contents must not be modified after initialization.
var loadBoundaryLabelNames = []string{"boundary"}

// loadStateLabelNames lists the variable labels shared by append state metrics.
// Its contents must not be modified after initialization.
var loadStateLabelNames = []string{"state"}

//
// Metrics
//

// loadOperationsDesc exports the bounded set of lifecycle operation counters.
var loadOperationsDesc = prometheus.NewDesc(
	"prompp_head_append_operations_total", "Active-head append operations by lifecycle boundary.",
	loadStateLabelNames,
	nil,
)

// loadSamplesDesc exports decoded input samples at each lifecycle boundary.
var loadSamplesDesc = prometheus.NewDesc(
	"prompp_head_append_samples_total", "Active-head append samples by lifecycle boundary.", loadStateLabelNames, nil,
)

// loadAcceptedSamplesDesc exports successful relabeling output separately from serviced input.
var loadAcceptedSamplesDesc = prometheus.NewDesc(
	"prompp_head_append_accepted_samples_total", "SamplesAdded reported by successful append calls.", nil, nil,
)

// loadGaugesDesc exports outstanding operations without head, target or series labels.
var loadGaugesDesc = prometheus.NewDesc(
	"prompp_head_append_outstanding", "Outstanding active-head append operations.", loadStateLabelNames, nil,
)

// loadOutstandingSamplesDesc exports decoded input samples waiting or executing.
var loadOutstandingSamplesDesc = prometheus.NewDesc(
	"prompp_head_append_outstanding_samples", "Outstanding decoded input samples.", loadStateLabelNames, nil,
)

// loadConcurrencyTimeDesc exports the integral of append concurrency, not CPU time.
var loadConcurrencyTimeDesc = prometheus.NewDesc(
	"prompp_head_append_concurrency_seconds_total",
	"Time integral of active-head append concurrency in seconds.", loadStateLabelNames, nil,
)

// loadUnknownSamplesDesc makes uncountable rejected input visible rather than reporting it as zero load.
var loadUnknownSamplesDesc = prometheus.NewDesc(
	"prompp_head_append_unknown_samples_total",
	"Finished append calls whose input sample count was not decoded.", nil, nil,
)

// loadSizeSamplesDesc exports decoded input and successful output sizes in samples.
var loadSizeSamplesDesc = prometheus.NewDesc(
	"prompp_head_append_size_samples", "Samples per decoded input or successful accepted append.",
	loadBoundaryLabelNames, nil,
)

// loadSizeSeriesDesc exports series entries rather than unique label sets or cache misses.
var loadSizeSeriesDesc = prometheus.NewDesc(
	"prompp_head_append_size_series", "Series entries per decoded input or successful accepted append.",
	loadBoundaryLabelNames, nil,
)

// loadLatencyDesc exports admission waits and total lifecycle durations, including returned failures.
var loadLatencyDesc = prometheus.NewDesc(
	"prompp_head_append_latency_seconds", "Append admission wait or total lifecycle duration in seconds.",
	loadBoundaryLabelNames, nil,
)
