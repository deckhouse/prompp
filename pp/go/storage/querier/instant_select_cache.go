package querier

import (
	"cmp"
	"context"
	"encoding/binary"
	"math/bits"
	"slices"
	"strings"
	"sync"
	"unsafe"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
	"github.com/prometheus/prometheus/util/annotations"
)

const (
	// instantSelectCacheEntries limits the number of distinct keys, including reads in flight.
	instantSelectCacheEntries = 128
	// instantSelectCacheBytes limits the accounted matcher keys, rows and owned labels in a phase.
	instantSelectCacheBytes = 1 << 20
	// instantSelectCancelMask polls cancellation every 256 rows while their labels are materialized.
	instantSelectCancelMask = (1 << 8) - 1
	// instantSelectRowBytes accounts for each row in the cache's compact result slice.
	instantSelectRowBytes = int(unsafe.Sizeof(cachedInstantSeries{}))
	// uvarintPayloadBits is the number of value bits carried by each varint byte.
	uvarintPayloadBits = 7
)

// instantSelectContextKey scopes cache access to queries carrying the phase context.
type instantSelectContextKey struct{}

//
// InstantSelectCache
//

// InstantSelectCache shares successful active-head instant selections within one rule evaluation phase.
// A cache may be used concurrently and must not be copied or reused across phases.
type InstantSelectCache struct {
	mu         sync.Mutex
	entries    map[instantSelectKey]*instantSelectEntry
	bytesUsed  int
	maxEntries int
	maxBytes   int

	// candidates is immutable and shared across ticks; nil admits dynamically generated selectors.
	candidates     map[instantSelectCandidateKey]bool
	evaluationTime int64
}

// NewInstantSelectCache creates an empty cache for one phase of rule evaluation.
func NewInstantSelectCache() *InstantSelectCache {
	return newInstantSelectCacheWithLimits(instantSelectCacheEntries, instantSelectCacheBytes)
}

// NewRepeatedInstantSelectCacheFactory plans admission for static selectors in one rule phase.
// The factory takes the rule evaluation timestamp in milliseconds, after applying the group offset.
// It returns nil when no pair of selectors can share a window on any tick.
func NewRepeatedInstantSelectCacheFactory(selectors []InstantSelectCandidate) func(int64) *InstantSelectCache {
	candidates := planInstantSelectCandidates(selectors)
	if len(candidates) == 0 {
		return nil
	}

	return func(evaluationTime int64) *InstantSelectCache {
		cache := NewInstantSelectCache()
		cache.candidates = candidates
		cache.evaluationTime = evaluationTime

		return cache
	}
}

// newInstantSelectCacheWithLimits lets tests exercise small limits without building large storage fixtures.
func newInstantSelectCacheWithLimits(maxEntries, maxBytes int) *InstantSelectCache {
	return &InstantSelectCache{maxEntries: maxEntries, maxBytes: maxBytes}
}

// Context returns a child context enabling this cache for the main query of one rule.
// Do not use the returned context for template queries.
func (c *InstantSelectCache) Context(ctx context.Context) context.Context {
	return context.WithValue(ctx, instantSelectContextKey{}, c)
}

// acquire returns a completed entry, reserves a new entry for the caller, or returns nil to bypass the cache.
// Waiters cancel independently. A failed reader leaves the key available for another caller to load.
func (c *InstantSelectCache) acquire(
	ctx context.Context,
	key instantSelectKey,
) (entry *instantSelectEntry, producer bool, err error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}

		c.mu.Lock()
		entry := c.entries[key]
		if entry == nil {
			entry = c.reserveEntryLocked(key)
			c.mu.Unlock()

			return entry, entry != nil, nil
		}

		if entry.ready {
			c.mu.Unlock()
			return entry, false, nil
		}

		c.mu.Unlock()

		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-entry.done:
			if entry.ready {
				return entry, false, nil
			}
			if entry.rejected {
				return nil, false, nil
			}
		}
	}
}

// matcherKey returns a cache key only if the matcher set and window end are eligible for admission.
func (c *InstantSelectCache) matcherKey(matchers []*labels.Matcher, headID string, end int64) (string, bool) {
	key, ok := instantSelectMatcherKey(matchers, c.maxBytes-len(headID))
	if ok && c.candidates != nil {
		relativeKey := instantSelectCandidateKey{matchers: key, end: end - c.evaluationTime}
		relative, hasRelative := c.candidates[relativeKey]
		absolute, hasAbsolute := c.candidates[instantSelectCandidateKey{matchers: key, end: end, absolute: true}]
		ok = relative || absolute || (hasRelative && hasAbsolute)
	}

	return key, ok
}

