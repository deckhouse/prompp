package observations

import "github.com/prometheus/client_golang/prometheus"

// loadStateLabelNames lists the variable labels shared by append state metrics.
// Its contents must not be modified after initialization.
var loadStateLabelNames = []string{"state"}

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
