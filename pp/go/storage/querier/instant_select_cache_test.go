//go:build !slicelabels && !dedupelabels

package querier_test

import (
	"context"
	"errors"
	"math"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/storage/head/head"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/pp/go/storage/storagetest"
	"github.com/prometheus/prometheus/pp/go/util/locker"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

const (
	// instantCacheTestSeries labels the fixture's series within the same metric.
	instantCacheTestSeries = "series"
	// instantCacheTestMetric selects the standard stage statistics test fixture.
	instantCacheTestMetric = "stage_metric"
	// instantCacheTestAggregation supplies the function hint ignored by the instant selection.
	instantCacheTestAggregation = "sum"
	// instantCacheTestTimeout guards blocked producer and waiter tests against deadlocks.
	instantCacheTestTimeout = 2 * time.Second
)

// InstantSelectCacheSuite measures real LSS and instant data storage reads through an active-head querier.
type InstantSelectCacheSuite struct {
	suite.Suite
	ctx      context.Context
	head     *statsHead
	shards   []*statsShard
	metrics  *querier.Metrics
	matchers []*labels.Matcher
	hints    *storage.SelectHints
	q        *statsQuerier
}

func TestInstantSelectCacheSuite(t *testing.T) {
	suite.Run(t, new(InstantSelectCacheSuite))
}

func (s *InstantSelectCacheSuite) SetupTest() {
	previousInstant := querier.InstantQueryFeature
	querier.InstantQueryFeature = true
	s.T().Cleanup(func() { querier.InstantQueryFeature = previousInstant })

	s.ctx = querier.NewInstantSelectCache().Context(s.T().Context())
	s.metrics = querier.NewMetrics(prometheus.NewRegistry(), querier.QueryableAppenderSource)
	s.head, s.shards = s.newHead("cache-head")
	s.q = s.newQuerier(s.head, -10, 10, true)
	s.matchers = []*labels.Matcher{
		labels.MustNewMatcher(labels.MatchEqual, labels.MetricName, instantCacheTestMetric),
		labels.MustNewMatcher(labels.MatchNotEqual, instantCacheTestSeries, "unused"),
	}
	s.hints = &storage.SelectHints{Start: -10, End: 10}
}

func (s *InstantSelectCacheSuite) TestBudget() {
	for _, tc := range []struct {
		name    string
		entries int
		bytes   int
		prime   bool
	}{
		{name: "row allocation", entries: 2, bytes: 65},
		{name: "owned labels", entries: 2, bytes: 95},
		{name: "phase bytes", entries: 2, bytes: 170, prime: true},
		{name: "entry count", entries: 1, bytes: 1 << 20, prime: true},
	} {
		s.Run(tc.name, func() {
			// Arrange
			ctx := querier.NewInstantSelectCacheForTest(tc.entries, tc.bytes).Context(s.T().Context())
			first := labels.MustNewMatcher(labels.MatchEqual, instantCacheTestSeries, "0")
			second := labels.MustNewMatcher(labels.MatchEqual, instantCacheTestSeries, "2")
			metric := s.matchers[0]
			lssCalls := s.shards[0].lss.selectorCalls.Load()
			dsCalls := s.shards[0].ds.instantCalls.Load()
			if tc.prime {
				s.Require().Len(s.read(s.q.Select(ctx, false, s.hints, metric, first)), 1)
				lssCalls++
				dsCalls++
			}

			// Act
			firstRead := s.read(s.q.Select(ctx, false, s.hints, metric, second))
			secondRead := s.read(s.q.Select(ctx, false, s.hints, metric, second))

			// Assert
			s.Require().Len(firstRead, 1)
			s.Equal(firstRead, secondRead)
			s.Equal(lssCalls+2, s.shards[0].lss.selectorCalls.Load(), "each rejected reader matches labels only once")
			s.Equal(dsCalls+2, s.shards[0].ds.instantCalls.Load(), "each rejected reader loads data only once")
			if tc.prime {
				s.Require().Len(s.read(s.q.Select(ctx, false, s.hints, metric, first)), 1)
				s.Equal(lssCalls+2, s.shards[0].lss.selectorCalls.Load(), "rejection must not evict an admitted key")
				s.Equal(dsCalls+2, s.shards[0].ds.instantCalls.Load(), "rejection must not evict an admitted key")
			}
		})
	}
}

func (s *InstantSelectCacheSuite) TestBypassUnsupportedSelections() {
	// Arrange
	instant := s.newQuerier(s.head, 10, 10, true)
	inactive := s.newQuerier(s.head, 10, 10, false)
	unsupported := []*storage.SelectHints{
		nil,
		{Step: 1},
		{Range: 1},
		{Limit: 1},
		{ShardCount: 2},
		{ShardIndex: 1},
		{DisableTrimming: true},
	}

	// Act
	for _, hints := range unsupported {
		for range 2 {
			s.Require().Len(s.read(instant.Select(s.ctx, false, hints, s.matchers...)), 4)
		}
	}
	for range 2 {
		s.Require().Len(s.read(inactive.Select(s.ctx, false, s.hints, s.matchers...)), 4)
		set := s.q.Select(s.ctx, false, &storage.SelectHints{Start: -10, End: 10, Step: 1}, s.matchers...)
		s.Require().NoError(set.Err())
	}

	// Assert
	for _, sh := range s.shards {
		s.Equal(int64(2*(len(unsupported)+1)), sh.ds.instantCalls.Load())
		s.Equal(int64(2), sh.ds.rangeCalls.Load())
		s.Equal(int64(2*(len(unsupported)+2)), sh.lss.selectorCalls.Load())
	}
}

func (s *InstantSelectCacheSuite) TestCancelledProducerLetsWaiterLoad() {
	// Arrange
	started, release := s.blockInstantRead()
	producerCtx, cancel := context.WithCancel(s.ctx)
	defer cancel()

	// Act
	producer := s.selectAsync(producerCtx)
	awaitInstantSelect(s.T(), started)
	waitCtx, waiting := newInstantSelectWaitContext(s.ctx)
	waiter := s.selectAsync(waitCtx)
	awaitInstantSelect(s.T(), waiting)
	cancel()
	release()

	// Assert
	s.Require().ErrorIs(awaitInstantSelect(s.T(), producer).Err(), context.Canceled)
	s.Require().Len(s.read(awaitInstantSelect(s.T(), waiter)), 4)
	s.Require().Len(s.read(s.q.Select(s.ctx, false, s.hints, s.matchers...)), 4)
	s.requireCalls(2, 2)
}

func (s *InstantSelectCacheSuite) TestCancelledWaiterDoesNotCancelProducer() {
	// Arrange
	started, release := s.blockInstantRead()
	waitCtx, cancel := context.WithCancel(s.ctx)
	defer cancel()

	// Act
	producer := s.selectAsync(s.ctx)
	awaitInstantSelect(s.T(), started)
	observedCtx, waiting := newInstantSelectWaitContext(waitCtx)
	waiter := s.selectAsync(observedCtx)
	awaitInstantSelect(s.T(), waiting)
	followerCtx, following := newInstantSelectWaitContext(s.ctx)
	follower := s.selectAsync(followerCtx)
	awaitInstantSelect(s.T(), following)
	cancel()
	waitErr := awaitInstantSelect(s.T(), waiter).Err()
	release()

	// Assert
	s.Require().ErrorIs(waitErr, context.Canceled)
	s.Require().ErrorIs(s.q.Select(waitCtx, false, s.hints, s.matchers...).Err(), context.Canceled)
	s.Require().Len(s.read(awaitInstantSelect(s.T(), producer)), 4)
	s.Require().Len(s.read(awaitInstantSelect(s.T(), follower)), 4)
	s.requireCalls(1, 1)
}

func (s *InstantSelectCacheSuite) TestClosedSemaphoreDoesNotPublishEmpty() {
	// Arrange
	s.head.acquireErr = locker.ErrSemaphoreClosed

	// Act
	empty := s.read(s.q.Select(s.ctx, false, s.hints, s.matchers...))
	s.head.acquireErr = nil
	live := s.read(s.q.Select(s.ctx, false, s.hints, s.matchers...))
	hit := s.read(s.q.Select(s.ctx, false, s.hints, s.matchers...))

	// Assert
	s.Empty(empty)
	s.Require().Len(live, 4)
	s.Equal(live, hit)
	s.requireCalls(1, 1)
}

func (s *InstantSelectCacheSuite) TestErrorsAreNotSharedWithWaiters() {
	// Arrange
	selectorErr := errors.New("test selector failure")
	started, gate := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	s.T().Cleanup(release)
	for i, sh := range s.shards {
		sh.lss.onSelector = func(call int64) error {
			if call != 1 {
				return nil
			}
			if i == 0 {
				close(started)
				<-gate
			}

			return selectorErr
		}
	}

	// Act
	producer := s.selectAsync(s.ctx)
	awaitInstantSelect(s.T(), started)
	waitCtx, waiting := newInstantSelectWaitContext(s.ctx)
	waiter := s.selectAsync(waitCtx)
	awaitInstantSelect(s.T(), waiting)
	release()

	// Assert
	s.Require().ErrorIs(awaitInstantSelect(s.T(), producer).Err(), selectorErr)
	s.Require().Len(s.read(awaitInstantSelect(s.T(), waiter)), 4)
	s.requireCalls(2, 1)
}

func (s *InstantSelectCacheSuite) TestKeyAndContextIsolation() {
	// Arrange
	reversed := slices.Clone(s.matchers)
	slices.Reverse(reversed)
	otherHead, otherShards := s.newHead("cache-other-head")
	other := s.newQuerier(otherHead, -10, 10, true)
	narrower := s.newQuerier(s.head, -5, 10, true)
	wider := s.newQuerier(s.head, -100, 100, true)
	otherScope := querier.NewInstantSelectCache().Context(s.T().Context())

	// Act
	first := s.read(s.q.Select(s.ctx, false, s.hints, s.matchers...))
	decorated := *s.hints
	decorated.Start = -100 // The original querier clamps to -10.
	decorated.End = 100
	decorated.Func, decorated.By, decorated.Grouping = instantCacheTestAggregation, true, []string{instantCacheTestSeries}
	sameWindow := s.read(s.q.Select(s.ctx, false, &decorated, reversed...))
	sameEffectiveWindow := s.read(wider.Select(s.ctx, false, s.hints, reversed...))

	// Assert equivalent matcher order, function hints and effective bounds are a hit.
	s.Require().Len(first, 4)
	s.Equal(first, sameWindow)
	s.Equal(first, sameEffectiveWindow)
	s.Equal(s.matchers[1], reversed[0], "cache key encoding must not reorder the selector")
	s.requireCalls(1, 1)

	// Distinct head, start, end, matcher, scope and order must each read again.
	s.Equal(first, s.read(other.Select(s.ctx, false, s.hints, s.matchers...)))
	for _, sh := range otherShards {
		s.Equal(int64(1), sh.lss.selectorCalls.Load())
		s.Equal(int64(1), sh.ds.instantCalls.Load())
	}
	s.Equal(first, s.read(narrower.Select(s.ctx, false, s.hints, s.matchers...)))
	earlier := *s.hints
	earlier.End = 5
	window := s.read(s.q.Select(s.ctx, false, &earlier, s.matchers...))
	s.Require().Len(window, 4)
	s.Equal(int64(0), window[0].timestamp)
	s.Equal(first, s.read(s.q.Select(s.ctx, false, s.hints, s.matchers[:1]...)))
	s.Equal(first, s.read(s.q.Select(otherScope, false, s.hints, s.matchers...)))
	s.Equal(first, s.read(s.q.Select(s.T().Context(), false, s.hints, s.matchers...)))
	sorted := s.read(s.q.Select(s.ctx, true, s.hints, s.matchers...))
	s.NotEqual(first, sorted)
	s.Equal(sorted, s.read(s.q.Select(s.ctx, true, s.hints, reversed...)))
	s.requireCalls(7, 7)
}

func (s *InstantSelectCacheSuite) TestLoadErrorIsNotPublished() {
	// Arrange
	loadErr := errors.New("test data load failure")
	s.shards[0].ds.needLoad = true
	s.shards[0].loadErr = loadErr

	// Act
	failed := s.q.Select(s.ctx, false, s.hints, s.matchers...)
	s.shards[0].ds.needLoad = false
	s.shards[0].loadErr = nil
	recovered := s.read(s.q.Select(s.ctx, false, s.hints, s.matchers...))

	// Assert
	s.Require().ErrorIs(failed.Err(), loadErr)
	s.Require().Len(recovered, 4)
	s.Equal(recovered, s.read(s.q.Select(s.ctx, false, s.hints, s.matchers...)))
	s.requireCalls(2, 2)
}

func (s *InstantSelectCacheSuite) TestOrderAndIndependentCursors() {
	for _, sortSeries := range []bool{false, true} {
		// Arrange
		baseline := s.read(s.q.Select(s.T().Context(), sortSeries, s.hints, s.matchers...))
		s.Require().Len(baseline, 4)
		producer := s.q.Select(s.ctx, sortSeries, s.hints, s.matchers...)
		hit := s.q.Select(s.ctx, sortSeries, s.hints, s.matchers...)
		s.Require().True(producer.Next())
		firstSeries := producer.At()
		firstIterator := firstSeries.Iterator(nil)

		// Act
		s.Require().True(hit.Next())
		otherIterator := hit.At().Iterator(nil)
		s.Require().True(producer.Next())

		// Assert
		s.Equal(baseline[0], s.readRow(firstSeries, firstIterator))
		s.Equal(baseline[0], s.readRow(hit.At(), otherIterator))
		s.Equal(baseline[1], s.readRow(producer.At(), producer.At().Iterator(firstIterator)))
		s.Equal(baseline[1:], s.read(hit))
		s.Equal(baseline[2:], s.read(producer))
	}
	s.requireCalls(4, 4)
}

func (s *InstantSelectCacheSuite) TestStaleSampleAndSuccessfulEmpty() {
	// Arrange
	fixture := s.shards[0].Shard
	storagetest.MustAppendTimeSeriesToLSSAndDataStorage(fixture.LSS(), fixture.DataStorage(), storagetest.TimeSeries{
		Labels: labels.FromStrings(labels.MetricName, "cache_stale"),
		Samples: []cppbridge.Sample{
			{Timestamp: 8, Value: 1},
			{Timestamp: 9, Value: math.Float64frombits(value.StaleNaN)},
		},
	})
	stale := labels.MustNewMatcher(labels.MatchEqual, labels.MetricName, "cache_stale")
	absent := labels.MustNewMatcher(labels.MatchEqual, labels.MetricName, "cache_absent")
	beforeFirstSample := *s.hints
	beforeFirstSample.End = 5

	// Act
	first := s.read(s.q.Select(s.ctx, false, s.hints, stale))
	hit := s.read(s.q.Select(s.ctx, false, s.hints, stale))
	empty := s.read(s.q.Select(s.ctx, false, s.hints, absent))
	emptyHit := s.read(s.q.Select(s.ctx, false, s.hints, absent))
	missingSample := s.read(s.q.Select(s.ctx, false, &beforeFirstSample, stale))
	missingSampleHit := s.read(s.q.Select(s.ctx, false, &beforeFirstSample, stale))

	// Assert
	s.Require().Len(first, 1)
	s.Equal(value.StaleNaN, first[0].valueBits)
	s.Equal(int64(9), first[0].timestamp)
	s.Equal(first, hit)
	s.Empty(empty)
	s.Empty(emptyHit)
	s.Empty(missingSample)
	s.Empty(missingSampleHit)
	s.Equal(int64(2), s.shards[0].ds.instantCalls.Load())
	s.Zero(s.shards[1].ds.instantCalls.Load())
	for _, sh := range s.shards {
		s.Equal(int64(3), sh.lss.selectorCalls.Load())
	}
}

// blockInstantRead suspends the first data storage call on one shard until the test releases it.
func (s *InstantSelectCacheSuite) blockInstantRead() (<-chan struct{}, func()) {
	started, gate := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	s.T().Cleanup(release)
	s.shards[0].ds.onInstant = func(call int64) {
		if call == 1 {
			close(started)
			<-gate
		}
	}

	return started, release
}

// newHead wraps a real stage statistics head with counting shards under the given cache identity.
func (s *InstantSelectCacheSuite) newHead(id string) (*statsHead, []*statsShard) {
	raw := newStageStatsHead(s.T(), 4, numberOfShards)
	shards := make([]*statsShard, len(raw.Shards()))
	for i, sh := range raw.Shards() {
		shards[i] = newStatsShard(sh)
	}

	engine := head.NewHead(id, shards, func(sh *statsShard, _ uint16) *statsShard { return sh }, nil, 0, nil)
	s.T().Cleanup(func() { s.Require().NoError(engine.Close()) })

	return &statsHead{Head: engine}, shards
}

// newQuerier opens the selected head over the given time bounds, opting in only for active sources.
func (s *InstantSelectCacheSuite) newQuerier(h *statsHead, mint, maxt int64, eligible bool) *statsQuerier {
	q := querier.NewQuerier(h, querier.NewNoOpShardedDeduplicator, mint, maxt, nil, s.metrics)
	if eligible {
		q.EnableInstantSelectCache()
	}

	require := s.Require()
	s.T().Cleanup(func() { require.NoError(q.Close()) })

	return q
}

// read converts a series set into comparable snapshots of the labels and exact sample bits.
func (s *InstantSelectCacheSuite) read(set storage.SeriesSet) []instantSelectTestRow {
	s.T().Helper()
	s.Require().NoError(set.Err())
	rows := []instantSelectTestRow{}
	var iter chunkenc.Iterator
	for set.Next() {
		series := set.At()
		iter = series.Iterator(iter)
		rows = append(rows, s.readRow(series, iter))
	}

	s.Require().NoError(set.Err())
	s.Empty(set.Warnings())

	return rows
}

// readRow checks that an instant series carries exactly one sample.
func (s *InstantSelectCacheSuite) readRow(series storage.Series, iter chunkenc.Iterator) instantSelectTestRow {
	s.T().Helper()
	s.Require().Equal(chunkenc.ValFloat, iter.Next())
	ts, v := iter.At()
	s.Require().Equal(chunkenc.ValNone, iter.Next())

	return instantSelectTestRow{labels: series.Labels().String(), timestamp: ts, valueBits: math.Float64bits(v)}
}

// requireCalls asserts that each shard made the expected count of underlying reads.
func (s *InstantSelectCacheSuite) requireCalls(lss, instant int64) {
	s.T().Helper()
	for _, sh := range s.shards {
		s.Equal(lss, sh.lss.selectorCalls.Load())
		s.Equal(instant, sh.ds.instantCalls.Load())
	}
}

// selectAsync selects the shared fixture key from a distinct caller and context.
func (s *InstantSelectCacheSuite) selectAsync(ctx context.Context) <-chan storage.SeriesSet {
	q, hints, matchers := s.q, s.hints, s.matchers
	result := make(chan storage.SeriesSet, 1)
	go func() {
		result <- q.Select(ctx, false, hints, matchers...)
	}()

	return result
}

// instantSelectTestRow preserves the bits of ordinary, NaN and stale samples for comparison.
type instantSelectTestRow struct {
	labels    string
	timestamp int64
	valueBits uint64
}

// instantSelectWaitContext observes when a waiter has reached the cancellable wait select.
type instantSelectWaitContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

// newInstantSelectWaitContext wraps a cache context and reports its first wait.
func newInstantSelectWaitContext(ctx context.Context) (context.Context, <-chan struct{}) {
	waiting := make(chan struct{})

	return &instantSelectWaitContext{Context: ctx, waiting: waiting}, waiting
}

// Done reports the point where the caller begins an independently cancellable wait.
func (c *instantSelectWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })

	return c.Context.Done()
}

// awaitInstantSelect stops a broken concurrency test at the blocked step.
func awaitInstantSelect[T any](t *testing.T, result <-chan T) T {
	t.Helper()
	select {
	case v := <-result:
		return v
	case <-time.After(instantCacheTestTimeout):
		require.FailNow(t, "instant select did not reach the expected step")
		var zero T

		return zero
	}
}
