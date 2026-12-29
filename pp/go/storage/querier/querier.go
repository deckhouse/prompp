package querier

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"unsafe"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/logger"
	"github.com/prometheus/prometheus/pp/go/model"
	"github.com/prometheus/prometheus/pp/go/storage/upsampler"
	"github.com/prometheus/prometheus/pp/go/util/locker"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/util/annotations"
)

// InstantQueryFeature is a feature flag for instant query when hints step is 0 and range is 0.
// Enabled by default; disable via PROMPP_FEATURES=disable_instant_query_feature.
var InstantQueryFeature = true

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

	// lssGroupSeriesByLabelNames name of task.
	lssGroupSeriesByLabelNames = "lss_group_series_by_label_names"

	// dsQueryInstantQuerier name of task.
	dsQueryInstantQuerier = "data_storage_query_instant_querier"
	// dsQueryRangeQuerier name of task.
	dsQueryRangeQuerier = "data_storage_query_range_querier"
	// dsQueryFirstTimestampsQuerier name of task.
	dsQueryFirstTimestampsQuerier = "data_storage_query_first_timestamps_querier"

	// DefaultInstantQueryValueNotFoundTimestampValue default value for not found timestamp value for instant query.
	DefaultInstantQueryValueNotFoundTimestampValue int64 = 0

	// DefaultNotFoundTimestampValue default value for not found timestamp value.
	DefaultNotFoundTimestampValue int64 = math.MinInt64
)

//
// queryOptimizeType
//

// queryOptimizeType is the type for query optimization.
type queryOptimizeType uint8

const (
	// dropPointOptimizeType is the option for drop point functions optimization.
	dropPointOptimizeType queryOptimizeType = 1 << iota

	// newPointOptimizeType is the option for new point functions optimization.
	// Optimization creates a new point at the end of the window or step.
	newPointOptimizeType

	// crossSeriesOptimizeType is the option for cross-series functions optimization.
	// A new series is created.
	crossSeriesOptimizeType
)

const (
	// noneOptimizeType is the option without any optimization.
	noneOptimizeType queryOptimizeType = 0

	// allOptimizeType is the option for all functions optimization.
	allOptimizeType queryOptimizeType = dropPointOptimizeType | newPointOptimizeType | crossSeriesOptimizeType
)

// DefaultCountOfSeriesToOptimize is the default count of series to optimize.
const DefaultCountOfSeriesToOptimize = 10

// optimizeAggregationRatio is the ratio to optimize the aggregation function.
const optimizeAggregationRatio = 3.3

// defaultOptimizeType is the default option for selecting functions optimization.
var defaultOptimizeType = noneOptimizeType

// SetSelectFuncOptimize replaces the optimization modes used by subsequently created [Querier] instances.
// Options are separated by | and may have surrounding whitespace. They are applied left to right:
// none clears the selection, all enables every mode, and other options add their mode to the selection.
// Invalid input leaves the previous selection unchanged.
func SetSelectFuncOptimize(opts string) error {
	optimization := noneOptimizeType

	for opt := range strings.SplitSeq(opts, "|") {
		opt = strings.TrimSpace(opt)

		switch opt {
		case "none":
			optimization = noneOptimizeType

		case "drop_point":
			optimization |= dropPointOptimizeType

		case "new_point":
			optimization |= newPointOptimizeType

		case "cross":
			optimization |= crossSeriesOptimizeType

		case "all":
			optimization = allOptimizeType

		default:
			return fmt.Errorf(
				"invalid select func optimization option: '%s', valid options are: "+
					"'none', 'drop_point', 'new_point', 'cross', 'all'", opt,
			)
		}
	}

	selectFuncOptimize = optimization

	return nil
}

// SetDefaultOptimizeType set the default option for selecting functions optimization.
func SetDefaultOptimizeType() {
	selectFuncOptimize = defaultOptimizeType
}

// selectFuncOptimize is the option for selecting functions optimization.
var selectFuncOptimize = defaultOptimizeType

