package promql

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/storage"
)

// unsupportedTestExpr is deliberately absent from the engine's supported parser nodes.
type unsupportedTestExpr struct{ parser.Expr }

func TestCloneExprCopiesSyntaxAndDropsRuntimeState(t *testing.T) {
	// Arrange
	const text = `sum by (job) (last_over_time((metric{job=~"a|b"} @ 60 offset 1m)[2m:1m] @ end() offset 2m))` +
		` + on (job) group_left (env) target @ start()`
	expr, err := parser.ParseExpr(text)
	require.NoError(t, err)
	source := requireExprType[*parser.BinaryExpr](t, expr)
	aggregate := requireExprType[*parser.AggregateExpr](t, source.LHS)
	call := requireExprType[*parser.Call](t, aggregate.Expr)
	subquery := requireExprType[*parser.SubqueryExpr](t, call.Args[0])
	paren := requireExprType[*parser.ParenExpr](t, subquery.Expr)
	metric := requireExprType[*parser.VectorSelector](t, paren.Expr)
	target := requireExprType[*parser.VectorSelector](t, source.RHS)

	subquery.Expr = &parser.StepInvariantExpr{Expr: paren}
	subquery.Offset = time.Hour
	subquery.Timestamp = makeInt64Pointer(120_000)
	metric.Offset = time.Hour
	metric.SkipHistogramBuckets = true
	metric.BypassEmptyMatcherCheck = true
	metric.UnexpandedSeriesSet = storage.EmptySeriesSet()
	metric.Series = []storage.Series{storage.NewListSeries(labels.EmptyLabels(), nil)}
	target.Timestamp = makeInt64Pointer(120_000)

	// Act
	copyExpr, err := cloneExpr(source)
	require.NoError(t, err)
	cloned := requireExprType[*parser.BinaryExpr](t, copyExpr)
	clonedAggregate := requireExprType[*parser.AggregateExpr](t, cloned.LHS)
	clonedCall := requireExprType[*parser.Call](t, clonedAggregate.Expr)
	clonedSubquery := requireExprType[*parser.SubqueryExpr](t, clonedCall.Args[0])
	clonedParen := requireExprType[*parser.ParenExpr](t, clonedSubquery.Expr)
	clonedMetric := requireExprType[*parser.VectorSelector](t, clonedParen.Expr)
	clonedTarget := requireExprType[*parser.VectorSelector](t, cloned.RHS)

	// Assert
	require.Equal(t, source.PositionRange(), cloned.PositionRange())
	require.Equal(t, metric.PositionRange(), clonedMetric.PositionRange())
	require.Equal(t, subquery.OriginalOffset, clonedSubquery.OriginalOffset)
	require.Equal(t, metric.OriginalOffset, clonedMetric.OriginalOffset)
	require.Equal(t, parser.ItemType(parser.END), clonedSubquery.StartOrEnd)
	require.Equal(t, parser.ItemType(parser.START), clonedTarget.StartOrEnd)
	require.Nil(t, clonedSubquery.Timestamp)
	require.Nil(t, clonedTarget.Timestamp)
	require.Zero(t, clonedSubquery.Offset)
	require.Zero(t, clonedMetric.Offset)
	require.False(t, clonedMetric.SkipHistogramBuckets)
	require.True(t, clonedMetric.BypassEmptyMatcherCheck)
	require.Nil(t, clonedMetric.UnexpandedSeriesSet)
	require.Nil(t, clonedMetric.Series)
	require.Equal(t, metric.Timestamp, clonedMetric.Timestamp)
	require.NotSame(t, metric.Timestamp, clonedMetric.Timestamp)
	require.NotSame(t, source.VectorMatching, cloned.VectorMatching)
	require.NotSame(t, &aggregate.Grouping[0], &clonedAggregate.Grouping[0])
	require.NotSame(t, &call.Args[0], &clonedCall.Args[0])
	require.NotSame(t, &source.VectorMatching.MatchingLabels[0], &cloned.VectorMatching.MatchingLabels[0])
	require.NotSame(t, &source.VectorMatching.Include[0], &cloned.VectorMatching.Include[0])
	require.NotSame(t, &metric.LabelMatchers[0], &clonedMetric.LabelMatchers[0])
	require.NotSame(t, metric.LabelMatchers[0], clonedMetric.LabelMatchers[0])
	require.True(t, clonedMetric.LabelMatchers[0].Matches("a"))
}

func TestCloneExprRejectsUnsupportedNodes(t *testing.T) {
	// Arrange
	expr := &parser.ParenExpr{Expr: &unsupportedTestExpr{}}

	// Act
	cloned, err := cloneExpr(expr)

	// Assert
	require.ErrorContains(t, err, "unsupported expression node")
	require.Nil(t, cloned)
}

func requireExprType[T parser.Expr](t *testing.T, expr parser.Expr) T {
	t.Helper()

	node, ok := expr.(T)
	require.Truef(t, ok, "unexpected expression type %T", expr)

	return node
}
