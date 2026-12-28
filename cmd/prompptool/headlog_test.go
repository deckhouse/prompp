package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp/go/storage/catalog"
)

var (
	headLogActiveID    = uuid.MustParse("00000000-0000-0000-0000-00000000000a")
	headLogPersistedID = uuid.MustParse("00000000-0000-0000-0000-00000000000b")
	headLogDeletedID   = uuid.MustParse("00000000-0000-0000-0000-00000000000c")
	headLogNewID       = uuid.MustParse("00000000-0000-0000-0000-00000000000d")
)

// sequenceIDGenerator returns the ids in order.
type sequenceIDGenerator struct {
	ids []uuid.UUID
}

// Generate returns the next id.
func (g *sequenceIDGenerator) Generate() uuid.UUID {
	id := g.ids[0]
	g.ids = g.ids[1:]
	return id
}

// writeHeadLog writes a catalog of four heads with the catalog of the version and returns the file path:
// a rotated corrupted head, a persisted head, a deleted head and a new head.
func writeHeadLog(t *testing.T, version uint64) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), headLogFileName)

	var fl *catalog.FileLog
	var err error
	if version == catalog.LogFileVersionV2 {
		fl, err = catalog.NewFileLogV2(path)
	} else {
		fl, err = catalog.NewFileLogV3(path)
	}
	require.NoError(t, err)

	clock := clockwork.NewFakeClockAt(time.Date(2026, 1, 2, 3, 4, 5, 6e6, time.UTC))
	ids := &sequenceIDGenerator{ids: []uuid.UUID{headLogActiveID, headLogPersistedID, headLogDeletedID, headLogNewID}}
	c, err := catalog.New(clock, fl, ids, catalog.DefaultMaxLogFileSize, nil)
	require.NoError(t, err)

	steps := []func() error{
		func() error { _, err := c.Create(2); return err },
		func() error { _, err := c.Create(2); return err },
		func() error { _, err := c.Create(2); return err },
		func() error { _, err := c.SetStatus(headLogActiveID.String(), catalog.StatusRotated); return err },
		func() error { _, err := c.SetCorrupted(headLogActiveID.String()); return err },
		func() error { _, err := c.SetStatus(headLogPersistedID.String(), catalog.StatusPersisted); return err },
		func() error { return c.Delete(headLogDeletedID.String()) },
		func() error { _, err := c.Create(2); return err },
	}
	for _, step := range steps {
		require.NoError(t, step())
		clock.Advance(time.Second)
	}
	require.NoError(t, fl.Close())

	return path
}

const (
	headLogActiveLine    = "00000000-0000-0000-0000-00000000000a 2026-01-02 03:04:05.006 rotated corrupted\n"
	headLogPersistedLine = "00000000-0000-0000-0000-00000000000b 2026-01-02 03:04:06.006 persisted ok\n"
	headLogDeletedLine   = "00000000-0000-0000-0000-00000000000c 2026-01-02 03:04:07.006 new ok\n"
	headLogNewLine       = "00000000-0000-0000-0000-00000000000d 2026-01-02 03:04:12.006 new ok\n"
	headLogDefaultOutput = headLogActiveLine + headLogPersistedLine + headLogNewLine
)

func TestCmdHeadLog_Output(t *testing.T) {
	tests := []struct {
		name string
		cmd  cmdHeadLog
		want string
	}{
		{
			name: "default",
			want: headLogDefaultOutput,
		},
		{
			name: "total",
			cmd:  cmdHeadLog{total: true},
			want: headLogDefaultOutput + "Total: rotated(1/1), persisted(1), new(1)\n",
		},
		{
			name: "deleted",
			cmd:  cmdHeadLog{withDeleted: true, total: true},
			want: headLogActiveLine + headLogPersistedLine + headLogDeletedLine + headLogNewLine +
				"Total: rotated(1/1), persisted(1), new(2)\n",
		},
	}

	for _, version := range []uint64{catalog.LogFileVersionV2, catalog.LogFileVersionV3} {
		path := writeHeadLog(t, version)
		for _, tt := range tests {
			t.Run(fmt.Sprintf("%s/v%d", tt.name, version), func(t *testing.T) {
				// Arrange
				var out bytes.Buffer
				cmd := tt.cmd
				cmd.path = path

				// Act
				err := cmd.Do(&out, t.TempDir())

				// Assert
				require.NoError(t, err)
				require.Equal(t, tt.want, out.String())
			})
		}
	}
}

