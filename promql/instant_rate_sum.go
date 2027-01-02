package promql

import (
	"context"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

// A rule can reduce hundreds of thousands of counters to one row. Expanding
// every Series, materializing a rate Vector and hashing every projected label
// set on every run is unnecessary when the input identities are unchanged.
// Store only the merge order and grouping. The ordinary bounded layout LRU
// owns the projected labels and ID arrays. No time, value, iterator, native
// pointer or rule result is shared across evaluations.
type rateLayout struct {
	order []rateLocation
}

type rateLocation struct {
	shard, row, group uint32
}

const (
	rateDropName uint8 = iota + 1
	rateKeepName
	orderedGauge
	// A RangeFloatBatchSet concatenates its batches. It must never
	// reuse a layout that merges the same shard IDs in label order.
	rateMaxConcat
)

// Advertise the optional view only for an instant SUM directly above a
// rate/increase matrix selector. MAX uses batches already offered by
// the ordinary selection, so it must not request a sorted shard view.
func canPlanRateSum(path []parser.Node) bool {
	n := len(path)
	if n < 3 {
		return false
	}
	_, matrix := path[n-1].(*parser.MatrixSelector)
	call, ok := path[n-2].(*parser.Call)
	if !matrix || !ok || (call.Func.Name != "rate" && call.Func.Name != "increase") {
		return false
	}
	sum, ok := path[n-3].(*parser.AggregateExpr)
	return ok && sum.Op == parser.SUM && canBatchPath(path[:n-2])
}

// instantRateAggregate fuses a single rate evaluation with its parent.
// Both storage views cover the entire selection without consuming Next.
// A declined plan leaves the ordinary evaluator free to produce annotations,
// duplicate label errors and histogram results. MAX accepts only rate over
// a concatenated float selection with immediate metric name removal.
func (ev *evaluator) instantRateAggregate(ctx context.Context, agg *parser.AggregateExpr, grouping []string) (Vector, bool) {
	if !packedPlanLabels || ev.layouts == nil || agg.Without || agg.Param != nil ||
		ev.startTimestamp != ev.endTimestamp || ev.interval <= 0 || ev.startTimestamp+ev.interval <= ev.startTimestamp {
		return nil, false
	}
	call, ok := agg.Expr.(*parser.Call)
	if !ok || (call.Func.Name != "rate" && call.Func.Name != "increase") || len(call.Args) != 1 {
		return nil, false
	}
	ms, ok := call.Args[0].(*parser.MatrixSelector)
	if !ok {
		return nil, false
	}
	sel, ok := ms.VectorSelector.(*parser.VectorSelector)
	if !ok || sel.SkipHistogramBuckets || sel.Timestamp != nil || sel.Series != nil || ctx.Err() != nil {
		return nil, false
	}
	end := ev.startTimestamp - durationMilliseconds(sel.Offset)
	window := durationMilliseconds(ms.Range)
	if window <= 0 || end-window >= end {
		return nil, false
	}
	var mode uint8
	switch agg.Op {
	case parser.SUM:
		mode = rateDropName
		if ev.enableDelayedNameRemoval {
			mode = rateKeepName
		}
	case parser.MAX:
		if ev.enableDelayedNameRemoval || call.Func.Name != "rate" {
			return nil, false
		}
		mode = rateMaxConcat
	default:
		return nil, false
	}
	p, bs := ev.rangeAggregateLayout(ctx, sel, grouping, mode)
	if p == nil {
		return nil, false
	}
	// Range bounds and extrapolation offsets use the same rounding as
	// extrapolatedRate, including negative and sub-millisecond offsets.
	start := ev.startTimestamp - durationMilliseconds(ms.Range+sel.Offset)
	return ev.evaluateRateAggregate(ctx, p, bs, end-window, end, start, ms.Range.Seconds(), call.Func.Name == "rate"), true
}

func makeRateLayout(ctx context.Context, k layoutKey, bs []storage.RangeFloatBatch, grouping []string) *instantLayout {
	type front struct {
		row    int
		metric labels.Labels
	}
	p := &instantLayout{
		key: k, shards: make([]layoutShard, len(bs)), ids: make([]uint32, k.n),
		rate: &rateLayout{order: make([]rateLocation, k.n)},
	}
	// Besides fixed headers and the LRU entry, charge every allocated
	// slot: 4-byte source ID and three uint32s per merged location.
	p.cost = 512 + len(k.names) + 24*len(bs) + 16*k.n
	heads := make([]front, len(bs))
	begin := make([]int, len(bs))
	pos := 0
	for i, b := range bs {
		p.shards[i] = layoutShard{b.Domain(), b.Rows()}
		begin[i] = pos
		pos += b.Rows()
		m, err := b.RowLabels(0)
		if err != nil {
			return nil
		}
		heads[i].metric = m
	}
	var seen map[uint64]struct{}
	if k.rateMode == rateDropName || k.rateMode == rateMaxConcat {
		seen = instantDuplicates.take(k.n, k.n)
		defer instantDuplicates.put(k.n, seen)
	}
	var groups instantIndex
	var enh EvalNodeHelper
	if len(grouping) != 0 {
		groups.ids = instantKeys.take(k.n, min(1024, k.n))
		defer instantKeys.put(k.n, groups.ids)
		// A namespace reduction may collapse 200k counters to 1k labels.
		// Delay the full-size allocation until the output proves dense.
		p.metrics = make([]labels.Labels, 0, min(k.n, 4096))
	} else {
		p.metrics = make([]labels.Labels, 1)
	}
	for i := range k.n {
		if i&255 == 0 && ctx.Err() != nil {
			return nil
		}
		// Choose the next row before dropping __name__. For sorted shards,
		// reproduce mergeShardSeriesSet order exactly. Even a shard-local
		// partial sum could change float64 rounding.
		s := -1
		for j, h := range heads {
			if h.row >= p.shards[j].n {
				continue
			}
			if s < 0 {
				s = j
				if k.rateMode == rateMaxConcat {
					// RangeFloatBatchSet already describes the exact Next
					// order. Finish this batch before consulting the next.
					// Even equal extrema can differ in the sign bit of zero.
					break
				}
				continue
			}
			compare := labels.Compare(h.metric, heads[s].metric)
			if compare == 0 {
				// Cross-shard ties are outside RateShardSet's contract.
				// Do not guess which value a merger would visit first.
				return nil
			}
			if compare < 0 {
				s = j
			}
		}
		h := &heads[s]
		m := h.metric
		name := m.Get(labels.MetricName)
		if k.rateMode != orderedGauge && name != "" && !strings.HasSuffix(name, "_total") && !strings.HasSuffix(name, "_sum") &&
			!strings.HasSuffix(name, "_count") && !strings.HasSuffix(name, "_bucket") {
			// The regular evaluator may emit a non-counter info annotation.
			return nil
		}
		if seen != nil {
			m = m.DropMetricName()
			hash := m.Hash()
			if _, exists := seen[hash]; exists {
				// Even a hash collision must preserve ContainsSameLabelset
				// semantics. Whether both rows survive an empty window is
				// value dependent, so let the regular evaluator decide.
				return nil
			}
			seen[hash] = struct{}{}
		}
		g := 0
		if len(grouping) != 0 {
			key, group, found := groups.lookup(m, grouping, true)
			if !found {
				group = len(p.metrics)
				if group == 4096 && i < 8192 && k.n > 16384 {
					// Avoid repeated growth for near-unique grouping keys.
					// Small reductions keep their original tiny map.
					large := make(map[string]int, k.n)
					maps.Copy(large, groups.ids)
					groups.ids = large
					dense := make([]labels.Labels, group, k.n)
					copy(dense, p.metrics)
					p.metrics = dense
				}
				groups.addGroup(p, &enh, m, grouping, key)
			}
			g = group
		}
		// Store IDs in shard order for a sequential membership check on
		// refresh. The separate location list drives evaluation in merge
		// order, so a hit needs neither another sort nor label comparisons.
		p.ids[begin[s]+h.row] = bs[s].SeriesID(h.row)
		p.rate.order[i] = rateLocation{uint32(s), uint32(h.row), uint32(g)}
		h.row++
		if h.row < p.shards[s].n {
			next, err := bs[s].RowLabels(h.row)
			if err != nil {
				return nil
			}
			h.metric = next
		}
	}
	if len(p.metrics) < cap(p.metrics)/4 {
		p.metrics = slices.Clone(p.metrics)
	}
	p.cost += groups.packed.Cap() + 16*cap(p.metrics)
	return p
}

// evaluateRateAggregate reads fresh samples in the selection's original order.
// Output order follows the first *live* row of each group. Groups with only
// stale points and one-point windows do not claim a result slot.
func (ev *evaluator) evaluateRateAggregate(ctx context.Context, p *instantLayout, bs []storage.RangeFloatBatch,
	mint, maxt, start int64, seconds float64, isRate bool,
) Vector {
	base := ev.currentSamples
	isMax := p.key.rateMode == rateMaxConcat
	type groupState struct {
		slot       int
		correction float64
	}
	var groups []groupState
	if len(p.metrics) != len(p.rate.order) {
		groups = make([]groupState, len(p.metrics))
	}
	var points []FPoint
	var block []scanFloatPoint

	var it chunkenc.Iterator
	out := make(Vector, 0, len(p.metrics))
	for _, loc := range p.rate.order {
		if err := contextDone(ctx, "expression evaluation"); err != nil {
			ev.error(err)
		}
		ev.currentSamples -= len(points)
		it = bs[loc.shard].Iterator(int(loc.row), it)
		points = ev.readInstantFloatWindow(it, mint, maxt, points[:0], &block)
		if len(points) > 0 {
			ev.samplesStats.IncrementSamplesAtStep(0, int64(len(points)))
		}
		if len(points) < 2 {
			continue
		}
		// Fuse only the handoff to SUM or MAX. Each counter needs its own reset
		// detection, sample spacing and extrapolation before grouping.
		// Summing raw points first can hide a reset behind another counter.
		f := extrapolatedFloatRate(points, start, maxt, seconds, true, isRate)
		// Charge the logical intermediate rate vector even though the
		// grouped result is all we materialize. Preserve maxSamples and peak.
		if ev.currentSamples+1 > ev.maxSamples {
			ev.error(ErrTooManySamples(env))
		}
		ev.currentSamples++
		ev.samplesStats.UpdatePeak(ev.currentSamples)
		if groups != nil {
			state := &groups[loc.group]
			if state.slot != 0 {
				v := &out[state.slot-1].F
				if isMax {
					// Match aggregateFloats: a NaN incumbent yields
					// to the next value. Ties keep the first live value.
					if *v < f || math.IsNaN(*v) {
						*v = f
					}
				} else {
					*v, state.correction = kahanSumInc(f, *v, state.correction)
				}
				continue
			}
			state.slot = len(out) + 1
		}
		out = append(out, Sample{Metric: p.metrics[loc.group], T: ev.startTimestamp, F: f, DropName: true})
	}
	ev.currentSamples -= len(points)
	putFPointSlice(points)
	if err := contextDone(ctx, "expression evaluation"); err != nil {
		ev.error(err)
	}
	if !isMax {
		if groups == nil {
			// Singleton SUM still adds a zero correction, including signed zero.
			for i := range out {
				out[i].F += 0
			}
		} else {
			for _, g := range groups {
				if g.slot != 0 {
					out[g.slot-1].F += g.correction
				}
			}
		}
	}
	ev.currentSamples = base + len(out)
	ev.samplesStats.UpdatePeak(ev.currentSamples)
	// The unfused MAX passes an empty rate vector to aggregateFloats,
	// which returns nil. Preserve that distinction for direct Go callers.
	if isMax && len(out) == 0 {
		return nil
	}
	if len(out) < cap(out)/4 {
		return slices.Clone(out)
	}
	return out
}

// rangeAggregateLayout is shared by latest-value and rate aggregations.
// The mode determines the storage contract, name handling and iteration order.
func (ev *evaluator) rangeAggregateLayout(ctx context.Context, sel *parser.VectorSelector, grouping []string, mode uint8) (*instantLayout, []storage.RangeFloatBatch) {
	var bs []storage.RangeFloatBatch
	var ok bool
	if mode == rateMaxConcat {
		source, supported := sel.UnexpandedSeriesSet.(storage.RangeFloatBatchSet)
		if !supported {
			return nil, nil
		}
		bs, ok = source.RangeFloatBatches()
	} else {
		source, supported := sel.UnexpandedSeriesSet.(storage.RateShardSet)
		if !supported {
			return nil, nil
		}
		bs, ok = source.RateShards()
	}
	if !ok || len(bs) == 0 || len(bs) > 8 {
		// The small-head merge below scans the current shard fronts.
		// Keep the heap implementation for wider fanout.
		return nil, nil
	}
	n := 0
	for _, b := range bs {
		ordered, ok := b.(interface{ PromPPOrderedFloats() bool })
		if !ok || !ordered.PromPPOrderedFloats() || b.Domain() == nil || b.Rows() < 1 || b.Rows() > (1<<18)-n {
			return nil, nil
		}
		n += b.Rows()
	}
	if n < 64 {
		return nil, nil
	}
	last := bs[len(bs)-1]
	key := layoutKey{
		firstDomain: bs[0].Domain(), first: bs[0].SeriesID(0), last: last.SeriesID(last.Rows() - 1),
		n: n, grouped: true, names: layoutNames(grouping), rateMode: mode,
	}
	p := ev.layouts.lookup(key)
	// Equal first and last IDs do not prove membership. Validate all IDs,
	// all immutable domain tokens and each shard boundary before any read.
	if p != nil && p.rate != nil && p.matchesRange(ctx, bs) {
		ev.layouts.hits.Add(1)
	} else {
		ev.layouts.misses.Add(1)
		p = makeRateLayout(ctx, key, bs, grouping)
		if p == nil || ctx.Err() != nil {
			return nil, nil
		}
		ev.layouts.publish(p)
	}
	return p, bs
}
