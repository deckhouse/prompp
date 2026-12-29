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

// PrepareAdmission holds keeper capacity until the rotator commits or cancels admission.
func (p *Proxy) PrepareAdmission(head *Head, createdAt time.Duration) (func() *Head, func(), error) {
	return p.keeper.PrepareAdmission(head, createdAt)
}

// PrepareReservedAdmission holds one reserved keeper slot without eviction.
func (p *Proxy) PrepareReservedAdmission(
	reservation *keeper.SlotReservation,
	head *Head,
	createdAt time.Duration,
) (func() *Head, func(), error) {
	return p.keeper.PrepareReservedAdmission(reservation, head, createdAt)
}

// Close closes [ActiveHeadContainer] and [Keeper] for the inability work with [Head].
// The rotation owner must have exited before Close is called.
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

// ReplaceWith commits and swaps the active head under the append priority lock.
func (p *Proxy) ReplaceWith(ctx context.Context, newHead *Head, commit func()) error {
	return p.activeHeadContainer.ReplaceWith(ctx, newHead, commit)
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
