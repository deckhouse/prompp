package querier_test

import (
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
	ppstorage "github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/head/head"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard/wal"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/pp/go/storage/storagetest"
	"github.com/prometheus/prometheus/storage"
)

const (
	// labelBenchSeries spans several shards without making the timed sub-benchmarks expensive to set up.
	labelBenchSeries = 1024
	// labelBenchMetric matches every series in the workload.
	labelBenchMetric = "label_benchmark"
	// labelBenchValue identifies each series and is the string retained by the memory workload.
	labelBenchValue = "series"
	// labelBenchStride leaves a few series inside the narrow time window on each shard.
	labelBenchStride = 127
)

func BenchmarkSnapshotQueryIDs(b *testing.B) {
	for _, size := range []int{0, 1, labelBenchSeries} {
		b.Run(fmt.Sprintf("series=%d", size), func(b *testing.B) {
			x := newLabelBenchmarkHead(b, max(size, 1), 1)
			lss := x.Shards()[0].LSS()
			matchers := []model.LabelMatcher{{
				Name: labels.MetricName, Value: labelBenchMetric, MatcherType: model.MatcherTypeExactMatch,
			}}
			if size == 0 {
				matchers[0].Value = "absent"
			}

			read := func() int {
				selector, snapshot, err := lss.QuerySelector(0, matchers)
				if err != nil {
					b.Fatal(err)
				}
				if selector == 0 {
					return 0
				}

				result := snapshot.Query(selector, true)
				count := result.Len()
				result.Close()

				return count
			}

			require.Equal(b, size, read())
			b.ReportAllocs()

			for b.Loop() {
				read()
			}
		})
	}
}

func BenchmarkQueryLabelMaterialization(b *testing.B) {
	require.NoError(b, querier.SetSelectFuncOptimize("all"))
	b.Cleanup(querier.SetDefaultOptimizeType)

	for _, tc := range []struct {
		name     string
		size     int
		want     int
		instant  bool
		parallel bool
		chunks   bool
	}{
		{name: "range_empty", size: 0, want: 0},
		{name: "range_one", size: 1, want: 1},
		{name: "range", size: labelBenchSeries, want: labelBenchSeries},
		{name: "range_sparse", size: labelBenchSeries, want: (labelBenchSeries-1)/labelBenchStride + 1},
		{name: "range_cross_fallback", size: labelBenchSeries, want: (labelBenchSeries-1)/labelBenchStride + 1},
		{name: "range_first", size: labelBenchSeries, want: 1},
		{name: "range_parallel", size: labelBenchSeries, want: labelBenchSeries, parallel: true},
		{name: "instant", size: labelBenchSeries, want: labelBenchSeries, instant: true},
		{name: "instant_sparse", size: labelBenchSeries, want: (labelBenchSeries-1)/labelBenchStride + 1, instant: true},
		{name: "instant_parallel", size: labelBenchSeries, want: labelBenchSeries, instant: true, parallel: true},
		{name: "aggregation", size: labelBenchSeries, want: labelBenchSeries},
		{name: "stale_nan", size: labelBenchSeries, want: labelBenchSeries + int(numberOfShards)},
		{name: "chunks", size: labelBenchSeries, want: labelBenchSeries, chunks: true},
		{name: "chunks_sparse", size: labelBenchSeries, want: (labelBenchSeries-1)/labelBenchStride + 1, chunks: true},
		{name: "chunks_empty", size: labelBenchSeries, chunks: true},
		{name: "chunks_parallel", size: labelBenchSeries, want: labelBenchSeries, parallel: true, chunks: true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			if (tc.instant || tc.name == "stale_nan") && labels.LabelsStructSize != cppbridge.GoLabelsSize {
				b.Skip("instant and stale NaN require the native stringlabels layout")
			}

			h := newLabelBenchmarkHead(b, tc.size, numberOfShards)
			matcher := labels.MustNewMatcher(labels.MatchEqual, labels.MetricName, labelBenchMetric)
			hints := storage.SelectHints{Start: 0, End: 10, Step: 4, Range: 10}
			switch tc.name {
			case "range_sparse", "range_cross_fallback", "chunks_sparse":
				hints.End = 1
			case "chunks_empty":
				hints.Start, hints.End = -2, -1
			}
			if tc.name == "instant_sparse" {
				hints.End = 0
			}
			if tc.name == "aggregation" {
				hints.Func = "max_over_time"
			}
			if tc.name == "stale_nan" || tc.name == "range_cross_fallback" {
				hints.Func = "sum"
				hints.Grouping = []string{"job"}
				hints.By = true
			}
			mint := hints.Start
			if tc.instant {
				mint = hints.End
			}
			ctx := b.Context()

			// A querier owns the native buffers of its selections until Close, so each read uses its own querier.
			read := func() (count, labelBytes int, err error) {
				if tc.chunks {
					cq := querier.NewChunkQuerier(h, querier.NewNoOpShardedDeduplicator, hints.Start, hints.End, nil)
					set := cq.Select(ctx, false, &hints, matcher)
					for set.Next() {
						count++
						labelBytes += len(set.At().Labels().Get(labelBenchValue))
					}

					return count, labelBytes, errors.Join(set.Err(), cq.Close())
				}

				q := querier.NewQuerier(h, querier.NewNoOpShardedDeduplicator, mint, hints.End, 1, 0, nil)
				q.IsPossibleToOptimize = func([]*cppbridge.LSSQueryResult, *storage.SelectHints, int64, int64) bool {
					return tc.name != "range_cross_fallback"
				}
				set := q.Select(ctx, false, &hints, matcher)
				for set.Next() {
					count++
					labelBytes += len(set.At().Labels().Get(labelBenchValue))
					if tc.name == "range_first" {
						break
					}
				}

				return count, labelBytes, errors.Join(set.Err(), q.Close())
			}

			count, labelBytes, err := read()
			require.NoError(b, err)
			require.Equal(b, tc.want, count)
			if count != 0 {
				require.Positive(b, labelBytes)
			}
			b.ReportAllocs()

			if tc.parallel {
				b.RunParallel(func(pb *testing.PB) {
					for pb.Next() {
						read()
					}
				})

				return
			}

			for b.Loop() {
				read()
			}
		})
	}
}

