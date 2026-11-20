package storage

import (
	"context"
	"errors"
	"time"

	"github.com/prometheus/prometheus/pp/go/storage/head/container"
	"github.com/prometheus/prometheus/pp/go/storage/head/keeper"
)

//
// Proxy
//

// Proxy it proxies requests to the active [Head] and the keeper of old [Head]s.
type Proxy struct {
	activeHeadContainer *container.Weighted[Head, *Head]
	keeper              *keeper.Keeper[Head, *Head]
	onClose             func(h *Head) error
}

// NewProxy init new [Proxy].
func NewProxy(
	activeHeadContainer *container.Weighted[Head, *Head],
	hKeeper *keeper.Keeper[Head, *Head],
	onClose func(h *Head) error,
) *Proxy {
	return &Proxy{
		activeHeadContainer: activeHeadContainer,
		keeper:              hKeeper,
		onClose:             onClose,
	}
}

// Add the [Head] to the [Keeper] if there is a free slot.
func (p *Proxy) Add(head *Head, createdAt time.Duration) error {
	return p.keeper.Add(head, createdAt)
}

// Admit delegates keeper admission without taking ownership of any evicted head.
func (p *Proxy) Admit(
	head *Head, createdAt time.Duration, mayEvict bool, register func() error,
) (*Head, error) {
	return p.keeper.Admit(head, createdAt, mayEvict, register)
}

// AdmitReserved retains head using one reserved keeper slot without eviction.
func (p *Proxy) AdmitReserved(
	reservation *keeper.SlotReservation,
	head *Head,
	createdAt time.Duration,
	register func() error,
) error {
	return p.keeper.AdmitReserved(
		reservation,
		head,
		createdAt,
		register,
	)
}

// Close closes [ActiveHeadContainer] and [Keeper] for the inability work with [Head].
func (p *Proxy) Close() error {
	ahErr := p.activeHeadContainer.Close()

	h := p.activeHeadContainer.Get()
	onCloseErr := p.onClose(h)
	headCloseErr := h.Close()

	keeperErr := p.keeper.Close()

	return errors.Join(ahErr, onCloseErr, headCloseErr, keeperErr)
}

// Get the active [Head].
func (p *Proxy) Get() *Head {
	return p.activeHeadContainer.Get()
}

// HasSlot returns the tru if there is a slot in the [Keeper].
func (p *Proxy) HasSlot() bool {
	return p.keeper.HasSlot()
}

// Heads returns a slice of the [Head]s stored in the [Keeper].
func (p *Proxy) Heads() []*Head {
	return p.keeper.Heads()
}

// ReleaseRotation returns any unused keeper slots for reservation.
func (p *Proxy) ReleaseRotation(reservation *keeper.SlotReservation) {
	p.keeper.ReleaseRotation(reservation)
}

// Remove removes [Head]s from the [Keeper].
func (p *Proxy) Remove(headsForRemove []*Head) {
	p.keeper.Remove(headsForRemove)
}

// ReplaceWith runs publish under the active container's priority lock.
func (p *Proxy) ReplaceWith(ctx context.Context, newHead *Head, publish func(*Head, func()) error) error {
	return p.activeHeadContainer.ReplaceWith(ctx, newHead, publish)
}

// ReserveLateReturn claims one keeper slot for the head retired by a late return.
func (p *Proxy) ReserveLateReturn() (*keeper.SlotReservation, error) {
	return p.keeper.ReserveLateReturn()
}

// ReserveRotation claims room for the heads retired by a probe and its return.
func (p *Proxy) ReserveRotation() (*keeper.SlotReservation, error) {
	return p.keeper.ReserveRotation()
}

// With calls fn(h Head) on active [Head].
func (p *Proxy) With(ctx context.Context, fn func(h *Head) error) error {
	return p.activeHeadContainer.With(ctx, fn)
}
