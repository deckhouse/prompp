package block

import (
	"bufio"
	"os"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFileWriterClose(t *testing.T) {
	t.Parallel()
	data := []byte("index")

	t.Run("flush error", func(t *testing.T) {
		// Arrange
		writer := newFileWriterOnFullDevice(t)
		_, err := writer.Write(data)
		require.NoError(t, err)

		// Act
		err = writer.Close()

		// Assert
		require.ErrorIs(t, err, syscall.ENOSPC)
		_, err = writer.file.Stat()
		require.ErrorIs(t, err, os.ErrClosed)
	})

	t.Run("sync error", func(t *testing.T) {
		// Arrange
		reader, file, err := os.Pipe()
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = reader.Close()
			_ = file.Close()
		})
		writer := FileWriter{file: file}

		// Act
		err = writer.Close()

		// Assert
		require.ErrorIs(t, err, syscall.EINVAL)
		_, err = file.Stat()
		require.ErrorIs(t, err, os.ErrClosed)
	})

	t.Run("flush and close errors", func(t *testing.T) {
		// Arrange
		writer := newFileWriterOnFullDevice(t)
		_, err := writer.Write(data)
		require.NoError(t, err)
		// The buffer retains ENOSPC after the file is closed.
		require.ErrorIs(t, writer.writeBuffer.Flush(), syscall.ENOSPC)
		require.NoError(t, writer.file.Close())

		// Act
		err = writer.Close()

		// Assert
		require.ErrorIs(t, err, syscall.ENOSPC)
		require.ErrorIs(t, err, os.ErrClosed)
	})
}

func newFileWriterOnFullDevice(t *testing.T) FileWriter {
	t.Helper()
	file, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = file.Close() })

	return FileWriter{file: file, writeBuffer: bufio.NewWriter(file)}
}
