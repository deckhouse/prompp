package promql

import (
	"container/list"
	"context"
	"encoding/binary"
	"math"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/storage"
)

// Only advertise batch support where the parent accepts instant vectors.
// Leave subqueries, functions (including timestamp), range selectors,
// offsets evaluated in invariant wrappers and other contexts unchanged.
func canBatchPath(path []parser.Node) bool {
	for _, node := range path {
		switch p := node.(type) {
		case *parser.AggregateExpr:
			if p.Without || p.Param != nil {
				return false
			}
			switch p.Op {
			case parser.MAX, parser.MIN, parser.GROUP, parser.COUNT, parser.SUM, parser.AVG:
			default:
				return false
			}
		case *parser.BinaryExpr, *parser.ParenExpr:
		default:
			return false
		}
	}
	return true
}

type layoutKey struct {
	// A numeric series ID is local to its domain. Keep the token itself
	// alive so its address cannot be reused while this entry exists. The
	// remaining shards are verified against the layout after lookup.
	// Only computed vectors lack a domain. Keep nil reserved for them.
	firstDomain *byte
	first, last uint32
	n           int
	grouped     bool
	// A sorted merge and a concatenation can visit identical IDs in
	// different orders. Name removal affects projection and duplicates.
	rateMode uint8
	names    string
}

type layoutShard struct {
	domain *byte
	n      int
}

// No samples, timestamps, native pointers, selector results or series objects
// are retained. Published entries describe the grouping of an ordered
// sequence of series IDs or, for computed vectors, exact label sets.
type instantLayout struct {
	inputBytes string // Only for computed vectors, indexed by row end offsets in ids.
	rate       *rateLayout
	key        layoutKey
	shards     []layoutShard
	ids        []uint32
	groups     []uint32
	metrics    []labels.Labels
	cost       int
}

type instantLayouts struct {
	mu           sync.Mutex
	lru          list.List
	byKey        map[layoutKey]*list.Element
	used, limit  int
	hits, misses atomic.Uint64
}

func newInstantLayouts(limit int) *instantLayouts {
	return &instantLayouts{limit: limit, byKey: make(map[layoutKey]*list.Element)}
}

func (c *instantLayouts) lookup(k layoutKey) *instantLayout {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.byKey[k]
	if e == nil {
		return nil
	}
	// A reader may still be reducing rows after another goroutine evicts
	// this entry. The lock covers the LRU and its index, not the reader.
	// Published slices must remain immutable and cannot be pooled on eviction.
	c.lru.MoveToFront(e)
	return e.Value.(*instantLayout)
}

func (c *instantLayouts) remove(e *list.Element) {
	p := c.lru.Remove(e).(*instantLayout)
	c.used -= p.cost
	delete(c.byKey, p.key)
}

func (c *instantLayouts) publish(p *instantLayout) {
	if p.cost > c.limit/2 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if old := c.byKey[p.key]; old != nil {
		c.remove(old)
	}
	for c.used+p.cost > c.limit || c.lru.Len() >= 256 {
		c.remove(c.lru.Back())
	}
	c.byKey[p.key] = c.lru.PushFront(p)
	c.used += p.cost
}

func layoutNames(grouping []string) string {
	var buf []byte
	for _, s := range grouping {
		buf = binary.AppendUvarint(buf, uint64(len(s)))
		buf = append(buf, s...)
	}
	return string(buf)
}

