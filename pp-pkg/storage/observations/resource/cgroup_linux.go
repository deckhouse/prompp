//go:build linux

package resource

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/prometheus/procfs"
)

const (
	// cgroupControllersFile lists the controllers made available to this cgroup by its parent.
	cgroupControllersFile = "cgroup.controllers"
	// cgroupCPUController names the CPU controller in the kernel's controller lists.
	cgroupCPUController = "cpu"
	// cgroupCPUQuotaFile contains the v2 quota and period in microseconds.
	cgroupCPUQuotaFile = "cpu.max"
	// cgroupMemoryLimitFile contains the v2 hard memory limit in bytes.
	cgroupMemoryLimitFile = "memory.max"
	// cgroupMemoryUsageFile contains the v2 memory usage in bytes.
	cgroupMemoryUsageFile = "memory.current"
	// cgroupUnlimited denotes a verified absence of a cgroup limit.
	cgroupUnlimited = "max"
	// cgroupCPUQuotaFieldCount is the number of quota and period fields in cpu.max.
	cgroupCPUQuotaFieldCount = 2
	// cgroupDecimalBase is the radix used by numeric cgroup files.
	cgroupDecimalBase = 10
	// cgroupValueBitSize is the unsigned width of numeric cgroup values.
	cgroupValueBitSize = 64
)

// cgroupLocation maps process membership to a visible cgroup v2 mount.
type cgroupLocation struct {
	directory  string
	mountPoint string
	mountRoot  string
}

// findCgroupLocation resolves process membership to the widest matching visible cgroup v2 mount.
// It rejects v1 CPU/memory controllers and invalid or unmapped membership paths.
//
//revive:disable-next-line:function-length // this is a complex algorithm.
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
//revive:disable-next-line:cognitive-complexity // this is a complex algorithm.
func findCgroupLocation(groups []procfs.Cgroup, mounts []*procfs.MountInfo) (cgroupLocation, error) {
	var membership string

	for _, group := range groups {
		for _, controller := range group.Controllers {
			if controller == cgroupCPUController || controller == "memory" {
				return cgroupLocation{}, errors.New("cgroup v1 CPU and memory controllers are unsupported")
			}
		}

		if group.HierarchyID == 0 && len(group.Controllers) == 0 {
			if membership != "" {
				return cgroupLocation{}, errors.New("multiple unified cgroup memberships")
			}

			membership = group.Path
		}
	}

	if !filepath.IsAbs(membership) {
		return cgroupLocation{}, errors.New("missing or invalid unified cgroup membership")
	}

	for _, component := range strings.Split(membership, "/") {
		if component == ".." {
			return cgroupLocation{}, errors.New("cgroup membership escapes the visible hierarchy")
		}
	}

	var location cgroupLocation

	for _, mount := range mounts {
		if mount.FSType != "cgroup2" {
			continue
		}

		root := unescapeMountPath(mount.Root)
		point := unescapeMountPath(mount.MountPoint)

		if !filepath.IsAbs(root) || !filepath.IsAbs(point) {
			return cgroupLocation{}, errors.New("invalid cgroup mount path")
		}

		relative, err := filepath.Rel(root, membership)
		if err != nil || relative == ".." || strings.HasPrefix(relative, "../") {
			continue
		}

		// Prefer the widest visible mount so bind mounts do not hide ancestor limits.
		if location.directory == "" || len(root) < len(location.mountRoot) {
			location = cgroupLocation{
				directory:  filepath.Join(point, relative),
				mountPoint: filepath.Clean(point),
				mountRoot:  filepath.Clean(root),
			}
		}
	}

	if location.directory == "" {
		return cgroupLocation{}, errors.New("no visible cgroup v2 mount matches process membership")
	}

	return location, nil
}

// readCgroupCPUQuota reads a required cpu.max file as a fractional CPU count.
// Zero denotes an explicit unlimited quota; missing-file policy belongs to [readCgroupResources].
func readCgroupCPUQuota(directory *os.Root) (float64, error) {
	data, err := directory.ReadFile(cgroupCPUQuotaFile)
	if err != nil {
		return 0, fmt.Errorf("read cgroup CPU quota: %w", err)
	}

	path := filepath.Join(directory.Name(), cgroupCPUQuotaFile)
	fields := strings.Fields(string(data))
	if len(fields) != cgroupCPUQuotaFieldCount {
		return 0, fmt.Errorf("invalid cgroup CPU quota in %s", path)
	}

	period, err := strconv.ParseUint(fields[1], cgroupDecimalBase, cgroupValueBitSize)
	if err != nil || period == 0 {
		return 0, fmt.Errorf("invalid cgroup CPU period in %s", path)
	}

	if fields[0] == cgroupUnlimited {
		return 0, nil
	}

	quota, err := strconv.ParseUint(fields[0], cgroupDecimalBase, cgroupValueBitSize)
	if err != nil || quota == 0 {
		return 0, fmt.Errorf("invalid cgroup CPU quota in %s", path)
	}

	return float64(quota) / float64(period), nil
}