func BenchmarkRetainedQueryLabel(b *testing.B) {
	const queries = 64
	h := newLabelBenchmarkHead(b, labelBenchSeries, numberOfShards)
	matcher := labels.MustNewMatcher(labels.MatchEqual, labels.MetricName, labelBenchMetric)
	ctx := b.Context()
	retained := make([]string, queries)
	runtime.GC()
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	for b.Loop() {
		for i := range retained {
			q := querier.NewQuerier(h, querier.NewNoOpShardedDeduplicator, 0, 10, 1, 0, nil)
			set := q.Select(ctx, false, nil, matcher)
			if !set.Next() {
				b.Fatalf("expected a series: %v", set.Err())
			}
			retained[i] = set.At().Labels().Get(labelBenchValue)
			// The retained label must outlive the native buffers of its querier.
			if err := q.Close(); err != nil {
				b.Fatal(err)
			}
		}
	}

	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(retained)
	b.ReportMetric((float64(after.HeapAlloc)-float64(before.HeapAlloc))/queries, "live-B/label")
}

func newLabelBenchmarkHead(tb testing.TB, size int, shardCount uint16) *ppstorage.Head {
	tb.Helper()
	shards := make([]*shard.Shard, shardCount)
	for id := range shardCount {
		lss := shard.NewLSS()
		ds := shard.NewDataStorage(false, false)
		series := make([]storagetest.TimeSeries, 0, size/int(shardCount)+1)
		for i := int(id); i < size; i += int(shardCount) {
			ts := int64(2)
			if i%labelBenchStride == 0 {
				ts = 0
			}
			series = append(series, storagetest.TimeSeries{
				Labels: labels.FromStrings(
					labels.MetricName, labelBenchMetric, "container", "prometheus-server",
					"instance", "example.internal:9090", "job", "label-benchmark",
					"namespace", "monitoring", "pod", "prometheus-primary-statefulset-0",
					labelBenchValue, strconv.Itoa(i),
				),
				Samples: []cppbridge.Sample{{Timestamp: ts, Value: float64(i)}, {Timestamp: 10, Value: float64(i + 1)}},
			})
		}
		storagetest.MustAppendTimeSeriesToLSSAndDataStorage(lss, ds, series...)
		shards[id] = shard.NewShard(lss, ds, nil, nil, wal.NewNoopWal(), id)
	}

	h := head.NewHead("label-benchmark", shards, shard.NewPerGoroutineShard[wal.NoopWal], nil, 0, nil)
	tb.Cleanup(func() { require.NoError(tb, h.Close()) })

	return h
}
