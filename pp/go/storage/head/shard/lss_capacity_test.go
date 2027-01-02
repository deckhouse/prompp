package shard_test

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp/go/model"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
)

func TestHeadExpectedSeriesBothIndexes(t *testing.T) {
	// Direct constructors used by replay and transient heads must ignore
	// the live-head setting. Off and absent have the same native footprint.
	t.Setenv("PROMPP_HEAD_EXPECTED_SERIES", "50000")
	plain := shard.NewLSS()
	disabled := shard.NewLSSWithExpectedSeries(0)
	target, input := plain.AllocatedMemory()
	zeroTarget, zeroInput := disabled.AllocatedMemory()
	require.Equal(t, target, zeroTarget)
	require.Equal(t, input, zeroInput)
	const hint = 1024
	sized := shard.NewLSSWithExpectedSeries(hint)
	sizedTarget, sizedInput := sized.AllocatedMemory()
	require.Greater(t, sizedInput, input)
	require.Greater(t, sizedTarget, target)

	// A hint must not consume IDs, cap cardinality, or change deduplication
	// after crossing the original hash capacity. Check both native variants.
	for i := 0; i < 2*hint; i++ {
		ls := model.NewLabelSetBuilder().Set("row", strconv.Itoa(i)).Build()
		require.Equal(t, plain.Input().FindOrEmplace(ls).LabelSetID, sized.Input().FindOrEmplace(ls).LabelSetID)
		require.Equal(t, plain.Target().FindOrEmplace(ls).LabelSetID, sized.Target().FindOrEmplace(ls).LabelSetID)
	}
	for _, i := range []int{0, hint - 1, hint, 2*hint - 1} {
		ls := model.NewLabelSetBuilder().Set("row", strconv.Itoa(i)).Build()
		require.Equal(t, uint32(i), sized.Input().FindOrEmplace(ls).LabelSetID)
		require.Equal(t, uint32(i), sized.Target().FindOrEmplace(ls).LabelSetID)
	}
}
