package querier

import (
	"math"

	"github.com/prometheus/prometheus/model/histogram"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
	"github.com/prometheus/prometheus/util/annotations"
)

// floatStaleNaN is the float64 representation of the [value.StaleNaN] value.
var floatStaleNaN = math.Float64frombits(value.StaleNaN)

// NewStaleNaNSeriesSlice creates a [StaleNaNSeries] slice and sets the default timestamp to each series.
// The timestamp and seriesID fields are then filled in place by the C++ stalenan query
// (see [cppbridge.DataStorage.QueryStaleNaNSeries]).
func NewStaleNaNSeriesSlice(size int, defaultTimestamp int64) []StaleNaNSeries {
	seriesSlice := make([]StaleNaNSeries, size)
	for i := range seriesSlice {
		seriesSlice[i].timestamp = defaultTimestamp
	}

	return seriesSlice
}

//
// StaleNaNSeriesSet
//

// StaleNaNSeriesSet contains a set of series that always return the staleNaN value for the specified timestamps.
type StaleNaNSeriesSet struct {
	series          []StaleNaNSeries
	labelCursor     labelBatchCursor
	nextSeriesIndex int
}

// NewStaleNaNSeriesSet takes ownership of the slots and removes those without a native result.
func NewStaleNaNSeriesSet(
	series []StaleNaNSeries,
	snapshot *cppbridge.LabelSetSnapshot,
	valueNotFoundTimestampValue int64,
) *StaleNaNSeriesSet {
	series = compactStaleNaNSlots(series, valueNotFoundTimestampValue)
	if len(series) == 0 {
		return &StaleNaNSeriesSet{}
	}

	return &StaleNaNSeriesSet{
		series:      series,
		labelCursor: labelBatchCursor{snapshot: snapshot},
	}
}

// At returns the current [StaleNaNSeries], should be iterable even after Next is called.
// [storage.SeriesSet] interface implementation.
func (ss *StaleNaNSeriesSet) At() storage.Series {
	return &ss.series[ss.nextSeriesIndex-1]
}

// Err returns the error that stopped iteration, if any.
func (ss *StaleNaNSeriesSet) Err() error {
	return ss.labelCursor.err
}

// Next advances the iterator by one and returns false if there are no more values.
// [storage.SeriesSet] interface implementation.
func (ss *StaleNaNSeriesSet) Next() bool {
	index := ss.nextSeriesIndex
	if index >= len(ss.series) || ss.labelCursor.err != nil {
		return false
	}

	if !ss.labelCursor.contains(index) {
		ss.loadLabels(index)
		if ss.labelCursor.err != nil {
			return false
		}
	}

	ss.series[index].labelSet = ss.labelCursor.at(index)
	ss.nextSeriesIndex++

	return true
}

// Warnings a collection of warnings for the whole set - always nil.
// [storage.SeriesSet] interface implementation.
func (*StaleNaNSeriesSet) Warnings() annotations.Annotations {
	return nil
}

// loadLabels reads a batch from populated slots, compacted before the native match list was closed.
func (ss *StaleNaNSeriesSet) loadLabels(first int) {
	end := len(ss.series)
	rows := ss.series[first:batchEnd(first, end)]
	var ids [labelBatchRows]uint32
	for i := range rows {
		ids[i] = rows[i].seriesID
	}

	ss.labelCursor.loadIDs(ids[:len(rows)], first, end)
}

// compactStaleNaNSlots keeps populated slots in their existing order.
func compactStaleNaNSlots(slots []StaleNaNSeries, missingTimestamp int64) []StaleNaNSeries {
	count := 0
	for i := range slots {
		if slots[i].timestamp != missingTimestamp {
			if count != i {
				slots[count] = slots[i]
			}

			count++
		}
	}

	return slots[:count]
}

//
// StaleNaNSeries
//

