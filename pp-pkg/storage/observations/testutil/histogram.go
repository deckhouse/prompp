// Package testutil provides assertions support for storage observation tests.
package testutil

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations"
)

// histogramDesc describes the unscaled histogram used by observation tests.
var histogramDesc = prometheus.NewDesc("test_histogram", "Test histogram.", nil, nil)

// Histogram exports a histogram through [observations.Histogram.Metric] in its raw units.
func Histogram(t testing.TB, histogram *observations.Histogram) *dto.Histogram {
	t.Helper()
	var metric dto.Metric
	require.NoError(t, histogram.Metric(histogramDesc, 1).Write(&metric))

	return metric.GetHistogram()
}
