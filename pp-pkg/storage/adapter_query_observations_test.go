package storage

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	queryobservations "github.com/prometheus/prometheus/pp-pkg/storage/observations/query"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/testutil"
	"github.com/prometheus/prometheus/promql"
)

func TestQueryProfileCountsOneExecAcrossHeads(t *testing.T) {
	// Arrange
	fixture := new(AdapterAppendSuite)
	fixture.SetT(t)
	fixture.SetupTest()
	_, err := fixture.adapter.AppendTimeSeries(fixture.ctx, fixture.batch(3), fixture.state, false)
	require.NoError(t, err)
	old := fixture.proxy.Get()
	next, err := fixture.builder.Build(1, 2)
	require.NoError(t, err)
	require.NoError(t, fixture.proxy.AddWithReplace(old, 0))
	require.NoError(t, fixture.proxy.Replace(fixture.ctx, next))
	_, err = fixture.adapter.AppendTimeSeries(fixture.ctx, fixture.batch(3), fixture.state, false)
	require.NoError(t, err)
	engine := promql.NewEngine(promql.EngineOpts{
		MaxSamples: 1000000, Timeout: time.Minute, LookbackDelta: time.Minute,
		QueryObserver: fixture.adapter.QueryObserver(),
	})
	t.Cleanup(func() { require.NoError(t, engine.Close()) })
	query, err := engine.NewInstantQuery(t.Context(), fixture.adapter, nil, "append_observation", time.Unix(1, 0))
	require.NoError(t, err)
	t.Cleanup(query.Close)

	// Act
	result := query.Exec(t.Context())

	// Assert
	require.NoError(t, result.Err)
	vector, err := result.Vector()
	require.NoError(t, err)
	require.Len(t, vector, 1)
	snapshot := fixture.adapter.queryObservations.Snapshot()
	profile := snapshot.Profile(queryobservations.Instant)
	require.Equal(t, uint64(1), profile.Started())
	require.Equal(t, uint64(1), profile.Completed())
	require.Zero(t, profile.Inflight())
	series := profile.ResultSeries()
	require.Equal(t, float64(1), testutil.Histogram(t, &series).GetSampleSum())
	families, err := fixture.registry.Gather()
	require.NoError(t, err)
	var headOperations uint64

	for _, family := range families {
		if family.GetName() == "prompp_querier_query_select_duration" {
			for _, metric := range family.Metric {
				headOperations += metric.GetHistogram().GetSampleCount()
			}
		}
	}

	require.Equal(t, uint64(2), headOperations)
}
