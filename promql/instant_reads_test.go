package promql

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/histogram"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/storage"
)

type countedInstantReads struct {
	storage.Querier
	selects int
	repeats int
	decline bool
}

func (q *countedInstantReads) Select(context.Context, bool, *storage.SelectHints, ...*labels.Matcher) storage.SeriesSet {
	q.selects++
	return storage.EmptySeriesSet()
}

func (q *countedInstantReads) RepeatInstantRead(ctx context.Context, original storage.SeriesSet) (storage.SeriesSet, bool) {
	q.repeats++
	return storage.EmptySeriesSet(), !q.decline && storage.WantsInstantBatches(ctx) && original != nil
}

func TestInstantVectorsRepeatedReadScope(t *testing.T) {
	if !packedPlanLabels {
		t.Skip("batch reads require stringlabels")
	}
	for _, c := range []struct {
		name, expr       string
		selects, repeats int
	}{
		{"repeat", `max by (g)(a{job="x",zone=~"dé.*"}) + max by (g)(a{job="x",zone=~"dé.*"})`, 1, 1},
		{"three", "a+a+a", 1, 2},
		{"decline", "a+a", 2, 1},
		{"disabled", "a+a", 2, 0},
		{"stepped", "a+a", 2, 0},
		{"cancelled", "a+a", 2, 0},
		{"function", "max(a)+min(a)", 2, 0},
		{"grouping", "max by(g)(a)+max by(h)(a)", 2, 0},
		{"match type", `a{x="y"}+a{x=~"y"}`, 2, 0},
		{"order", `a{x="y",y="z"}+a{y="z",x="y"}`, 2, 0},
		{"duplicate", `a{x="y",x="y"}+a{x="y"}`, 2, 0},
		{"different", "a+b", 2, 0},
		{"offset", "a offset 5s+a offset 5s", 2, 0},
		{"timestamp", "a @ 300+a @ 300", 2, 0},
		{"matrix", "rate(a[2m])+rate(a[2m])", 2, 0},
		{"subquery", "max_over_time((a+a)[2m:30s])", 2, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			ng := &Engine{layouts: newInstantLayouts(1 << 20)}
			if c.name == "disabled" {
				ng.layouts = nil
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if c.name == "cancelled" {
				cancel()
			}
			q := &countedInstantReads{decline: c.name == "decline"}
			// Even reusing the exact same querier at the same timestamp
			// must start with a fresh storage read on the next invocation.
			for n := 1; n <= 2; n++ {
				expr, err := parser.ParseExpr(c.expr)
				require.NoError(t, err)
				now := time.Unix(600, 0)
				s := &parser.EvalStmt{Expr: expr, Start: now, End: now, LookbackDelta: time.Minute}
				if c.name == "stepped" {
					s.Interval = time.Second
				}
				ng.populateSeries(ctx, q, s)
				require.Equal(t, n*c.selects, q.selects)
				require.Equal(t, n*c.repeats, q.repeats)
			}
		})
	}
}

func TestInstantVectorsSetMembership(t *testing.T) {
	// Multiple samples can share a join key. The unpaired RHS group
	// must contribute both samples to OR, including its histogram.
	a := Vector{
		{Metric: labels.FromStrings("__name__", "a", "g", "yes", "instance", "x", "zone", "A"), T: 1, F: 3},
		{Metric: labels.FromStrings("__name__", "a", "g", "yes", "instance", "y", "zone", "A"), T: 2, F: 4, DropName: true},
		{Metric: labels.FromStrings("g", "lhs"), T: 3, F: 5},
		{Metric: labels.FromStrings("missing", "present"), T: 4, F: 6},
	}
	b := Vector{
		{Metric: labels.FromStrings("__name__", "b", "g", "yes", "instance", "x", "zone", "A"), T: 5, F: 7},
		{Metric: labels.FromStrings("g", "rhs", "instance", "z"), T: 6, F: 8},
		{Metric: labels.FromStrings("g", "rhs", "instance", "z2"), T: 7, H: &histogram.FloatHistogram{Count: 9}},
		{Metric: labels.FromStrings("missing", "other"), T: 8, F: 10},
	}
	ev := &evaluator{}
	for _, m := range []*parser.VectorMatching{
		{Card: parser.CardManyToMany},
		{Card: parser.CardManyToMany, On: true},
		{Card: parser.CardManyToMany, On: true, MatchingLabels: []string{"g"}},
		{Card: parser.CardManyToMany, MatchingLabels: []string{"instance"}},
		{Card: parser.CardManyToMany, On: true, MatchingLabels: []string{"zone", "g"}},
	} {
		for _, pair := range [][2]Vector{{a, b}, {b, a}, {nil, b}, {a, nil}, {nil, nil}} {
			left, right := pair[0], pair[1]
			h, n, _, _ := instantSignatures(m, left, right)
			for op, standard := range map[parser.ItemType]func(Vector, Vector, *parser.VectorMatching, []EvalSeriesHelper, []EvalSeriesHelper, *EvalNodeHelper) Vector{parser.LAND: ev.VectorAnd, parser.LOR: ev.VectorOr, parser.LUNLESS: ev.VectorUnless} {
				want := standard(left, right, m, h[0], h[1], &EvalNodeHelper{numSigs: n, Out: slices.Clone(left)[:0]})
				got := ev.instantSetOp(context.Background(), op, m, slices.Clone(left), slices.Clone(right))
				require.Equal(t, want, got, "op=%v labels=%v", op, m)
			}
		}
	}
}

func BenchmarkInstantSetMembership(b *testing.B) {
	// Simulate a broad count of VMs and a narrow phase filter. Restore
	// lhs in both versions because both consume and compact that vector.
	large, small := make(Vector, 8192), make(Vector, 0, 1024)
	for i := range large {
		large[i].Metric = labels.FromStrings("namespace", "ns", "name", strconv.Itoa(i))
		if i%8 == 0 {
			small = append(small, large[i])
		}
	}
	m := &parser.VectorMatching{Card: parser.CardManyToMany, On: true, MatchingLabels: []string{"namespace", "name"}}
	ev := &evaluator{}
	for _, method := range []string{"ordinals", "membership"} {
		b.Run(method, func(b *testing.B) {
			left := make(Vector, len(large))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				copy(left, large)
				var out Vector
				if method == "ordinals" {
					h, n, _, _ := instantSignatures(m, left, small)
					out = ev.VectorAnd(left, small, m, h[0], h[1], &EvalNodeHelper{numSigs: n, Out: left[:0]})
				} else {
					out = ev.instantSetOp(context.Background(), parser.LAND, m, left, small)
				}
				if len(out) != len(small) {
					b.Fatal(len(out))
				}
			}
		})
	}
}
