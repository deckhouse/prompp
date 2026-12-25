//go:build linux

package resource

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/prometheus/procfs"
	"github.com/stretchr/testify/suite"
)

const (
	// processTestPID identifies the process in the temporary proc filesystem.
	processTestPID = 42
	// processTestUnlimitedCPU is a verified unlimited v2 CPU quota.
	processTestUnlimitedCPU = "max 100000\n"
	// processTestHostMemory describes an idle host with four MiB of RAM.
	processTestHostMemory = "MemTotal: 4096 kB\nMemAvailable: 4096 kB\n"
)

// processSuite owns independent temporary proc and cgroup files for each test.
type processSuite struct {
	suite.Suite
	fs        procfs.FS
	proc      procfs.Proc
	procRoot  string
	procDir   string
	cgroupDir string
	leafDir   string
}

func TestProcess(t *testing.T) {
	suite.Run(t, new(processSuite))
}

func (s *processSuite) SetupTest() {
	root := s.T().TempDir()
	s.procRoot = filepath.Join(root, "proc")
	s.procDir = filepath.Join(s.procRoot, strconv.Itoa(processTestPID))
	s.cgroupDir = filepath.Join(root, "cgroup")
	s.leafDir = filepath.Join(s.cgroupDir, "service")
	s.Require().NoError(os.MkdirAll(filepath.Join(s.procDir, "fd"), 0o700))
	s.Require().NoError(os.MkdirAll(s.leafDir, 0o700))

	fields := make([]string, 50)

	for i := range fields {
		fields[i] = "0"
	}

	fields[0] = "R"
	fields[11] = "125"
	fields[12] = "75"
	fields[17] = "8"
	fields[20] = "1048576"
	fields[21] = "3"
	s.write(filepath.Join(s.procDir, "stat"), "42 (fixture) "+strings.Join(fields, " ")+"\n")
	s.write(filepath.Join(s.procDir, "status"), "Name:\tfixture\nCpus_allowed_list:\t1-2,4\n")
	s.write(filepath.Join(s.procDir, "limits"),
		"Limit                     Soft Limit           Hard Limit           Units\n"+
			"Max open files            1024                 4096                 files\n")
	s.write(filepath.Join(s.procDir, "fd", "0"), "")
	s.write(filepath.Join(s.procDir, "fd", "1"), "")
	s.write(filepath.Join(s.procRoot, "meminfo"), processTestHostMemory)
	s.write(filepath.Join(s.procDir, "cgroup"), "0::/tenant/service\n")
	s.writeMount("/tenant", s.cgroupDir)
	s.write(filepath.Join(s.cgroupDir, cgroupCPUQuotaFile), "200000 100000\n")
	s.write(filepath.Join(s.cgroupDir, cgroupMemoryLimitFile), "1000\n")
	s.write(filepath.Join(s.cgroupDir, cgroupMemoryUsageFile), "400\n")
	s.write(filepath.Join(s.leafDir, cgroupCPUQuotaFile), "75000 100000\n")
	s.write(filepath.Join(s.leafDir, cgroupMemoryLimitFile), "800\n")
	s.write(filepath.Join(s.leafDir, cgroupMemoryUsageFile), "100\n")

	var err error
	s.fs, err = procfs.NewFS(s.procRoot)
	s.Require().NoError(err)
	s.proc, err = s.fs.Proc(processTestPID)
	s.Require().NoError(err)
}

func (s *processSuite) TestAffinityIdentityChangesWithSameCount() {
	// Arrange
	before, err := readProcessResources(s.fs, s.proc, 4)
	s.Require().NoError(err)
	s.write(filepath.Join(s.procDir, "status"), "Cpus_allowed_list:\t5-6,8\n")

	// Act
	after, err := readProcessResources(s.fs, s.proc, 4)

	// Assert
	s.Require().NoError(err)
	s.Equal(before.Budget.EffectiveCPUs, after.Budget.EffectiveCPUs)
	s.NotEqual(before.Budget, after.Budget)
	s.Equal("[5 6 8]", after.Budget.AllowedCPUs)
}

