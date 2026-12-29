package appender_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"

	appendobservations "github.com/prometheus/prometheus/pp-pkg/storage/observations/appender"
)

// BenchmarkObservationsCollect measures direct metric collection and channel draining.
func BenchmarkObservationsCollect(b *testing.B) {
	load := appendobservations.NewObservations(clockwork.NewRealClock())
	waiting := load.Begin()
	waiting.SetInput(7, 7)
	waiting.Wait()
	inflight := load.Begin()
	inflight.SetInput(5, 5)
	inflight.Wait()
	inflight.Admit("head", 1)
	registry := prometheus.NewRegistry()
	registry.MustRegister(load)
	families, err := registry.Gather()
	require.NoError(b, err)

	var metricCount int

	for _, family := range families {
		metricCount += len(family.Metric)
	}

	metrics := make(chan prometheus.Metric, metricCount)
	b.ReportAllocs()

	for b.Loop() {
		load.Collect(metrics)

		for range metricCount {
			<-metrics
		}
	}
}

func TestAppendObservationsExportLiveCountersAndGauges(t *testing.T) {
	// Arrange
	clock := clockwork.NewFakeClockAt(time.Unix(0, 0))
	load := appendobservations.NewObservations(clock)
	registry := prometheus.NewRegistry()
	require.NoError(t, registry.Register(load))
	finished := load.Begin()
	finished.SetInput(3, 3)
	finished.Wait()
	finished.Admit("head", 1)
	finished.Finish(2, 2, 0, nil)
	canceled := load.Begin()
	canceled.SetInput(11, 11)
	canceled.Wait()
	canceled.Finish(0, 0, 0, context.Canceled)
	failed := load.Begin()
	failed.SetInput(13, 13)
	failed.Wait()
	failed.Admit("head", 1)
	failed.Finish(99, 99, 0, errors.New("append failed"))
	rejected := load.Begin()
	rejected.SetInput(17, 17)
	rejected.Reject()
	unknown := load.Begin()
	unknown.Reject()
	duplicate := load.Begin()
	duplicate.DropHA(23)
	preparing := load.Begin()
	preparing.SetInput(19, 19)
	waiting := load.Begin()
	waiting.SetInput(7, 7)
	waiting.Wait()
	inflight := load.Begin()
	inflight.SetInput(5, 5)
	inflight.Wait()
	inflight.Admit("head", 1)
	clock.Advance(2 * time.Second)

	// Act
	families, err := registry.Gather()

	// Assert
	require.NoError(t, err)
	values := make(map[string]float64)

	for _, family := range families {
		switch family.GetName() {
		case "prompp_head_append_size_samples", "prompp_head_append_size_series", "prompp_head_append_latency_seconds":
			require.Equal(t, dto.MetricType_HISTOGRAM, family.GetType())

			continue
		}

		metricType := dto.MetricType_COUNTER

		if family.GetName() == "prompp_head_append_outstanding" ||
			family.GetName() == "prompp_head_append_outstanding_samples" {
			metricType = dto.MetricType_GAUGE
		}

		require.Equal(t, metricType, family.GetType())

		for _, metric := range family.Metric {
			name := family.GetName()

			for _, label := range metric.Label {
				require.Equal(t, "state", label.GetName())
				name += "/" + label.GetValue()
			}

			switch family.GetType() {
			case dto.MetricType_COUNTER:
				values[name] = metric.GetCounter().GetValue()
			case dto.MetricType_GAUGE:
				values[name] = metric.GetGauge().GetValue()
			}
		}
	}

	require.Equal(t, map[string]float64{
		"prompp_head_append_operations_total/offered": 9, "prompp_head_append_samples_total/offered": 98,
		"prompp_head_append_operations_total/admitted": 3, "prompp_head_append_samples_total/admitted": 21,
		"prompp_head_append_operations_total/completed": 1, "prompp_head_append_samples_total/completed": 3,
		"prompp_head_append_operations_total/canceled": 1, "prompp_head_append_samples_total/canceled": 11,
		"prompp_head_append_operations_total/rejected": 2, "prompp_head_append_samples_total/rejected": 17,
		"prompp_head_append_operations_total/failed": 1, "prompp_head_append_samples_total/failed": 13,
		"prompp_head_append_operations_total/ha_dropped": 1, "prompp_head_append_samples_total/ha_dropped": 23,
		"prompp_head_append_outstanding/preparing": 1, "prompp_head_append_outstanding/waiting": 1,
		"prompp_head_append_outstanding/inflight": 1, "prompp_head_append_outstanding_samples/waiting": 7,
		"prompp_head_append_outstanding_samples/inflight":       5,
		"prompp_head_append_concurrency_seconds_total/waiting":  2,
		"prompp_head_append_concurrency_seconds_total/inflight": 2,
		"prompp_head_append_unknown_samples_total":              1,
		"prompp_head_append_accepted_samples_total":             2,
	}, values)
}
