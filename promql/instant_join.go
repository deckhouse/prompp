package promql

import (
	"context"
	"hash/maphash"
	"math/bits"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
)

// The ordinary map pool ends at 16k rows. Beyond that size a join such
// as on(namespace,pod) over namespace,node,pod was copying both selected
// spans for every build row into long-lived map keys. The input vector is
// immutable for this operation, so it can own the keys. Each occupied slot
// contains a fingerprint, one "already matched" bit and a 1-based row ID.
// Fingerprints only reject candidates: equality always compares exact
// encoded names AND values, including disjoint spans and absent labels.
type instantJoinIndex struct {
	build      Vector
	names      []string
	on         bool
	slots      []uint64
	seed       maphash.Seed
	key, check []byte
	repeated   bool
}

const (
	joinFingerprint uint64 = 0xffffffff00000000
	joinSeen        uint64 = 1 << 31
	joinRow                = joinSeen - 1
)

func compactJoinSize(n int) bool {
	// Keep the existing small pooled maps. Bound arithmetic on 32-bit
	// platforms as well as the row ID: unsupported sizes use the map path.
	return n > 16384 && n < 1<<29
}

func newInstantJoinIndex(build Vector, names []string, on bool) instantJoinIndex {
	// At most 80% occupied, even for a completely distinct build side.
	// Linear probing therefore always terminates at a match or an empty slot.
	n := len(build)
	nslots := 1 << bits.Len(uint(n+(n+3)/4-1))
	return instantJoinIndex{build: build, names: names, on: on, slots: make([]uint64, nslots), seed: maphash.MakeSeed()}
}

// add is zero for read-only probes and i+1 when indexing build[i].
// mark is needed only to tell VectorBinop if it must check group uniqueness.
func (d *instantJoinIndex) find(metric labels.Labels, add int, mark bool) int {
	var view string
	view, d.key = instantProjection(metric, d.key, d.names, d.on)
	var hash uint64
	if len(d.key) != 0 {
		hash = maphash.Bytes(d.seed, d.key)
	} else {
		hash = maphash.String(d.seed, view)
	}
	return d.findKey(view, hash, add, mark)
}

func (d *instantJoinIndex) findKey(view string, hash uint64, add int, mark bool) int {
	mask := len(d.slots) - 1
	tag := hash & joinFingerprint
	for i := int(hash) & mask; ; i = (i + 1) & mask {
		slot := d.slots[i]
		if slot == 0 {
			if add != 0 {
				d.slots[i] = tag | uint64(add)
			}
			return -1
		}
		if slot&joinFingerprint != tag {
			continue
		}
		row := int(slot&joinRow) - 1
		if !d.equal(view, d.build[row].Metric) {
			continue
		}
		if mark {
			if slot&joinSeen != 0 {
				d.repeated = true
			}
			d.slots[i] = slot | joinSeen
		}
		return row
	}
}

func (d *instantJoinIndex) equal(view string, metric labels.Labels) bool {
	var other string
	// Keep two independent buffers. Re-projecting a candidate into d.key
	// would overwrite the probe before comparison and could turn a hash
	// collision into a false match, including on later probes of this chain.
	other, d.check = instantProjection(metric, d.check, d.names, d.on)
	// A contiguous label set on one side can match split spans on the
	// other. Compare temporary bytes in place, never retain either scratch.
	if len(d.key) == 0 {
		if len(d.check) == 0 {
			return view == other
		}
		return view == string(d.check)
	}
	if len(d.check) == 0 {
		return string(d.key) == other
	}
	return string(d.key) == string(d.check)
}

func compactJoinRows(m *parser.VectorMatching, names []string, probe, build Vector) ([]EvalSeriesHelper, bool, bool) {
	index := newInstantJoinIndex(build, names, m.On)
	for i := range build {
		if index.find(build[i].Metric, i+1, false) >= 0 {
			// Even an unreferenced duplicate on the one side is an error.
			// Let the ordinary engine report it *after* its sample checks.
			return nil, false, false
		}
	}
	many := m.Card != parser.CardOneToOne
	rows := instantRows.Take(len(probe))
	for i := range probe {
		rows[i].sigOrdinal = index.find(probe[i].Metric, 0, many)
	}
	return rows, many && !index.repeated, true
}

func (ev *evaluator) compactSetOp(ctx context.Context, op parser.ItemType, m *parser.VectorMatching, names []string, build, probe, out Vector) Vector {
	index := newInstantJoinIndex(build, names, m.On)
	for i := range build {
		if i&255 == 0 {
			if err := contextDone(ctx, "expression evaluation"); err != nil {
				ev.error(err)
			}
		}
		index.find(build[i].Metric, i+1, false)
	}
	// OR appends beyond build's unchanged prefix. AND and UNLESS compact
	// the other operand. No append ever invalidates a row serving as a key.
	for i := range probe {
		if i&255 == 0 {
			if err := contextDone(ctx, "expression evaluation"); err != nil {
				ev.error(err)
			}
		}
		if found := index.find(probe[i].Metric, 0, false) >= 0; found == (op == parser.LAND) {
			out = append(out, probe[i])
		}
	}
	return out
}
