package querier_test

import (
	"runtime"
	"strconv"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	ppstorage "github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/head/head"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard/wal"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/pp/go/storage/storagetest"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

const (
	// rangeReadMetric identifies all series in the range-read fixture.
	rangeReadMetric = "range_read_metric"
	// rangeReadInterval is the scrape interval in milliseconds.
	rangeReadInterval = 1000
	// rangeReadEnd is the inclusive end of the range in milliseconds.
	rangeReadEnd = 299 * rangeReadInterval
	// rangeReadSeekStride skips points between successive seeks.
	rangeReadSeekStride = 32 * rangeReadInterval
)

// rangeReadCase describes a workload and the path it must exercise.
type rangeReadCase struct {
	name       string
	path       string
	function   string
	series     int
	present    int
	points     int
	seekStride int64
	isSorted   bool
	isEarly    bool
}

// rangeReadCases separates per-point costs from shard enumeration and first-result latency.
var rangeReadCases = []rangeReadCase{
	{name: "next/plain", path: "none", series: 32, present: 32, points: 300},
	{name: "next/aggregation", path: "aggregation", function: "max_over_time", series: 32, present: 32, points: 300},
	{name: "next/cross_series", path: "cross_series", function: "sum", series: 128, present: 128, points: 300},
	{name: "seek/plain", path: "none", series: 32, present: 32, points: 300, seekStride: rangeReadSeekStride},
	{
		name: "seek/aggregation", path: "aggregation", function: "max_over_time",
		series: 32, present: 32, points: 300, seekStride: rangeReadSeekStride,
	},
	{
		name: "seek/cross_series", path: "cross_series", function: "sum",
		series: 128, present: 128, points: 300, seekStride: rangeReadSeekStride,
	},
	{name: "short/sorted", path: "none", series: 1024, present: 1024, points: 2, isSorted: true},
	{name: "short/unsorted", path: "none", series: 1024, present: 1024, points: 2},
	{name: "early/sorted", path: "none", series: 1024, present: 1024, points: 2, isSorted: true, isEarly: true},
	{name: "early/unsorted", path: "none", series: 1024, present: 1024, points: 2, isEarly: true},
	{name: "sparse/sorted", path: "none", series: 1024, present: 16, points: 2, isSorted: true},
}

func BenchmarkHeadRangeRead(b *testing.B) {
	require.NoError(b, querier.SetSelectFuncOptimize("all"))
	b.Cleanup(querier.SetDefaultOptimizeType)

	for _, tc := range rangeReadCases {
		b.Run(tc.name, func(b *testing.B) {
			selectSeries := newRangeReadSelect(b, tc)
			set, closeSet := selectSeries()
			points, _ := consumeRangeRead(set, tc)
			closeSet()
			require.Positive(b, points)

			b.ReportAllocs()
			var checksum float64
			start := rangeReadUsage(b)
			for b.Loop() {
				set, closeSet := selectSeries()
				_, sum := consumeRangeRead(set, tc)
				closeSet()
				checksum += sum
			}
			end := rangeReadUsage(b)

			runtime.KeepAlive(checksum)
			cpu := end.Utime.Nano() - start.Utime.Nano() + end.Stime.Nano() - start.Stime.Nano()
			b.ReportMetric(float64(cpu)/float64(b.N), "cpu-ns/op")
			b.ReportMetric(float64(points), "points/op")
		})
	}
}

func BenchmarkHeadRangeRetained(b *testing.B) {
	const requests = 32

	require.NoError(b, querier.SetSelectFuncOptimize("all"))
	b.Cleanup(querier.SetDefaultOptimizeType)

	for _, tc := range rangeReadCases {
		switch tc.name {
		case "next/plain", "next/aggregation", "next/cross_series", "short/sorted", "sparse/sorted":
		default:
			continue
		}

		b.Run(tc.name, func(b *testing.B) {
			selectSeries := newRangeReadSelect(b, tc)
			sets := make([]storage.SeriesSet, requests)
			closers := make([]func(), requests)
			seriesBound := tc.present
			if tc.path == "cross_series" {
				// Each shard adds one aggregate alongside the stale markers for original series.
				seriesBound += int(numberOfShards)
			}

			iterators := make([]chunkenc.Iterator, 0, requests*seriesBound)

			var before, after runtime.MemStats
			runtime.GC()
			runtime.GC()
			runtime.ReadMemStats(&before)

			for b.Loop() {
				clear(iterators)
				iterators = iterators[:0]
				for i := range sets {
					// A closed querier frees its native buffers, so only the last batch stays retained.
					if closers[i] != nil {
						closers[i]()
					}

					set, closeSet := selectSeries()
					sets[i], closers[i] = set, closeSet
					for set.Next() {
						it := set.At().Iterator(nil)
						if it.Next() != chunkenc.ValNone {
							iterators = append(iterators, it)
						}
					}
				}
			}

			runtime.GC()
			runtime.GC()
			runtime.ReadMemStats(&after)
			rss := rangeReadUsage(b).Maxrss
			runtime.KeepAlive(sets)
			runtime.KeepAlive(iterators)
			for _, closeSet := range closers {
				if closeSet != nil {
					closeSet()
				}
			}
			b.ReportMetric(float64(after.HeapAlloc)-float64(before.HeapAlloc), "retained-Go-B")
			b.ReportMetric(float64(rss)*1024, "peak-RSS-B")
		})
	}
}

func consumeRangeRead(set storage.SeriesSet, tc rangeReadCase) (int, float64) {
	var points int
	var sum float64
	var it chunkenc.Iterator

	for set.Next() {
		it = set.At().Iterator(it)
		if tc.seekStride != 0 {
			for ts := tc.seekStride; ts <= rangeReadEnd && it.Seek(ts) != chunkenc.ValNone; ts += tc.seekStride {
				_, v := it.At()
				sum += v
				points++
			}
			continue
		}

		for it.Next() != chunkenc.ValNone {
			_, v := it.At()
			sum += v
			points++
			if tc.isEarly {
				return points, sum
			}
		}
	}

	return points, sum
}

func newRangeReadHead(tb testing.TB, tc rangeReadCase) *ppstorage.Head {
	tb.Helper()

	shards := make([]*shard.Shard, numberOfShards)
	for id := range numberOfShards {
		lss := shard.NewLSS()
		ds := shard.NewDataStorage(false, false)
		series := make([]storagetest.TimeSeries, 0, tc.series/int(numberOfShards))
		for i := int(id); i < tc.series; i += int(numberOfShards) {
			var offset int64
			if i >= tc.present {
				offset = rangeReadEnd + rangeReadInterval
			}

			samples := make([]cppbridge.Sample, tc.points)
			for j := range samples {
				samples[j] = cppbridge.Sample{
					Timestamp: offset + int64(j)*rangeReadInterval,
					Value:     float64(i + j + j%7),
				}
			}
			series = append(series, storagetest.TimeSeries{
				Labels:  labels.FromStrings(labels.MetricName, rangeReadMetric, "series", strconv.Itoa(i)),
				Samples: samples,
			})
		}

		storagetest.MustAppendTimeSeriesToLSSAndDataStorage(lss, ds, series...)
		shards[id] = shard.NewShard(lss, ds, nil, nil, wal.NewNoopWal(), id)
	}

	h := head.NewHead("range-read", shards, shard.NewPerGoroutineShard[wal.NoopWal], nil, 0, nil)
	tb.Cleanup(func() { require.NoError(tb, h.Close()) })

	return h
}

// newRangeReadSelect returns a function that runs the selection on a new querier.
// The caller must call the returned close function when it no longer reads the set.
func newRangeReadSelect(b *testing.B, tc rangeReadCase) func() (storage.SeriesSet, func()) {
	b.Helper()

	ctx := b.Context()
	h := newRangeReadHead(b, tc)
	matcher := labels.MustNewMatcher(labels.MatchEqual, labels.MetricName, rangeReadMetric)
	hints := storage.SelectHints{End: rangeReadEnd, Step: rangeReadInterval, Func: tc.function}
	switch tc.path {
	case "aggregation":
		hints.Step = 4 * rangeReadInterval
		hints.Range = 2 * rangeReadInterval
	case "cross_series":
		hints.LookbackDelta = 2 * rangeReadInterval
	}

	metrics := querier.NewMetrics(prometheus.NewRegistry(), querier.QueryableAppenderSource)
	probe := querier.NewQuerier(h, querier.NewNoOpShardedDeduplicator, 0, rangeReadEnd, rangeReadInterval, 0, metrics)
	set := probe.Select(ctx, tc.isSorted, &hints, matcher)
	points, _ := consumeRangeRead(set, tc)
	require.NoError(b, set.Err())
	require.Positive(b, points)
	require.EqualValues(b, 1, testutil.ToFloat64(metrics.OptimizationType.WithLabelValues(tc.path)))
	require.NoError(b, probe.Close())

	return func() (storage.SeriesSet, func()) {
		q := querier.NewQuerier(h, querier.NewNoOpShardedDeduplicator, 0, rangeReadEnd, rangeReadInterval, 0, nil)

		return q.Select(ctx, tc.isSorted, &hints, matcher), func() { require.NoError(b, q.Close()) }
	}
}

func rangeReadUsage(b *testing.B) unix.Rusage {
	b.Helper()

	var usage unix.Rusage
	require.NoError(b, unix.Getrusage(unix.RUSAGE_SELF, &usage))

	return usage
}
