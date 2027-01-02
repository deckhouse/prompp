package storage

import "context"

// RateShardSet describes the *sorted* series stream before its first Next.
// Each batch is one sorted shard of a single head. Cross-shard label sets
// must be distinct. A consumer must reproduce the label-order merge, not
// simply concatenate the batches: floating-point order is observable.
// All ownership, error and fallback guarantees of RangeFloatBatchSet apply.
type RateShardSet interface {
	RateShards() ([]RangeFloatBatch, bool)
}

type rateShardKey struct{}

// WithRateShards allows storage to offer the constituents of a sorted merge.
// Consumers must preserve the order of the original stream.
func WithRateShards(ctx context.Context) context.Context {
	return context.WithValue(ctx, rateShardKey{}, true)
}

// WantsRateShards reports whether the caller can merge a sorted shard view.
func WantsRateShards(ctx context.Context) bool {
	return ctx != nil && ctx.Value(rateShardKey{}) == true
}

// Rules include their transaction head in the query even when no preceding
// rule wrote a matching series. Keep the lazy merge available for normal
// iteration, but permit a read-only look at its untouched inputs. A single
// nonempty native head has exactly the order of its own sorted iteration.
type rateShardMerge struct {
	*lazyGenericSeriesSet
	inputs []genericSeriesSet
}

func lazySeriesMerge(ctx context.Context, inputs []genericSeriesSet, merge genericSeriesMergeFunc) genericSeriesSet {
	s := &lazyGenericSeriesSet{init: func() (genericSeriesSet, bool) {
		set := newGenericMergeSeriesSet(inputs, merge)
		return set, set.Next()
	}}
	if !WantsRateShards(ctx) {
		return s
	}
	return &rateShardMerge{lazyGenericSeriesSet: s, inputs: inputs}
}

func (a *seriesSetAdapter) RateShards() ([]RangeFloatBatch, bool) {
	m, ok := a.genericSeriesSet.(*rateShardMerge)
	if !ok || m.set != nil {
		return nil, false
	}
	var result []RangeFloatBatch
	for _, input := range m.inputs {
		// Secondary/remote wrappers have their own all-or-nothing error
		// policy. Never introspect those, or silently discard warnings.
		primary, ok := input.(*genericSeriesSetAdapter)
		if !ok {
			return nil, false
		}
		if primary.SeriesSet == EmptySeriesSet() {
			continue
		}
		source, ok := primary.SeriesSet.(RateShardSet)
		if !ok {
			return nil, false
		}
		batches, ok := source.RateShards()
		if !ok || (len(result) > 0 && len(batches) > 0) {
			// Multiple populated heads may require chained iterators.
			return nil, false
		}
		if len(batches) > 0 {
			result = batches
		}
	}
	return result, true
}
