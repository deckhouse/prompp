package storage

import (
	"context"
	"math"
	"sync/atomic"

	"github.com/go-kit/log"
	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/prometheus/prometheus/config"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp-pkg/model"
	"github.com/prometheus/prometheus/pp-pkg/storage/autosharding"
	aobservations "github.com/prometheus/prometheus/pp-pkg/storage/observations/appender"
	qobservations "github.com/prometheus/prometheus/pp-pkg/storage/observations/query"
	robservations "github.com/prometheus/prometheus/pp-pkg/storage/observations/resource"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/hatracker"
	pp_storage "github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/appender"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/pp/go/util"
	"github.com/prometheus/prometheus/pp/go/util/stagestats"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/storage"
)

const (
	// shardingUpdateBit marks a reload in progress in the observation config counter.
	shardingUpdateBit = 1
	// initialObservationProfile is the first stable, nonzero observation config version.
	initialObservationProfile = 2
)

//
// appendRequest
//

// appendRequest carries decoded data and its observation into the common active-head append path.
type appendRequest struct {
	incoming    *appender.IncomingData
	state       *cppbridge.StateV2
	commitToWal bool
	observation aobservations.Observation
	// duplicateLabelNameSeriesSkipped is the number of Remote Write series that the hashdex skipped
	// because of a repeated label name.
	duplicateLabelNameSeriesSkipped uint32
	// ignoreAdmissionError preserves the legacy Go-model append result when head admission fails.
	ignoreAdmissionError bool
}

//
// Adapter
//

var _ storage.Storage = (*Adapter)(nil)

// Adapter implements [storage.Queryable] and appends data to the active head.
type Adapter struct {
	proxy                 *pp_storage.Proxy
	builder               *pp_storage.Builder
	haTracker             *hatracker.HighAvailabilityTracker
	hashdexFactory        cppbridge.HashdexFactory
	hashdexLimits         atomic.Value // stores [cppbridge.WALHashdexLimits]
	transparentState      *cppbridge.StateV2
	mergeOutOfOrderChunks func()
	scrapeInterval        atomic.Int64

	// stat
	activeQuerierMetrics  *querier.Metrics
	storageQuerierMetrics *querier.Metrics
	appendDuration        prometheus.Histogram
	samplesAppended       prometheus.Counter
	// duplicateLabelNameSeriesSkipped counts Remote Write series skipped because of a repeated label name.
	duplicateLabelNameSeriesSkipped prometheus.Counter
	appendRecorders                 appender.Recorders
	appendObservations              *aobservations.Observations
	queryObservations               *qobservations.Observations
	resourceObservations            *robservations.Observations

	clock              clockwork.Clock
	autoSharding       *autosharding.Observer
	observationProfile atomic.Uint64
}

// NewAdapter init new [Adapter].
func NewAdapter(
	clock clockwork.Clock,
	proxy *pp_storage.Proxy,
	builder *pp_storage.Builder,
	mergeOutOfOrderChunks func(),
	registerer prometheus.Registerer,
) *Adapter {
	factory := util.NewUnconflictRegisterer(registerer)
	ar := &Adapter{
		clock:                 clock,
		proxy:                 proxy,
		builder:               builder,
		haTracker:             hatracker.NewHighAvailabilityTracker(clock, registerer),
		hashdexFactory:        cppbridge.HashdexFactory{},
		transparentState:      cppbridge.NewTransitionStateV2(),
		mergeOutOfOrderChunks: mergeOutOfOrderChunks,
		activeQuerierMetrics:  querier.NewMetrics(registerer, querier.QueryableAppenderSource),
		storageQuerierMetrics: querier.NewMetrics(registerer, querier.QueryableStorageSource),
		appendDuration: factory.NewHistogram(
			prometheus.HistogramOpts{
				Name: "prompp_adapter_append_duration",
				Help: "Append to head duration in microseconds",
				//revive:disable:add-constant // this is Buckets
				Buckets: []float64{
					50, 100, 250, 500, 750,
					1000, 2500, 5000, 7500,
					10000, 25000, 50000, 75000,
					100000, 500000,
				},
				//revive:enable
			},
		),
		samplesAppended: factory.NewCounter(prometheus.CounterOpts{
			Name:        "prometheus_tsdb_head_samples_appended_total",
			Help:        "Total number of appended samples.",
			ConstLabels: prometheus.Labels{"type": "float"},
		}),
		duplicateLabelNameSeriesSkipped: factory.NewCounter(prometheus.CounterOpts{
			Name: "prompp_remote_write_duplicate_label_name_series_skipped_total",
			Help: "Total number of Remote Write series skipped because they have a repeated label name.",
		}),
		appendRecorders: appender.NewRecorders(registerer),
	}
	ar.hashdexLimits.Store(cppbridge.DefaultWALHashdexLimits())

	return ar
}

