package promql

import "github.com/prometheus/prometheus/util/instantbuf"

// Large instant trees repeatedly build temporary signature maps, duplicate
// sets and vectors. Keep only a few cleared allocation buffers. All matching
// still uses the exact projected bytes, including label names. No shard or
// head IDs, signatures or values survive an operator boundary here.
type instantMapPool[K comparable, V any] struct {
	medium chan map[K]V
	large  chan map[K]V
}

func newInstantMapPool[K comparable, V any]() instantMapPool[K, V] {
	return instantMapPool[K, V]{medium: make(chan map[K]V, 4), large: make(chan map[K]V, 6)}
}

// Classify by the upper bound on inserted keys. A compact grouped result
// must not cause a large table to enter a small-table pool. Requests above
// 16k rows use the regular allocator and are left to the garbage collector.
func (p *instantMapPool[K, V]) bin(maxKeys int) chan map[K]V {
	switch {
	case maxKeys < 256 || maxKeys > 16384:
		return nil
	case maxKeys <= 2048:
		return p.medium
	default:
		return p.large
	}
}

func (p *instantMapPool[K, V]) take(maxKeys, hint int) map[K]V {
	select {
	case m := <-p.bin(maxKeys):
		return m
	default:
		return make(map[K]V, hint)
	}
}

func (p *instantMapPool[K, V]) put(maxKeys int, m map[K]V) {
	bin := p.bin(maxKeys)
	if bin == nil || len(m) > maxKeys || len(bin) == cap(bin) {
		return
	}
	// In particular, drop all strings borrowing source label batches.
	// The map may contain references to separate immutable strings used
	// by outputs. Their bytes are never mutated or reused.
	clear(m)
	select {
	case bin <- m:
	default:
	}
}

var (
	instantKeys       = newInstantMapPool[string, int]()
	instantDuplicates = newInstantMapPool[uint64, struct{}]()
	instantRows       = instantbuf.New[EvalSeriesHelper](1 << 16)
	instantVectors    = instantbuf.New[Sample](1 << 17)
	instantSums       = instantbuf.New[instantFloatSum](1 << 15)
)

// Instant operands own whole arrays. An operator may return a prefix of
// either operand (including a zero-length prefix), compact into an independent
// slice, or grow past the original capacity. Only the detached arrays can be
// recycled. Never clear histogram objects or underlying immutable label bytes.
func recycleOperand(in, out Vector) {
	if cap(in) == 0 || (cap(out) != 0 && &in[:1][0] == &out[:1][0]) {
		return
	}
	instantVectors.Put(in)
}
