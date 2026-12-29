package keeper

import (
	"container/heap"
	"errors"
	"sync"
	"time"

	"github.com/prometheus/prometheus/pp/go/logger"
)

const (
	// MinHeadConvertingQueueSize the minimum value of the [Keeper]'s queue.
	MinHeadConvertingQueueSize = 2

	// rotationReservationSlots covers one probe and one possible return.
	rotationReservationSlots = 2
)

// ErrorNoSlots error when keeper has no slots.
var ErrorNoSlots = errors.New("keeper has no slots")

// ErrHeadRetained rejects a duplicate of a retained head or a pending admission.
var ErrHeadRetained = errors.New("head is already retained")

// ErrInvalidSlotReservation rejects admission with a missing, foreign, released, or exhausted token.
var ErrInvalidSlotReservation = errors.New("keeper: invalid slot reservation")

//
// RemovedHeadNotifier
//

// RemovedHeadNotifier sends a notify that the [Head] has been removed.
type RemovedHeadNotifier interface {
	// Notify sends a notify that the [Head] has been removed.
	Notify()
}

type sortableHead[THead any] struct {
	head      THead
	createdAt time.Duration
}

type headSortedSlice[THead any] []sortableHead[THead]

func (q *headSortedSlice[THead]) Len() int {
	return len(*q)
}

func (q *headSortedSlice[THead]) Less(i, j int) bool {
	return (*q)[i].createdAt < (*q)[j].createdAt
}

func (q *headSortedSlice[THead]) Swap(i, j int) {
	(*q)[i], (*q)[j] = (*q)[j], (*q)[i]
}

func (q *headSortedSlice[THead]) Push(head any) {
	*q = append(*q, head.(sortableHead[THead]))
}

func (q *headSortedSlice[THead]) Pop() any {
	n := len(*q)
	item := (*q)[n-1]
	*q = (*q)[0 : n-1]
	return item
}

//
// Head
//

// Head the minimum required [Head] implementation for a [Keeper].
type Head[T any] interface {
	// ID returns id [Head].
	ID() string

	// Close closes wals, query semaphore for the inability to get query and clear metrics.
	Close() error

	// for use as a pointer
	*T
}

// SlotReservation is an opaque token issued by [Keeper.ReserveRotation] or [Keeper.ReserveLateReturn].
// Only the original non-nil pointer from the issuing [Keeper] is valid.
type SlotReservation struct {
	// Nonzero size ensures distinct allocations have distinct addresses.
	_ byte
}

//
// Keeper
//

// Keeper holds outdated heads until conversion.
type Keeper[T any, THead Head[T]] struct {
	heads               headSortedSlice[THead]
	removedHeadNotifier RemovedHeadNotifier
	admitting           THead
	admittingFrom       *SlotReservation
	reservation         *SlotReservation
	reservedSlots       int
	lock                sync.RWMutex
}

// NewKeeper init new [Keeper].
func NewKeeper[T any, THead Head[T]](
	keeperCapacity int,
	removedHeadNotifier RemovedHeadNotifier,
) *Keeper[T, THead] {
	return &Keeper[T, THead]{
		heads:               make(headSortedSlice[THead], 0, max(keeperCapacity, MinHeadConvertingQueueSize)),
		removedHeadNotifier: removedHeadNotifier,
	}
}

// Add the [Head] to the [Keeper] if there is a free slot.
func (k *Keeper[T, THead]) Add(head THead, createdAt time.Duration) error {
	k.lock.Lock()
	defer k.lock.Unlock()

	if k.retainsHead(head.ID()) {
		return ErrHeadRetained
	}

	if k.unreservedSlots() <= 0 {
		return ErrorNoSlots
	}

	heap.Push(&k.heads, sortableHead[THead]{head: head, createdAt: createdAt})

	return nil
}

// Close closes for the inability work with [Head].
func (k *Keeper[T, THead]) Close() error {
	k.lock.Lock()
	if len(k.heads) == 0 {
		k.lock.Unlock()
		return nil
	}

	errs := make([]error, 0, len(k.heads))
	for _, head := range k.heads {
		errs = append(errs, head.head.Close())
	}
	k.lock.Unlock()

	return errors.Join(errs...)
}

// HasSlot reports whether an ordinary admission can use an unreserved slot without eviction.
func (k *Keeper[T, THead]) HasSlot() bool {
	k.lock.RLock()
	result := k.unreservedSlots() > 0
	k.lock.RUnlock()
	return result
}

// Heads returns a slice of the [Head]s stored in the [Keeper].
func (k *Keeper[T, THead]) Heads() []THead {
	k.lock.RLock()

	if len(k.heads) == 0 {
		k.lock.RUnlock()
		return nil
	}

	headsCopy := make([]THead, 0, len(k.heads))
	for _, head := range k.heads {
		headsCopy = append(headsCopy, head.head)
	}

	k.lock.RUnlock()

	return headsCopy
}

// PrepareAdmission holds an unreserved slot or, if none is free, the option to
// evict the oldest retained head if it is strictly older than head.
// The queue is unchanged until commit. On success, the caller must call exactly
// one of commit or cancel. Commit cannot fail and returns any evicted head,
// which the caller must close.
func (k *Keeper[T, THead]) PrepareAdmission(
	head THead,
	createdAt time.Duration,
) (commit func() THead, cancel func(), err error) {
	return k.prepareAdmission(nil, head, createdAt)
}

// PrepareReservedAdmission holds one slot from reservation without eviction.
// The caller must pass a live reservation from this keeper. On success, the
// caller must call exactly one of commit or cancel. Commit inserts head and
// returns nil; cancel leaves the queue and reservation unchanged.
func (k *Keeper[T, THead]) PrepareReservedAdmission(
	reservation *SlotReservation,
	head THead,
	createdAt time.Duration,
) (commit func() THead, cancel func(), err error) {
	if reservation == nil {
		return nil, nil, ErrInvalidSlotReservation
	}

	return k.prepareAdmission(reservation, head, createdAt)
}

