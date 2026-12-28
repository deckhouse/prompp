package catalog

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

var (
	dumpFirstID  = uuid.MustParse("00000000-0000-0000-0000-000000000001")
	dumpSecondID = uuid.MustParse("00000000-0000-0000-0000-000000000002")
)

// dumpSnapshot returns a full snapshot of a head.
func dumpSnapshot(id uuid.UUID, createdAt int64, status Status) *SerializedRecord {
	segment := uint32(4)
	r := NewRecordWithData(id, 2, createdAt, createdAt, 0, false, 0, status, &segment)
	return &r.SerializedRecord
}

// dumpDelta returns a delta of a head with the given fields.
func dumpDelta(id uuid.UUID, fields fieldMask, apply func(sr *SerializedRecord)) *SerializedRecord {
	sr := &SerializedRecord{id: id, fields: fields}
	apply(sr)
	return sr
}

// writeDumpLog writes the records to a new log file of the version and returns its path.
func writeDumpLog(t *testing.T, version uint64, records ...*SerializedRecord) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "head.log")

	var fl *FileLog
	var err error
	switch version {
	case LogFileVersionV1:
		fl, err = NewFileLogV1(path)
	case LogFileVersionV2:
		fl, err = NewFileLogV2(path)
	default:
		fl, err = NewFileLogV3(path)
	}
	require.NoError(t, err)

	for _, sr := range records {
		require.NoError(t, fl.Write(sr))
	}
	require.NoError(t, fl.Close())

	return path
}

// truncateFile removes the last n bytes of the file.
func truncateFile(t *testing.T, path string, n int64) {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.NoError(t, os.Truncate(path, info.Size()-n))
}

// headIDs returns the ids of the records.
func headIDs(records []LogRecord) []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(records))
	for i := range records {
		ids = append(ids, records[i].ID)
	}

	return ids
}

func TestReadLogFile_Versions(t *testing.T) {
	tests := []struct {
		name    string
		version uint64
	}{
		{name: "v1", version: LogFileVersionV1},
		{name: "v2", version: LogFileVersionV2},
		{name: "v3", version: LogFileVersionV3},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := writeDumpLog(t, tt.version,
				dumpSnapshot(dumpFirstID, 1000, StatusActive),
				dumpSnapshot(dumpSecondID, 2000, StatusNew),
				dumpSnapshot(dumpFirstID, 1000, StatusRotated),
			)

			// Act
			contents, err := ReadLogFile(path)

			// Assert
			require.NoError(t, err)
			require.Equal(t, tt.version, contents.Version)
			require.Equal(t, []uuid.UUID{dumpFirstID, dumpSecondID, dumpFirstID}, headIDs(contents.Records))
			require.Equal(t, []uuid.UUID{dumpFirstID, dumpSecondID}, headIDs(contents.Heads))
			require.Equal(t, StatusRotated, *contents.Heads[0].Status)
			require.Equal(t, int64(1000), *contents.Heads[0].CreatedAt)
			require.Equal(t, uint16(2), *contents.Heads[0].NumberOfShards)
		})
	}
}

func TestReadLogFile_V3DeltasAndTombstone(t *testing.T) {
	// Arrange
	path := writeDumpLog(t, LogFileVersionV3,
		dumpSnapshot(dumpFirstID, 1000, StatusActive),
		dumpDelta(dumpFirstID, fieldStatus|fieldMinT|fieldMaxT, func(sr *SerializedRecord) {
			sr.status, sr.mint, sr.maxt = StatusRotated, 10, 20
		}),
		dumpDelta(dumpSecondID, fieldUpdatedAt|fieldDeletedAt, func(sr *SerializedRecord) {
			sr.updatedAt, sr.deletedAt = 3000, 3000
		}),
	)

	// Act
	contents, err := ReadLogFile(path)

	// Assert
	require.NoError(t, err)
	require.Len(t, contents.Records, 3)
	delta := contents.Records[1]
	require.Equal(t, StatusRotated, *delta.Status)
	require.Nil(t, delta.CreatedAt)
	require.Nil(t, delta.NumberOfShards)
	require.Equal(t, int64(10), *delta.Mint)

	require.Equal(t, []uuid.UUID{dumpFirstID, dumpSecondID}, headIDs(contents.Heads))
	first, orphan := contents.Heads[0], contents.Heads[1]
	require.Equal(t, StatusRotated, *first.Status)
	require.Equal(t, int64(1000), *first.CreatedAt)
	require.Equal(t, int64(20), *first.Maxt)
	require.Equal(t, int64(3000), *orphan.DeletedAt)
	require.Nil(t, orphan.CreatedAt)
	require.Nil(t, orphan.Status)
}

