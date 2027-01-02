package promql

import (
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

func isPromPPFloatIterator(it chunkenc.Iterator) bool {
	f, ok := it.(interface{ PromPPFloatOnly() bool })
	return ok && f.PromPPFloatOnly()
}

// instantFloatWindow handles one (mint, maxt] window from a fresh float-only
// iterator. There is no next step to reuse the ring buffer. The caller still
// owns the iterator and scratch slice and handles rate evaluation and warnings.
func (ev *evaluator) instantFloatWindow(it chunkenc.Iterator, mint, maxt int64, floats []FPoint) []FPoint {
	// Read from the lower boundary, excluding mint and including maxt.
	// Seeking directly to maxt here would discard the counter history
	// needed for reset detection and extrapolation. Keep the same sample
	// limit and stale-marker checks as matrixIterSlice.
	kind := it.Next()
	if kind != chunkenc.ValNone && it.AtT() < mint {
		kind = it.Seek(mint)
	}
	for ; kind != chunkenc.ValNone; kind = it.Next() {
		t, f := it.At()
		if t > maxt {
			break
		}
		if t > mint && !value.IsStaleNaN(f) {
			ev.currentSamples++
			if ev.currentSamples > ev.maxSamples {
				ev.error(ErrTooManySamples(env))
			}
			if floats == nil {
				floats = getFPointSlice(16)
			}
			floats = append(floats, FPoint{T: t, F: f})
		}
		if t == maxt {
			break
		}
	}
	if kind == chunkenc.ValNone && it.Err() != nil {
		ev.error(it.Err())
	}
	ev.samplesStats.UpdatePeak(ev.currentSamples)
	return floats
}
