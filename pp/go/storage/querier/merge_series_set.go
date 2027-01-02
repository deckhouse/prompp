package querier

import (
	"container/heap"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/util/annotations"
)

// mergeShardSeriesSet merges many [storage.SeriesSet] together from different shards.
// Since there are always different series in the shards, there is no need to check them for Equal.
type mergeShardSeriesSet struct {
	result     sampleQueryResult
	heap       seriesSetHeap
	currentSet storage.SeriesSet
	err        error
}

// NewMergeShardSeriesSet returns a implementation of [storage.SeriesSet]
// that merges only many local SeriesSets together.
// The implementation assumes only our shard-local sets are passed in:
//   - always no nil sets;
//   - no warnings;
//   - always sorted output sets;
//   - always no identical label sets across shards.
func NewMergeShardSeriesSet(sets []storage.SeriesSet) storage.SeriesSet {
	if len(sets) == 1 {
		return sets[0]
	}

	s := &mergeShardSeriesSet{
		heap: make(seriesSetHeap, 0, len(sets)),
	}
	for _, set := range sets {
		if set.Next() {
			heap.Push(&s.heap, set)
		} else if err := set.Err(); err != nil {
			return storage.ErrSeriesSet(err)
		}
	}

	return s
}

// NewMergeManyShardSeriesSets merges many [storage.SeriesSet] together from different shards.
// The implementation assumes only our shard-local sets are passed in:
//   - always no nil sets;
//   - no warnings;
//   - always sorted output sets;
//   - always no identical label sets across shards.
func NewMergeManyShardSeriesSets(ssets ...[]storage.SeriesSet) storage.SeriesSet {
	if len(ssets) == 0 {
		return storage.EmptySeriesSet()
	}

	length := 0
	for _, sets := range ssets {
		length += len(sets)
	}

	s := &mergeShardSeriesSet{
		heap: make(seriesSetHeap, 0, length),
	}

	for _, sets := range ssets {
		for _, set := range sets {
			if set.Next() {
				heap.Push(&s.heap, set)
			} else if err := set.Err(); err != nil {
				return storage.ErrSeriesSet(err)
			}
		}
	}

	return s
}

// newShardSeriesSet combines the shard-local sets: a label-ordered merge when sortSeries is set,
// otherwise a plain concatenation that skips the heap comparisons.
func newShardSeriesSet(sets []storage.SeriesSet, sortSeries bool) storage.SeriesSet {
	if sortSeries {
		return NewMergeShardSeriesSet(sets)
	}

	return NewConcatShardSeriesSet(sets)
}

// newManyShardSeriesSets combines several groups of shard-local sets, see [newShardSeriesSet].
func newManyShardSeriesSets(sortSeries bool, ssets ...[]storage.SeriesSet) storage.SeriesSet {
	if sortSeries {
		return NewMergeManyShardSeriesSets(ssets...)
	}

	return NewConcatManyShardSeriesSets(ssets...)
}

// At returns the current [storage.Series], implement [storage.SeriesSet] interface.
func (s *mergeShardSeriesSet) At() storage.Series {
	if s.currentSet == nil {
		return nil
	}

	return s.currentSet.At()
}

// Err returns the shard error that stopped the merge, if any.
func (s *mergeShardSeriesSet) Err() error {
	return s.err
}

// Next advances the iterator by one and returns false if there are no more values,
// implement [storage.SeriesSet] interface.
func (s *mergeShardSeriesSet) Next() bool {
	if s.err != nil {
		return false
	}

	if s.currentSet != nil {
		if s.currentSet.Next() {
			heap.Push(&s.heap, s.currentSet)
		} else if err := s.currentSet.Err(); err != nil {
			s.err = err
			return false
		}
	}

	if len(s.heap) == 0 {
		return false
	}

	// Now, pop items of the heap, and since there are always different series in the shards,
	// there is no need to check them for Equal.
	s.currentSet = heap.Pop(&s.heap).(storage.SeriesSet)

	return true
}

// Warnings returns the warnings of the current SeriesSet, implement [storage.SeriesSet] interface.
// Always returns empty(nil) [annotations.Annotations], because shards should not have any warnings.
func (*mergeShardSeriesSet) Warnings() annotations.Annotations {
	return nil
}

