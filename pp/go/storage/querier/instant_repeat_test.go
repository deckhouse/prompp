package querier_test

import (
	"context"
	"math"
	"strconv"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/pp/go/storage/storagetest"
	"github.com/prometheus/prometheus/storage"
)

func (s *QuerierSuite) TestInstantRepeatReadLifetime() {
	if labels.LabelsStructSize != cppbridge.GoLabelsSize {
		s.T().Skip("native batch cursor requires matching Go label representation")
	}
	h := s.head
	s.T().Cleanup(func() { s.Require().NoError(h.Close()) })
	series := make([]storagetest.TimeSeries, 150)
	for i := range series {
		series[i] = storagetest.TimeSeries{
			Labels:  labels.FromStrings("__name__", "repeat_test", "instance", strconv.Itoa(i)),
			Samples: []cppbridge.Sample{{Timestamp: 1000, Value: float64(i)}},
		}
	}
	s.appendTimeSeries(series)
	newQuery := func() *querier.MultiQuerier {
		child := querier.NewQuerier(h, querier.NewNoOpShardedDeduplicator, 100, 3000, 1, 0, nil)
		child.EnableInstantSelectCache()
		return querier.NewMultiQuerier([]storage.Querier{child})
	}
	ctx := storage.WithInstantBatches(s.context)
	m := labels.MustNewMatcher(labels.MatchEqual, "__name__", "repeat_test")
	hints := &storage.SelectHints{Start: 100, End: 3000}
	q := newQuery()
	first := q.Select(ctx, false, hints, m)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	for _, bad := range []context.Context{s.context, cancelled, querier.NewInstantSelectCache().Context(ctx)} {
		_, ok := q.RepeatInstantRead(bad, first)
		s.Require().False(ok)
	}
	other := newQuery()
	_, ok := other.RepeatInstantRead(ctx, first)
	s.Require().False(ok)
	s.Require().NoError(other.Close())
	matrix := q.Select(ctx, false, &storage.SelectHints{Start: 100, End: 3000, Range: 100}, m)
	_, ok = q.RepeatInstantRead(ctx, matrix)
	s.Require().False(ok)

	fork, ok := q.RepeatInstantRead(ctx, first)
	s.Require().True(ok)
	s.Require().True(first.Next())
	_, ok = q.RepeatInstantRead(ctx, first)
	s.Require().False(ok, "an advanced cursor cannot be used to make another read")
	// Advancing the original cannot consume a row or fill a label slot in
	// the new read. Conversely, decoding all labels on the new path must
	// leave the ordinary Next/At fallback of the original intact.
	view := fork.(storage.InstantBatchSet)
	batches, ok := view.InstantBatches()
	s.Require().True(ok)
	n := 0
	for _, batch := range batches {
		for i := 0; i < batch.Rows(); i++ {
			_, ts, f := batch.Row(i)
			row, err := batch.RowLabels(i)
			s.Require().NoError(err)
			s.Require().Equal(int64(1000), ts)
			s.Require().Equal(strconv.Itoa(int(f)), row.Get("instance"))
			n++
		}
	}
	s.Require().Equal(len(series), n)
	n = 0
	for more := true; more; more = first.Next() {
		s.Require().True(fork.Next())
		s.Require().NotSame(first.At(), fork.At())
		s.Require().Equal(first.At().Labels(), fork.At().Labels())
		n++
	}
	s.Require().False(fork.Next())
	s.Require().Equal(len(series), n)
	s.Require().NoError(first.Err())
	s.Require().NoError(fork.Err())
	s.Require().Empty(fork.Warnings())
	// Close must invalidate an unread fork too, before the head releases
	// the underlying snapshots. A subsequent query sees the next scrape.
	unread, ok := q.RepeatInstantRead(ctx, q.Select(ctx, false, hints, m))
	s.Require().True(ok)
	s.Require().NoError(q.Close())
	_, ok = unread.(storage.InstantBatchSet).InstantBatches()
	s.Require().False(ok)
	s.Require().False(unread.Next())
	for i := range series {
		series[i].Samples = []cppbridge.Sample{{Timestamp: 2000, Value: float64(i + 1000)}}
	}
	s.appendTimeSeries(series)
	q = newQuery()
	latest, ok := q.RepeatInstantRead(ctx, q.Select(ctx, false, hints, m))
	s.Require().True(ok)
	batches, ok = latest.(storage.InstantBatchSet).InstantBatches()
	s.Require().True(ok)
	n = 0
	for _, batch := range batches {
		for i := 0; i < batch.Rows(); i++ {
			_, ts, f := batch.Row(i)
			s.Require().Equal(int64(2000), ts)
			s.Require().GreaterOrEqual(f, float64(1000))
			n++
		}
	}
	s.Require().Equal(len(series), n)
	s.Require().NoError(q.Close())
}

