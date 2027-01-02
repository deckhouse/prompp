package promql

import (
	"context"
	"math"
	"slices"

	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/util/annotations"
)

// evalAggregation consumes the matrix returned by the operand. A single
// timestamp with one float per row has no cursors to advance or gaps to
// align. In particular max(rate(...)) can reduce the live rates in order
// after rate has handled counter resets, extrapolation and duplicate names.
//
// Validate the entire input before changing a row. A histogram at the very
// end must still reach rangeEvalAgg with all earlier samples intact.
func (ev *evaluator) evalAggregation(ctx context.Context, expr *parser.AggregateExpr, grouping []string, input Matrix, param float64) (Matrix, annotations.Annotations) {
	// Only a top-level instant evaluator receives the Engine's grouping table.
	// Keep range queries and subqueries on the matrix path, even for one step.
	if ev.groupings == nil || ev.startTimestamp != ev.endTimestamp || expr.Without || (expr.Op != parser.SUM && expr.Op != parser.MAX) ||
		!singleFloatRows(input, ev.startTimestamp) {
		return ev.rangeEvalAgg(ctx, expr, grouping, input, param)
	}

	// The operand already charged its samples. Keep the same limit and
	// cancellation checks as the single iteration in rangeEvalAgg.
	if err := contextDone(ctx, "expression evaluation"); err != nil {
		ev.error(err)
	}
	if ev.currentSamples > ev.maxSamples {
		ev.error(ErrTooManySamples(env))
	}
	if len(input) == 0 {
		return nil, nil
	}
	return ev.reduceInstantFloats(ctx, input, grouping, expr.Op), nil
}

func singleFloatRows(rows Matrix, ts int64) bool {
	for i := range rows {
		s := &rows[i]
		if len(s.Floats) != 1 || s.Floats[0].T != ts || len(s.Histograms) != 0 {
			return false
		}
	}
	return true
}

// reduceInstantFloats combines grouping and accumulation in one pass. Each
// new group consumes one slot at the front of the matrix. Its index can
// never exceed the current input position, so unread values stay intact.
func (ev *evaluator) reduceInstantFloats(ctx context.Context, input Matrix, grouping []string, op parser.ItemType) Matrix {
	plan, publish := ev.groupings.lookup(input, grouping)
	hit := plan != nil && publish == nil
	var enh EvalNodeHelper
	var buf []byte
	var groups map[uint64]int
	if !hit && len(grouping) > 0 {
		groups = make(map[uint64]int, min(len(input), 1024))
	}

	var corrections []float64
	n := 0
	for i := range input {
		if i%1024 == 0 {
			if err := contextDone(ctx, "expression evaluation"); err != nil {
				ev.error(err)
			}
		}
		s := &input[i]
		f := s.Floats[0].F
		index := 0
		if hit {
			index = int(plan.group[i])
		} else if groups != nil {
			var key uint64
			key, buf = generateGroupingKey(s.Metric, grouping, false, buf)
			var seen bool
			index, seen = groups[key]
			if !seen {
				index = n
				groups[key] = index
			}
			if publish != nil {
				plan.group[i] = uint16(index) // #nosec G115 -- admitted plans contain at most 16384 rows.
			}
		}
		if index == n {
			// Match aggregation's positional DropName. The timestamp is already
			// correct and we own the point slice in this slot, even when i > n.
			if hit {
				input[n].Metric = plan.output[n]
			} else {
				input[n].Metric = generateGroupingLabels(&enh, s.Metric, false, grouping)
			}
			input[n].Floats[0].F = f
			if op == parser.SUM {
				corrections = append(corrections, 0)
			}
			n++
			continue
		}
		v := &input[index].Floats[0].F
		if op == parser.SUM {
			*v, corrections[index] = kahanSumInc(f, *v, corrections[index])
		} else if *v < f || math.IsNaN(*v) {
			// math.Max would change ties involving signed zero and propagate NaN.
			*v = f
		}
	}
	if publish != nil {
		publish.store(plan, input[:n])
	}
	for i, correction := range corrections {
		// Apply even a zero correction to preserve SUM's signed-zero behavior.
		input[i].Floats[0].F += correction
	}

	// The caller now owns the prefix. Only the discarded suffix goes back
	// to the pools. Avoid retaining a large matrix for a tiny result.
	for i := n; i < len(input); i++ {
		putFPointSlice(input[i].Floats)
		putHPointSlice(input[i].Histograms)
	}
	if err := contextDone(ctx, "expression evaluation"); err != nil {
		ev.error(err)
	}
	if n < cap(input)/4 {
		return slices.Clone(input[:n])
	}
	clear(input[n:])
	return input[:n]
}
