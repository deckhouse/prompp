package query_test

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	queryobservations "github.com/prometheus/prometheus/pp-pkg/storage/observations/query"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/util/stats"
)

// BenchmarkObservationsCollect measures direct query metric collection and channel draining.
func BenchmarkObservationsCollect(b *testing.B) {
	clock := &queryClock{}
	load := queryobservations.NewObservations(clock)
	token := load.BeginQuery(nil)
	clock.value.Store(int64(time.Second))
	load.EndQuery(token, &promql.Result{Value: promql.Vector{{}, {}}}, &stats.QuerySamples{TotalSamples: 3})
	load.BeginQuery(nil)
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