func TestCmdHeadLog_RawOutput(t *testing.T) {
	tests := []struct {
		name    string
		version uint64
		want    string
		notWant string
	}{
		{
			name:    "v2 snapshots",
			version: catalog.LogFileVersionV2,
			want: "Record #0:\n  id: 00000000-0000-0000-0000-00000000000a\n  numberOfShards: 2\n" +
				"  createdAt: 2026-01-02 03:04:05.006\n  updatedAt: 2026-01-02 03:04:05.006\n  deletedAt: 0\n" +
				"  corrupted: False\n  status: new\n  lastAppendedSegmentID: None\n\n",
			notWant: "numberOfSegments",
		},
		{
			name:    "v3 deltas",
			version: catalog.LogFileVersionV3,
			want: "Record #3:\n  id: 00000000-0000-0000-0000-00000000000a\n" +
				"  updatedAt: 2026-01-02 03:04:08.006\n  status: rotated\n  numberOfSegments: 0\n\n",
			notWant: "lastAppendedSegmentID",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var out bytes.Buffer
			cmd := cmdHeadLog{path: writeHeadLog(t, tt.version), raw: true}

			// Act
			err := cmd.Do(&out, t.TempDir())

			// Assert
			require.NoError(t, err)
			require.Contains(t, out.String(), tt.want)
			require.NotContains(t, out.String(), tt.notWant)
			require.Contains(t, out.String(), "\n\n"+headLogDefaultOutput)
		})
	}
}

func TestCmdHeadLog_DefaultPath(t *testing.T) {
	// Arrange
	path := writeHeadLog(t, catalog.LogFileVersionV3)
	var out bytes.Buffer
	cmd := cmdHeadLog{}

	// Act
	err := cmd.Do(&out, filepath.Dir(path))

	// Assert
	require.NoError(t, err)
	require.Equal(t, headLogDefaultOutput, out.String())
}

func TestCmdHeadLog_DamagedLastRecord(t *testing.T) {
	// Arrange
	path := writeHeadLog(t, catalog.LogFileVersionV2)
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = file.Write([]byte{catalog.RecordStructMaxSizeV2, 1, 2})
	require.NoError(t, err)
	require.NoError(t, file.Close())
	var out bytes.Buffer
	cmd := cmdHeadLog{path: path}

	// Act
	err = cmd.Do(&out, t.TempDir())

	// Assert
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.Equal(t, headLogDefaultOutput, out.String())
}

func TestCmdHeadLog_EmptyFile(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), headLogFileName)
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	var out bytes.Buffer
	cmd := cmdHeadLog{path: path, total: true}

	// Act
	err := cmd.Do(&out, t.TempDir())

	// Assert
	require.ErrorIs(t, err, catalog.ErrEmptyLogFile)
	require.Empty(t, out.String())
}

func TestCmdHeadLog_CatalogTestdata(t *testing.T) {
	const (
		newLine       = "fe52d991-fe22-41d9-9642-7e4d66d81a0c 1970-01-01 00:00:00.004 new ok\n"
		persistedLine = "ec0c2898-9c42-449c-9a58-74bea665481c 1970-01-01 00:00:00.025 persisted ok\n"
	)
	tests := []struct {
		file string
		want string
	}{
		{
			// The deprecated status is printed as it is on disk, without the migration of the catalog.
			file: "headv1.log",
			want: newLine + "2d89cb33-9daa-4aea-9855-f844add5e3e4 1970-01-01 00:00:00.034 corrupted ok\n" +
				persistedLine + "Total: new(1), corrupted(1), persisted(1)\n",
		},
		{
			file: "headv2.log",
			want: newLine + "2d89cb33-9daa-4aea-9855-f844add5e3e4 1970-01-01 00:00:00.034 rotated corrupted\n" +
				persistedLine + "Total: new(1), rotated(1/1), persisted(1)\n",
		},
		{
			file: "headv3.log",
			want: newLine + persistedLine +
				"2d89cb33-9daa-4aea-9855-f844add5e3e4 1970-01-01 00:00:00.034 rotated corrupted\n" +
				"Total: new(1), persisted(1), rotated(1/1)\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			// Arrange
			var out bytes.Buffer
			cmd := cmdHeadLog{
				path:        filepath.Join("..", "..", "pp", "go", "storage", "catalog", "testdata", tt.file),
				total:       true,
				withDeleted: true,
			}

			// Act
			err := cmd.Do(&out, t.TempDir())

			// Assert
			require.NoError(t, err)
			require.Equal(t, tt.want, out.String())
		})
	}
}
