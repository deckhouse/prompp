package promql

import (
	"context"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/histogram"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/util/annotations"
)

// Each evaluator consumes the point slices it receives. Construct independent
// inputs so that the reference cannot pass by observing an in-place mutation.
func instantMatrixRows(metrics []labels.Labels, ts int64, values ...float64) Matrix {
	rows := make(Matrix, len(metrics))
	for i, m := range metrics {
		rows[i] = Series{Metric: m, Floats: []FPoint{{T: ts, F: values[i%len(values)]}}, DropName: (i+int(ts))%2 == 0}
	}
	return rows
}

func checkInstantAggregation(t *testing.T, plans *instantGroupings, expr *parser.AggregateExpr, ts int64, makeInput func() Matrix) {
	t.Helper()
	if plans == nil {
		plans = new(instantGroupings)
	}
	reference, input := makeInput(), makeInput()
	ev := evaluator{groupings: plans, startTimestamp: ts, endTimestamp: ts, interval: 1, maxSamples: 1_000_000, currentSamples: input.TotalSamples()}
	want, notes := ev.rangeEvalAgg(t.Context(), expr, expr.Grouping, reference, 0)
	got, ws := ev.evalAggregation(t.Context(), expr, expr.Grouping, input, 0)
	require.Equal(t, notes, ws)
	require.Len(t, got, len(want))
	require.Equal(t, want == nil, got == nil)
	for i, w := range want {
		g := got[i]
		require.True(t, labels.Equal(w.Metric, g.Metric), "row %d: want %v, got %v", i, w.Metric, g.Metric)
		require.Equal(t, w.DropName, g.DropName)
		require.Equal(t, w.Histograms, g.Histograms)
		require.Len(t, g.Floats, len(w.Floats))
		for j, f := range w.Floats {
			require.Equal(t, f.T, g.Floats[j].T)
			require.Equal(t, math.Float64bits(f.F), math.Float64bits(g.Floats[j].F))
		}
		putFPointSlice(w.Floats)
		putFPointSlice(g.Floats)
		putHPointSlice(w.Histograms)
		putHPointSlice(g.Histograms)
	}
}

// Only one planning strategy may retain labels in an engine. The
// vector-only feature deliberately keeps neither set of plans.
func TestInstantAggregationPlanSelection(t *testing.T) {
	regular := NewEngine(EngineOpts{})
	require.NotNil(t, regular.groupings)
	require.Nil(t, regular.layouts)

	vectors := NewEngine(EngineOpts{EnableInstantVectors: true})
	require.Nil(t, vectors.groupings)
	require.Nil(t, vectors.layouts)

	planned := NewEngine(EngineOpts{EnableInstantVectors: true, EnableInstantPlans: true})
	require.Nil(t, planned.groupings)
	require.NotNil(t, planned.layouts)
}

func TestInstantAggregationMatchesRange(t *testing.T) {
	metrics := []labels.Labels{
		labels.FromStrings("__name__", "a", "pod", "1", "zone", "x"),
		labels.FromStrings("__name__", "b", "pod", "1", "zone", "x"),
		labels.FromStrings("pod", "2", "zone", "y"),
		labels.FromStrings("pod", "2", "zone", ""),
		labels.FromStrings("pod", "2"),
		labels.FromStrings("pod", "1", "zone", "x"),
	}
	zero := math.Copysign(0, -1)
	for _, op := range []parser.ItemType{parser.SUM, parser.MAX} {
		for _, by := range [][]string{nil, {"pod"}, {"__name__", "pod"}, {"zone"}, {"missing"}} {
			agg := &parser.AggregateExpr{Op: op, Grouping: by}
			checkInstantAggregation(t, nil, agg, 9, func() Matrix { return Matrix{} })
			for _, values := range [][]float64{
				{zero, 0, 0, zero, zero, zero},
				{1e16, 1, 1e20, -1e20, 1, -1e16},
				{math.NaN(), 1, math.Inf(1), 5, math.NaN(), math.NaN()},
				{math.MaxFloat64, math.MaxFloat64, math.Inf(-1), 42, 3, math.MaxFloat64},
			} {
				checkInstantAggregation(t, nil, agg, 9, func() Matrix { return instantMatrixRows(metrics, 9, values...) })
			}
		}
	}
}

