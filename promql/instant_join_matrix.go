package promql

import "github.com/prometheus/prometheus/promql/parser"

// label_replace and label_join work on Matrix labels. Previously their
// single-step group_left/right multiplications also had to materialize the
// full range evaluator's two input matrices, copied series headers, signature
// arrays and all output buckets. At the statement's only timestamp the
// existing instant binary evaluator can instead convert only its final
// result to a Matrix, in original order. Keep the same operand evaluation,
// sample charges, histogram rules, uniqueness checks and warning handling
// as other instant joins. Range and subquery evaluators do not opt in.
//
// This predicate must not be widened just because start == end: invariant
// children and one-step range queries still use matrix evaluation.
func (ev *evaluator) instantJoinForMatrix(e *parser.BinaryExpr, m *parser.VectorMatching) bool {
	return packedPlanLabels && ev.enableInstantVectors && ev.layouts != nil && ev.startTimestamp == ev.endTimestamp &&
		e.Op == parser.MUL && m != nil && m.On && len(m.Include) != 0 &&
		(m.Card == parser.CardManyToOne || m.Card == parser.CardOneToMany)
}
