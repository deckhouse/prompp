//go:build linux

package resource

import (
	"context"
	"errors"
	"fmt"
	"runtime"

	"github.com/prometheus/procfs"
)

// bytesPerKiB converts procfs meminfo values, which retain the kernel's KiB units.
const bytesPerKiB = 1024

// ReadProcess samples process counters and resource budgets from procfs and visible cgroup v2 limits.
// Missing, malformed or unsupported inputs return an error instead of an estimated budget.
func ReadProcess(ctx context.Context) (Process, error) {
	if err := ctx.Err(); err != nil {
		return Process{}, fmt.Errorf("read process resources: %w", err)
	}

	fs, err := procfs.NewDefaultFS()
	if err != nil {
		return Process{}, fmt.Errorf("open proc filesystem: %w", err)
	}

	proc, err := fs.Self()
	if err != nil {
		return Process{}, fmt.Errorf("find process: %w", err)
	}

	return readProcessResources(fs, proc, runtime.GOMAXPROCS(0))
}

// readProcessResources samples process CPU, RSS and FDs, then derives host and visible cgroup budgets.
// CPU time is in seconds and memory in bytes; CPU capacity is bounded by gomaxprocs, affinity and quota.
//
//revive:disable-next-line:function-length // this is a complex algorithm.
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func readProcessResources(fs procfs.FS, proc procfs.Proc, gomaxprocs int) (Process, error) {
	stat, err := proc.Stat()
	if err != nil {
		return Process{}, fmt.Errorf("read process CPU and RSS: %w", err)
	}

	status, err := proc.NewStatus()
	if err != nil {
		return Process{}, fmt.Errorf("read process affinity: %w", err)
	}

	if len(status.CpusAllowedList) == 0 || gomaxprocs <= 0 || stat.RSS < 0 {
		return Process{}, errors.New("invalid process affinity, GOMAXPROCS or RSS")
	}

	limits, err := proc.Limits()
	if err != nil {
		return Process{}, fmt.Errorf("read process limits: %w", err)
	}

	if limits.OpenFiles == 0 {
		return Process{}, errors.New("missing or zero process open-file limit")
	}

	fds, err := proc.FileDescriptorsLen()
	if err != nil {
		return Process{}, fmt.Errorf("read process file descriptors: %w", err)
	}

	memory, err := fs.Meminfo()
	if err != nil {
		return Process{}, fmt.Errorf("read host memory: %w", err)
	}

	if memory.MemTotal == nil || memory.MemAvailable == nil ||
		*memory.MemTotal == 0 || *memory.MemAvailable > *memory.MemTotal {
		return Process{}, errors.New("missing or invalid host memory total or available bytes")
	}

	groups, err := proc.Cgroups()
	if err != nil {
		return Process{}, fmt.Errorf("read process cgroup membership: %w", err)
	}

	mounts, err := proc.MountInfo()
	if err != nil {
		return Process{}, fmt.Errorf("read process mounts: %w", err)
	}

	location, err := findCgroupLocation(groups, mounts)
	if err != nil {
		return Process{}, err
	}

	process := Process{
		CPUSeconds:           stat.CPUTime(),
		RSSBytes:             uint64(stat.ResidentMemory()), // #nosec G115 // no overflow
		OpenFDs:              uint64(fds),                   // #nosec G115 // no overflow
		MaxFDs:               limits.OpenFiles,
		MemoryLimitBytes:     *memory.MemTotal * bytesPerKiB,
		MemoryUsageBytes:     (*memory.MemTotal - *memory.MemAvailable) * bytesPerKiB,
		MemoryAvailableBytes: *memory.MemAvailable * bytesPerKiB,
		Budget: CPUBudget{
			GOMAXPROCS:    gomaxprocs,
			AllowedCPUs:   fmt.Sprint(status.CpusAllowedList),
			EffectiveCPUs: float64(min(gomaxprocs, len(status.CpusAllowedList))),
		},
	}

	if err := readCgroupResources(location, &process); err != nil {
		return Process{}, err
	}

	return process, nil
}
