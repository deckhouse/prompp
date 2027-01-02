package promql

import (
	"context"
	"slices"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
	"github.com/prometheus/prometheus/util/annotations"
)

// instantOperand transfers ownership of the sample slice to one parent.
// Functions that still produce a matrix, including rate and subqueries,
// cross into the vector path here without re-evaluating their inputs.
func (ev *evaluator) instantOperand(ctx context.Context, expr parser.Expr) (Vector, annotations.Annotations) {
	v, ws := ev.evalNode(ctx, expr, true)
	if vec, ok := v.(Vector); ok {
		return vec, ws
	}
	mat := v.(Matrix)
	out := Vector(instantVectors.Take(len(mat))[:0])
	for _, series := range mat {
		f, h, ok := ev.nextValues(ev.startTimestamp, &series)
		if ok {
			out = append(out, Sample{Metric: series.Metric, T: ev.startTimestamp, F: f, H: h, DropName: series.DropName})
		}
	}
	return out, ws
}

// Read using exactly the same seek, lookback, offset and staleness rules as evalSeries.
func (ev *evaluator) instantSelect(ctx context.Context, e *parser.VectorSelector) Vector {
	ts := ev.startTimestamp
	vec := Vector(instantVectors.Take(len(e.Series))[:0])
	it := storage.NewMemoizedEmptyIterator(durationMilliseconds(ev.lookbackDelta))
	var cursor chunkenc.Iterator
	for _, series := range e.Series {
		if err := contextDone(ctx, "expression evaluation"); err != nil {
			ev.error(err)
		}
		cursor = series.Iterator(cursor)
		it.Reset(cursor)
		metric := series.Labels()
		_, f, h, ok := ev.vectorSelectorSingle(it, e.Offset, ts)
		if !ok {
			continue
		}
		n := 1
		if h != nil {
			point := HPoint{H: h, T: ts}
			n = point.size()
			f = 0
		}
		ev.currentSamples += n
		ev.samplesStats.IncrementSamplesAtStep(0, int64(n))
		if ev.currentSamples > ev.maxSamples {
			ev.error(ErrTooManySamples(env))
		}
		vec = append(vec, Sample{Metric: metric, T: ts, F: f, H: h})
	}
	ev.samplesStats.UpdatePeak(ev.currentSamples)
	return vec
}

// Try storage-backed reductions before instantOperand consumes the set.
// A sorted merge and a latest-value batch offer different ordering and
// iterator guarantees. Each path must decline without exhausting the
// ordinary cursor. An empty vector with ok=true is already a complete
// answer, for example when every selected row has gone stale.
func (ev *evaluator) instantAggregate(ctx context.Context, e *parser.AggregateExpr, grouping []string) (parser.Value, annotations.Annotations) {
	if ev.layouts != nil {
		if e.Op == parser.SUM || e.Op == parser.MAX {
			if vec, ok := ev.instantRateAggregate(ctx, e, grouping); ok {
				return vec, nil
			}
		}
		if sel, ok := e.Expr.(*parser.VectorSelector); ok {
			switch e.Op {
			case parser.MAX, parser.MIN, parser.COUNT, parser.GROUP, parser.SUM:
				if vec, ok := ev.orderedAggregate(ctx, sel, grouping, e.Op); ok {
					return vec, nil
				}
				if vec, ok := ev.batchVector(ctx, sel, grouping, e.Op); ok {
					return vec, nil
				}
			}
		}
	}
	base := ev.currentSamples
	in, ws := ev.instantOperand(ctx, e.Expr)
	if err := contextDone(ctx, "expression evaluation"); err != nil {
		ev.error(err)
	}
	for _, s := range in {
		if s.H != nil {
			// Preserve the standard histogram and mixed-group warning behavior.
			mat, notes := ev.rangeEvalAgg(ctx, e, grouping, instantMatrix(in), 0)
			ev.currentSamples = base + mat.TotalSamples()
			ev.samplesStats.UpdatePeak(ev.currentSamples)
			return mat, ws.Merge(notes)
		}
	}
	out := ev.layouts.aggregateFloats(in, grouping, e.Op, ev.startTimestamp)
	// When thousands of samples collapse into a handful of groups the
	// aggregator detaches its output to avoid retaining the input array.
	recycleOperand(in, out)
	ev.currentSamples = base + len(out)
	ev.samplesStats.UpdatePeak(ev.currentSamples)
	return out, ws
}

