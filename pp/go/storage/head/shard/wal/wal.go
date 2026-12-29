package wal

import (
	"errors"
	"fmt"
	"strconv"
	"sync"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard/wal/size"
	"github.com/prometheus/prometheus/pp/go/util"
	"github.com/prometheus/prometheus/pp/go/util/locker"
	"github.com/prometheus/prometheus/pp/go/util/stagestats"
)

//go:generate -command moq go run github.com/matryer/moq --rm --skip-ensure --pkg wal_test --out
//go:generate moq wal_moq_test.go . SegmentWriter Encoder EncodedSegment

const (
	// FileFormatVersion wal file version.
	FileFormatVersion = 1

	// FileFormatVersionV2 wal file version 2.
	FileFormatVersionV2 = 2
)

// ErrWalIsCorrupted errror when wal is corrupted.
var ErrWalIsCorrupted = errors.New("wal is corrupted")

// SegmentWriter writer for wal segments.
type SegmentWriter[TSegment any] interface {
	// SizeCounter returns the counter for the WAL file, or nil if there is no file.
	SizeCounter() *size.Counter

	// Write encoded segment to writer.
	Write(segment TSegment) error

	// Flush write all buffered segments.
	Flush() error

	// Sync commits the current contents of the [SegmentWriter].
	Sync() error

	// Close closes the storage.
	Close() error
}

// Encoder the minimum required Encoder implementation for a [Wal].
type Encoder[TSegment EncodedSegment] interface {
	// Encode encodes the inner series into a segment.
	Encode(innerSeriesSlice []cppbridge.InnerSeries) (uint32, error)

	// Finalize finalizes the encoder and returns the encoded segment.
	Finalize() (TSegment, error)

	// LongFinalize finalizes the encoder and returns the encoded segment,
	// intended for a long-running finalization (e.g. after copying all added series into a new head).
	LongFinalize() (TSegment, error)

	// WrittenSeriesIDSentinel returns written series id sentinel.
	WrittenSeriesIDSentinel() uint32
}

// EncodedSegment the minimum required Segment implementation for a [Wal].
type EncodedSegment interface {
	// Samples returns the number of samples in the segment.
	Samples() uint32
}

// Wal write-ahead log for [Shard].
type Wal[TSegment EncodedSegment, TWriter SegmentWriter[TSegment]] struct {
	encoder        Encoder[TSegment] // *cppbridge.HeadWalEncoder
	segmentWriter  TWriter
	lssLocker      locker.RLockable
	encLocker      sync.Mutex
	swLocker       sync.Mutex
	maxSegmentSize uint32
	fileVersion    uint8
	corrupted      bool
	limitExhausted bool
	closed         bool
	// stat
	samplesPerSegment prometheus.Counter
	segments          prometheus.Gauge
	stats             stagestats.Stripe
}

// NewWal init new [Wal].
// fileVersion is the format version of the file segmentWriter writes to ([FileFormatVersion] or
// [FileFormatVersionV2]). lssLocker needs to be locked for reading from LSS for the commit.
func NewWal[TSegment EncodedSegment, TWriter SegmentWriter[TSegment]](
	encoder Encoder[TSegment],
	segmentWriter TWriter,
	fileVersion uint8,
	lssLocker locker.RLockable,
	maxSegmentSize uint32,
	shardID uint16,
	registerer prometheus.Registerer,
) *Wal[TSegment, TWriter] {
	factory := util.NewUnconflictRegisterer(registerer)
	//revive:disable-next-line:add-constant it's base 10
	ls := prometheus.Labels{"shard_id": strconv.FormatUint(uint64(shardID), 10)}
	w := &Wal[TSegment, TWriter]{
		encoder:        encoder,
		segmentWriter:  segmentWriter,
		lssLocker:      lssLocker,
		encLocker:      sync.Mutex{},
		swLocker:       sync.Mutex{},
		maxSegmentSize: maxSegmentSize,
		fileVersion:    fileVersion,
		samplesPerSegment: factory.NewCounter(prometheus.CounterOpts{
			Name:        "prompp_shard_wal_samples_per_segment_sum",
			Help:        "Number of samples per segment.",
			ConstLabels: ls,
		}),
		segments: factory.NewGauge(prometheus.GaugeOpts{
			Name:        "prompp_shard_wal_segments",
			Help:        "Number of segments.",
			ConstLabels: ls,
		}),
		stats: newStageRecorder(registerer).Stripe(uint32(shardID)),
	}

	w.segments.Set(0)

	return w
}

// NewCorruptedWal init new corrupted [Wal].
func NewCorruptedWal[
	TSegment EncodedSegment,
	TWriter SegmentWriter[TSegment],
]() *Wal[TSegment, TWriter] {
	return &Wal[TSegment, TWriter]{
		lssLocker: locker.NoopLocker{},
		encLocker: sync.Mutex{},
		swLocker:  sync.Mutex{},
		corrupted: true,
	}
}

