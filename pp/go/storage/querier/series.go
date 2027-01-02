package querier

import (
	"github.com/prometheus/prometheus/model/histogram"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
	"github.com/prometheus/prometheus/util/annotations"
)

// ChunkIterator decodes one float sample at a time from a serialized series.
type ChunkIterator struct {
	serializedData *cppbridge.DataStorageSerializedData
	chunkIterator  cppbridge.DataStorageSerializedDataSamplesIterator
	mint           int64
	maxt           int64
	isInitialized  bool
}

// PromPPFloatOnly reports that the serialized series decoder only returns
// ordered float samples. Keep this capability off histogram and merge iterators.
func (*ChunkIterator) PromPPFloatOnly() bool { return true }

// NewChunkIterator init new [ChunkIterator].
func NewChunkIterator(serializedData *cppbridge.DataStorageSerializedData, chunkRef uint32, mint, maxt int64) *ChunkIterator {
	it := &ChunkIterator{
		serializedData: serializedData,
		chunkIterator:  cppbridge.NewDataStorageSerializedDataSamplesIterator(serializedData, chunkRef),
		mint:           mint,
		maxt:           maxt,
	}

	if it.chunkIterator.Timestamp() < mint {
		it.chunkIterator.Seek(mint)
	}

	return it
}

// Reset sets the iterator to the first in-range sample of a different series.
func (it *ChunkIterator) Reset(serializedData *cppbridge.DataStorageSerializedData, chunkRef uint32, mint, maxt int64) {
	it.serializedData = serializedData
	it.mint = mint
	it.maxt = maxt
	it.isInitialized = false
	it.chunkIterator.Reset(serializedData, chunkRef)

	if it.chunkIterator.Timestamp() < mint {
		it.chunkIterator.Seek(mint)
	}
}

// At returns the current timestamp/value pair if the value is a float.
func (it *ChunkIterator) At() (int64, float64) {
	return it.chunkIterator.Timestamp(), it.chunkIterator.Value()
}

// AtFloatHistogram returns the current timestamp/value pair if the value is a histogram with floating-point counts.
func (*ChunkIterator) AtFloatHistogram(*histogram.FloatHistogram) (int64, *histogram.FloatHistogram) {
	return 0, nil
}

// AtHistogram returns the current timestamp/value pair if the value is a histogram with integer counts.
func (*ChunkIterator) AtHistogram(*histogram.Histogram) (int64, *histogram.Histogram) {
	return 0, nil
}

// AtT returns the current timestamp.
func (it *ChunkIterator) AtT() int64 {
	return it.chunkIterator.Timestamp()
}

// Err returns the current error.
func (*ChunkIterator) Err() error {
	return nil
}

// Next advances the iterator by one and returns the type of the value.
func (it *ChunkIterator) Next() chunkenc.ValueType {
	if it.serializedData.IsClosed() {
		return chunkenc.ValNone
	}

	if !it.isInitialized {
		if !it.chunkIterator.HasData() {
			return chunkenc.ValNone
		}

		it.isInitialized = true
	} else {
		it.chunkIterator.Next()
		if !it.chunkIterator.HasData() {
			it.isInitialized = false

			return chunkenc.ValNone
		}
	}

	if it.AtT() > it.maxt {
		return chunkenc.ValNone
	}

	return chunkenc.ValFloat
}

// Seek advances the iterator forward to the first sample with a timestamp equal or greater than t.
func (it *ChunkIterator) Seek(t int64) chunkenc.ValueType {
	if it.serializedData.IsClosed() {
		return chunkenc.ValNone
	}

	if !it.chunkIterator.HasData() {
		return chunkenc.ValNone
	}

	t = max(t, it.mint)
	ts := it.AtT()
	if !it.isInitialized || ts < t {
		it.chunkIterator.Seek(t)
		it.isInitialized = it.chunkIterator.HasData()
		if !it.isInitialized {
			return chunkenc.ValNone
		}

		ts = it.AtT()
	}

	if ts > it.maxt {
		return chunkenc.ValNone
	}

	return chunkenc.ValFloat
}

