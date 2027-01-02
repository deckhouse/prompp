package querier

import (
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

// The shard already coalesces pending data loads. Sharing decoded windows
// across HTTP requests would instead couple lifetimes and miss live writes.
// Keep the native result owned by this query. Give the planner only a private
// label cursor and an ordered read-only view of this result's references.
type rangeFloatBatch struct {
	source *SeriesSet
	domain *byte
	refs   cppbridge.SeriesRefsView
	labels labelBatchCursor
}

func (b *rangeFloatBatch) Domain() *byte         { return b.domain }
func (b *rangeFloatBatch) Rows() int             { return b.refs.Len() }
func (b *rangeFloatBatch) SeriesID(i int) uint32 { return b.refs.At(i).SeriesID }
func (b *rangeFloatBatch) RowLabels(i int) (labels.Labels, error) {
	if !b.labels.contains(i) {
		b.labels.loadRefs(b.refs, i)
		if b.labels.err != nil {
			return labels.Labels{}, b.labels.err
		}
	}
	return b.labels.at(i), nil
}

func (b *rangeFloatBatch) Iterator(i int, reuse chunkenc.Iterator) chunkenc.Iterator {
	// Use the existing Series iterator so bounds, seek and closed-buffer
	// behavior cannot diverge from cursor iteration.
	s := NewSeries(b.source.mint, b.source.maxt, labels.Labels{}, b.source.serializedData, b.refs.At(i).ChunkRef)
	return s.Iterator(reuse)
}

func (s *SeriesSet) addRangeFloatBatch(out []storage.RangeFloatBatch) ([]storage.RangeFloatBatch, bool) {
	if s.series != nil || s.serializedData.IsClosed() || s.labelCursor.snapshot == nil || s.labelCursor.err != nil {
		return nil, false
	}
	refs := s.serializedData.SeriesRefs()
	if refs.Len() == 0 {
		return out, true
	}
	// Give the speculative reader a fresh cursor. Loading the last label
	// batch drops that cursor's snapshot reference. Sharing the cursor
	// would leave a fallback Next unable to restart from the first row.
	// The chunk references still belong to the open selection.
	b := &rangeFloatBatch{
		source: s,
		domain: s.labelCursor.snapshot.LabelDomain(),
		refs:   refs,
		labels: labelBatchCursor{snapshot: s.labelCursor.snapshot},
	}
	return append(out, b), true
}

// RangeFloatBatches lends a separate label cursor while the query is open.
func (s *SeriesSet) RangeFloatBatches() ([]storage.RangeFloatBatch, bool) {
	return s.addRangeFloatBatch(nil)
}

func (s *concatShardSeriesSet) RangeFloatBatches() ([]storage.RangeFloatBatch, bool) {
	if s.currentSet != nil || len(s.sets) == 0 {
		return nil, false
	}
	out := make([]storage.RangeFloatBatch, 0, len(s.sets))
	for _, set := range s.sets {
		// A shard without matching series has neither rows nor a
		// serialized owner. Other set types can still carry warnings.
		if set == storage.EmptySeriesSet() {
			continue
		}
		ss, ok := set.(*SeriesSet)
		if !ok {
			return nil, false
		}
		out, ok = ss.addRangeFloatBatch(out)
		if !ok {
			return nil, false
		}
	}
	return out, true
}

func (r *queryResult[T, R]) RangeFloatBatches() ([]storage.RangeFloatBatch, bool) {
	if b, ok := r.set.(storage.RangeFloatBatchSet); ok {
		return b.RangeFloatBatches()
	}
	return nil, false
}
