package storage

import (
	"testing"
	"time"

	"github.com/go-kit/log"
	promtestutil "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp-pkg/storage/autosharding"
	queryobservations "github.com/prometheus/prometheus/pp-pkg/storage/observations/query"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/testutil"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	pp_storage "github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/promql"
)

func TestQueryProfileCountsOneExecAcrossHeads(t *testing.T) {
	// Arrange
	fixture := new(AdapterAppendSuite)
	fixture.SetT(t)
	fixture.SetupTest()
	_, err := fixture.adapter.AppendTimeSeries(fixture.ctx, fixture.batch(3), fixture.state, false)
	require.NoError(t, err)
	_, publish := prepareTestRotation(
		t,
		fixture.builder,
		fixture.proxy,
		fixture.proxy.Get().Generation()+1,
		2,
	)
	require.NoError(t, publish(fixture.ctx))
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

func TestDisabledAutoShardingSkipsAppendAndQueryInstrumentation(t *testing.T) {
	// Arrange
	f := new(AdapterAppendSuite)
	f.SetT(t)
	f.setup()
	cfg := autosharding.ParseConfig(map[string]string{"disable_auto_sharding_observe": "true"})
	require.NoError(t, cfg.Err)
	f.adapter.StartAutoSharding(t.Context(), &cfg, func() pp_storage.ShardingState {
		return pp_storage.ShardingState{DesiredShards: 2}
	}, log.NewNopLogger(), f.registry)
	engine := promql.NewEngine(promql.EngineOpts{
		MaxSamples: 1000000, Timeout: time.Minute, LookbackDelta: time.Minute, QueryObserver: f.adapter.QueryObserver(),
	})
	t.Cleanup(func() { require.NoError(t, engine.Close()) })
	hx, err := cppbridge.NewWALGoModelHashdex(cppbridge.DefaultWALHashdexLimits(), f.batch(3).timeSeries)
	require.NoError(t, err)

	// Act
	added, err := f.adapter.AppendHashdex(t.Context(), hx, f.state, false)
	require.NoError(t, err)
	query, err := engine.NewInstantQuery(t.Context(), f.adapter, nil, "append_observation", time.Unix(1, 0))
	require.NoError(t, err)
	defer query.Close()
	result := query.Exec(t.Context())

	// Assert
	require.NoError(t, result.Err)
	vector, err := result.Vector()
	require.NoError(t, err)
	require.Len(t, vector, 1)
	require.Equal(t, uint32(3), added.SamplesAdded)
	require.Equal(t, float64(3), promtestutil.ToFloat64(f.adapter.samplesAppended))
	count, err := promtestutil.GatherAndCount(f.registry,
		"prompp_head_append_operations_total", "prompp_query_operations_total", "prompp_observer_resources_valid",
	)
	require.NoError(t, err)
	require.Zero(t, count)
}
