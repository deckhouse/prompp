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
)

// ErrorNoSlots error when keeper has no slots.
var ErrorNoSlots = errors.New("keeper has no slots")

// ErrHeadRetained rejects a duplicate head discovered from a stale persistence snapshot.
var ErrHeadRetained = errors.New("head is already retained")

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

//
// Keeper
//

// Keeper holds outdated heads until conversion.
type Keeper[T any, THead Head[T]] struct {
	heads               headSortedSlice[THead]
	removedHeadNotifier RemovedHeadNotifier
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
	_, err := k.Admit(head, createdAt, false, nil)

	return err
}

// Admit inserts head if there is a free slot or, when mayEvict is true, a strictly older head
// to evict. It runs register, if provided, under the keeper lock before mutating the queue.
// The caller owns any returned evicted head and must close it.
func (k *Keeper[T, THead]) Admit(
	head THead,
	createdAt time.Duration,
	mayEvict bool,
	register func() error,
) (THead, error) {
	k.lock.Lock()
	defer k.lock.Unlock()

	id := head.ID()
	for i := range k.heads {
		if k.heads[i].head.ID() == id {
			return nil, ErrHeadRetained
		}
	}

	full := len(k.heads) == cap(k.heads)
	if full {
		canEvict := mayEvict && len(k.heads) != 0 && k.heads[0].createdAt < createdAt
		if !canEvict {
			return nil, ErrorNoSlots
		}
	}

	if register != nil {
		if err := register(); err != nil {
			return nil, err
		}
	}

	next := sortableHead[THead]{head: head, createdAt: createdAt}
	if !full {
		heap.Push(&k.heads, next)

		return nil, nil
	}

	evicted := k.heads[0].head
	k.heads[0] = next
	heap.Fix(&k.heads, 0)

	return evicted, nil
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

// HasSlot returns the tru if there is a slot in the [Keeper].
func (k *Keeper[T, THead]) HasSlot() bool {
	k.lock.RLock()
	result := cap(k.heads) > len(k.heads)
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

func (k *Keeper[T, THead]) setHeads(heads headSortedSlice[THead]) {
	k.heads = heads
	heap.Init(&k.heads)
}
