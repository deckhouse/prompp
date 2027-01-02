//go:build !slicelabels && !dedupelabels

package promql

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

type rangeBatchStub struct {
	domain   *byte
	ids      []uint32
	metrics  []labels.Labels
	reads    int
	callback func(int) error
}

func testRangeBatch(n int, prefix string) *rangeBatchStub {
	b := &rangeBatchStub{domain: new(byte)}
	for i := range n {
		b.ids = append(b.ids, uint32(i))
		b.metrics = append(b.metrics, labels.FromStrings("__name__", "counter_total", "id", fmt.Sprintf("%s-%d", prefix, i)))
	}
	return b
}

func (b *rangeBatchStub) Domain() *byte         { return b.domain }
func (b *rangeBatchStub) Rows() int             { return len(b.ids) }
func (b *rangeBatchStub) SeriesID(i int) uint32 { return b.ids[i] }
func (b *rangeBatchStub) RowLabels(i int) (labels.Labels, error) {
	b.reads++
	if b.callback != nil {
		if err := b.callback(i); err != nil {
			return labels.Labels{}, err
		}
	}
	return b.metrics[i], nil
}

func (b *rangeBatchStub) Iterator(int, chunkenc.Iterator) chunkenc.Iterator {
	return chunkenc.NewNopIterator()
}

type rangeSetStub struct {
	storage.SeriesSet
	batches []storage.RangeFloatBatch
}

func (s rangeSetStub) RangeFloatBatches() ([]storage.RangeFloatBatch, bool) { return s.batches, true }
func rangeSelector(bs ...storage.RangeFloatBatch) *parser.VectorSelector {
	return &parser.VectorSelector{UnexpandedSeriesSet: rangeSetStub{storage.EmptySeriesSet(), bs}}
}

func TestRangeFloatBatchIdentity(t *testing.T) {
	ev := &evaluator{layouts: newInstantLayouts(1 << 20)}
	a, b := testRangeBatch(42, "a"), testRangeBatch(36, "b")
	check := func() {
		r := ev.rangeFloatCursor(t.Context(), rangeSelector(a, b))
		require.NotNil(t, r)
		want := append(append([]labels.Labels{}, a.metrics...), b.metrics...)
		for i, m := range want {
			actual, _ := r.next(i, nil)
			require.Equal(t, m, actual)
		}
	}
	check()
	check()
	require.Equal(t, 42, a.reads)
	require.Equal(t, 36, b.reads)
	require.Equal(t, uint64(1), ev.layouts.hits.Load())
	// Same first, last and count. A label set between them just changed.
	a.ids[9] = 200
	a.metrics[9] = labels.FromStrings("__name__", "counter_total", "id", "added")
	check()
	require.Equal(t, 84, a.reads)
	// A different snapshot can assign identical IDs to unrelated labels.
	b = testRangeBatch(36, "rotated")
	check()
	require.Equal(t, 36, b.reads)
	// Moving a boundary changes the shard pairing, even if total rows match.
	a.ids = append(a.ids, 201)
	a.metrics = append(a.metrics, labels.FromStrings("__name__", "counter_total", "id", "extra"))
	b.ids, b.metrics = b.ids[1:], b.metrics[1:]
	check()
	require.Equal(t, uint64(4), ev.layouts.misses.Load())
	require.Equal(t, uint64(1), ev.layouts.hits.Load())
}

func TestRangeFloatBatchFallback(t *testing.T) {
	ev := &evaluator{layouts: newInstantLayouts(1 << 20)}
	b := testRangeBatch(320, "a")
	b.callback = func(i int) error {
		if i == 30 {
			return errors.New("stale test snapshot")
		}
		return nil
	}
	require.Nil(t, ev.rangeFloatCursor(t.Context(), rangeSelector(b)))
	require.Empty(t, ev.layouts.byKey)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b.callback = func(i int) error {
		if i == 30 {
			cancel()
		}
		return nil
	}
	require.Nil(t, ev.rangeFloatCursor(ctx, rangeSelector(b)))
	require.Empty(t, ev.layouts.byKey)
	b.callback = nil
	sel := rangeSelector(b)
	sel.SkipHistogramBuckets = true
	require.Nil(t, ev.rangeFloatCursor(t.Context(), sel))
	sel.SkipHistogramBuckets = false
	sel.Series = []storage.Series{}
	require.Nil(t, ev.rangeFloatCursor(t.Context(), sel))
	require.Nil(t, ev.rangeFloatCursor(t.Context(), rangeSelector(testRangeBatch(63, "small"))))
	b.domain = nil
	require.Nil(t, ev.rangeFloatCursor(t.Context(), rangeSelector(b)))
	require.Empty(t, ev.layouts.byKey)
}

// A layout is shared but each caller gets an independent label cursor.
// Other reads can replace or evict the same key without changing this one.
func TestRangeFloatBatchConcurrentPublication(t *testing.T) {
	c := newInstantLayouts(24 << 10)
	domain := new(byte)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ev := &evaluator{layouts: c}
			b := testRangeBatch(80, "x")
			b.domain = domain
			id := fmt.Sprintf("distinct%d", i)
			b.ids[14] = uint32(100 + i)
			b.metrics[14] = labels.FromStrings("id", id)
			for j := 0; j < 100; j++ {
				r := ev.rangeFloatCursor(t.Context(), rangeSelector(b))
				if r == nil || r.metrics[14].Get("id") != id {
					t.Errorf("wrong labels for worker %d", i)
					return
				}
			}
		}()
	}
	wg.Wait()
	require.LessOrEqual(t, c.used, c.limit)
}