// enableObservations registers the collectors used by the auto-sharding observer.
func (ar *Adapter) enableObservations(registerer prometheus.Registerer) {
	ar.observationProfile.Store(initialObservationProfile)
	ar.appendObservations = util.MustRegisterOrGet(registerer, aobservations.NewObservations(ar.clock))
	ar.queryObservations = util.MustRegisterOrGet(registerer, qobservations.NewObservations(ar.appendObservations))
	ar.resourceObservations = util.MustRegisterOrGet(
		registerer, robservations.NewObservations(
			ar.clock, ar.appendObservations, ar.resourceSnapshot, robservations.ReadProcess,
		),
	)
}

// AppendGoHeadHashdex appends a rule transaction to the active head, accounting only this final append.
func (ar *Adapter) AppendGoHeadHashdex(
	ctx context.Context,
	hashdex *cppbridge.WALGoHeadHashdex,
	state *cppbridge.StateV2,
	commitToWal bool,
) (cppbridge.RelabelerStats, error) {
	return ar.AppendHashdex(ctx, hashdex, state, commitToWal)
}

// AppendHashdex appends already decoded scrape or WAL input to the active head.
func (ar *Adapter) AppendHashdex(
	ctx context.Context,
	hashdex cppbridge.ShardedData,
	state *cppbridge.StateV2,
	commitToWal bool,
) (cppbridge.RelabelerStats, error) {
	var observation aobservations.Observation
	if ar.appendObservations != nil {
		observation = ar.appendObservations.Begin()
	}

	return ar.append(ctx, appendRequest{
		incoming: &appender.IncomingData{Hashdex: hashdex}, state: state,
		commitToWal: commitToWal, observation: observation,
	})
}

// AppendSnappyProtobuf appends remote-write input, counting invalid payloads separately from completion.
func (ar *Adapter) AppendSnappyProtobuf(
	ctx context.Context,
	compressedData model.ProtobufData,
	state *cppbridge.StateV2,
	commitToWal bool,
) error {
	var observation aobservations.Observation
	if ar.appendObservations != nil {
		observation = ar.appendObservations.Begin()
	}
	hx, skippedSeries, err := cppbridge.DecodeWALSnappyProtobufHashdex(
		compressedData.Bytes(), ar.hashdexLimits.Load().(cppbridge.WALHashdexLimits),
	)
	compressedData.Destroy()

	if err != nil {
		if ar.appendObservations != nil {
			observation.Reject()
		}

		return err
	}

	request := appendRequest{
		incoming: &appender.IncomingData{Hashdex: hx}, state: state,
		commitToWal: commitToWal, observation: observation,
		duplicateLabelNameSeriesSkipped: skippedSeries,
	}

	_, err = ar.append(ctx, request)

	return err
}

