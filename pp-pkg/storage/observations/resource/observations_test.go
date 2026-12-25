package resource

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/appender"
)

// BenchmarkObservationsCollect measures repeated export including process probes, not full Adapter head sampling.
func BenchmarkObservationsCollect(b *testing.B) {
	clock := clockwork.NewRealClock()
	observer := NewObservations(clock, appender.NewObservations(clock), func(context.Context) (Head, error) {
		return Head{CreatedAt: clock.Now()}, nil
	}, ReadProcess)
	registry := prometheus.NewRegistry()
	registry.MustRegister(observer)
	families, err := registry.Gather()
	require.NoError(b, err)
	snapshot := observer.Snapshot(b.Context())
	require.NoError(b, snapshot.Err())
	var metricCount int

	for _, family := range families {
		metricCount += len(family.Metric)
	}

	metrics := make(chan prometheus.Metric, metricCount)
	b.ReportAllocs()

	for b.Loop() {
		observer.Collect(metrics)

		for range metricCount {
			<-metrics
		}
	}
}

func TestUnavailableProbeExportsValidityWithoutInventingResourceValues(t *testing.T) {
	// Arrange
	clock := clockwork.NewFakeClockAt(time.Unix(0, 0))
	observer := NewObservations(clock, appender.NewObservations(clock), func(context.Context) (Head, error) {
		return Head{}, errors.New("head unavailable")
	}, ReadProcess)
	registry := prometheus.NewPedanticRegistry()
	require.NoError(t, registry.Register(observer))

	// Act
	families, err := registry.Gather()

	// Assert
	require.NoError(t, err)
	require.Len(t, families, 1)
	require.Equal(t, "prompp_observer_resources_valid", families[0].GetName())
	require.Equal(t, float64(0), families[0].GetMetric()[0].GetGauge().GetValue())
}
