package querier

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"unsafe"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/logger"
	"github.com/prometheus/prometheus/pp/go/model"
	"github.com/prometheus/prometheus/pp/go/util/locker"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/util/annotations"
)

// InstantQueryFeature is a feature flag for instant query when hints step is 0 and range is 0.
var InstantQueryFeature = false

const (
	// lssQueryInstantQuerySelector name of task.
	lssQueryInstantQuerySelector = "lss_query_instant_query_selector"
	// lssQueryRangeQuerySelector name of task.
	lssQueryRangeQuerySelector = "lss_query_range_query_selector"
	// lssQuerySeriesCountSelector name of task.
	lssQuerySeriesCountSelector = "lss_query_series_count_selector"
	// lssLabelValuesQuerier name of task.
	lssLabelValuesQuerier = "lss_label_values_querier"
	// lssLabelNamesQuerier name of task.
	lssLabelNamesQuerier = "lss_label_names_querier"

	// dsQueryInstantQuerier name of task.
	dsQueryInstantQuerier = "data_storage_query_instant_querier"
	// dsQueryRangeQuerier name of task.
	dsQueryRangeQuerier = "data_storage_query_range_querier"

	// DefaultInstantQueryValueNotFoundTimestampValue default value for not found timestamp value.
	DefaultInstantQueryValueNotFoundTimestampValue int64 = 0
)

//
// Querier
//

// Querier provides querying access over time series data of a fixed time range.
type Querier[
	TTask Task,
	TDataStorage DataStorage,
	TLSS LSS,
	TShard Shard[TDataStorage, TLSS],
	THead Head[TTask, TDataStorage, TLSS, TShard],
] struct {
	mint             int64
	maxt             int64
	head             THead
	deduplicatorCtor deduplicatorCtor
	closer           func() error
	metrics          *Metrics
	results          queryResults[storage.Series, []*cppbridge.DataStorageSerializedData]
	// instantSelectCacheEligible is set only for the active head picked by the storage adapter.
	instantSelectCacheEligible bool
}

// NewQuerier init new [Querier].
func NewQuerier[
	TTask Task,
	TDataStorage DataStorage,
	TLSS LSS,
	TShard Shard[TDataStorage, TLSS],
	THead Head[TTask, TDataStorage, TLSS, TShard],
](
	head THead,
	deduplicatorCtor deduplicatorCtor,
	mint, maxt int64,
	closer func() error,
	metrics *Metrics,
) *Querier[TTask, TDataStorage, TLSS, TShard, THead] {
	return &Querier[TTask, TDataStorage, TLSS, TShard, THead]{
		mint:             mint,
		maxt:             maxt,
		head:             head,
		deduplicatorCtor: deduplicatorCtor,
		closer:           closer,
		metrics:          metrics,
	}
}

// Close releases every outstanding [Querier.Select] result. It must not overlap with use of the querier or its results.
//
//revive:disable-next-line:confusing-naming // other type of querier.
func (q *Querier[TTask, TDataStorage, TLSS, TShard, THead]) Close() error {
	q.results.releaseAll(func(buffers []*cppbridge.DataStorageSerializedData) {
		if buffers != nil {
			closeSerializedData(buffers)
			q.head.PoolProvider().PutSerializedData(buffers)
		}
	})

	if q.closer != nil {
		return q.closer()
	}

	return nil
}

// EnableInstantSelectCache marks this querier as the adapter's active head, whose ID must identify
// that head instance. Call it before using the querier. Select still requires an explicit cache context.
func (q *Querier[TTask, TDataStorage, TLSS, TShard, THead]) EnableInstantSelectCache() {
	q.instantSelectCacheEligible = true
}