// reserveEntryLocked reserves a new entry and its key bytes. The caller must hold [sync.Mutex].
func (c *InstantSelectCache) reserveEntryLocked(key instantSelectKey) *instantSelectEntry {
	keyBytes := key.bytes()
	if len(c.entries) >= c.maxEntries || keyBytes > c.maxBytes-c.bytesUsed {
		return nil
	}

	if c.entries == nil {
		c.entries = make(map[instantSelectKey]*instantSelectEntry)
	}

	entry := &instantSelectEntry{done: make(chan struct{})}
	c.entries[key] = entry
	c.bytesUsed += keyBytes

	return entry
}

//
// instantSelectKey
//

// instantSelectKey identifies an active head selection after applying the querier bounds and hints.
type instantSelectKey struct {
	headID   string
	matchers string
	instantSelectWindow
}

// bytes counts the variable-sized key storage. The entry cap bounds fixed metadata.
func (k instantSelectKey) bytes() int {
	return len(k.matchers) + len(k.headID)
}

//
// instantSelectWindow
//

// instantSelectWindow holds the effective selection bounds and requested series order.
type instantSelectWindow struct {
	mint, maxt int64
	sortSeries bool
	// maxSeries caps the populated rows kept per shard; zero means no cap.
	// Cacheable selections never set it, see [cacheableInstantSelect].
	maxSeries int
}

//
// InstantSelectCandidate
//

// InstantSelectCandidate identifies a static instant selector for admission planning.
// EndMillis is relative to the rule evaluation timestamp unless Absolute is set.
// All candidates in a phase use the same lookback and series order.
type InstantSelectCandidate struct {
	Matchers  []*labels.Matcher
	EndMillis int64
	Absolute  bool
}

//
// instantSelectCandidateKey
//

// instantSelectCandidateKey identifies a potential window before the rule evaluation timestamp is known.
type instantSelectCandidateKey struct {
	matchers string
	end      int64
	absolute bool
}

//
// instantSelectEntry
//

// instantSelectEntry is immutable after done is closed. Only complete, successful entries stay in the map.
type instantSelectEntry struct {
	done     chan struct{}
	rows     []cachedInstantSeries
	ready    bool
	rejected bool
}

//
// instantSelectLoad
//

// instantSelectLoad owns one in-flight cache reservation and its unpublished payload.
type instantSelectLoad struct {
	cache    *InstantSelectCache
	entry    *instantSelectEntry
	key      instantSelectKey
	reserved int
	rows     []cachedInstantSeries
	ready    bool
	rejected bool
}

// appendShardRows prepares owned labels without advancing the uncached cursor.
func (l *instantSelectLoad) appendShardRows(
	ctx context.Context,
	set *InstantSeriesSet,
	rows []cachedInstantSeries,
) ([]cachedInstantSeries, bool) {
	for i := range set.instantSeries {
		if i&instantSelectCancelMask == 0 && ctx.Err() != nil {
			return nil, false
		}

		// Keep the prepared labels on the original row so that a budget rejection does not decode them again.
		// A label error stays in the set, and the uncached read reports it.
		if i >= set.preparedUntil && !set.materializeLabels(i) {
			// Waiters must not repeat a read that fails.
			l.rejected = true

			return nil, false
		}

		series := &set.instantSeries[i]
		if !l.reserve(instantSelectOwnedLabelBytes(series.LabelSet)) {
			return nil, false
		}

		rows = append(rows, cachedInstantSeries{
			labels:    series.LabelSet,
			timestamp: series.Timestamp,
			value:     series.Value,
		})
	}

	return rows, true
}

// finish publishes a successful read or releases its slot and bytes, including on canceled reads or panics.
func (l *instantSelectLoad) finish(ctx context.Context) {
	c := l.cache
	c.mu.Lock()
	if ctx.Err() == nil && l.ready {
		l.entry.rows = l.rows
		l.entry.ready = true
	} else {
		delete(c.entries, l.key)
		c.bytesUsed -= l.key.bytes() + l.reserved
		// Current waiters should bypass the cache rather than repeat a rejected materialization in series.
		l.entry.rejected = l.rejected
	}

	close(l.entry.done)
	c.mu.Unlock()
}