func (s *processSuite) TestAncestorCPUQuota() {
	// Arrange
	s.write(filepath.Join(s.cgroupDir, cgroupCPUQuotaFile), "50000 100000\n")

	// Act
	process, err := readProcessResources(s.fs, s.proc, 4)

	// Assert
	s.Require().NoError(err)
	s.Equal(0.5, process.Budget.QuotaCPUs)
	s.Equal(0.5, process.Budget.EffectiveCPUs)
}

func (s *processSuite) TestAncestorMemoryPressureIncludesSiblings() {
	// Arrange
	s.write(filepath.Join(s.cgroupDir, cgroupMemoryUsageFile), "900\n")

	// Act
	process, err := readProcessResources(s.fs, s.proc, 4)

	// Assert
	s.Require().NoError(err)
	s.Equal(uint64(800), process.MemoryLimitBytes)
	s.Equal(uint64(100), process.MemoryUsageBytes)
	s.Equal(uint64(100), process.MemoryAvailableBytes)
}

func (s *processSuite) TestBindMountDoesNotBecomeHierarchyRoot() {
	// Arrange
	s.write(filepath.Join(s.cgroupDir, cgroupControllersFile), "memory pids\n")
	s.write(filepath.Join(s.leafDir, cgroupCPUQuotaFile), processTestUnlimitedCPU)
	s.Require().NoError(os.Remove(filepath.Join(s.cgroupDir, cgroupCPUQuotaFile)))

	// Act
	_, err := readProcessResources(s.fs, s.proc, 4)

	// Assert
	s.Require().ErrorContains(err, "read cgroup CPU quota")
	s.ErrorIs(err, os.ErrNotExist)
}

func (s *processSuite) TestCPUQuotaMalformed() {
	for _, value := range []string{"", "max", "0 100000", "10000 0", "-1 100000", "NaN 100000", "1 2 3"} {
		s.Run(value, func() {
			// Arrange
			s.write(filepath.Join(s.leafDir, cgroupCPUQuotaFile), value)

			// Act
			_, err := readProcessResources(s.fs, s.proc, 4)

			// Assert
			s.Require().ErrorContains(err, "invalid cgroup CPU")
		})
	}
}

func (s *processSuite) TestCPUQuotaWithoutChildController() {
	s.Require().NoError(os.Remove(filepath.Join(s.leafDir, cgroupCPUQuotaFile)))
	s.write(filepath.Join(s.leafDir, cgroupControllersFile), "memory cpuset pids\n")

	for _, tc := range []struct {
		name        string
		parentQuota string
		quotaCPUs   float64
		effective   float64
	}{
		{name: "limited_parent", parentQuota: cgroupTestQuota, quotaCPUs: 0.75, effective: 0.75},
		{name: "unlimited_parent", parentQuota: processTestUnlimitedCPU, effective: 3},
	} {
		s.Run(tc.name, func() {
			s.write(filepath.Join(s.cgroupDir, cgroupCPUQuotaFile), tc.parentQuota)

			process, err := readProcessResources(s.fs, s.proc, 4)

			s.Require().NoError(err)
			s.Equal(tc.quotaCPUs, process.Budget.QuotaCPUs)
			s.Equal(tc.effective, process.Budget.EffectiveCPUs)
			s.Equal(uint64(800), process.MemoryLimitBytes)
		})
	}
}

func (s *processSuite) TestGOMAXPROCSBoundsUnlimitedQuota() {
	// Arrange
	s.write(filepath.Join(s.cgroupDir, cgroupCPUQuotaFile), processTestUnlimitedCPU)
	s.write(filepath.Join(s.leafDir, cgroupCPUQuotaFile), processTestUnlimitedCPU)

	// Act
	process, err := readProcessResources(s.fs, s.proc, 2)

	// Assert
	s.Require().NoError(err)
	s.Equal(2.0, process.Budget.EffectiveCPUs)
	s.Zero(process.Budget.QuotaCPUs)
}

