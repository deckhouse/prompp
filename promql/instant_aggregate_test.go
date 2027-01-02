package promql

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
)

// Exercise the uncached vector implementation even when the input would
// otherwise qualify for a grouping plan.
func instantAggregateFloats(input Vector, grouping []string, op parser.ItemType, ts int64) Vector {
	return (*instantLayouts)(nil).aggregateFloats(input, grouping, op, ts)
}

// Build a stock single-step input. rangeEvalAgg consumes the point slices.
func instantAggregateReference(tb testing.TB, in Vector, op parser.ItemType, grouping []string, ts int64) Matrix {
	tb.Helper()
	ev := evaluator{startTimestamp: ts, endTimestamp: ts, interval: 1, maxSamples: len(in)}
	m := make(Matrix, len(in))
	for i, s := range in {
		m[i] = Series{Metric: s.Metric, DropName: s.DropName, Floats: append(getFPointSlice(1), FPoint{T: ts, F: s.F})}
	}
	out, w := ev.rangeEvalAgg(context.Background(), &parser.AggregateExpr{Op: op, Grouping: grouping}, grouping, m, 0)
	if len(w) != 0 {
		tb.Fatalf("unexpected warnings: %v", w)
	}
	return out
}

func TestInstantAggregateFloatsMatchesMatrix(t *testing.T) {
	const ts int64 = 12345
	long := strings.Repeat("é", 280)
	labelsByRow := []labels.Labels{
		labels.FromStrings("__name__", "cpu", "name", "vm1", "zone", "a"),
		labels.FromStrings("__name__", "cpu", "name", "vm2", "zone", "a"),
		labels.FromStrings("__name__", "mem", "name", "vm2", "zone", "b"),
		labels.FromStrings("__name__", "mem", "name", "vm3"),
		labels.FromStrings("name", long, "zone", "c"),
		labels.FromStrings("name", "vm4", "zone", ""),
	}
	groups := [][]string{nil, {"name"}, {"zone"}, {"__name__", "zone"}, {"name", "zone"}, {"missing"}}
	maxFloat := math.MaxFloat64
	inf := math.Inf(1)
	nan := math.NaN()
	minusZero := math.Copysign(0, -1)
	for _, values := range [][]float64{
		nil,
		{minusZero},
		{minusZero, 0, minusZero},
		{nan, nan, 2, nan},
		{inf, inf, 42},
		{-inf, -inf, -42},
		{inf, -inf, 0},
		{maxFloat, maxFloat, maxFloat, -maxFloat, -maxFloat, 1},
		{maxFloat, maxFloat, -inf},
		{maxFloat, maxFloat, nan},
		{1e16, 1, -1e16},
		{0, 1, 1e17, 3, 4, 5, 1, -1e17, 2},
		{1, 2, nan, 3, inf, 4, 5, -inf, nan, 7},
	} {
		in := make(Vector, len(values))
		for i, v := range values {
			in[i] = Sample{Metric: labelsByRow[i%len(labelsByRow)], DropName: i%2 == 0, F: v, T: ts}
		}
		for _, grouping := range groups {
			for _, op := range []parser.ItemType{parser.SUM, parser.MIN, parser.MAX, parser.GROUP, parser.COUNT, parser.AVG} {
				want := instantAggregateReference(t, in, op, grouping, ts)
				got := instantAggregateFloats(slices.Clone(in), grouping, op, ts)
				if len(got) != len(want) {
					t.Fatalf("%s by %v for %v: got %d groups, want %d", op, grouping, values, len(got), len(want))
				}
				for i, s := range want {
					g := got[i]
					if !labels.Equal(g.Metric, s.Metric) || g.DropName != s.DropName || g.T != s.Floats[0].T || g.H != nil || math.Float64bits(g.F) != math.Float64bits(s.Floats[0].F) {
						t.Fatalf("%s by %v for %v group %d: got %#v want %#v", op, grouping, values, i, g, s)
					}
					putFPointSlice(s.Floats)
				}
			}
		}
	}
}

// Include materialization of the consumed matrix or vector in each benchmark.
func BenchmarkInstantFloatAggregation(b *testing.B) {
	input := make(Vector, 5000)
	for i := range input {
		input[i] = Sample{T: 1, F: float64(i), Metric: labels.FromStrings("__name__", "cpu_cores", "job", "virtualization", "name", fmt.Sprintf("vm-%d", i), "namespace", fmt.Sprintf("ns-%d", i%25), "node", fmt.Sprintf("node-%d", i%500), "status", "running")}
	}
	for _, tc := range []struct {
		op       parser.ItemType
		grouping []string
	}{
		{parser.MAX, []string{"name", "namespace"}}, {parser.SUM, []string{"namespace"}}, {parser.AVG, nil},
	} {
		b.Run(tc.op.String()+"_"+strings.Join(tc.grouping, "_"), func(b *testing.B) {
			b.Run("matrix", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					result := instantAggregateReference(b, input, tc.op, tc.grouping, 1)
					for _, s := range result {
						putFPointSlice(s.Floats)
					}
				}
			})
			b.Run("vector", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					instantAggregateFloats(slices.Clone(input), tc.grouping, tc.op, 1)
				}
			})
		})
	}
}
