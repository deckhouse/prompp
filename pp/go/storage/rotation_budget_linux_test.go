//go:build linux

package storage

import (
	"context"
	"math"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/prometheus/prometheus/pp/go/storage/head/services"
)

func TestNewRotationCapacityReader(t *testing.T) {
	t.Parallel()

	t.Run("missing wal filesystem fails closed", func(t *testing.T) {
		t.Parallel()

		// Arrange
		reader := NewRotationCapacityReader(filepath.Join(t.TempDir(), "missing"), func() int { return 0 })

		// Act
		capacity, err := reader(t.Context())

		// Assert
		require.ErrorIs(t, err, services.ErrRotationBudget)
		require.ErrorIs(t, err, unix.ENOENT)
		require.Empty(t, capacity)
	})

	t.Run("missing backlog reader fails closed", func(t *testing.T) {
		t.Parallel()

		// Arrange
		reader := NewRotationCapacityReader(t.TempDir(), nil)

		// Act
		capacity, err := reader(t.Context())

		// Assert
		require.ErrorIs(t, err, services.ErrRotationBudget)
		require.Empty(t, capacity)
	})

	t.Run("canceled context is preserved", func(t *testing.T) {
		t.Parallel()

		// Arrange
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		reader := NewRotationCapacityReader(t.TempDir(), func() int { return 0 })

		// Act
		capacity, err := reader(ctx)

		// Assert
		require.ErrorIs(t, err, services.ErrRotationBudget)
		require.ErrorIs(t, err, context.Canceled)
		require.Empty(t, capacity)
	})
}

func TestWALAvailableBytes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		stats         unix.Statfs_t
		expectedBytes uint64
		expectedError error
	}{
		{
			name:          "falls back to block size and excludes reserved space",
			stats:         unix.Statfs_t{Bsize: 4, Bfree: 7, Bavail: 3},
			expectedBytes: 12,
		},
		{
			name:          "uses fragment size rather than io block size",
			stats:         unix.Statfs_t{Bsize: 8, Frsize: 2, Bfree: 7, Bavail: 3},
			expectedBytes: 6,
		},
		{
			name:  "no usable blocks",
			stats: unix.Statfs_t{Bsize: 4, Bfree: 7},
		},
		{
			name:          "zero block size",
			stats:         unix.Statfs_t{Bavail: 1},
			expectedError: services.ErrRotationBudget,
		},
		{
			name:          "byte count does not fit uint64",
			stats:         unix.Statfs_t{Bsize: 1, Frsize: 2, Bavail: math.MaxUint64/2 + 1},
			expectedError: services.ErrRotationBudget,
		},
	}

	for i := range tests {
		tt := &tests[i]
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// Arrange
			stats := &tt.stats

			// Act
			available, err := walAvailableBytes(stats)

			// Assert
			require.ErrorIs(t, err, tt.expectedError)
			require.Equal(t, tt.expectedBytes, available)
		})
	}
}
