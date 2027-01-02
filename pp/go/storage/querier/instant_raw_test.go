package querier_test

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	pp "github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/storage"
)

func rawReadChild(h *pp.Head, mint, maxt int64) *Querier {
	return querier.NewQuerier(h, querier.NewNoOpShardedDeduplicator, mint, maxt, 1, 0, nil)
}

func TestInstantRawReadContract(t *testing.T) {
	h := newLabelBenchmarkHead(t, 128, 2)
	head := rawReadChild(h, 6, 15)
	single := querier.NewMultiQuerier([]storage.Querier{head})
	require.False(t, single.RawInstantReads(single))
	head.EnableInstantSelectCache()
	require.True(t, single.RawInstantReads(single))
	require.False(t, single.RawInstantReads(&struct{ *querier.MultiQuerier }{single}), "an embedding adapter could override Select")
	require.NoError(t, single.Close())
	require.False(t, single.RawInstantReads(single))

	child := rawReadChild(h, 6, 15)
	child.EnableInstantSelectCache()
	nested := querier.NewMultiQuerier([]storage.Querier{&struct{ *Querier }{child}})
	require.False(t, nested.RawInstantReads(nested))
	require.NoError(t, nested.Close())

	left, right := rawReadChild(h, 6, 15), rawReadChild(h, 6, 15)
	left.EnableInstantSelectCache()
	right.EnableInstantSelectCache()
	merged := querier.NewMultiQuerier([]storage.Querier{left, right})
	require.False(t, merged.RawInstantReads(merged))
	require.NoError(t, merged.Close())
}

const rawRatio = `sum(max by(namespace,series)(label_benchmark{namespace=~"monitoring|other"})) / sum(group by(namespace,series)(label_benchmark{namespace=~"monitoring|other"}))`

type rawResult struct {
	total int64
	peak  int
	value float64
	err   string
}

// baseline embeds the same MultiQuerier. It can repeat identical reads
// as before, but its promoted RawInstantReads disallows extra reuse.
func newRawRatioEval(tb testing.TB, h *pp.Head, limit int, baseline bool) func() rawResult {
	eng := promql.NewEngine(promql.EngineOpts{
		EnableInstantVectors: true, EnableInstantPlans: true, EnablePerStepStats: true,
		MaxSamples: limit, Timeout: 10 * time.Second,
		LabelReplaceCacheSize: -1, LabelReplaceRegexCacheSize: -1,
	})
	tb.Cleanup(func() { require.NoError(tb, eng.Close()) })
	store := storage.QueryableFunc(func(mint, maxt int64) (storage.Querier, error) {
		child := rawReadChild(h, mint, maxt)
		child.EnableInstantSelectCache()
		multi := querier.NewMultiQuerier([]storage.Querier{child})
		if baseline {
			return struct{ *querier.MultiQuerier }{multi}, nil
		}
		return multi, nil
	})
	ctx := context.Background()
	return func() rawResult {
		q, err := eng.NewInstantQuery(ctx, store, promql.NewPrometheusQueryOpts(true, 10*time.Millisecond), rawRatio, time.UnixMilli(15))
		if err != nil {
			tb.Fatal(err)
		}
		defer q.Close()
		r := q.Exec(ctx)
		stats := q.Stats().Samples
		out := rawResult{total: stats.TotalSamples, peak: stats.PeakSamples}
		if len(r.Warnings) != 0 {
			tb.Fatal(r.Warnings)
		}
		if r.Err != nil {
			out.err = fmt.Sprintf("%T %v", r.Err, r.Err)
			return out
		}
		v, err := r.Vector()
		if err != nil || len(v) != 1 {
			tb.Fatalf("unexpected vector %v %v", v, err)
		}
		out.value = v[0].F
		return out
	}
}

func TestInstantRawRatioEval(t *testing.T) {
	if labels.LabelsStructSize != cppbridge.GoLabelsSize {
		t.Skip("native batch cursor requires stringlabels")
	}
	const n = 512
	h := newLabelBenchmarkHead(t, n, 2)
	for _, limit := range []int{n - 1, n, 2 * n, 5 * n} {
		want := newRawRatioEval(t, h, limit, true)
		got := newRawRatioEval(t, h, limit, false)
		for range 2 {
			r := got()
			require.Equal(t, want(), r)
			if limit == 5*n {
				require.Empty(t, r.err)
				require.Equal(t, float64(n+1)/2, r.value)
				require.Equal(t, int64(2*n), r.total)
			}
			if limit < n {
				require.NotEmpty(t, r.err)
			}
		}
	}
}

// Two identical raw reads in distinct aggregate positions and two native
// shards. Parsing, evaluating, closing and sample accounting are included.
func BenchmarkInstantRawRatio(b *testing.B) {
	if labels.LabelsStructSize != cppbridge.GoLabelsSize {
		b.Skip("native batch cursor requires stringlabels")
	}
	const n = 5000
	h := newLabelBenchmarkHead(b, n, 2)
	for _, name := range []string{"two_reads", "one_read"} {
		b.Run(name, func(b *testing.B) {
			eval := newRawRatioEval(b, h, 5*n, name == "two_reads")
			want := eval()
			if want.err != "" || want.value != float64(n+1)/2 || want.total != 2*n {
				b.Fatal(want)
			}
			b.ReportAllocs()
			for b.Loop() {
				if got := eval(); got != want {
					b.Fatal(got)
				}
			}
		})
	}
}

