package promql

import (
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

// readInstantFloatWindow is called only for fresh ordered float iterators.
// Large instant rate/increase inputs spend a native call per point in Next.
// The iterator's batch method amortizes that cost even after a rule fanout
// has sorted the series and the planner cannot borrow a range label layout.
// Reuse one block for the whole selector. Never keep values between rows.
func (ev *evaluator) readInstantFloatWindow(it chunkenc.Iterator, mint, maxt int64, points []FPoint, block *[]scanFloatPoint) []FPoint {
	reader, ok := it.(scanFloatReader)
	if !ok {
		return ev.instantFloatWindow(it, mint, maxt, points)
	}
	if *block == nil {
		*block = make([]scanFloatPoint, 64)
	}
	dst := *block
read:
	for {
		n := reader.PromPPReadFloats(dst)
		for _, p := range dst[:n] {
			if p.T > maxt {
				break read
			}
			if p.T > mint && !value.IsStaleNaN(p.F) {
				// The single-step path charges points as they arrive. Preserve
				// maxSamples precedence even when a later read failed.
				ev.currentSamples++
				if ev.currentSamples > ev.maxSamples {
					ev.error(ErrTooManySamples(env))
				}
				if points == nil {
					points = getFPointSlice(16)
				}
				points = append(points, FPoint(p))
			}
			// Stop at the first exact match, including a stale marker.
			// Prefetched duplicates or errors past this point are irrelevant.
			if p.T == maxt {
				break read
			}
		}
		if n < len(dst) {
			if err := it.Err(); err != nil {
				ev.error(err)
			}
			break
		}
	}
	ev.samplesStats.UpdatePeak(ev.currentSamples)
	return points
}
