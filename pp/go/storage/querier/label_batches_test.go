package querier_test

import (
	"runtime"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

func TestLabelBatchesPreserveSeriesAfterAdvancement(t *testing.T) {
	if labels.LabelsStructSize != cppbridge.GoLabelsSize {
		t.Skip("instant queries require the native stringlabels layout")
	}

	const seriesCount = 130
	h := newLabelBenchmarkHead(t, seriesCount, numberOfShards)

	require.NoError(t, querier.SetSelectFuncOptimize("all"))
	t.Cleanup(querier.SetDefaultOptimizeType)

	matcher := labels.MustNewMatcher(labels.MatchEqual, labels.MetricName, labelBenchMetric)
	for _, tc := range []struct {
		name       string
		start      int64
		hints      *storage.SelectHints
		sampleTime int64
		valueDelta int
		stale      bool
	}{
		{name: "range", hints: &storage.SelectHints{Start: 0, End: 10, Step: 4}},
		{name: "instant", start: 10, sampleTime: 10, valueDelta: 1},
		{
			name: "stale",
			hints: &storage.SelectHints{
				Start: 0, End: 10, Step: 4, Range: 10, Func: "sum", Grouping: []string{"job"}, By: true,
			},
			stale: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := querier.NewQuerier(h, querier.NewNoOpShardedDeduplicator, tc.start, 10, 1, 0, nil)
			if tc.stale {
				q.IsPossibleToOptimize = func([]*cppbridge.LSSQueryResult, *storage.SelectHints, int64, int64) bool {
					return true
				}
			}

			set := q.Select(t.Context(), true, tc.hints, matcher)
			var first storage.Series
			var previous string
			count := 0
			for set.Next() {
				series := set.At()
				label := series.Labels().Get(labelBenchValue)
				if tc.stale && label == "" {
					continue // The cross-series aggregate has no label identifying its source row.
				}
				if count == 0 {
					first = series
				} else {
					require.Greater(t, label, previous)
				}
				id, err := strconv.Atoi(label)
				require.NoError(t, err)
				require.Less(t, id, seriesCount)
				it := series.Iterator(nil)
				require.Equal(t, chunkenc.ValFloat, it.Next())
				stamp, sample := it.At()
				expectedTime := tc.sampleTime
				if tc.hints != nil && id%labelBenchStride != 0 {
					expectedTime = 2
				}
				require.Equal(t, expectedTime, stamp)
				if tc.stale {
					require.True(t, value.IsStaleNaN(sample))
				} else {
					require.Equal(t, float64(id+tc.valueDelta), sample)
				}
				previous = label
				count++
			}
			require.NoError(t, set.Err())
			require.Equal(t, seriesCount, count)

			runtime.GC()
			require.Equal(t, "0", first.Labels().Get(labelBenchValue))
			it := first.Iterator(nil)
			require.Equal(t, chunkenc.ValFloat, it.Next())
			stamp, sample := it.At()
			require.Equal(t, tc.sampleTime, stamp)
			if tc.stale {
				require.True(t, value.IsStaleNaN(sample))
			} else {
				require.Equal(t, float64(tc.valueDelta), sample)
			}
		})
	}
}

func TestChunkLabelBatchesPreserveSamplesAfterAdvancement(t *testing.T) {
	const seriesCount = 130
	h := newLabelBenchmarkHead(t, seriesCount, numberOfShards)
	matcher := labels.MustNewMatcher(labels.MatchEqual, labels.MetricName, labelBenchMetric)
	q := querier.NewChunkQuerier(h, querier.NewNoOpShardedDeduplicator, 0, 10, nil, nil)
	set := q.Select(t.Context(), true, nil, matcher)

	require.True(t, set.Next())
	first := set.At()
	firstLabel := first.Labels().Get(labelBenchValue)
	previous := firstLabel
	count := 1
	for set.Next() {
		series := set.At()
		label := series.Labels().Get(labelBenchValue)
		require.Greater(t, label, previous)
		id, err := strconv.Atoi(label)
		require.NoError(t, err)
		require.Less(t, id, seriesCount)
		chunks := series.Iterator(nil)
		require.True(t, chunks.Next())
		samples := chunks.At().Chunk.Iterator(nil)
		require.Equal(t, chunkenc.ValFloat, samples.Next())
		_, sample := samples.At()
		require.Equal(t, float64(id), sample)
		require.NoError(t, chunks.Err())
		previous = label
		count++
	}
	require.NoError(t, set.Err())
	require.Equal(t, seriesCount, count)

	runtime.GC()
	require.Equal(t, "0", firstLabel)
	require.Equal(t, firstLabel, first.Labels().Get(labelBenchValue))
	chunks := first.Iterator(nil)
	require.True(t, chunks.Next())
	samples := chunks.At().Chunk.Iterator(nil)
	require.Equal(t, chunkenc.ValFloat, samples.Next())
	ts, sample := samples.At()
	require.Zero(t, ts)
	require.Zero(t, sample)
}
