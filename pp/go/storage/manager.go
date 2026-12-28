package storage

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/oklog/run"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/prometheus/prometheus/config"

	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/logger"
	"github.com/prometheus/prometheus/pp/go/storage/block"
	"github.com/prometheus/prometheus/pp/go/storage/catalog"
	"github.com/prometheus/prometheus/pp/go/storage/head/container"
	"github.com/prometheus/prometheus/pp/go/storage/head/head"
	"github.com/prometheus/prometheus/pp/go/storage/head/keeper"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
	"github.com/prometheus/prometheus/pp/go/storage/mediator"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/pp/go/storage/ready"
)

const (
	// DefaultRotateDuration default block duration.
	DefaultRotateDuration = 2 * time.Hour

	// DefaultMergeDuration the default interval for the merge out of order chunks.
	DefaultMergeDuration = 5 * time.Minute

	// DefaultMetricWriteInterval default metric scrape interval.
	DefaultMetricWriteInterval = 15 * time.Second

	// defaultStartMetricWriteInterval the default interval for start [MetricsUpdater] timer.
	defaultStartMetricWriteInterval = 5 * time.Second

	// DefaultPersistDuration the default interval for persisting [Head].
	DefaultPersistDuration = 2 * time.Minute

	// DefaultUnloadDataStorageInterval the default interval for unloading [DataStorage].
	DefaultUnloadDataStorageInterval = 5 * time.Minute

	// defaultStartPersistnerInterval the default interval for start [Persistener] timer.
	defaultStartPersistnerInterval = 15 * time.Second

	// DefaultNumberOfShards is the built-in seed when neither a head nor a configured count is available.
	DefaultNumberOfShards uint16 = 2
)

// ShrinkShardCopier enables the shrinking shard copier.
// Disable it with PROMPP_FEATURES=disable_shrink_shard_copier.
var ShrinkShardCopier = true

//
// Options
//

// Options manager launch options.
type Options struct {
	Seed                uint64
	BlockDuration       time.Duration
	CommitInterval      time.Duration
	MaxRetentionPeriod  time.Duration
	HeadRetentionPeriod time.Duration
	KeeperCapacity      int
	DataDir             string
	MaxSegmentSize      uint32

	// NumberOfShards is the startup seed when no catalog head can be resumed; zero uses the default.
	NumberOfShards uint16
	// PinnedShards is the explicit YAML pin at startup. Zero means no YAML pin.
	PinnedShards uint16
	// FallbackShardPin is the startup feature pin used whenever YAML does not specify a pin.
	FallbackShardPin uint16
}

//
// Manager
//

// Manager manages services for the work of the heads.
type Manager struct {
	g             run.Group
	stop          context.CancelFunc
	stopMediators func()
	runDone       chan struct{}
	shutdownDone  chan struct{}
	shutdownOnce  sync.Once
	shutdownErr   error
	// runClaimed is set by Run or Shutdown, whichever claims the group first.
	runClaimed atomic.Bool

	builder          *Builder
	proxy            *Proxy
	cgogc            *cppbridge.CGOGC
	cfg              *Config
	rotatorMediator  *mediator.Mediator
	nextRotation     func() time.Time
	rotationRequests *services.RotationRequests[*keeper.SlotReservation]
	mergerMediator   *mediator.Mediator
	rotationEpoch    func() uint64
	fallbackShardPin uint16
}

// ShardingState is the desired shard count, manual pin, and rotation lifecycle snapshot.
type ShardingState struct {
	PinnedShards  uint16
	DesiredShards uint16
	RotationEpoch uint64
}