// StaleNaNSeries is a series that always returns the staleNaN value for the specified timestamps.
// NOTE: this struct is shared with C++ (entrypoint::types::StaleNaNSeriesWithGoLabels):
// the data storage stalenan query writes timestamp/seriesID into it by pointer, so its
// layout must stay in sync with the C++ side (timestamp -> timestamp, seriesID -> series_id,
// labelSet -> go_labels_).
type StaleNaNSeries struct {
	timestamp int64
	seriesID  uint32
	labelSet  labels.Labels
}

// Iterator returns an iterator that iterates over the samples of the series.
// [storage.Series] interface implementation.
func (s *StaleNaNSeries) Iterator(iterator chunkenc.Iterator) chunkenc.Iterator {
	if i, ok := iterator.(*StaleNaNSeriesChunkIterator); ok {
		i.ResetTo(s.timestamp)
		return i
	}

	return NewStaleNaNSeriesChunkIterator(s.timestamp)
}

// Labels returns the complete set of labels. For series it means all labels identifying the series.
// [storage.Series] interface implementation.
func (s *StaleNaNSeries) Labels() labels.Labels {
	return s.labelSet
}

//
// StaleNaNSeriesChunkIterator
//

// StaleNaNSeriesChunkIterator iterates over the samples time series,
// which always returns the staleNaN value for the specified timestamps.
type StaleNaNSeriesChunkIterator struct {
	i int
	t int64
}

// NewStaleNaNSeriesChunkIterator init new [StaleNaNSeriesChunkIterator].
func NewStaleNaNSeriesChunkIterator(t int64) *StaleNaNSeriesChunkIterator {
	return &StaleNaNSeriesChunkIterator{
		i: -1,
		t: t,
	}
}

// At returns the current timestamp/value pair if the value is a float.
// Always returns the staleNaN value for the specified timestamp.
// [chunkenc.Iterator] interface implementation.
//
//nolint:gocritic // unnamedResult not needed
func (i *StaleNaNSeriesChunkIterator) At() (int64, float64) {
	return i.t, floatStaleNaN
}

// AtFloatHistogram returns the current timestamp/value pair if the value is a histogram with floating-point counts.
// [chunkenc.Iterator] interface implementation.
func (*StaleNaNSeriesChunkIterator) AtFloatHistogram(*histogram.FloatHistogram) (int64, *histogram.FloatHistogram) {
	return 0, nil
}

// AtHistogram returns the current timestamp/value pair if the value is a histogram with integer counts.
// [chunkenc.Iterator] interface implementation.
func (*StaleNaNSeriesChunkIterator) AtHistogram(*histogram.Histogram) (int64, *histogram.Histogram) {
	return 0, nil
}

// AtT returns the current timestamp.
// [chunkenc.Iterator] interface implementation.
func (i *StaleNaNSeriesChunkIterator) AtT() int64 {
	return i.t
}

// Err returns the current error. Always nil.
// [chunkenc.Iterator] interface implementation.
func (*StaleNaNSeriesChunkIterator) Err() error {
	return nil
}

// Next advances the iterator by one and returns the type of the value.
// [chunkenc.Iterator] interface implementation.
func (i *StaleNaNSeriesChunkIterator) Next() chunkenc.ValueType {
	if i.i < 1 {
		i.i++
	}

	return i.valueType()
}

// ResetTo reset state to timestamp.
func (i *StaleNaNSeriesChunkIterator) ResetTo(t int64) {
	i.i = -1
	i.t = t
}

// Seek advances the iterator forward to the first sample with a timestamp equal or greater than t.
// [chunkenc.Iterator] interface implementation.
func (i *StaleNaNSeriesChunkIterator) Seek(t int64) chunkenc.ValueType {
	if i.valueType() == chunkenc.ValFloat && i.t >= t {
		return chunkenc.ValFloat
	}

	if i.Next() == chunkenc.ValNone {
		return chunkenc.ValNone
	}

	if i.t >= t {
		return chunkenc.ValFloat
	}

	return chunkenc.ValNone
}

// valueType returns the type of the value at the current position.
func (i *StaleNaNSeriesChunkIterator) valueType() chunkenc.ValueType {
	if i.i == 0 {
		return chunkenc.ValFloat
	}

	return chunkenc.ValNone
}