func (s *processSuite) TestHostMemoryPressure() {
	// Arrange
	s.write(filepath.Join(s.procRoot, "meminfo"), "MemTotal: 4096 kB\nMemAvailable: 0 kB\n")

	// Act
	process, err := readProcessResources(s.fs, s.proc, 4)

	// Assert
	s.Require().NoError(err)
	s.Equal(uint64(800), process.MemoryLimitBytes)
	s.Equal(uint64(100), process.MemoryUsageBytes)
	s.Zero(process.MemoryAvailableBytes)
}

func (s *processSuite) TestLeafMemoryPressure() {
	// Arrange
	s.write(filepath.Join(s.leafDir, cgroupMemoryUsageFile), "720\n")

	// Act
	process, err := readProcessResources(s.fs, s.proc, 4)

	// Assert
	s.Require().NoError(err)
	s.Equal(uint64(800), process.MemoryLimitBytes)
	s.Equal(uint64(720), process.MemoryUsageBytes)
	s.Equal(uint64(80), process.MemoryAvailableBytes)
}

func (s *processSuite) TestMemoryLimitMalformed() {
	for _, value := range []string{"", "0", "-1", "100 extra", "18446744073709551616"} {
		s.Run(value, func() {
			// Arrange
			s.write(filepath.Join(s.leafDir, cgroupMemoryLimitFile), value)

			// Act
			_, err := readProcessResources(s.fs, s.proc, 4)

			// Assert
			s.Require().ErrorContains(err, "invalid cgroup memory limit")
		})
	}
}

func (s *processSuite) TestMemoryUsageMalformed() {
	// Arrange
	s.write(filepath.Join(s.leafDir, cgroupMemoryUsageFile), "unknown\n")

	// Act
	_, err := readProcessResources(s.fs, s.proc, 4)

	// Assert
	s.Require().ErrorContains(err, "invalid cgroup memory usage")
}

func (s *processSuite) TestMissingAffinity() {
	// Arrange
	s.write(filepath.Join(s.procDir, "status"), "Name:\tfixture\n")

	// Act
	_, err := readProcessResources(s.fs, s.proc, 4)

	// Assert
	s.Require().ErrorContains(err, "invalid process affinity")
}

func (s *processSuite) TestMissingCPUQuota() {
	s.Require().NoError(os.Remove(filepath.Join(s.leafDir, cgroupCPUQuotaFile)))

	s.Run("unknown_controller_state", func() {
		_, err := readProcessResources(s.fs, s.proc, 4)

		s.Require().ErrorContains(err, "read cgroup controllers")
		s.ErrorIs(err, os.ErrNotExist)
	})

	s.Run("enabled_controller", func() {
		s.write(filepath.Join(s.leafDir, cgroupControllersFile), "memory cpu pids\n")

		_, err := readProcessResources(s.fs, s.proc, 4)

		s.Require().ErrorContains(err, "read cgroup CPU quota")
		s.ErrorIs(err, os.ErrNotExist)
	})
}

func (s *processSuite) TestMissingHostMemoryAvailable() {
	// Arrange
	s.write(filepath.Join(s.procRoot, "meminfo"), "MemTotal: 4096 kB\n")

	// Act
	_, err := readProcessResources(s.fs, s.proc, 4)

	// Assert
	s.Require().ErrorContains(err, "missing or invalid host memory")
}

func (s *processSuite) TestMissingMemoryLimit() {
	// Arrange
	s.Require().NoError(os.Remove(filepath.Join(s.leafDir, cgroupMemoryLimitFile)))

	// Act
	_, err := readProcessResources(s.fs, s.proc, 4)

	// Assert
	s.Require().ErrorContains(err, "read cgroup memory limit")
	s.ErrorIs(err, os.ErrNotExist)
}

func (s *processSuite) TestMissingMemoryUsage() {
	// Arrange
	s.Require().NoError(os.Remove(filepath.Join(s.leafDir, cgroupMemoryUsageFile)))

	// Act
	_, err := readProcessResources(s.fs, s.proc, 4)

	// Assert
	s.Require().ErrorContains(err, "read cgroup memory usage")
	s.ErrorIs(err, os.ErrNotExist)
}

