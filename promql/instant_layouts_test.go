//go:build !slicelabels && !dedupelabels

package promql

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/util/stats"
)

type planTestSet struct {
	storage.SeriesSet
	b []storage.InstantFloatBatch
}

func (s planTestSet) InstantBatches() ([]storage.InstantFloatBatch, bool) { return s.b, true }

type planTestBatch struct {
	domain *byte
	ids    []uint32
	t      []int64
	v      []float64
	m      []labels.Labels
	reads  int
}

func (b *planTestBatch) Domain() *byte                          { return b.domain }
func (b *planTestBatch) Rows() int                              { return len(b.ids) }
func (b *planTestBatch) Row(i int) (uint32, int64, float64)     { return b.ids[i], b.t[i], b.v[i] }
func (b *planTestBatch) RowLabels(i int) (labels.Labels, error) { b.reads++; return b.m[i], nil }
func planFixture(n, groups int) *planTestBatch {
	b := &planTestBatch{domain: new(byte)}
	for i := 0; i < n; i++ {
		b.ids = append(b.ids, uint32(i))
		b.t = append(b.t, 10000)
		b.v = append(b.v, float64(i))
		b.m = append(b.m, labels.FromStrings("__name__", "metric", "name", fmt.Sprintf("vm-%05d", i%groups), "namespace", "x", "instance", strconv.Itoa(i)))
	}
	return b
}

func planEval(c *instantLayouts) *evaluator {
	samples := stats.NewQuerySamples(true)
	samples.InitStepTracking(10000, 10000, 1)
	return &evaluator{layouts: c, startTimestamp: 10000, endTimestamp: 10000, lookbackDelta: time.Second, maxSamples: 1000000, samplesStats: samples}
}

func planSelector(bs ...storage.InstantFloatBatch) *parser.VectorSelector {
	return &parser.VectorSelector{UnexpandedSeriesSet: planTestSet{storage.EmptySeriesSet(), bs}}
}

func TestInstantPlanParity(t *testing.T) {
	a, b := planFixture(89, 23), planFixture(128, 37)
	a.v[9] = math.NaN()
	a.v[25] = math.Inf(1)
	b.v[30] = math.Inf(-1)
	b.v[48] = math.Copysign(0, -1)
	c := newInstantLayouts(1 << 20)
	for _, g := range [][]string{nil, {"name", "namespace"}, {"missing"}, {"__name__", "instance"}} {
		for _, op := range []parser.ItemType{parser.MAX, parser.MIN, parser.COUNT, parser.GROUP, 0} {
			if op == 0 && len(g) > 0 {
				continue
			}
			for rep := 0; rep < 2; rep++ {
				a.v[0] = float64(200 + rep)
				ev := planEval(c)
				got, ok := ev.batchVector(t.Context(), planSelector(a, b), g, op)
				require.True(t, ok)
				var want Vector
				for _, batch := range []*planTestBatch{a, b} {
					for i, v := range batch.v {
						want = append(want, Sample{T: 10000, F: v, Metric: batch.m[i]})
					}
				}
				n := len(want)
				if op != 0 {
					want = instantAggregateFloats(want, g, op, 10000)
				}
				require.Len(t, got, len(want))
				for i, s := range want {
					require.Equal(t, s.Metric, got[i].Metric)
					require.Equal(t, math.Float64bits(s.F), math.Float64bits(got[i].F))
					require.Equal(t, s.T, got[i].T)
				}
				require.Equal(t, n, ev.samplesStats.PeakSamples)
				require.Equal(t, int64(n), ev.samplesStats.TotalSamples)
				require.Equal(t, []int64{int64(n)}, ev.samplesStats.TotalSamplesPerStep)
				require.Equal(t, len(want), ev.currentSamples)
			}
		}
	}
	require.Equal(t, uint64(5), c.misses.Load())
	require.Equal(t, uint64(29), c.hits.Load())
}

func TestInstantPlanExactIDsAndFreshValues(t *testing.T) {
	a, b := planFixture(64, 64), planFixture(64, 64)
	c := newInstantLayouts(1 << 20)
	run := func() Vector {
		got, ok := planEval(c).batchVector(t.Context(), planSelector(a, b), nil, 0)
		require.True(t, ok)
		return got
	}
	run()
	a.v[14] = 456
	got := run()
	require.Equal(t, 456., got[14].F)
	require.Equal(t, 64, a.reads)
	a.ids[14] = 100001
	a.m[14] = labels.FromStrings("name", "new")
	require.Equal(t, "new", run()[14].Metric.Get("name"))
	b.domain = new(byte)
	b.m[3] = labels.FromStrings("name", "replaced")
	require.Equal(t, "replaced", run()[67].Metric.Get("name"))
	require.Equal(t, uint64(3), c.misses.Load())
	require.Equal(t, uint64(1), c.hits.Load())
	a.ids[3], a.ids[5] = a.ids[5], a.ids[3]
	a.m[3], a.m[5] = a.m[5], a.m[3]
	require.Equal(t, a.m[3], run()[3].Metric)
	require.Equal(t, uint64(4), c.misses.Load())
}

