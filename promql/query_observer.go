package promql

import (
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/util/stats"
)

// QueryObservation is a value token owned by a [QueryObserver], opaque to the engine.
// Started uses the observer's monotonic clock. EvaluationWindow is the requested span in nanoseconds.
// Type and Stripe identify the observer's counters.
type QueryObservation struct {
	Started          int64
	EvaluationWindow uint64
	Stripe           uint32
	Type             uint8
}

// QueryObserver observes one complete [Query.Exec] independently of storage/head fan-out.
// BeginQuery runs before execution or engine admission. EndQuery runs exactly once before Exec returns;
// a nil result reports an execution aborted by a panic. Value tokens avoid a per-query callback allocation.
type QueryObserver interface {
	BeginQuery(parser.Statement) QueryObservation
	EndQuery(QueryObservation, *Result, *stats.QuerySamples)
}