// LabelNames returns label values present in the head for the specific label name.
//
//revive:disable-next-line:confusing-naming // other type of querier.
func (q *Querier[TTask, TDataStorage, TLSS, TShard, THead]) LabelNames(
	ctx context.Context,
	hints *storage.LabelHints,
	matchers ...*labels.Matcher,
) ([]string, annotations.Annotations, error) {
	return queryLabelNames(
		ctx,
		q.head,
		q.deduplicatorCtor,
		q.metrics.startQuery(operationLabelNames),
		lssLabelNamesQuerier,
		hints,
		matchers...,
	)
}

// LabelValues returns label values present in the head for the specific label name
// that are within the time range mint to maxt. If matchers are specified the returned
// result set is reduced to label values of metrics matching the matchers.
//
//revive:disable-next-line:confusing-naming // other type of querier.
func (q *Querier[TTask, TDataStorage, TLSS, TShard, THead]) LabelValues(
	ctx context.Context,
	name string,
	hints *storage.LabelHints,
	matchers ...*labels.Matcher,
) ([]string, annotations.Annotations, error) {
	return queryLabelValues(
		ctx,
		name,
		q.head,
		q.deduplicatorCtor,
		q.metrics.startQuery(operationLabelValues),
		lssLabelValuesQuerier,
		hints,
		matchers...,
	)
}

// Select returns a set of series that matches the given label matchers.
// Consume the set and any sample iterators before calling [Querier.Close].
//
//revive:disable-next-line:confusing-naming // other type of querier.
func (q *Querier[TTask, TDataStorage, TLSS, TShard, THead]) Select(
	ctx context.Context,
	sortSeries bool,
	hints *storage.SelectHints,
	matchers ...*labels.Matcher,
) storage.SeriesSet {
	if q.results.isClosed {
		return storage.EmptySeriesSet()
	}

	if q.mint == q.maxt {
		return q.selectInstant(ctx, sortSeries, hints, matchers...)
	}

	if InstantQueryFeature && hints != nil && hints.Step == 0 && hints.Range == 0 {
		return q.selectInstant(ctx, sortSeries, hints, matchers...)
	}

	return q.selectRange(ctx, sortSeries, hints, matchers...)
}

// SeriesCount returns the number of head series that match the given label matchers. It runs only
// the label set query and does not read the series data.
func (q *Querier[TTask, TDataStorage, TLSS, TShard, THead]) SeriesCount(
	ctx context.Context,
	matchers ...*labels.Matcher,
) (int, error) {
	resources, err := beginSelectQuery(ctx, q.head, q.metrics, operationSeriesCount)
	if err != nil {
		if errors.Is(err, locker.ErrSemaphoreClosed) {
			return 0, nil
		}

		return 0, err
	}

	defer resources.releaseTemporary()

	if err = queryLss(lssQuerySeriesCountSelector, q.head, matchers, false, &resources); err != nil {
		return 0, err
	}

	count := 0
	for _, result := range resources.lssQueryResults {
		if result != nil {
			count += result.Len()
		}
	}

	return count, nil
}