func TestInstantPlanFallbacks(t *testing.T) {
	c := newInstantLayouts(1 << 20)
	a := planFixture(128, 10)
	for _, tc := range []string{"future", "limit", "canceled", "no-token", "histogram", "undersized"} {
		t.Run(tc, func(t *testing.T) {
			a := *a
			a.t = slices.Clone(a.t)
			a.v = slices.Clone(a.v)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ev := planEval(c)
			sel := planSelector(&a)
			switch tc {
			case "future":
				a.t[2] = 10001
			case "limit":
				ev.maxSamples = 127
			case "canceled":
				cancel()
			case "no-token":
				a.domain = nil
			case "histogram":
				sel.SkipHistogramBuckets = true
			case "undersized":
				a.ids = a.ids[:2]
			}
			_, ok := ev.batchVector(ctx, sel, nil, parser.MAX)
			require.False(t, ok)
			require.Zero(t, ev.samplesStats.TotalSamples)
			require.Zero(t, a.reads)
		})
	}
}

func TestInstantPlanConcurrentEviction(t *testing.T) {
	c := newInstantLayouts(24 << 10)
	var w sync.WaitGroup
	tokens := make([]byte, 16)
	for p := range 12 {
		w.Add(1)
		go func() {
			defer w.Done()
			a := planFixture(128, 32)
			for j := range 80 {
				a.domain = &tokens[(p+j)%len(tokens)]
				a.v[1] = float64(1000 + p + j)
				got, ok := planEval(c).batchVector(t.Context(), planSelector(a), []string{"name"}, parser.MAX)
				if !ok || got[1].F != a.v[1] {
					t.Errorf("inconsistent read")
					return
				}
			}
		}()
	}
	w.Wait()
	require.LessOrEqual(t, c.used, c.limit)
	require.Less(t, c.lru.Len(), len(tokens))
	require.Positive(t, c.used)
}

func BenchmarkInstantPlan(b *testing.B) {
	f := planFixture(35000, 5000)
	g := []string{"name", "namespace"}
	c := newInstantLayouts(64 << 20)
	ev := planEval(c)
	s := planSelector(f)
	if _, ok := ev.batchVector(b.Context(), s, g, parser.MAX); !ok {
		b.Fatal("cold read")
	}
	b.Run("vector", func(b *testing.B) {
		for b.Loop() {
			in := make(Vector, f.Rows())
			for i := range in {
				in[i] = Sample{Metric: f.m[i], T: f.t[i], F: f.v[i]}
			}
			if len(instantAggregateFloats(in, g, parser.MAX, 10000)) != 5000 {
				b.Fatal()
			}
		}
	})
	b.Run("plan", func(b *testing.B) {
		for b.Loop() {
			ev.currentSamples = 0
			if out, ok := ev.batchVector(b.Context(), s, g, parser.MAX); !ok || len(out) != 5000 {
				b.Fatal()
			}
		}
	})
}

func TestInstantPlanLiveRows(t *testing.T) {
	a := planFixture(128, 4)
	c := newInstantLayouts(1 << 20)
	for _, op := range []parser.ItemType{parser.MAX, parser.MIN, parser.COUNT, parser.GROUP, 0} {
		for i := range a.v {
			a.v[i] = float64(i)
			a.t[i] = 10000
		}
		sel := planSelector(a)
		g := []string{"name"}
		_, ok := planEval(c).batchVector(t.Context(), sel, g, op)
		require.True(t, ok)
		for i := range a.v {
			if i == 0 || i%4 == 2 {
				a.v[i] = math.Float64frombits(value.StaleNaN)
			}
			if i%4 == 3 {
				a.t[i] = 9000
			}
		}
		a.t[1] = 9001
		var want Vector
		for i := range a.v {
			if i != 0 && (i%4 == 0 || i%4 == 1) {
				want = append(want, Sample{Metric: a.m[i], F: a.v[i], T: 10000})
			}
		}
		n := len(want)
		if op != 0 {
			want = instantAggregateFloats(want, g, op, 10000)
		}
		ev := planEval(c)
		got, ok := ev.batchVector(t.Context(), sel, g, op)
		require.True(t, ok)
		require.Equal(t, want, got)
		require.Equal(t, n, ev.samplesStats.PeakSamples)
		require.Equal(t, int64(n), ev.samplesStats.TotalSamples)
		for i := range a.t {
			a.t[i] = 9000
		}
		ev = planEval(c)
		out, ok := ev.batchVector(t.Context(), sel, g, op)
		require.True(t, ok)
		require.Empty(t, out)
		require.Zero(t, ev.currentSamples)
	}
	require.Equal(t, uint64(2), c.misses.Load())
}