// Close closes the wal segmentWriter.
func (w *Wal[TSegment, TWriter]) Close() error {
	if w.corrupted {
		return nil
	}

	w.swLocker.Lock()
	defer w.swLocker.Unlock()

	if w.closed {
		return nil
	}

	if err := w.segmentWriter.Close(); err != nil {
		return err
	}

	w.closed = true

	return nil
}

// Commit finalize segment from encoder and write to [SegmentWriter].
// It is necessary to lock the LSS for reading for the commit.
func (w *Wal[TSegment, TWriter]) Commit() error {
	return w.commit(Encoder[TSegment].Finalize, stageCommit)
}

// LongCommit finalize segment from encoder via [Encoder.LongFinalize] and write to wal.
// Use it instead of [Wal.Commit] when the finalization is expected to be long
// (e.g. after copying all added series into a new head).
func (w *Wal[TSegment, TWriter]) LongCommit() error {
	return w.commit(Encoder[TSegment].LongFinalize, stageLongCommit)
}

// SizeCounter returns the WAL file size counter, or nil for a corrupted WAL.
func (w *Wal[TSegment, TWriter]) SizeCounter() *size.Counter {
	if w.corrupted {
		return nil
	}

	return w.segmentWriter.SizeCounter()
}

// IndependentCommit reports whether segments carry through IDs ([FileFormatVersionV2]),
// so this [Wal] can be committed without committing the WALs of the other shards.
func (w *Wal[TSegment, TWriter]) IndependentCommit() bool {
	return !w.corrupted && w.fileVersion >= FileFormatVersionV2
}

// Flush wal [SegmentWriter], write all buffered data to storage.
func (w *Wal[TSegment, TWriter]) Flush() error {
	if w.corrupted {
		return nil
	}

	start := stagestats.Now()
	w.swLocker.Lock()
	defer w.swLocker.Unlock()

	if err := w.segmentWriter.Flush(); err != nil {
		return err
	}
	w.stats.Since(stageFlush, start)

	return nil
}

// WrittenSeriesIDSentinel returns written series id sentinel.
func (w *Wal[TSegment, TWriter]) WrittenSeriesIDSentinel() uint32 {
	if w.corrupted {
		return 0
	}

	w.encLocker.Lock()
	defer w.encLocker.Unlock()

	return w.encoder.WrittenSeriesIDSentinel()
}

// Sync commits the current contents of the [SegmentWriter].
func (w *Wal[TSegment, TWriter]) Sync() error {
	if w.corrupted {
		return ErrWalIsCorrupted
	}

	start := stagestats.Now()
	w.swLocker.Lock()
	defer w.swLocker.Unlock()

	if err := w.segmentWriter.Sync(); err != nil {
		return err
	}
	w.stats.Since(stageSync, start)

	return nil
}

// Write the incoming inner series to wal encoder.
func (w *Wal[TSegment, TWriter]) Write(innerSeriesSlice []cppbridge.InnerSeries) (bool, error) {
	if w.corrupted {
		return false, ErrWalIsCorrupted
	}

	start := stagestats.Now()
	w.encLocker.Lock()
	defer w.encLocker.Unlock()

	samples, err := w.encoder.Encode(innerSeriesSlice)
	if err != nil {
		return false, fmt.Errorf("failed to encode inner series: %w", err)
	}
	w.stats.Since(stageWrite, start)

	if w.maxSegmentSize == 0 {
		return false, nil
	}

	// memoize reaching of limits to deduplicate triggers
	if !w.limitExhausted && samples >= w.maxSegmentSize {
		w.limitExhausted = true
		return true, nil
	}

	return false, nil
}

// commit finalize segment from encoder via finalize and write to [SegmentWriter],
// shared implementation of [Wal.Commit] and [Wal.LongCommit] accounted as the stage.
// It is necessary to lock the LSS for reading for the commit.
func (w *Wal[TSegment, TWriter]) commit(
	finalize func(Encoder[TSegment]) (TSegment, error),
	stage stagestats.Stage,
) error {
	if w.corrupted {
		return ErrWalIsCorrupted
	}

	start := stagestats.Now()
	w.swLocker.Lock()
	defer w.swLocker.Unlock()

	w.encLocker.Lock()
	w.lssLocker.RLock()
	segment, err := finalize(w.encoder)
	w.lssLocker.RUnlock()
	if err != nil {
		w.encLocker.Unlock()
		return fmt.Errorf("failed to finalize segment: %w", err)
	}

	w.limitExhausted = false
	w.encLocker.Unlock()

	w.samplesPerSegment.Add(float64(segment.Samples()))
	w.segments.Inc()

	if err = w.segmentWriter.Write(segment); err != nil {
		return fmt.Errorf("failed to write segment: %w", err)
	}
	w.stats.Since(stage, start)

	return nil
}
