package querier

import (
	"github.com/prometheus/prometheus/model/histogram"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
	"github.com/prometheus/prometheus/util/annotations"
)

//
// InstantSeriesSet
//

// NewInstantSeriesSlice creates InstantSeries slice and sets default timestamp to each series.
func NewInstantSeriesSlice(size int, defaultTimestamp int64) []InstantSeries {
	seriesSlice := make([]InstantSeries, size)
	for i := range seriesSlice {
		seriesSlice[i].Timestamp = defaultTimestamp
	}
	return seriesSlice
}

// InstantSeriesSet iterates over the populated slots of a shard's instant query.
type InstantSeriesSet struct {
	labelSets       cppbridge.SerializedLabelSets
	nextSeriesIndex int
	instantSeries   []InstantSeries
	needsLabels     bool
}

// NewInstantSeriesSet takes ownership of the sample slots after the native query has finished.
// The IDs must be in slot order and remain valid until this function returns.
func NewInstantSeriesSet(
	instantSeries []InstantSeries,
	snapshot *cppbridge.LabelSetSnapshot,
	ids []uint32,
	valueNotFoundTimestampValue int64,
) (*InstantSeriesSet, error) {
	set := &InstantSeriesSet{instantSeries: instantSeries}
	if err := set.packLabels(snapshot, ids, valueNotFoundTimestampValue, len(instantSeries)); err != nil {
		return nil, err
	}

	return set, nil
}

// At returns full series. Returned series should be iterable even after Next is called.
func (ss *InstantSeriesSet) At() storage.Series {
	return &ss.instantSeries[ss.nextSeriesIndex-1]
}

// Err the error that iteration as failed with.
func (*InstantSeriesSet) Err() error {
	return nil
}

// Next return true if exist there is a next series and false otherwise.
func (ss *InstantSeriesSet) Next() bool {
	index := ss.nextSeriesIndex
	if index >= len(ss.instantSeries) {
		return false
	}

	ss.instantSeries[index].LabelSet = labels.FromSerialized(ss.labelSets.At(index))
	ss.nextSeriesIndex++

	return true
}

// Warnings a collection of warnings for the whole set.
func (*InstantSeriesSet) Warnings() annotations.Annotations {
	return nil
}

// packLabels compacts up to maxSeries populated slots in order after the last native write.
func (ss *InstantSeriesSet) packLabels(
	snapshot *cppbridge.LabelSetSnapshot, ids []uint32, missingTimestamp int64, maxSeries int,
) error {
	ss.needsLabels = false
	slots := ss.instantSeries
	maxCount := min(maxSeries, len(slots))
	count := 0
	for count < maxCount && slots[count].Timestamp != missingTimestamp {
		count++
	}

	if count == len(slots) {
		batch, err := snapshot.SerializeLabelSets(ids)
		ss.labelSets = batch

		return err
	}

	prefixCount := count
	for i := prefixCount + 1; i < len(slots) && count < maxCount; i++ {
		if slots[i].Timestamp != missingTimestamp {
			slots[count] = slots[i]
			count++
		}
	}

	if count == 0 {
		ss.instantSeries = nil

		return nil
	}

	ss.instantSeries = slots[:count]
	if count == prefixCount {
		ids = ids[:count]
	} else {
		packedIDs := make([]uint32, count)
		for i := range packedIDs {
			packedIDs[i] = slots[i].SeriesID
		}
		ids = packedIDs
	}

	batch, err := snapshot.SerializeLabelSets(ids)
	ss.labelSets = batch

	return err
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