// materialize copies only populated rows and their labels, without advancing the uncached cursors.
// On budget rejection the producer still returns its existing uncached read.
func (l *instantSelectLoad) materialize(ctx context.Context, sets []storage.SeriesSet) bool {
	c := l.cache
	c.mu.Lock()
	rowLimit := (c.maxBytes - c.bytesUsed) / instantSelectRowBytes
	c.mu.Unlock()

	count, populatedShards, ok := l.measureRows(ctx, sets, rowLimit)
	if !ok {
		return false
	}

	if count > 0 && !l.reserve(count*instantSelectRowBytes) {
		return false
	}

	rows := make([]cachedInstantSeries, 0, count)
	for _, set := range sets {
		shardSet, ok := set.(*InstantSeriesSet)
		if !ok {
			return false
		}

		rows, ok = l.appendShardRows(ctx, shardSet, rows)
		if !ok {
			return false
		}
	}

	if l.key.sortSeries && populatedShards > 1 {
		slices.SortFunc(rows, func(a, b cachedInstantSeries) int { return labels.Compare(a.labels, b.labels) })
	}

	l.rows = rows
	l.ready = true

	return true
}

// measureRows counts populated rows and nonempty shards before allocating the result slice.
func (l *instantSelectLoad) measureRows(
	ctx context.Context,
	sets []storage.SeriesSet,
	rowLimit int,
) (count, populatedShards int, ok bool) {
	for _, set := range sets {
		shardSet, ok := set.(*InstantSeriesSet)
		if !ok || ctx.Err() != nil {
			return 0, 0, false
		}

		// The shard read has already compacted the set to its populated rows.
		if len(shardSet.instantSeries) == 0 {
			continue
		}

		count += len(shardSet.instantSeries)
		if count > rowLimit {
			l.rejected = true
			return 0, 0, false
		}

		populatedShards++
	}

	return count, populatedShards, true
}

// reserve accounts for owned payload before allocating rows or retaining a newly materialized label set.
func (l *instantSelectLoad) reserve(size int) bool {
	c := l.cache
	c.mu.Lock()
	if size > c.maxBytes-c.bytesUsed {
		c.mu.Unlock()
		l.rejected = true

		return false
	}

	c.bytesUsed += size
	c.mu.Unlock()
	l.reserved += size

	return true
}

//
// cachedInstantSeries
//

// cachedInstantSeries holds immutable Go-owned labels and the original sample, with no native or pooled resources.
type cachedInstantSeries struct {
	labels    labels.Labels
	timestamp int64
	value     float64
}

// Iterator returns a new iterator or resets the caller's iterator to the original sample.
func (s *cachedInstantSeries) Iterator(iterator chunkenc.Iterator) chunkenc.Iterator {
	if i, ok := iterator.(*InstantSeriesChunkIterator); ok {
		i.ResetTo(s.timestamp, s.value)
		return i
	}

	return NewInstantSeriesChunkIterator(s.timestamp, s.value)
}

// Labels returns the immutable label set for this row.
func (s *cachedInstantSeries) Labels() labels.Labels {
	return s.labels
}

//
// cachedInstantSeriesSet
//

// cachedInstantSeriesSet has a reader-local cursor over shared immutable rows.
type cachedInstantSeriesSet struct {
	rows []cachedInstantSeries
	next int
}

// At returns the current row, which remains valid after the cursor advances.
func (s *cachedInstantSeriesSet) At() storage.Series {
	return &s.rows[s.next-1]
}

// Err returns nil because only successful reads produce a cached set.
func (*cachedInstantSeriesSet) Err() error {
	return nil
}

// Next advances only this reader's cursor.
func (s *cachedInstantSeriesSet) Next() bool {
	if s.next == len(s.rows) {
		return false
	}

	s.next++

	return true
}

// Warnings returns nil, as the active head instant path produces none.
func (*cachedInstantSeriesSet) Warnings() annotations.Annotations {
	return nil
}

// cacheableInstantSelect excludes hints not supported by a simple instant vector selection.
func cacheableInstantSelect(h *storage.SelectHints) bool {
	// This size check identifies the packed stringlabels representation, selected by
	// !slicelabels && !dedupelabels. In that build, [labels.FromSerialized] aliases a Go-owned
	// label batch. The cache retains every row of a batch, so it can keep the batch after the
	// LSS snapshot is released without another copy, and its byte budget assumes that packed encoding.
	if labels.LabelsStructSize != uint8(unsafe.Sizeof("")) {
		return false
	}

	if h == nil || h.Step != 0 || h.Range != 0 || h.IsSubquery {
		return false
	}

	return h.Limit == 0 && h.ShardCount == 0 && h.ShardIndex == 0 && !h.DisableTrimming
}

