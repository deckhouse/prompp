package observations_test

import (
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp/go/storage/appender/observations"
)

// BenchmarkObservationsCollect measures direct metric collection and channel draining.
func BenchmarkObservationsCollect(b *testing.B) {
	load := observations.NewObservations(clockwork.NewRealClock())
	waiting := load.Begin()
	waiting.SetSamples(7)
	waiting.Wait()
	inflight := load.Begin()
	inflight.SetSamples(5)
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
	clock := clockwork.NewFakeClockAt(time.Unix(0, 0))
	load := observations.NewObservations(clock)
	registry := prometheus.NewRegistry()
	require.NoError(t, registry.Register(load))
	finished := load.Begin()
	finished.SetSamples(3)
	finished.Wait()
	finished.Admit("head", 1)
	finished.Finish(2, nil)
	waiting := load.Begin()
	waiting.SetSamples(7)
	waiting.Wait()
	inflight := load.Begin()
	inflight.SetSamples(5)
	inflight.Wait()
	inflight.Admit("head", 1)
	clock.Advance(2 * time.Second)

	families, err := registry.Gather()
	require.NoError(t, err)
	values := make(map[string]float64)

	for _, family := range families {
		for _, metric := range family.Metric {
			name := family.GetName()

			for _, label := range metric.Label {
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
		"prompp_head_append_operations_total/offered": 3, "prompp_head_append_samples_total/offered": 15,
		"prompp_head_append_operations_total/admitted": 2, "prompp_head_append_samples_total/admitted": 8,
		"prompp_head_append_operations_total/completed": 1, "prompp_head_append_samples_total/completed": 3,
		"prompp_head_append_operations_total/canceled": 0, "prompp_head_append_samples_total/canceled": 0,
		"prompp_head_append_operations_total/rejected": 0, "prompp_head_append_samples_total/rejected": 0,
		"prompp_head_append_operations_total/failed": 0, "prompp_head_append_samples_total/failed": 0,
		"prompp_head_append_outstanding/preparing": 0, "prompp_head_append_outstanding/waiting": 1,
		"prompp_head_append_outstanding/inflight": 1, "prompp_head_append_outstanding_samples/waiting": 7,
		"prompp_head_append_outstanding_samples/inflight":       5,
		"prompp_head_append_concurrency_seconds_total/waiting":  2,
		"prompp_head_append_concurrency_seconds_total/inflight": 2,
		"prompp_head_append_unknown_samples_total":              0,
		"prompp_head_append_accepted_samples_total":             2,
	}, values)
}
