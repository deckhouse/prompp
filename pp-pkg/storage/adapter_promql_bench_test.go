package storage

import (
	"strconv"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	ppstorage "github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/head/container"
	"github.com/prometheus/prometheus/pp/go/storage/head/head"
	"github.com/prometheus/prometheus/pp/go/storage/head/keeper"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard/wal"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/pp/go/storage/storagetest"
	"github.com/prometheus/prometheus/promql"
)

const (
	// engineBenchMetric identifies the series matched by every engine workload.
	engineBenchMetric = "engine_bench_metric"
	// engineBenchScrapeInterval is the distance between consecutive fixture samples.
	engineBenchScrapeInterval = 15 * time.Second
	// engineBenchFirstTimestamp is the first sample time, in Unix milliseconds.
	engineBenchFirstTimestamp = int64(3_600_000)
	// engineBenchSeries is the total number of series across the benchmark head.
	engineBenchSeries = 1024
	// engineBenchJobs divides the series into groups for cross-series aggregation.
	engineBenchJobs = 16
	// engineBenchSparseStride selects the series that exist at the first timestamp.
	engineBenchSparseStride = 127
)

// BenchmarkHeadPromQLEngine measures query construction, evaluation and cleanup through [Adapter].
func BenchmarkHeadPromQLEngine(b *testing.B) {
	const (
		firstStep = 8
		lastStep  = 112
		stride    = 8
		steps     = (lastStep-firstStep)/stride + 1
		seriesSum = engineBenchSeries * (engineBenchSeries - 1) / 2
		rangeSum  = steps * (seriesSum + engineBenchSeries*(firstStep+lastStep)/2)
		sparse    = (engineBenchSeries-1)/engineBenchSparseStride + 1
	)

	previousInstant := querier.InstantQueryFeature
	querier.InstantQueryFeature = true
	require.NoError(b, querier.SetSelectFuncOptimize("all"))
	b.Cleanup(func() {
		querier.InstantQueryFeature = previousInstant
		querier.SetDefaultOptimizeType()
	})

	registry := prometheus.NewRegistry()
	adapter := newEngineBenchmarkAdapter(b, registry)
	engine := promql.NewEngine(promql.EngineOpts{MaxSamples: 1_000_000, Timeout: 10 * time.Second})
	b.Cleanup(func() { require.NoError(b, engine.Close()) })
	start := engineBenchmarkTime(firstStep)
	end := engineBenchmarkTime(lastStep)
	step := stride * engineBenchScrapeInterval

	for _, tc := range []struct {
		name         string
		expression   string
		optimization string
		instantAt    time.Time
		series       int
		points       int
		sum          float64
	}{
		{
			name: "instant_dense", expression: engineBenchMetric, instantAt: end,
			series: engineBenchSeries, points: 1, sum: seriesSum + engineBenchSeries*lastStep,
		},
		{
			name: "instant_sparse", expression: engineBenchMetric, instantAt: engineBenchmarkTime(0),
			series: sparse, points: 1, sum: engineBenchSparseStride * sparse * (sparse - 1) / 2,
		},
		{
			name: "range", expression: engineBenchMetric, optimization: "none",
			series: engineBenchSeries, points: steps, sum: rangeSum,
		},
		{
			name: "range_aggregation", expression: "max_over_time(" + engineBenchMetric + "[1m])", optimization: "aggregation",
			series: engineBenchSeries, points: steps, sum: rangeSum,
		},
		{
			name: "range_cross_series", expression: "sum by (job) (" + engineBenchMetric + ")", optimization: "cross_series",
			series: engineBenchJobs, points: steps, sum: rangeSum,
		},
	} {
		b.Run(tc.name, func(b *testing.B) {
			ctx := b.Context()
			instant := !tc.instantAt.IsZero()
			newQuery := func() (promql.Query, error) {
				if instant {
					return engine.NewInstantQuery(ctx, adapter, nil, tc.expression, tc.instantAt)
				}

				return engine.NewRangeQuery(ctx, adapter, nil, tc.expression, start, end, step)
			}

			queryType := "range"
			if instant {
				queryType = "instant"
			}

			before := engineBenchmarkSelectCount(b, registry, queryType)
			var pathCount float64
			if tc.optimization != "" {
				pathCount = testutil.ToFloat64(adapter.activeQuerierMetrics.OptimizationType.WithLabelValues(tc.optimization))
			}

			func() {
				probe, err := newQuery()
				require.NoError(b, err)
				defer probe.Close()

				result := probe.Exec(ctx)
				require.NoError(b, result.Err)
				require.Empty(b, result.Warnings)
				checkEngineBenchmarkResult(b, result, tc.series, tc.points, tc.sum)
			}()

			require.Equal(b, before+1, engineBenchmarkSelectCount(b, registry, queryType))
			if tc.optimization != "" {
				counter := adapter.activeQuerierMetrics.OptimizationType.WithLabelValues(tc.optimization)
				require.Equal(b, pathCount+1, testutil.ToFloat64(counter))
			}

			b.ReportAllocs()
			for b.Loop() {
				q, err := newQuery()
				if err != nil {
					b.Fatal(err)
				}

				result := q.Exec(ctx)
				q.Close()
				if result.Err != nil {
					b.Fatal(result.Err)
				}
			}
		})
	}
}

