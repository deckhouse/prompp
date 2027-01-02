package querier

import (
	"github.com/prometheus/prometheus/model/histogram"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
	"github.com/prometheus/prometheus/util/annotations"
	"github.com/prometheus/prometheus/util/instantbuf"
)

//
// InstantSeriesSet
//

// NewInstantSeriesSlice creates InstantSeries slice and sets default timestamp to each series.
func NewInstantSeriesSlice(size int, defaultTimestamp int64) []InstantSeries {
	return initializeInstantSlots(make([]InstantSeries, size), defaultTimestamp)
}

// A wide selector allocates one C++-writable row per match on each shard.
// Under stringlabels these idle arrays retain at most 5 MiB (131072 × 40).
// They must remain valid until both delayed native writes and all borrowed
// InstantFloatBatch readers have finished, even on cancellation.
var instantSlots = instantbuf.New[InstantSeries](1 << 17)

func initializeInstantSlots(seriesSlice []InstantSeries, defaultTimestamp int64) []InstantSeries {
	// The native lookup can leave a matched ID without a sample. Zero
	// is a valid timestamp, so even a cleared pool buffer needs the
	// caller's missing marker in every slot. Compact by that marker
	// only, leaving float values, including stale NaNs, untouched.
	for i := range seriesSlice {
		seriesSlice[i].Timestamp = defaultTimestamp
	}
	return seriesSlice
}

// InstantSeriesSet iterates over the populated slots of a shard's instant query.
type InstantSeriesSet struct {
	labelCursor     labelBatchCursor
	nextSeriesIndex int
	instantSeries   []InstantSeries
	needsLabels     bool
	ownsSlots       bool // private query buffers only, never caller-supplied slices

	// preparedUntil is the end of the prefix whose rows already own labels.
	preparedUntil int
}

// Called by QueryResults only at Close. Next can expose pointers to the
// series themselves via At, so even one successful Next excludes this set.
// RowLabels returns an immutable Go label value detached from the slots.
// Copies owned by published plans therefore survive clearing this array.
func (ss *InstantSeriesSet) releaseSlots() {
	if !ss.ownsSlots || ss.nextSeriesIndex != 0 || ss.needsLabels {
		return
	}
	rows := ss.instantSeries
	ss.instantSeries = nil
	ss.ownsSlots = false
	instantSlots.Put(rows)
}

// NewInstantSeriesSet takes ownership of the sample slots after the native query has finished.
// The slots must contain the snapshot IDs written by the query.
func NewInstantSeriesSet(
	instantSeries []InstantSeries,
	snapshot *cppbridge.LabelSetSnapshot,
	valueNotFoundTimestampValue int64,
) *InstantSeriesSet {
	set := &InstantSeriesSet{instantSeries: instantSeries}
	set.prepareLabels(snapshot, valueNotFoundTimestampValue, len(instantSeries))

	return set
}

// At returns full series. Returned series should be iterable even after Next is called.
func (ss *InstantSeriesSet) At() storage.Series {
	return &ss.instantSeries[ss.nextSeriesIndex-1]
}

// Err returns the error that stopped iteration, if any.
func (ss *InstantSeriesSet) Err() error {
	return ss.labelCursor.err
}

// Next return true if exist there is a next series and false otherwise.
func (ss *InstantSeriesSet) Next() bool {
	index := ss.nextSeriesIndex
	if index >= len(ss.instantSeries) || ss.labelCursor.err != nil {
		return false
	}

	if index >= ss.preparedUntil && !ss.materializeLabels(index) {
		return false
	}

	ss.nextSeriesIndex++

	return true
}

// Warnings a collection of warnings for the whole set.
func (*InstantSeriesSet) Warnings() annotations.Annotations {
	return nil
}

// materializeLabels gives the row at index its labels without advancing the set.
// Rows must be requested in ascending order. It returns false if the labels cannot be loaded.
func (ss *InstantSeriesSet) materializeLabels(index int) bool {
	if !ss.labelCursor.contains(index) {
		ss.loadLabels(index)
		if ss.labelCursor.err != nil {
			return false
		}
	}

	ss.instantSeries[index].LabelSet = ss.labelCursor.at(index)
	ss.preparedUntil = index + 1

	return true
}

// loadLabels reads the next label prefix from populated slots without borrowing the LSS match list.
func (ss *InstantSeriesSet) loadLabels(first int) {
	end := len(ss.instantSeries)
	rows := ss.instantSeries[first:batchEnd(first, end)]
	var ids [denseLabelRows]uint32
	for i := range rows {
		ids[i] = rows[i].SeriesID
	}

	ss.labelCursor.loadIDs(ids[:len(rows)], first, end)
}

