package promql

import (
	"context"
	"fmt"
	"time"

	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/storage"
)

// NewRangeQueryFromExpr returns an evaluation query for expr over the given time range. It is
// [Engine.NewRangeQuery] for an expression that the caller has already parsed from qs, and
// possibly changed. The nodes of expr keep their positions in qs, so the annotations of the
// query point into qs. The caller must not use expr after the call: the query changes it.
// PP_CHANGES.md: split range queries by block bounds.
func (ng *Engine) NewRangeQueryFromExpr(
	ctx context.Context,
	q storage.Queryable,
	opts QueryOpts,
	qs string,
	expr parser.Expr,
	start, end time.Time,
	interval time.Duration,
) (Query, error) {
	stmt, qry := ng.newQuery(q, qs, opts, start, end, interval)
	finishQueue, err := ng.queueActive(ctx, qry)
	if err != nil {
		return nil, err
	}
	defer finishQueue()
	if err = ng.validateOpts(expr); err != nil {
		return nil, err
	}
	if expr.Type() != parser.ValueTypeVector && expr.Type() != parser.ValueTypeScalar {
		return nil, fmt.Errorf("invalid expression type %q for range query, must be Scalar or instant Vector", parser.DocumentedType(expr.Type()))
	}
	stmt.Expr = PreprocessExpr(expr, start, end)
	stmt.Expr, qry.resultModifier, err = ExtractOptTop(
		stmt.Expr,
		start.UnixMilli(),
		end.UnixMilli(),
		interval.Milliseconds(),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to extract op function: %w", err)
	}
	return qry, nil
}
