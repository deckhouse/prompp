package querier

import (
	"slices"

	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/util/annotations"
)

// NewMergeShardSeriesSet prefetches one entry from every shard. For a
// range SeriesSet this already allocates storage for all Series and advances
// the label cursor. Delay the prefetch for an opted-in sorted rate query.
// Fall back to the exact same merger on the first ordinary Next.
type deferredRateShards struct {
	shards []storage.SeriesSet
	merged storage.SeriesSet
}

func newDeferredRateShards(sets []storage.SeriesSet) *deferredRateShards {
	// The request's outer slice is pooled by selectRange.
	return &deferredRateShards{shards: slices.Clone(sets)}
}

func (s *deferredRateShards) Next() bool {
	if s.merged == nil {
		s.merged = NewMergeShardSeriesSet(s.shards)
		s.shards = nil
	}
	return s.merged.Next()
}

func (s *deferredRateShards) At() storage.Series {
	if s.merged == nil {
		return nil
	}
	return s.merged.At()
}

func (s *deferredRateShards) Err() error {
	if s.merged == nil {
		return nil
	}
	return s.merged.Err()
}

func (s *deferredRateShards) Warnings() annotations.Annotations {
	if s.merged == nil {
		return nil
	}
	return s.merged.Warnings()
}

func (s *deferredRateShards) RateShards() ([]storage.RangeFloatBatch, bool) {
	if s.merged != nil || len(s.shards) == 0 {
		return nil, false
	}
	out := make([]storage.RangeFloatBatch, 0, len(s.shards))
	for _, set := range s.shards {
		if set == storage.EmptySeriesSet() {
			continue
		}
		b, ok := set.(*SeriesSet)
		if !ok {
			return nil, false
		}
		out, ok = b.addRangeFloatBatch(out)
		if !ok {
			return nil, false
		}
	}
	return out, true
}

// One head can have both an owning queryResult and a MultiQuerier wrapper.
// Close clears set on each wrapper, preventing access after release.
func (r *queryResult[T, R]) RateShards() ([]storage.RangeFloatBatch, bool) {
	if source, ok := r.set.(storage.RateShardSet); ok {
		return source.RateShards()
	}
	return nil, false
}

// RateShards exposes only a sorted Select result. Its serialized chunk
// uses the same ordered float-only ChunkIterator as ordinary Series.Next.
func (*rangeFloatBatch) PromPPOrderedFloats() bool { return true }
