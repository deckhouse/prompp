package promql

import (
	"context"
	"math"

	"github.com/prometheus/prometheus/promql/parser"
)

// The standard step loop revisits every input Series and zeroes the
// histogram-capable group state once per timestamp. For wide matrices
// this churns far more cache lines than the actual float payload. Bucket
// rows once, in original encounter order. One scratch grid is shared by
// all groups of this operator; no query data survives the evaluation.
func (ev *evaluator) reduceFloatGroups(ctx context.Context, op parser.ItemType, in, owners, out Matrix, group []int) bool {
	if ev.layouts == nil || len(in) < 16 || len(out) == 0 || ev.interval <= 0 || ev.startTimestamp >= ev.endTimestamp || ev.currentSamples > ev.maxSamples {
		return false
	}
	switch op {
	case parser.SUM, parser.MIN, parser.MAX, parser.COUNT, parser.GROUP:
	default:
		return false
	}
	width := ev.endTimestamp - ev.startTimestamp
	if width <= 0 || width/ev.interval > 8191 || width/ev.interval < 3 || ev.endTimestamp > math.MaxInt64-ev.interval {
		return false
	}
	steps := int(width/ev.interval) + 1
	// All guards run before transferring a single input allocation. Preserve
	// the original mixed histogram warnings and off-grid iterator semantics.
	for i, s := range in {
		if len(s.Histograms) > 0 || len(s.Floats) == 0 || i&255 == 0 && ctx.Err() != nil {
			return false
		}
		for j, v := range s.Floats {
			if v.T < ev.startTimestamp || v.T > ev.endTimestamp || j > 0 && v.T <= s.Floats[j-1].T {
				return false
			}
			if len(s.Floats) != steps && (v.T-ev.startTimestamp)%ev.interval != 0 {
				return false
			}
			if len(s.Floats) == steps && v.T != ev.startTimestamp+int64(j)*ev.interval {
				return false
			}
		}
	}
	heads := make([]int, len(out))
	next := make([]int, len(in))
	// Prepending backwards retains the exact input order for Kahan sums
	// and equal values (notably +/-0) in MIN and MAX.
	for i := len(in) - 1; i >= 0; i-- {
		g := group[i]
		next[i] = heads[g]
		heads[g] = i + 1
	}
	// Tag each timestamp with its last writer (group index plus one).
	// This avoids clearing the grid between groups. An untouched cell
	// represents a missing sample, even for COUNT. On first use reset
	// the whole cell so a previous group's SUM correction cannot leak.
	type cell struct {
		v, c  float64
		owner int
	}
	var scratch []cell
	for g, first := range heads {
		if g&63 == 0 {
			if err := contextDone(ctx, "expression evaluation"); err != nil {
				ev.error(err)
			}
		}
		dst := &out[g]
		dst.DropName = in[g].DropName // match aggregation's output metadata
		if next[first-1] == 0 {
			// The range evaluator owns and recycles all input point slices. A
			// singleton may transfer its slice to the result, provided the deferred
			// recycler no longer sees it. Never pool a slice while still visible.
			dst.Floats = in[first-1].Floats
			owners[first-1].Floats = nil
			switch op {
			case parser.GROUP, parser.COUNT:
				for j := range dst.Floats {
					dst.Floats[j].F = 1
				}
			case parser.SUM:
				for j := range dst.Floats {
					// The general SUM adds its correction even for one value.
					// Skipping that addition would preserve a negative zero.
					dst.Floats[j].F += 0
				}
			}
			continue
		}
		if scratch == nil {
			scratch = make([]cell, steps)
		}
		for k, rows := first, 0; k != 0; k, rows = next[k-1], rows+1 {
			if rows&127 == 0 {
				if err := contextDone(ctx, "expression evaluation"); err != nil {
					ev.error(err)
				}
			}
			pts := in[k-1].Floats
			for j, p := range pts {
				at := j
				if len(pts) != steps {
					at = int((p.T - ev.startTimestamp) / ev.interval)
				}
				x := &scratch[at]
				if x.owner != g+1 {
					*x = cell{v: p.F, owner: g + 1}
					if op == parser.COUNT || op == parser.GROUP {
						x.v = 1
					}
					continue
				}
				switch op {
				case parser.SUM:
					x.v, x.c = kahanSumInc(p.F, x.v, x.c)
				case parser.COUNT:
					x.v++
				case parser.MAX:
					if x.v < p.F || math.IsNaN(x.v) {
						x.v = p.F
					}
				case parser.MIN:
					if x.v > p.F || math.IsNaN(x.v) {
						x.v = p.F
					}
				}
			}
		}
		dst.Floats = getFPointSlice(steps)
		for j, x := range scratch {
			if x.owner != g+1 {
				continue
			}
			if op == parser.SUM {
				x.v += x.c
			}
			dst.Floats = append(dst.Floats, FPoint{T: ev.startTimestamp + int64(j)*ev.interval, F: x.v})
		}
	}
	return true
}
