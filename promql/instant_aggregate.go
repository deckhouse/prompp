package promql

import (
	"math"
	"slices"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
)

// aggregateFloats consumes an exclusively owned float vector in input order.
// The caller has checked the operator and sorted the BY labels. The prefix of
// input is safe to reuse: at most one group is created per sample.
//
// All operators share the same row partition. Keep their original update
// order, floating-point correction and positional DropName. The caller
// accounts for samples. A miss records group IDs during the normal map
// pass. Only the partition and output labels are reusable across calls.
func (c *instantLayouts) aggregateFloats(input Vector, grouping []string, op parser.ItemType, ts int64) Vector {
	if len(input) == 0 {
		return nil
	}
	p, hit := c.reductionLayout(input, grouping)
	var index instantIndex
	if !hit && len(grouping) > 0 {
		// Bound the up-front cost when many samples collapse into very few groups.
		index.ids = instantKeys.take(len(input), min(len(input), 1024))
		defer instantKeys.put(len(input), index.ids)
	}

	var enh EvalNodeHelper
	var sums []instantFloatSum
	// Preserve Kahan correction and count order. Avoid repeated growth
	// only once a SUM or AVG actually needs many distinct accumulators.
	var loan []instantFloatSum
	out := input[:0]
	for row, s := range input {
		i, ok := 0, len(out) != 0
		var metric labels.Labels
		if hit {
			// Validated rows have exactly the original order. Group IDs
			// increase by one on the first occurrence of each group.
			i = int(p.groups[row])
			ok = i < len(out)
			if !ok {
				metric = p.metrics[i]
			}
		} else if len(grouping) > 0 {
			var key string
			key, i, ok = index.lookup(s.Metric, grouping, true)
			if !ok {
				i = len(out)
				metric = index.addGroup(p, &enh, s.Metric, grouping, key)
			}
			if p != nil {
				p.groups[row] = uint32(i)
			}
		}
		if !ok {
			// Match aggregation's DropName handling by output position.
			v := Sample{Metric: metric, T: ts, F: s.F, DropName: input[len(out)].DropName}
			switch op {
			case parser.COUNT, parser.GROUP:
				v.F = 1
			case parser.SUM, parser.AVG:
				if len(sums) == 128 && len(input) >= 512 && len(input) <= 16384 {
					loan = instantSums.Take(len(input))
					copy(loan, sums)
					sums = loan[:len(sums)]
				}
				sums = append(sums, instantFloatSum{count: 1})
			case parser.MAX, parser.MIN:
			default:
				panic("unsupported instant aggregation")
			}
			out = append(out, v)
			continue
		}
		v := &out[i].F
		switch op {
		case parser.MAX:
			if *v < s.F || math.IsNaN(*v) {
				*v = s.F
			}
		case parser.MIN:
			if *v > s.F || math.IsNaN(*v) {
				*v = s.F
			}
		case parser.COUNT:
			*v++
		case parser.SUM:
			*v, sums[i].correction = kahanSumInc(s.F, *v, sums[i].correction)
		case parser.AVG:
			*v = sums[i].addToAverage(*v, s.F)
		}
	}
	for i, g := range sums {
		out[i].F += g.correction
		if op == parser.AVG && !g.incremental {
			out[i].F /= g.count
		}
	}
	if p != nil && !hit {
		p.cost += index.packed.Cap() + 16*cap(p.metrics)
		c.publish(p)
	}
	if loan != nil {
		instantSums.Put(loan)
	}
	// A small result must not pin a large temporary vector in its parent.
	if len(out) < cap(input)/4 {
		return slices.Clone(out)
	}
	clear(input[len(out):])
	return out
}

// Only SUM and AVG need extra state. The sum (or incremental mean) itself
// lives directly in the output sample.
type instantFloatSum struct {
	correction, count float64
	incremental       bool
}

// Match aggregation's compensated AVG, including its overflow fallback.
func (g *instantFloatSum) addToAverage(v, f float64) float64 {
	g.count++
	if !g.incremental {
		sum, c := kahanSumInc(f, v, g.correction)
		if !math.IsInf(sum, 0) {
			g.correction = c
			return sum
		}
		g.incremental = true
		v /= g.count - 1
		g.correction /= g.count - 1
	}
	if math.IsInf(v, 0) && !math.IsNaN(f) && (!math.IsInf(f, 0) || (v > 0) == (f > 0)) {
		return v
	}
	mean := v + g.correction
	v, g.correction = kahanSumInc(f/g.count-mean/g.count, v, g.correction)
	return v
}
