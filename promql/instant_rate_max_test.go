//go:build !slicelabels && !dedupelabels

package promql

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/storage"
)

// Shard zero contains odd IDs. A sorted merge would visit even IDs first.
// The reference computes each rate independently and then groups the vector.
func TestInstantRateMaxConcat(t *testing.T) {
	for _, grouping := range [][]string{nil, {"pod"}, {"id"}, {"__name__", "pod"}} {
		expr, err := parser.ParseExpr("max(rate(counter_total[5s] offset 1s))")
		require.NoError(t, err)
		agg := expr.(*parser.AggregateExpr)
		agg.Grouping = grouping
		call := agg.Expr.(*parser.Call)
		sel := call.Args[0].(*parser.MatrixSelector).VectorSelector.(*parser.VectorSelector)
		sel.Offset = time.Second
		a := gaugeFixture{testRangeBatch(40, "odd"), make([][]FPoint, 40)}
		b := gaugeFixture{testRangeBatch(40, "even"), make([][]FPoint, 40)}
		sel.UnexpandedSeriesSet = rangeSetStub{storage.EmptySeriesSet(), []storage.RangeFloatBatch{a, b}}
		layouts := newInstantLayouts(4 << 20)
		for pass := 0; pass < 5; pass++ {
			if pass == 2 {
				b.ids[9] += 100
			}
			if pass == 3 {
				a.domain = new(byte)
			}
			ev := planEval(layouts)
			ev.interval = 1
			var live Vector
			var count int64
			for shard, batch := range []gaugeFixture{a, b} {
				for j := range batch.data {
					id := 2*j + 1 - shard
					pod := strconv.Itoa(id % 7)
					if pass >= 2 && shard == 1 && j == 9 {
						pod = "new"
					}
					batch.metrics[j] = labels.FromStrings("__name__", "counter_total", "id", fmt.Sprintf("%02d", id), "pod", pod)
					x := FPoint{T: 4100, F: float64(id)}
					y := FPoint{T: 9000, F: float64(id%4 + pass)}
					switch id % 13 {
					case 1:
						y.F = math.NaN()
					case 2:
						x.F = 0
						y.F = math.Copysign(0, -1)
					case 3:
						y.F = math.Inf(1)
					}
					batch.data[j] = []FPoint{{T: 4000, F: 99}, x, {T: 6000, F: math.Float64frombits(value.StaleNaN)}, y, {T: 9100, F: 22}}
					count++
					if (id+pass)%9 == 0 || pass == 4 {
						batch.data[j] = batch.data[j][:3]
						continue
					}
					count++
					values := []parser.Value{Matrix{{Metric: batch.metrics[j], Floats: []FPoint{x, y}}}}
					r, _ := extrapolatedRate(values, call.Args, &EvalNodeHelper{Ts: 10000}, true, true)
					live = append(live, Sample{Metric: batch.metrics[j].DropMetricName(), F: r[0].F, T: 10000, DropName: true})
				}
			}
			want := instantAggregateFloats(live, grouping, parser.MAX, 10000)
			got, ok := ev.instantRateAggregate(t.Context(), agg, grouping)
			require.True(t, ok)
			require.Equal(t, count, ev.samplesStats.TotalSamples)
			require.Equal(t, len(want), ev.currentSamples)
			require.Len(t, got, len(want))
			if pass == 4 {
				require.Nil(t, got, "no window has two samples")
			}
			for i, w := range want {
				require.Equal(t, math.Float64bits(w.F), math.Float64bits(got[i].F))
				require.Equal(t, w.Metric, got[i].Metric)
				require.Equal(t, w.T, got[i].T)
				require.Equal(t, w.DropName, got[i].DropName)
			}
		}
		require.EqualValues(t, 2, layouts.hits.Load())
		require.EqualValues(t, 3, layouts.misses.Load())
	}
}

