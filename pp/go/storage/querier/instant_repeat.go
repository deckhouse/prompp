package querier

import (
	"context"
	"slices"

	"github.com/prometheus/prometheus/storage"
)

// Restrict repeated reads to a single active head. In particular, a
// rotated head, block merge or secondary source has different ownership,
// ordering and warning behavior and must keep using Select.
func (q *Querier[TTask, TDataStorage, TLSS, TShard, THead]) activeInstantSource() bool {
	return q.instantSelectCacheEligible
}

// RawInstantReads allows the engine to reuse an unsorted, unlimited instant
// read across aggregate hints. selectInstant and readInstant on this head
// never consult Func, Grouping or By for these reads. If pushdown is added,
// narrow this contract first. Check both receivers: an embedding adapter can
// override Select while implicitly inheriting these capability methods.
func (q *MultiQuerier) RawInstantReads(caller storage.Querier) bool {
	if caller != q || len(q.queriers) != 1 {
		return false
	}
	source := q.queriers[0]
	raw, ok := source.(interface{ rawInstantSource(storage.Querier) bool })
	return ok && raw.rawInstantSource(source)
}

func (q *Querier[TTask, TDataStorage, TLSS, TShard, THead]) rawInstantSource(caller storage.Querier) bool {
	return caller == q && q.activeInstantSource()
}

// RepeatInstantRead is for one synchronous populateSeries walk only. The
// caller supplies an untouched selection of this same querier with identical
// matchers and selection window. Aggregate hints must match too unless
// RawInstantReads permits reuse. Never overlap iteration or Close. The normal
// Select API never memoizes a read across calls or requests.
func (q *MultiQuerier) RepeatInstantRead(ctx context.Context, original storage.SeriesSet) (storage.SeriesSet, bool) {
	if len(q.queriers) != 1 || !storage.WantsInstantBatches(ctx) || ctx.Err() != nil || ctx.Value(instantSelectContextKey{}) != nil {
		return nil, false
	}
	head, ok := q.queriers[0].(interface{ activeInstantSource() bool })
	if !ok || !head.activeInstantSource() {
		return nil, false
	}
	source, ok := original.(*queryResult[storage.Series, struct{}])
	if !ok || !q.ownsRecentRead(source) {
		return nil, false
	}
	// InstantBatches rejects errors, pending loads and touched label
	// cursors. It exposes the complete result, with no pending warnings.
	batches, ok := source.InstantBatches()
	if !ok || len(batches) == 0 {
		return nil, false
	}
	// A fork copies one writable slot per row. Bound that cost across
	// the entire selection so adding more shards cannot multiply it.
	// Validate all shards before allocating the first copy. On refusal
	// the original cursor is intact and the caller can issue Select.
	budget := 65536
	for _, b := range batches {
		if _, ok := b.(*InstantSeriesSet); !ok || b.Rows() > budget {
			return nil, false
		}
		budget -= b.Rows()
	}
	sets := make([]storage.SeriesSet, 0, len(batches))
	for _, b := range batches {
		if ctx.Err() != nil {
			return nil, false
		}
		ss := b.(*InstantSeriesSet)
		// Labels are filled lazily into the same slots used by the native
		// reader. Copy the populated prefix so even a fallback to Next on
		// one side cannot mutate the other's cursor or labels. The snapshot
		// itself is immutable and remains pinned by the original selection.
		fork := &InstantSeriesSet{instantSeries: slices.Clone(ss.instantSeries)}
		fork.labelCursor.snapshot = ss.labelCursor.snapshot
		sets = append(sets, fork)
	}
	return q.results.register(NewConcatShardSeriesSet(sets), struct{}{}), true
}

// A result from a different query can have a different head lifetime.
// Bound this scan even if a caller uses an extremely large expression.
func (q *MultiQuerier) ownsRecentRead(source *queryResult[storage.Series, struct{}]) bool {
	q.results.mu.Lock()
	defer q.results.mu.Unlock()
	cur := q.results.first
	for i := 0; i < 32 && cur != nil; i++ {
		if cur == source {
			return true
		}
		cur = cur.next
	}
	return false
}
