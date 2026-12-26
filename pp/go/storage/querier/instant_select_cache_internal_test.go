package querier

import (
	"context"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
	"github.com/prometheus/prometheus/storage"
)

// NewInstantSelectCacheForTest exposes small phase budgets to tests that exercise real storage reads.
var NewInstantSelectCacheForTest = newInstantSelectCacheWithLimits

// ReleaseChunkSeriesSetForTest destroys the recoder of a set that no querier owns.
func ReleaseChunkSeriesSetForTest(set *ChunkSeriesSet) {
	set.releaseRecoder()
}

func TestInstantSelectCacheCountsInflightEntries(t *testing.T) {
	// Arrange
	cache := newInstantSelectCacheWithLimits(1, instantSelectCacheBytes)
	first := instantSelectKey{headID: "first"}
	second := instantSelectKey{headID: "second"}
	entry, producer, err := cache.acquire(t.Context(), first)
	require.NoError(t, err)
	require.True(t, producer)
	require.NotNil(t, entry)

	// Act
	bypassed, producer, err := cache.acquire(t.Context(), second)
	load := instantSelectLoad{cache: cache, entry: entry, key: first}
	load.finish(t.Context()) // Unsuccessful reads must release their slot and key bytes.
	admitted, subsequentProducer, subsequentErr := cache.acquire(t.Context(), second)

	// Assert
	require.NoError(t, err)
	require.False(t, producer)
	require.Nil(t, bypassed)
	require.NoError(t, subsequentErr)
	require.True(t, subsequentProducer)
	require.NotNil(t, admitted)
}

func TestInstantSelectCacheCancelsWhileScanningRows(t *testing.T) {
	// Arrange
	// The rows already own their (empty) labels, so the scan needs no snapshot.
	rows := 3 * (instantSelectCancelMask + 1)
	shard := &InstantSeriesSet{instantSeries: make([]InstantSeries, rows), preparedUntil: rows}

	t.Run("measure rows", func(t *testing.T) {
		// Arrange
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		scanCtx := &cancelOnSecondPoll{Context: ctx, cancel: cancel}
		var load instantSelectLoad

		// Act
		_, _, ok := load.measureRows(scanCtx, []storage.SeriesSet{shard, shard}, math.MaxInt)

		// Assert
		require.False(t, ok)
		require.False(t, load.rejected, "cancellation must not be treated as a budget rejection")
	})

	t.Run("append rows", func(t *testing.T) {
		// Arrange
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		scanCtx := &cancelOnSecondPoll{Context: ctx, cancel: cancel}
		load := instantSelectLoad{cache: newInstantSelectCacheWithLimits(1, instantSelectCacheBytes)}

		// Act
		_, ok := load.appendShardRows(scanCtx, shard, nil)

		// Assert
		require.False(t, ok)
		require.False(t, load.rejected, "cancellation must not be treated as a budget rejection")
	})
}

func TestInstantSelectCacheRejectionKeepsPreparedLabels(t *testing.T) {
	// Arrange
	const rowCount = 200
	const admittedRows = 100
	lss := cppbridge.NewQueryableLssStorage()
	slots := make([]InstantSeries, rowCount)
	for i := range slots {
		labelSet := model.NewLabelSetBuilder().Set("row", strconv.Itoa(i)).Build()
		slots[i].SeriesID = lss.FindOrEmplace(labelSet).LabelSetID
		slots[i].Timestamp = 1
	}
	set := NewInstantSeriesSet(slots, lss.CreateLabelSetSnapshot(), 0)
	rowBytes := instantSelectOwnedLabelBytes(labels.FromStrings("row", strconv.Itoa(admittedRows)))
	load := instantSelectLoad{cache: newInstantSelectCacheWithLimits(1, admittedRows*rowBytes)}

	// Act
	_, ok := load.appendShardRows(t.Context(), set, nil)
	prepared := set.preparedUntil
	values := make([]string, 0, rowCount)
	for set.Next() {
		values = append(values, set.At().Labels().Get("row"))
	}

	// Assert
	require.False(t, ok)
	require.True(t, load.rejected)
	require.Greater(t, prepared, labelBatchRows, "the rejection must come after the first label batch")
	require.Less(t, prepared, rowCount)
	require.NoError(t, set.Err())
	require.Len(t, values, rowCount)
	for i, value := range values {
		require.Equal(t, strconv.Itoa(i), value)
	}
}

func TestInstantSelectMatcherKey(t *testing.T) {
	// Arrange
	name := "cache_matcher"
	value := strings.Repeat("x", 128)
	first := labels.MustNewMatcher(labels.MatchEqual, name, value)
	second := labels.MustNewMatcher(labels.MatchNotEqual, name, value)
	matcher := func(name, value string) *labels.Matcher {
		return labels.MustNewMatcher(labels.MatchEqual, name, value)
	}

	// Act
	forward, ok := instantSelectMatcherKey([]*labels.Matcher{first, second}, instantSelectCacheBytes)
	reverse, reverseOK := instantSelectMatcherKey([]*labels.Matcher{second, first}, len(forward))
	_, fits := instantSelectMatcherKey([]*labels.Matcher{first, second}, len(forward)-1)
	left, leftOK := instantSelectMatcherKey([]*labels.Matcher{matcher("a", "b\x00c")}, instantSelectCacheBytes)
	right, rightOK := instantSelectMatcherKey([]*labels.Matcher{matcher("a\x00b", "c")}, instantSelectCacheBytes)
	equal, equalOK := instantSelectMatcherKey([]*labels.Matcher{first}, instantSelectCacheBytes)
	notEqual, notEqualOK := instantSelectMatcherKey([]*labels.Matcher{second}, instantSelectCacheBytes)

	// Assert
	require.True(t, ok && reverseOK && leftOK && rightOK && equalOK && notEqualOK)
	require.False(t, fits)
	require.Equal(t, forward, reverse)
	require.NotEqual(t, left, right)
	require.NotEqual(t, equal, notEqual)
}

// cancelOnSecondPoll simulates cancellation during a synchronous scan without scheduler timing.
type cancelOnSecondPoll struct {
	context.Context
	cancel context.CancelFunc
	polls  int
}

// Err reports cancellation after the scan has started polling.
func (c *cancelOnSecondPoll) Err() error {
	c.polls++
	if c.polls == 2 {
		c.cancel()
	}

	return c.Context.Err()
}
