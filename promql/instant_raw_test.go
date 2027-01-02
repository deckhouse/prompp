package promql

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/storage"
)

type rawReadProbe struct{ countedInstantReads }

func (p *rawReadProbe) RawInstantReads(q storage.Querier) bool { return q == p }

func TestInstantVectorsRawRepeatScope(t *testing.T) {
	if !packedPlanLabels {
		t.Skip("native batch reads need stringlabels")
	}
	for _, tc := range []struct {
		expr    string
		repeats int
	}{
		{"max by (g) (a) / group by (g) (a)", 1},
		{"max by (g) (a) / min by (h) (a)", 1},
		{"max by (g) (a) / min by (h) (a offset 1m)", 0},
		{"max by (g) (a) / min by (h) (a @ 300)", 0},
		{"max by (g) (a) / min without (h) (a)", 0},
		{`max(a{x="y"}) / min(a{x=~"y"})`, 0},
		{`max(a{x="y",x="y"}) / min(a{x="y"})`, 0},
		{`max(a{x="y"}) / min(a{x="z"})`, 0},
		{"max by (g) (a) / min by (h) (b)", 0},
		{"max(a) / min(rate(a[2m]))", 0},
		{"max(a) / timestamp(a)", 0},
	} {
		t.Run(tc.expr, func(t *testing.T) {
			ng := &Engine{layouts: newInstantLayouts(1 << 20)}
			now := time.Unix(600, 0)
			for _, decline := range []bool{false, true} {
				q := &rawReadProbe{countedInstantReads{decline: decline}}
				for n := 1; n <= 2; n++ {
					expr, err := parser.ParseExpr(tc.expr)
					require.NoError(t, err)
					ng.populateSeries(context.Background(), q, &parser.EvalStmt{Expr: expr, Start: now, End: now, LookbackDelta: time.Minute})
					require.Equal(t, tc.repeats*n, q.repeats)
					want := 2 * n
					if !decline {
						want -= tc.repeats * n
					}
					require.Equal(t, want, q.selects)
				}
			}
		})
	}
}