// compareInstantSelectMatchers orders the complete matcher triples, not their regexp semantics.
func compareInstantSelectMatchers(a, b *labels.Matcher) int {
	if order := cmp.Compare(a.Name, b.Name); order != 0 {
		return order
	}

	if order := cmp.Compare(a.Type, b.Type); order != 0 {
		return order
	}

	return cmp.Compare(a.Value, b.Value)
}

// instantSelectMatcherKey encodes sorted triples with length-prefixed strings, without changing the input order.
func instantSelectMatcherKey(matchers []*labels.Matcher, maxBytes int) (string, bool) {
	var size int
	for _, m := range matchers {
		if m == nil || m.Type < labels.MatchEqual || m.Type > labels.MatchNotRegexp {
			return "", false
		}

		size += 1 + instantSelectStringBytes(m.Name) + instantSelectStringBytes(m.Value)
		if size > maxBytes {
			return "", false
		}
	}

	if !slices.IsSortedFunc(matchers, compareInstantSelectMatchers) {
		var small [8]*labels.Matcher
		matchers = append(small[:0], matchers...)
		slices.SortFunc(matchers, compareInstantSelectMatchers)
	}

	var key strings.Builder
	var sizeBuf [binary.MaxVarintLen64]byte
	key.Grow(size)
	for _, m := range matchers {
		_ = key.WriteByte(byte(m.Type)) // #nosec G115 -- range checked above.
		_, _ = key.Write(sizeBuf[:binary.PutUvarint(sizeBuf[:], uint64(len(m.Name)))])
		_, _ = key.WriteString(m.Name)
		_, _ = key.Write(sizeBuf[:binary.PutUvarint(sizeBuf[:], uint64(len(m.Value)))])
		_, _ = key.WriteString(m.Value)
	}

	return key.String(), true
}

// instantSelectOwnedLabelBytes counts the owned packed representation without copying it.
func instantSelectOwnedLabelBytes(ls labels.Labels) int {
	var size int
	ls.Range(func(l labels.Label) {
		size += instantSelectStringBytes(l.Name) + instantSelectStringBytes(l.Value)
	})

	return size
}

// instantSelectStringBytes counts a string and the unsigned varint of its length.
func instantSelectStringBytes(s string) int {
	lengthBits := bits.Len(uint(len(s) | 1))
	return len(s) + (lengthBits+uvarintPayloadBits-1)/uvarintPayloadBits
}

// newCachedInstantSeriesSet starts an independent cursor or returns a stateless empty result.
func newCachedInstantSeriesSet(rows []cachedInstantSeries) storage.SeriesSet {
	if len(rows) == 0 {
		return storage.EmptySeriesSet()
	}

	return &cachedInstantSeriesSet{rows: rows}
}

// planInstantSelectCandidates keeps repeated windows and singleton windows that can coincide
// with a window using the other time anchor. True values mark windows repeated with the same anchor.
func planInstantSelectCandidates(selectors []InstantSelectCandidate) map[instantSelectCandidateKey]bool {
	if len(selectors) < 2 {
		return nil
	}

	candidates := make(map[instantSelectCandidateKey]bool, len(selectors))
	anchors := make(map[string]struct{ relative, absolute bool })
	for _, selector := range selectors {
		matchers, ok := instantSelectMatcherKey(selector.Matchers, instantSelectCacheBytes)
		if !ok {
			continue
		}

		key := instantSelectCandidateKey{matchers: matchers, end: selector.EndMillis, absolute: selector.Absolute}
		_, seen := candidates[key]
		candidates[key] = seen

		anchor := anchors[matchers]
		if selector.Absolute {
			anchor.absolute = true
		} else {
			anchor.relative = true
		}

		anchors[matchers] = anchor
	}

	admitted := make(map[instantSelectCandidateKey]bool)
	for key, repeated := range candidates {
		anchor := anchors[key.matchers]
		if repeated || (anchor.relative && anchor.absolute) {
			admitted[key] = repeated
		}
	}

	return admitted
}
