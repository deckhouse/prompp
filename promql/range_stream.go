package promql

import (
	"context"
	"math"

	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/promql/parser"
)

// A missing first sample (or just one stale VM) used to force the entire
// dense operator back to vector rebuilding. Match the immutable labels once,
// intersect actual timestamps per pair and compact into the consumed vector's
// storage. All shape, limit and uniqueness checks precede any mutation.
func (ev *evaluator) streamBinary(ctx context.Context, e *parser.BinaryExpr, ms []Matrix, h [][]EvalSeriesHelper, n, base int) (Matrix, bool) {
	if n < 4 || n > 8192 || len(ms) != 2 || e.ReturnBool || ev.interval <= 0 || ev.endTimestamp > math.MaxInt64-ev.interval || ev.endTimestamp-ev.startTimestamp < 0 {
		return nil, false
	}
	flip := e.LHS.Type() == parser.ValueTypeScalar
	scalar := flip || e.RHS.Type() == parser.ValueTypeScalar
	if flip && e.RHS.Type() == parser.ValueTypeScalar {
		return nil, false
	}
	and := e.Op == parser.LAND
	cmp := e.Op.IsComparisonOperator()
	switch e.Op {
	case parser.MUL, parser.DIV, parser.ADD, parser.SUB, parser.LAND:
	default:
		if !scalar || !cmp {
			return nil, false
		}
	}
	if !scalar && (len(h) != 2 || e.VectorMatching == nil || (!and && e.VectorMatching.Card != parser.CardOneToOne) || (and && e.VectorMatching.Card != parser.CardManyToMany)) {
		return nil, false
	}
	vi, other := 0, 1
	if flip {
		vi, other = 1, 0
	}
	left, right := ms[vi], ms[other]
	if len(left) < 16 || len(right) == 0 || scalar && (and || len(right) != 1 || len(right[0].Floats) != n) {
		return nil, false
	}
	// GatherVector charges both inputs, then the result. If the peak could
	// overflow, use that implementation so the error and stats stay identical.
	spare := ev.maxSamples - ev.currentSamples - len(left) - len(right)
	type count struct{ in, out int }
	counts := make([]count, n)
	for k, m := range ms {
		for i, s := range m {
			if i&127 == 0 && ctx.Err() != nil || len(s.Histograms) != 0 || len(s.Floats) == 0 {
				return nil, false
			}
			if k == vi {
				spare -= len(s.Floats)
				if spare < 0 {
					return nil, false
				}
			}
			for j, p := range s.Floats {
				if p.T < ev.startTimestamp || p.T > ev.endTimestamp || j > 0 && p.T <= s.Floats[j-1].T {
					return nil, false
				}
				delta := p.T - ev.startTimestamp
				if delta%ev.interval != 0 {
					return nil, false
				}
				counts[delta/ev.interval].in++
			}
		}
	}
	type pair struct {
		i, j int
		hash uint64
	}
	pairs := make([]pair, 0, len(left))
	// A signature identifies a candidate pair for the entire range. Two
	// series with the same signature might be live at disjoint steps, so
	// a repeated right ID triggers per-step matching. Zero means
	// no right row, i+1 points to a row and -1 marks a consumed arithmetic
	// match. AND only tests membership and can reuse a right row.
	var rhs []int
	if !scalar {
		rhs = make([]int, len(left)+len(right))
		for i, v := range h[1] {
			if rhs[v.sigOrdinal] != 0 {
				return nil, false
			}
			rhs[v.sigOrdinal] = i + 1
		}
	}
	// Avoid reusing any one-to-many match or overlapping projection. The
	// ordinary engine owns duplicate errors and matching across sparse steps.
	result := make(map[uint64]Series, len(left))
	enh := EvalNodeHelper{enableDelayedNameRemoval: ev.enableDelayedNameRemoval}
	for i, x := range left {
		j := 0
		if !scalar {
			id := h[0][i].sigOrdinal
			j = rhs[id] - 1
			if j < -1 {
				return nil, false
			}
			if j < 0 {
				continue
			}
			if !and {
				rhs[id] = -1
			}
		}
		out := Series{Metric: x.Metric, DropName: x.DropName}
		if scalar && !cmp {
			if !ev.enableDelayedNameRemoval {
				out.Metric = x.Metric.DropMetricName()
			}
			out.DropName = true
		} else if !scalar && !and {
			out.Metric = resultMetric(x.Metric, right[j].Metric, e.Op, e.VectorMatching, false, &enh)
			out.DropName = false
		}
		key := out.Metric.Hash()
		if _, dup := result[key]; dup {
			return nil, false
		}
		result[key] = out
		pairs = append(pairs, pair{i, j, key})
	}
	for k, p := range pairs {
		if k&31 == 0 {
			if err := contextDone(ctx, "expression evaluation"); err != nil {
				ev.error(err)
			}
		}
		a, b := left[p.i].Floats, right[p.j].Floats
		// The writer never overtakes the reader. Input storage belongs to this
		// operator. Clear its recycler slot only when transferring the allocation.
		dst := a[:0]
		j := 0
		for _, x := range a {
			for j < len(b) && b[j].T < x.T {
				j++
			}
			if j == len(b) {
				break
			}
			if b[j].T != x.T {
				continue
			}
			if !and {
				l, r := x.F, b[j].F
				if flip {
					l, r = r, l
				}
				f, _, keep, _ := vectorElemBinop(e.Op, l, r, nil, nil)
				if !keep {
					continue
				}
				// A filtering comparison emits the original vector sample.
				// For scalar < vector we swap the inputs to test the predicate,
				// but the scalar must never replace the value in x.
				if !cmp {
					x.F = f
				}
			}
			dst = append(dst, x)
			counts[(x.T-ev.startTimestamp)/ev.interval].out++
		}
		if len(dst) == 0 {
			delete(result, p.hash)
			continue
		}
		row := result[p.hash]
		row.Floats = dst
		result[p.hash] = row
		left[p.i].Floats = nil
	}
	// Reconstruct the step evaluator's peak even though we processed whole
	// series. Results accumulate across steps. Each gathered input vector
	// would be live only for its own step, including unmatched samples.
	for _, c := range counts {
		if err := contextDone(ctx, "expression evaluation"); err != nil {
			ev.error(err)
		}
		ev.currentSamples += c.out
		ev.samplesStats.UpdatePeak(ev.currentSamples + c.in)
	}
	for _, m := range ms {
		for _, s := range m {
			putFPointSlice(s.Floats)
			putHPointSlice(s.Histograms)
		}
	}
	mat := make(Matrix, 0, len(result))
	for _, s := range result {
		mat = append(mat, s)
	}
	ev.currentSamples = base + mat.TotalSamples()
	ev.samplesStats.UpdatePeak(ev.currentSamples)
	return mat, true
}

