package storage

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHeadExpectedSeriesPerShard(t *testing.T) {
	for _, tc := range []struct {
		raw      string
		shards   uint16
		expected uint32
	}{
		{"", 8, 0},
		{"0", 8, 0},
		{"1", 16, 1},
		{"16", 4, 4},
		{"17", 4, 5},
		{"020", 2, 10},
		{"20000000", 32, 625000},
		{"20000001", 32, 625001},
		{"4294967295", 1, 4294967295},
		{"4294967295", 2, 2147483648},
	} {
		got, err := expectedSeriesPerShard(tc.raw, tc.shards)
		require.NoError(t, err)
		require.Equal(t, tc.expected, got, "total=%q shards=%d", tc.raw, tc.shards)
	}
	_, err := expectedSeriesPerShard("1", 0)
	require.Error(t, err)
}

func TestHeadExpectedSeriesRejectBeforeCatalog(t *testing.T) {
	// Deliberately omit the catalog. Invalid configuration must return
	// before creating a persistent head record or its first WAL file.
	b := &Builder{}
	for _, raw := range []string{"-1", " 5", "1.5", "20M", "4294967296", "18446744073709551616"} {
		t.Setenv(expectedSeriesEnv, raw)
		h, err := b.Build(0, 2)
		require.ErrorContains(t, err, expectedSeriesEnv)
		require.Nil(t, h)
	}
}
