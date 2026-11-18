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
	// ErrRotationBusy means an automatic request already owns the single trial slot.
	ErrRotationBusy = errors.New("automatic head rotation already pending")
	// ErrRotationStopped means the owner no longer accepts automatic requests.
	ErrRotationStopped = errors.New("head rotation owner stopped")
	// ErrInvalidRotation means a request cannot describe an unequal-shard transition.
	ErrInvalidRotation = errors.New("invalid head rotation request")
	// ErrRotationDegraded blocks automatic requests after publication cleanup fails.
	ErrRotationDegraded = errors.New("head rotation cleanup failed")
)

//
// PreparedHead
//

// PreparedHead owns an unpublished candidate. Register makes its WAL discoverable at commit;
// Discard releases it on failure before commit. The owner must call at most one successfully.
type PreparedHead[THead any] struct {
	Head     THead
	Register func() error
	Discard  func() error
}

//
// RotationPublication
//

// RotationPublication keeps the validation gate held across admission and replacement.
// Guard calls commit synchronously under the owner's config lock or returns without publishing.
// The proxy admits OldHead to the keeper before making NewHead active.
type RotationPublication[THead any] struct {
	OldHead   THead
	NewHead   THead
	CreatedAt time.Duration
	MayEvict  bool
	Register  func() error
	Guard     func(commit func() error) error
	// OnPublish records facts under both the admission and config locks, immediately after the store.
	OnPublish func()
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
// through publication and cleanup. It owns the gate shared between reconfiguration and publication.
// It does not perform resource reservation or expose a production actuation flag.
type RotationRequests struct {
	mu       sync.Mutex
	config   RotationSettings
	manual   chan struct{}
	auto     chan pendingRotation
	epoch    uint64
	busy     bool
	stopped  bool
	degraded bool
}

// NewRotationRequests binds the settings to a single rotation owner.
func NewRotationRequests(config RotationSettings) *RotationRequests {
	return &RotationRequests{
		config: config, manual: make(chan struct{}, 1), auto: make(chan pendingRotation, 1), epoch: 1,
	}
}

// PolicyEpoch is the current configuration revision to bind into a [RotationRequest].
func (r *RotationRequests) PolicyEpoch() uint64 {
	r.mu.Lock()
	epoch := r.epoch
	r.mu.Unlock()

	return epoch
}

// Reconfigure supersedes pending automatic work even when the effective count is unchanged.
// activeShards must read actual count without taking the append-admission lock.
func (r *RotationRequests) Reconfigure(shards uint16, pinned bool, activeShards func() uint16) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.epoch++
	r.config.SetNumberOfShards(shards, pinned)

	if r.stopped || activeShards() == r.config.NumberOfShards() {
		return
	}

	select {
	case r.manual <- struct{}{}:
	default:
	}
}

// Submit accepts an experimental automatic request without waiting for a rotation. The caller must
// complete admission outside this API. Each accepted request sends one non-nil result, then closes
// its channel, even if ctx expires or the recipient abandons it. The owner does not mutate the
// result after sending it. Cancellation cannot undo an already committed publication.
func (r *RotationRequests) Submit(ctx context.Context, request RotationRequest) (<-chan *RotationResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if !request.valid() {
		return nil, ErrInvalidRotation
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	switch {
	case r.stopped:
		return nil, ErrRotationStopped
	case r.degraded:
		return nil, ErrRotationDegraded
	case r.busy:
		return nil, ErrRotationBusy
	}

	result := make(chan *RotationResult, 1)
	r.busy = true
	r.auto <- pendingRotation{ctx: ctx, request: request, result: result}

	return result, nil
}

// finish releases the slot and delivers the final result without blocking the owner.
func (r *RotationRequests) finish(done chan<- *RotationResult, result *RotationResult) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.busy = false
	done <- result
	close(done)
}

// stop seals submission and resolves a queued request that the owner did not take.
func (r *RotationRequests) stop(actual RotationHead) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.stopped = true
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
type pendingRotation struct {
	ctx     context.Context
	request RotationRequest
	result  chan<- *RotationResult
}
