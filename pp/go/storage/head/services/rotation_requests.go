package services

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jonboulle/clockwork"
)

var (
	// ErrStaleRotation means the source head, policy epoch,
	// manual target, or publication deadline invalidated a proposal.
	ErrStaleRotation = errors.New("stale head rotation")
	// ErrRotationBusy means an automatic request is pending or a trial still owns the return reserve.
	ErrRotationBusy = errors.New("automatic head rotation or trial already pending")
	// ErrRotationStopped means the owner no longer accepts automatic requests.
	ErrRotationStopped = errors.New("head rotation owner stopped")
	// ErrInvalidRotation means a request contains invalid source, target, or publication bounds.
	ErrInvalidRotation = errors.New("invalid head rotation request")
	// ErrRotationDegraded blocks automatic requests after an unsafe transition outcome.
	ErrRotationDegraded = errors.New("automatic head rotation degraded")
	// ErrRotationInterval means the next ordinary automatic change is not due yet.
	ErrRotationInterval = errors.New("minimum head reshard interval has not elapsed")
	// ErrRotationIntervalPolicy means the owner has no positive interval or rejected a different one.
	ErrRotationIntervalPolicy = errors.New("invalid or conflicting minimum head reshard interval")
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

	// ProbeBefore is an optional exclusive cutoff for starting probe registration, before PublishBefore.
	ProbeBefore time.Time
	// PublishBefore is the exclusive cutoff for starting registration, inherited by a live return.
	// Zero imposes no request cutoff. After durable registration, the swap proceeds even if the cutoff passes.
	PublishBefore time.Time
}

