package services

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/cenkalti/backoff/v4"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/prometheus/prometheus/pp/go/logger"
	"github.com/prometheus/prometheus/pp/go/storage/head/keeper"
	"github.com/prometheus/prometheus/pp/go/util"
)

// defaultRetryInterval is how long fixed rotations wait before retrying a full keeper.
const defaultRetryInterval = 30 * time.Second

//
// RotatorConfig
//

// RotatorConfig config for [Rotator].
type RotatorConfig interface {
	// NumberOfShards returns current number of shards.
	NumberOfShards() uint16
}

//
// RotationProxy
//

// RotationProxy serializes keeper admission and the actual head swap.
type RotationProxy[THead any] interface {
	Get() THead
	PublishRotation(context.Context, RotationPublication[THead]) (bool, error)
}

//
// Rotator
//

// Rotator at the end of the specified interval, it creates a new [Head] and makes it active,
// and sends the old [Head] to the [Keeper].
type Rotator[
	TTask Task,
	TShard, TGoShard Shard,
	THead Head[TTask, TShard, TGoShard],
] struct {
	proxyHead             RotationProxy[THead]
	prepareHead           func(uint64, uint16) (PreparedHead[THead], error)
	m                     Mediator
	cfg                   RotatorConfig
	requests              *RotationRequests
	headInformer          HeadInformer
	headAddedSeriesCopier func(source, destination THead)
	rotatedTrigger        func()
	rotationEpoch         atomic.Uint64

	// stat
	rotateCounter          prometheus.Counter
	events                 *prometheus.CounterVec
	waitLockRotateDuration prometheus.Gauge
	rotationDuration       prometheus.Gauge
}

// NewRotator uses cfg for a timer-only owner, or the settings owned by requests for a controlled owner.
func NewRotator[
	TTask Task,
	TShard, TGoShard Shard,
	THead Head[TTask, TShard, TGoShard],
](
	proxyHead RotationProxy[THead],
	prepareHead func(uint64, uint16) (PreparedHead[THead], error),
	m Mediator,
	cfg RotatorConfig,
	headInformer HeadInformer,
	headAddedSeriesCopier func(source, destination THead),
	rotatedTrigger func(),
	registerer prometheus.Registerer,
	requests *RotationRequests,
) *Rotator[TTask, TShard, TGoShard, THead] {
	if requests != nil {
		cfg = requests.config
	}

	factory := util.NewUnconflictRegisterer(registerer)
	return &Rotator[TTask, TShard, TGoShard, THead]{
		proxyHead:             proxyHead,
		prepareHead:           prepareHead,
		m:                     m,
		cfg:                   cfg,
		requests:              requests,
		headInformer:          headInformer,
		headAddedSeriesCopier: headAddedSeriesCopier,
		rotatedTrigger:        rotatedTrigger,
		rotateCounter: factory.NewCounter(
			prometheus.CounterOpts{
				Name: "prompp_rotator_rotate_count",
				Help: "Total counter of rotate rotatable object.",
			},
		),
		events: factory.NewCounterVec(
			prometheus.CounterOpts{
				Name: "prompp_head_event_count",
				Help: "Number of head events",
			},
			[]string{"type"},
		),
		waitLockRotateDuration: factory.NewGauge(
			prometheus.GaugeOpts{
				Name: "prompp_rotator_wait_lock_rotate_duration",
				Help: "The duration of the lock wait for rotation in nanoseconds",
			},
		),
		rotationDuration: factory.NewGauge(
			prometheus.GaugeOpts{
				Name: "prompp_rotator_rotate_duration",
				Help: "The duration of the rotate in nanoseconds",
			},
		),
	}
}

