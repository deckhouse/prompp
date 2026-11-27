package querier

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
)

// NewInstantSelectCacheForTest exposes small phase budgets to tests that exercise real storage reads.
var NewInstantSelectCacheForTest = newInstantSelectCacheWithLimits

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