// Build the layout in the original order, independently of the samples.
// A cold read can leave labels prepared on the regular cursor. It never
// advances Next, so the normal engine still handles a fallback or error.
func makeInstantLayout(ctx context.Context, k layoutKey, bs []storage.InstantFloatBatch, grouping []string) *instantLayout {
	p := &instantLayout{key: k, shards: make([]layoutShard, len(bs)), ids: make([]uint32, 0, k.n), metrics: make([]labels.Labels, 0, k.n)}
	p.cost = 512 + len(k.names) + len(bs)*24 + k.n*24
	var groups instantIndex
	var enh EvalNodeHelper
	if k.grouped {
		groups.ids = instantKeys.take(k.n, min(k.n, 4096))
		defer instantKeys.put(k.n, groups.ids)
		p.groups = make([]uint32, 0, k.n)
	}
	for i, b := range bs {
		rows := b.Rows()
		// Capture the domain before RowLabels. Native cursors release
		// their snapshot as soon as they prepare the last label batch.
		domain := b.Domain()
		if domain == nil || (i == 0 && domain != k.firstDomain) {
			return nil
		}
		p.shards[i] = layoutShard{domain, rows}
		for j := range rows {
			if j&255 == 0 && ctx.Err() != nil {
				return nil
			}
			id, _, _ := b.Row(j)
			p.ids = append(p.ids, id)
			m, err := b.RowLabels(j)
			if err != nil {
				return nil
			}
			if !k.grouped {
				// The packed representation already has the exact encoded
				// length. Do not serialize the labels just to count the bytes.
				raw, rest := instantProjection(m, nil, nil, false)
				p.cost += len(raw) + len(rest) + 16
				p.metrics = append(p.metrics, m)
				continue
			}
			// Lookup can borrow the visible span. Store only owned bytes
			// for surviving group keys, packed in bounded chunks.
			key, g, ok := groups.lookup(m, grouping, true)
			if !ok {
				g = len(p.metrics)
				key = groups.insert(key, true)
				p.metrics = append(p.metrics, instantGroupingLabels(&enh, m, grouping, key))
				p.cost += len(key) + 16
			}
			p.groups = append(p.groups, uint32(g))
		}
	}
	return p
}

func (ev *evaluator) batchVector(ctx context.Context, sel *parser.VectorSelector, grouping []string, op parser.ItemType) (Vector, bool) {
	if sel.Series != nil || sel.SkipHistogramBuckets || !packedPlanLabels {
		return nil, false
	}
	source, ok := sel.UnexpandedSeriesSet.(storage.InstantBatchSet)
	if !ok {
		return nil, false
	}
	bs, ok := source.InstantBatches()
	if !ok || len(bs) == 0 {
		return nil, false
	}
	// Large grouped head reads used to fall back to one iterator per
	// series just above 64K. A layout owns only IDs, the group mapping and
	// projected keys. Leave full-label reads on the smaller budget. The
	// shared 64 MiB LRU and its per-entry half-budget are unchanged.
	limit := 1 << 16
	if op != 0 {
		limit = 1 << 18
	}
	n := 0
	for _, b := range bs {
		if b.Domain() == nil || b.Rows() < 1 || b.Rows() > limit-n {
			return nil, false
		}
		n += b.Rows()
	}
	// Keep the exact partial accounting and error precedence on the limit path.
	if n < 64 || n > ev.maxSamples-ev.currentSamples {
		return nil, false
	}
	first, _, _ := bs[0].Row(0)
	end := bs[len(bs)-1]
	last, _, _ := end.Row(end.Rows() - 1)
	// A dashboard refresh moves the evaluation time while its labels often
	// stay unchanged. Reuse the grouping work only. Timestamps, values and
	// lookback decisions always come from this read of the head.
	key := layoutKey{firstDomain: bs[0].Domain(), first: first, last: last, n: n, grouped: op != 0, names: layoutNames(grouping)}
	p := ev.layouts.lookup(key)
	ref := ev.startTimestamp - durationMilliseconds(sel.Offset)
	lower := ref - durationMilliseconds(ev.lookbackDelta)
	// On a layout hit we used to walk every row twice: validate IDs,
	// count live rows, then ask for all the same IDs and values again.
	// Validate while reducing into a private vector. Do not account any
	// samples or expose partial output before every token and ID matches.
	var out Vector
	var live int
	if p != nil {
		out, live, ok = p.reduceInstantRows(ctx, bs, op, ev.startTimestamp, ref, lower, false)
	}
	if p == nil || !ok {
		// Preserve the cold path's error order: do not request any labels
		// before ruling out a future timestamp that needs the fallback.
		for _, b := range bs {
			for j := range b.Rows() {
				if j&255 == 0 && ctx.Err() != nil {
					return nil, false
				}
				if _, t, _ := b.Row(j); t > ref {
					return nil, false
				}
			}
		}
		ev.layouts.misses.Add(1)
		p = makeInstantLayout(ctx, key, bs, grouping)
		if p == nil {
			return nil, false
		}
		out, live, ok = p.reduceInstantRows(ctx, bs, op, ev.startTimestamp, ref, lower, true)
		if !ok {
			return nil, false
		}
		ev.layouts.publish(p)
	} else {
		ev.layouts.hits.Add(1)
	}
	// Fusion eliminates the intermediate selector vector, but a query
	// that reduces thousands of live rows to one still pays for all of
	// them in the step statistics. Only the output survives in the parent.
	ev.samplesStats.IncrementSamplesAtStep(0, int64(live))
	ev.samplesStats.UpdatePeak(ev.currentSamples + live)
	ev.currentSamples += len(out)
	return out, true
}