// Execute starts the [Rotator].
//
//revive:disable-next-line:confusing-naming // other type of Service.
func (s *Rotator[TTask, TShard, TGoShard, THead]) Execute(ctx context.Context) error {
	logger.Infof("The Rotator is running.")
	defer logger.Infof("The Rotator stopped.")

	var manual <-chan struct{}
	var automatic <-chan pendingRotation
	if s.requests != nil {
		manual, automatic = s.requests.manual, s.requests.auto
		defer func() { s.requests.stop(rotationIdentity(s.proxyHead.Get())) }()
	}

	timer := s.m.C()
	for ctx.Err() == nil {
		// Reconcile a pending manual target before accepting more experimental work.
		select {
		case <-manual:
			s.runFixed(ctx, true)

			continue
		default:
		}

		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-timer:
			if !ok {
				return nil
			}

			s.runFixed(ctx, false)
		case <-manual:
			s.runFixed(ctx, true)
		case pending := <-automatic:
			s.runAutomatic(ctx, pending)
		}
	}

	return nil
}

// RotationEpoch advances at the beginning and end of each rotation.
// An odd value means build, publication, or post-publication cleanup is in progress.
func (s *Rotator[TTask, TShard, TGoShard, THead]) RotationEpoch() uint64 {
	return s.rotationEpoch.Load()
}

// cleanup finalizes the published predecessor without changing the publication verdict.
func (s *Rotator[TTask, TShard, TGoShard, THead]) cleanup(oldHead, newHead THead) error {
	err := errors.Join(
		s.headInformer.SetActiveStatus(newHead.ID()),
		MergeOutOfOrderChunksWithHead(oldHead),
		CFSViaRange(oldHead),
		CloseWals(oldHead),
		s.headInformer.SetRotatedStatus(oldHead.ID(), RefreshHeadTimeInterval(oldHead)),
	)

	// WAL swaps must precede SetReadOnly: persistence and metrics use that flag as the boundary.
	oldHead.SetReadOnly()
	ReleaseIngestionStructures(oldHead)

	return err
}