// readInstant loads one selection and optionally materializes it for an in-flight cache entry.
//
//revive:disable-next-line:function-length long but readable.
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (q *Querier[TTask, TDataStorage, TLSS, TShard, THead]) readInstant(
	ctx context.Context,
	window instantSelectWindow,
	matchers []*labels.Matcher,
	load *instantSelectLoad,
) storage.SeriesSet {
	if load != nil {
		defer load.finish(ctx)
	}

	mint, maxt, sortSeries := window.mint, window.maxt, window.sortSeries
	maxSeries := window.maxSeries
	if maxSeries == 0 {
		maxSeries = math.MaxInt
	}
	resources, err := beginSelectQuery(ctx, q.head, q.metrics, operationSelectInstant)
	if err != nil {
		if errors.Is(err, locker.ErrSemaphoreClosed) {
			return storage.EmptySeriesSet()
		}

		logger.Warnf("[QUERIER]: select instant failed on the capture of the read lock query: %s", err)
		return storage.ErrSeriesSet(err)
	}

	defer resources.releaseTemporary()

	stats := &resources.stats
	poolProvider := resources.pool
	err = queryLss(lssQueryInstantQuerySelector, q.head, matchers, sortSeries, &resources)
	if err != nil {
		logger.Warnf("[QUERIER]: failed to instant: %s", err)
		return storage.ErrSeriesSet(err)
	}

	valueNotFoundTimestampValue := DefaultInstantQueryValueNotFoundTimestampValue
	if mint <= valueNotFoundTimestampValue {
		valueNotFoundTimestampValue = mint - 1
	}

	resources.seriesSets = poolProvider.GetSeriesSet()
	loadAndQueryWaiter := NewLoadAndQueryWaiter(q.head)
	// Capture slice headers so the shard closure does not move the mutable resource owner to the heap.
	snapshots := resources.snapshots
	lssQueryResults := resources.lssQueryResults
	seriesSets := resources.seriesSets
	slots := stats.slots
	tDataStorageQuery := q.head.CreateTask(
		dsQueryInstantQuerier,
		func(s TShard) error {
			shardID := s.ShardID()
			lssQueryResult := lssQueryResults[shardID]
			if lssQueryResult == nil {
				seriesSets[shardID] = &InstantSeriesSet{}
				return nil
			}

			ids := lssQueryResult.IDs()
			instantSeries := NewInstantSeriesSlice(lssQueryResult.Len(), valueNotFoundTimestampValue)

			start := slots.Start()
			result := s.DataStorage().InstantQuery(
				maxt,
				ids,
				uintptr(unsafe.Pointer(unsafe.SliceData(instantSeries))), // #nosec G103 // it's meant to be that way
			)
			slots.Since(shardID, slotDataStorageQuery, start)

			set := &InstantSeriesSet{instantSeries: instantSeries}
			seriesSets[shardID] = set
			if result.Status == cppbridge.DataStorageQueryStatusNeedDataLoad {
				set.needsLabels = true
				loadAndQueryWaiter.Add(s, result.Querier)

				return nil
			}

			set.prepareLabels(snapshots[shardID], valueNotFoundTimestampValue, maxSeries)

			return nil
		},
	)
	resources.addTask(tDataStorageQuery)
	q.head.Enqueue(tDataStorageQuery)
	queryErr := tDataStorageQuery.Wait()
	stats.lap.Mark(stageDataStorageQuery)
	stats.shards.ObserveMax(shardStageDataStorageQuery, slots, slotDataStorageQuery)

	hasQueries := loadAndQueryWaiter.HasQueriesAfterPrimaryWait()
	// Wait for all writes to the instant slots before compacting the sets that needed loading.
	err = loadAndQueryWaiter.Wait()
	if hasQueries || err != nil {
		stats.lap.Mark(stageDataLoadWait)
	}
	if err != nil {
		SendUnrecoverableError(err)

		return storage.ErrSeriesSet(errors.Join(queryErr, err))
	}
	if queryErr != nil {
		return storage.ErrSeriesSet(queryErr)
	}

	if hasQueries {
		for shardID, seriesSet := range seriesSets {
			// Every shard uses [InstantSeriesSet], including shards without matches.
			set := seriesSet.(*InstantSeriesSet)
			if set.needsLabels {
				set.prepareLabels(snapshots[shardID], valueNotFoundTimestampValue, maxSeries)
			}
		}
	}

	if load != nil {
		materialized := load.materialize(ctx, resources.seriesSets)
		if err := ctx.Err(); err != nil {
			return storage.ErrSeriesSet(err)
		}

		if materialized {
			stats.lap.Mark(stageBuildResult)

			return newCachedInstantSeriesSet(load.rows)
		}
	}

	result := q.results.register(newShardSeriesSet(resources.seriesSets, sortSeries), nil)
	stats.lap.Mark(stageBuildResult)

	return result
}