// emptySelectHints is an empty select hints, it's used when no optimization is needed.
var emptySelectHints = &storage.SelectHints{}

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
	// IsPossibleToOptimize defaults to [DefaultIsPossibleToOptimize].
	// It is called only when the optimization mode and query shape permit optimization.
	// Set it before querying to override the optimization gate for this querier.
	IsPossibleToOptimize func(
		lssQueryResults []*cppbridge.LSSQueryResult,
		hints *storage.SelectHints,
		scrapeIntervalMS, headMinTSMS int64,
	) bool

	mint             int64
	maxt             int64
	scrapeIntervalMS int64
	headMinTSMS      int64
	retentionMS      int64
	downsamplingMS   int64
	head             THead
	deduplicatorCtor deduplicatorCtor
	metrics          *Metrics
	queryOptimize    queryOptimizeType
	activeHead       bool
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
	mint, maxt, scrapeIntervalMS, headMinTSMS int64,
	metrics *Metrics,
) *Querier[TTask, TDataStorage, TLSS, TShard, THead] {
	q := newQuerierWithSelectFuncOptimize(
		head,
		deduplicatorCtor,
		mint,
		maxt,
		scrapeIntervalMS,
		headMinTSMS,
		metrics,
		selectFuncOptimize,
	)
	q.activeHead = true

	return q
}

// NewQuerierWithOutSelectFuncOptimize init new [Querier] without select func optimization.
func NewQuerierWithOutSelectFuncOptimize[
	TTask Task,
	TDataStorage DataStorage,
	TLSS LSS,
	TShard Shard[TDataStorage, TLSS],
	THead Head[TTask, TDataStorage, TLSS, TShard],
](
	head THead,
	deduplicatorCtor deduplicatorCtor,
	mint, maxt, scrapeIntervalMS, headMinTSMS int64,
	metrics *Metrics,
) *Querier[TTask, TDataStorage, TLSS, TShard, THead] {
	return newQuerierWithSelectFuncOptimize(
		head,
		deduplicatorCtor,
		mint,
		maxt,
		scrapeIntervalMS,
		headMinTSMS,
		metrics,
		selectFuncOptimize&dropPointOptimizeType,
	)
}

