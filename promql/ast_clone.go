package promql

import (
	"fmt"
	"slices"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
)

// cloneExpr copies syntax without retaining preparation or evaluation state.
func cloneExpr(expr parser.Expr) (parser.Expr, error) {
	switch n := expr.(type) {
	case *parser.AggregateExpr:
		if n == nil {
			break
		}

		operand, err := cloneExpr(n.Expr)
		if err != nil {
			return nil, err
		}

		var param parser.Expr
		if n.Param != nil {
			param, err = cloneExpr(n.Param)
			if err != nil {
				return nil, err
			}
		}

		return &parser.AggregateExpr{
			Op:       n.Op,
			Expr:     operand,
			Param:    param,
			Grouping: slices.Clone(n.Grouping),
			Without:  n.Without,
			PosRange: n.PosRange,
		}, nil
	case *parser.BinaryExpr:
		if n == nil {
			break
		}

		lhs, err := cloneExpr(n.LHS)
		if err != nil {
			return nil, err
		}

		rhs, err := cloneExpr(n.RHS)
		if err != nil {
			return nil, err
		}

		var matching *parser.VectorMatching
		if n.VectorMatching != nil {
			cloned := *n.VectorMatching
			cloned.MatchingLabels = slices.Clone(cloned.MatchingLabels)
			cloned.Include = slices.Clone(cloned.Include)
			matching = &cloned
		}

		return &parser.BinaryExpr{
			Op:             n.Op,
			LHS:            lhs,
			RHS:            rhs,
			VectorMatching: matching,
			ReturnBool:     n.ReturnBool,
		}, nil
	case *parser.Call:
		if n == nil {
			break
		}

		var args parser.Expressions
		if n.Args != nil {
			args = make(parser.Expressions, len(n.Args))
		}

		for i, arg := range n.Args {
			cloned, err := cloneExpr(arg)
			if err != nil {
				return nil, err
			}
			args[i] = cloned
		}

		// Function descriptors are shared by the parser and only read by the engine.
		return &parser.Call{Func: n.Func, Args: args, PosRange: n.PosRange}, nil
	case *parser.MatrixSelector:
		if n == nil {
			break
		}

		selector, err := cloneExpr(n.VectorSelector)
		if err != nil {
			return nil, err
		}

		if _, ok := selector.(*parser.VectorSelector); !ok {
			return nil, fmt.Errorf("matrix selector contains %T instead of a vector selector", selector)
		}

		return &parser.MatrixSelector{VectorSelector: selector, Range: n.Range, EndPos: n.EndPos}, nil
	case *parser.NumberLiteral:
		if n == nil {
			break
		}

		cloned := *n
		return &cloned, nil
	case *parser.ParenExpr:
		if n == nil {
			break
		}

		inner, err := cloneExpr(n.Expr)
		if err != nil {
			return nil, err
		}

		return &parser.ParenExpr{Expr: inner, PosRange: n.PosRange}, nil
	case *parser.StepInvariantExpr:
		if n == nil {
			break
		}

		// The engine recomputes step invariance during preprocessing.
		return cloneExpr(n.Expr)
	case *parser.StringLiteral:
		if n == nil {
			break
		}

		cloned := *n
		return &cloned, nil
	case *parser.SubqueryExpr:
		if n == nil {
			break
		}

		inner, err := cloneExpr(n.Expr)
		if err != nil {
			return nil, err
		}

		return &parser.SubqueryExpr{
			Expr:           inner,
			Range:          n.Range,
			OriginalOffset: n.OriginalOffset,
			Timestamp:      cloneExplicitTimestamp(n.Timestamp, n.StartOrEnd),
			StartOrEnd:     n.StartOrEnd,
			Step:           n.Step,
			EndPos:         n.EndPos,
		}, nil
	case *parser.UnaryExpr:
		if n == nil {
			break
		}

		inner, err := cloneExpr(n.Expr)
		if err != nil {
			return nil, err
		}

		return &parser.UnaryExpr{Op: n.Op, Expr: inner, StartPos: n.StartPos}, nil
	case *parser.VectorSelector:
		if n == nil {
			break
		}

		return &parser.VectorSelector{
			Name:                    n.Name,
			OriginalOffset:          n.OriginalOffset,
			Timestamp:               cloneExplicitTimestamp(n.Timestamp, n.StartOrEnd),
			StartOrEnd:              n.StartOrEnd,
			LabelMatchers:           cloneLabelMatchers(n.LabelMatchers),
			BypassEmptyMatcherCheck: n.BypassEmptyMatcherCheck,
			PosRange:                n.PosRange,
		}, nil
	case nil:
	default:
		return nil, fmt.Errorf("unsupported expression node %T", expr)
	}

	return nil, fmt.Errorf("nil expression node %T", expr)
}

// cloneExplicitTimestamp leaves timestamps for @ start() and @ end() to preprocessing.
func cloneExplicitTimestamp(ts *int64, startOrEnd parser.ItemType) *int64 {
	if ts == nil || startOrEnd == parser.START || startOrEnd == parser.END {
		return nil
	}

	return makeInt64Pointer(*ts)
}

// cloneLabelMatchers copies the writable matcher fields but shares the compiled regex data.
func cloneLabelMatchers(matchers []*labels.Matcher) []*labels.Matcher {
	if matchers == nil {
		return nil
	}

	cloned := make([]*labels.Matcher, len(matchers))
	values := make([]labels.Matcher, len(matchers))
	for i, matcher := range matchers {
		if matcher != nil {
			values[i] = *matcher
			cloned[i] = &values[i]
		}
	}

	return cloned
}
