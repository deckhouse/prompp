package block

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp/go/cppbridge"
)

func TestQuantStartAtTimestampLimits(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		timestamp int64
		start     int64
	}{
		{name: "before negative boundary", timestamp: -11, start: -20},
		{name: "negative boundary", timestamp: -10, start: -10},
		{name: "before zero", timestamp: -1, start: -10},
		{name: "clipped start", timestamp: math.MinInt64, start: math.MinInt64},
		{name: "first full window", timestamp: math.MinInt64 + 8, start: math.MinInt64 + 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			durationMs := int64(10)
			storage := cppbridge.NewDataStorage(false, true)
			storage.Encode(0, tc.timestamp, 1)

			// Act
			goStart := quantStartMs(tc.timestamp, durationMs)
			nativeStarts := storage.NonEmptyQuants(durationMs)

			// Assert
			require.Equal(t, tc.start, goStart)
			require.Equal(t, []int64{tc.start}, nativeStarts)
		})
	}
}