// guard checks policy and pin under the gate that also covers the atomic publication.
func (s *Rotator[TTask, TShard, TGoShard, THead]) guard(
	ctx context.Context, target uint16, request *RotationRequest, commit func() error,
) error {
	if s.requests != nil {
		s.requests.mu.Lock()
		defer s.requests.mu.Unlock()
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if request == nil {
		if s.cfg.NumberOfShards() != target {
			return ErrStaleRotation
		}
	} else if err := s.validateAutomatic(request); err != nil {
		return err
	}

	return commit()
}

// publish retries only fixed rotations denied a keeper slot, without holding either gate during the delay.
func (s *Rotator[TTask, TShard, TGoShard, THead]) publish(
	ctx context.Context, oldHead THead, prepared *PreparedHead[THead], request *RotationRequest,
) *RotationResult {
	result := &RotationResult{Actual: rotationIdentity(oldHead)}
	target := prepared.Head.NumberOfShards()
	publication := RotationPublication[THead]{
		OldHead: oldHead, NewHead: prepared.Head, CreatedAt: s.headInformer.CreatedAt(oldHead.ID()),
		MayEvict: request == nil, Register: prepared.Register,
		Guard: func(commit func() error) error { return s.guard(ctx, target, request, commit) },
		OnPublish: func() {
			result.Actual = rotationIdentity(prepared.Head)
			result.PublishedAt, result.Applied = time.Now(), true
			if request != nil {
				s.requests.config.SetNumberOfShards(target, false)
			}
		},
	}

	attempt := func() error {
		start := time.Now()
		published, err := s.proxyHead.PublishRotation(ctx, publication)
		if published {
			s.waitLockRotateDuration.Set(float64(result.PublishedAt.Sub(start).Nanoseconds()))
		}

		return err
	}

	if request != nil {
		// A full keeper rejects the probe. Return control to the rotation loop rather than
		// holding the candidate and delaying manual or timer work while waiting for capacity.
		result.Err = attempt()

		return result
	}

	result.Err = backoff.Retry(func() error {
		err := attempt()
		if err != nil && (result.Applied || !errors.Is(err, keeper.ErrorNoSlots)) {
			return backoff.Permanent(err)
		}

		return err
	}, backoff.WithContext(backoff.NewConstantBackOff(defaultRetryInterval), ctx))

	return result
}

// rotate performs one serialized build, guarded publication, and cleanup.
func (s *Rotator[TTask, TShard, TGoShard, THead]) rotate(
	ctx context.Context, target uint16, request *RotationRequest,
) *RotationResult {
	start := time.Now()
	oldHead := s.proxyHead.Get()
	if err := s.guard(ctx, target, request, func() error { return nil }); err != nil {
		return &RotationResult{Actual: rotationIdentity(oldHead), Err: err}
	}

	s.rotationEpoch.Add(1)
	defer s.rotationEpoch.Add(1)
	s.rotateCounter.Inc()

	prepared, err := s.prepareHead(oldHead.Generation()+1, target)
	if err != nil {
		return &RotationResult{
			Actual: rotationIdentity(oldHead),
			Err:    fmt.Errorf("build rotation candidate: %w", err),
		}
	}

	newHead := prepared.Head
	if oldHead.NumberOfShards() == newHead.NumberOfShards() {
		s.headAddedSeriesCopier(oldHead, newHead)
		if err := LongCFSViaRange(newHead); err != nil {
			logger.Warnf("failed CFS new head: %s : %v", newHead.ID(), err)
		}
	}

	result := s.publish(ctx, oldHead, &prepared, request)
	if !result.Applied {
		result.Err = errors.Join(result.Err, prepared.Discard())

		return result
	}

	result.Err = errors.Join(result.Err, s.cleanup(oldHead, newHead))
	if result.Err != nil && s.requests != nil {
		s.requests.mu.Lock()
		s.requests.degraded = true
		s.requests.mu.Unlock()
	}

	s.events.WithLabelValues("rotated").Inc()
	s.rotationDuration.Set(float64(time.Since(start).Nanoseconds()))
	s.rotatedTrigger()

	return result
}

// runAutomatic combines service shutdown and caller cancellation and completes the request once.
func (s *Rotator[TTask, TShard, TGoShard, THead]) runAutomatic(ctx context.Context, pending pendingRotation) {
	runCtx, cancel := context.WithCancel(pending.ctx)
	stop := context.AfterFunc(ctx, cancel)
	if ctx.Err() != nil {
		cancel()
	}

	result := s.rotate(runCtx, pending.request.Target, &pending.request)
	stop()
	cancel()
	s.requests.finish(pending.result, result)
}

// runFixed reconciles a manual target or performs a scheduled rotation at the effective count.
func (s *Rotator[TTask, TShard, TGoShard, THead]) runFixed(ctx context.Context, manual bool) {
	target := s.cfg.NumberOfShards()
	if manual && target == s.proxyHead.Get().NumberOfShards() {
		return
	}

	if result := s.rotate(ctx, target, nil); result.Err != nil && !errors.Is(result.Err, ErrStaleRotation) {
		logger.Errorf("rotation failed (applied=%t): %v", result.Applied, result.Err)
	}
}

// validateAutomatic is called with the config gate held, both before build and before publication.
func (s *Rotator[TTask, TShard, TGoShard, THead]) validateAutomatic(request *RotationRequest) error {
	if s.requests.degraded {
		return ErrRotationDegraded
	}

	if s.requests.epoch != request.PolicyEpoch || s.requests.config.PinnedNumberOfShards() != 0 ||
		s.cfg.NumberOfShards() != request.Source.Shards || rotationIdentity(s.proxyHead.Get()) != request.Source {
		return ErrStaleRotation
	}

	return nil
}

// rotationIdentity copies only publication metadata, not a head or its resources.
func rotationIdentity(
	head interface {
		ID() string
		Generation() uint64
		NumberOfShards() uint16
	},
) RotationHead {
	return RotationHead{ID: head.ID(), Generation: head.Generation(), Shards: head.NumberOfShards()}
}