// selectInstant reuses eligible reads before starting the normal head query.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (q *Querier[TTask, TDataStorage, TLSS, TShard, THead]) selectInstant(
	ctx context.Context,
	sortSeries bool,
	hints *storage.SelectHints,
	matchers ...*labels.Matcher,
) storage.SeriesSet {
	mint, maxt := q.selectorTimeRange(hints)
	window := instantSelectWindow{mint: mint, maxt: maxt, sortSeries: sortSeries}
	if hints != nil && hints.Func == "series" && hints.Limit > 0 {
		// The API has already allowed for one extra result to detect truncation.
		window.maxSeries = hints.Limit
	}

	if !q.instantSelectCacheEligible || mint > maxt || !cacheableInstantSelect(hints) {
		return q.readInstant(ctx, window, matchers, nil)
	}

	cache, _ := ctx.Value(instantSelectContextKey{}).(*InstantSelectCache)
	if cache == nil {
		return q.readInstant(ctx, window, matchers, nil)
	}

	if err := ctx.Err(); err != nil {
		return storage.ErrSeriesSet(err)
	}

	headID := q.head.ID()
	encoded, ok := cache.matcherKey(matchers, headID, maxt)
	if !ok {
		return q.readInstant(ctx, window, matchers, nil)
	}

	key := instantSelectKey{headID: headID, matchers: encoded, instantSelectWindow: window}
	entry, producer, err := cache.acquire(ctx, key)
	if err != nil {
		return storage.ErrSeriesSet(err)
	}

	if entry == nil {
		return q.readInstant(ctx, window, matchers, nil)
	}

	if producer {
		load := instantSelectLoad{cache: cache, entry: entry, key: key}

		return q.readInstant(ctx, window, matchers, &load)
	}

	if err := ctx.Err(); err != nil {
		return storage.ErrSeriesSet(err)
	}

	return newCachedInstantSeriesSet(entry.rows)
}

// selectorTimeRange narrows the querier range to the range of one selector.
// The PromQL engine opens one querier over the union of all selectors of a query
// and passes the range of each selector in hints.Start and hints.End. A selector
// with an offset or an @ modifier must be answered at its own End, otherwise the
// engine gets a sample outside the selector's lookback window and drops it.
// Hints without a range (nil or zero Start and End) keep the querier range.
func (q *Querier[TTask, TDataStorage, TLSS, TShard, THead]) selectorTimeRange(
	hints *storage.SelectHints,
) (mint, maxt int64) {
	if hints == nil || (hints.Start == 0 && hints.End == 0) {
		return q.mint, q.maxt
	}

	return max(q.mint, hints.Start), min(q.maxt, hints.End)
}

// selectRange returns a range set of series that matches the given label matchers.
//
//revive:disable-next-line:function-length // this is a complex algorithm.
func (q *Querier[TTask, TDataStorage, TLSS, TShard, THead]) selectRange(
	ctx context.Context,
	sortSeries bool,
	hints *storage.SelectHints,
	matchers ...*labels.Matcher,
) storage.SeriesSet {
	resources, err := beginSelectQuery(ctx, q.head, q.metrics, operationSelectRange)
	if err != nil {
		if errors.Is(err, locker.ErrSemaphoreClosed) {
			return storage.EmptySeriesSet()
		}

		logger.Warnf("[QUERIER]: select range failed on the capture of the read lock query: %s", err)
		return storage.ErrSeriesSet(err)
	}

	defer resources.releaseTemporary()

	stats := &resources.stats
	poolProvider := resources.pool
	err = queryLss(lssQueryRangeQuerySelector, q.head, matchers, sortSeries, &resources)
	if err != nil {
		logger.Warnf("[QUERIER]: failed to range: %s", err)
		return storage.ErrSeriesSet(err)
	}

	mint, maxt := q.selectorTimeRange(hints)
	resources.serializedData = poolProvider.GetSerializedData()
	t := queryDataStorage(
		dsQueryRangeQuerier, q.head, resources.lssQueryResults, resources.serializedData, mint, maxt, stats,
	)
	resources.addTask(t)

	resources.seriesSets = poolProvider.GetSeriesSet()
	for shardID, serializedData := range resources.serializedData {
		if serializedData != nil {
			resources.seriesSets[shardID] = NewSeriesSet(
				mint,
				maxt,
				resources.snapshots[shardID],
				serializedData,
			)
			continue
		}
		resources.seriesSets[shardID] = storage.EmptySeriesSet()
	}

	owned := q.results.register(newShardSeriesSet(resources.seriesSets, sortSeries), resources.serializedData)
	resources.serializedData = nil
	stats.lap.Mark(stageBuildResult)

	return owned
}

