package catalog

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/google/uuid"
)

const (
	// maxDumpAttempts bounds the rereads of a log that changes or fails during the read.
	maxDumpAttempts = 3
	// dumpRetryDelay is the pause before a reread, so that a concurrent write can complete.
	dumpRetryDelay = 10 * time.Millisecond
	// legacyLogHeaderSize size of the version header of the log file versions 1 and 2.
	legacyLogHeaderSize = 8
)

var (
	// ErrEmptyLogFile the log file has no content.
	ErrEmptyLogFile = errors.New("empty log file")
	// ErrLogChanged the log file changed during each read attempt.
	ErrLogChanged = errors.New("log file changed during read")
)

// String returns the name of the [Status].
func (s Status) String() string {
	switch s {
	case StatusNew:
		return "new"
	case StatusRotated:
		return "rotated"
	case StatusCorrupted:
		return "corrupted"
	case StatusPersisted:
		return "persisted"
	case StatusActive:
		return "active"
	default:
		return fmt.Sprintf("unknown(%d)", uint8(s))
	}
}

//
// LogRecord
//

// LogRecord is a read-only view of a record of the log file. A nil field is absent in the record:
// the records of the log file version 3 are deltas and contain only the changed fields.
type LogRecord struct {
	ID               uuid.UUID
	NumberOfShards   *uint16
	CreatedAt        *int64
	UpdatedAt        *int64
	DeletedAt        *int64
	Corrupted        *bool
	Status           *Status
	NumberOfSegments *uint32
	Mint             *int64
	Maxt             *int64
}

// newLogRecord copies the fields of sr that are present in fields.
//
//revive:disable-next-line:cyclomatic // one branch per field.
func newLogRecord(sr *SerializedRecord, fields fieldMask) LogRecord {
	lr := LogRecord{ID: sr.id}
	if fields.has(fieldNumberOfShards) {
		lr.NumberOfShards = new(sr.numberOfShards)
	}

	if fields.has(fieldCreatedAt) {
		lr.CreatedAt = new(sr.createdAt)
	}

	if fields.has(fieldUpdatedAt) {
		lr.UpdatedAt = new(sr.updatedAt)
	}

	if fields.has(fieldDeletedAt) {
		lr.DeletedAt = new(sr.deletedAt)
	}

	if fields.has(fieldCorrupted) {
		lr.Corrupted = new(sr.corrupted)
	}

	if fields.has(fieldStatus) {
		lr.Status = new(sr.status)
	}

	if fields.has(fieldSegmentsCount) {
		lr.NumberOfSegments = new(sr.numberOfSegments)
	}

	if fields.has(fieldMinT) {
		lr.Mint = new(sr.mint)
	}

	if fields.has(fieldMaxT) {
		lr.Maxt = new(sr.maxt)
	}

	return lr
}

//
// LogContents
//

// LogContents is the content of the log file.
type LogContents struct {
	// Version of the log file.
	Version uint64
	// Records in the file order: full snapshots for the versions 1 and 2, deltas for the version 3.
	Records []LogRecord
	// Heads are the records merged by id in the order of the first appearance. Deleted heads are kept
	// with their deletion time.
	Heads []LogRecord
}

// ReadLogFile reads the log file without changes to the file: it opens the file read-only and does not
// repair, migrate or compact the records. On error the returned contents hold the records read before
// the error; damaged frames of the log file version 3 are skipped and reported in the joined error.
func ReadLogFile(filePath string) (*LogContents, error) {
	return readLogFileWithRetries(filePath, readLogFileOnce, dumpRetryDelay)
}

// readLogFunc reads the log file once and reports whether the log changed during the read.
type readLogFunc func(filePath string) (_ *LogContents, changed bool, _ error)

// readLogFileWithRetries rereads the log while it changes or the read fails: a concurrent append or
// compaction can make a healthy log look damaged. It returns the result of the last attempt.
func readLogFileWithRetries(filePath string, readOnce readLogFunc, delay time.Duration) (*LogContents, error) {
	var contents *LogContents
	var changed bool
	var err error
	for attempt := range maxDumpAttempts {
		if attempt > 0 {
			time.Sleep(delay)
		}

		if contents, changed, err = readOnce(filePath); !changed && err == nil {
			return contents, nil
		}
	}

	if changed {
		err = errors.Join(ErrLogChanged, err)
	}

	return contents, err
}

