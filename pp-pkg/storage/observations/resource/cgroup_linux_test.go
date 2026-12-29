//go:build linux

package resource

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
)

const (
	// cgroupTestQuota is a valid fractional quota for filesystem boundary tests.
	cgroupTestQuota = "75000 100000\n"
	// cgroupTestMemoryLimit is a valid finite memory limit in bytes.
	cgroupTestMemoryLimit = "800\n"
	// cgroupTestMemoryUsage is a valid memory usage below the finite limit.
	cgroupTestMemoryUsage = "100\n"
)

// CgroupReadSuite exercises the filesystem boundary and true-root missing-file policy.
type CgroupReadSuite struct {
	suite.Suite
	location cgroupLocation
	process  Process
}

func TestCgroupReadSuite(t *testing.T) {
	suite.Run(t, new(CgroupReadSuite))
}

func (s *CgroupReadSuite) SetupTest() {
	directory := s.T().TempDir()
	s.location = cgroupLocation{directory: directory, mountPoint: directory, mountRoot: "/"}
	s.process = Process{
		MemoryLimitBytes: 4096, MemoryAvailableBytes: 4096, Budget: CPUBudget{EffectiveCPUs: 4},
	}
	s.write(filepath.Join(directory, cgroupCPUQuotaFile), cgroupTestQuota)
	s.write(filepath.Join(directory, cgroupMemoryLimitFile), cgroupTestMemoryLimit)
	s.write(filepath.Join(directory, cgroupMemoryUsageFile), cgroupTestMemoryUsage)
}

func (s *CgroupReadSuite) TestRejectsFilesEscapingTheirDirectory() {
	cases := []struct {
		name string
		data string
	}{
		{cgroupCPUQuotaFile, cgroupTestQuota},
		{cgroupMemoryLimitFile, cgroupTestMemoryLimit},
		{cgroupMemoryUsageFile, cgroupTestMemoryUsage},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			s.SetupTest()
			outside := filepath.Join(s.T().TempDir(), tc.name)
			s.write(outside, tc.data)
			path := filepath.Join(s.location.directory, tc.name)
			s.Require().NoError(os.Remove(path))
			s.Require().NoError(os.Symlink(outside, path))

			// Act
			err := readCgroupResources(s.location, &s.process)

			// Assert
			s.Require().Error(err)
		})
	}
}

func (s *CgroupReadSuite) TestRootDoesNotIgnoreMalformedLimits() {
	for _, file := range []string{cgroupCPUQuotaFile, cgroupMemoryLimitFile} {
		s.Run(file, func() {
			// Arrange
			s.SetupTest()
			s.write(filepath.Join(s.location.directory, file), "invalid\n")

			// Act
			err := readCgroupResources(s.location, &s.process)

			// Assert
			s.Require().ErrorContains(err, "invalid cgroup")
		})
	}
}

func (s *CgroupReadSuite) TestRootStillRequiresUsageWhenLimitExists() {
	// Arrange
	s.Require().NoError(os.Remove(filepath.Join(s.location.directory, cgroupMemoryUsageFile)))

	// Act
	err := readCgroupResources(s.location, &s.process)

	// Assert
	s.Require().ErrorIs(err, os.ErrNotExist)
	s.ErrorContains(err, "read cgroup memory usage")
}

// write stores fixture contents with owner-only permissions.
func (s *CgroupReadSuite) write(path, data string) {
	s.T().Helper()
	s.Require().NoError(os.WriteFile(path, []byte(data), 0o600))
}