// AppendTimeSeries appends Go input from OTLP, scrape or rules to the active head.
func (ar *Adapter) AppendTimeSeries(
	ctx context.Context,
	data model.TimeSeriesBatch,
	state *cppbridge.StateV2,
	commitToWal bool,
) (cppbridge.RelabelerStats, error) {
	observe := ar.appendObservations != nil
	var observation aobservations.Observation
	if observe {
		observation = ar.appendObservations.Begin()
	}

	series := data.TimeSeries()
	hx, err := ar.hashdexFactory.GoModel(series, ar.hashdexLimits.Load().(cppbridge.WALHashdexLimits))
	if err != nil {
		if observe {
			observation.SetInput(uint64(len(series)), uint64(len(series)))
			observation.Reject()
		}
		data.Destroy()

		return cppbridge.RelabelerStats{}, err
	}

	return ar.append(ctx, appendRequest{
		incoming: &appender.IncomingData{Hashdex: hx, Data: data}, state: state,
		commitToWal: commitToWal, observation: observation, ignoreAdmissionError: true,
	})
}

// Appender creates a new [storage.Appender] for [pp_storage.Head].
func (ar *Adapter) Appender(ctx context.Context) storage.Appender {
	return newTimeSeriesAppender(ctx, ar, ar.transparentState)
}

// ApplyConfig updates hashdex limits from the global config.
// Label limit fields follow the same 0 = no limit semantics as scrape config.
func (ar *Adapter) ApplyConfig(cfg *config.Config) error {
	ar.observationProfile.Add(1)
	limits := cppbridge.WALHashdexLimits{
		MaxLabelNamesPerTimeseries: uint32(cfg.GlobalConfig.LabelLimit),            // #nosec G115 // no overflow
		MaxLabelNameLength:         uint32(cfg.GlobalConfig.LabelNameLengthLimit),  // #nosec G115 // no overflow
		MaxLabelValueLength:        uint32(cfg.GlobalConfig.LabelValueLengthLimit), // #nosec G115 // no overflow
	}
	ar.hashdexLimits.Store(limits)
	ar.scrapeInterval.Store(int64(cfg.GlobalConfig.ScrapeInterval / 1e6)) //revive:disable-line:add-constant // ns to ms
	ar.observationProfile.Add(1)

	return nil
}

// BatchStorage creates a new [storage.BatchStorage] for appending time series data
// to [pp_storage.TransactionHead] and reading appended series data.
func (ar *Adapter) BatchStorage() storage.BatchStorage {
	return NewBatchStorage(
		ar.hashdexFactory,
		ar.hashdexLimits.Load().(cppbridge.WALHashdexLimits),
		ar.builder.BuildTransactionHead(),
		ar.transparentState,
		ar,
	)
}

// ChunkQuerier provides querying access over time series data of a fixed time range.
// The returned querier merges head results and invalidates all selections on close.
func (ar *Adapter) ChunkQuerier(mint, maxt int64) (storage.ChunkQuerier, error) {
	queriers := make([]storage.ChunkQuerier, 0, 1) //revive:disable-line:add-constant // the best way
	ahead := ar.proxy.Get()

	if !headIsOutOfQueryRange(ahead, mint, maxt) {
		queriers = append(
			queriers,
			querier.NewChunkQuerier(
				ahead, querier.NewNoOpShardedDeduplicator, mint, maxt, ar.activeQuerierMetrics,
			),
		)
	}

	for _, head := range ar.proxy.Heads() {
		if ahead.ID() == head.ID() || headIsOutOfQueryRange(head, mint, maxt) {
			continue
		}

		queriers = append(
			queriers,
			querier.NewChunkQuerier(
				head, querier.NewNoOpShardedDeduplicator, mint, maxt, ar.storageQuerierMetrics,
			),
		)
	}

	return querier.NewMergedChunkQuerier(queriers), nil
}

// Close closes the storage and all its underlying resources.
// Implements the [storage.Storage] interface.
func (ar *Adapter) Close() error {
	ar.StopAutoSharding()
	ar.haTracker.Destroy()

	return nil
}

