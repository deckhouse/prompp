package appender_test

import (
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"

	appendobservations "github.com/prometheus/prometheus/pp-pkg/storage/observations/appender"
)

func TestAppendProfileMetricsExportCountsAndSeconds(t *testing.T) {
	// Arrange
	clock := clockwork.NewFakeClockAt(time.Unix(0, 0))
	load := appendobservations.NewObservations(clock)
	call := load.Begin()
	call.SetInput(3, 1)
	call.Wait()
	clock.Advance(250 * time.Millisecond)
	call.Admit("head", 1)
	clock.Advance(500 * time.Millisecond)
	call.Finish(2, 1, 0, nil)
	empty := load.Begin()
	empty.SetInput(0, 0)
	empty.Wait()
	empty.Admit("head", 1)
	empty.Finish(0, 0, 0, nil)
	unknown := load.Begin()
	unknown.Reject()
	registry := prometheus.NewPedanticRegistry()
	require.NoError(t, registry.Register(load))

	// Act
	families, err := registry.Gather()

	// Assert
	require.NoError(t, err)
	expected := map[string]struct {
		count uint64
		sum   float64
	}{
		"prompp_head_append_size_samples/input":             {2, 3},
		"prompp_head_append_size_samples/accepted":          {2, 2},
		"prompp_head_append_size_series/input":              {2, 1},
		"prompp_head_append_size_series/accepted":           {2, 1},
		"prompp_head_append_latency_seconds/admission_wait": {2, 0.25},
		"prompp_head_append_latency_seconds/total":          {3, 0.75},
	}
	var found int

	for _, family := range families {
		if family.GetType() != dto.MetricType_HISTOGRAM {
			continue
		}

		for _, metric := range family.Metric {
			require.Len(t, metric.Label, 1)
			require.Equal(t, "boundary", metric.Label[0].GetName())
			key := family.GetName() + "/" + metric.Label[0].GetValue()
			want, ok := expected[key]
			require.True(t, ok, key)
			require.Equal(t, want.count, metric.GetHistogram().GetSampleCount())
			require.InDelta(t, want.sum, metric.GetHistogram().GetSampleSum(), 1e-12)
			found++
		}
	}

	require.Equal(t, len(expected), found)
}
