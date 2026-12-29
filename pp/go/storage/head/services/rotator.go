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
type RotationProxy[THead, TSlot any] interface {
	// PrepareAdmission holds capacity to retain the old head. Call exactly one of commit or cancel.
	// The caller must close any head returned by commit.
	PrepareAdmission(head THead, createdAt time.Duration) (commit func() THead, cancel func(), err error)
	// PrepareReservedAdmission holds one leased slot without eviction. Call exactly one of commit or cancel.
	PrepareReservedAdmission(
		reservation TSlot, head THead, createdAt time.Duration,
	) (commit func() THead, cancel func(), err error)
	// Get returns the current active head.
	Get() THead
	// ReleaseRotation relinquishes any unconsumed slots.
	ReleaseRotation(reservation TSlot)
	// ReplaceWith runs the in-memory commit and swaps the head under the append priority lock.
	ReplaceWith(ctx context.Context, newHead THead, commit func()) error
	// ReserveLateReturn claims one slot without evicting retained heads.
	ReserveLateReturn() (TSlot, error)
	// ReserveRotation claims capacity for the probe and its possible return.
	ReserveRotation() (TSlot, error)
}

// rotationHead supports identity checks before registering a candidate.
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
	TSlot any,
] struct {
	proxyHead             RotationProxy[THead, TSlot]
	prepareHead           func(uint64, uint16) (TPrepared, error)
	m                     Mediator
	cfg                   RotatorConfig
	requests              *RotationRequests[TSlot]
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
	TSlot any,
](
	proxyHead RotationProxy[THead, TSlot],
	prepareHead func(uint64, uint16) (TPrepared, error),
	m Mediator,
	cfg RotatorConfig,
	headInformer HeadInformer,
	headAddedSeriesCopier func(source, destination THead),
	rotatedTrigger func(),
	registerer prometheus.Registerer,
	requests *RotationRequests[TSlot],
) *Rotator[TTask, TShard, TGoShard, THead, TPrepared, TSlot] {
	if requests != nil {
		cfg = requests.config
	}

	factory := util.NewUnconflictRegisterer(registerer)
	return &Rotator[TTask, TShard, TGoShard, THead, TPrepared, TSlot]{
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
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared, TSlot]) Execute(ctx context.Context) error {
	logger.Infof("The Rotator is running.")
	defer logger.Infof("The Rotator stopped.")

	var manual <-chan struct{}
	var automatic <-chan pendingRotation[TSlot]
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

			s.runTimer(ctx)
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
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared, TSlot]) RotationEpoch() uint64 {
	return s.rotationEpoch.Load()
}

// cleanup finalizes the published predecessor without changing the publication verdict.
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared, TSlot]) cleanup(oldHead, newHead THead) error {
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

// guard checks policy, pin, and automatic timing under the gate that covers publication.
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared, TSlot]) guard(
	ctx context.Context, target uint16, pending *pendingRotation[TSlot], commit func() error,
) error {
	if s.requests != nil {
		s.requests.mu.Lock()
		defer s.requests.mu.Unlock()
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if pending == nil {
		if s.cfg.NumberOfShards() != target {
			return ErrStaleRotation
		}
	} else if err := s.validateAutomatic(pending); err != nil {
		return err
	}

	return commit()
}

// matchesAutomaticState checks that the request still describes the unpinned active head.
// The caller holds the configuration and publication gate.
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared, TSlot]) matchesAutomaticState(
	request *RotationRequest,
) bool {
	return s.requests.epoch == request.PolicyEpoch && s.requests.config.PinnedNumberOfShards() == 0 &&
		s.cfg.NumberOfShards() == request.Source.Shards && rotationIdentity(s.proxyHead.Get()) == request.Source
}