// HeadQuerier returns [storage.Querier] from active head.
func (ar *Adapter) HeadQuerier(mint, maxt int64) (storage.Querier, error) {
	ahead := ar.proxy.Get()
	aTimeInterval := headTimeInterval(ahead)

	return querier.NewQuerier(
		ahead,
		querier.NewNoOpShardedDeduplicator,
		mint,
		maxt,
		ar.scrapeInterval.Load(),
		aTimeInterval.MinT,
		ar.activeQuerierMetrics,
	), nil
}

// HeadSeriesCount returns the number of series in the active head that match the given label
// matchers. It does not read the series data.
func (ar *Adapter) HeadSeriesCount(ctx context.Context, matchers []*labels.Matcher) (int, error) {
	ahead := ar.proxy.Get()
	return querier.NewQuerier(
		ahead,
		querier.NewNoOpShardedDeduplicator,
		0,
		0,
		ar.scrapeInterval.Load(),
		headTimeInterval(ahead).MinT,
		ar.activeQuerierMetrics,
	).SeriesCount(ctx, matchers...)
}

// HeadStatus returns stats of [pp_storage.Head].
func (ar *Adapter) HeadStatus(ctx context.Context, limit int) (*querier.HeadStatus, error) {
	return querier.QueryHeadStatus(ctx, ar.proxy.Get(), limit)
}

// LowestSentTimestamp returns the lowest sent timestamp across all queues.
func (*Adapter) LowestSentTimestamp() int64 {
	return 0
}

// MergeOutOfOrderChunks send signal to merge chunks with out of order data chunks.
func (ar *Adapter) MergeOutOfOrderChunks() {
	ar.mergeOutOfOrderChunks()
}

// Querier calls f() with the given parameters.
// Returns a [querier.MultiQuerier] combining of primary and secondary queriers.
func (ar *Adapter) Querier(mint, maxt int64) (storage.Querier, error) {
	queriers := make([]storage.Querier, 0, 1) //revive:disable-line:add-constant // the best way
	ahead := ar.proxy.Get()
	aTimeInterval := headTimeInterval(ahead)

	if activeHeadIsInQueryRange(aTimeInterval, mint, maxt) {
		q := querier.NewQuerier(
			ahead,
			querier.NewNoOpShardedDeduplicator,
			mint,
			maxt,
			ar.scrapeInterval.Load(),
			aTimeInterval.MinT,
			ar.activeQuerierMetrics,
		)
		q.EnableInstantSelectCache()
		queriers = append(queriers, q)
	}

	for _, head := range ar.proxy.Heads() {
		if ahead.ID() == head.ID() {
			continue
		}

		timeInterval := headTimeInterval(head)

		if mint > timeInterval.MaxT || maxt < timeInterval.MinT {
			continue
		}

		queriers = append(
			queriers,
			querier.NewQuerierWithOutSelectFuncOptimize(
				head,
				querier.NewNoOpShardedDeduplicator,
				mint,
				maxt,
				ar.scrapeInterval.Load(),
				timeInterval.MinT,
				ar.storageQuerierMetrics,
			),
		)
	}

	return querier.NewMultiQuerier(queriers), nil
}

// QueryObserver returns the Exec observer, or nil when workload observations are disabled.
func (ar *Adapter) QueryObserver() promql.QueryObserver {
	if ar.queryObservations == nil {
		return nil
	}

	return ar.queryObservations
}

