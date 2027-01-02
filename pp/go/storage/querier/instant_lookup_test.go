package querier_test

import (
	"context"
	"errors"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

const stageInstantLookup = "instant_lookup"

func (s *QuerierStatsSuite) assertFusedPathOnce() {
	s.T().Helper()
	s.Equal(map[string]float64{
		"enqueue_to_start": 1, stageLSSQuery: 1, stageDataStorageQuery: 1,
		"shard_other": 1, "finish_to_wait": 1,
	}, s.counts(opSelectInstant, "prompp_querier_query_instant_path_executions_total"))
}

func (s *QuerierStatsSuite) TestFusedInstantLookupStages() {
	s.q.EnableInstantSelectCache()
	enqueued, returned := 0, 0
	s.head.onEnqueue = func(*statsTask) { enqueued++ }
	s.head.onPutTask = func(*statsTask) { returned++ }
	read := func(ctx context.Context, sorted bool, tasks int) map[string]float64 {
		s.T().Helper()
		enqueued, returned = 0, 0
		set := s.q.Select(ctx, sorted, &storage.SelectHints{Start: 1, End: 10}, s.matchers...)
		s.Require().NoError(set.Err())
		s.Require().Equal(tasks, enqueued)
		s.Require().Equal(tasks, returned)
		values := make(map[string]float64)
		for set.Next() {
			series := set.At()
			it := series.Iterator(nil)
			s.Require().Equal(chunkenc.ValFloat, it.Next())
			ts, value := it.At()
			s.Require().Equal(int64(10), ts)
			s.Require().Equal(chunkenc.ValNone, it.Next())
			key := series.Labels().Get("series")
			s.Require().NotContains(values, key)
			values[key] = value
		}
		s.Require().NoError(set.Err())
		return values
	}

	ctx := s.T().Context()
	batch := storage.WithInstantBatches(ctx)
	want := read(ctx, false, 2)
	s.Require().Len(want, 4)
	s.assertSelect(opSelectInstant)
	s.Require().Equal(want, read(batch, false, 1))
	s.Equal(map[string]float64{
		stageSemaphoreWait: 2, stagePrepare: 2, stageBuildResult: 2,
		stageLSSQuery: 1, stageDataStorageQuery: 1, stageInstantLookup: 1,
	}, s.counts(opSelectInstant, queryStageExecutions))
	s.Equal(map[string]float64{
		stageLSSQuery: 2, stageDataStorageQuery: 2,
	}, s.counts(opSelectInstant, shardStageExecutions))

	// Sorted streams and cache producers keep the two-task path.
	s.Require().Equal(want, read(batch, true, 2))
	if labels.LabelsStructSize == cppbridge.GoLabelsSize {
		cached := querier.NewInstantSelectCache().Context(batch)
		s.Require().Equal(want, read(cached, false, 2))
		s.Require().Equal(want, read(cached, false, 0))
	}
	s.Equal(float64(1), s.counts(opSelectInstant, queryStageExecutions)[stageInstantLookup])
	s.assertFusedPathOnce() // Excludes the sorted and two-task selections above.
}

func (s *QuerierStatsSuite) TestFusedInstantLookupWaitsOnSelectorError() {
	// Shard 0 fails before reading samples. Shard 1 must still finish its
	// deferred load before the query can release its pooled results.
	s.q.EnableInstantSelectCache()
	selectorErr, loadErr := errors.New("selector failed"), errors.New("load failed")
	s.shards[0].lss.selectorErr = selectorErr
	s.shards[1].ds.needLoad = true
	s.shards[1].loadErr = loadErr
	ctx := storage.WithInstantBatches(s.T().Context())
	set := s.q.Select(ctx, false, &storage.SelectHints{Start: 1, End: 10}, s.matchers...)
	s.Require().ErrorIs(set.Err(), selectorErr)
	s.Require().ErrorIs(set.Err(), loadErr)
	s.assertFusedPathOnce()
	s.Zero(s.shards[0].ds.instantCalls.Load())
	s.Equal(int64(1), s.shards[1].loadCalls.Load())
	s.Equal(map[string]float64{
		stageSemaphoreWait: 1, stagePrepare: 1, stageInstantLookup: 1, stageDataLoadWait: 1,
	}, s.counts(opSelectInstant, queryStageExecutions))
}

func (s *QuerierStatsSuite) TestFusedInstantLookupUnloadedSeries() {
	q := querier.NewQuerier(s.newUnloadableHead(), querier.NewNoOpShardedDeduplicator, 0, 5, 1, 0, s.metrics)
	defer func() { s.Require().NoError(q.Close()) }()
	q.EnableInstantSelectCache()
	ctx := storage.WithInstantBatches(s.T().Context())
	set := q.Select(ctx, false, &storage.SelectHints{Start: 1, End: 5}, s.matchers...)
	s.Require().NoError(set.Err())
	s.Require().True(set.Next())
	s.Require().Equal("0", set.At().Labels().Get("series"))
	it := set.At().Iterator(nil)
	s.Require().Equal(chunkenc.ValFloat, it.Next())
	ts, value := it.At()
	s.Equal(int64(5), ts)
	s.Equal(2.0, value)
	s.False(set.Next())
	s.Require().NoError(set.Err())
	s.Equal(map[string]float64{
		stageSemaphoreWait: 1, stagePrepare: 1, stageInstantLookup: 1,
		stageDataLoadWait: 1, stageBuildResult: 1,
	}, s.counts(opSelectInstant, queryStageExecutions))
}