// invalidate drops the prefetched shard sets before the result's buffers are released.
func (s *mergeShardSeriesSet) invalidate() {
	s.heap = nil
	s.currentSet = nil
}

// resultNode returns the ownership node stored in the merged set.
func (s *mergeShardSeriesSet) resultNode() *sampleQueryResult {
	return &s.result
}

//
// seriesSetHeap
//

// seriesSetHeap is a heap of [storage.SeriesSet].
type seriesSetHeap []storage.SeriesSet

// Len returns the length of the heap.
func (h seriesSetHeap) Len() int { return len(h) }

// Less compares the elements with indices i and j.
func (h seriesSetHeap) Less(i, j int) bool {
	return labels.Compare(h[i].At().Labels(), h[j].At().Labels()) < 0
}

// Pop pops the element with the highest priority from the heap.
func (h *seriesSetHeap) Pop() any {
	old := *h
	n := len(old)
	x := old[n-1]
	old[n-1] = nil
	*h = old[0 : n-1]
	return x
}

// Push pushes the element x onto the heap.
func (h *seriesSetHeap) Push(x any) {
	*h = append(*h, x.(storage.SeriesSet))
}

// Swap swaps the elements with indices i and j.
func (h seriesSetHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }

//
// concatShardSeriesSet
//

// concatShardSeriesSet iterates many [storage.SeriesSet] from different shards one after another.
// It is used when the caller does not need the series sorted by labels, so no heap merge is required.
type concatShardSeriesSet struct {
	result     sampleQueryResult
	sets       []storage.SeriesSet
	currentSet storage.SeriesSet
}

// NewConcatShardSeriesSet returns a implementation of [storage.SeriesSet]
// that concatenates many local SeriesSets without ordering them by labels.
// The implementation assumes only our shard-local sets are passed in:
//   - always no nil sets;
//   - no warnings;
//   - always no identical label sets across shards.
//
// The sets slice is copied, so a pooled buffer can be returned right after the call.
func NewConcatShardSeriesSet(sets []storage.SeriesSet) storage.SeriesSet {
	if len(sets) == 1 {
		return sets[0]
	}

	return &concatShardSeriesSet{sets: append(make([]storage.SeriesSet, 0, len(sets)), sets...)}
}

// NewConcatManyShardSeriesSets concatenates several groups of shard-local sets, see [NewConcatShardSeriesSet].
func NewConcatManyShardSeriesSets(ssets ...[]storage.SeriesSet) storage.SeriesSet {
	if len(ssets) == 0 {
		return storage.EmptySeriesSet()
	}

	length := 0
	for _, sets := range ssets {
		length += len(sets)
	}

	s := &concatShardSeriesSet{sets: make([]storage.SeriesSet, 0, length)}
	for _, sets := range ssets {
		s.sets = append(s.sets, sets...)
	}

	return s
}

// At returns the current [storage.Series], implement [storage.SeriesSet] interface.
func (s *concatShardSeriesSet) At() storage.Series {
	if s.currentSet == nil {
		return nil
	}

	return s.currentSet.At()
}

// Err returns the shard error that stopped iteration, if any.
func (s *concatShardSeriesSet) Err() error {
	if s.currentSet == nil {
		return nil
	}

	return s.currentSet.Err()
}

// Next advances the iterator by one and returns false if there are no more values,
// implement [storage.SeriesSet] interface.
func (s *concatShardSeriesSet) Next() bool {
	for {
		if s.currentSet != nil {
			if s.currentSet.Next() {
				return true
			}
			if s.currentSet.Err() != nil {
				return false
			}
		}

		if len(s.sets) == 0 {
			return false
		}

		s.currentSet = s.sets[0]
		s.sets[0] = nil
		s.sets = s.sets[1:]
	}
}

// Warnings returns the warnings of the current SeriesSet, implement [storage.SeriesSet] interface.
// Always returns empty(nil) [annotations.Annotations], because shards should not have any warnings.
func (*concatShardSeriesSet) Warnings() annotations.Annotations {
	return nil
}

// invalidate drops the current and unvisited shard sets before the result's buffers are released.
func (s *concatShardSeriesSet) invalidate() {
	// Only unvisited shards remain in sets. currentSet and any earlier
	// cursor may already have exposed series pointers via At.
	for _, set := range s.sets {
		if shard, ok := set.(*InstantSeriesSet); ok {
			shard.releaseSlots()
		}
	}
	s.sets = nil
	s.currentSet = nil
}