func instantMatrix(vec Vector) Matrix {
	mat := make(Matrix, len(vec))
	for i, s := range vec {
		x := &mat[i]
		x.Metric, x.DropName = s.Metric, s.DropName
		if s.H == nil {
			x.Floats = []FPoint{{T: s.T, F: s.F}}
		} else {
			x.Histograms = []HPoint{{T: s.T, H: s.H}}
		}
	}
	return mat
}

// Both operands are private to this operation. Only overwrite the side
// walked in order, and only after the signatures have been built.
func (ev *evaluator) instantBinary(ctx context.Context, e *parser.BinaryExpr, matching *parser.VectorMatching, call func([]parser.Value, [][]EvalSeriesHelper, *EvalNodeHelper) (Vector, annotations.Annotations)) (Vector, annotations.Annotations) {
	base := ev.currentSamples
	left, ws := ev.instantOperand(ctx, e.LHS)
	right, notes := ev.instantOperand(ctx, e.RHS)
	ws.Merge(notes)
	enh := &EvalNodeHelper{Ts: ev.startTimestamp, singleStep: true, enableDelayedNameRemoval: ev.enableDelayedNameRemoval, Out: left[:0]}
	var helpers [][]EvalSeriesHelper
	// Set operators need membership on only one side. Assigning ordinals
	// on both vectors built a union index and two helper slices just to
	// translate the ordinals back to a bitset on the next pass.
	setOp := matching != nil && matching.Card == parser.CardManyToMany && (e.Op == parser.LAND || e.Op == parser.LUNLESS || e.Op == parser.LOR)
	if matching != nil && !setOp {
		helpers, enh.numSigs, enh.uniqueManySide, enh.directRows = instantSignatures(matching, left, right)
		if matching.Card == parser.CardOneToMany {
			enh.Out = right[:0]
		}
	} else if e.LHS.Type() == parser.ValueTypeScalar {
		enh.Out = right[:0]
	}
	if err := contextDone(ctx, "expression evaluation"); err != nil {
		ev.error(err)
	}
	// Preserve the matrix engine's logical peak sample count. It charges
	// one reference per gathered sample, including histogram pointers.
	for _, v := range [2]Vector{left, right} {
		ev.currentSamples += len(v)
		if ev.currentSamples > ev.maxSamples {
			ev.error(ErrTooManySamples(env))
		}
		ev.samplesStats.UpdatePeak(ev.currentSamples)
	}
	var out Vector
	if setOp {
		out = ev.instantSetOp(ctx, e.Op, matching, left, right)
	} else {
		out, notes = call([]parser.Value{left, right}, helpers, enh)
		ws.Merge(notes)
		if enh.directRows {
			// Only direct joins acquired a single scratch helper array.
			// Return it after VectorBinop has finished all lookups.
			for _, rows := range helpers {
				instantRows.Put(rows)
			}
		}
	}
	n := out.TotalSamples()
	ev.currentSamples += n
	ev.samplesStats.UpdatePeak(ev.currentSamples)
	if ev.currentSamples > ev.maxSamples {
		ev.error(ErrTooManySamples(env))
	}
	if !ev.enableDelayedNameRemoval && out.ContainsSameLabelset() {
		ev.errorf("vector cannot contain metrics with the same labelset")
	}
	// rangeEval charges the temporary output as a Vector, then retains
	// a one-step Matrix for the parent. Histograms round differently in
	// those two representations. Keep both charges even when the vector
	// goes straight into a nested expression without building a matrix.
	retained := len(out)
	for i := range out {
		out[i].T = ev.startTimestamp
		if h := out[i].H; h != nil {
			retained += (HPoint{H: h}).size() - 1
		}
	}
	ev.currentSamples = base + retained
	ev.samplesStats.UpdatePeak(ev.currentSamples)
	if len(out) < cap(out)/4 {
		out = slices.Clone(out)
	} else {
		clear(out[len(out):cap(out)])
	}
	// Both operands remain private until every callback and validation
	// has finished. Keep the actual result, even for swapped joins or OR.
	recycleOperand(left, out)
	recycleOperand(right, out)
	return out, ws
}