// checkMissingCgroupCPUQuota accepts a missing cpu.max only if the kernel did not expose the CPU controller.
func checkMissingCgroupCPUQuota(directory *os.Root, quotaErr error) error {
	data, err := directory.ReadFile(cgroupControllersFile)
	if err != nil {
		return errors.Join(quotaErr, fmt.Errorf("read cgroup controllers: %w", err))
	}

	for controller := range strings.FieldsSeq(string(data)) {
		if controller == cgroupCPUController {
			return quotaErr
		}
	}

	return nil
}

// readCgroupMemory reads required memory.max and memory.current files in bytes.
// A zero limit denotes an explicit unlimited value; missing files remain errors.
func readCgroupMemory(directory *os.Root) (limit, usage uint64, err error) {
	data, err := directory.ReadFile(cgroupMemoryLimitFile)
	if err != nil {
		return 0, 0, fmt.Errorf("read cgroup memory limit: %w", err)
	}

	path := filepath.Join(directory.Name(), cgroupMemoryLimitFile)
	value := strings.TrimSpace(string(data))
	if value != cgroupUnlimited {
		limit, err = strconv.ParseUint(value, cgroupDecimalBase, cgroupValueBitSize)
		if err != nil || limit == 0 {
			return 0, 0, fmt.Errorf("invalid cgroup memory limit in %s", path)
		}
	}

	data, err = directory.ReadFile(cgroupMemoryUsageFile)
	if err != nil {
		return 0, 0, fmt.Errorf("read cgroup memory usage: %w", err)
	}

	usage, err = strconv.ParseUint(strings.TrimSpace(string(data)), cgroupDecimalBase, cgroupValueBitSize)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid cgroup memory usage in %s: %w",
			filepath.Join(directory.Name(), cgroupMemoryUsageFile), err)
	}

	return limit, usage, nil
}

// readCgroupResources tightens budgets using directories confined to the visible cgroup mount.
// It updates [Process] budgets initialized from host memory, CPU affinity and GOMAXPROCS.
// Missing limit files are allowed at the true hierarchy root. Below a visible parent,
// a missing cpu.max is also valid when the CPU controller was not enabled for that child.
// An existing memory.max always requires memory.current.
//
//revive:disable-next-line:function-length // this is a complex algorithm.
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
//revive:disable-next-line:cognitive-complexity // this is a complex algorithm.
func readCgroupResources(location cgroupLocation, process *Process) (err error) {
	mount, err := os.OpenRoot(location.mountPoint)
	if err != nil {
		return fmt.Errorf("open cgroup mount: %w", err)
	}
	defer func() { err = errors.Join(err, mount.Close()) }()

	for directory := location.directory; ; directory = filepath.Dir(directory) {
		relative, relErr := filepath.Rel(location.mountPoint, directory)
		if relErr != nil {
			return fmt.Errorf("resolve cgroup directory: %w", relErr)
		}

		root, openErr := mount.OpenRoot(relative)
		if openErr != nil {
			return fmt.Errorf("open cgroup directory: %w", openErr)
		}

		hierarchyRoot := directory == location.mountPoint && location.mountRoot == "/"
		quota, quotaErr := readCgroupCPUQuota(root)
		if errors.Is(quotaErr, os.ErrNotExist) {
			switch {
			case hierarchyRoot:
				quotaErr = nil
			case directory != location.mountPoint:
				quotaErr = checkMissingCgroupCPUQuota(root, quotaErr)
			}
		}

		if quotaErr != nil {
			return errors.Join(quotaErr, root.Close())
		}

		limit, usage, memoryErr := readCgroupMemory(root)
		if hierarchyRoot && errors.Is(memoryErr, os.ErrNotExist) {
			if pathErr, ok := errors.AsType[*os.PathError](memoryErr); ok && pathErr.Path == cgroupMemoryLimitFile {
				memoryErr = nil
			}
		}

		if readErr := errors.Join(memoryErr, root.Close()); readErr != nil {
			return readErr
		}

		if quota > 0 && (process.Budget.QuotaCPUs == 0 || quota < process.Budget.QuotaCPUs) {
			process.Budget.QuotaCPUs = quota
		}

		if limit > 0 {
			available := limit - min(limit, usage)
			process.MemoryAvailableBytes = min(process.MemoryAvailableBytes, available)

			if limit <= process.MemoryLimitBytes {
				process.MemoryLimitBytes = limit
				process.MemoryUsageBytes = usage
			}
		}

		if directory == location.mountPoint {
			break
		}
	}

	if process.Budget.QuotaCPUs > 0 {
		process.Budget.EffectiveCPUs = min(process.Budget.EffectiveCPUs, process.Budget.QuotaCPUs)
	}

	return nil
}

// unescapeMountPath decodes mountinfo escapes for spaces, tabs, newlines and backslashes.
func unescapeMountPath(path string) string {
	return strings.NewReplacer(
		`\040`, " ",
		`\011`, "\t",
		`\012`, "\n",
		`\134`, `\`,
	).Replace(path)
}