// valid rejects malformed source, target, and publication bounds.
func (r *RotationRequest) valid() bool {
	if !r.ProbeBefore.IsZero() && (r.PublishBefore.IsZero() || !r.ProbeBefore.Before(r.PublishBefore)) {
		return false
	}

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
// PublishedAt uses the owner's clock for automatic rotations; it marks in-process publication, not cleanup.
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
// Its publication deadline is bound to the probe and cannot be extended by the caller.
type ReturnReservation struct {
	// Nonzero size keeps pointer identities distinct for live trials.
	_ byte
}

//
// rotationSlots
//

// rotationOperation determines the admission checks and slot ownership for an automatic request.
type rotationOperation uint8

const (
	// rotationOperationProbe starts a trial with a two-slot reserve.
	rotationOperationProbe rotationOperation = iota + 1
	// rotationOperationTrialReturn uses the unused slot of a live trial.
	rotationOperationTrialReturn
	// rotationOperationLateReturn independently reserves one slot after the trial has ended.
	rotationOperationLateReturn
)

// rotationSlots holds any keeper capacity set aside for a rotation.
type rotationSlots[TSlot any] struct {
	value TSlot
	owner slotReleaser[TSlot]
}

func (s *rotationSlots[TSlot]) release() {
	if s.owner != nil {
		s.owner.ReleaseRotation(s.value)
	}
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
	token         ReturnReservation
	budget        RotationBudget
	source        RotationHead
	target        uint16
	epoch         uint64
	publishBefore time.Time
	slots         rotationSlots[TSlot]
}

//
// lateReturn
//

// lateReturn owns the one-transition budget and any slot acquired for a queued late return.
type lateReturn[TSlot any] struct {
	budget      RotationBudget
	publication uint64
	slots       rotationSlots[TSlot]
}

//
// probePublication
//

// probePublication records the last successful probe without retaining its head or keeper reserve.
type probePublication struct {
	count                uint64
	epoch                uint64
	previousShards       uint16
	hasLateReturnAttempt bool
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
// ReshardStatus
//

// ReshardStatus reports in-process changes of shard count and the remaining wait for an ordinary probe.
// Publications includes both automatic and fixed changes, but excludes same-count rotations.
type ReshardStatus struct {
	Publications uint64
	Remaining    time.Duration
}

//
// RotationRequests
//

// RotationRequests coalesces manual reconciliations and accepts at most one automatic request
// or trial at a time. It owns the gate shared between reconfiguration and publication.
type RotationRequests[TSlot any] struct {
	mu           sync.Mutex
	config       RotationSettings
	manual       chan struct{}
	auto         chan pendingRotation[TSlot]
	capacity     RotationCapacityReader
	clock        clockwork.Clock
	nextRotation func() time.Time
	trial        *rotationTrial[TSlot]
	lastProbe    probePublication
	lastReshard  time.Time
	minInterval  time.Duration
	reshards     uint64
	epoch        uint64
	busy         bool
	stopped      bool
	degraded     bool
}

// NewRotationRequests binds settings and resource sampling to a single rotation owner.
// A nil capacity reader leaves automatic admission unavailable but permits fixed rotations.
func NewRotationRequests[TSlot any](config RotationSettings, capacity RotationCapacityReader) *RotationRequests[TSlot] {
	return NewScheduledRotationRequests[TSlot](
		config,
		capacity,
		clockwork.NewRealClock(),
		nil,
	)
}

// NewScheduledRotationRequests checks publication cutoffs on clock and against the armed periodic timer.
// A nil nextRotation disables the schedule check; a zero timestamp from a non-nil callback disallows publication.
func NewScheduledRotationRequests[TSlot any](
	config RotationSettings,
	capacity RotationCapacityReader,
	clock clockwork.Clock,
	nextRotation func() time.Time,
) *RotationRequests[TSlot] {
	return &RotationRequests[TSlot]{
		config:       config,
		manual:       make(chan struct{}, 1),
		auto:         make(chan pendingRotation[TSlot], 1),
		capacity:     capacity,
		clock:        clock,
		nextRotation: nextRotation,
		lastReshard:  clock.Now(),
		epoch:        1,
	}
}

// ConfigureReshardInterval binds one explicit positive interval to this rotation owner.
// Repeating the same interval is safe; replacing it requires a new owner.
func (r *RotationRequests[TSlot]) ConfigureReshardInterval(interval time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.stopped {
		return ErrRotationStopped
	}
	if interval <= 0 || (r.minInterval != 0 && r.minInterval != interval) {
		return ErrRotationIntervalPolicy
	}

	r.minInterval = interval

	return nil
}

// PolicyEpoch is the current configuration revision to bind into a [RotationRequest].
func (r *RotationRequests[TSlot]) PolicyEpoch() uint64 {
	r.mu.Lock()
	epoch := r.epoch
	r.mu.Unlock()

	return epoch
}

// Reconfigure supersedes pending automatic work and reconciles to the pin, if nonzero.
// Without a pin it keeps the active count, read under the publication gate.
// activeShards must read the count without taking the append-admission lock.
func (r *RotationRequests[TSlot]) Reconfigure(pin uint16, activeShards func() uint16) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.epoch++
	r.releaseTrial()
	active := activeShards()
	target := pin
	if target == 0 {
		target = active
	}

	r.config.SetNumberOfShards(target, pin != 0)
	if r.stopped || active == target {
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

// ReshardStatus returns the current publication count and remaining minimum interval.
func (r *RotationRequests[TSlot]) ReshardStatus() ReshardStatus {
	r.mu.Lock()
	defer r.mu.Unlock()

	return ReshardStatus{Publications: r.reshards, Remaining: r.intervalRemaining()}
}

// Submit enqueues an experimental probe with an explicit peak resource budget.
// The owner must have a configured minimum interval.
// It copies request and budget before returning and retains neither pointer.
// Each accepted request sends one non-nil result, then closes its channel.
// The owner does not mutate the result after sending it.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (r *RotationRequests[TSlot]) Submit(
	ctx context.Context,
	request *RotationRequest,
	budget *RotationBudget,
) (<-chan *RotationResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if request == nil || !request.valid() {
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
	if r.minInterval == 0 {
		return nil, ErrRotationIntervalPolicy
	}

	trial := &rotationTrial[TSlot]{
		budget:        *budget,
		target:        request.Source.Shards,
		epoch:         request.PolicyEpoch,
		publishBefore: request.PublishBefore,
	}

	return r.enqueue(&pendingRotation[TSlot]{
		ctx: ctx, request: *request, trial: trial, operation: rotationOperationProbe,
	}), nil
}

// SubmitLateReturn queues one return to the previous shard count of a successful probe,
// bound to its committed reshard count and policy epoch. The live trial must already be released.
// Only [RotationBudget.Return] is used as the resource increment. PublishBefore must be set and ProbeBefore zero.
// A matching submission consumes the attempt even if its resource budget is refused.
// It copies request and budget; an accepted request delivers one result and no return token.
//
//revive:disable-next-line:cyclomatic // validates the one-shot late-return submission.
func (r *RotationRequests[TSlot]) SubmitLateReturn(
	ctx context.Context,
	request *RotationRequest,
	budget *RotationBudget,
	publication uint64,
) (<-chan *RotationResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if request == nil || !request.valid() {
		return nil, ErrInvalidRotation
	}
	if request.PublishBefore.IsZero() || !request.ProbeBefore.IsZero() {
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

	if r.lastProbe.hasLateReturnAttempt || !r.matchesLateReturn(request, publication) {
		return nil, ErrStaleRotation
	}

	r.lastProbe.hasLateReturnAttempt = true
	if budget == nil || budget.Return.FDs < uint64(request.Target) {
		return nil, ErrRotationBudget
	}

	return r.enqueue(&pendingRotation[TSlot]{
		ctx:       ctx,
		request:   *request,
		operation: rotationOperationLateReturn,
		lateReturn: &lateReturn[TSlot]{
			publication: publication,
			budget: RotationBudget{
				Return:      budget.Return,
				MaxRSSBytes: budget.MaxRSSBytes,
				MaxBacklog:  budget.MaxBacklog,
			},
		},
	}), nil
}

// SubmitReturn enqueues the one compensating transition for a live trial.
// An expired reservation is stale and releases its unused slot without enqueueing a return.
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
		ctx: ctx, trial: trial, operation: rotationOperationTrialReturn,
		request: RotationRequest{
			Source:        trial.source,
			PolicyEpoch:   trial.epoch,
			Target:        trial.target,
			PublishBefore: trial.publishBefore,
		},
	}
	if r.deadlineExpired(&pending.request) {
		r.releaseTrial()

		return nil, ErrStaleRotation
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

// deadlineExpired tests the earliest applicable cutoff using the clock that owns the periodic schedule.
func (r *RotationRequests[TSlot]) deadlineExpired(request *RotationRequest) bool {
	deadline := request.PublishBefore
	if !request.ProbeBefore.IsZero() {
		deadline = request.ProbeBefore
	}

	if r.nextRotation != nil {
		next := r.nextRotation()
		if next.IsZero() {
			return true
		}

		// A probe must leave its entire evaluation and return window before the armed timer.
		if !request.ProbeBefore.IsZero() && !request.PublishBefore.Before(next) {
			return true
		}

		if deadline.IsZero() || next.Before(deadline) {
			deadline = next
		}
	}

	return !deadline.IsZero() && !r.clock.Now().Before(deadline)
}

// enqueue binds the single buffered receipt to an accepted request under the config gate.
func (r *RotationRequests[TSlot]) enqueue(pending *pendingRotation[TSlot]) <-chan *RotationResult {
	result := make(chan *RotationResult, 1)
	pending.result = result
	r.busy = true
	r.auto <- *pending

	return result
}

// intervalRemaining uses the owner's clock while the publication gate is held.
func (r *RotationRequests[TSlot]) intervalRemaining() time.Duration {
	if r.minInterval == 0 {
		return 0
	}

	return r.minInterval - min(r.minInterval, max(0, r.clock.Since(r.lastReshard)))
}

// recordReshard records a committed change of shard count under the publication gate.
func (r *RotationRequests[TSlot]) recordReshard(publishedAt time.Time) {
	r.lastReshard = publishedAt
	r.reshards++
}

// finish resolves the trial reservation and delivers the final result without blocking the owner.
func (r *RotationRequests[TSlot]) finish(pending *pendingRotation[TSlot], result *RotationResult) {
	r.mu.Lock()
	defer r.mu.Unlock()

	switch pending.operation {
	case rotationOperationTrialReturn:
		trial := pending.trial
		if r.trial == trial {
			if !result.Applied {
				r.degraded = true
			}

			r.releaseTrial()
		}
	case rotationOperationLateReturn:
		if !result.Applied {
			pending.lateReturn.slots.release()
		}
	case rotationOperationProbe:
		trial := pending.trial
		if result.Applied && result.Err == nil && trial.epoch == r.epoch {
			trial.source = result.Actual
			r.trial = trial
			r.lastProbe = probePublication{count: r.reshards, epoch: trial.epoch, previousShards: trial.target}
			result.Return = &trial.token
		} else {
			trial.slots.release()
		}
	}

	r.busy = false
	pending.result <- result
	close(pending.result)
}

// matchesLateReturn binds the target to the last probe and rejects an intervening reshard or reload.
// The caller holds the publication gate.
func (r *RotationRequests[TSlot]) matchesLateReturn(request *RotationRequest, publication uint64) bool {
	probe := &r.lastProbe
	return publication != 0 && publication == r.reshards && publication == probe.count &&
		request.PolicyEpoch == r.epoch && request.PolicyEpoch == probe.epoch && request.Target == probe.previousShards
}

// releaseTrial clears the active trial and releases any unused slots under the config gate.
func (r *RotationRequests[TSlot]) releaseTrial() {
	if r.trial == nil {
		return
	}

	r.trial.slots.release()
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
	ctx        context.Context
	request    RotationRequest
	result     chan<- *RotationResult
	trial      *rotationTrial[TSlot]
	lateReturn *lateReturn[TSlot]
	operation  rotationOperation
}

// checkBudget compares the operation's peak demand with the live capacity snapshot.
func (p *pendingRotation[TSlot]) checkBudget(capacity *RotationCapacity) error {
	switch p.operation {
	case rotationOperationProbe:
		return p.trial.budget.CheckProbe(capacity)
	case rotationOperationTrialReturn:
		return p.trial.budget.CheckReturn(capacity)
	case rotationOperationLateReturn:
		return p.lateReturn.budget.CheckReturn(capacity)
	default:
		return ErrInvalidRotation
	}
}

// reservation returns the slots that this request uses for publication.
func (p *pendingRotation[TSlot]) reservation() *rotationSlots[TSlot] {
	if p.operation == rotationOperationLateReturn {
		return &p.lateReturn.slots
	}

	return &p.trial.slots
}