// newQuerierWithSelectFuncOptimize init new [Querier] with select func optimization.
func newQuerierWithSelectFuncOptimize[
	TTask Task,
	TDataStorage DataStorage,
	TLSS LSS,
	TShard Shard[TDataStorage, TLSS],
	THead Head[TTask, TDataStorage, TLSS, TShard],
](
	head THead,
	deduplicatorCtor deduplicatorCtor,
	mint, maxt, scrapeIntervalMS, headMinTSMS int64,
	metrics *Metrics,
	queryOptimize queryOptimizeType,
) *Querier[TTask, TDataStorage, TLSS, TShard, THead] {
	return &Querier[TTask, TDataStorage, TLSS, TShard, THead]{
		IsPossibleToOptimize: DefaultIsPossibleToOptimize,
		mint:                 mint,
		maxt:                 maxt,
		scrapeIntervalMS:     scrapeIntervalMS,
		headMinTSMS:          headMinTSMS,
		head:                 head,
		deduplicatorCtor:     deduplicatorCtor,
		metrics:              metrics,
		queryOptimize:        queryOptimize,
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

// SetDownsampling enables downsampling at resolutionMS for ranges wider than retentionMS.
// Call it before using the querier. A zero resolution leaves downsampling disabled.
func (q *Querier[TTask, TDataStorage, TLSS, TShard, THead]) SetDownsampling(retentionMS, resolutionMS int64) {
	q.retentionMS = retentionMS
	q.downsamplingMS = resolutionMS
}

// WouldDownsample reports whether the querier's time range enables downsampling.
func (q *Querier[TTask, TDataStorage, TLSS, TShard, THead]) WouldDownsample() bool {
	return q.getDownsamplingMS() != cppbridge.NoDownsampling
}

// getDownsamplingMS calculates the downsampling interval for the querier's time range.
func (q *Querier[TTask, TDataStorage, TLSS, TShard, THead]) getDownsamplingMS() int64 {
	if q.maxt-q.mint > q.retentionMS {
		return q.downsamplingMS
	}

	return cppbridge.NoDownsampling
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
	downsamplingMS := q.getDownsamplingMS()

	// Interpolation of rate-like functions needs the dense samples from the active head.
	if q.activeHead && downsamplingMS != cppbridge.NoDownsampling && upsampler.NeedsUpsampling(hints) {
		downsamplingMS = cppbridge.NoDownsampling
	}

	queryHints := hints
	hints = SwitchFuncOptimize(hints, q.queryOptimize)

	if hints != emptySelectHints &&
		!q.IsPossibleToOptimize(resources.lssQueryResults, hints, q.scrapeIntervalMS, q.headMinTSMS) {
		hints = emptySelectHints
	}

	isDownsampled := downsamplingMS != cppbridge.NoDownsampling
	if isDownsampled && queryHints != nil && !queryHints.IsSubquery {
		hints = queryHints
	}

	resources.serializedData = poolProvider.GetSerializedData()
	t := queryDataStorage(
		dsQueryRangeQuerier, q.head, resources.lssQueryResults, resources.serializedData,
		mint, maxt, downsamplingMS, hints, stats,
	)
	resources.addTask(t)

	var result storage.SeriesSet
	optimizationType := "none"

	switch {
	case !isDownsampled && isCrossSeriesFunc(hints):
		optimizationType = "cross_series"
		result = q.makeCrossSeriesSet(
			resources.lssQueryResults, resources.snapshots, resources.serializedData, hints, sortSeries, mint, maxt,
		)

	case isDownsampled || isAggregationSeriesFunc(hints):
		optimizationType = "aggregation"
		if isDownsampled {
			optimizationType = "downsampling"
		}

		resources.seriesSets = poolProvider.GetSeriesSet()
		result = q.makeAggrSeriesSet(
			resources.snapshots, resources.serializedData, resources.seriesSets, sortSeries,
			mint, maxt,
		)

	default:
		resources.seriesSets = poolProvider.GetSeriesSet()
		result = q.makeSeriesSet(
			resources.snapshots, resources.serializedData, resources.seriesSets, sortSeries,
			mint, maxt,
		)
	}

	if q.metrics != nil {
		q.metrics.OptimizationType.WithLabelValues(optimizationType).Inc()
	}

	owned := q.results.register(result, resources.serializedData)
	resources.serializedData = nil
	stats.lap.Mark(stageBuildResult)

	return owned
}

// makeAggrSeriesSet fills the caller-owned shard buffer and builds a merged set without retaining the buffer.
func (*Querier[TTask, TDataStorage, TLSS, TShard, THead]) makeAggrSeriesSet(
	snapshots []*cppbridge.LabelSetSnapshot,
	shardedSerializedData []*cppbridge.DataStorageSerializedData,
	seriesSets []storage.SeriesSet,
	sortSeries bool,
	mint, maxt int64,
) storage.SeriesSet {
	for shardID, serializedData := range shardedSerializedData {
		if serializedData != nil {
			seriesSets[shardID] = NewAggrSeriesSet(
				snapshots[shardID],
				serializedData,
				mint,
				maxt,
			)
			continue
		}

		seriesSets[shardID] = storage.EmptySeriesSet()
	}

	return newShardSeriesSet(seriesSets, sortSeries)
}

// makeSeriesSet fills the caller-owned shard buffer and builds a merged set without retaining the buffer.
func (*Querier[TTask, TDataStorage, TLSS, TShard, THead]) makeSeriesSet(
	snapshots []*cppbridge.LabelSetSnapshot,
	shardedSerializedData []*cppbridge.DataStorageSerializedData,
	seriesSets []storage.SeriesSet,
	sortSeries bool,
	mint, maxt int64,
) storage.SeriesSet {
	for shardID, serializedData := range shardedSerializedData {
		if serializedData != nil {
			seriesSets[shardID] = NewSeriesSet(
				mint,
				maxt,
				snapshots[shardID],
				serializedData,
			)
			continue
		}

		seriesSets[shardID] = storage.EmptySeriesSet()
	}

	return newShardSeriesSet(seriesSets, sortSeries)
}

// makeCrossSeriesSet queries the cross series set.
//
//revive:disable-next-line:function-length // this is a complex algorithm.
func (q *Querier[TTask, TDataStorage, TLSS, TShard, THead]) makeCrossSeriesSet(
	lssQueryResults []*cppbridge.LSSQueryResult,
	snapshots []*cppbridge.LabelSetSnapshot,
	shardedSerializedData []*cppbridge.DataStorageSerializedData,
	hints *storage.SelectHints,
	sortSeries bool,
	mint, maxt int64,
) storage.SeriesSet {
	poolProvider := q.head.PoolProvider()
	sNaNSeriesSets := poolProvider.GetSeriesSet()
	defer poolProvider.PutSeriesSet(sNaNSeriesSets)

	tds := q.head.CreateTask(
		dsQueryFirstTimestampsQuerier,
		func(shard TShard) error {
			shardID := shard.ShardID()
			res := lssQueryResults[shardID]
			if res == nil || shardedSerializedData[shardID] == nil {
				sNaNSeriesSets[shardID] = storage.EmptySeriesSet()
				return nil
			}

			series := NewStaleNaNSeriesSlice(res.Len(), DefaultNotFoundTimestampValue)
			shard.DataStorage().QueryStaleNaNSeries(
				res.IDs(),
				uintptr(unsafe.Pointer(unsafe.SliceData(series))), // #nosec G103 -- native series slots.
			)

			sNaNSeriesSets[shardID] = NewStaleNaNSeriesSet(series, snapshots[shardID], DefaultNotFoundTimestampValue)

			return nil
		},
	)
	q.head.Enqueue(tds)

	seriesGroups := poolProvider.GetSeriesGroups()
	defer poolProvider.PutSeriesGroups(seriesGroups)
	tlss := q.head.CreateTask(
		lssGroupSeriesByLabelNames,
		func(shard TShard) error {
			shardID := shard.ShardID()
			res := lssQueryResults[shardID]
			if res == nil {
				return nil
			}

			nameIDs := poolProvider.GetNameIDs(len(hints.Grouping))
			shard.LSS().LabelNameToIDs(hints.Grouping, nameIDs)
			seriesGroups[shardID] = shard.LSS().GroupSeriesByLabelNames(res.IDs(), nameIDs)
			poolProvider.PutNameIDs(nameIDs)

			return nil
		},
	)
	q.head.Enqueue(tlss)

	_ = tds.Wait()
	_ = tlss.Wait()
	q.head.PutTask(tds)
	q.head.PutTask(tlss)

	seriesSets := poolProvider.GetSeriesSet()
	defer poolProvider.PutSeriesSet(seriesSets)
	for shardID, serializedData := range shardedSerializedData {
		if serializedData == nil {
			seriesSets[shardID] = storage.EmptySeriesSet()
			continue
		}

		seriesSets[shardID] = NewCrossSeriesSet(
			serializedData,
			snapshots[shardID],
			seriesGroups[shardID],
			mint,
			maxt,
			hints.Grouping,
			q.head.ID(),
			uint16(shardID), // #nosec G115 // no overflow
		)
	}

	return newManyShardSeriesSets(sortSeries, seriesSets, sNaNSeriesSets)
}

// SwitchFuncOptimize returns hints when the optimization mode and query shape permit optimization.
// The per-querier cost gate is evaluated separately by [Querier.Select].
func SwitchFuncOptimize(
	hints *storage.SelectHints,
	queryOptimize queryOptimizeType,
) *storage.SelectHints {
	if hints == nil {
		return emptySelectHints
	}

	if hints.IsSubquery {
		return emptySelectHints
	}

	if funcOptimizeMap[hints.Func]&queryOptimize != 0 &&
		isNotWithout(hints) &&
		isAllowedGroupingForCrossSeriesFunc(hints.Grouping) {
		return hints
	}

	return emptySelectHints
}

// DefaultIsPossibleToOptimize reports whether the series count and sampling bounds justify optimization.
// A non-positive scrape interval disables optimization.
func DefaultIsPossibleToOptimize(
	lssQueryResults []*cppbridge.LSSQueryResult,
	hints *storage.SelectHints,
	scrapeIntervalMS, headMinTSMS int64,
) bool {
	if scrapeIntervalMS <= 0 {
		return false
	}

	if isCrossSeriesFunc(hints) {
		countOfSeries := 0
		for _, lssQueryResult := range lssQueryResults {
			if lssQueryResult == nil {
				continue
			}

			countOfSeries += lssQueryResult.Len()
		}

		return isPossibleToOptimizeCrossSeriesFunc(hints, scrapeIntervalMS, countOfSeries)
	}

	if isAggregationSeriesFunc(hints) {
		return isPossibleToOptimizeAggregationFunc(hints, scrapeIntervalMS, headMinTSMS)
	}

	return false
}

// isPossibleToOptimizeCrossSeriesFunc checks if the cross series function is possible to optimize.
func isPossibleToOptimizeCrossSeriesFunc(
	hints *storage.SelectHints,
	scrapeIntervalMS int64,
	countOfSeries int,
) bool {
	// for cross series functions for instant query, we don't need to optimize the query
	if hints.Step == 0 {
		return false
	}

	if countOfSeries < DefaultCountOfSeriesToOptimize {
		return false
	}

	if len(hints.Grouping) == 0 {
		return true
	}

	// grouping by
	//revive:disable-next-line:add-constant // +2 is required to enable optimization
	if hints.Step == scrapeIntervalMS && countOfSeries > DefaultCountOfSeriesToOptimize+3 {
		return true
	}

	//revive:disable-next-line:add-constant // x2 scrape interval are required to enable optimization
	if hints.Step >= scrapeIntervalMS*2 && countOfSeries > DefaultCountOfSeriesToOptimize+2 {
		return true
	}

	return false
}

// isPossibleToOptimizeAggregationFunc checks if the aggregation function is possible to optimize.
func isPossibleToOptimizeAggregationFunc(
	hints *storage.SelectHints,
	scrapeIntervalMS, headMinTSMS int64,
) bool {
	if hints.Step == 0 {
		// instant query, shift is x5 scrape interval and range is x5 scrape interval
		//revive:disable-next-line:add-constant // x5 scrape interval
		return hints.Start-headMinTSMS >= scrapeIntervalMS*5 && hints.Range >= scrapeIntervalMS*5
	}

	if hints.Step <= scrapeIntervalMS {
		return false
	}

	if hints.Range < scrapeIntervalMS {
		return false
	}

	if hints.Step > hints.Range {
		return true
	}

	if float64(hints.Step)/float64(scrapeIntervalMS) >= optimizeAggregationRatio {
		return true
	}

	return false
}

// isNotWithout checks if the hints is not without by.
func isNotWithout(hints *storage.SelectHints) bool {
	return hints.By || len(hints.Grouping) == 0
}

// funcOptimizeMap is the map of the function to the query optimization type.
var funcOptimizeMap = func() map[string]queryOptimizeType {
	optimizeType := func(Type cppbridge.PromqlCppFunctionType) queryOptimizeType {
		switch Type {
		case cppbridge.PromqlCppThinningFunction:
			return dropPointOptimizeType
		case cppbridge.PromqlCppSynthesizingFunction:
			return newPointOptimizeType
		case cppbridge.PromqlCppCrossSeriesSynthesizingFunction:
			return crossSeriesOptimizeType

		default:
			return noneOptimizeType
		}
	}

	cppFunctions := cppbridge.GetPromqlCppFunctions()
	functions := make(map[string]queryOptimizeType, len(cppFunctions))
	for _, function := range cppFunctions {
		if oType := optimizeType(function.Type); oType != noneOptimizeType {
			functions[function.Name] = oType
		}
	}

	return functions
}()

// isAllowedGroupingForCrossSeriesFunc checks if the series set is an cross series set.
func isAllowedGroupingForCrossSeriesFunc(grouping []string) bool {
	for _, group := range grouping {
		if group == labelHeadIDShardID {
			logger.Infof(
				"[QUERIER]: __head__shard_id is in the grouping, it will be ignored: %s",
				group,
			)
			return false
		}
	}

	return true
}

// isCrossSeriesFunc checks if the function is a cross series function.
func isCrossSeriesFunc(hints *storage.SelectHints) bool {
	return funcOptimizeMap[hints.Func]&crossSeriesOptimizeType == crossSeriesOptimizeType
}

// isAggregationSeriesFunc checks if the function is an aggregation series function.
func isAggregationSeriesFunc(hints *storage.SelectHints) bool {
	return funcOptimizeMap[hints.Func]&dropPointOptimizeType == dropPointOptimizeType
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
	mint, maxt, downsamplingMS int64,
	hints *storage.SelectHints,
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
			result := s.DataStorage().Query(
				cppbridge.DataStorageQuery{
					StartTimestampMs: mint,
					EndTimestampMs:   maxt,
					LabelSetIDs:      lssQueryResult.IDs(),
				},
				downsamplingMS,
				hints,
			)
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
