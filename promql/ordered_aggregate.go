package promql

import (
	"context"
	"math"
	"slices"

	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

func wantsOrderedAggregate(path []parser.Node) bool {
	if len(path) == 0 {
		return false
	}
	for _, n := range path[:len(path)-1] {
		switch v := n.(type) {
		case *parser.AggregateExpr, *parser.ParenExpr, *parser.BinaryExpr:
		case *parser.Call:
			if v.Func.Name != "label_replace" && v.Func.Name != "label_join" {
				return false
			}
		default:
			return false
		}
	}
	a, ok := path[len(path)-1].(*parser.AggregateExpr)
	if !ok || a.Without || a.Param != nil {
		return false
	}
	switch a.Op {
	case parser.SUM, parser.COUNT, parser.GROUP, parser.MAX, parser.MIN:
		return true
	}
	return false
}

// A sequential rule sees the group's pending writes and the ordinary head.
// Even a selector with no matching pending writes has to produce globally
// sorted rows. Walking sorted IDs avoids creating Series and hashing their
// projected labels on each evaluation. Keep the exact seek/lookback/stale
// implementation, including the open lookback boundary and error precedence.
// Only the existing float-only single-source contract is eligible.
func (ev *evaluator) orderedAggregate(ctx context.Context, sel *parser.VectorSelector, grouping []string, op parser.ItemType) (Vector, bool) {
	if !packedPlanLabels || sel.Series != nil || sel.Timestamp != nil || sel.SkipHistogramBuckets || ev.layouts == nil ||
		ev.startTimestamp != ev.endTimestamp || ctx.Err() != nil {
		return nil, false
	}
	p, bs := ev.rangeAggregateLayout(ctx, sel, grouping, orderedGauge)
	if p == nil {
		return nil, false
	}
	base := ev.currentSamples
	// A unique grouping needs no accumulator or index, even when a row
	// is stale. Other groups follow first live appearance, not layout order.
	type state struct {
		slot       int
		correction float64
	}
	var groups []state
	if len(p.rate.order) != len(p.metrics) {
		groups = make([]state, len(p.metrics))
	}
	out := make(Vector, 0, len(p.metrics))
	it := storage.NewMemoizedEmptyIterator(durationMilliseconds(ev.lookbackDelta))
	var cursor chunkenc.Iterator
	for _, loc := range p.rate.order {
		if err := contextDone(ctx, "expression evaluation"); err != nil {
			ev.error(err)
		}
		cursor = bs[loc.shard].Iterator(int(loc.row), cursor)
		it.Reset(cursor)
		_, f, _, ok := ev.vectorSelectorSingle(it, sel.Offset, ev.startTimestamp)
		if !ok {
			continue
		}
		ev.currentSamples++
		ev.samplesStats.IncrementSamplesAtStep(0, 1)
		if ev.currentSamples > ev.maxSamples {
			ev.error(ErrTooManySamples(env))
		}
		if groups != nil {
			g := &groups[loc.group]
			if g.slot != 0 {
				v := &out[g.slot-1].F
				switch op {
				case parser.COUNT:
					*v++
				case parser.SUM:
					*v, g.correction = kahanSumInc(f, *v, g.correction)
				case parser.MAX:
					if f > *v || math.IsNaN(*v) {
						*v = f
					}
				case parser.MIN:
					if f < *v || math.IsNaN(*v) {
						*v = f
					}
				}
				continue
			}
			g.slot = len(out) + 1
		}
		if op == parser.COUNT || op == parser.GROUP {
			f = 1
		}
		out = append(out, Sample{Metric: p.metrics[loc.group], T: ev.startTimestamp, F: f})
	}
	ev.samplesStats.UpdatePeak(ev.currentSamples)
	if err := contextDone(ctx, "expression evaluation"); err != nil {
		ev.error(err)
	}
	if op == parser.SUM {
		if groups == nil {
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
	if len(out) < cap(out)/4 {
		return slices.Clone(out), true
	}
	return out, true
}
