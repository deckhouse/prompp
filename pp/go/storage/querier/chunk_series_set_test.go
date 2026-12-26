package querier

import (
	"runtime"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunks"
)

func TestChunkSeriesSetRetainsSeriesAfterAdvancement(t *testing.T) {
	// Arrange
	lss := cppbridge.NewQueryableLssStorage()
	insert := func(name string) uint32 {
		return lss.FindOrEmplace(model.NewLabelSetBuilder().Set(labels.MetricName, name).Build()).LabelSetID
	}
	secondID := insert("second")
	beforeID := insert("before")
	middleID := insert("middle")
	firstID := insert("first")
	insert("absent")
	seriesIDs := []uint32{firstID, secondID}
	expected := [][]chunkSeriesTestSample{
		make([]chunkSeriesTestSample, 2*cppbridge.MaxPointsInChunk+3),
		make([]chunkSeriesTestSample, cppbridge.MaxPointsInChunk+5),
	}
	dataStorage := cppbridge.NewDataStorage(false, false)

	for seriesIndex, samples := range expected {
		for i := range samples {
			sample := chunkSeriesTestSample{
				timestamp: int64((seriesIndex+1)*10_000 + i),
				value:     float64((seriesIndex+1)*1_000+i) + 0.25,
			}
			samples[i] = sample
			dataStorage.Encode(seriesIDs[seriesIndex], sample.timestamp, sample.value)
		}
	}

	selector, status := lss.QuerySelector([]model.LabelMatcher{
		{Name: labels.MetricName, Value: ".+", MatcherType: model.MatcherTypeRegexpMatch},
	})
	require.Equal(t, cppbridge.LSSQueryStatusMatch, status)
	snapshot := lss.CreateLabelSetSnapshot()
	labelQuery := snapshot.Query(selector, true)
	t.Cleanup(labelQuery.Close)
	require.Equal(t, cppbridge.LSSQueryStatusMatch, labelQuery.Status())

	interval := cppbridge.TimeInterval{
		MinT: expected[0][0].timestamp,
		MaxT: expected[1][len(expected[1])-1].timestamp,
	}
	// Serialize out-of-window chunks for "before" and "middle", so the recoder skips them.
	dataStorage.Encode(beforeID, interval.MinT-1, 0)
	dataStorage.Encode(middleID, interval.MinT-1, 0)

	query := dataStorage.Query(cppbridge.DataStorageQuery{
		StartTimestampMs: interval.MinT - 1,
		EndTimestampMs:   interval.MaxT,
		LabelSetIDs:      labelQuery.IDs(),
	}, cppbridge.NoDownsampling, unsafe.Pointer(&storage.SelectHints{}))
	defer query.SerializedData.Close()

	require.Equal(t, cppbridge.DataStorageQueryStatusSuccess, query.Status)
	labelQuery.Close()
	set := NewChunkSeriesSet(snapshot, query.SerializedData, interval)
	defer set.releaseRecoder()
	runtime.GC()

	require.True(t, set.Next())
	first := set.At()
	retainedValue := first.Labels().Get(labels.MetricName)
	iterator := first.Iterator(nil)
	var retained []chunks.Meta

	for iterator.Next() {
		retained = append(retained, iterator.At())
	}

	require.NoError(t, iterator.Err())

	// Act
	advanced := set.Next()
	second := set.At()
	exhausted := !set.Next()
	runtime.GC()

	// Assert
	require.True(t, advanced)
	require.True(t, exhausted)
	require.NoError(t, set.Err())
	require.Equal(t, "first", first.Labels().Get(labels.MetricName))
	require.Equal(t, "first", retainedValue)
	require.Equal(t, "second", second.Labels().Get(labels.MetricName))
	require.Len(t, retained, 3)

	for i, meta := range retained {
		start := i * cppbridge.MaxPointsInChunk
		end := min(start+cppbridge.MaxPointsInChunk, len(expected[0]))
		samples := expected[0][start:end]
		require.Equal(t, samples[0].timestamp, meta.MinTime)
		require.Equal(t, samples[len(samples)-1].timestamp, meta.MaxTime)
		require.Equal(t, samples, readChunkSeriesTestSamples(t, meta.Chunk))
	}

	secondIterator := second.Iterator(nil)
	var secondSamples []chunkSeriesTestSample
	chunkCount := 0

	for secondIterator.Next() {
		chunkCount++
		secondSamples = append(secondSamples, readChunkSeriesTestSamples(t, secondIterator.At().Chunk)...)
	}

	require.NoError(t, secondIterator.Err())
	require.Equal(t, 2, chunkCount)
	require.Equal(t, expected[1], secondSamples)
}