// publish retries only fixed rotations denied a keeper slot, without holding the config gate during the delay.
// The automatic owner makes one attempt and relinquishes its candidate on refusal.
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared, TSlot]) publish(
	ctx context.Context,
	oldHead, newHead THead,
	prepared TPrepared,
	pending *pendingRotation[TSlot],
) *RotationResult {
	result := &RotationResult{Actual: rotationIdentity(oldHead)}
	var registered bool
	attempt := func() error {
		var err error
		registered, err = s.publishOnce(ctx, oldHead, newHead, prepared, pending, result)

		return err
	}

	if pending != nil {
		// Never hold an automatic candidate and its reserve while retrying in the owner loop.
		result.Err = attempt()
	} else {
		result.Err = backoff.Retry(func() error {
			err := attempt()
			if err != nil && (registered || !errors.Is(err, keeper.ErrorNoSlots)) {
				return backoff.Permanent(err)
			}

			return err
		}, backoff.WithContext(backoff.NewConstantBackOff(defaultRetryInterval), ctx))
	}

	if !result.Applied {
		if registered {
			// A refused swap must not remove a WAL that startup can already discover.
			result.Err = errors.Join(result.Err, newHead.Close())
		} else {
			result.Err = errors.Join(result.Err, prepared.Discard())
		}
	}

	return result
}

// publishOnce keeps reconfiguration serialized from the final checks through publication.
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared, TSlot]) publishOnce(
	ctx context.Context,
	oldHead, newHead THead,
	prepared TPrepared,
	pending *pendingRotation[TSlot],
	result *RotationResult,
) (bool, error) {
	createdAt := s.headInformer.CreatedAt(oldHead.ID())
	target := newHead.NumberOfShards()
	now := time.Now
	if s.requests != nil {
		now = s.requests.clock.Now
	}

	var evicted THead
	var registered bool
	err := s.guard(ctx, target, pending, func() error {
		if s.proxyHead.Get() != oldHead {
			return ErrStaleRotation
		}

		admit, cancel, err := s.preparePublication(ctx, oldHead, createdAt, prepared, pending)
		if err != nil {
			return err
		}
		registered = true

		// Once the WAL is discoverable, cancellation must not veto the swap.
		// Manager waits for the rotation owner before closing the container.
		start := now()
		if err := s.proxyHead.ReplaceWith(
			context.WithoutCancel(ctx),
			newHead,
			func() { evicted = admit() },
		); err != nil {
			cancel()

			return err
		}

		result.Actual = rotationIdentity(newHead)
		result.PublishedAt, result.Applied = now(), true
		s.waitLockRotateDuration.Set(float64(result.PublishedAt.Sub(start).Nanoseconds()))
		s.recordPublishedShards(result, oldHead.NumberOfShards(), pending)

		return nil
	})

	var zero THead
	if evicted != zero {
		if closeErr := evicted.Close(); closeErr != nil {
			return registered, errors.Join(err, fmt.Errorf("close evicted head %s: %w", evicted.ID(), closeErr))
		}
	}

	return registered, err
}

// recordPublishedShards updates the reshard interval and desired count under the config gate.
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared, TSlot]) recordPublishedShards(
	result *RotationResult,
	previousShards uint16,
	pending *pendingRotation[TSlot],
) {
	if s.requests != nil && previousShards != result.Actual.Shards {
		s.requests.recordReshard(result.PublishedAt)
	}

	if pending != nil {
		s.requests.config.SetNumberOfShards(result.Actual.Shards, false)
	}
}

// preparePublication holds keeper capacity without changing the visible heads.
// The config gate is held, but the append and keeper locks are not.
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared, TSlot]) preparePublication(
	ctx context.Context,
	current THead,
	createdAt time.Duration,
	prepared TPrepared,
	pending *pendingRotation[TSlot],
) (commit func() THead, cancel func(), err error) {
	if pending == nil {
		commit, cancel, err = s.proxyHead.PrepareAdmission(current, createdAt)
	} else {
		commit, cancel, err = s.proxyHead.PrepareReservedAdmission(pending.reservation().value, current, createdAt)
	}
	if err != nil {
		return nil, nil, err
	}

	if err := ctx.Err(); err != nil {
		cancel()

		return nil, nil, err
	}

	if pending != nil && s.requests.deadlineExpired(&pending.request) {
		cancel()

		return nil, nil, ErrStaleRotation
	}

	if err := prepared.Register(); err != nil {
		cancel()

		return nil, nil, fmt.Errorf("register rotation candidate: %w", err)
	}

	return commit, cancel, nil
}

