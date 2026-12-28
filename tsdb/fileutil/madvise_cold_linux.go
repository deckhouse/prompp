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

//go:build linux

package fileutil

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// madviseCold is a variable for tests.
var madviseCold = func(b []byte) error {
	return unix.Madvise(b, unix.MADV_COLD)
}

// probeMadviseCold checks on a private anonymous page that the kernel supports MADV_COLD
// (Linux 5.4 or later).
func probeMadviseCold() error {
	b, err := unix.Mmap(-1, 0, unix.Getpagesize(), unix.PROT_READ, unix.MAP_PRIVATE|unix.MAP_ANON)
	if err != nil {
		return fmt.Errorf("mmap: %w", err)
	}
	defer func() { _ = unix.Munmap(b) }()

	if err = unix.Madvise(b, unix.MADV_COLD); err != nil {
		return fmt.Errorf("madvise(MADV_COLD): %w", err)
	}

	return nil
}