// NewManager init new [Manager].
//
//revive:disable-next-line:function-length // this is contructor.
func NewManager(
	o *Options,
	clock clockwork.Clock,
	hcatalog *catalog.Catalog,
	reloadBlocksNotifier *TriggerNotifier,
	removedHeadNotifier *TriggerNotifier,
	readyNotifier ready.Notifier,
	r prometheus.Registerer,
) (*Manager, error) {
	if o == nil {
		return nil, errors.New("manager options is nil")
	}

	dataDir, err := filepath.Abs(o.DataDir)
	if err != nil {
		return nil, err
	}
	o.DataDir = dataDir

	dirStat, err := os.Stat(o.DataDir)
	if err != nil {
		return nil, fmt.Errorf("failed to stat dir: %w", err)
	}

	if !dirStat.IsDir() {
		return nil, fmt.Errorf("%s is not directory", o.DataDir)
	}

	if reclaimErr := reclaimPreparedHeads(dataDir, hcatalog); reclaimErr != nil {
		return nil, fmt.Errorf("reclaim prepared heads: %w", reclaimErr)
	}

	unloadDataStorageInterval := DefaultUnloadDataStorageInterval

	builder := NewBuilder(hcatalog, o.DataDir, o.MaxSegmentSize, r, unloadDataStorageInterval)
	loader := NewLoader(o.DataDir, o.MaxSegmentSize, r, unloadDataStorageInterval)
	pin := cmp.Or(o.PinnedShards, o.FallbackShardPin)
	h, err := UploadOrBuildHead(clock, hcatalog, builder, loader, o.BlockDuration, cmp.Or(pin, o.NumberOfShards))
	if err != nil {
		return nil, err
	}

	if _, err = hcatalog.SetStatus(h.ID(), catalog.StatusActive); err != nil {
		return nil, errors.Join(fmt.Errorf("failed to set active status: %w", err), h.Close())
	}

	cfg := NewConfig(h.NumberOfShards())
	hKeeper := keeper.NewKeeper[Head](
		o.KeeperCapacity,
		removedHeadNotifier,
	)

	proxy := NewProxy(container.NewWeighted(h, container.DefaultBackPressure), hKeeper, services.CFSViaRange)
	capacity := NewRotationCapacityReader(o.DataDir, func() int {
		return hcatalog.PersistenceBacklog(proxy.Get().ID())
	})

	rotateTimer := mediator.NewRotateTimerWithSeed(clock, o.BlockDuration, o.Seed)
	nextRotation := rotateTimer.ArmedAt
	requests := services.NewScheduledRotationRequests[*keeper.SlotReservation](
		cfg,
		capacity,
		clock,
		nextRotation,
	)
	if pin != 0 {
		requests.Reconfigure(pin, h.NumberOfShards)
	}

	m := &Manager{
		g:                run.Group{},
		runDone:          make(chan struct{}),
		shutdownDone:     make(chan struct{}),
		builder:          builder,
		proxy:            proxy,
		cgogc:            cppbridge.NewCGOGC(r),
		cfg:              cfg,
		nextRotation:     nextRotation,
		rotationRequests: requests,
		rotatorMediator:  mediator.NewMediator(rotateTimer),
		mergerMediator: mediator.NewMediator(
			mediator.NewConstantIntervalTimer(clock, DefaultMergeDuration, DefaultMergeDuration),
		),
		fallbackShardPin: o.FallbackShardPin,
	}

	m.initServices(o, hcatalog, builder, loader, reloadBlocksNotifier, readyNotifier, clock, r)
	logger.Infof("[Head Manager] created")

	return m, nil
}

// ApplyConfig uses the YAML pin, the feature pin, or the active count, in that order.
func (m *Manager) ApplyConfig(cfg *config.Config) error {
	logger.Infof("reconfiguration start")
	defer logger.Infof("reconfiguration completed")

	m.rotationRequests.Reconfigure(
		cmp.Or(cfg.ReceiverConfig.PinnedNumberOfShards(), m.fallbackShardPin),
		func() uint16 { return m.proxy.Get().NumberOfShards() },
	)

	return nil
}

// Builder returns builder for [Head].
func (m *Manager) Builder() *Builder {
	return m.builder
}

// ExperimentalRotation exposes the existing rotation owner and its armed periodic deadline for explicit trials.
// The deadline and automatic publication receipts use the clock supplied to [NewManager].
// It does not start a controller or change the policy used by periodic and manual rotations.
func (m *Manager) ExperimentalRotation() (*services.RotationRequests[*keeper.SlotReservation], func() time.Time) {
	return m.rotationRequests, m.nextRotation
}

// MergeOutOfOrderChunks send signal to merge chunks with out of order data chunks.
func (m *Manager) MergeOutOfOrderChunks() {
	m.mergerMediator.Trigger()
}

// Proxy returns proxy to the active [Head] and the keeper of old [Head]s.
func (m *Manager) Proxy() *Proxy {
	return m.proxy
}

// Run launches the [Manager]'s services at most once, unless [Manager.Shutdown] has already started.
func (m *Manager) Run() error {
	if !m.runClaimed.CompareAndSwap(false, true) {
		return nil
	}
	defer close(m.runDone)

	return m.g.Run()
}

// ShardingState returns a coherent count and pin with the current rotation epoch.
func (m *Manager) ShardingState() ShardingState {
	state := atomic.LoadUint32(&m.cfg.numberOfShards)
	sharding := ShardingState{
		DesiredShards: uint16(state), // #nosec G115 // upper bits contain the pin flag
		RotationEpoch: m.rotationEpoch(),
	}
	if state&shardCountPinned != 0 {
		sharding.PinnedShards = sharding.DesiredShards
	}

	return sharding
}