// convertPrometheusMatchersToPPMatchers converts prometheus matchers to pp matchers.
func convertPrometheusMatchersToPPMatchers(matchers ...*labels.Matcher) []model.LabelMatcher {
	promppMatchers := make([]model.LabelMatcher, len(matchers))
	for i := range matchers {
		promppMatchers[i].Name = matchers[i].Name
		promppMatchers[i].Value = matchers[i].Value
		promppMatchers[i].MatcherType = uint8(matchers[i].Type) // #nosec G115 // no overflow
	}

	return promppMatchers
}

// queryDataStorage returns serialized chunks from data storage for each shard.
func queryDataStorage[
	TTask Task,
	TDataStorage DataStorage,
	TLSS LSS,
	TShard Shard[TDataStorage, TLSS],
	THead Head[TTask, TDataStorage, TLSS, TShard],
](
	taskName string,
	head THead,
	lssQueryResults []*cppbridge.LSSQueryResult,
	shardedSerializedData []*cppbridge.DataStorageSerializedData,
	mint, maxt int64,
	stats *queryStats,
) TTask {
	loadAndQueryWaiter := NewLoadAndQueryWaiter(head)
	slots := stats.slots
	tDataStorageQuery := head.CreateTask(
		taskName,
		func(s TShard) error {
			shardID := s.ShardID()
			lssQueryResult := lssQueryResults[shardID]
			if lssQueryResult == nil {
				return nil
			}

			start := slots.Start()
			result := s.DataStorage().Query(cppbridge.DataStorageQuery{
				StartTimestampMs: mint,
				EndTimestampMs:   maxt,
				LabelSetIDs:      lssQueryResult.IDs(),
			})
			slots.Since(shardID, slotDataStorageQuery, start)

			if result.Status == cppbridge.DataStorageQueryStatusNeedDataLoad {
				loadAndQueryWaiter.Add(s, result.Querier)
			}
			shardedSerializedData[s.ShardID()] = result.SerializedData

			return nil
		},
	)
	head.Enqueue(tDataStorageQuery)
	_ = tDataStorageQuery.Wait()
	stats.lap.Mark(stageDataStorageQuery)
	stats.shards.ObserveMax(shardStageDataStorageQuery, slots, slotDataStorageQuery)

	hasQueries := loadAndQueryWaiter.HasQueriesAfterPrimaryWait()
	if err := loadAndQueryWaiter.Wait(); err != nil {
		closeSerializedData(shardedSerializedData)
		clear(shardedSerializedData)
		SendUnrecoverableError(err)
	}

	if hasQueries {
		stats.lap.Mark(stageDataLoadWait)
	}

	return tDataStorageQuery
}