// rotate performs one serialized build, guarded publication, and cleanup.
//
//revive:disable-next-line:function-length // this is a complex algorithm.
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared, TSlot]) rotate(
	ctx context.Context,
	target uint16,
	pending *pendingRotation[TSlot],
) *RotationResult {
	start := time.Now()
	oldHead := s.proxyHead.Get()
	if err := s.guard(ctx, target, pending, func() error { return nil }); err != nil {
		return &RotationResult{Actual: rotationIdentity(oldHead), Err: err}
	}

	if pending != nil {
		if err := s.reserveAutomatic(ctx, pending); err != nil {
			return &RotationResult{Actual: rotationIdentity(oldHead), Err: err}
		}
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
		pending,
	)
	if !result.Applied {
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

// reserveAutomatic checks live resources without holding the config or append locks.
// Only a probe and a late return acquire new keeper slots.
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared, TSlot]) reserveAutomatic(
	ctx context.Context,
	pending *pendingRotation[TSlot],
) error {
	capacity, err := s.requests.capacity(ctx)
	if err != nil {
		return errors.Join(ErrRotationBudget, err)
	}

	if err := pending.checkBudget(&capacity); err != nil {
		return err
	}

	return s.guard(ctx, pending.request.Target, pending, func() error {
		var (
			err   error
			slots TSlot
		)

		switch pending.operation {
		case rotationOperationProbe:
			slots, err = s.proxyHead.ReserveRotation()
		case rotationOperationTrialReturn:
			return nil
		case rotationOperationLateReturn:
			slots, err = s.proxyHead.ReserveLateReturn()
		}

		if err != nil {
			return err
		}

		*pending.reservation() = rotationSlots[TSlot]{value: slots, owner: s.proxyHead}
		if pending.operation == rotationOperationLateReturn {
			if err := ctx.Err(); err != nil {
				return err
			}
		}

		if s.requests.deadlineExpired(&pending.request) {
			return ErrStaleRotation
		}

		return nil
	})
}

// runAutomatic combines service shutdown and caller cancellation and completes the request once.
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared, TSlot]) runAutomatic(
	ctx context.Context,
	pending *pendingRotation[TSlot],
) {
	runCtx, cancel := context.WithCancel(pending.ctx)
	stop := context.AfterFunc(ctx, cancel)
	if ctx.Err() != nil {
		cancel()
	}

	result := s.rotate(runCtx, pending.request.Target, pending)
	stop()
	cancel()
	s.requests.finish(pending, result)
}

// runFixed rotates to the given target unless it is superseded before publication.
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared, TSlot]) runFixed(ctx context.Context, target uint16) {
	if result := s.rotate(ctx, target, nil); result.Err != nil && !errors.Is(result.Err, ErrStaleRotation) {
		logger.Errorf("rotation failed (applied=%t): %v", result.Applied, result.Err)
	}
}

// runManual reconciles the configured target without replacing an already matching head.
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared, TSlot]) runManual(ctx context.Context) {
	target := s.cfg.NumberOfShards()
	if target != s.proxyHead.Get().NumberOfShards() {
		s.runFixed(ctx, target)
	}
}

// runTimer ends any unresolved trial before taking the ordinary scheduled rotation path.
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared, TSlot]) runTimer(ctx context.Context) {
	if s.requests != nil {
		s.requests.mu.Lock()
		s.requests.releaseTrial()
		s.requests.mu.Unlock()
	}

	s.runFixed(ctx, s.cfg.NumberOfShards())
}

// validateAutomatic is called with the config gate held, both before build and before publication.
func (s *Rotator[TTask, TShard, TGoShard, THead, TPrepared, TSlot]) validateAutomatic(
	pending *pendingRotation[TSlot],
) error {
	r := s.requests

	if r.degraded {
		return ErrRotationDegraded
	}

	if pending.operation == rotationOperationTrialReturn && pending.trial != r.trial {
		return ErrStaleRotation
	}

	request := &pending.request

	if !s.matchesAutomaticState(request) {
		return ErrStaleRotation
	}

	if pending.operation == rotationOperationLateReturn &&
		!r.matchesLateReturn(request, pending.lateReturn.publication) {
		return ErrStaleRotation
	}

	if r.deadlineExpired(request) {
		return ErrStaleRotation
	}
	if pending.operation != rotationOperationTrialReturn && r.intervalRemaining() > 0 {
		return ErrRotationInterval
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
