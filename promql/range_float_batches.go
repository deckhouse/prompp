package promql

import (
	"context"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

// One-step rate requests over thousands of counters used to allocate one
// Series per counter, grow a second []Series interface slice and decode every
// label string again on refresh. Walk the fresh chunk refs in their native
// order, borrowing just the immutable labels from the existing bounded LRU.
// No values, timestamps, iterators or serialized buffers enter that LRU.
type rangeFloatCursor struct {
	batches []storage.RangeFloatBatch
	metrics []labels.Labels
	first   int
}

func (r *rangeFloatCursor) next(i int, it chunkenc.Iterator) (labels.Labels, chunkenc.Iterator) {
	if i-r.first == r.batches[0].Rows() {
		r.first = i
		r.batches = r.batches[1:]
	}
	return r.metrics[i], r.batches[0].Iterator(i-r.first, it)
}

func (ev *evaluator) rangeFloatCursor(ctx context.Context, sel *parser.VectorSelector) *rangeFloatCursor {
	if !packedPlanLabels || sel.Series != nil || sel.SkipHistogramBuckets || ctx.Err() != nil {
		return nil
	}
	source, ok := sel.UnexpandedSeriesSet.(storage.RangeFloatBatchSet)
	if !ok {
		return nil
	}
	bs, ok := source.RangeFloatBatches()
	if !ok || len(bs) == 0 {
		return nil
	}
	n := 0
	for _, b := range bs {
		if b.Domain() == nil || b.Rows() < 1 || b.Rows() > 65536-n {
			return nil
		}
		n += b.Rows()
	}
	if n < 64 {
		return nil
	}
	end := bs[len(bs)-1]
	key := layoutKey{firstDomain: bs[0].Domain(), first: bs[0].SeriesID(0), last: end.SeriesID(end.Rows() - 1), n: n}
	p := ev.layouts.lookup(key)
	// Even a stable number of rows with identical edge IDs does not imply
	// the same membership. Growth, churn and shard boundaries must all be
	// checked before using a single label from a previous query.
	if p != nil && p.matchesRange(ctx, bs) {
		ev.layouts.hits.Add(1)
	} else {
		if ctx.Err() != nil {
			return nil
		}
		ev.layouts.misses.Add(1)
		p = makeRangeLabelLayout(ctx, key, bs)
		if p == nil || ctx.Err() != nil {
			return nil
		}
		ev.layouts.publish(p)
	}
	return &rangeFloatCursor{batches: bs, metrics: p.metrics}
}

func (p *instantLayout) matchesRange(ctx context.Context, bs []storage.RangeFloatBatch) bool {
	if len(p.shards) != len(bs) {
		return false
	}
	pos := 0
	for i, b := range bs {
		if p.shards[i] != (layoutShard{b.Domain(), b.Rows()}) {
			return false
		}
		for j := 0; j < b.Rows(); j++ {
			if (j&255 == 0 && ctx.Err() != nil) || p.ids[pos] != b.SeriesID(j) {
				return false
			}
			pos++
		}
	}
	return true
}

// This is exactly the ungrouped instant layout: the identity is per
// snapshot and ID, independent of both the selected window and its values.
// Keep the accounting identical to makeInstantLayout's packed-label case.
func makeRangeLabelLayout(ctx context.Context, k layoutKey, bs []storage.RangeFloatBatch) *instantLayout {
	p := &instantLayout{key: k, shards: make([]layoutShard, len(bs)), ids: make([]uint32, 0, k.n), metrics: make([]labels.Labels, 0, k.n)}
	p.cost = 512 + len(bs)*24 + k.n*24
	for i, b := range bs {
		p.shards[i] = layoutShard{b.Domain(), b.Rows()}
		for j := 0; j < b.Rows(); j++ {
			if j&255 == 0 && ctx.Err() != nil {
				return nil
			}
			m, err := b.RowLabels(j)
			if err != nil {
				return nil
			}
			raw, rest := instantProjection(m, nil, nil, false)
			p.cost += len(raw) + len(rest) + 16
			p.metrics = append(p.metrics, m)
			p.ids = append(p.ids, b.SeriesID(j))
		}
	}
	return p
}
