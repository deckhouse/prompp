package query

import "github.com/prometheus/prometheus/pp-pkg/storage/observations"

//
// Type
//

// Type identifies the bounded set of PromQL execution kinds.
type Type uint8

// String returns the metric label for a valid query execution type.
func (t Type) String() string {
	return queryNames[t]
}

const (
	// Instant identifies an instant EvalStmt.
	Instant Type = iota
	// Range identifies a range EvalStmt.
	Range
	// Unknown covers non-EvalStmt executions, including engine test statements.
	Unknown
	// TypeCount sizes the fixed profile array.
	TypeCount
)

// queryNames contains only fixed query-type label values.
var queryNames = [TypeCount]string{"instant", "range", "unknown"}

//
// Profile
//

// Profile contains cumulative execution outcomes and disjoint histogram buckets.
// Durations and evaluation windows use nanoseconds. Series means final vector/matrix rows;
// [Profile.EvaluatedSamples] is the engine's existing sample accounting, not unique storage series.
type Profile struct {
	started                   uint64
	completed                 uint64
	canceled                  uint64
	failed                    uint64
	inflight                  uint64
	latency                   observations.Histogram
	evaluationWindow          observations.Histogram
	completedEvaluationWindow observations.Histogram
	resultSeries              observations.Histogram
	evaluatedSamples          observations.Histogram
}

// Canceled returns the number of canceled or timed-out executions.
func (p *Profile) Canceled() uint64 {
	return p.canceled
}

// Completed returns the number of successfully completed executions.
func (p *Profile) Completed() uint64 {
	return p.completed
}

// CompletedEvaluationWindow returns requested evaluation spans of successful executions in nanoseconds.
func (p *Profile) CompletedEvaluationWindow() observations.Histogram {
	return p.completedEvaluationWindow
}

// EvaluatedSamples returns a copy of evaluator sample counts, including partial failed executions.
func (p *Profile) EvaluatedSamples() observations.Histogram {
	return p.evaluatedSamples
}

// EvaluationWindow returns a copy of requested evaluation spans in nanoseconds.
func (p *Profile) EvaluationWindow() observations.Histogram {
	return p.evaluationWindow
}

// Failed returns the number of failed or aborted executions, excluding cancellations.
func (p *Profile) Failed() uint64 {
	return p.failed
}

// Inflight returns the number of outstanding executions, including engine admission waiting.
func (p *Profile) Inflight() uint64 {
	return p.inflight
}

// Latency returns a copy of complete execution durations in nanoseconds.
func (p *Profile) Latency() observations.Histogram {
	return p.latency
}

// Merge adds independent stripes with the same query kind and histogram schema.
func (p *Profile) Merge(other *Profile) {
	p.started += other.started
	p.completed += other.completed
	p.canceled += other.canceled
	p.failed += other.failed
	p.inflight += other.inflight
	p.latency.Merge(&other.latency)
	p.evaluationWindow.Merge(&other.evaluationWindow)
	p.completedEvaluationWindow.Merge(&other.completedEvaluationWindow)
	p.resultSeries.Merge(&other.resultSeries)
	p.evaluatedSamples.Merge(&other.evaluatedSamples)
}

// ResultSeries returns a copy of successful vector and matrix result row counts.
func (p *Profile) ResultSeries() observations.Histogram {
	return p.resultSeries
}

// Started returns the number of executions begun.
func (p *Profile) Started() uint64 {
	return p.started
}

//
// Snapshot
//

// Snapshot records every query kind at one consistent observation boundary.
type Snapshot struct {
	profiles      [TypeCount]Profile
	oldestStarted int64
	hasInflight   bool
}

// OldestStarted returns the monotonic start of the oldest execution in flight at this snapshot.
func (s *Snapshot) OldestStarted() (int64, bool) {
	return s.oldestStarted, s.hasInflight
}

// Profile returns a copy of one query kind from the captured observation boundary.
func (s *Snapshot) Profile(kind Type) Profile {
	return s.profiles[kind]
}