// ReleaseRotation frees all unused slots in reservation without removing admitted heads
// or revoking a prepared admission. It ignores nil, foreign, and stale reservations.
func (k *Keeper[T, THead]) ReleaseRotation(reservation *SlotReservation) {
	k.lock.Lock()
	if reservation != nil && reservation == k.reservation {
		k.reservation = nil
		k.reservedSlots = 0
	}
	k.lock.Unlock()
}

// Remove removes [Head]s from the [Keeper].
func (k *Keeper[T, THead]) Remove(headsForRemove []THead) {
	if len(headsForRemove) == 0 {
		return
	}

	headsMap := make(map[string]THead, len(headsForRemove))
	for _, head := range headsForRemove {
		headsMap[head.ID()] = nil
	}

	k.lock.Lock()
	newHeads := make([]sortableHead[THead], 0, cap(k.heads))
	for _, head := range k.heads {
		if _, ok := headsMap[head.head.ID()]; ok {
			headsMap[head.head.ID()] = head.head
		} else {
			newHeads = append(newHeads, head)
		}
	}
	k.setHeads(newHeads)
	k.lock.Unlock()

	var shouldNotify bool
	for _, head := range headsMap {
		if head != nil {
			_ = head.Close()
			logger.Infof("[Keeper]: head %s persisted, closed and removed", head.ID())
			shouldNotify = true
		}
	}

	if shouldNotify {
		k.removedHeadNotifier.Notify()
	}
}

// ReserveLateReturn sets aside one free slot without evicting any retained head.
// Callers must release an unused reservation with [Keeper.ReleaseRotation].
func (k *Keeper[T, THead]) ReserveLateReturn() (*SlotReservation, error) {
	return k.reserveRotationSlots(1)
}

// ReserveRotation sets aside two free slots for a probe and its possible return.
// Only one reservation may be active at a time. No retained heads are evicted.
// Callers must release any unused slots with [Keeper.ReleaseRotation].
func (k *Keeper[T, THead]) ReserveRotation() (*SlotReservation, error) {
	return k.reserveRotationSlots(rotationReservationSlots)
}

func (k *Keeper[T, THead]) cancelAdmission() {
	k.lock.Lock()
	k.clearAdmission()
	k.lock.Unlock()
}

func (k *Keeper[T, THead]) clearAdmission() {
	k.admitting = nil
	k.admittingFrom = nil
}

func (k *Keeper[T, THead]) commitAdmission(createdAt time.Duration) THead {
	k.lock.Lock()
	defer k.lock.Unlock()

	next := sortableHead[THead]{head: k.admitting, createdAt: createdAt}
	reservation := k.admittingFrom
	k.clearAdmission()

	switch {
	case reservation != nil && reservation == k.reservation:
		k.reservedSlots--
		if k.reservedSlots == 0 {
			k.reservation = nil
		}
	case reservation == nil && k.unreservedSlots() == 0:
		// If space opened up during registration, the hold prevented it from being taken.
		evicted := k.heads[0].head
		k.heads[0] = next
		heap.Fix(&k.heads, 0)

		return evicted
	}

	heap.Push(&k.heads, next)

	return nil
}

func (k *Keeper[T, THead]) prepareAdmission(
	reservation *SlotReservation,
	head THead,
	createdAt time.Duration,
) (commit func() THead, cancel func(), err error) {
	k.lock.Lock()
	defer k.lock.Unlock()

	if reservation != nil && reservation != k.reservation {
		return nil, nil, ErrInvalidSlotReservation
	}

	if k.retainsHead(head.ID()) {
		return nil, nil, ErrHeadRetained
	}

	if k.admitting != nil {
		return nil, nil, ErrorNoSlots
	}

	if reservation == nil && k.unreservedSlots() <= 0 {
		canEvict := len(k.heads) != 0 && k.heads[0].createdAt < createdAt
		if !canEvict {
			return nil, nil, ErrorNoSlots
		}
	}

	k.admitting = head
	k.admittingFrom = reservation

	return func() THead { return k.commitAdmission(createdAt) }, k.cancelAdmission, nil
}

// reserveRotationSlots admits only one reservation at a time, regardless of size.
func (k *Keeper[T, THead]) reserveRotationSlots(slots int) (*SlotReservation, error) {
	k.lock.Lock()
	defer k.lock.Unlock()

	if k.reservation != nil || k.unreservedSlots() < slots {
		return nil, ErrorNoSlots
	}

	reservation := new(SlotReservation)
	k.reservation = reservation
	k.reservedSlots = slots

	return reservation, nil
}

// retainsHead reports whether id is retained or pending. The caller holds the keeper lock.
func (k *Keeper[T, THead]) retainsHead(id string) bool {
	if k.admitting != nil && k.admitting.ID() == id {
		return true
	}

	for i := range k.heads {
		if k.heads[i].head.ID() == id {
			return true
		}
	}

	return false
}

func (k *Keeper[T, THead]) setHeads(heads headSortedSlice[THead]) {
	k.heads = heads
	heap.Init(&k.heads)
}

// unreservedSlots returns the capacity available to ordinary admissions under the keeper lock.
func (k *Keeper[T, THead]) unreservedSlots() int {
	slots := cap(k.heads) - len(k.heads) - k.reservedSlots
	isCoveredByReservation := k.admittingFrom != nil && k.admittingFrom == k.reservation

	if k.admitting != nil && !isCoveredByReservation {
		slots--
	}

	return slots
}