// queryLabelNames returns label names present in the head for the given matchers.
//
//revive:disable-next-line:function-length // this is a complex algorithm.
func queryLabelNames[
	TTask Task,
	TDataStorage DataStorage,
	TLSS LSS,
	TShard Shard[TDataStorage, TLSS],
	THead Head[TTask, TDataStorage, TLSS, TShard],
](
	ctx context.Context,
	head THead,
	deduplicatorCtor deduplicatorCtor,
	stats queryStats,
	taskName string,
	hints *storage.LabelHints,
	matchers ...*labels.Matcher,
) ([]string, annotations.Annotations, error) {
	anns := *annotations.New()
	release, err := head.AcquireQuery(ctx)
	stats.lap.Mark(metadataStageSemaphoreWait)

	if err != nil {
		if errors.Is(err, locker.ErrSemaphoreClosed) {
			return nil, anns, nil
		}

		logger.Warnf("[QUERIER]: label names failed on the capture of the read lock query: %s", err)
		return nil, anns, err
	}

	poolProvider := head.PoolProvider()
	resources := newQueryResources(poolProvider, head, stats, release)
	defer resources.releaseTemporary()

	if resources.stats.shards.Enabled() {
		resources.slots = poolProvider.GetShardSlots()
		resources.stats.slots = resources.slots
	}

	dedup := deduplicatorCtor(head.NumberOfShards())
	convertedMatchers := convertPrometheusMatchersToPPMatchers(matchers...)
	resources.stats.lap.Mark(metadataStagePrepare)
	slots := resources.stats.slots

	t := head.CreateTask(
		taskName,
		func(shard TShard) error {
			start := slots.Start()
			err := shard.LSS().QueryLabelNames(shard.ShardID(), convertedMatchers, dedup.Add)
			slots.Since(shard.ShardID(), slotLSS, start)

			return err
		},
	)
	resources.addTask(t)
	head.Enqueue(t)

	if err := t.Wait(); err != nil {
		anns.Add(err)
	}
	resources.stats.shards.ObserveMax(metadataShardStageLSSQuery, slots, slotLSS)

	select {
	case <-ctx.Done():
		resources.stats.lap.Mark(metadataStageLSSQuery)

		return nil, anns, context.Cause(ctx)
	default:
	}
	resources.stats.lap.Mark(metadataStageLSSQuery)

	lns := dedup.Values()
	sort.Strings(lns)

	if hints.Limit > 0 && hints.Limit < len(lns) {
		lns = lns[:hints.Limit]
	}
	resources.stats.lap.Mark(metadataStageBuildResult)

	return lns, anns, nil
}

// queryLabelValues returns label values present in the head for the specific label name.
//
//revive:disable-next-line:function-length // this is a complex algorithm.
func queryLabelValues[
	TTask Task,
	TDataStorage DataStorage,
	TLSS LSS,
	TShard Shard[TDataStorage, TLSS],
	THead Head[TTask, TDataStorage, TLSS, TShard],
](
	ctx context.Context,
	name string,
	head THead,
	deduplicatorCtor deduplicatorCtor,
	stats queryStats,
	taskName string,
	_ *storage.LabelHints,
	matchers ...*labels.Matcher,
) ([]string, annotations.Annotations, error) {
	anns := *annotations.New()
	release, err := head.AcquireQuery(ctx)
	stats.lap.Mark(metadataStageSemaphoreWait)

	if err != nil {
		if errors.Is(err, locker.ErrSemaphoreClosed) {
			return nil, anns, nil
		}

		logger.Warnf("[QUERIER]: label values failed on the capture of the read lock query: %s", err)
		return nil, anns, err
	}

	poolProvider := head.PoolProvider()
	resources := newQueryResources(poolProvider, head, stats, release)
	defer resources.releaseTemporary()

	if resources.stats.shards.Enabled() {
		resources.slots = poolProvider.GetShardSlots()
		resources.stats.slots = resources.slots
	}

	dedup := deduplicatorCtor(head.NumberOfShards())
	convertedMatchers := convertPrometheusMatchersToPPMatchers(matchers...)
	resources.stats.lap.Mark(metadataStagePrepare)
	slots := resources.stats.slots

	t := head.CreateTask(
		taskName,
		func(shard TShard) error {
			start := slots.Start()
			err := shard.LSS().QueryLabelValues(shard.ShardID(), name, convertedMatchers, dedup.Add)
			slots.Since(shard.ShardID(), slotLSS, start)

			return err
		},
	)
	resources.addTask(t)
	head.Enqueue(t)

	if err := t.Wait(); err != nil {
		anns.Add(err)
	}
	resources.stats.shards.ObserveMax(metadataShardStageLSSQuery, slots, slotLSS)

	select {
	case <-ctx.Done():
		resources.stats.lap.Mark(metadataStageLSSQuery)

		return nil, anns, context.Cause(ctx)
	default:
	}
	resources.stats.lap.Mark(metadataStageLSSQuery)

	lvs := dedup.Values()
	sort.Strings(lvs)
	resources.stats.lap.Mark(metadataStageBuildResult)

	return lvs, anns, nil
}