func (s *QuerierSuite) TestInstantRepeatAcrossScrape() {
	if labels.LabelsStructSize != cppbridge.GoLabelsSize {
		s.T().Skip("native batch cursor requires matching Go label representation")
	}
	h := s.head
	s.T().Cleanup(func() { s.Require().NoError(h.Close()) })
	row := func(id string, t int64, v float64) storagetest.TimeSeries {
		return storagetest.TimeSeries{
			Labels:  labels.FromStrings("__name__", "repeat_race", "instance", id),
			Samples: []cppbridge.Sample{{Timestamp: t, Value: v}},
		}
	}
	s.appendTimeSeries([]storagetest.TimeSeries{row("old", 1000, 7), row("retained", 1000, 9)})
	child := querier.NewQuerier(h, querier.NewNoOpShardedDeduplicator, 100, 3000, 1, 0, nil)
	child.EnableInstantSelectCache()
	q := querier.NewMultiQuerier([]storage.Querier{child})
	defer func() { s.Require().NoError(q.Close()) }()
	ctx := storage.WithInstantBatches(s.context)
	m := labels.MustNewMatcher(labels.MatchEqual, "__name__", "repeat_race")
	read := func() storage.SeriesSet { return q.Select(ctx, false, &storage.SelectHints{Start: 100, End: 3000}, m) }
	first := read()
	s.appendTimeSeries([]storagetest.TimeSeries{row("old", 2000, math.Float64frombits(value.StaleNaN)), row("retained", 2000, 10), row("added", 2000, 11)})
	fork, ok := q.RepeatInstantRead(ctx, first)
	s.Require().True(ok)
	fresh := read()
	// Inspect the raw bits. Comparing NaNs as floats would hide a change
	// between a Prometheus stale marker and a computational NaN.
	type point struct {
		t    int64
		bits uint64
	}
	collect := func(set storage.SeriesSet) map[string]point {
		bs, ok := set.(storage.InstantBatchSet).InstantBatches()
		s.Require().True(ok)
		out := make(map[string]point)
		for _, b := range bs {
			for j := 0; j < b.Rows(); j++ {
				ls, err := b.RowLabels(j)
				s.Require().NoError(err)
				id := ls.Get("instance")
				s.Require().NotContains(out, id)
				_, ts, v := b.Row(j)
				out[id] = point{ts, math.Float64bits(v)}
			}
		}
		return out
	}
	old := map[string]point{"old": {1000, math.Float64bits(7)}, "retained": {1000, math.Float64bits(9)}}
	s.Require().Equal(old, collect(fork))
	s.Require().Equal(old, collect(first))
	s.Require().Equal(map[string]point{"old": {2000, value.StaleNaN}, "retained": {2000, math.Float64bits(10)}, "added": {2000, math.Float64bits(11)}}, collect(fresh))
}

// Exercise the row budget with real native batch types and one shared
// label ID. Populating 65k distinct head series would test ingestion
// instead of the fork's cumulative bound across shards.
type sizedRepeatChild struct {
	*Querier
	set storage.SeriesSet
}

func (c *sizedRepeatChild) Select(context.Context, bool, *storage.SelectHints, ...*labels.Matcher) storage.SeriesSet {
	return c.set
}

func (s *QuerierSuite) TestInstantRepeatRowBudget() {
	if labels.LabelsStructSize != cppbridge.GoLabelsSize {
		s.T().Skip("native batch cursor requires matching Go label representation")
	}
	h := s.head
	s.T().Cleanup(func() { s.Require().NoError(h.Close()) })
	child := querier.NewQuerier(h, querier.NewNoOpShardedDeduplicator, 100, 3000, 1, 0, nil)
	child.EnableInstantSelectCache()
	mock := &sizedRepeatChild{Querier: child}
	q := querier.NewMultiQuerier([]storage.Querier{mock})
	defer func() { s.Require().NoError(q.Close()) }()
	ctx := storage.WithInstantBatches(s.context)
	lss := cppbridge.NewQueryableLssStorage()
	id := lss.FindOrEmplace(model.NewLabelSetBuilder().Set("row", "one").Build()).LabelSetID
	snap := lss.CreateLabelSetSnapshot()
	slots := querier.NewInstantSeriesSlice(65537, 1000)
	for i := range slots {
		slots[i].SeriesID = id
	}
	for _, n := range []int{65536, 65537} {
		mock.set = querier.NewConcatShardSeriesSet([]storage.SeriesSet{
			querier.NewInstantSeriesSet(slots[:32768], snap, 0),
			querier.NewInstantSeriesSet(slots[32768:n], snap, 0),
		})
		original := q.Select(ctx, false, &storage.SelectHints{Start: 100, End: 3000})
		fork, ok := q.RepeatInstantRead(ctx, original)
		s.Require().Equal(n == 65536, ok)
		if !ok {
			s.Require().Nil(fork)
		}
		// Rejecting a large read must not advance or discard the original.
		bs, ok := original.(storage.InstantBatchSet).InstantBatches()
		s.Require().True(ok)
		s.Require().Len(bs, 2)
		s.Require().Equal(n, bs[0].Rows()+bs[1].Rows())
	}
}
