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
		for i := range counts.stored {
			source.Target().FindOrEmplace(model.LabelSetFromMap(map[string]string{"series": strconv.Itoa(id*10 + i)}))
		}

		source.CopyAddedSeriesTo(target)
		for i := range counts.active {
			labelSet := model.LabelSetFromMap(map[string]string{"series": strconv.Itoa(id*10 + i)})
			target.Target().FindOrEmplace(labelSet)
			target.Target().FindOrEmplace(labelSet)
		}

		shards[id] = shard.NewShard(target, shard.NewDataStorage(false, false), nil, nil, wal.NewNoopWal(), uint16(id))
	}

	h := head.NewHead("status-series-counts", shards, shard.NewPerGoroutineShard[wal.NoopWal], nil, 0, nil)
	t.Cleanup(func() { require.NoError(t, h.Close()) })

	// Act
	counts, err := querier.QueryHeadStatus(t.Context(), h, 0)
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

	var headStats map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(document["headStats"], &headStats))
	require.JSONEq(t, "8", string(headStats["numSeries"]))
	require.ElementsMatch(t, []string{
		"numSeries", "numLabelPairs", "chunkCount", "minTime", "maxTime",
	}, slices.Collect(maps.Keys(headStats)))
}