// closeLSSQueryResults releases the C-allocated buffers held by the query results.
// It is safe to call once retained results no longer need those buffers.
func closeLSSQueryResults(lssQueryResults []*cppbridge.LSSQueryResult) {
	for _, lssQueryResult := range lssQueryResults {
		if lssQueryResult != nil {
			lssQueryResult.Close()
		}
	}
}

// queryLss resolves matchers and queries snapshots in one task, publishing results by shard ID.
// It obtains only the matching series IDs, without calculating encoded label sizes.
// With sortSeries the matched IDs of every shard are ordered by labels; otherwise the C++ sort is skipped.
func queryLss[
	TTask Task,
	TDataStorage DataStorage,
	TLSS LSS,
	TShard Shard[TDataStorage, TLSS],
	THead Head[TTask, TDataStorage, TLSS, TShard],
](
	taskName string,
	head THead,
	matchers []*labels.Matcher,
	sortSeries bool,
	resources *queryResources[TTask, TShard],
) error {
	stats := &resources.stats

	if stats.shards.Enabled() {
		resources.slots = resources.pool.GetShardSlots()
		stats.slots = resources.slots
	}

	resources.snapshots = resources.pool.GetSnapshots()
	resources.lssQueryResults = resources.pool.GetLSSQueryResults()
	convertedMatchers := convertPrometheusMatchersToPPMatchers(matchers...)
	stats.lap.Mark(stagePrepare)

	// Capture slice headers so shard tasks do not retain the mutable resource owner.
	results := resources.lssQueryResults
	snapshots := resources.snapshots
	slots := stats.slots
	t := head.CreateTask(
		taskName,
		func(shard TShard) error {
			shardID := shard.ShardID()
			start := slots.Start()
			selector, snapshot, err := shard.LSS().QuerySelector(shardID, convertedMatchers)
			if err != nil || selector == 0 {
				slots.Since(shardID, slotLSS, start)

				return err
			}

			result := snapshot.Query(selector, sortSeries)
			slots.Since(shardID, slotLSS, start)

			switch status := result.Status(); status {
			case cppbridge.LSSQueryStatusMatch:
				snapshots[shardID] = snapshot
				results[shardID] = result
			case cppbridge.LSSQueryStatusNoMatch:
			default:
				return fmt.Errorf("failed to query from shard: %d, query status: %d", shardID, status)
			}

			return nil
		},
	)
	resources.addTask(t)
	head.Enqueue(t)
	err := t.Wait()
	stats.lap.Mark(stageLSSQuery)
	stats.shards.ObserveMax(shardStageLSSQuery, slots, slotLSS)

	return err
}

// UnrecoverableErrorChan channel singal for [UnrecoverableError].
var UnrecoverableErrorChan = make(chan error)

// SendUnrecoverableError send to terminate on [UnrecoverableError].
func SendUnrecoverableError(err error) {
	if err != nil {
		logger.Warnf("Unrecoverable error: %v", err)
	}

	select {
	case UnrecoverableErrorChan <- UnrecoverableError{err}:
	default:
	}
}

// UnrecoverableError error if Head get unrecoverable error.
type UnrecoverableError struct {
	err error
}

// Error implements error.
func (err UnrecoverableError) Error() string {
	return fmt.Sprintf("Unrecoverable error: %v", err.err)
}

// Is implements errors.Is interface.
func (UnrecoverableError) Is(target error) bool {
	_, ok := target.(UnrecoverableError)
	return ok
}
