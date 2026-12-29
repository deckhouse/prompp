package services

import (
	"context"
	"strconv"
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/prometheus/prometheus/pp/go/logger"
	"github.com/prometheus/prometheus/pp/go/util"
)

// allocatorLabel identifies the allocator reporting memory usage.
const allocatorLabel = "allocator"

// shardIDLabel identifies a shard within a head.
const shardIDLabel = "shard_id"

//
// HeadStatus
//

// HeadStatus holds information about number of series from [Head].
type HeadStatus interface {
	// NumSeries returns number of series.
	NumSeries() uint64
}

//
// shardGauges
//

// shardGauges holds WAL and queue sizes for one shard.
type shardGauges struct {
	wal   int64
	queue int
}

//
// MetricsUpdater
//

// MetricsUpdater samples head metrics in the background and exports active shard snapshots.
type MetricsUpdater[
	TTask Task,
	TShard, TGoShard Shard,
	THead Head[TTask, TShard, TGoShard],
	THeadStatus HeadStatus,
] struct {
	proxyHead       ProxyHead[TTask, TShard, TGoShard, THead]
	m               Mediator
	queryHeadStatus func(ctx context.Context, head THead, limit int) (THeadStatus, error)
	registerer      prometheus.Registerer

	// Memory is tracked per head, including heads still held in the keeper.
	memoryInUse *prometheus.GaugeVec
	series      prometheus.Gauge

	activeWALSize   *prometheus.Desc
	activeQueueSize *prometheus.Desc
	activeShards    atomic.Pointer[[]shardGauges]
}

// NewMetricsUpdater creates a [MetricsUpdater] and registers its shared head gauges.
func NewMetricsUpdater[
	TTask Task,
	TShard, TGoShard Shard,
	THead Head[TTask, TShard, TGoShard],
	THeadStatus HeadStatus,
](
	proxyHead ProxyHead[TTask, TShard, TGoShard, THead],
	m Mediator,
	queryHeadStatus func(ctx context.Context, head THead, limit int) (THeadStatus, error),
	r prometheus.Registerer,
) *MetricsUpdater[TTask, TShard, TGoShard, THead, THeadStatus] {
	factory := util.NewUnconflictRegisterer(r)

	return &MetricsUpdater[TTask, TShard, TGoShard, THead, THeadStatus]{
		proxyHead:       proxyHead,
		m:               m,
		queryHeadStatus: queryHeadStatus,
		registerer:      r,

		memoryInUse: factory.NewGaugeVec(
			prometheus.GaugeOpts{
				Name: "prompp_head_cgo_memory_bytes",
				Help: "Current value memory in use in bytes.",
			},
			[]string{"head_id", allocatorLabel, shardIDLabel},
		),
		series: factory.NewGauge(prometheus.GaugeOpts{
			Name: "prometheus_tsdb_head_series",
			Help: "Total number of series in the head block.",
		}),
		activeWALSize: prometheus.NewDesc(
			"prompp_head_current_wal_size",
			"The size of the WAL of the current head.",
			[]string{shardIDLabel},
			nil,
		),
		activeQueueSize: prometheus.NewDesc(
			"prompp_head_queue_tasks_size",
			"The size of the queue of tasks of the current head.",
			[]string{shardIDLabel},
			nil,
		),
	}
}

// Execute samples head metrics until ctx is canceled or the timer stops.
// A registration failure is logged without stopping collection.
//
//revive:disable-next-line:confusing-naming // other type of Service.
func (s *MetricsUpdater[TTask, TShard, TGoShard, THead, THeadStatus]) Execute(ctx context.Context) error {
	if s.registerer != nil {
		if err := s.registerer.Register(s); err != nil {
			logger.Warnf("Failed to register active shard metrics: %v", err)
		} else {
			defer s.registerer.Unregister(s)
		}
	}

	logger.Infof("The MetricsUpdater is running.")

	defer logger.Infof("The MetricsUpdater stopped.")

	s.collectShardGauges(s.proxyHead.Get())
	ticks := s.m.C()
	for {
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-ticks:
			if !ok {
				return nil
			}
			s.collect(ctx)
		}
	}
}

// Describe implements [prometheus.Collector] for active shard gauges.
func (s *MetricsUpdater[TTask, TShard, TGoShard, THead, THeadStatus]) Describe(ch chan<- *prometheus.Desc) {
	ch <- s.activeWALSize
	ch <- s.activeQueueSize
}

// Collect exports the last active shard snapshot without waiting for the active head.
func (s *MetricsUpdater[TTask, TShard, TGoShard, THead, THeadStatus]) Collect(ch chan<- prometheus.Metric) {
	snapshot := s.activeShards.Load()
	if snapshot == nil {
		return
	}

	for shardID, gauge := range *snapshot {
		label := strconv.Itoa(shardID)
		ch <- prometheus.MustNewConstMetric(s.activeWALSize, prometheus.GaugeValue, float64(gauge.wal), label)
		ch <- prometheus.MustNewConstMetric(s.activeQueueSize, prometheus.GaugeValue, float64(gauge.queue), label)
	}
}

// collect samples the active shard gauges and the series count and memory of heads.
func (s *MetricsUpdater[TTask, TShard, TGoShard, THead, THeadStatus]) collect(ctx context.Context) {
	ahead := s.proxyHead.Get()
	s.collectShardGauges(ahead)

	status, err := s.queryHeadStatus(ctx, ahead, 0)
	if err != nil {
		// error may be only head is rotated, skip
		return
	}

	s.series.Set(float64(status.NumSeries()))

	s.collectMemory(ahead)

	for _, head := range s.proxyHead.Heads() {
		if head.ID() == ahead.ID() {
			continue
		}

		s.collectMemory(head)
	}
}

// collectShardGauges samples the task channels and WAL counters without taking head admission.
func (s *MetricsUpdater[TTask, TShard, TGoShard, THead, THeadStatus]) collectShardGauges(active THead) {
	gauges := make([]shardGauges, active.NumberOfShards())
	for shardID, size := range active.RangeQueueSize() {
		gauges[shardID].queue = size
	}

	for shard := range active.RangeShards() {
		gauges[shard.ShardID()].wal = shard.WalCurrentSize()
	}

	s.activeShards.Store(&gauges)
}

// collectMemory records allocator usage under the head's own ID.
func (s *MetricsUpdater[TTask, TShard, TGoShard, THead, THeadStatus]) collectMemory(head THead) {
	headID := head.ID()
	for shard := range head.RangeShards() {
		ls := make(prometheus.Labels, 3) //revive:disable-line:add-constant it's labels count

		//revive:disable-next-line:add-constant it's base 10
		ls[shardIDLabel] = strconv.FormatUint(uint64(shard.ShardID()), 10)

		ls["head_id"] = headID
		ls[allocatorLabel] = "data_storage"
		s.memoryInUse.With(ls).Set(float64(shard.DSAllocatedMemory()))

		targetLSSMemory, inputLSSMemory := shard.LSSAllocatedMemory()

		ls[allocatorLabel] = "main_lss"
		s.memoryInUse.With(ls).Set(float64(targetLSSMemory))

		ls[allocatorLabel] = "input_lss"
		s.memoryInUse.With(ls).Set(float64(inputLSSMemory))
	}
}