// prepareLabels compacts up to maxSeries populated slots in order after the last native write.
func (ss *InstantSeriesSet) prepareLabels(snapshot *cppbridge.LabelSetSnapshot, missingTimestamp int64, maxSeries int) {
	ss.needsLabels = false
	slots := ss.instantSeries
	maxCount := min(maxSeries, len(slots))
	count := 0
	for count < maxCount && slots[count].Timestamp != missingTimestamp {
		count++
	}

	for i := count + 1; i < len(slots) && count < maxCount; i++ {
		if slots[i].Timestamp != missingTimestamp {
			slots[count] = slots[i]
			count++
		}
	}

	if count == 0 {
		ss.instantSeries = nil

		return
	}

	ss.instantSeries = slots[:count]
	ss.labelCursor.snapshot = snapshot
}

//
// InstantSeries
//

// InstantSeries is a instant stream of data points belonging to a metric.
// NOTE: this struct is shared with C++ (entrypoint::types::SampleWithGoLabels):
// the data storage instant query writes Timestamp/Value into it by pointer, so its
// layout must stay in sync with the C++ side. Any field added here must be mirrored
// in SampleWithGoLabels (SeriesID -> series_id_, LabelSet -> go_labels_).
type InstantSeries struct {
	Timestamp int64
	Value     float64
	SeriesID  uint32
	LabelSet  labels.Labels
}

// Iterator is storage.Series interface implementation.
func (s *InstantSeries) Iterator(iterator chunkenc.Iterator) chunkenc.Iterator {
	if i, ok := iterator.(*InstantSeriesChunkIterator); ok {
		i.ResetTo(s.Timestamp, s.Value)
		return i
	}
	return NewInstantSeriesChunkIterator(s.Timestamp, s.Value)
}

// Labels is storage.Series interface implementation.
func (s *InstantSeries) Labels() labels.Labels {
	return s.LabelSet
}

//
// InstantSeriesChunkIterator
//

// InstantSeriesChunkIterator iterates over the samples of a instant time series, that can only get the next value.
type InstantSeriesChunkIterator struct {
	i int
	t int64
	v float64
}

// NewInstantSeriesChunkIterator init new [InstantSeriesChunkIterator].
func NewInstantSeriesChunkIterator(t int64, v float64) *InstantSeriesChunkIterator {
	return &InstantSeriesChunkIterator{
		i: -1,
		t: t,
		v: v,
	}
}

// At returns the current timestamp/value pair if the value is a float.
//

func (i *InstantSeriesChunkIterator) At() (int64, float64) {
	return i.t, i.v
}

// AtFloatHistogram returns the current timestamp/value pair if the value is a histogram with floating-point counts.
func (*InstantSeriesChunkIterator) AtFloatHistogram(_ *histogram.FloatHistogram) (int64, *histogram.FloatHistogram) {
	return 0, nil
}

// AtHistogram returns the current timestamp/value pair if the value is a histogram with integer counts.
func (*InstantSeriesChunkIterator) AtHistogram(_ *histogram.Histogram) (int64, *histogram.Histogram) {
	return 0, nil
}

// AtT returns the current timestamp.
func (i *InstantSeriesChunkIterator) AtT() int64 {
	return i.t
}

// Err returns the current error.
func (*InstantSeriesChunkIterator) Err() error {
	return nil
}

// Next advances the iterator by one and returns the type of the value.
func (i *InstantSeriesChunkIterator) Next() chunkenc.ValueType {
	if i.i < 1 {
		i.i++
	}
	return i.valueType()
}

// ResetTo reset state to timestamp and value.
func (i *InstantSeriesChunkIterator) ResetTo(t int64, v float64) {
	i.i = -1
	i.t = t
	i.v = v
}

// Seek advances the iterator forward to the first sample with a timestamp equal or greater than t.
func (i *InstantSeriesChunkIterator) Seek(t int64) chunkenc.ValueType {
	if i.valueType() == chunkenc.ValFloat && i.t >= t {
		return chunkenc.ValFloat
	}

	for {
		if i.Next() == chunkenc.ValNone {
			return chunkenc.ValNone
		}

		if i.t >= t {
			return chunkenc.ValFloat
		}
	}
}

func (i *InstantSeriesChunkIterator) valueType() chunkenc.ValueType {
	if i.i == 0 {
		return chunkenc.ValFloat
	}

	return chunkenc.ValNone
}