// A lookup key is only a hint. The index can grow or change membership
// without changing first/last IDs. Discard the provisional vector on a
// mismatch, including one on the last shard, and rebuild from fresh labels.
func (p *instantLayout) reduceInstantRows(ctx context.Context, bs []storage.InstantFloatBatch, op parser.ItemType, ts, ref, lower int64, labelsPrepared bool) (Vector, int, bool) {
	if len(p.shards) != len(bs) {
		return nil, 0, false
	}
	out := Vector{}
	var remap []int
	// SUM used to materialize full raw labels and rehash them even
	// when an identical projection had already been validated. Delay
	// allocating correction terms until a group has a second live row.
	// A one-row-per-pod input therefore needs no sum scratch array.
	var correction []float64
	pos, live := 0, 0
	for i, b := range bs {
		rows := b.Rows()
		// Only a fresh plan built on this exact batch can have exhausted
		// its native label cursor. Never accept a missing or mismatched
		// domain on a hit, even if all row IDs would otherwise match.
		domain := b.Domain()
		if p.shards[i].n != rows || (domain != p.shards[i].domain && (!labelsPrepared || domain != nil)) {
			return nil, 0, false
		}
		for j := range rows {
			if j&255 == 0 && ctx.Err() != nil {
				return nil, 0, false
			}
			ix := pos
			pos++
			id, t, v := b.Row(j)
			if p.ids[ix] != id || t > ref {
				return nil, 0, false
			}
			if (t != ref && t <= lower) || value.IsStaleNaN(v) {
				continue
			}
			live++
			if cap(out) == 0 {
				// Avoid allocating the full result for an entirely stale batch.
				// A parent binary or aggregate can immediately recycle a
				// discarded operand. A final result remains caller-owned.
				out = instantVectors.Take(min(len(p.ids)-ix, len(p.metrics)))[:0]
			}
			if op == 0 {
				out = append(out, Sample{Metric: p.metrics[ix], T: ts, F: v})
				continue
			}
			group := int(p.groups[ix])
			// Layout groups are assigned in first-seen order. If a group
			// was invisible at its first occurrence, later groups can arrive
			// before it. Initialize the remapping only at the first gap.
			if remap == nil && group > len(out) {
				remap = make([]int, len(p.metrics))
				for k := range out {
					remap[k] = k + 1
				}
			}
			row := group
			if remap != nil {
				if remap[group] == 0 {
					remap[group] = len(out) + 1
				}
				row = remap[group] - 1
			}
			if row == len(out) {
				if op == parser.COUNT || op == parser.GROUP {
					v = 1
				}
				out = append(out, Sample{Metric: p.metrics[group], T: ts, F: v})
				continue
			}
			x := &out[row].F
			switch op {
			case parser.SUM:
				if correction == nil {
					correction = make([]float64, len(p.metrics))
				}
				*x, correction[row] = kahanSumInc(v, *x, correction[row])
			case parser.COUNT:
				*x++
			case parser.MAX:
				if *x < v || math.IsNaN(*x) {
					*x = v
				}
			case parser.MIN:
				if *x > v || math.IsNaN(*x) {
					*x = v
				}
			}
		}
	}
	if op == parser.SUM {
		for i := range out {
			// Exactly the final addition in aggregateFloats. Even
			// a singleton needs +0 for signed zero and signalling NaN.
			var c float64
			if correction != nil {
				c = correction[i]
			}
			out[i].F += c
		}
	}
	// A sparse result must not retain a full vector after a mass staleness event.
	if len(out) < cap(out)/4 {
		sparse := slices.Clone(out)
		recycleOperand(out, sparse)
		out = sparse
	}
	return out, live, true
}