// The first two inputs are eligible. The last row determines whether
// validation has to hand the original, untouched matrix to rangeEvalAgg.
func TestInstantAggregationFallback(t *testing.T) {
	metrics := []labels.Labels{labels.FromStrings("x", "a"), labels.FromStrings("x", "b"), labels.FromStrings("x", "c")}
	for _, edit := range []func(*Series){
		func(s *Series) { s.Floats = nil },
		func(s *Series) { s.Floats[0].T-- },
		func(s *Series) { s.Floats = append(s.Floats, FPoint{T: 10, F: 100}) },
		func(s *Series) {
			s.Floats = nil
			s.Histograms = []HPoint{{T: 9, H: &histogram.FloatHistogram{Count: 3}}}
		},
	} {
		checkInstantAggregation(t, nil, &parser.AggregateExpr{Op: parser.SUM, Expr: &parser.VectorSelector{}}, 9, func() Matrix {
			rows := instantMatrixRows(metrics, 9, 5, 7, 9)
			edit(&rows[2])
			return rows
		})
	}
	for _, expr := range []*parser.AggregateExpr{
		{Op: parser.MAX, Grouping: []string{"x"}, Without: true},
		{Op: parser.COUNT},
	} {
		checkInstantAggregation(t, nil, expr, 9, func() Matrix { return instantMatrixRows(metrics, 9, 1, 2, 3) })
	}
}

// The range evaluator must also handle a request with just one step.
func TestInstantAggregationRange(t *testing.T) {
	for _, end := range []int64{0, 1} {
		ev := evaluator{endTimestamp: end, interval: 1, maxSamples: 4}
		input := instantMatrixRows([]labels.Labels{labels.FromStrings("pod", "a"), labels.FromStrings("pod", "b")}, 0, 3, 7)
		if end == 1 {
			input[1].Floats = append(input[1].Floats, FPoint{T: 1, F: 4})
		}
		result, ws := ev.evalAggregation(t.Context(), &parser.AggregateExpr{Op: parser.MAX}, nil, input, 0)
		require.Empty(t, ws)
		require.Len(t, result, 1)
		require.Len(t, result[0].Floats, int(end)+1)
		require.Equal(t, 7.0, result[0].Floats[0].F)
		if end == 1 {
			require.Equal(t, 4.0, result[0].Floats[1].F)
		}
	}
}