// StartAutoSharding starts the immutable observe-only configuration before serving requests.
// The source holds no publication capability; reload changes its workload profile.
// The observer copies cfg, which must not be nil.
func (ar *Adapter) StartAutoSharding(
	ctx context.Context,
	cfg *autosharding.Config,
	state func() pp_storage.ShardingState,
	logger log.Logger,
	registerer prometheus.Registerer,
) {
	if cfg.Err != nil || !cfg.Observe {
		ar.autoSharding = autosharding.NewObserver(ctx, cfg, autosharding.Source{}, registerer)

		return
	}
	if ar.appendObservations == nil {
		ar.enableObservations(registerer)
	}

	var previous pp_storage.ShardingState
	var previousConfig uint64
	profile := uint64(1)
	ar.autoSharding = autosharding.NewObserver(ctx, cfg, autosharding.Source{
		Clock: ar.clock, Now: ar.appendObservations.Now, Logger: logger,
		Read: func(ctx context.Context) autosharding.Input {
			active := ar.proxy.Get()
			before, version := state(), ar.observationProfile.Load()
			if before != previous || version != previousConfig {
				profile++
			}

			previous, previousConfig = before, version
			point := autosharding.Observation{
				Resource: ar.resourceObservations.Snapshot(ctx), Epoch: 1, Profile: profile,
			}
			point.QueryStartedAt = ar.appendObservations.Now()
			point.Queries = ar.queryObservations.Snapshot()
			point.QueryFinishedAt = ar.appendObservations.Now()
			after := state()
			reloading := version&shardingUpdateBit != 0 || version != ar.observationProfile.Load()
			targetMismatch := point.Resource.Err() == nil && after.DesiredShards != point.Resource.Head().Shards
			// A publish or config change invalidates this sample. Preparation before a swap is not observable.
			changed := before != after || active != ar.proxy.Get()

			return autosharding.Input{
				Observation: point, Now: ar.appendObservations.Now(), PinnedShards: after.PinnedShards,
				RotationPending: changed || reloading || targetMismatch,
			}
		},
	}, registerer)
}

// StartTime returns the oldest timestamp stored in the storage.
// Implements the [storage.Storage] interface.
func (*Adapter) StartTime() (int64, error) {
	return math.MaxInt64, nil
}

// StopAutoSharding joins sampling before the manager releases its head and native resources.
func (ar *Adapter) StopAutoSharding() {
	if ar.autoSharding != nil {
		ar.autoSharding.Close()
	}
}

// append filters HA replicas and releases any input not consumed by the appender.
func (ar *Adapter) append(ctx context.Context, request appendRequest) (stats cppbridge.RelabelerStats, err error) {
	defer func() {
		if request.incoming.Hashdex != nil {
			request.incoming.Destroy()
		}
	}()

	if ar.haTracker.IsDrop(request.incoming.Hashdex.Cluster(), request.incoming.Hashdex.Replica()) {
		if ar.appendObservations != nil {
			request.observation.DropHA(uint64(request.incoming.Hashdex.InputSize().Samples))
		}

		return stats, nil
	}

	if ar.appendObservations != nil {
		size := request.incoming.Hashdex.InputSize()
		request.observation.SetInput(uint64(size.Samples), uint64(size.Series))
	}

	ar.duplicateLabelNameSeriesSkipped.Add(float64(request.duplicateLabelNameSeriesSkipped))

	return ar.appendToHead(ctx, &request)
}

// appendToHead records the normal append metrics and shares timing boundaries with the observer when enabled.
func (ar *Adapter) appendToHead(
	ctx context.Context,
	request *appendRequest,
) (stats cppbridge.RelabelerStats, err error) {
	observe := ar.appendObservations != nil
	var lap stagestats.Lap
	if observe {
		lap = ar.appendRecorders.Stages.StartAt(request.observation.Wait(), ar.appendObservations)
	} else {
		lap = ar.appendRecorders.Stages.Start()
	}

	admitted := false
	var duration float64
	err = ar.proxy.With(ctx, func(h *pp_storage.Head) error {
		admitted = true
		if observe {
			lap.MarkAt(appender.StageSemaphoreWait, request.observation.Admit(h.ID(), h.Generation()))
		} else {
			lap.Mark(appender.StageSemaphoreWait)
		}

		var appendErr error
		stats, appendErr = appender.New(
			h, services.CFViaRangeByMask, appender.Stats{Lap: lap, Shards: ar.appendRecorders.Shards},
		).Append(ctx, request.incoming, request.state, request.commitToWal)
		duration = ar.finishAppend(&lap, &request.observation, stats, appendErr)

		return appendErr
	})

	if !admitted {
		duration = ar.finishAppend(&lap, &request.observation, stats, err)
		if request.ignoreAdmissionError {
			err = nil
		}
	}

	ar.appendDuration.Observe(duration)
	ar.samplesAppended.Add(float64(stats.SamplesAdded))

	return stats, err
}

