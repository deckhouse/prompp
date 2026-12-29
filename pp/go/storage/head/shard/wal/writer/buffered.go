package writer

import (
	"bytes"
	"fmt"
	"io"
	"os"

	"github.com/prometheus/prometheus/pp/go/storage/head/shard/wal/size"
)

//go:generate -command moq go run github.com/matryer/moq --rm --skip-ensure --pkg writer_test --out
//go:generate moq buffered_moq_test.go . FileInfo SegmentIsWrittenNotifier FileWriter SegmentMarkup

// FileInfo alias for [os.FileInfo].
type FileInfo = os.FileInfo

//
// SegmentIsWrittenNotifier
//

// SegmentIsWrittenNotifier notify when new segment write.
type SegmentIsWrittenNotifier interface {
	// NotifySegmentIsWritten notify that the segment has been flushed for shard.
	NotifySegmentIsWritten(shardID uint16)

	// NotifySegmentWrite notify that the segment is being written for shard.
	NotifySegmentWrite(shardID uint16)
}

//
// SegmentMarkup
//

// SegmentMarkup marking up through segment IDs by shards.
type SegmentMarkup interface {
	// NextSegmentID returns the next through ID for the segment.
	NextSegmentID() uint32

	// SetSegmentIDByShard sets the matching of through segment ID and shard.
	SetSegmentIDByShard(sid uint32, shardID uint16)
}

// NoopSegmentMarkup marking up through segment IDs by shards. [SegmentMarkup] of the implementation.
type NoopSegmentMarkup struct{}

// NextSegmentID returns the next through ID for the segment. [SegmentMarkup] of the implementation.
func (NoopSegmentMarkup) NextSegmentID() uint32 { return 0 }

// SetSegmentIDByShard sets the matching of through segment ID and shard. [SegmentMarkup] of the implementation.
func (NoopSegmentMarkup) SetSegmentIDByShard(uint32, uint16) {}

//
// SegmentToWrite
//

// SegmentToWrite the minimum required segment implementation for writing.
type SegmentToWrite interface {
	// ID returns the segment ID, filled in from the outside.
	ID() uint32

	// SetSegmentID sets the segment ID.
	SetSegmentID(sid uint32)
}

//
// FileWriter
//

// FileWriter writer implementation [os.File].
type FileWriter interface {
	io.WriteCloser
	Sync() error
	Stat() (FileInfo, error)
}

//
// SegmentWriterFN
//

// SegmentWriterFN encode to slice byte and write to [io.Writer].
type SegmentWriterFN[TSegment SegmentToWrite] func(writer io.Writer, segment TSegment) (n int, err error)

//
// Buffered
//

// Buffered writer for segments.
type Buffered[TSegment SegmentToWrite] struct {
	shardID        uint16
	segments       []TSegment
	segmentIDs     []uint32
	buffer         *bytes.Buffer
	notifier       SegmentIsWrittenNotifier
	segmentMarkup  SegmentMarkup
	swriter        SegmentWriterFN[TSegment]
	writer         FileWriter
	size           *size.Counter
	writeCompleted bool
}

// NewBuffered init new [Buffered].
func NewBuffered[TSegment SegmentToWrite](
	shardID uint16,
	writer FileWriter,
	swriter SegmentWriterFN[TSegment],
	notifier SegmentIsWrittenNotifier,
	segmentMarkup SegmentMarkup,
) (*Buffered[TSegment], error) {
	info, err := writer.Stat()
	if err != nil {
		return nil, err
	}

	return &Buffered[TSegment]{
		shardID:        shardID,
		buffer:         bytes.NewBuffer(nil),
		notifier:       notifier,
		segmentMarkup:  segmentMarkup,
		swriter:        swriter,
		writer:         writer,
		size:           size.NewCounter(info.Size()),
		writeCompleted: true,
	}, nil
}

// Close closes the writer [FileWriter].
func (w *Buffered[TSegment]) Close() error {
	return w.writer.Close()
}

// SizeCounter returns the file size counter, which can be read after the writer is closed.
func (w *Buffered[TSegment]) SizeCounter() *size.Counter {
	return w.size
}

// Flush buffer and collected segments to [WriteSyncFileWriterCloser].
func (w *Buffered[TSegment]) Flush() error {
	if !w.writeCompleted {
		if err := w.flushBuffer(); err != nil {
			return fmt.Errorf("flush and sync: %w", err)
		}
	}

	for index, segment := range w.segments {
		if encoded, err := w.writeToBufferAndFlush(segment); err != nil {
			if encoded {
				index++
			}
			// shift encoded segments to the left
			copy(w.segments, w.segments[index:])
			w.segments = w.segments[:len(w.segments)-index]
			return fmt.Errorf("flush segment: %w", err)
		}
	}

	if len(w.segments) != 0 && cap(w.segments) >= len(w.segments)*2 { //revive:disable-line:add-constant // x2
		w.segments = make([]TSegment, 0, len(w.segments))
	} else {
		clear(w.segments)
		w.segments = w.segments[:0]
	}

	return nil
}

// Sync commits the current contents of the [FileWriter] and notify [SegmentIsWrittenNotifier].
func (w *Buffered[TSegment]) Sync() error {
	if err := w.writer.Sync(); err != nil {
		return fmt.Errorf("writer sync: %w", err)
	}

	w.notifier.NotifySegmentIsWritten(w.shardID)
	w.writeCompleted = true

	for i := range w.segmentIDs {
		w.segmentMarkup.SetSegmentIDByShard(w.segmentIDs[i], w.shardID)
	}

	if len(w.segmentIDs) != 0 && cap(w.segmentIDs) >= len(w.segmentIDs)*2 { //revive:disable-line:add-constant // x2
		w.segmentIDs = make([]uint32, 0, len(w.segmentIDs))
	} else {
		clear(w.segmentIDs)
		w.segmentIDs = w.segmentIDs[:0]
	}

	return nil
}

// Write to buffer [Buffered] incoming [SegmentToWrite].
func (w *Buffered[TSegment]) Write(segment TSegment) error {
	segment.SetSegmentID(w.segmentMarkup.NextSegmentID())
	w.segments = append(w.segments, segment)

	return nil
}

// flushBuffer write the contents from buffer to [FileWriter].
func (w *Buffered[TSegment]) flushBuffer() error {
	n, err := w.buffer.WriteTo(w.writer)
	w.size.Add(n)
	if err != nil {
		return fmt.Errorf("buffer write: %w", err)
	}

	return nil
}

// writeToBufferAndFlush write [SegmentToWrite] as slice byte to buffer and flush to [WriteSyncCloser].
func (w *Buffered[TSegment]) writeToBufferAndFlush(segment TSegment) (encoded bool, err error) {
	if _, err := w.swriter(w.buffer, segment); err != nil {
		w.buffer.Reset()
		return false, fmt.Errorf("encode segment: %w", err)
	}

	w.writeCompleted = false
	w.notifier.NotifySegmentWrite(w.shardID)
	w.segmentIDs = append(w.segmentIDs, segment.ID())

	if err := w.flushBuffer(); err != nil {
		return true, err
	}

	return true, nil
}
