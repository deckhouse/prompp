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
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The kernel of the test host must support MADV_COLD (Linux 5.4 or later).

func TestProbeMadviseCold(t *testing.T) {
	// Act
	err := probeMadviseCold()

	// Assert
	require.NoError(t, err)
}

func TestStartMadviseColdEnablesTracking(t *testing.T) {
	// Arrange
	t.Cleanup(func() { madviseColdEnabled.Store(false) })

	// Act
	err := StartMadviseCold(time.Hour)

	// Assert
	require.NoError(t, err)
	require.True(t, madviseColdEnabled.Load())
}
