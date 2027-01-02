//go:build !slicelabels && !dedupelabels

package promql

import (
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
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

type gaugeFixture struct {
	*rangeBatchStub
	data [][]FPoint
}

func (g gaugeFixture) Iterator(i int, _ chunkenc.Iterator) chunkenc.Iterator {
	return newStorageSeriesIterator(Series{Floats: g.data[i]})
}

func (g gaugeFixture) PromPPOrderedFloats() bool { return true }

type gaugeInputs struct {
	storage.SeriesSet
	physical []storage.RangeFloatBatch
}

func (g gaugeInputs) RateShards() ([]storage.RangeFloatBatch, bool) { return g.physical, true }

// The two shards have interleaved labels. Reverse order would change
// both the low bits of SUM and the first visible group in the result.
func TestInstantOrderedProjection(t *testing.T) {
	a := gaugeFixture{testRangeBatch(64, ""), make([][]FPoint, 64)}
	b := gaugeFixture{testRangeBatch(64, ""), make([][]FPoint, 64)}
	inputs := []gaugeFixture{a, b}
	sel := &parser.VectorSelector{UnexpandedSeriesSet: gaugeInputs{storage.EmptySeriesSet(), []storage.RangeFloatBatch{a, b}}, Offset: time.Second}
	for i := range 128 {
		s, j := inputs[i%2], i/2
		s.metrics[j] = labels.FromStrings("__name__", "gauge", "a", fmt.Sprintf("%03d", i), "pod", strconv.Itoa(i%7))
		s.data[j] = []FPoint{{T: 8010, F: 0}, {T: 9000, F: []float64{1e35, 1, 2, -1e35, -3, math.Copysign(0, -1), math.NaN(), math.Inf(-1)}[i%8]}}
	}
	for _, grouping := range [][]string{nil, {"pod"}, {"a"}, {"__name__", "pod"}} {
		c := newInstantLayouts(64 << 20)
		for j, op := range []parser.ItemType{parser.SUM, parser.COUNT, parser.GROUP, parser.MAX, parser.MIN, parser.SUM} {
			// Missing at the open boundary, stale marker, a changed value and
			// future point force presence decisions on the current read.
			a.data[0] = []FPoint{{T: 8000, F: 1}}
			b.data[0] = []FPoint{{T: 8500, F: 1}, {T: 9000, F: math.Float64frombits(value.StaleNaN)}}
			a.data[1] = []FPoint{{T: 8500, F: float64(j)}, {T: 9001, F: 99}}
			if j == 3 {
				b.ids[30] += 100
				b.metrics[30] = labels.FromStrings("__name__", "gauge", "a", "061x", "pod", "new")
			}
			if j == 4 {
				a.domain = new(byte)
			}
			ev := planEval(c)
			v, ok := ev.orderedAggregate(t.Context(), sel, grouping, op)
			require.True(t, ok)
			var live Vector
			for k := 2; k < 128; k++ {
				s, i := inputs[k%2], k/2
				f := s.data[i][1].F
				if k == 2 {
					f = float64(j)
				}
				live = append(live, Sample{T: 10000, F: f, Metric: s.metrics[i]})
			}
			require.Equal(t, len(live), ev.samplesStats.PeakSamples)
			require.Equal(t, int64(len(live)), ev.samplesStats.TotalSamples)
			want := instantAggregateFloats(live, grouping, op, 10000)
			require.Equal(t, len(want), ev.currentSamples)
			require.Len(t, v, len(want))
			for i, x := range want {
				require.Equal(t, math.Float64bits(x.F), math.Float64bits(v[i].F))
				require.Equal(t, x.Metric, v[i].Metric)
				require.Equal(t, x.T, v[i].T)
				require.Equal(t, x.DropName, v[i].DropName)
			}
		}
	}
	ev := planEval(newInstantLayouts(64 << 20))
	ev.maxSamples = 125
	require.Panics(t, func() { ev.orderedAggregate(t.Context(), sel, nil, parser.SUM) })
	sel.SkipHistogramBuckets = true
	_, ok := ev.orderedAggregate(t.Context(), sel, nil, parser.MAX)
	require.False(t, ok)
}
