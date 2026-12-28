package querier_test

import (
	"runtime"
	"strconv"
	"strings"
	"testing"
	"weak"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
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
			t.Cleanup(func() { require.NoError(t, q.Close()) })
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
	q := querier.NewChunkQuerier(h, querier.NewNoOpShardedDeduplicator, 0, 10, nil)
	t.Cleanup(func() { require.NoError(t, q.Close()) })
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

func TestExhaustedLabelSetsReleaseSnapshot(t *testing.T) {
	// Arrange
	const firstMetric = "first"
	const sampleTime = 10
	const oversizedLabelBytes = 64 << 10

	lss := cppbridge.NewQueryableLssStorage()
	firstID := lss.FindOrEmplace(model.NewLabelSetBuilder().Set(labels.MetricName, firstMetric).Build()).LabelSetID
	tailID := lss.FindOrEmplace(model.NewLabelSetBuilder().
		Set(labels.MetricName, strings.Repeat("x", oversizedLabelBytes)).
		Build()).LabelSetID
	ds := cppbridge.NewDataStorage(false, false)
	ds.Encode(firstID, sampleTime, 1)
	ds.Encode(tailID, 1, 2)

	ids := []uint32{firstID, tailID}
	emptyInterval := cppbridge.TimeInterval{MinT: sampleTime + 1, MaxT: sampleTime + 2}
	empty := ds.Query(cppbridge.DataStorageQuery{
		StartTimestampMs: emptyInterval.MinT,
		EndTimestampMs:   emptyInterval.MaxT,
		LabelSetIDs:      ids,
	}, cppbridge.NoDownsampling, nil)
	require.Equal(t, cppbridge.DataStorageQueryStatusSuccess, empty.Status)
	require.NotNil(t, empty.SerializedData)
	t.Cleanup(empty.SerializedData.Close)
	require.Zero(t, empty.SerializedData.SeriesRefs().Len())

	for _, tc := range []struct {
		name   string
		newSet func(*cppbridge.LabelSetSnapshot) storage.SeriesSet
	}{
		{
			name: "empty range",
			newSet: func(snapshot *cppbridge.LabelSetSnapshot) storage.SeriesSet {
				return querier.NewSeriesSet(emptyInterval.MinT, emptyInterval.MaxT, snapshot, empty.SerializedData)
			},
		},
		{
			name: "empty aggregated range",
			newSet: func(snapshot *cppbridge.LabelSetSnapshot) storage.SeriesSet {
				return querier.NewAggrSeriesSet(snapshot, empty.SerializedData, emptyInterval.MinT, emptyInterval.MaxT)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			snapshot := lss.CreateLabelSetSnapshot()
			snapshotRef := weak.Make(snapshot)
			set := tc.newSet(snapshot)

			// Act
			advanced := set.Next()
			runtime.GC()

			// Assert
			require.False(t, advanced)
			require.NoError(t, set.Err())
			require.Nil(t, snapshotRef.Value())
			runtime.KeepAlive(set)
		})
	}

	t.Run("empty stale NaN set before iteration", func(t *testing.T) {
		// Arrange
		const missingTimestamp = -1
		snapshot := lss.CreateLabelSetSnapshot()
		snapshotRef := weak.Make(snapshot)
		series := querier.NewStaleNaNSeriesSlice(len(ids), missingTimestamp)

		// Act
		set := querier.NewStaleNaNSeriesSet(series, snapshot, missingTimestamp)
		runtime.GC()

		// Assert
		require.Nil(t, snapshotRef.Value())
		require.False(t, set.Next())
		require.NoError(t, set.Err())
		runtime.KeepAlive(set)
	})

	all := ds.Query(cppbridge.DataStorageQuery{
		StartTimestampMs: 0,
		EndTimestampMs:   sampleTime,
		LabelSetIDs:      ids,
	}, cppbridge.NoDownsampling, nil)
	require.Equal(t, cppbridge.DataStorageQueryStatusSuccess, all.Status)
	t.Cleanup(all.SerializedData.Close)
	require.Equal(t, len(ids), all.SerializedData.SeriesRefs().Len())

	for _, tc := range []struct {
		name       string
		interval   cppbridge.TimeInterval
		wantSeries bool
	}{
		{name: "all chunks skipped", interval: emptyInterval},
		{
			name:       "chunk tail skipped before the next Next call",
			interval:   cppbridge.TimeInterval{MinT: sampleTime, MaxT: sampleTime},
			wantSeries: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			snapshot := lss.CreateLabelSetSnapshot()
			snapshotRef := weak.Make(snapshot)
			set := querier.NewChunkSeriesSet(snapshot, all.SerializedData, tc.interval)
			t.Cleanup(func() { querier.ReleaseChunkSeriesSetForTest(set) })

			// Act
			advanced := set.Next()
			runtime.GC()

			// Assert
			require.Equal(t, tc.wantSeries, advanced)
			require.Nil(t, snapshotRef.Value())
			if tc.wantSeries {
				require.Equal(t, firstMetric, set.At().Labels().Get(labels.MetricName))
				require.False(t, set.Next())
			}
			require.NoError(t, set.Err())
			runtime.KeepAlive(set)
		})
	}
}