// initServices initializes services for startup.
//
//revive:disable-next-line:function-length // init contructor.
func (m *Manager) initServices(
	o *Options,
	hcatalog *catalog.Catalog,
	builder *Builder,
	loader *Loader,
	reloadBlocksTriggerNotifier *TriggerNotifier,
	readyNotifier ready.Notifier,
	clock clockwork.Clock,
	r prometheus.Registerer,
) {
	ctx, stop := context.WithCancel(context.Background())
	m.stop = stop

	persistenerMediator := mediator.NewMediator(
		mediator.NewConstantIntervalTimer(clock, defaultStartPersistnerInterval, DefaultPersistDuration),
	)
	committerMediator := mediator.NewMediator(
		mediator.NewConstantIntervalTimer(clock, o.CommitInterval, o.CommitInterval),
	)
	metricsUpdaterMediator := mediator.NewMediator(
		mediator.NewConstantIntervalTimer(clock, defaultStartMetricWriteInterval, DefaultMetricWriteInterval),
	)

	m.stopMediators = sync.OnceFunc(func() {
		persistenerMediator.Close()
		m.rotatorMediator.Close()
		committerMediator.Close()
		m.mergerMediator.Close()
		metricsUpdaterMediator.Close()
	})
	stopMediators := func(error) { m.stopMediators() }

	// Termination handler.
	m.g.Add(
		func() error {
			readyNotifier.NotifyReady()
			<-ctx.Done()

			return nil
		},
		func(error) {
			stop()
		},
	)

	// Persistener
	m.g.Add(
		func() error {
			services.NewPersistenerService(
				m.proxy,
				loader,
				hcatalog,
				block.NewWriter[*shard.Shard](
					o.DataDir,
					block.DefaultChunkSegmentSize,
					o.BlockDuration,
					o.MaxRetentionPeriod,
					o.BlockDuration,
					clock,
					r,
				),
				reloadBlocksTriggerNotifier,
				clock,
				persistenerMediator,
				o.MaxRetentionPeriod,
				o.HeadRetentionPeriod,
				r,
			).Execute()

			return nil
		},
		stopMediators,
	)

	// Rotator
	rotator := services.NewRotator(
		m.proxy,
		builder.PrepareRotation,
		m.rotatorMediator,
		m.cfg,
		&headInformer{catalog: hcatalog},
		head.CopyAddedSeries[*shard.Shard, *shard.PerGoroutineShard](m.shardCopier()),
		persistenerMediator.TriggerWithResetTimer,
		r,
		m.rotationRequests,
	)
	m.rotationEpoch = rotator.RotationEpoch
	m.g.Add(
		func() error {
			return rotator.Execute(ctx)
		},
		stopMediators,
	)

	// Committer
	m.g.Add(
		func() error {
			return services.NewCommitter(
				m.proxy,
				committerMediator,
				isNewHead(clock, hcatalog, o.CommitInterval),
			).Execute(ctx)
		},
		stopMediators,
	)

	// Merger
	m.g.Add(
		func() error {
			return services.NewMerger(
				m.proxy,
				m.mergerMediator,
				isNewHead(clock, hcatalog, DefaultMergeDuration),
			).Execute(ctx)
		},
		stopMediators,
	)

	// MetricsUpdater
	m.g.Add(
		func() error {
			return services.NewMetricsUpdater(
				m.proxy,
				metricsUpdaterMediator,
				querier.QueryHeadStatus,
				r,
			).Execute(ctx)
		},
		stopMediators,
	)

	cppbridge.NewCppMetricsCollector(r)
}

// shardCopier returns the shard copier function.
func (m *Manager) shardCopier() func(source, destination *shard.Shard) {
	if ShrinkShardCopier {
		return shard.CopyLSSWithShrink
	}

	return shard.CopyAddedSeries
}