func TestReadLogFile_DamagedLegacyTail(t *testing.T) {
	tests := []struct {
		name    string
		version uint64
	}{
		{name: "v1", version: LogFileVersionV1},
		{name: "v2", version: LogFileVersionV2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := writeDumpLog(t, tt.version,
				dumpSnapshot(dumpFirstID, 1000, StatusActive),
				dumpSnapshot(dumpSecondID, 2000, StatusNew),
			)
			truncateFile(t, path, 3)

			// Act
			contents, err := ReadLogFile(path)

			// Assert
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			require.Equal(t, []uuid.UUID{dumpFirstID}, headIDs(contents.Heads))
		})
	}
}

func TestReadLogFile_V1HugeStringSize(t *testing.T) {
	// Arrange
	path := writeDumpLog(t, LogFileVersionV1, dumpSnapshot(dumpFirstID, 1000, StatusActive))
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	require.NoError(t, binary.Write(file, binary.LittleEndian, uint64(1)<<62))
	require.NoError(t, file.Close())

	// Act
	contents, err := ReadLogFile(path)

	// Assert
	require.ErrorContains(t, err, "id size")
	require.Equal(t, []uuid.UUID{dumpFirstID}, headIDs(contents.Heads))
}

func TestReadLogFile_V3DamagedFrame(t *testing.T) {
	// Arrange
	first := dumpSnapshot(dumpFirstID, 1000, StatusActive)
	path := writeDumpLog(t, LogFileVersionV3,
		first,
		dumpSnapshot(dumpSecondID, 2000, StatusNew),
		dumpSnapshot(dumpFirstID, 1000, StatusRotated),
	)
	frame, err := appendFrameV3(nil, first)
	require.NoError(t, err)
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	require.NoError(t, err)
	header, _, err := readFileHeaderV3(file)
	require.NoError(t, err)
	_, err = file.WriteAt([]byte{0xFF}, journalOffsetV3(header.active)+int64(len(frame)+recordHeaderSizeV3))
	require.NoError(t, err)
	require.NoError(t, file.Close())

	// Act
	contents, err := ReadLogFile(path)

	// Assert
	damaged, ok := errors.AsType[*CorruptedRecordError](err)
	require.True(t, ok, "error: %v", err)
	require.Equal(t, dumpSecondID, damaged.ID)
	require.Equal(t, []uuid.UUID{dumpFirstID, dumpFirstID}, headIDs(contents.Records))
	require.Equal(t, StatusRotated, *contents.Heads[0].Status)
}

func TestReadLogFile_EmptyFile(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "head.log")
	require.NoError(t, os.WriteFile(path, nil, 0o600))

	// Act
	contents, err := ReadLogFile(path)

	// Assert
	require.ErrorIs(t, err, ErrEmptyLogFile)
	require.Empty(t, contents.Heads)
}

func TestReadLogFile_HeaderOnly(t *testing.T) {
	// Arrange
	path := writeDumpLog(t, LogFileVersionV2)

	// Act
	contents, err := ReadLogFile(path)

	// Assert
	require.NoError(t, err)
	require.Equal(t, LogFileVersionV2, contents.Version)
	require.Empty(t, contents.Heads)
}

func TestReadLogFile_MissingFileKeepsFallback(t *testing.T) {
	// Arrange
	path := writeDumpLog(t, LogFileVersionV2, dumpSnapshot(dumpFirstID, 1000, StatusActive))
	compacted := path + ".compacted"
	require.NoError(t, os.Rename(path, compacted))

	// Act
	_, err := ReadLogFile(path)

	// Assert
	require.ErrorIs(t, err, os.ErrNotExist)
	require.FileExists(t, compacted)
	require.NoFileExists(t, path)
}

// writeStaleV3Log writes a v3 log and copies it before the close, so the header misses the appended
// records: a writable open would update the header on close.
func writeStaleV3Log(t *testing.T, path string) {
	t.Helper()
	fl, err := NewFileLogV3(filepath.Join(t.TempDir(), "head.log"))
	require.NoError(t, err)
	require.NoError(t, fl.Write(dumpSnapshot(dumpFirstID, 1000, StatusActive)))
	data, err := os.ReadFile(fl.file.FileName())
	require.NoError(t, err)
	require.NoError(t, fl.Close())
	require.NoError(t, os.WriteFile(path, data, 0o600))
}

// writeDamagedV2Log writes a v2 log with a short last record: the catalog would compact it on load.
func writeDamagedV2Log(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(writeDumpLog(t, LogFileVersionV2,
		dumpSnapshot(dumpFirstID, 1000, StatusActive),
		dumpSnapshot(dumpSecondID, 2000, StatusNew),
	))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data[:len(data)-3], 0o600))
}