func TestInstantAggregationLimits(t *testing.T) {
	run := func(ctx context.Context, limit int) (err error) {
		ev := evaluator{groupings: new(instantGroupings), interval: 1, maxSamples: limit, currentSamples: 2}
		var ws annotations.Annotations
		defer ev.recover(nil, &ws, &err)
		ev.evalAggregation(ctx, &parser.AggregateExpr{Op: parser.MAX}, nil, instantMatrixRows(make([]labels.Labels, 2), 0, 1), 0)
		return nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorAs(t, run(ctx, 2), new(ErrQueryCanceled))
	require.ErrorAs(t, run(t.Context(), 1), new(ErrTooManySamples))
}

func groupingMetrics(n int) []labels.Labels {
	ms := make([]labels.Labels, n)
	for i := range ms {
		ms[i] = labels.FromStrings("a", strconv.Itoa(i%7), "b", strconv.Itoa(i), "z", strconv.Itoa(i%5))
	}
	return ms
}

func TestInstantGroupingIdentity(t *testing.T) {
	if !packedPlanLabels {
		t.Skip("requires packed labels")
	}
	plans := new(instantGroupings)
	metrics := groupingMetrics(1100)
	by := []string{"a", "z"}
	// Exercise admission, construction, then reuse across operators with
	// new values, timestamps and positional DropName flags.
	for i, op := range []parser.ItemType{parser.MAX, parser.MAX, parser.SUM, parser.MAX} {
		ts := int64(100 + i)
		checkInstantAggregation(t, plans, &parser.AggregateExpr{Op: op, Grouping: by}, ts, func() Matrix {
			return instantMatrixRows(metrics, ts, float64(i), 2, 3, math.Copysign(0, -1), -10)
		})
	}
	input := instantMatrixRows(metrics, 42, 1)
	p, slot := plans.lookup(input, by)
	require.NotNil(t, p)
	require.Nil(t, slot)
	require.True(t, p.matches(input))
	input[40], input[41] = input[41], input[40]
	require.False(t, p.matches(input))
	input[40], input[41] = input[41], input[40]
	// Endpoints and row count are unchanged. Colliding hints must lead to
	// a fresh partition even if only one interior label has changed.
	metrics[545] = labels.FromStrings("a", "new", "z", "new")
	for range 3 {
		checkInstantAggregation(t, plans, &parser.AggregateExpr{Op: parser.MAX, Grouping: by}, 1, func() Matrix {
			return instantMatrixRows(metrics, 1, 1, 4, 3)
		})
	}
	require.True(t, p.matches(input), "an evicted plan must stay immutable")
	// Different row boundaries can produce identical concatenated bytes.
	metrics[12] = labels.EmptyLabels()
	for range 2 {
		(&evaluator{groupings: plans}).reduceInstantFloats(t.Context(), instantMatrixRows(metrics, 1, 2), by, parser.SUM)
	}
	input = instantMatrixRows(metrics, 1, 2)
	p, slot = plans.lookup(input, by)
	require.NotNil(t, p)
	require.Nil(t, slot)
	input[12], input[13] = input[13], input[12]
	require.False(t, p.matches(input))
}

func TestInstantGroupingBounds(t *testing.T) {
	for _, n := range []int{1023, 1024, 16384, 16385} {
		p := new(instantGroupings)
		input := instantMatrixRows(groupingMetrics(n), 1, 1)
		by := []string{"a"}
		p.lookup(input, by)
		plan, slot := p.lookup(input, by)
		allowed := packedPlanLabels && n >= 1024 && n <= 16384
		require.Equal(t, allowed, plan != nil)
		require.Equal(t, allowed, slot != nil)
		input[1].Metric = labels.FromStrings("a", strings.Repeat("x", 512<<10))
		for range 2 {
			plan, slot = p.lookup(input, by)
			require.Nil(t, plan)
			require.Nil(t, slot)
		}
	}
}

// An input just below the budget must remain eligible even with many
// short strings. Charging three bytes for every short prefix would reject
// these rows and miss the common repeated rate aggregation.
func TestInstantGroupingByteBudget(t *testing.T) {
	if !packedPlanLabels {
		t.Skip("requires packed labels")
	}
	const n = 1024
	for _, tc := range []struct {
		length  int
		allowed bool
	}{
		{127, true}, {128, true}, {508, true}, {509, false},
	} {
		// One byte for the name and two bytes for a long value prefix,
		// plus the one-byte name prefix and the bytes of the value.
		plans := new(instantGroupings)
		metric := labels.FromStrings("a", strings.Repeat("x", tc.length))
		rows := make(Matrix, n)
		for i := range rows {
			rows[i].Metric = metric
		}
		plans.lookup(rows, []string{"a"})
		p, s := plans.lookup(rows, []string{"a"})
		require.Equal(t, tc.allowed, p != nil)
		require.Equal(t, tc.allowed, s != nil)
	}
}

func TestInstantGroupingConcurrent(t *testing.T) {
	var wg sync.WaitGroup
	plans := new(instantGroupings)
	for worker := range 6 {
		wg.Go(func() {
			metrics := groupingMetrics(1024)
			name := "worker-" + strconv.Itoa(worker)
			metrics[12] = labels.FromStrings("a", name)
			for step := range 12 {
				input := instantMatrixRows(metrics, int64(step), float64(worker))
				out := (&evaluator{groupings: plans}).reduceInstantFloats(t.Context(), input, []string{"a"}, parser.SUM)
				if len(out) != 8 || out[7].Metric.Get("a") != name || out[7].Floats[0].F != float64(worker) || out[7].Floats[0].T != int64(step) {
					t.Errorf("wrong group for worker %d at step %d", worker, step)
					return
				}
			}
		})
	}
	wg.Wait()
}