func checkEngineBenchmarkResult(b *testing.B, result *promql.Result, series, points int, wantSum float64) {
	b.Helper()

	var sum float64
	if points == 1 {
		vector, err := result.Vector()
		require.NoError(b, err)
		require.Len(b, vector, series)
		for _, sample := range vector {
			sum += sample.F
		}
	} else {
		matrix, err := result.Matrix()
		require.NoError(b, err)
		require.Len(b, matrix, series)
		for _, row := range matrix {
			require.Len(b, row.Floats, points)
			for _, sample := range row.Floats {
				sum += sample.F
			}
		}
	}

	require.Equal(b, wantSum, sum)
}

func engineBenchmarkSelectCount(b *testing.B, registry *prometheus.Registry, queryType string) uint64 {
	b.Helper()

	families, err := registry.Gather()
	require.NoError(b, err)
	for _, family := range families {
		if family.GetName() != "prompp_querier_query_select_duration" {
			continue
		}

		var count uint64
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() == "query_type" && label.GetValue() == queryType {
					count += metric.GetHistogram().GetSampleCount()
				}
			}
		}

		return count
	}

	b.Fatal("head select duration histogram not registered")
	return 0
}

func engineBenchmarkTime(sample int) time.Time {
	return time.UnixMilli(engineBenchFirstTimestamp + int64(sample)*engineBenchScrapeInterval.Milliseconds())
}

func newEngineBenchmarkAdapter(b *testing.B, registry *prometheus.Registry) *Adapter {
	b.Helper()

	const shardCount, samplesPerSeries = 2, 120
	shards := make([]*shard.Shard, shardCount)
	for shardID := range shards {
		lss := shard.NewLSS()
		ds := shard.NewDataStorage(false, false)
		series := make([]storagetest.TimeSeries, 0, engineBenchSeries/shardCount)
		for i := shardID; i < engineBenchSeries; i += shardCount {
			first := 1
			if i%engineBenchSparseStride == 0 {
				first = 0
			}

			samples := make([]cppbridge.Sample, samplesPerSeries-first)
			for k := range samples {
				j := k + first
				samples[k] = cppbridge.Sample{Timestamp: engineBenchmarkTime(j).UnixMilli(), Value: float64(i + j)}
			}

			series = append(series, storagetest.TimeSeries{
				Labels: labels.FromStrings(
					labels.MetricName, engineBenchMetric,
					"instance", "host-"+strconv.Itoa(i)+":9090",
					"job", "job-"+strconv.Itoa(i%engineBenchJobs),
					"namespace", "monitoring",
					"container", "prometheus",
					"cluster", "engine-bench",
					"region", "region-1",
				),
				Samples: samples,
			})
		}

		storagetest.MustAppendTimeSeriesToLSSAndDataStorage(lss, ds, series...)
		shards[shardID] = shard.NewShard(lss, ds, nil, nil, wal.NewNoopWal(), uint16(shardID)) // #nosec G115 -- bounded by shardCount.
	}

	h := head.NewHead("engine-benchmark", shards, shard.NewPerGoroutineShard[wal.NoopWal], nil, 0, nil)
	proxy := ppstorage.NewProxy(
		container.NewWeighted(h, container.DefaultBackPressure),
		keeper.NewKeeper[ppstorage.Head, *ppstorage.Head](0, nil),
		func(*ppstorage.Head) error { return nil },
	)
	b.Cleanup(func() { require.NoError(b, proxy.Close()) })
	adapter := NewAdapter(clockwork.NewRealClock(), proxy, nil, &AdapterOptions{}, nil, registry)
	b.Cleanup(func() { require.NoError(b, adapter.Close()) })
	adapter.scrapeInterval.Store(engineBenchScrapeInterval.Milliseconds())

	return adapter
}