// Observe a real native head through the optional batch API, without
// exposing the engine's layout cache or touching the borrowed cursors.
type nativePlanProbe struct {
	storage.Querier
	rows, labels, next int
	shards             []nativeShardKey
}

type nativeShardKey struct {
	domain      *byte
	n           int
	first, last uint32
}

type nativeProbeSet struct {
	storage.SeriesSet
	probe *nativePlanProbe
}

type nativeProbeBatch struct {
	storage.InstantFloatBatch
	probe *nativePlanProbe
}

func (p *nativePlanProbe) Select(ctx context.Context, sorted bool, h *storage.SelectHints, ms ...*labels.Matcher) storage.SeriesSet {
	return nativeProbeSet{p.Querier.Select(ctx, sorted, h, ms...), p}
}

func (s nativeProbeSet) Next() bool {
	s.probe.next++
	return s.SeriesSet.Next()
}

func (s nativeProbeSet) InstantBatches() ([]storage.InstantFloatBatch, bool) {
	batches, ok := s.SeriesSet.(storage.InstantBatchSet).InstantBatches()
	wrapped := make([]storage.InstantFloatBatch, len(batches))
	for i, b := range batches {
		first, _, _ := b.Row(0)
		last, _, _ := b.Row(b.Rows() - 1)
		s.probe.shards = append(s.probe.shards, nativeShardKey{b.Domain(), b.Rows(), first, last})
		wrapped[i] = nativeProbeBatch{b, s.probe}
	}
	return wrapped, ok
}

func (b nativeProbeBatch) Row(i int) (uint32, int64, float64) {
	b.probe.rows++
	return b.InstantFloatBatch.Row(i)
}

func (b nativeProbeBatch) RowLabels(i int) (labels.Labels, error) {
	b.probe.labels++
	return b.InstantFloatBatch.RowLabels(i)
}

// A successful query alone does not prove that the batch plan ran: the
// engine can silently fall back to Next after consuming all labels. Prove
// the cold publish and the subsequent hit with real native snapshots,
// then change one interior ID in the second shard while keeping the same
// lookup key. A hit on the replacement plan must use the new row and label.
func TestInstantRawNativeLayout(t *testing.T) {
	if labels.LabelsStructSize != cppbridge.GoLabelsSize {
		t.Skip("native batch cursor requires stringlabels")
	}
	const n = 512
	h := newLabelBenchmarkHead(t, n, 2)
	eng := promql.NewEngine(promql.EngineOpts{
		EnableInstantVectors: true, EnableInstantPlans: true, EnablePerStepStats: true,
		MaxSamples: 10 * n, Timeout: 10 * time.Second, LabelReplaceCacheSize: -1, LabelReplaceRegexCacheSize: -1,
	})
	defer func() { require.NoError(t, eng.Close()) }()
	var key []nativeShardKey
	for step, exclude := range []int{3, 3, 5, 5} {
		probe := &nativePlanProbe{}
		store := storage.QueryableFunc(func(mint, maxt int64) (storage.Querier, error) {
			child := rawReadChild(h, mint, maxt)
			child.EnableInstantSelectCache()
			probe.Querier = querier.NewMultiQuerier([]storage.Querier{child})
			return probe, nil
		})
		expr := fmt.Sprintf(`max by (series)(label_benchmark{series!="%d"})`, exclude)
		q, err := eng.NewInstantQuery(t.Context(), store, promql.NewPrometheusQueryOpts(true, 10*time.Millisecond), expr, time.UnixMilli(15))
		require.NoError(t, err)
		func() {
			defer q.Close()
			r := q.Exec(t.Context())
			require.NoError(t, r.Err)
			out, err := r.Vector()
			require.NoError(t, err)
			require.Len(t, out, n-1)
			require.Equal(t, int64(n-1), q.Stats().Samples.TotalSamples)
			got := make(map[string]float64, n-1)
			for _, sample := range out {
				got[sample.Metric.Get("series")] = sample.F
			}
			for i := range n {
				if i != exclude {
					require.Equal(t, float64(i+1), got[strconv.Itoa(i)])
				}
			}
		}()
		require.Len(t, probe.shards, 2)
		if step == 0 {
			key = probe.shards
		}
		for i, shard := range probe.shards {
			require.Same(t, key[i].domain, shard.domain, "shard %d token", i)
			require.Equal(t, key[i].n, shard.n, "shard %d row count", i)
			require.Equal(t, key[i].first, shard.first, "shard %d first ID", i)
			require.Equal(t, key[i].last, shard.last, "shard %d last ID", i)
		}
		require.Zero(t, probe.next, "step %d unexpectedly fell back to the SeriesSet cursor", step)
		if step%2 == 0 {
			require.Equal(t, n-1, probe.labels, "cold read and replacement must materialize all labels")
		} else {
			require.Zero(t, probe.labels, "layout hit must skip label decoding")
			require.Equal(t, n+1, probe.rows, "layout hit must touch every current row once plus the two key probes")
		}
	}
}
