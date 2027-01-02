package querier_test

import (
	"context"

	"github.com/prometheus/prometheus/storage"
)

// Exercise a request that was admitted successfully and then cancelled
// with work in the queue. Cancellation must never leak a pooled task.
func (s *QuerierStatsSuite) TestCancelledBeforeShardLookup() {
	s.q.EnableInstantSelectCache()
	ctx, cancel := context.WithCancel(storage.WithInstantBatches(s.T().Context()))
	defer cancel()
	submitted, returned := 0, 0
	s.head.onEnqueue = func(*statsTask) { submitted++; cancel() }
	s.head.onPutTask = func(*statsTask) { returned++ }
	set := s.q.Select(ctx, false, &storage.SelectHints{Start: 1, End: 10}, s.matchers...)
	s.Require().ErrorIs(set.Err(), context.Canceled)
	s.Require().Equal(1, submitted)
	s.Require().Equal(submitted, returned)
	for _, shard := range s.shards {
		s.Zero(shard.ds.instantCalls.Load())
	}
	s.assertFusedPathOnce()
}