// Non-set operations can use row indices on the "one" side directly in
// place of opaque signature ordinals. The input on that side is read-only.
// Duplicate keys there take the standard route so that errors and sample
// limits retain their original evaluation order.
func instantSignatures(m *parser.VectorMatching, lhs, rhs Vector) ([][]EvalSeriesHelper, int, bool, bool) {
	names := instantMatchingNames(m)
	if m.Card != parser.CardManyToMany {
		probe, build := lhs, rhs
		if m.Card == parser.CardOneToMany {
			probe, build = rhs, lhs
		}
		if h, unique, ok := instantJoinRows(m, names, probe, build); ok {
			out := [][]EvalSeriesHelper{h, nil}
			if m.Card == parser.CardOneToMany {
				out[0], out[1] = nil, h
			}
			return out, len(build), unique, true
		}
	}
	idx := instantIndex{ids: make(map[string]int, max(len(lhs), len(rhs)))}
	h := make([][]EvalSeriesHelper, 2)
	for k, v := range [2]Vector{lhs, rhs} {
		h[k] = make([]EvalSeriesHelper, len(v))
		for i, s := range v {
			key, id, ok := idx.lookup(s.Metric, names, m.On)
			if !ok {
				id = len(idx.ids)
				idx.insert(key, false)
			}
			h[k][i].sigOrdinal = id
		}
	}
	return h, len(idx.ids), false, false
}

func instantJoinRows(m *parser.VectorMatching, names []string, probe, build Vector) ([]EvalSeriesHelper, bool, bool) {
	if len(probe) == 0 || len(build) == 0 {
		return nil, false, true
	}
	if compactJoinSize(len(build)) {
		return compactJoinRows(m, names, probe, build)
	}
	idx := instantIndex{ids: instantKeys.take(len(build), len(build))}
	defer instantKeys.put(len(build), idx.ids)
	for _, s := range build {
		key, _, ok := idx.lookup(s.Metric, names, m.On)
		if ok {
			return nil, false, false
		}
		idx.insert(key, false)
	}
	rows := instantRows.Take(len(probe))
	var seen []bool
	unique := m.Card != parser.CardOneToOne
	if unique {
		seen = make([]bool, len(build))
	}
	for i, s := range probe {
		_, row, ok := idx.lookup(s.Metric, names, m.On)
		if !ok {
			row = -1
		} else if unique {
			unique = !seen[row]
			seen[row] = true
		}
		rows[i].sigOrdinal = row
	}
	return rows, unique, true
}

func instantMatchingNames(m *parser.VectorMatching) []string {
	names := slices.Clone(m.MatchingLabels)
	if !m.On {
		names = append(names, labels.MetricName)
	}
	slices.Sort(names)
	return names
}

// Preserve the left-to-right output order and every matching sample,
// including repeated matching keys. OR keeps all of lhs plus each rhs
// sample absent from the *original* lhs. Adding probes to the index would
// incorrectly suppress other rhs samples with the same matching labels.
func (ev *evaluator) instantSetOp(ctx context.Context, op parser.ItemType, m *parser.VectorMatching, lhs, rhs Vector) Vector {
	if len(lhs) == 0 || len(rhs) == 0 {
		switch op {
		case parser.LAND:
			return nil
		case parser.LOR:
			return append(lhs, rhs...)
		default:
			return lhs
		}
	}
	build, probe, out := rhs, lhs, lhs[:0]
	if op == parser.LOR {
		build, probe, out = lhs, rhs, lhs
	}
	names := instantMatchingNames(m)
	if compactJoinSize(len(build)) {
		return ev.compactSetOp(ctx, op, m, names, build, probe, out)
	}
	index := instantIndex{ids: instantKeys.take(len(build), len(build))}
	defer instantKeys.put(len(build), index.ids)
	for i, s := range build {
		if i&255 == 0 {
			if err := contextDone(ctx, "expression evaluation"); err != nil {
				ev.error(err)
			}
		}
		key, _, exists := index.lookup(s.Metric, names, m.On)
		if !exists {
			index.insert(key, false)
		}
	}
	for i, s := range probe {
		if i&255 == 0 {
			if err := contextDone(ctx, "expression evaluation"); err != nil {
				ev.error(err)
			}
		}
		if _, _, found := index.lookup(s.Metric, names, m.On); found == (op == parser.LAND) {
			out = append(out, s)
		}
	}
	return out
}
