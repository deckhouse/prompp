package services

import (
	"context"
	"errors"
	"sync"
	"time"
)

var (
	// ErrStaleRotation means the source head, policy epoch, or manual target invalidated a proposal.
	ErrStaleRotation = errors.New("stale head rotation")
	// ErrRotationBusy means an automatic request is pending or a trial still owns the return reserve.
	ErrRotationBusy = errors.New("automatic head rotation or trial already pending")
	// ErrRotationStopped means the owner no longer accepts automatic requests.
	ErrRotationStopped = errors.New("head rotation owner stopped")
	// ErrInvalidRotation means a request cannot describe an unequal-shard transition.
	ErrInvalidRotation = errors.New("invalid head rotation request")
	// ErrRotationDegraded blocks automatic requests after an unsafe transition outcome.
	ErrRotationDegraded = errors.New("automatic head rotation degraded")
)

//
// PreparedHead
//

// PreparedHead is the candidate lifecycle required by [Rotator].
type PreparedHead[THead any] interface {
	// Discard releases an unpublished candidate without registering it.
	Discard() error
	// Head returns the candidate without transferring ownership.
	Head() THead
	// Register makes the candidate's WAL discoverable at commit.
	Register() error
}

//
// RotationHead
//

// RotationHead identifies one actual generation; generation alone is not unique across restarts.
type RotationHead struct {
	ID         string
	Generation uint64
	Shards     uint16
}

//
// RotationRequest
//

// RotationRequest proposes an unequal-shard transition from one generation and one policy epoch.
// It does not change the desired shard count before publication.
type RotationRequest struct {
	Source      RotationHead
	PolicyEpoch uint64
	Target      uint16
	Reason      string
}

// valid rejects requests that cannot identify an actual source and a different positive target.
func (r *RotationRequest) valid() bool {
	return r.Source.ID != "" &&
		r.Source.Shards != 0 &&
		r.PolicyEpoch != 0 &&
		r.Target != 0 &&
		r.Target != r.Source.Shards
}

//
// RotationResult
//

// RotationResult distinguishes a failed attempt from a publication followed by a cleanup failure.
// PublishedAt is the in-process publication time, not the cleanup completion time or a persisted receipt.
type RotationResult struct {
	Actual      RotationHead
	PublishedAt time.Time
	Applied     bool
	Err         error
	// Return reserves one compensating transition after a successful probe and cleanup.
	Return *ReturnReservation
}

//
// ReturnReservation
//

// ReturnReservation identifies one optional return to a published trial's previous shard count.
// Callers may submit it once or release it through [RotationRequests].
type ReturnReservation struct {
	// Nonzero size keeps pointer identities distinct for live trials.
	_ byte
}

//
// slotReleaser
//

// slotReleaser returns unused slots to the issuer of a rotation reservation.
type slotReleaser[TSlot any] interface {
	// ReleaseRotation releases unused slots without removing retained heads.
	ReleaseRotation(reservation TSlot)
}

//
// rotationTrial
//

// rotationTrial owns keeper slots and the resource envelope until the owner resolves the probe.
type rotationTrial[TSlot any] struct {
	token  ReturnReservation
	budget RotationBudget
	source RotationHead
	target uint16
	epoch  uint64
	slots  TSlot
	owner  slotReleaser[TSlot]
}

//
// RotationSettings
//

// RotationSettings is the count and pin owned by [RotationRequests] for a running controlled rotator.
type RotationSettings interface {
	RotatorConfig
	PinnedNumberOfShards() uint16
	SetNumberOfShards(uint16, bool) bool
}

//
// RotationRequests
//

// RotationRequests coalesces manual reconciliations and accepts at most one automatic request
// or trial at a time. It owns the gate shared between reconfiguration and publication.
type RotationRequests[TSlot any] struct {
	mu       sync.Mutex
	config   RotationSettings
	manual   chan struct{}
	auto     chan pendingRotation[TSlot]
	capacity RotationCapacityReader
	trial    *rotationTrial[TSlot]
	epoch    uint64
	busy     bool
	stopped  bool
	degraded bool
}

// NewRotationRequests binds settings and resource sampling to a single rotation owner.
// A nil capacity reader leaves automatic admission unavailable but permits fixed rotations.
func NewRotationRequests[TSlot any](config RotationSettings, capacity RotationCapacityReader) *RotationRequests[TSlot] {
	return &RotationRequests[TSlot]{
		config:   config,
		manual:   make(chan struct{}, 1),
		auto:     make(chan pendingRotation[TSlot], 1),
		capacity: capacity,
		epoch:    1,
	}
}

// PolicyEpoch is the current configuration revision to bind into a [RotationRequest].
func (r *RotationRequests[TSlot]) PolicyEpoch() uint64 {
	r.mu.Lock()
	epoch := r.epoch
	r.mu.Unlock()

	return epoch
}