// resultNode returns the ownership node stored in the concatenated set.
func (s *concatShardSeriesSet) resultNode() *sampleQueryResult {
	return &s.result
}

//
// mergeShardChunkSeriesSet
//

// mergeShardChunkSeriesSet merges many [storage.ChunkSeriesSet] together from different shards.
// Since there are always different series in the shards, there is no need to check them for Equal.
type mergeShardChunkSeriesSet struct {
	result     chunkQueryResult
	heap       chunkSeriesSetHeap
	currentSet storage.ChunkSeriesSet
	err        error
}

// NewMergeShardChunkSeriesSet returns a implementation of [storage.ChunkSeriesSet]
// that merges only many local ChunkSeriesSet together.
// The implementation assumes only our shard-local sets are passed in:
//   - always no nil sets;
//   - no warnings;
//   - always sorted output sets;
//   - always no identical label sets across shards.
func NewMergeShardChunkSeriesSet(sets []storage.ChunkSeriesSet) storage.ChunkSeriesSet {
	if len(sets) == 1 {
		return sets[0]
	}

	s := &mergeShardChunkSeriesSet{
		heap: make(chunkSeriesSetHeap, 0, len(sets)),
	}
	for _, set := range sets {
		if set.Next() {
			heap.Push(&s.heap, set)
		} else if err := set.Err(); err != nil {
			return storage.ErrChunkSeriesSet(err)
		}
	}

	return s
}

// At returns the current [storage.ChunkSeries], implement [storage.ChunkSeriesSet] interface.
func (s *mergeShardChunkSeriesSet) At() storage.ChunkSeries {
	if s.currentSet == nil {
		return nil
	}

	return s.currentSet.At()
}

// Err returns the shard error that stopped the merge, if any.
func (s *mergeShardChunkSeriesSet) Err() error {
	return s.err
}

// Next advances the iterator by one and returns false if there are no more values,
// implement [storage.ChunkSeriesSet] interface.
func (s *mergeShardChunkSeriesSet) Next() bool {
	if s.err != nil {
		return false
	}

	if s.currentSet != nil {
		if s.currentSet.Next() {
			heap.Push(&s.heap, s.currentSet)
		} else if err := s.currentSet.Err(); err != nil {
			s.err = err
			return false
		}
	}

	if len(s.heap) == 0 {
		return false
	}

	// Now, pop items of the heap, and since there are always different series in the shards,
	// there is no need to check them for Equal.
	s.currentSet = heap.Pop(&s.heap).(storage.ChunkSeriesSet)

	return true
}

// Warnings returns the warnings of the current [ChunkSeries], implement [storage.ChunkSeriesSet] interface.
// Always returns empty(nil) [annotations.Annotations], because shards should not have any warnings.
func (*mergeShardChunkSeriesSet) Warnings() annotations.Annotations {
	return nil
}

// invalidate drops the prefetched shard sets before the result's recoders are released.
func (s *mergeShardChunkSeriesSet) invalidate() {
	s.heap = nil
	s.currentSet = nil
}

// resultNode returns the ownership node stored in the merged chunk set.
func (s *mergeShardChunkSeriesSet) resultNode() *chunkQueryResult {
	return &s.result
}

//
// chunkSeriesSetHeap
//

// chunkSeriesSetHeap is a heap of [storage.ChunkSeriesSet].
type chunkSeriesSetHeap []storage.ChunkSeriesSet

// Len returns the length of the heap.
func (h chunkSeriesSetHeap) Len() int { return len(h) }

// Less compares the elements with indices i and j.
func (h chunkSeriesSetHeap) Less(i, j int) bool {
	return labels.Compare(h[i].At().Labels(), h[j].At().Labels()) < 0
}

// Pop pops the element with the highest priority from the heap.
func (h *chunkSeriesSetHeap) Pop() any {
	old := *h
	n := len(old)
	x := old[n-1]
	old[n-1] = nil
	*h = old[0 : n-1]
	return x
}

// Push pushes the element x onto the heap.
func (h *chunkSeriesSetHeap) Push(x any) {
	*h = append(*h, x.(storage.ChunkSeriesSet))
}

// Swap swaps the elements with indices i and j.
func (h chunkSeriesSetHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
