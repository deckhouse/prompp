package cppbridge

import (
	"os"
	"runtime"
	"strconv"
	"sync"
)

// Small bodies, stale reports, remote write and OpenMetrics do not
// occupy a slot. The threshold is measured after decompression.
const scheduledParseThreshold = 64 << 10

// A regular cgo call lets Go schedule other work during a long native
// parse. Each concurrent call can require another OS thread. During a
// burst we can continue on the original inline path without waiting for
// a free cgo slot or retaining another response in a parser queue.
type parseGate struct {
	slots chan struct{}
	wait  bool
}

// Read GOMAXPROCS after the server has applied its startup CPU quota.
// Occupancy changes on every parse. The slot budget is fixed for the
// lifetime of the process, so an outstanding permit always has one owner.
var scrapeParseGate = sync.OnceValue(func() *parseGate {
	return newParseGate(os.Getenv("PROMPP_SCRAPE_PARSE_WORKERS"), runtime.GOMAXPROCS(0))
})

func newParseGate(raw string, procs int) *parseGate {
	if raw == "" || raw == "auto" {
		// Allow one extra native call per four Go processors (round up).
		// This is a soft budget for scheduled calls, not a limit on the
		// number of target requests, live buffers or total native work.
		n := min(64, 1+(procs-1)/4)
		return &parseGate{slots: make(chan struct{}, n)}
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 || n > 64 {
		return nil
	}
	// A numeric override requests a strict limit. Waiting holds a
	// response and, if enabled, a manager scrape permit.
	return &parseGate{slots: make(chan struct{}, n), wait: true}
}

func (g *parseGate) acquire() bool {
	if g == nil {
		return false
	}
	if g.wait {
		g.slots <- struct{}{}
		return true
	}
	select {
	case g.slots <- struct{}{}:
		return true
	default:
		return false
	}
}

func (g *parseGate) release() {
	<-g.slots
}