// Keep the native block and its unread suffix across evaluation steps.
// Only the current (mint, maxt] window contributes to samples and peak.
// The ordinary rate function still computes extrapolation and warnings.
type streamWindow struct {
	r         scanFloatReader
	buf       []scanFloatPoint
	pos, size int
}

func (w *streamWindow) advance(ev *evaluator, mint, maxt int64, pts []FPoint) []FPoint {
	drop := 0
	for drop < len(pts) && pts[drop].T <= mint {
		drop++
	}
	if drop > 0 {
		ev.currentSamples -= drop
		pts = pts[:copy(pts, pts[drop:])]
	}
	for {
		if w.pos == w.size {
			if w.size < len(w.buf) {
				break
			}
			w.size = w.r.PromPPReadFloats(w.buf)
			w.pos = 0
			if w.size == 0 {
				break
			}
		}
		// Leave the first future point in the block for the next step. A stale
		// marker inside a range is skipped individually. Unlike an instant
		// selector, it does not hide earlier points in the same window.
		p := w.buf[w.pos]
		if p.T > maxt {
			break
		}
		w.pos++
		if p.T > mint && !value.IsStaleNaN(p.F) {
			ev.currentSamples++
			if ev.currentSamples > ev.maxSamples {
				ev.error(ErrTooManySamples(env))
			}
			if pts == nil {
				pts = getFPointSlice(16)
			}
			pts = append(pts, FPoint(p))
		}
		if p.T == maxt {
			break
		}
	}
	ev.samplesStats.UpdatePeak(ev.currentSamples)
	return pts
}
