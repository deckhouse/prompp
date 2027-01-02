//go:build !slicelabels && !dedupelabels

package promql

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/promql/parser"
)

type countedPlanRows struct {
	*planTestBatch
	visits int
}

func (b *countedPlanRows) Row(i int) (uint32, int64, float64) {
	b.visits++
	return b.planTestBatch.Row(i)
}

// A ratio can group seven phase rows per entity twice. Every warm
// aggregation should visit each value once, apart from two edge probes.
// This is an operation count, independent of host clock and scheduler.
func TestInstantPlanSinglePass(t *testing.T) {
	c := newInstantLayouts(64 << 20)
	f := &countedPlanRows{planTestBatch: planFixture(35000, 5000)}
	g := []string{"name", "namespace"}
	run := func() Vector {
		ev := planEval(c)
		out, ok := ev.batchVector(t.Context(), planSelector(f), g, parser.MAX)
		require.True(t, ok)
		require.Len(t, out, 5000)
		require.Equal(t, int64(f.Rows()), ev.samplesStats.TotalSamples)
		return out
	}
	run()
	f.visits, f.reads = 0, 0
	f.v[30] = 2e6
	out := run()
	require.Equal(t, 2e6, out[30].F)
	require.Equal(t, 35002, f.visits)
	require.Zero(t, f.reads)
}

// The first live groups may initially follow plan order and then have
// gaps on a later shard. Check ordering, values and accounting against
// a fresh aggregation, including a late ID replacement with equal edges.
func TestInstantPlanSparseLateChange(t *testing.T) {
	for _, op := range []parser.ItemType{parser.MAX, parser.MIN, parser.COUNT, parser.GROUP, 0} {
		c := newInstantLayouts(1 << 20)
		a, b := planFixture(130, 130), planFixture(512, 201)
		g := []string{"name"}
		if op == 0 {
			g = nil
		}
		for round := range 15 {
			if round == 1 {
				b.ids[501] = 9000
				b.m[501] = labels.FromStrings("name", "replaced")
			}
			live := 0
			var want Vector
			for j, batch := range []*planTestBatch{a, b} {
				for i := range batch.v {
					batch.t[i] = 10000
					batch.v[i] = float64(1000*j + i + round)
					if round > 0 && ((i+j*53+round)%5 == 0 || (round == 1 && j == 1 && i == 130)) {
						batch.v[i] = math.Float64frombits(value.StaleNaN)
						continue
					}
					if round > 1 && (i*13+round)%19 == 0 {
						batch.t[i] = 9000
						continue
					}
					want = append(want, Sample{Metric: batch.m[i], T: 10000, F: batch.v[i]})
					live++
				}
			}
			if op != 0 {
				want = instantAggregateFloats(want, g, op, 10000)
			}
			ev := planEval(c)
			got, ok := ev.batchVector(t.Context(), planSelector(a, b), g, op)
			require.True(t, ok)
			require.Equal(t, want, got)
			require.Equal(t, int64(live), ev.samplesStats.TotalSamples)
			require.Equal(t, len(want), ev.currentSamples)
		}
		require.Equal(t, uint64(2), c.misses.Load())
		require.Equal(t, uint64(13), c.hits.Load())
	}
}

// The cursor may return its last chunk of labels before the last
// RowLabels call. The retained domain identifies the original immutable
// mapping even though the cursor can no longer supply the token.
type expiringPlanBatch struct {
	*planTestBatch
	exhausted bool
}

func (b *expiringPlanBatch) Domain() *byte {
	if b.exhausted {
		return nil
	}
	return b.domain
}

func (b *expiringPlanBatch) RowLabels(i int) (labels.Labels, error) {
	if i+16 >= b.Rows() {
		b.exhausted = true
	}
	return b.planTestBatch.RowLabels(i)
}

func TestInstantPlanDomainAtCursorEnd(t *testing.T) {
	c := newInstantLayouts(1 << 20)
	first, second := planFixture(80, 80), planFixture(80, 80)
	for step := range 4 {
		if step == 2 {
			// A different shard may reuse the same IDs for new labels.
			second.domain = new(byte)
			second.m[4] = labels.FromStrings("name", "another")
		}
		a, b := &expiringPlanBatch{planTestBatch: first}, &expiringPlanBatch{planTestBatch: second}
		out, ok := planEval(c).batchVector(t.Context(), planSelector(a, b), nil, 0)
		require.True(t, ok)
		require.Equal(t, second.m[4], out[84].Metric)
		require.Equal(t, step%2 == 0, a.exhausted)
		require.Equal(t, step%2 == 0, b.exhausted)
	}
	require.Equal(t, uint64(2), c.hits.Load())
	require.Equal(t, uint64(2), c.misses.Load())
}