// Reconfigure supersedes pending automatic work even when the effective count is unchanged.
// activeShards must read actual count without taking the append-admission lock.
func (r *RotationRequests[TSlot]) Reconfigure(shards uint16, pinned bool, activeShards func() uint16) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.epoch++
	r.releaseTrial()
	r.config.SetNumberOfShards(shards, pinned)

	if r.stopped || activeShards() == r.config.NumberOfShards() {
		return
	}

	select {
	case r.manual <- struct{}{}:
	default:
	}
}

// ReleaseReturn accepts the trial as-is and releases its unused return reserve.
// A stale or foreign reservation has no effect.
func (r *RotationRequests[TSlot]) ReleaseReturn(reservation *ReturnReservation) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.trial != nil && reservation == &r.trial.token {
		r.releaseTrial()
	}
}

// Submit enqueues an experimental probe with an explicit peak resource budget.
// Each accepted request sends one non-nil result, then closes its channel.
// The owner does not mutate the result after sending it.
func (r *RotationRequests[TSlot]) Submit(
	ctx context.Context,
	request RotationRequest,
	budget *RotationBudget,
) (<-chan *RotationResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if !request.valid() {
		return nil, ErrInvalidRotation
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if err := r.checkSubmission(); err != nil {
		return nil, err
	}

	if r.trial != nil {
		return nil, ErrRotationBusy
	}

	if budget == nil || r.capacity == nil {
		return nil, ErrRotationBudget
	}

	if budget.Probe.FDs < uint64(request.Target) || budget.Return.FDs < uint64(request.Source.Shards) {
		return nil, ErrRotationBudget
	}

	trial := &rotationTrial[TSlot]{budget: *budget, target: request.Source.Shards, epoch: request.PolicyEpoch}

	return r.enqueue(&pendingRotation[TSlot]{ctx: ctx, request: request, trial: trial}), nil
}

// SubmitReturn enqueues the one compensating transition for a live trial.
// Cancellation before publication does not permit a second return attempt.
func (r *RotationRequests[TSlot]) SubmitReturn(
	ctx context.Context,
	reservation *ReturnReservation,
) (<-chan *RotationResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if err := r.checkSubmission(); err != nil {
		return nil, err
	}

	if r.trial == nil || reservation != &r.trial.token {
		return nil, ErrStaleRotation
	}

	trial := r.trial
	pending := pendingRotation[TSlot]{
		ctx: ctx, trial: trial, returning: true,
		request: RotationRequest{
			Source: trial.source, PolicyEpoch: trial.epoch, Target: trial.target,
		},
	}

	return r.enqueue(&pending), nil
}

// checkSubmission rejects unavailable owner states under the config gate.
func (r *RotationRequests[TSlot]) checkSubmission() error {
	switch {
	case r.stopped:
		return ErrRotationStopped
	case r.degraded:
		return ErrRotationDegraded
	case r.busy:
		return ErrRotationBusy
	default:
		return nil
	}
}

// enqueue binds the single buffered receipt to an accepted request under the config gate.
func (r *RotationRequests[TSlot]) enqueue(pending *pendingRotation[TSlot]) <-chan *RotationResult {
	result := make(chan *RotationResult, 1)
	pending.result = result
	r.busy = true
	r.auto <- *pending

	return result
}

// finish resolves the trial reservation and delivers the final result without blocking the owner.
func (r *RotationRequests[TSlot]) finish(pending *pendingRotation[TSlot], result *RotationResult) {
	r.mu.Lock()
	defer r.mu.Unlock()

	trial := pending.trial
	switch {
	case pending.returning:
		if r.trial == trial {
			if !result.Applied {
				r.degraded = true
			}

			r.releaseTrial()
		}
	case result.Applied && result.Err == nil && trial.epoch == r.epoch:
		trial.source = result.Actual
		r.trial = trial
		result.Return = &trial.token
	case trial.owner != nil:
		trial.owner.ReleaseRotation(trial.slots)
	}

	r.busy = false
	pending.result <- result
	close(pending.result)
}

// releaseTrial clears the active trial and releases any unused slots under the config gate.
func (r *RotationRequests[TSlot]) releaseTrial() {
	if r.trial == nil {
		return
	}

	r.trial.owner.ReleaseRotation(r.trial.slots)
	r.trial = nil
}

// stop seals submission and resolves a queued request that the owner did not take.
func (r *RotationRequests[TSlot]) stop(actual RotationHead) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.stopped = true
	r.releaseTrial()
	select {
	case pending := <-r.auto:
		r.busy = false
		pending.result <- &RotationResult{Actual: actual, Err: ErrRotationStopped}
		close(pending.result)
	default:
	}
}

//
// pendingRotation
//

// pendingRotation owns the completion channel and the caller's cancellation for one queued request.
type pendingRotation[TSlot any] struct {
	ctx       context.Context
	request   RotationRequest
	result    chan<- *RotationResult
	trial     *rotationTrial[TSlot]
	returning bool
}
