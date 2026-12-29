package services

import (
	"context"
	"errors"
	"fmt"
)

// probeAndReturnRetiredHeads counts the predecessor heads added to the persistence backlog by both rotations.
const probeAndReturnRetiredHeads = 2

// ErrRotationBudget means the rotation budget or capacity is missing, invalid, or insufficient.
var ErrRotationBudget = errors.New("automatic head rotation resource budget")

//
// RotationBudget
//

// RotationBudget is a logical resource envelope, not an operating-system reservation.
// A probe needs room for both increments; a return samples capacity again for its own increment.
// Each increment must be supplied from measurements rather than assumed to be zero.
type RotationBudget struct {
	Probe  RotationResources
	Return RotationResources
	// MaxRSSBytes caps projected process RSS, including any overlapping increments.
	MaxRSSBytes uint64
	// MaxBacklog caps projected heads awaiting persistence. Zero is valid but admits no rotations.
	MaxBacklog int
}

// CheckProbe rejects a probe unless the probe and return both fit in the live resources and backlog limit.
func (b *RotationBudget) CheckProbe(capacity *RotationCapacity) error {
	if err := b.validateInputs(capacity); err != nil {
		return err
	}

	if !b.Probe.isPositive() {
		return fmt.Errorf("%w: invalid probe increment", ErrRotationBudget)
	}

	return b.checkCapacity(capacity, b.Probe, probeAndReturnRetiredHeads)
}

// CheckReturn rejects a return unless it fits in the live resources and backlog, which already reflect the probe.
func (b *RotationBudget) CheckReturn(capacity *RotationCapacity) error {
	if err := b.validateInputs(capacity); err != nil {
		return err
	}

	return b.checkCapacity(capacity, RotationResources{}, 1)
}

// checkCapacity compares projected demand against live headroom and the configured RSS and backlog limits.
func (b *RotationBudget) checkCapacity(capacity *RotationCapacity, probe RotationResources, retiredHeads int) error {
	if capacity.Backlog < 0 || capacity.Backlog > b.MaxBacklog-retiredHeads {
		return fmt.Errorf("%w: projected persistence backlog outside limit", ErrRotationBudget)
	}

	if capacity.RSSBytes > b.MaxRSSBytes ||
		!rotationIncrementsFit(b.MaxRSSBytes-capacity.RSSBytes, probe.MemoryBytes, b.Return.MemoryBytes) {
		return fmt.Errorf("%w: projected rss exceeds limit", ErrRotationBudget)
	}

	if !rotationIncrementsFit(capacity.MemoryAvailableBytes, probe.MemoryBytes, b.Return.MemoryBytes) {
		return fmt.Errorf("%w: insufficient available memory", ErrRotationBudget)
	}

	if capacity.OpenFDs > capacity.MaxFDs ||
		!rotationIncrementsFit(capacity.MaxFDs-capacity.OpenFDs, probe.FDs, b.Return.FDs) {
		return fmt.Errorf("%w: insufficient available file descriptors", ErrRotationBudget)
	}

	if !rotationIncrementsFit(capacity.WALAvailableBytes, probe.WALBytes, b.Return.WALBytes) {
		return fmt.Errorf("%w: insufficient available wal bytes", ErrRotationBudget)
	}

	return nil
}

// validateInputs rejects missing capacity and invalid limits or return estimates before projecting demand.
func (b *RotationBudget) validateInputs(capacity *RotationCapacity) error {
	if b == nil {
		return fmt.Errorf("%w: missing envelope", ErrRotationBudget)
	}

	if b.MaxRSSBytes == 0 || b.MaxBacklog < 0 {
		return fmt.Errorf("%w: invalid rss or backlog limit", ErrRotationBudget)
	}

	if capacity == nil {
		return fmt.Errorf("%w: missing live capacity", ErrRotationBudget)
	}

	if !b.Return.isPositive() {
		return fmt.Errorf("%w: invalid return increment", ErrRotationBudget)
	}

	return nil
}

//
// RotationResources
//

// RotationResources is the positive incremental peak demand of a single rotation.
type RotationResources struct {
	MemoryBytes uint64
	FDs         uint64
	WALBytes    uint64
}

// isPositive reports whether the estimate includes a nonzero increment for every resource.
func (r RotationResources) isPositive() bool {
	return r.MemoryBytes > 0 && r.FDs > 0 && r.WALBytes > 0
}

//
// RotationCapacity
//

// RotationCapacityReader samples resource capacity on demand and returns an error instead of a partial snapshot.
type RotationCapacityReader func(context.Context) (RotationCapacity, error)

// RotationCapacity is a live snapshot of resource usage and available capacity.
type RotationCapacity struct {
	RSSBytes             uint64
	MemoryAvailableBytes uint64
	OpenFDs              uint64
	MaxFDs               uint64
	WALAvailableBytes    uint64
	Backlog              int
}

// rotationIncrementsFit compares the combined demand against available capacity without overflowing a sum.
func rotationIncrementsFit(available, probe, reserve uint64) bool {
	return reserve <= available && probe <= available-reserve
}
