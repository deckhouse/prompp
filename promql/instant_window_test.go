package promql

import (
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
	"github.com/prometheus/prometheus/util/stats"
)

type windowTestIterator struct {
	chunkenc.Iterator
	direct bool
	calls  *int
}

func (it windowTestIterator) PromPPFloatOnly() bool {
	*it.calls++
	return it.direct
}

func TestInstantFloatWindow(t *testing.T) {
	stale := math.Float64frombits(value.StaleNaN)
	data := [][]FPoint{
		{{T: -1, F: 8}, {T: 0, F: 7}, {T: 30000, F: 3}, {T: 60000, F: stale}, {T: 90000, F: 2}, {T: 120000, F: 5}, {T: 120001, F: 1}},
		{{T: 0, F: 1}, {T: 1, F: 2}, {T: 120000, F: stale}},
		nil,
		{{T: 120001, F: 0}},
		{{T: 1, F: 1}, {T: 89999, F: 4}},
		{{T: 1, F: math.NaN()}, {T: 2, F: 2}},
	}
	type outcome struct {
		vector   string
		warnings []string
		current  int
		samples  *stats.QuerySamples
		err      any
	}
	for _, fn := range []string{"rate", "increase"} {
		for _, limit := range []int{1, 3, 4, 5, 100} {
			run := func(direct bool) (out outcome) {
				ts := int64(150000)
				ev := &evaluator{
					layouts: newInstantLayouts(1024), startTimestamp: ts, endTimestamp: ts, interval: 1,
					maxSamples: limit, samplesStats: stats.NewQuerySamples(true),
				}
				ev.samplesStats.InitStepTracking(ts, ts, 1)
				expr, err := parser.ParseExpr(fn + "(counter[2m] offset 30s)")
				require.NoError(t, err)
				sel := expr.(*parser.Call).Args[0].(*parser.MatrixSelector).VectorSelector.(*parser.VectorSelector)
				sel.Offset = 30 * time.Second
				calls := 0
				for i, points := range data {
					src := NewStorageSeries(Series{Metric: labels.FromStrings("__name__", "counter", "id", strconv.Itoa(i)), Floats: points})
					sel.Series = append(sel.Series, &storage.SeriesEntry{Lset: src.Labels(), SampleIteratorFn: func(chunkenc.Iterator) chunkenc.Iterator {
						return windowTestIterator{src.Iterator(nil), direct, &calls}
					}})
				}
				defer func() {
					out.err = recover()
					out.current = ev.currentSamples
					out.samples = ev.samplesStats
					require.Positive(t, calls)
				}()
				v, w := ev.evalNode(t.Context(), expr, true)
				out.vector = v.String()
				_, out.warnings = w.AsStrings(expr.String(), 0, 0)
				return out
			}
			want := run(false)
			if limit == 100 {
				require.Nil(t, want.err)
				require.Equal(t, int64(8), want.samples.TotalSamples)
				require.Equal(t, 3, want.current)
				require.NotEmpty(t, want.warnings)
			}
			require.Equal(t, want, run(true), "%s limit=%d", fn, limit)
		}
	}
}