// Shutdown stops the manager and releases its resources once all services have exited.
// Canceling ctx stops the caller's wait but does not interrupt cleanup.
func (m *Manager) Shutdown(ctx context.Context) error {
	m.shutdownOnce.Do(func() {
		unstarted := m.runClaimed.CompareAndSwap(false, true)
		m.stop()
		go func() {
			defer close(m.shutdownDone)

			if unstarted {
				m.stopMediators()
			} else {
				<-m.runDone
			}

			m.shutdownErr = errors.Join(m.proxy.Close(), m.cgogc.Shutdown(context.Background()))
		}()
	})

	select {
	case <-m.shutdownDone:
		return m.shutdownErr
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// headInformer wrapper over [catalog.Catalog] for set statuses and get info.
type headInformer struct {
	catalog *catalog.Catalog
}

// CreatedAt returns the timestamp when the [Record]([Head]) was created.
func (hi *headInformer) CreatedAt(headID string) time.Duration {
	record, err := hi.catalog.Get(headID)
	if err != nil {
		return time.Duration(math.MaxInt64)
	}

	return time.Duration(record.CreatedAt()) * time.Millisecond
}

// SetActiveStatus sets the [catalog.StatusActive] status by headID.
func (hi *headInformer) SetActiveStatus(headID string) error {
	_, err := hi.catalog.SetStatus(headID, catalog.StatusActive)
	return err
}

// SetRotatedStatus sets the [catalog.StatusRotated] status and the time bounds of the [Head] data by headID.
func (hi *headInformer) SetRotatedStatus(headID string, timeInterval cppbridge.TimeInterval) error {
	_, err := hi.catalog.SetStatusWithTimeBounds(headID, catalog.StatusRotated, timeInterval.MinT, timeInterval.MaxT)
	return err
}

//
// isNewHead
//

// isNewHead builds a checker that checks if the head is new.
func isNewHead(clock clockwork.Clock, hcatalog *catalog.Catalog, interval time.Duration) func(headID string) bool {
	return func(headID string) bool {
		rec, err := hcatalog.Get(headID)
		if err != nil {
			return true
		}

		return clock.Now().Add(-interval).UnixMilli() < rec.CreatedAt()
	}
}

//
// TriggerNotifier
//

// TriggerNotifier to receive notifications about new events.
type TriggerNotifier struct {
	c chan struct{}
}

// NewTriggerNotifier init new [TriggerNotifier].
func NewTriggerNotifier() *TriggerNotifier {
	return &TriggerNotifier{c: make(chan struct{}, 1)}
}

// Chan returns channel with notifications.
func (tn *TriggerNotifier) Chan() <-chan struct{} {
	return tn.c
}

// Notify sends a notify that the writing is completed.
func (tn *TriggerNotifier) Notify() {
	select {
	case tn.c <- struct{}{}:
	default:
	}
}

//
// uploadOrBuildHead
//

// UploadOrBuildHead uploads or builds a new head.
//
//revive:disable-next-line:function-length // long but readable.
//revive:disable-next-line:cyclomatic // long but readable.
func UploadOrBuildHead(
	clock clockwork.Clock,
	hcatalog *catalog.Catalog,
	builder *Builder,
	loader *Loader,
	blockDuration time.Duration,
	numberOfShards uint16,
) (*Head, error) {
	headRecords := hcatalog.List(
		func(record *catalog.Record) bool {
			statusIsAppropriate := record.Status() == catalog.StatusNew ||
				record.Status() == catalog.StatusActive

			isInBlockTimeRange := clock.Now().Sub(
				time.UnixMilli(record.CreatedAt()),
			).Milliseconds() < blockDuration.Milliseconds()

			return record.DeletedAt() == 0 && statusIsAppropriate && isInBlockTimeRange
		},
		func(lhs, rhs *catalog.Record) bool {
			return lhs.CreatedAt() > rhs.CreatedAt()
		},
	)

	if numberOfShards == 0 {
		numberOfShards = DefaultNumberOfShards
	}

	var generation uint64
	if len(headRecords) == 0 {
		logger.Debugf("[Head Manager] no suitable heads were found, building new")
		return builder.Build(generation, numberOfShards)
	}

	h, err := loader.Load(headRecords[0], generation)
	if err != nil {
		if headRecords[0].Status() == catalog.StatusNew || headRecords[0].Status() == catalog.StatusActive {
			if _, setStatusErr := hcatalog.SetStatus(headRecords[0].ID(), catalog.StatusRotated); setStatusErr != nil {
				logger.Warnf("failed to set rotated status for head {%s}: %s", headRecords[0].ID(), setStatusErr)
			}
		}

		_ = h.Close()

		if errors.Is(err, cppbridge.ErrInvalidEncoderVersion) {
			logger.Warnf("[Head Manager] upload non continuable head {%s}, building new...", headRecords[0].ID())
			return builder.Build(generation+1, numberOfShards)
		}

		if !headRecords[0].Corrupted() {
			if _, setCorruptedErr := hcatalog.SetCorrupted(headRecords[0].ID()); setCorruptedErr != nil {
				logger.Errorf("failed to set corrupted state, head {%s}: %v", headRecords[0].ID(), setCorruptedErr)
			}
		}

		logger.Warnf("[Head Manager] upload corrupted head {%s}, building new...", headRecords[0].ID())
		return builder.Build(generation+1, numberOfShards)
	}

	if _, err = hcatalog.SetStatus(headRecords[0].ID(), catalog.StatusActive); err != nil {
		logger.Warnf("failed to set active status for head {%s}: %s", headRecords[0].ID(), err)

		return builder.Build(generation+1, numberOfShards)
	}

	return h, nil
}