func TestInstantRateMaxFallback(t *testing.T) {
	expr, err := parser.ParseExpr("max(rate(counter_total[5s]))")
	require.NoError(t, err)
	agg := expr.(*parser.AggregateExpr)
	sel := agg.Expr.(*parser.Call).Args[0].(*parser.MatrixSelector).VectorSelector.(*parser.VectorSelector)
	b := gaugeFixture{testRangeBatch(64, "t"), make([][]FPoint, 64)}
	sel.UnexpandedSeriesSet = rangeSelector(b).UnexpandedSeriesSet
	ev := planEval(newInstantLayouts(4 << 20))
	ev.interval = 1
	decline := func(ctx context.Context) {
		v, ok := ev.instantRateAggregate(ctx, agg, nil)
		require.False(t, ok)
		require.Nil(t, v)
		require.Zero(t, ev.currentSamples)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	decline(ctx)
	ev.enableDelayedNameRemoval = true
	decline(t.Context())
	ev.enableDelayedNameRemoval = false
	original := b.metrics[1]
	b.metrics[1] = labels.FromStrings("__name__", "gauge", "id", "x")
	decline(t.Context())
	b.metrics[1] = labels.FromStrings("__name__", "other_total", "id", b.metrics[0].Get("id"))
	decline(t.Context())
	b.metrics[1] = original
	sel.UnexpandedSeriesSet = rangeSelector(b.rangeBatchStub).UnexpandedSeriesSet
	decline(t.Context())
	// A sorted-only source must never be treated as a concatenation.
	sel.UnexpandedSeriesSet = gaugeInputs{storage.EmptySeriesSet(), []storage.RangeFloatBatch{b}}
	decline(t.Context())
}

// Exercise both optimizations through the evaluator. Pre-expanded Series
// force the ordinary rate implementation. Its zero plan budget keeps the
// outer SUM on the uncached path while retaining the same sample accounting.
func TestInstantRateMaxEvaluator(t *testing.T) {
	const n = 1100
	const expr = "sum by (pod) (max by (pod, id) (rate({job=\"test\"}[5s])))"
	b := gaugeFixture{testRangeBatch(n, "cpu"), make([][]FPoint, n)}
	for i := range b.data {
		b.metrics[i] = labels.FromStrings("__name__", "cpu_total", "job", "test", "pod", strconv.Itoa(i%10), "id", strconv.Itoa(i))
		b.data[i] = []FPoint{{T: 5500, F: float64(i)}, {T: 9800, F: float64(i % 30)}}
	}
	c := newInstantLayouts(4 << 20)
	run := func(expanded bool, limit int) (Vector, []string, *evaluator, error) {
		t.Helper()
		root, err := parser.ParseExpr(expr)
		require.NoError(t, err)
		maxExpr := root.(*parser.AggregateExpr).Expr.(*parser.AggregateExpr)
		sel := maxExpr.Expr.(*parser.Call).Args[0].(*parser.MatrixSelector).VectorSelector.(*parser.VectorSelector)
		layouts := c
		if expanded {
			layouts = newInstantLayouts(0)
			for i, m := range b.metrics {
				sel.Series = append(sel.Series, NewStorageSeries(Series{Metric: m, Floats: b.data[i]}))
			}
		} else {
			sel.UnexpandedSeriesSet = rangeSelector(b).UnexpandedSeriesSet
		}
		ev := planEval(layouts)
		ev.enableInstantVectors = true
		ev.interval = 1
		ev.maxSamples = limit
		v, notes, err := ev.Eval(t.Context(), root)
		warnings, infos := notes.AsStrings(expr, 0, 0)
		require.Empty(t, warnings)
		if err != nil {
			return nil, infos, ev, err
		}
		return v.(Vector), infos, ev, nil
	}
	check := func(limit int) (Vector, []string, error) {
		t.Helper()
		want, wantInfos, ref, wantErr := run(true, limit)
		got, infos, ev, err := run(false, limit)
		require.Equal(t, wantErr, err)
		require.Equal(t, wantInfos, infos)
		require.Equal(t, want, got)
		require.Equal(t, ref.samplesStats, ev.samplesStats)
		require.Equal(t, ref.currentSamples, ev.currentSamples)
		return got, infos, err
	}

	// At peak all rates are live alongside the last two input points.
	cold, infos, err := check(n + 2)
	require.NoError(t, err)
	require.Empty(t, infos)
	require.Len(t, cold, 10)
	require.Equal(t, n, b.reads)
	require.Equal(t, 2, c.lru.Len(), "one rate plan and one outer SUM plan")
	b.data[0][1].F = 100
	warm, _, err := check(n + 2)
	require.NoError(t, err)
	require.NotEqual(t, cold[0].F, warm[0].F)
	require.Equal(t, n, b.reads, "the current values should be read without decoding labels again")
	_, _, err = check(n + 1)
	require.ErrorIs(t, err, ErrTooManySamples(env))

	// A rejected plan must leave the set available to the fallback, so
	// users still receive the same info annotation and duplicate error.
	b.domain = new(byte)
	b.metrics[1] = labels.FromStrings("__name__", "gauge", "job", "test", "pod", "1", "id", "1")
	_, infos, err = check(n + 2)
	require.NoError(t, err)
	require.Len(t, infos, 1)
	b.domain = new(byte)
	b.metrics[1] = labels.FromStrings("__name__", "peer_total", "job", "test", "pod", "0", "id", "0")
	_, _, err = check(n + 2)
	require.ErrorContains(t, err, "same labelset")
}
