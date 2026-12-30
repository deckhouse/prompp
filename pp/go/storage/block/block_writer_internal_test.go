package block

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNewBlockWriterCreatesNoFiles(t *testing.T) {
	// Arrange
	dataDir := t.TempDir()

	// Act
	writer := newBlockWriter(dataDir, DefaultChunkSegmentSize, nil, ChunkIterator{}, nil)

	// Assert
	entries, err := os.ReadDir(dataDir)
	require.NoError(t, err)
	require.Empty(t, entries)
	require.True(t, writer.isEmpty())
}

func TestCloseNotOpenedBlockWriter(t *testing.T) {
	// Arrange
	dataDir := t.TempDir()
	writer := newBlockWriter(dataDir, DefaultChunkSegmentSize, nil, ChunkIterator{}, nil)

	// Act
	err := writer.Close()

	// Assert
	require.NoError(t, err)
	entries, err := os.ReadDir(dataDir)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestCreateTmpDirPreservesOccupiedPath(t *testing.T) {
	t.Parallel()

	// Arrange
	dir := filepath.Join(t.TempDir(), "parent", "block"+tmpForCreationBlockDirSuffix)
	require.NoError(t, createTmpDir(dir))
	filename := filepath.Join(dir, "owned")
	content := []byte("existing block data")
	require.NoError(t, os.WriteFile(filename, content, 0o600))

	// Act
	err := createTmpDir(dir)

	// Assert
	require.ErrorIs(t, err, fs.ErrExist)
	got, err := os.ReadFile(filename)
	require.NoError(t, err)
	require.Equal(t, content, got)
}
