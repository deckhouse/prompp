//go:build linux

package storage

import (
	"context"
	"fmt"
	"math/bits"

	"golang.org/x/sys/unix"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/resource"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
)

// NewRotationCapacityReader samples process capacity, disk space on the WAL filesystem, and the persistence backlog.
// readBacklog must report a non-negative count; missing or unavailable inputs fail closed.
func NewRotationCapacityReader(walPath string, readBacklog func() int) services.RotationCapacityReader {
	return func(ctx context.Context) (services.RotationCapacity, error) {
		if err := ctx.Err(); err != nil {
			return services.RotationCapacity{}, fmt.Errorf("%w: %w", services.ErrRotationBudget, err)
		}

		if readBacklog == nil {
			return services.RotationCapacity{}, fmt.Errorf("%w: missing backlog reader", services.ErrRotationBudget)
		}

		var stats unix.Statfs_t
		if err := unix.Statfs(walPath, &stats); err != nil {
			return services.RotationCapacity{}, fmt.Errorf(
				"%w: stat wal filesystem: %w", services.ErrRotationBudget, err,
			)
		}

		walBytes, err := walAvailableBytes(&stats)
		if err != nil {
			return services.RotationCapacity{}, err
		}

		process, err := resource.ReadProcess(ctx)
		if err != nil {
			return services.RotationCapacity{}, fmt.Errorf("%w: sample process: %w", services.ErrRotationBudget, err)
		}

		backlog := readBacklog()
		if backlog < 0 {
			return services.RotationCapacity{}, fmt.Errorf(
				"%w: invalid persistence backlog", services.ErrRotationBudget,
			)
		}

		if err := ctx.Err(); err != nil {
			return services.RotationCapacity{}, fmt.Errorf("%w: %w", services.ErrRotationBudget, err)
		}

		return services.RotationCapacity{
			RSSBytes:             process.RSSBytes,
			MemoryAvailableBytes: process.MemoryAvailableBytes,
			OpenFDs:              process.OpenFDs,
			MaxFDs:               process.MaxFDs,
			WALAvailableBytes:    walBytes,
			Backlog:              backlog,
		}, nil
	}
}

// walAvailableBytes counts only space available to non-privileged writes, excluding filesystem reserves.
// The block count is in fragment-size units; older filesystems may leave the fragment size unset.
func walAvailableBytes(stats *unix.Statfs_t) (uint64, error) {
	blockSize := stats.Frsize
	if blockSize == 0 {
		blockSize = stats.Bsize
	}

	if blockSize <= 0 {
		return 0, fmt.Errorf("%w: invalid wal filesystem block size", services.ErrRotationBudget)
	}

	high, available := bits.Mul64(stats.Bavail, uint64(blockSize))
	if high != 0 {
		return 0, fmt.Errorf("%w: wal filesystem available bytes overflow", services.ErrRotationBudget)
	}

	return available, nil
}
