package querysplit

import (
	"slices"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
)

// mayJoinSeries reports whether the merge of a split query can join two different series of the
// unsplit query.
//
// Some PromQL operations check that their output has no two series with the same labels over
// the whole query range: label_replace, label_join, the unary minus and the range vector
// functions that drop the metric name (with delayed name removal, the last step of the query
// does it for the whole query). The unsplit query fails with "vector cannot contain metrics
// with the same labelset" when two input series get the same output labels, even if they have
// samples in far apart parts of the range. A sub-query sees only one of them, and the merge
// takes the outputs of the sub-queries with the same labels for one series. So such a query is
// split only when the operation cannot give the same labels to two series:
//   - label_replace and label_join can do it for any input, so a query with them is not split;
//   - dropping the metric name can do it only if the input series have more than one metric
//     name.
func mayJoinSeries(expr parser.Expr, delayedNameRemoval bool) bool {
	a := nameAnalyzer{delayed: delayedNameRemoval}
	names := a.names(expr)
	if delayedNameRemoval && names.mixed() {
		return true
	}

	return a.unsafe
}

// nameSet is the set of the metric names that the output series of an expression can have. The
// empty name is for the series without a name. any means that the names are not known.
type nameSet struct {
	names map[string]struct{}
	any   bool
}

func anyNames() nameSet {
	return nameSet{any: true}
}

func oneName(name string) nameSet {
	return nameSet{names: map[string]struct{}{name: {}}}
}

func (s nameSet) union(o nameSet) nameSet {
	if s.any || o.any {
		return anyNames()
	}

	out := nameSet{names: make(map[string]struct{}, len(s.names)+len(o.names))}
	for n := range s.names {
		out.names[n] = struct{}{}
	}
	for n := range o.names {
		out.names[n] = struct{}{}
	}
	return out
}

// mixed reports whether two series can have different metric names, so that dropping the name
// can give them the same labels.
func (s nameSet) mixed() bool {
	return s.any || len(s.names) > 1
}

// nameAnalyzer finds the metric names of the output series of the expression nodes.
type nameAnalyzer struct {
	// delayed is true when the engine drops the metric names only at the last step of the query.
	delayed bool
	// unsafe is true when a node checks its output over the whole range and can join series.
	unsafe bool
}

// keepNameFunctions are the functions that keep the metric name of their input.
var keepNameFunctions = map[string]bool{
	"last_over_time":     true,
	"sort":               true,
	"sort_desc":          true,
	"sort_by_label":      true,
	"sort_by_label_desc": true,
	"info":               true,
	"op_smoothie":        true,
}

// newSeriesFunctions are the functions that make new series without a name.
var newSeriesFunctions = map[string]bool{
	"absent":           true,
	"absent_over_time": true,
	"vector":           true,
}

// names returns the metric names of the output series of expr. It marks the analyzer unsafe if
// a node of expr can join series.
func (a *nameAnalyzer) names(expr parser.Expr) nameSet {
	switch n := expr.(type) {
	case *parser.NumberLiteral, *parser.StringLiteral:
		return nameSet{}

	case *parser.VectorSelector:
		return selectorNames(n)

	case *parser.MatrixSelector:
		return a.names(n.VectorSelector)

	case *parser.ParenExpr:
		return a.names(n.Expr)

	case *parser.StepInvariantExpr:
		return a.names(n.Expr)

	case *parser.SubqueryExpr:
		return a.names(n.Expr)

	case *parser.UnaryExpr:
		names := a.names(n.Expr)
		if n.Op != parser.SUB || n.Expr.Type() == parser.ValueTypeScalar || a.delayed {
			return names
		}
		if names.mixed() {
			a.unsafe = true
		}
		return oneName("")

	case *parser.AggregateExpr:
		if n.Param != nil {
			a.names(n.Param)
		}
		names := a.names(n.Expr)
		switch n.Op {
		case parser.TOPK, parser.BOTTOMK, parser.LIMITK, parser.LIMIT_RATIO:
			return names
		case parser.COUNT_VALUES:
			// count_values("__name__", x) makes series named by the sample values.
			if label, ok := n.Param.(*parser.StringLiteral); !ok || label.Val == labels.MetricName {
				return anyNames()
			}
		}
		// The grouping keeps the metric name when it is listed in by (...).
		if !n.Without {
			for _, l := range n.Grouping {
				if l == labels.MetricName {
					return names
				}
			}
		}
		return oneName("")

	case *parser.Call:
		return a.call(n)

	case *parser.BinaryExpr:
		return a.binary(n)
	}

	// An unknown node: do not split the query.
	a.unsafe = true
	return anyNames()
}

func (a *nameAnalyzer) call(n *parser.Call) nameSet {
	var (
		args          nameSet
		rangeArgs     nameSet
		hasSeriesArgs bool
	)
	for _, arg := range n.Args {
		names := a.names(arg)
		if arg.Type() == parser.ValueTypeScalar || arg.Type() == parser.ValueTypeString {
			continue
		}
		hasSeriesArgs = true
		args = args.union(names)
		if arg.Type() == parser.ValueTypeMatrix {
			rangeArgs = rangeArgs.union(names)
		}
	}

	switch name := n.Func.Name; {
	case name == "label_replace" || name == "label_join":
		a.unsafe = true
		return anyNames()

	case n.Type() == parser.ValueTypeScalar:
		return nameSet{}

	case newSeriesFunctions[name] || !hasSeriesArgs:
		// For example, hour() without arguments works on vector(time()).
		return oneName("")

	case a.delayed || keepNameFunctions[name]:
		return args

	default:
		// A range vector function checks its output over the whole range.
		if rangeArgs.mixed() {
			a.unsafe = true
		}
		return oneName("")
	}
}

func (a *nameAnalyzer) binary(n *parser.BinaryExpr) nameSet {
	lhs, rhs := a.names(n.LHS), a.names(n.RHS)
	lt, rt := n.LHS.Type(), n.RHS.Type()
	switch {
	case lt == parser.ValueTypeScalar && rt == parser.ValueTypeScalar:
		return nameSet{}

	case n.Op == parser.LAND || n.Op == parser.LUNLESS:
		return lhs

	case n.Op == parser.LOR:
		return lhs.union(rhs)

	case a.delayed || (n.Op.IsComparisonOperator() && !n.ReturnBool):
		// The output takes the labels of the vector side, or of the "many" side of a match.
		return lhs.union(rhs)

	default:
		// group_left(__name__) and group_right(__name__) copy the metric name of the "one" side
		// to the output series. A comparison with bool drops the name after that.
		if m := n.VectorMatching; m != nil && !n.ReturnBool && slices.Contains(m.Include, labels.MetricName) {
			if m.Card == parser.CardManyToOne {
				return rhs
			}
			return lhs
		}
		return oneName("")
	}
}

// selectorNames returns the metric names that the series of a selector can have.
func selectorNames(vs *parser.VectorSelector) nameSet {
	if vs.Name != "" {
		return oneName(vs.Name)
	}

	for _, m := range vs.LabelMatchers {
		if m.Name == labels.MetricName && m.Type == labels.MatchEqual {
			return oneName(m.Value)
		}
	}

	return anyNames()
}
