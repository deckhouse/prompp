package container

import (
	"context"
	"fmt"
	"sync/atomic"
	"unsafe"

	"github.com/prometheus/prometheus/pp/go/util/locker"
)

// DefaultBackPressure is a coefficient that allows enough concurrent tasks
// to pass through so that goroutines don’t stay idle.
const DefaultBackPressure int64 = 2

// Head the minimum required Head implementation for a container.
type Head[T any] interface {
	// Concurrency return current head workers concurrency.
	Concurrency() int64

	// for use as a pointer
	*T
}

// Weighted controls concurrent access to the active [Head].
type Weighted[T any, THead Head[T]] struct {
	wlocker      *locker.Weighted
	head         *T
	backPressure int64
}

// NewWeighted init new [Weighted].
func NewWeighted[T any, THead Head[T]](head THead, backPressure int64) *Weighted[T, THead] {
	if backPressure == 0 {
		backPressure = DefaultBackPressure
	}

	return &Weighted[T, THead]{
		wlocker:      locker.NewWeighted(backPressure * head.Concurrency()),
		head:         head,
		backPressure: backPressure,
	}
}

// Close drains admitted work and closes the semaphore to new operations.
func (c *Weighted[T, THead]) Close() error {
	return c.wlocker.Close()
}

// Get the active head [Head] without lock and return.
func (c *Weighted[T, THead]) Get() THead {
	return (*T)(atomic.LoadPointer(
		(*unsafe.Pointer)(unsafe.Pointer(&c.head))), // #nosec G103 // it's meant to be that way
	)
}

// ReplaceWith drains admitted work, then runs the optional in-memory commit and
// installs newHead under the priority lock. If acquisition fails, neither happens.
func (c *Weighted[T, THead]) ReplaceWith(
	ctx context.Context,
	newHead THead,
	commit func(),
) error {
	unlock, err := c.wlocker.LockWithPriority(ctx)
	if err != nil {
		return fmt.Errorf("lock weighted head for replacement: %w", err)
	}
	defer unlock()

	if commit != nil {
		commit()
	}

	c.replaceHead(newHead)

	return nil
}

// With calls fn(h Head) under the non-exlusive lock.
func (c *Weighted[T, THead]) With(ctx context.Context, fn func(h THead) error) error {
	runlock, err := c.wlocker.RLock(ctx)
	if err != nil {
		return fmt.Errorf("weighted rlock: %w", err)
	}
	defer runlock()

	return fn(c.head)
}

// replaceHead stores newHead and updates admission while the priority lock is held.
func (c *Weighted[T, THead]) replaceHead(newHead THead) {
	atomic.StorePointer(
		(*unsafe.Pointer)(unsafe.Pointer(&c.head)), // #nosec G103 // it's meant to be that way
		unsafe.Pointer(newHead),                    // #nosec G103 // it's meant to be that way
	)
	c.wlocker.Resize(c.backPressure * newHead.Concurrency())
}
