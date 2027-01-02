package querier

import (
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/storage"
)

// Domain identifies the snapshot that assigned the native series IDs.
func (ss *InstantSeriesSet) Domain() *byte {
	if ss.labelCursor.snapshot == nil {
		return nil
	}
	return ss.labelCursor.snapshot.LabelDomain()
}

// Rows reports the populated prefix after the last native write.
func (ss *InstantSeriesSet) Rows() int { return len(ss.instantSeries) }

// Row reads one current sample without decoding the label set.
func (ss *InstantSeriesSet) Row(i int) (uint32, int64, float64) {
	v := &ss.instantSeries[i]
	return v.SeriesID, v.Timestamp, v.Value
}

// RowLabels serves the cold path. A layout hit needs only IDs and current
// samples, so materialize packed labels only on a miss. This avoids
// decoding the same strings for every new evaluation timestamp.
func (ss *InstantSeriesSet) RowLabels(i int) (labels.Labels, error) {
	// A consumer can inspect sparse positions in ascending order, then
	// fall back to Next. Keep the entire prefix valid for that fallback.
	for ss.preparedUntil <= i {
		if !ss.materializeLabels(ss.preparedUntil) {
			return labels.Labels{}, ss.Err()
		}
	}
	return ss.instantSeries[i].LabelSet, nil
}

// InstantBatches offers the complete result before either cursor advances.
func (ss *InstantSeriesSet) InstantBatches() ([]storage.InstantFloatBatch, bool) {
	return ss.addInstantBatch(nil)
}

func (ss *InstantSeriesSet) addInstantBatch(out []storage.InstantFloatBatch) ([]storage.InstantFloatBatch, bool) {
	if ss.nextSeriesIndex != 0 || ss.preparedUntil != 0 || ss.Err() != nil || ss.needsLabels {
		return nil, false
	}
	if len(ss.instantSeries) == 0 {
		return out, true
	}
	if ss.Domain() == nil {
		return nil, false
	}
	return append(out, ss), true
}

func (s *concatShardSeriesSet) InstantBatches() ([]storage.InstantFloatBatch, bool) {
	if s.currentSet != nil || len(s.sets) == 0 {
		return nil, false
	}
	// An optimized consumer must see the whole concatenation in shard
	// order. Inspect the children without calling Next, so a later
	// ineligible shard can send the entire read back to normal iteration
	// without dropping an already inspected prefix.
	out := make([]storage.InstantFloatBatch, 0, len(s.sets))
	for _, set := range s.sets {
		ss, ok := set.(*InstantSeriesSet)
		if !ok {
			return nil, false
		}
		out, ok = ss.addInstantBatch(out)
		if !ok {
			return nil, false
		}
	}
	return out, true
}

func (r *queryResult[T, R]) InstantBatches() ([]storage.InstantFloatBatch, bool) {
	if b, ok := r.set.(storage.InstantBatchSet); ok {
		return b.InstantBatches()
	}
	return nil, false
}