// fileState returns the content, the modification time and the directory entries of the file.
func fileState(t *testing.T, path string) (data []byte, modTime time.Time, entries []string) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	info, err := os.Stat(path)
	require.NoError(t, err)
	dirEntries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	for _, entry := range dirEntries {
		entries = append(entries, entry.Name())
	}

	return data, info.ModTime(), entries
}

func TestReadLogFile_DoesNotChangeFile(t *testing.T) {
	tests := []struct {
		name  string
		write func(t *testing.T, path string)
	}{
		{name: "v3 stale header", write: writeStaleV3Log},
		{name: "v2 damaged tail", write: writeDamagedV2Log},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "head.log")
			tt.write(t, path)
			past := time.Now().Add(-time.Hour)
			require.NoError(t, os.Chtimes(path, past, past))
			wantData, wantModTime, wantEntries := fileState(t, path)

			// Act
			contents, _ := ReadLogFile(path)

			// Assert
			require.Equal(t, []uuid.UUID{dumpFirstID}, headIDs(contents.Heads))
			data, modTime, entries := fileState(t, path)
			require.Equal(t, wantData, data)
			require.Equal(t, wantModTime, modTime)
			require.Equal(t, wantEntries, entries)
		})
	}
}

func TestReadLogFile_InvalidFile(t *testing.T) {
	tests := []struct {
		name    string
		data    []byte
		wantErr error
	}{
		{name: "short legacy header", data: []byte{2, 0, 0}, wantErr: io.ErrUnexpectedEOF},
		{name: "unsupported version", data: []byte{9, 0, 0, 0, 0, 0, 0, 0}, wantErr: ErrUnsupportedVersion},
		{name: "zero-filled", data: make([]byte, 4096), wantErr: ErrUnsupportedVersion},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "head.log")
			require.NoError(t, os.WriteFile(path, tt.data, 0o600))

			// Act
			contents, err := ReadLogFile(path)

			// Assert
			require.ErrorIs(t, err, tt.wantErr)
			require.Empty(t, contents.Heads)
		})
	}
}

func TestReadLogFile_TruncatedV3File(t *testing.T) {
	// Arrange
	path := writeDumpLog(t, LogFileVersionV3, dumpSnapshot(dumpFirstID, 1000, StatusActive))
	truncateFile(t, path, journalSizeV3)

	// Act
	contents, err := ReadLogFile(path)

	// Assert
	require.ErrorIs(t, err, ErrInvalidV3FileSize)
	require.Empty(t, contents.Heads)
}

func TestReadLogFileWithRetries(t *testing.T) {
	errRead := errors.New("read")
	tests := []struct {
		name      string
		results   []error
		changed   []bool
		wantErr   error
		wantCalls int
	}{
		{name: "first read", results: []error{nil}, changed: []bool{false}, wantCalls: 1},
		{
			name:      "error then success",
			results:   []error{errRead, nil},
			changed:   []bool{false, false},
			wantCalls: 2,
		},
		{
			name:      "change then success",
			results:   []error{nil, nil},
			changed:   []bool{true, false},
			wantCalls: 2,
		},
		{
			name:      "persistent error",
			results:   []error{errRead, errRead, errRead},
			changed:   []bool{false, false, false},
			wantErr:   errRead,
			wantCalls: 3,
		},
		{
			name:      "persistent change",
			results:   []error{nil, nil, nil},
			changed:   []bool{true, true, true},
			wantErr:   ErrLogChanged,
			wantCalls: 3,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			calls := 0
			readOnce := func(string) (*LogContents, bool, error) {
				calls++
				return &LogContents{}, tt.changed[calls-1], tt.results[calls-1]
			}

			// Act
			_, err := readLogFileWithRetries("head.log", readOnce, 0)

			// Assert
			require.Equal(t, tt.wantCalls, calls)
			require.ErrorIs(t, err, tt.wantErr)
		})
	}
}

func TestStatus_String(t *testing.T) {
	tests := []struct {
		status Status
		want   string
	}{
		{status: StatusNew, want: "new"},
		{status: StatusRotated, want: "rotated"},
		{status: StatusCorrupted, want: "corrupted"},
		{status: StatusPersisted, want: "persisted"},
		{status: StatusActive, want: "active"},
		{status: Status(9), want: "unknown(9)"},
	}

	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			// Act
			got := tt.status.String()

			// Assert
			require.Equal(t, tt.want, got)
		})
	}
}
