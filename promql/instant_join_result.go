package promql

import "github.com/prometheus/prometheus/promql/parser"

// Result-label memoization pays for repeated steps. In a single-step
// group_left/right with distinct matches it instead serializes both metrics
// and inserts a new map entry for *every* output. For length-prefixed labels
// and on(...) matching, the concatenated pair contains the matching labels
// twice, in the same order. Two equal cache keys would therefore imply the
// same match. directRows proves the one side is unique, uniqueManySide
// covers the other. Keep the existing builder and deletion rules unchanged.
func instantDistinctJoinResults(enh *EvalNodeHelper, m *parser.VectorMatching) bool {
	return packedPlanLabels && enh.singleStep && enh.directRows && enh.uniqueManySide && m.On &&
		(m.Card == parser.CardManyToOne || m.Card == parser.CardOneToMany)
}
