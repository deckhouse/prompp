// Package instantbuf lends zeroed, capacity-bounded buffers to single-owner
// instant operators. It stores no series, labels, samples or native resources.
package instantbuf

import "sync/atomic"

const (
	width   = 512
	largest = 16384
)

// Pool caps idle storage by total rows, independent of concurrent queries,
// GOMAXPROCS and GC frequency. Power-of-two rounding nearly doubled some
// 5k-vector allocations. These narrower classes add at most 511 unused rows.
type Pool[T any] struct {
	bins  [largest / width]chan []T
	limit int64
	idle  atomic.Int64
}

func New[T any](maxIdleRows int) *Pool[T] {
	p := &Pool[T]{limit: int64(maxIdleRows)}
	for i := range p.bins {
		p.bins[i] = make(chan []T, min(32, maxIdleRows/((i+1)*width)))
	}
	return p
}

// Take returns n clean slots. Tiny and oversized slices bypass the pool.
func (p *Pool[T]) Take(n int) []T {
	if n < width || n > largest {
		return make([]T, n)
	}
	idx := (n - 1) / width
	select {
	case rows := <-p.bins[idx]:
		p.idle.Add(-int64(cap(rows)))
		return rows[:n]
	default:
		return make([]T, n, (idx+1)*width)
	}
}

// Put accepts ONLY an exclusively owned, no-longer-reachable backing array
// beginning at row zero. Clear its full capacity before publication: shorter
// consumers must never inherit pointers or values beyond their own prefix.
// Neither a full pool nor an unusually large query blocks the caller.
func (p *Pool[T]) Put(rows []T) {
	n := cap(rows)
	if n < width || n > largest || n%width != 0 {
		return
	}
	if p.idle.Add(int64(n)) > p.limit {
		p.idle.Add(-int64(n))
		return
	}
	clear(rows[:n])
	select {
	case p.bins[n/width-1] <- rows[:n]:
	default:
		p.idle.Add(-int64(n))
	}
}
