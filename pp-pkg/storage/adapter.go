package storage

import (
	"context"
	"math"
	"sync/atomic"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/prometheus/prometheus/config"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp-pkg/blocks/upsampler"
	"github.com/prometheus/prometheus/pp-pkg/model"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/hatracker"
	pp_storage "github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/appender"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/pp/go/util"
	"github.com/prometheus/prometheus/storage"
)

//
// downsampler
//

// downsampler is an interface for types that know if downsampling would be applied.
type downsampler interface {
	// WouldDownsample reports whether the current query would apply downsampling.
	WouldDownsample() bool
}

//
// AdapterOptions
//

// AdapterOptions is the options for the Adapter.
type AdapterOptions struct {
	// RetentionMS is the retention time in milliseconds.
	RetentionMS int64

	// DownsamplingMS is the downsampling time in milliseconds.
	DownsamplingMS int64
}

//
// Adapter
//

var _ storage.Storage = (*Adapter)(nil)

// Adapter for implementing the [Queryable] interface and append data.
type Adapter struct {
	proxy                 *pp_storage.Proxy
	builder               *pp_storage.Builder
	haTracker             *hatracker.HighAvailabilityTracker
	hashdexFactory        cppbridge.HashdexFactory
	hashdexLimits         atomic.Value // stores cppbridge.WALHashdexLimits
	transparentState      *cppbridge.StateV2
	mergeOutOfOrderChunks func()
	scrapeInterval        atomic.Int64
	opts                  *AdapterOptions

	// stat
	activeQuerierMetrics  *querier.Metrics
	storageQuerierMetrics *querier.Metrics
	appendDuration        prometheus.Histogram
	samplesAppended       prometheus.Counter
	// duplicateLabelNameSeriesSkipped counts Remote Write series skipped because of a repeated label name.
	duplicateLabelNameSeriesSkipped prometheus.Counter
	appendRecorders                 appender.Recorders
}

