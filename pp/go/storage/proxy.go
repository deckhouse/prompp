package storage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/prometheus/prometheus/pp/go/storage/head/container"
	"github.com/prometheus/prometheus/pp/go/storage/head/keeper"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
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

// PublishRotation validates and commits a prepared replacement under priority admission and
// the caller's config guard. A true result means the new head was stored even if eviction cleanup failed.
func (p *Proxy) PublishRotation(ctx context.Context, request services.RotationPublication[*Head]) (bool, error) {
	var evicted *Head
	var published bool

	err := p.activeHeadContainer.ReplaceWith(ctx, request.NewHead, func(current *Head, replace func()) error {
		if err := ctx.Err(); err != nil {
			return err
		}

		if current != request.OldHead {
			return services.ErrStaleRotation
		}

		return request.Guard(func() error {
			if err := ctx.Err(); err != nil {
				return err
			}

			retired, err := p.keeper.Admit(
				current,
				request.CreatedAt,
				request.MayEvict,
				func() error {
					if err := ctx.Err(); err != nil {
						return err
					}

					return request.Register()
				},
			)
			if err != nil {
				return err
			}
			evicted = retired

			replace()
			published = true

			if request.OnPublish != nil {
				request.OnPublish()
			}

			return nil
		})
	})

	if evicted != nil {
		if closeErr := evicted.Close(); closeErr != nil {
			return published, errors.Join(err, fmt.Errorf("close evicted head %s: %w", evicted.ID(), closeErr))
		}
	}

	return published, err
}

// Remove removes [Head]s from the [Keeper].
func (p *Proxy) Remove(headsForRemove []*Head) {
	p.keeper.Remove(headsForRemove)
}

// With calls fn(h Head) on active [Head].
func (p *Proxy) With(ctx context.Context, fn func(h *Head) error) error {
	return p.activeHeadContainer.With(ctx, fn)
}
