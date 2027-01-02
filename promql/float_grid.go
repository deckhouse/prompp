package promql

import (
	"math"

	"github.com/prometheus/prometheus/model/value"
)

type scanFloatPoint = struct {
	T int64
	F float64
}

type scanFloatReader interface{ PromPPReadFloats([]scanFloatPoint) int }

// A 1h dashboard at 30s used to cross the bridge once for every point
// and call Seek at every step. In a fresh native float-only cursor, read
// sequentially. Keep the last raw point even when stale: it must mask
// older values until a new sample appears. The first exact match wins.
func (ev *evaluator) scanGrid(r scanFloatReader, buf []scanFloatPoint, offset, lookback int64, n int, prev *Series) []FPoint {
	var points []FPoint
	var last scanFloatPoint
	have := false
	// A short read is terminal. A full read leaves the cursor on the last
	// returned point and the next call starts with its successor. A reader
	// that yields partial blocks mid-stream would silently truncate a grid.
	size := r.PromPPReadFloats(buf)
	pos := 0
	for step := 0; step < n; step++ {
		ts := ev.startTimestamp + int64(step)*ev.interval
		ref := ts - offset
		for !have || last.T < ref {
			if pos == size {
				if size < len(buf) {
					break
				}
				size = r.PromPPReadFloats(buf)
				pos = 0
				if size == 0 {
					break
				}
			}
			if buf[pos].T > ref {
				break
			}
			last = buf[pos]
			pos++
			have = true
		}
		if !have || last.T == math.MinInt64 || last.T <= ref-lookback || value.IsStaleNaN(last.F) {
			continue
		}
		ev.currentSamples++
		ev.samplesStats.IncrementSamplesAtStep(step, 1)
		if ev.currentSamples > ev.maxSamples {
			ev.error(ErrTooManySamples(env))
		}
		if points == nil {
			points = reuseOrGetFPointSlices(prev, n)
		}
		points = append(points, FPoint{T: ts, F: last.F})
	}
	return points
}