type Series struct {
	mint, maxt     int64
	labelSet       labels.Labels
	serializedData *cppbridge.DataStorageSerializedData
	chunkRef       uint32
}

func NewSeries(mint, maxt int64, labelSet labels.Labels, serializedData *cppbridge.DataStorageSerializedData, chunkRef uint32) Series {
	return Series{
		mint:           mint,
		maxt:           maxt,
		labelSet:       labelSet,
		serializedData: serializedData,
		chunkRef:       chunkRef,
	}
}

func (s *Series) Labels() labels.Labels {
	return s.labelSet
}

func (s *Series) Iterator(it chunkenc.Iterator) chunkenc.Iterator {
	if s.serializedData.IsClosed() {
		return chunkenc.NewNopIterator()
	}

	chunkIterator, ok := it.(*ChunkIterator)
	if !ok {
		return NewChunkIterator(
			s.serializedData,
			s.chunkRef,
			s.mint,
			s.maxt,
		)
	}

	chunkIterator.Reset(s.serializedData, s.chunkRef, s.mint, s.maxt)
	return chunkIterator
}

// SeriesSet enumerates a shard's serialized time series in query order.
type SeriesSet struct {
	mint, maxt     int64
	labelCursor    labelBatchCursor
	serializedData *cppbridge.DataStorageSerializedData
	refs           cppbridge.SeriesRefsView

	series []Series
}

// NewSeriesSet creates a set that loads references and labels on its first [SeriesSet.Next].
func NewSeriesSet(
	mint, maxt int64,
	labelSetSnapshot *cppbridge.LabelSetSnapshot,
	serializedData *cppbridge.DataStorageSerializedData,
) *SeriesSet {
	return &SeriesSet{
		mint:           mint,
		maxt:           maxt,
		labelCursor:    labelBatchCursor{snapshot: labelSetSnapshot},
		serializedData: serializedData,
	}
}

func (s *SeriesSet) Next() bool {
	if s.serializedData.IsClosed() || s.labelCursor.err != nil {
		s.labelCursor.snapshot = nil

		return false
	}

	if s.series == nil {
		s.refs = s.serializedData.SeriesRefs()
		s.series = make([]Series, 0, s.refs.Len())
	}

	index := len(s.series)
	if index == s.refs.Len() {
		s.labelCursor.snapshot = nil

		return false
	}

	if !s.labelCursor.contains(index) {
		s.labelCursor.loadRefs(s.refs, index)
		if s.labelCursor.err != nil {
			return false
		}
	}

	ref := s.refs.At(index)
	s.series = append(s.series, NewSeries(
		s.mint,
		s.maxt,
		s.labelCursor.at(index),
		s.serializedData,
		ref.ChunkRef,
	))

	return true
}

func (s *SeriesSet) At() storage.Series {
	return &s.series[len(s.series)-1]
}

func (s *SeriesSet) Err() error {
	return s.labelCursor.err
}

func (*SeriesSet) Warnings() annotations.Annotations {
	return nil
}

// PromPPReadFloats is a private capability of ordered float chunks only.
// Reuse Next for the initial position, bound and closed-result checks.
// A full batch stops on its final point. A short batch is terminal.
func (it *ChunkIterator) PromPPReadFloats(dst []struct {
	T int64
	F float64
},
) int {
	total := 0
	for total < len(dst) && it.Next() != chunkenc.ValNone {
		// Keep this limit in sync with the bridge cap in ReadFloats.
		// Comparing a capped read with a larger request would treat every
		// full 64-point block as EOF and silently truncate longer windows.
		// A full read leaves the decoder on its last point, so the loop's
		// Next advances exactly once before the following block.
		left := min(len(dst)-total, 64)
		n := it.chunkIterator.ReadFloats(dst[total:total+left], it.maxt)
		total += n
		if n < left {
			it.isInitialized = false
			break
		}
	}
	return total
}
