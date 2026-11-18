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

// RotationProxy provides the keeper admission and active-head swap primitives used by [Rotator].
type RotationProxy[THead any] interface {
	// Admit retains the old head and returns its evicted predecessor or the zero value.
	// The caller must close any evicted head.
	Admit(head THead, createdAt time.Duration, mayEvict bool, register func() error) (THead, error)
	// Get returns the current active head.
	Get() THead
	// ReplaceWith runs publish under the append priority lock. The callback may veto the swap.
	ReplaceWith(ctx context.Context, newHead THead, publish func(current THead, replace func()) error) error
}

// rotationHead supports identity checks under the append lock.
type rotationHead[TTask Task, TShard, TGoShard Shard] interface {
	Head[TTask, TShard, TGoShard]
	comparable
}

//
// Rotator
//

// Rotator prepares and publishes the next active [Head] and retains the previous head in the keeper.
type Rotator[
	TTask Task,
	TShard, TGoShard Shard,
	THead rotationHead[TTask, TShard, TGoShard],
	TPrepared PreparedHead[THead],
] struct {
	proxyHead             RotationProxy[THead]
	prepareHead           func(uint64, uint16) (TPrepared, error)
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
	THead rotationHead[TTask, TShard, TGoShard],
	TPrepared PreparedHead[THead],
](
	proxyHead RotationProxy[THead],
	prepareHead func(uint64, uint16) (TPrepared, error),
	m Mediator,
	cfg RotatorConfig,
	headInformer HeadInformer,
	headAddedSeriesCopier func(source, destination THead),
	rotatedTrigger func(),
	registerer prometheus.Registerer,
	requests *RotationRequests,
) *Rotator[TTask, TShard, TGoShard, THead, TPrepared] {
	if requests != nil {
		cfg = requests.config
	}

	factory := util.NewUnconflictRegisterer(registerer)
	return &Rotator[TTask, TShard, TGoShard, THead, TPrepared]{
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
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared]) Execute(ctx context.Context) error {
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
			s.runManual(ctx)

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

			s.runFixed(ctx, s.cfg.NumberOfShards())
		case <-manual:
			s.runManual(ctx)
		case pending := <-automatic:
			s.runAutomatic(ctx, &pending)
		}
	}

	return nil
}

// RotationEpoch advances at the beginning and end of each rotation.
// An odd value means build, publication, or post-publication cleanup is in progress.
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared]) RotationEpoch() uint64 {
	return s.rotationEpoch.Load()
}

// cleanup finalizes the published predecessor without changing the publication verdict.
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared]) cleanup(oldHead, newHead THead) error {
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
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared]) guard(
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
//
//revive:disable-next-line:function-length // this is a complex algorithm.
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
//revive:disable-next-line:cognitive-complexity // this is a complex algorithm.
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared]) publish(
	ctx context.Context, oldHead, newHead THead, prepared TPrepared, request *RotationRequest,
) *RotationResult {
	result := &RotationResult{Actual: rotationIdentity(oldHead)}
	target := newHead.NumberOfShards()
	createdAt := s.headInformer.CreatedAt(oldHead.ID())
	var evicted THead

	commit := func(current THead, replace func()) error {
		if err := ctx.Err(); err != nil {
			return err
		}

		if current != oldHead {
			return ErrStaleRotation
		}

		return s.guard(ctx, target, request, func() error {
			retired, err := s.proxyHead.Admit(
				current,
				createdAt,
				request == nil,
				func() error {
					if err := ctx.Err(); err != nil {
						return err
					}

					return prepared.Register()
				},
			)
			if err != nil {
				return err
			}

			evicted = retired
			replace()
			result.Actual = rotationIdentity(newHead)
			result.PublishedAt, result.Applied = time.Now(), true
			if request != nil {
				s.requests.config.SetNumberOfShards(target, false)
			}

			return nil
		})
	}

	attempt := func() error {
		start := time.Now()
		err := s.proxyHead.ReplaceWith(ctx, newHead, commit)
		if result.Applied {
			s.waitLockRotateDuration.Set(float64(result.PublishedAt.Sub(start).Nanoseconds()))
		}

		var zero THead
		if evicted != zero {
			if closeErr := evicted.Close(); closeErr != nil {
				return errors.Join(err, fmt.Errorf("close evicted head %s: %w", evicted.ID(), closeErr))
			}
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
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared]) rotate(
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

	newHead := prepared.Head()
	if oldHead.NumberOfShards() == newHead.NumberOfShards() {
		s.headAddedSeriesCopier(oldHead, newHead)
		if err := LongCFSViaRange(newHead); err != nil {
			logger.Warnf("failed CFS new head: %s : %v", newHead.ID(), err)
		}
	}

	result := s.publish(
		ctx,
		oldHead,
		newHead,
		prepared,
		request,
	)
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
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared]) runAutomatic(
	ctx context.Context, pending *pendingRotation,
) {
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

// runFixed rotates to the given target unless it is superseded before publication.
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared]) runFixed(ctx context.Context, target uint16) {
	if result := s.rotate(ctx, target, nil); result.Err != nil && !errors.Is(result.Err, ErrStaleRotation) {
		logger.Errorf("rotation failed (applied=%t): %v", result.Applied, result.Err)
	}
}

// runManual reconciles the configured target without replacing an already matching head.
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared]) runManual(ctx context.Context) {
	target := s.cfg.NumberOfShards()
	if target != s.proxyHead.Get().NumberOfShards() {
		s.runFixed(ctx, target)
	}
}

// validateAutomatic is called with the config gate held, both before build and before publication.
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared]) validateAutomatic(request *RotationRequest) error {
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
