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
	"sync"
	"time"
)

// madviseColdPieceSize is the length of one madvise(MADV_COLD) call. The kernel holds the
// mmap lock of the process for the whole call, so a multi-gigabyte mapping is advised in
// pieces to keep each hold short.
const madviseColdPieceSize = 64 << 20

// madviseColdEnabled is set by StartMadviseCold. Mmap files are tracked only when it is set.
// It is written one time at startup, before any mmap file is opened, so it needs no synchronization.
var madviseColdEnabled bool

var mmapFiles = struct {
	mu    sync.Mutex
	files map[*MmapFile]struct{}
}{files: make(map[*MmapFile]struct{})}

func registerMmapFile(f *MmapFile) {
	if !madviseColdEnabled {
		return
	}

	mmapFiles.mu.Lock()
	mmapFiles.files[f] = struct{}{}
	mmapFiles.mu.Unlock()
}

func unregisterMmapFile(f *MmapFile) {
	if !madviseColdEnabled {
		return
	}

	mmapFiles.mu.Lock()
	delete(mmapFiles.files, f)
	mmapFiles.mu.Unlock()
}

func openedMmapFiles() []*MmapFile {
	mmapFiles.mu.Lock()
	defer mmapFiles.mu.Unlock()

	files := make([]*MmapFile, 0, len(mmapFiles.files))
	for f := range mmapFiles.files {
		files = append(files, f)
	}

	return files
}

// StartMadviseCold starts a goroutine that calls madvise(MADV_COLD) once per interval on
// all mmap files that are opened after this call. The kernel moves the resident pages of
// the mappings to the inactive LRU list: they stay in the page cache, but they are no longer
// a part of the working set of the container. The goroutine lives as long as the process.
// It returns an error and starts nothing if the kernel does not support MADV_COLD.
// Only the first successful call starts the goroutine.
// Call it at startup, before any mmap file is opened: it is not safe for concurrent use.
func StartMadviseCold(interval time.Duration) error {
	if err := probeMadviseCold(); err != nil {
		return err
	}

	if madviseColdEnabled {
		return nil
	}
	madviseColdEnabled = true

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for range ticker.C {
			adviseColdAll()
		}
	}()

	return nil
}

// adviseColdAll makes one pass over all tracked mmap files.
func adviseColdAll() {
	for _, f := range openedMmapFiles() {
		f.adviseCold()
	}
}

func (f *MmapFile) adviseCold() {
	for off := 0; off < len(f.b); off += madviseColdPieceSize {
		if !f.adviseColdPiece(off) {
			return
		}
	}
}

// adviseColdPiece advises one piece under the lock, so Close waits for one piece at most.
// It returns false if the file is closed.
func (f *MmapFile) adviseColdPiece(off int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.closed {
		return false
	}

	// The advice is best-effort: an error on one piece (e.g. EAGAIN, or EINVAL on a locked
	// mapping) must not stop the pass, the next pass tries again.
	_ = madviseCold(f.b[off:min(off+madviseColdPieceSize, len(f.b))])

	return true
}
