package storage

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp/go/storage/catalog"
)

func TestManagerRestartReclaimsOnlyUnregisteredPreparedWAL(t *testing.T) {
	dir := t.TempDir()
	unmarkedID := catalog.DefaultIDGenerator{}.Generate().String()
	unmarkedDir := filepath.Join(dir, unmarkedID)
	unmarkedWAL := GetShardWalFilename(unmarkedDir, 0)
	require.NoError(t, os.Mkdir(unmarkedDir, 0o700))
	require.NoError(t, os.WriteFile(unmarkedWAL, []byte("untracked WAL"), 0o600))
	emptyIntent := filepath.Join(dir, preparedHeadMarkerPrefix+catalog.DefaultIDGenerator{}.Generate().String())
	require.NoError(t, os.WriteFile(emptyIntent, nil, preparedHeadMarkerMode))

	var abandoned preparedHeadDir
	var activeID string
	var restartedAt time.Time
	t.Run("interrupted preparation", func(t *testing.T) {
		f := newRotationFixtureInDir(t, dir)
		restartedAt = f.clock.Now()
		activeID = f.source().ID
		prepared, err := f.manager.builder.PrepareRotation(1, rotationTestTarget)
		require.NoError(t, err)
		t.Cleanup(func() { closeInterruptedPreparation(t, prepared) })
		abandoned = prepared.dir
		require.FileExists(t, GetShardWalFilename(abandoned.path, 0))
		// A second startup cannot reclaim a candidate that still holds its preparation lock.
		require.Error(t, reclaimPreparedHeads(dir, f.catalog))
		require.FileExists(t, GetShardWalFilename(abandoned.path, 0))
	})

	manager := newShardStartupTestManager(t, clockwork.NewFakeClockAt(restartedAt), &Options{DataDir: dir})
	require.Equal(t, activeID, manager.Proxy().Get().ID())
	require.NoDirExists(t, abandoned.path)
	require.NoFileExists(t, abandoned.marker)
	require.NoFileExists(t, emptyIntent, "a crash before mkdir must not leave the preparation marker behind")
	require.FileExists(t, unmarkedWAL, "an unmarked UUID directory may still contain recoverable data")
}

func TestManagerRestartRetainsPreparedWALAfterCatalogRegistration(t *testing.T) {
	dir := t.TempDir()
	var committed preparedHeadDir
	var committedID string
	var restartedAt time.Time
	t.Run("interrupted after catalog sync", func(t *testing.T) {
		f := newRotationFixtureInDir(t, dir)
		f.clock.Advance(rotationTestMinInterval)
		restartedAt = f.clock.Now()
		prepared, err := f.manager.builder.PrepareRotation(1, rotationTestTarget)
		require.NoError(t, err)
		t.Cleanup(func() { closeInterruptedPreparation(t, prepared) })
		committed, committedID = prepared.dir, prepared.Head().ID()
		require.NoError(t, f.catalog.Register(prepared.record))
	})

	manager := newShardStartupTestManager(t, clockwork.NewFakeClockAt(restartedAt), &Options{DataDir: dir})
	require.Equal(t, committedID, manager.Proxy().Get().ID())
	require.FileExists(t, GetShardWalFilename(committed.path, 0))
	require.NoFileExists(t, committed.marker)
}

func TestPreparedHeadRegistersWithMissingMarker(t *testing.T) {
	// Arrange
	f := newRotationFixture(t)
	prepared, err := f.manager.builder.PrepareRotation(1, rotationTestTarget)
	require.NoError(t, err)
	t.Cleanup(func() {
		if prepared.isRegistered {
			require.NoError(t, prepared.Head().Close())
			return
		}
		require.NoError(t, prepared.Discard())
	})
	require.NoError(t, os.Remove(prepared.dir.marker))

	// Act
	err = prepared.Register()

	// Assert
	require.NoError(t, err)
	record, err := f.catalog.Get(prepared.Head().ID())
	require.NoError(t, err)
	require.Equal(t, catalog.StatusNew, record.Status())
	require.FileExists(t, GetShardWalFilename(prepared.dir.path, 0))
}

func TestPreparationMarkerRemovalErrorPreservesRegisteredHead(t *testing.T) {
	f := newRotationFixture(t)
	prepared, err := f.manager.builder.PrepareRotation(1, rotationTestTarget)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, prepared.Discard()) })

	// A nonempty directory at the marker path forces retirement to fail after the catalog sync.
	require.NoError(t, os.Remove(prepared.dir.marker))
	require.NoError(t, os.Mkdir(prepared.dir.marker, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(prepared.dir.marker, "keep"), nil, 0o600))
	require.Error(t, prepared.Register())

	record, err := f.catalog.Get(prepared.Head().ID())
	require.NoError(t, err)
	require.Equal(t, catalog.StatusNew, record.Status())
	require.Zero(t, record.ReferenceCount(), "the failed candidate must release its head reference")
	require.FileExists(t, GetShardWalFilename(prepared.dir.path, 0))
	require.NoError(t, reclaimPreparedHeads(f.dir, f.catalog), "retirement failure must release the preparation lock")
}

// closeInterruptedPreparation releases process-owned resources without normal discard or publication cleanup.
func closeInterruptedPreparation(t *testing.T, prepared *PreparedRotation) {
	t.Helper()
	require.NoError(t, prepared.Head().Close())
	require.NoError(t, prepared.dir.lock.Release())
}