// NewAdapter init new [Adapter].
func NewAdapter(
	clock clockwork.Clock,
	proxy *pp_storage.Proxy,
	builder *pp_storage.Builder,
	opts *AdapterOptions,
	mergeOutOfOrderChunks func(),
	registerer prometheus.Registerer,
) *Adapter {
	factory := util.NewUnconflictRegisterer(registerer)
	ar := &Adapter{
		proxy:                 proxy,
		builder:               builder,
		haTracker:             hatracker.NewHighAvailabilityTracker(clock, registerer),
		hashdexFactory:        cppbridge.HashdexFactory{},
		transparentState:      cppbridge.NewTransitionStateV2(),
		mergeOutOfOrderChunks: mergeOutOfOrderChunks,
		opts:                  opts,
		activeQuerierMetrics:  querier.NewMetrics(registerer, querier.QueryableAppenderSource),
		storageQuerierMetrics: querier.NewMetrics(registerer, querier.QueryableStorageSource),
		appendDuration: factory.NewHistogram(
			prometheus.HistogramOpts{
				Name: "prompp_adapter_append_duration",
				Help: "Append to head duration in microseconds",
				Buckets: []float64{
					50, 100, 250, 500, 750,
					1000, 2500, 5000, 7500,
					10000, 25000, 50000, 75000,
					100000, 500000,
				},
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

// AppendHashdex append incoming [cppbridge.HashdexContent] to [Head].
func (ar *Adapter) AppendHashdex(
	ctx context.Context,
	hashdex cppbridge.ShardedData,
	state *cppbridge.StateV2,
	commitToWal bool,
) (stats cppbridge.RelabelerStats, err error) {
	if ar.haTracker.IsDrop(hashdex.Cluster(), hashdex.Replica()) {
		return cppbridge.RelabelerStats{}, nil
	}

	lap := ar.appendRecorders.Stages.Start()
	err = ar.proxy.With(ctx, func(h *pp_storage.Head) error {
		lap.Mark(appender.StageSemaphoreWait)
		var appendError error
		stats, appendError = appender.New(
			h,
			services.CFViaRangeByMask,
			appender.Stats{Lap: lap, Shards: ar.appendRecorders.Shards},
		).Append(
			ctx,
			&appender.IncomingData{Hashdex: hashdex},
			state,
			commitToWal,
		)

		return appendError
	})

	ar.appendDuration.Observe(lap.SinceMicroseconds())
	ar.samplesAppended.Add(float64(stats.SamplesAdded))

	return stats, err
}

// AppendGoHeadHashdex append GoHeadHashdex data to [Head].
func (ar *Adapter) AppendGoHeadHashdex(
	ctx context.Context,
	hashdex *cppbridge.WALGoHeadHashdex,
	state *cppbridge.StateV2,
	commitToWal bool,
) (stats cppbridge.RelabelerStats, err error) {
	return ar.AppendHashdex(ctx, hashdex, state, commitToWal)
}

// AppendSnappyProtobuf append compressed via snappy Protobuf data to [Head].
func (ar *Adapter) AppendSnappyProtobuf(
	ctx context.Context,
	compressedData model.ProtobufData,
	state *cppbridge.StateV2,
	commitToWal bool,
) error {
	hx, err := cppbridge.NewWALSnappyProtobufHashdex(
		compressedData.Bytes(),
		ar.hashdexLimits.Load().(cppbridge.WALHashdexLimits),
	)
	compressedData.Destroy()
	if err != nil {
		return err
	}
	if ar.haTracker.IsDrop(hx.Cluster(), hx.Replica()) {
		return nil
	}

	if phx, ok := hx.(*cppbridge.WALProtobufHashdex); ok {
		ar.duplicateLabelNameSeriesSkipped.Add(float64(phx.SkippedSeriesWithDuplicateLabelName()))
	}

	var floatsAppended float64
	lap := ar.appendRecorders.Stages.Start()
	errAppend := ar.proxy.With(ctx, func(h *pp_storage.Head) error {
		lap.Mark(appender.StageSemaphoreWait)
		stats, err := appender.New(
			h,
			services.CFViaRangeByMask,
			appender.Stats{Lap: lap, Shards: ar.appendRecorders.Shards},
		).Append(
			ctx,
			&appender.IncomingData{Hashdex: hx},
			state,
			commitToWal,
		)
		floatsAppended = float64(stats.SamplesAdded)

		return err
	})

	ar.appendDuration.Observe(lap.SinceMicroseconds())
	ar.samplesAppended.Add(floatsAppended)

	return errAppend
}

// AppendTimeSeries append TimeSeries data to [Head].
func (ar *Adapter) AppendTimeSeries(
	ctx context.Context,
	data model.TimeSeriesBatch,
	state *cppbridge.StateV2,
	commitToWal bool,
) (stats cppbridge.RelabelerStats, err error) {
	hx, err := ar.hashdexFactory.GoModel(data.TimeSeries(), ar.hashdexLimits.Load().(cppbridge.WALHashdexLimits))
	if err != nil {
		data.Destroy()
		return stats, err
	}

	if ar.haTracker.IsDrop(hx.Cluster(), hx.Replica()) {
		data.Destroy()
		return stats, nil
	}

	lap := ar.appendRecorders.Stages.Start()
	_ = ar.proxy.With(ctx, func(h *pp_storage.Head) error {
		lap.Mark(appender.StageSemaphoreWait)
		stats, err = appender.New(
			h,
			services.CFViaRangeByMask,
			appender.Stats{Lap: lap, Shards: ar.appendRecorders.Shards},
		).Append(
			ctx,
			&appender.IncomingData{Hashdex: hx, Data: data},
			state,
			commitToWal,
		)

		return nil
	})

	ar.appendDuration.Observe(lap.SinceMicroseconds())
	ar.samplesAppended.Add(float64(stats.SamplesAdded))

	return stats, err
}

// Appender create a new [storage.Appender] for [Head].
func (ar *Adapter) Appender(ctx context.Context) storage.Appender {
	return newTimeSeriesAppender(ctx, ar, ar.transparentState)
}

// BatchStorage creates a new [storage.BatchStorage] for appending time series data to [TransactionHead]
// and reading appended series data.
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
		q := querier.NewChunkQuerier(
			ahead,
			querier.NewNoOpShardedDeduplicator,
			mint,
			maxt,
			ar.activeQuerierMetrics,
		)
		q.SetDownsampling(ar.opts.RetentionMS, ar.opts.DownsamplingMS)
		queriers = append(queriers, q)
	}

	for _, head := range ar.proxy.Heads() {
		if ahead.ID() == head.ID() || headIsOutOfQueryRange(head, mint, maxt) {
			continue
		}

		q := querier.NewChunkQuerier(
			head,
			querier.NewNoOpShardedDeduplicator,
			mint,
			maxt,
			ar.storageQuerierMetrics,
		)
		q.SetDownsampling(ar.opts.RetentionMS, ar.opts.DownsamplingMS)
		queriers = append(queriers, q)
	}

	return querier.NewMergedChunkQuerier(queriers), nil
}

// ApplyConfig updates hashdex limits from the global config.
// Label limit fields follow the same 0 = no limit semantics as scrape config.
func (ar *Adapter) ApplyConfig(cfg *config.Config) error {
	limits := cppbridge.WALHashdexLimits{
		MaxLabelNamesPerTimeseries: uint32(cfg.GlobalConfig.LabelLimit),            // #nosec G115 // no overflow
		MaxLabelNameLength:         uint32(cfg.GlobalConfig.LabelNameLengthLimit),  // #nosec G115 // no overflow
		MaxLabelValueLength:        uint32(cfg.GlobalConfig.LabelValueLengthLimit), // #nosec G115 // no overflow
	}
	ar.hashdexLimits.Store(limits)
	ar.scrapeInterval.Store(int64(cfg.GlobalConfig.ScrapeInterval / 1e6)) // ns to ms
	return nil
}

// Close closes the storage and all its underlying resources.
// Implements the [storage.Storage] interface.
func (ar *Adapter) Close() error {
	ar.haTracker.Destroy()
	return nil
}

// HeadQuerier returns [storage.Querier] from active head.
func (ar *Adapter) HeadQuerier(mint, maxt int64) (storage.Querier, error) {
	ahead := ar.proxy.Get()
	aTimeInterval := headTimeInterval(ahead)
	q := querier.NewQuerier(
		ahead,
		querier.NewNoOpShardedDeduplicator,
		mint,
		maxt,
		ar.scrapeInterval.Load(),
		aTimeInterval.MinT,
		ar.activeQuerierMetrics,
	)
	q.SetDownsampling(ar.opts.RetentionMS, ar.opts.DownsamplingMS)

	return q, nil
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

// HeadStatus returns stats of Head.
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
		q.SetDownsampling(ar.opts.RetentionMS, ar.opts.DownsamplingMS)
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

		q := querier.NewQuerierWithOutSelectFuncOptimize(
			head,
			querier.NewNoOpShardedDeduplicator,
			mint,
			maxt,
			ar.scrapeInterval.Load(),
			timeInterval.MinT,
			ar.storageQuerierMetrics,
		)
		q.SetDownsampling(ar.opts.RetentionMS, ar.opts.DownsamplingMS)
		queriers = append(queriers, q)
	}

	mq := querier.NewMultiQuerier(queriers)
	if len(queriers) > 0 && ar.wouldDownsample(queriers[0]) {
		return upsampler.NewResolutionQuerier(mq, ar.opts.DownsamplingMS), nil
	}

	return mq, nil
}

// StartTime returns the oldest timestamp stored in the storage.
// Implements the [storage.Storage] interface.
func (*Adapter) StartTime() (int64, error) {
	return math.MaxInt64, nil
}

// wouldDownsample reports whether the querier would apply its own query-time downsampling.
func (*Adapter) wouldDownsample(hq storage.Querier) bool {
	downsamplerQuerier, ok := hq.(downsampler)
	if !ok {
		return false
	}

	return downsamplerQuerier.WouldDownsample()
}

// headIsOutOfQueryRange reports whether the [pp_storage.Head] holds no data for the [mint, maxt]
// query range.
//
// headTimeInterval obtains the bounds of every shard whose cached interval is unknown, computing them
// from the data storage, so the interval here is never a guess. An invalid interval therefore means the
// head holds no data at all, and the comparison below puts such a head out of every query range.
func headIsOutOfQueryRange(head *pp_storage.Head, mint, maxt int64) bool {
	timeInterval := headTimeInterval(head)

	return mint > timeInterval.MaxT || maxt < timeInterval.MinT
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
