package scrape

import (
	"sync"

	"github.com/prometheus/prometheus/util/pool"
)

// Share both pools across jobs and reloads. Buffer selection depends on
// the previous decompressed response for this target. It must not depend
// on a global scrape cap, which also changes when requests can start.
type scrapeBuffers struct {
	regular *pool.Pool
	sized   scrapeBodyPool
}

func newScrapeBuffers(maxSize int) *scrapeBuffers {
	return &scrapeBuffers{
		regular: pool.New(1e3, maxSize, 3, func(sz int) any { return make([]byte, 0, sz) }),
	}
}

// The historical pool rounds the decompressed size up by a factor of
// three. A 2.9 MiB response takes a 6.26 MiB slot, and sync.Pool drops
// idle slots during consecutive GCs triggered by expensive rule groups.
// Keep a bounded free list for recurring responses in this size range.
// Neither a target nor a rule can reserve per-target buffers.
// The limit covers spare bytes, not in-flight bodies.
const (
	bodyQuantum = 128 << 10
	bodyMin     = 256 << 10
	bodyMax     = 8 << 20
	bodyBudget  = 24 << 20
)

type scrapeBodyPool struct {
	mu           sync.Mutex
	spare        [bodyBudget / bodyMin][]byte
	count, bytes int
}

// io.Copy and gzip may need additional room even when the last byte
// fits. Leave bounded slack for small changes between consecutive reads.
// Keep huge, tiny and unknown first responses on the existing path.
func scrapeBodyCapacity(previous int) int {
	if previous < bodyMin || previous > bodyMax {
		return 0
	}
	want := (previous + max(32<<10, previous/32) + bodyQuantum - 1) &^ (bodyQuantum - 1)
	if want > bodyMax {
		return 0
	}
	return want
}

func (p *scrapeBodyPool) take(size int) []byte {
	p.mu.Lock()
	// A bounded scan avoids a per-size chain and works with mixed jobs.
	for i := p.count - 1; i >= 0; i-- {
		b := p.spare[i]
		if cap(b) != size {
			continue
		}
		p.remove(i)
		p.mu.Unlock()
		return b[:0]
	}
	// A full list of sizes that a previous deployment needed would
	// otherwise reject every buffer of the new size forever. On a miss,
	// retire at most one old allocation. Repeated demand makes room even
	// if the new response is much larger. Allocate outside the lock.
	if p.count > 0 && p.bytes+size > bodyBudget {
		p.remove(0)
	}
	p.mu.Unlock()
	return make([]byte, 0, size)
}

// The caller holds mu. Keep the oldest returned buffer at index zero.
// Clear the duplicate reference because the GC scans the full array.
func (p *scrapeBodyPool) remove(i int) {
	p.bytes -= cap(p.spare[i])
	p.count--
	copy(p.spare[i:p.count], p.spare[i+1:p.count+1])
	p.spare[p.count] = nil
}

func (p *scrapeBodyPool) give(b []byte) {
	n := cap(b)
	if n < bodyMin || n > bodyMax || n%bodyQuantum != 0 {
		return
	}
	p.mu.Lock()
	if p.bytes+n <= bodyBudget && p.count < len(p.spare) {
		p.spare[p.count] = b[:0]
		p.count++
		p.bytes += n
	}
	p.mu.Unlock()
}
