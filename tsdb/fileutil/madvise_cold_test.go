// Copyright 2026 The Prometheus Authors
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package fileutil

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

type MadviseColdSuite struct {
	suite.Suite

	file    *MmapFile
	advised []int
}

func TestMadviseColdSuite(t *testing.T) {
	suite.Run(t, new(MadviseColdSuite))
}

func (s *MadviseColdSuite) SetupTest() {
	madviseColdEnabled.Store(true)
	s.advised = nil

	original := madviseCold
	madviseCold = func(b []byte) error {
		s.advised = append(s.advised, len(b))
		return original(b)
	}
	s.T().Cleanup(func() {
		madviseCold = original
		madviseColdEnabled.Store(false)
	})

	// More than one piece, and the last piece is partial.
	s.file = s.openFile(madviseColdPieceSize + 1<<12)
}

func (s *MadviseColdSuite) openFile(size int64) *MmapFile {
	path := filepath.Join(s.T().TempDir(), "file")
	f, err := os.Create(path)
	s.Require().NoError(err)
	s.Require().NoError(f.Truncate(size))
	s.Require().NoError(f.Close())

	mf, err := OpenMmapFile(path)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = mf.Close() })

	return mf
}

func (s *MadviseColdSuite) TestOpenedFileIsTracked() {
	// Act
	files := openedMmapFiles()

	// Assert
	s.Contains(files, s.file)
}

func (s *MadviseColdSuite) TestClosedFileIsNotTracked() {
	// Arrange
	s.Require().NoError(s.file.Close())

	// Act
	files := openedMmapFiles()

	// Assert
	s.NotContains(files, s.file)
}

func (s *MadviseColdSuite) TestFileIsNotTrackedIfDisabled() {
	// Arrange
	madviseColdEnabled.Store(false)

	// Act
	file := s.openFile(1 << 12)

	// Assert
	s.NotContains(mmapFiles.files, file)
}

func (s *MadviseColdSuite) TestPassAdvisesWholeFileInPieces() {
	// Act
	adviseColdAll()

	// Assert
	s.Equal([]int{madviseColdPieceSize, 1 << 12}, s.advised)
}

func (s *MadviseColdSuite) TestFileIsReadableAfterPass() {
	// Arrange
	adviseColdAll()

	// Act
	first, last := s.file.Bytes()[0], s.file.Bytes()[len(s.file.Bytes())-1]

	// Assert
	s.Zero(first)
	s.Zero(last)
}

func (s *MadviseColdSuite) TestClosedFileIsNotAdvised() {
	// Arrange
	s.Require().NoError(s.file.Close())

	// Act
	s.file.adviseCold()

	// Assert
	s.Empty(s.advised)
}

func (s *MadviseColdSuite) TestCloseWaitsForPieceInProgress() {
	// Arrange
	s.file.mu.Lock()
	closed := make(chan error, 1)
	go func() { closed <- s.file.Close() }()

	// Act
	var closedUnderLock bool
	select {
	case <-closed:
		closedUnderLock = true
	case <-time.After(50 * time.Millisecond):
	}
	s.file.mu.Unlock()

	// Assert
	s.False(closedUnderLock)
	s.NoError(<-closed)
}
