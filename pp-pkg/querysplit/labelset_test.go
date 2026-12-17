package querysplit

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/promql/parser"
)

func TestMayJoinSeries(t *testing.T) {
	for _, tc := range []struct {
		query    string
		expected bool
		delayed  bool
	}{
		{query: `rate(x[5m])`},
		{query: `sum by (job) (rate(x[5m]))`},
		{query: `-x`},
		{query: `-rate(x[5m])`},
		{query: `-(sum(x) or sum(y))`},
		{query: `rate(x[5m]) / rate(y[5m])`},
		{query: `max_over_time(rate(x[5m])[1h:1m])`},
		{query: `max_over_time(sum by (job) (x)[1h:1m])`},
		{query: `rate({__name__="x"}[5m])`},
		{query: `last_over_time({__name__=~"x|y"}[5m])`},
		{query: `x > 0`},
		{query: `{__name__=~"x|y"} * 2`},
		{query: `abs({__name__=~"x|y"})`},
		{query: `-(x * 2 or y * 2)`},
		{query: `topk(3, x)`},
		{query: `-hour()`},

		{query: `label_replace(x, "id", "", "id", ".*")`, expected: true},
		{query: `sum(label_join(x, "a", ",", "b", "c"))`, expected: true},
		{query: `rate({__name__=~"x|y"}[5m])`, expected: true},
		{query: `rate({job="a"}[5m])`, expected: true},
		{query: `-{__name__=~"x|y"}`, expected: true},
		{query: `-(x or y)`, expected: true},
		{query: `-(x > 0 or y)`, expected: true},
		{query: `-(x unless y or sum(y))`, expected: true},
		{query: `-sort(x or y)`, expected: true},
		{query: `-topk(3, x or y)`, expected: true},
		{query: `max_over_time((x or y)[1h:1m])`, expected: true},
		{query: `-sum by (__name__) ({__name__=~"x|y"})`, expected: true},
		{query: `rate(sum by (__name__) ({__name__=~"x|y"})[5m:])`, expected: true},
		{query: `-count_values("__name__", x)`, expected: true},
		{query: `-(x * on (i) group_left (__name__) {__name__=~"a|b"})`, expected: true},
		{query: `-({__name__=~"a|b"} * on (i) group_right (__name__) x)`, expected: true},
		{query: `rate((x * on (i) group_left (__name__) {__name__=~"a|b"})[5m:])`, expected: true},
		{query: `-(x * on (i) group_left (__name__) y)`},
		{query: `-(x == bool on (i) group_left (__name__) {__name__=~"a|b"})`},
		{query: `-(x * on (i) group_left (job) {__name__=~"a|b"})`},
		{query: `-sum by (__name__) (x)`},
		{query: `-sum without (__name__) ({__name__=~"x|y"})`},
		{query: `-count_values("value", x)`},

		{query: `rate(x[5m])`, delayed: true},
		{query: `sum(x) / sum(y)`, delayed: true},
		{query: `rate(x[5m]) / rate(y[5m])`, delayed: true, expected: true},
		{query: `x or y`, delayed: true, expected: true},
		{query: `rate({__name__=~"x|y"}[5m])`, delayed: true, expected: true},
		{query: `sum by (__name__) (rate({__name__=~"x|y"}[5m]))`, delayed: true, expected: true},
		{query: `sum by (job) (rate({__name__=~"x|y"}[5m]))`, delayed: true},
	} {
		t.Run(tc.query, func(t *testing.T) {
			expr, err := parser.ParseExpr(tc.query)
			require.NoError(t, err)

			require.Equal(t, tc.expected, mayJoinSeries(expr, tc.delayed))
		})
	}
}