func (s *processSuite) TestMountPathEscapes() {
	// Arrange
	point := filepath.Join(s.T().TempDir(), "cgroup space")
	s.Require().NoError(os.Rename(s.cgroupDir, point))
	s.writeMount("/tenant", strings.ReplaceAll(point, " ", `\040`))

	// Act
	process, err := readProcessResources(s.fs, s.proc, 4)

	// Assert
	s.Require().NoError(err)
	s.Equal(0.75, process.Budget.QuotaCPUs)
}

func (s *processSuite) TestProcessCounters() {
	// Arrange
	gomaxprocs := 4

	// Act
	process, err := readProcessResources(s.fs, s.proc, gomaxprocs)

	// Assert
	s.Require().NoError(err)
	s.Equal(2.0, process.CPUSeconds)
	s.Equal(uint64(3*os.Getpagesize()), process.RSSBytes)
	s.Equal(uint64(2), process.OpenFDs)
	s.Equal(uint64(1024), process.MaxFDs)
	s.Equal(CPUBudget{
		GOMAXPROCS:    gomaxprocs,
		AllowedCPUs:   "[1 2 4]",
		QuotaCPUs:     0.75,
		EffectiveCPUs: 0.75,
	}, process.Budget)
}

func (s *processSuite) TestRootHierarchyWithoutLimitFiles() {
	// Arrange
	s.write(filepath.Join(s.procDir, "cgroup"), "0::/service\n")
	s.writeMount("/", s.cgroupDir)
	s.Require().NoError(os.Remove(filepath.Join(s.cgroupDir, cgroupCPUQuotaFile)))
	s.Require().NoError(os.Remove(filepath.Join(s.cgroupDir, cgroupMemoryLimitFile)))
	s.Require().NoError(os.Remove(filepath.Join(s.cgroupDir, cgroupMemoryUsageFile)))
	s.write(filepath.Join(s.leafDir, cgroupCPUQuotaFile), processTestUnlimitedCPU)
	s.write(filepath.Join(s.leafDir, cgroupMemoryLimitFile), "max\n")

	// Act
	process, err := readProcessResources(s.fs, s.proc, 4)

	// Assert
	s.Require().NoError(err)
	s.Zero(process.Budget.QuotaCPUs)
	s.Equal(3.0, process.Budget.EffectiveCPUs)
	s.Equal(uint64(4096*1024), process.MemoryLimitBytes)
	s.Zero(process.MemoryUsageBytes)
}

func (s *processSuite) TestUnsupportedV1Controller() {
	// Arrange
	s.write(filepath.Join(s.procDir, "cgroup"), "0::/tenant/service\n2:cpu:/legacy\n")

	// Act
	_, err := readProcessResources(s.fs, s.proc, 4)

	// Assert
	s.Require().ErrorContains(err, "cgroup v1 CPU and memory controllers are unsupported")
}

func (s *processSuite) TestWidestMountIncludesAncestors() {
	// Arrange
	s.write(filepath.Join(s.procDir, "cgroup"), "0::/tenant/service\n")
	mounts := []*procfs.MountInfo{
		{FSType: "cgroup2", Root: "/tenant/service", MountPoint: s.leafDir},
		{FSType: "cgroup2", Root: "/tenant", MountPoint: s.cgroupDir},
	}
	groups, err := s.proc.Cgroups()
	s.Require().NoError(err)

	// Act
	location, err := findCgroupLocation(groups, mounts)

	// Assert
	s.Require().NoError(err)
	s.Equal(s.cgroupDir, location.mountPoint)
	s.Equal(s.leafDir, location.directory)
}

func (s *processSuite) TestWrongMountRoot() {
	// Arrange
	s.writeMount("/tenants", s.cgroupDir)

	// Act
	_, err := readProcessResources(s.fs, s.proc, 4)

	// Assert
	s.Require().ErrorContains(err, "no visible cgroup v2 mount")
}

func (s *processSuite) write(path, contents string) {
	s.T().Helper()
	s.Require().NoError(os.WriteFile(path, []byte(contents), 0o600))
}

func (s *processSuite) writeMount(root, point string) {
	s.T().Helper()
	s.write(filepath.Join(s.procDir, "mountinfo"),
		fmt.Sprintf("31 20 0:27 %s %s rw - cgroup2 cgroup rw\n", root, point))
}
