package promql

import (
	"math/bits"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/cespare/xxhash/v2"

	"github.com/prometheus/prometheus/model/labels"
)

const (
	// Small inputs rarely amortize a full identity check. The upper bounds
	// keep one hot plan below 1.6 MiB of payload on amd64 (excluding allocator
	// rounding), and each Engine holds at most 16 published plans.
	minGroupingRows      = 1 << 10
	maxGroupingRows      = 1 << 14
	maxGroupingBytes     = 512 << 10
	maxGroupingNames     = 32
	maxGroupingNameBytes = 256
)

// An instantGrouping describes an ordered partition. A group is numbered
// at its first occurrence. That makes group IDs independent of the operator,
// timestamps, values and DropName flags, all of which belong to this query.
type instantGrouping struct {
	by     []string
	input  []labels.Labels
	group  []uint16
	output []labels.Labels
}

// Keep a fixed number of plans per Engine. There is no global lock on
// the query path. A collision can evict a useful plan, but cannot select
// a wrong one. Readers retain an immutable snapshot across replacement.
type instantGroupings [16]groupingSlot

type groupingSlot struct {
	candidate atomic.Uint64
	current   atomic.Pointer[instantGrouping]
}

// lookup returns a validated plan, a private plan and its publication slot,
// or two nils for ordinary grouping. With packed labels the input and BY
// projections each occupy at most 512 KiB plus 16K string headers. A plan
// also has one uint16 per input and up to 32 short names. No storage batch,
// query string, series, iterator or sample is retained.
func (c *instantGroupings) lookup(input Matrix, by []string) (plan *instantGrouping, publish *groupingSlot) {
	n := len(input)
	if !packedPlanLabels || c == nil || n < minGroupingRows || n > maxGroupingRows || len(by) == 0 || len(by) > maxGroupingNames {
		return nil, nil
	}
	// Endpoint and grouping hashes only choose a candidate. Validate every
	// row, including its boundaries, before reduction overwrites the input.
	key := input[0].Metric.Hash() ^ input[n-1].Metric.Hash() ^ uint64(n) // #nosec G115 -- n is bounded above.
	for _, name := range by {
		if len(name) > maxGroupingNameBytes {
			return nil, nil
		}
		key = bits.RotateLeft64(key, 7) ^ xxhash.Sum64String(name)
	}
	slot := &c[key%uint64(len(c))]
	if p := slot.current.Load(); p != nil && slices.Equal(by, p.by) && p.matches(input) {
		return p, nil
	}

	// Avoid copying every label on one-off queries or changing series sets.
	// A repeated order fingerprint is an admission hint. A collision still
	// builds a new plan from the current rows, never from a previous query.
	for i := range input {
		key = bits.RotateLeft64(key, 7) ^ input[i].Metric.Hash()
	}
	if slot.candidate.Swap(key) != key {
		return nil, nil
	}

	// With packed labels an exclusion list containing no names gives an
	// immutable span of the entire encoding, including its length prefixes.
	// Measure that span in constant time before allocating any copies.
	remaining := maxGroupingBytes
	for i := range input {
		raw, _ := instantProjection(input[i].Metric, nil, nil, false)
		remaining -= len(raw)
		if remaining < 0 {
			return nil, nil
		}
	}
	// No BY projection adds labels. At most one output is derived from each
	// input, so the input byte limit bounds the output label data as well.
	p := &instantGrouping{by: slices.Clone(by), input: make([]labels.Labels, n), group: make([]uint16, n)}
	for i := range p.by {
		p.by[i] = strings.Clone(by[i])
	}
	for i := range input {
		p.input[i] = input[i].Metric.Copy()
	}
	return p, slot
}

func (s *groupingSlot) store(p *instantGrouping, output Matrix) {
	// A projection may alias an entire source label batch. Copy exactly the
	// output labels and publish only after every group ID is final.
	p.output = make([]labels.Labels, len(output))
	for i := range output {
		p.output[i] = output[i].Metric.Copy()
	}
	s.current.Store(p)
}

func (p *instantGrouping) matches(input Matrix) bool {
	if len(input) != len(p.input) {
		return false
	}
	for i := range input {
		if !labels.Equal(p.input[i], input[i].Metric) {
			return false
		}
	}
	return true
}