// finishAppend accounts the final boundary on the same clock that started the append lap.
func (ar *Adapter) finishAppend(
	lap *stagestats.Lap,
	observation *aobservations.Observation,
	stats cppbridge.RelabelerStats,
	err error,
) float64 {
	if ar.appendObservations == nil {
		return lap.SinceMicroseconds()
	}

	return lap.SinceMicrosecondsAt(observation.Finish(
		uint64(stats.SamplesAdded), uint64(stats.SeriesAccepted), uint64(stats.SeriesAdded), err,
	))
}

// resourceSnapshot protects native reads with admission, then snapshots append counters after releasing it.
func (ar *Adapter) resourceSnapshot(ctx context.Context) (robservations.Head, error) {
	var snapshot robservations.Head
	err := ar.proxy.With(ctx, func(h *pp_storage.Head) error {
		createdAt, err := ar.builder.CreatedAt(h.ID())
		if err != nil {
			return err
		}

		status, err := querier.QueryHeadStatus(ctx, h, 0)
		if err != nil {
			return err
		}

		snapshot = robservations.Head{
			ID: h.ID(), Generation: h.Generation(), Shards: h.NumberOfShards(),
			CreatedAt: createdAt, Series: status.NumSeries(), RetainedHeads: len(ar.proxy.Heads()),
		}

		for shard := range h.RangeShards() {
			target, input := shard.LSSAllocatedMemory()
			snapshot.NativeBytes += target + input + shard.DSAllocatedMemory()
			snapshot.WALBytes += shard.WalCurrentSize()
		}

		return nil
	})
	if err != nil {
		return robservations.Head{}, err
	}

	// Window qualification rejects mismatched head identities if rotation crosses these reads.
	snapshot.Append = ar.appendObservations.Snapshot()

	return snapshot, nil
}

// activeHeadIsInQueryRange reports whether the active head can hold data for the [mint, maxt]
// query range of a [storage.Querier].
//
// A zero-length range [t, t] selects the instant path, which reads the latest sample at or before t
// rather than the samples inside the range. The active head therefore answers it whenever its data
// starts at or before t, even though its last sample is older than t, as it always is for t = now.
// Rotated heads keep the strict check.
func activeHeadIsInQueryRange(timeInterval cppbridge.TimeInterval, mint, maxt int64) bool {
	if mint == maxt {
		return maxt >= timeInterval.MinT
	}

	return mint <= timeInterval.MaxT && maxt >= timeInterval.MinT
}

// headIsOutOfQueryRange reports whether the [pp_storage.Head] holds no data for the [mint, maxt]
// query range.
//
// [headTimeInterval] obtains the bounds of every shard whose cached interval is unknown, computing them
// from the data storage, so the interval here is never a guess. An invalid interval therefore means the
// head holds no data at all, and the comparison below puts such a head out of every query range.
func headIsOutOfQueryRange(head *pp_storage.Head, mint, maxt int64) bool {
	timeInterval := headTimeInterval(head)

	return mint > timeInterval.MaxT || maxt < timeInterval.MinT
}

// headTimeInterval returns [cppbridge.TimeInterval] from [pp_storage.Head].
func headTimeInterval(head *pp_storage.Head) cppbridge.TimeInterval {
	timeInterval := cppbridge.NewInvalidTimeInterval()

	for _, shard := range head.Shards() {
		interval := shard.TimeInterval(false)
		timeInterval.MinT = min(interval.MinT, timeInterval.MinT)
		timeInterval.MaxT = max(interval.MaxT, timeInterval.MaxT)
	}

	return timeInterval
}
