package promql

import (
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/util/stats"
)

// QueryObservation is a value token owned by a [QueryObserver], opaque to the engine.
// Started uses the observer's monotonic clock. Type and Stripe identify its fixed counters.
type QueryObservation struct {
	Started int64
	Type    uint8
	Stripe  uint32
}

// QueryObserver observes one complete [Query.Exec] independently of storage/head fan-out.
// BeginQuery runs before execution or engine admission. EndQuery runs exactly once before Exec returns;
// a nil result reports an execution aborted by a panic. Value tokens avoid a per-query callback allocation.
type QueryObserver interface {
	BeginQuery(parser.Statement) QueryObservation
	EndQuery(QueryObservation, *Result, *stats.QuerySamples)
}
