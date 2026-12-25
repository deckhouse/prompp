package querier_test

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp/go/model"
	"github.com/prometheus/prometheus/pp/go/storage/head/head"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard/wal"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
)

func TestQueryHeadStatusSeriesCounts(t *testing.T) {
	t.Parallel()

	// Arrange
	shards := make([]*shard.Shard, 2)
	for id, counts := range [2]struct{ stored, active int }{{stored: 3, active: 1}, {stored: 5, active: 2}} {
		source, target := shard.NewLSS(), shard.NewLSS()
		dataStorage := shard.NewDataStorage(false, false)

		for i := range counts.stored {
			source.Target().FindOrEmplace(model.LabelSetFromMap(map[string]string{"series": strconv.Itoa(id*10 + i)}))
		}

		source.CopyAddedSeriesTo(target)
		for i := range counts.active {
			labelSet := model.LabelSetFromMap(map[string]string{"series": strconv.Itoa(id*10 + i)})
			seriesID := target.Target().FindOrEmplace(labelSet).LabelSetID
			target.Target().FindOrEmplace(labelSet)
			dataStorage.Encode(seriesID, int64(id*100+i+1), 1)
		}

		shards[id] = shard.NewShard(target, dataStorage, nil, nil, wal.NewNoopWal(), uint16(id))
	}

	h := head.NewHead("status-series-counts", shards, shard.NewPerGoroutineShard[wal.NoopWal], nil, 0, nil)
	t.Cleanup(func() { require.NoError(t, h.Close()) })

	// Act
	counts, err := querier.QueryHeadSeriesCounts(t.Context(), h)
	require.NoError(t, err)
	detailed, err := querier.QueryHeadStatus(t.Context(), h, 10)
	require.NoError(t, err)
	payload, err := json.Marshal(detailed)
	require.NoError(t, err)

	// Assert
	require.Equal(t, uint64(3), counts.ActiveNumSeries())
	require.Equal(t, uint64(8), counts.NumSeries())

	var document map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(payload, &document))
	require.ElementsMatch(t, []string{
		"headStats",
		"seriesCountByMetricName",
		"labelValueCountByLabelName",
		"memoryInBytesByLabelName",
		"seriesCountByLabelValuePair",
	}, slices.Collect(maps.Keys(document)))

	require.JSONEq(t, `{
		"numSeries": 8,
		"numLabelPairs": 8,
		"chunkCount": 3,
		"minTime": 1,
		"maxTime": 102
	}`, string(document["headStats"]))
	require.JSONEq(t, `[{"name":"series","value":8}]`, string(document["labelValueCountByLabelName"]))
}
