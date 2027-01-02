//go:build !slicelabels && !dedupelabels

package promql

import (
	"fmt"
	"math"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/storage"
)

// Force identical fingerprints and home slots. A disjoint selection in
// the build row must match a contiguous probe, even after a collision.
func TestInstantJoinKeyCollision(t *testing.T) {
	names := []string{"a", "z"}
	build := Vector{{Metric: labels.FromStrings("a", "12", "mid", "noise", "z", "3")}, {Metric: labels.FromStrings("a", "1", "mid", "noise", "z", "23")}, {Metric: labels.FromStrings("a", "1")}}
	idx := newInstantJoinIndex(build, names, true)
	check := func(m labels.Labels, add int) int {
		var v string
		v, idx.key = instantProjection(m, idx.key, names, true)
		return idx.findKey(v, 7, add, true)
	}
	for i, s := range build {
		require.Equal(t, -1, check(s.Metric, i+1))
	}
	require.Equal(t, -1, check(labels.FromStrings("a", "123"), 0))
	require.Equal(t, 1, check(labels.FromStrings("a", "1", "z", "23"), 0))
	require.Equal(t, 2, check(labels.FromStrings("a", "1"), 0))
	require.False(t, idx.repeated)
	require.Equal(t, 1, check(build[1].Metric, 0))
	require.True(t, idx.repeated)
	_, _, ok := compactJoinRows(&parser.VectorMatching{On: true}, names, nil, append(build, build[1]))
	require.False(t, ok)
}

// A fresh window on every plan hit, counter resets, one-point windows,
// an excluded left boundary and a stale marker. Compare bit-for-bit with
// the standard operator, including after an interior ID changes.
func TestInstantRateFreshWindows(t *testing.T) {
	for _, op := range []string{"rate", "increase"} {
		expr, err := parser.ParseExpr("sum by (pod) (" + op + "(counter_total[5s]))")
		require.NoError(t, err)
		agg := expr.(*parser.AggregateExpr)
		call := agg.Expr.(*parser.Call)
		sel := call.Args[0].(*parser.MatrixSelector).VectorSelector.(*parser.VectorSelector)
		b := gaugeFixture{testRangeBatch(80, ""), make([][]FPoint, 80)}
		sel.UnexpandedSeriesSet = gaugeInputs{storage.EmptySeriesSet(), []storage.RangeFloatBatch{b}}
		c := newInstantLayouts(64 << 20)
		for pass := 0; pass < 4; pass++ {
			ev := planEval(c)
			ev.interval = 1
			var live Vector
			if pass == 2 {
				b.ids[42] += 100
			}
			for i := 0; i < 80; i++ {
				pod := strconv.Itoa(i % 9)
				if pass >= 2 && i == 42 {
					pod = "replaced"
				}
				b.metrics[i] = labels.FromStrings("__name__", "counter_total", "id", fmt.Sprintf("%02d", i), "pod", pod)
				a := FPoint{T: 5100, F: float64(i + 1)}
				z := FPoint{T: 10000, F: float64(pass + 2)}
				b.data[i] = []FPoint{{T: 5000, F: 999}, a, {T: 7000, F: math.Float64frombits(value.StaleNaN)}, z}
				if i%11 == 0 {
					b.data[i] = b.data[i][:2]
					continue
				}
				vals := []parser.Value{Matrix{{Metric: b.metrics[i], Floats: []FPoint{a, z}}}}
				v, _ := extrapolatedRate(vals, call.Args, &EvalNodeHelper{Ts: 10000}, true, op == "rate")
				live = append(live, Sample{T: 10000, F: v[0].F, Metric: b.metrics[i].DropMetricName()})
			}
			want := instantAggregateFloats(live, []string{"pod"}, parser.SUM, 10000)
			got, ok := ev.instantRateAggregate(t.Context(), agg, []string{"pod"})
			require.True(t, ok)
			require.Len(t, got, len(want))
			for i, w := range want {
				require.Equal(t, w.Metric, got[i].Metric)
				require.Equal(t, math.Float64bits(w.F), math.Float64bits(got[i].F))
			}
		}
		require.EqualValues(t, 2, c.hits.Load())
		require.EqualValues(t, 2, c.misses.Load())
	}
}
