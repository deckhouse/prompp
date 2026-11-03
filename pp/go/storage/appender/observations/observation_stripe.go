package observations

import (
	"sync"
	"time"

	"golang.org/x/sys/cpu"
)

// observationStripe owns lifecycle counters and integrals for a bounded subset of calls.
// Trailing padding prevents adjacent stripes from sharing a cache line even without aligned allocation.
type observationStripe struct {
	owner    *Observations
	mu       sync.Mutex
	lastTime time.Time
	load     LoadSnapshot
	_        cpu.CacheLinePad
}

// integrate accumulates outstanding concurrency up to now while the stripe mutex is held.
func (s *observationStripe) integrate(now time.Time) {
	elapsed := now.Sub(s.lastTime).Seconds()
	s.load.WaitingSeconds += elapsed * float64(s.load.Waiting)
	s.load.InflightSeconds += elapsed * float64(s.load.Inflight)
	s.lastTime = now
}