// readLogFileOnce reads the log file and reports whether the header of the log file version 3 changed
// during the read.
func readLogFileOnce(filePath string) (_ *LogContents, changed bool, err error) {
	contents := &LogContents{}
	fh, err := NewFileHandlerWithOpts(filePath, os.O_RDONLY, 0)
	if err != nil {
		return contents, false, err
	}

	defer func() {
		err = errors.Join(err, fh.Close())
	}()

	if fh.Size() == 0 {
		return contents, false, ErrEmptyLogFile
	}

	before, _, headerErr := readFileHeaderV3(fh.file)
	fixed, err := tryOpenV3FileHandler(fh)
	if err != nil {
		return contents, false, err
	}

	var records []SerializedRecord
	defer func() {
		contents.Records, contents.Heads = logRecordsAndHeads(records)
	}()

	if !fixed {
		contents.Version, records, err = readLegacyLog(fh)

		return contents, false, err
	}

	contents.Version = LogFileVersionV3
	records, err = readLogV3(fh)

	after, _, afterErr := readFileHeaderV3(fh.file)
	changed = headerErr != nil || afterErr != nil || before.generation != after.generation

	return contents, changed, err
}

// readLegacyLog reads the records of the log file versions 1 and 2 up to the first error.
func readLegacyLog(fh *FileHandler) (version uint64, records []SerializedRecord, err error) {
	if fh.Size() < legacyLogHeaderSize {
		return 0, nil, fmt.Errorf("read log file version: %w", io.ErrUnexpectedEOF)
	}

	if version, err = readLogFileVersion(fh); err != nil {
		return 0, nil, fmt.Errorf("read log file version: %w", err)
	}

	if version != LogFileVersionV1 && version != LogFileVersionV2 {
		return version, nil, fmt.Errorf("%w: %d", ErrUnsupportedVersion, version)
	}

	_, decoder, err := codecsByVersion(version)
	if err != nil {
		return version, nil, err
	}

	for {
		var sr SerializedRecord
		if err = decoder.DecodeFrom(fh, &sr); err != nil {
			if errors.Is(err, io.EOF) {
				return version, records, nil
			}

			return version, records, err
		}

		records = append(records, sr)
	}
}

// readLogV3 reads the active journal of the log file version 3 and skips damaged frames.
func readLogV3(fh *FileHandler) (records []SerializedRecord, damaged error) {
	reader := recordReader{file: fh, minUsed: fh.activeUsed}
	for {
		var sr SerializedRecord
		err := reader.Read(&sr)
		if err == nil {
			records = append(records, sr)

			continue
		}

		if errors.Is(err, io.EOF) {
			return records, damaged
		}

		if corrupted, ok := errors.AsType[*CorruptedRecordError](err); ok {
			damaged = errors.Join(damaged, corrupted)

			continue
		}

		return records, errors.Join(damaged, err)
	}
}

// logRecordsAndHeads converts the records and merges them by id as [Catalog] does on load,
// but keeps the deleted heads.
func logRecordsAndHeads(records []SerializedRecord) (raw, heads []LogRecord) {
	type mergedRecord struct {
		sr     SerializedRecord
		fields fieldMask
	}

	raw = make([]LogRecord, 0, len(records))
	order := make([]*mergedRecord, 0, len(records))
	merged := make(map[uuid.UUID]*mergedRecord, len(records))
	for i := range records {
		sr := &records[i]
		raw = append(raw, newLogRecord(sr, sr.fields))

		current, ok := merged[sr.id]
		if !ok {
			current = &mergedRecord{sr: SerializedRecord{id: sr.id}}
			merged[sr.id] = current
			order = append(order, current)
		}

		applyRecordChanges(&current.sr, sr, sr.fields)
		current.fields |= sr.fields
	}

	heads = make([]LogRecord, 0, len(order))
	for _, current := range order {
		heads = append(heads, newLogRecord(&current.sr, current.fields))
	}

	return raw, heads
}
