//go:build !slicelabels && !dedupelabels

package promql

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/promql/parser"
)

// Grouping on both sides of a skipped label exercises scratch projections.
// Reuse the partition across operators, while values, drop flags, timestamps
// and even an interior label are changed under an identical endpoint hint.
func TestInstantReductionLayout(t *testing.T) {
	c := newInstantLayouts(4 << 20)
	in := make(Vector, 1200)
	names := []string{"a", "z"}
	for i := range in {
		in[i].Metric = labels.FromStrings("a", strconv.Itoa(i%41), "b", strconv.Itoa(i), "z", strconv.Itoa(i%3))
	}
	p, hit := c.reductionLayout(in, names)
	require.False(t, hit)
	require.NotNil(t, p)
	for r, op := range []parser.ItemType{parser.SUM, parser.MAX, parser.COUNT, parser.GROUP, parser.MIN, parser.AVG, parser.SUM} {
		if r == 3 {
			in[411].Metric = labels.FromStrings("a", "new", "z", "")
			_, ok := c.reductionLayout(in, names)
			require.False(t, ok)
		}
		if r == 5 {
			in[680], in[681] = in[681], in[680]
		}
		for i := range in {
			in[i].DropName = (i+r)%2 == 0
			in[i].F = []float64{math.NaN(), math.Inf(-1), math.Inf(1), float64(i + r), -1e32, math.Copysign(0, -1), 1e32, 0}[i%8]
		}
		// Use the original matrix evaluator as an independent oracle.
		want := instantAggregateReference(t, in, op, names, int64(r))
		uncached := instantAggregateFloats(slices.Clone(in), names, op, int64(r))
		got := c.aggregateFloats(slices.Clone(in), names, op, int64(r))
		require.Len(t, got, len(want))
		require.Len(t, uncached, len(want))
		for i, w := range want {
			// Even for NaNs, a hit must produce exactly the same bits
			// as a vector reduction without a plan. The independent matrix
			// implementation may propagate a different NaN payload when
			// combining infinities under race instrumentation.
			require.Equal(t, math.Float64bits(uncached[i].F), math.Float64bits(got[i].F))
			if (op == parser.SUM || op == parser.AVG) && math.IsNaN(w.Floats[0].F) {
				require.True(t, math.IsNaN(got[i].F))
				require.False(t, value.IsStaleNaN(got[i].F))
			} else {
				require.Equal(t, math.Float64bits(w.Floats[0].F), math.Float64bits(got[i].F))
			}
			require.Equal(t, w.Metric, got[i].Metric)
			require.Equal(t, w.Floats[0].T, got[i].T)
			require.Equal(t, w.DropName, got[i].DropName)
			putFPointSlice(w.Floats)
		}
		q, ok := c.reductionLayout(in, names)
		require.True(t, ok)
		require.Same(t, c.lookup(p.key), q)
		require.LessOrEqual(t, c.used, c.limit)
	}
	// Same concatenated bytes, different row boundaries.
	in[1].Metric = labels.EmptyLabels()
	in[2].Metric = labels.FromStrings("a", "one")
	p, hit = c.reductionLayout(in, names)
	require.False(t, hit)
	in[1], in[2] = in[2], in[1]
	require.False(t, p.matchesInput(in))
	// No entry should be built solely to be rejected by the shared LRU.
	p, _ = newInstantLayouts(1024).reductionLayout(in, names)
	require.Nil(t, p)
	in[7].Metric = labels.FromStrings("ab", strings.Repeat("x", 2<<20))
	p, _ = c.reductionLayout(in, names)
	require.Nil(t, p)
}

func TestInstantReductionConcurrent(t *testing.T) {
	c := newInstantLayouts(4 << 20)
	var wg sync.WaitGroup
	for worker := range 6 {
		wg.Go(func() {
			v := make(Vector, 1024)
			for i := range v {
				v[i] = Sample{Metric: labels.FromStrings("id", strconv.Itoa(i%31)), F: float64(worker)}
			}
			// Force concurrent replacement of the same key with different
			// interior labels. A reader must keep its own complete plan.
			id := fmt.Sprintf("worker-%d", worker)
			v[500].Metric = labels.FromStrings("id", id)
			for j := range 15 {
				r := c.aggregateFloats(slices.Clone(v), []string{"id"}, parser.SUM, int64(j))
				if len(r) != 32 || r[0].F != float64(34*worker) || r[0].T != int64(j) || r[31].Metric.Get("id") != id {
					t.Errorf("worker %d got an unexpected sum or timestamp", worker)
					return
				}
			}
		})
	}
	wg.Wait()
	require.Equal(t, 1, c.lru.Len())
	require.LessOrEqual(t, c.used, c.limit)
}
