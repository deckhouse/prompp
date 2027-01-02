//go:build !slicelabels && !dedupelabels && linux

package promql

import (
	"syscall"
	"testing"

	"github.com/prometheus/prometheus/promql/parser"
)

// Run the actual instant evaluator with two independent selector batches.
// In particular, the nested operation owns one read-only and one writable
// operand, and must detach when the final grouping reduces cardinality.
func scratchExpr(n int) parser.Expr {
	leaf := func() *parser.AggregateExpr {
		return &parser.AggregateExpr{
			Op: parser.MAX, Grouping: []string{"name", "namespace"}, Expr: planSelector(planFixture(n, n)),
		}
	}
	pair := &parser.BinaryExpr{Op: parser.ADD, LHS: leaf(), RHS: leaf(), VectorMatching: &parser.VectorMatching{Card: parser.CardOneToOne}}
	return &parser.AggregateExpr{Op: parser.SUM, Grouping: []string{"namespace"}, Expr: pair}
}

func scratchCPU() int64 {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		panic(err)
	}
	return ru.Utime.Nano() + ru.Stime.Nano()
}

func BenchmarkInstantScratchNested(b *testing.B) {
	for _, n := range []int{5000, 10000} {
		name := "5k"
		if n == 10000 {
			name = "10k"
		}
		b.Run(name, func(b *testing.B) {
			c := newInstantLayouts(64 << 20)
			ev := planEval(c)
			ev.interval = 1
			root := scratchExpr(n)
			ctx := b.Context()
			run := func() {
				ev.currentSamples = 0
				v, w := ev.evalNode(ctx, root, true)
				vec := v.(Vector)
				if len(w) != 0 || len(vec) != 1 || vec[0].F != float64(n*(n-1)) {
					b.Fatal(vec, w)
				}
			}
			run()
			b.ReportAllocs()
			b.ResetTimer()
			start := scratchCPU()
			for i := 0; i < b.N; i++ {
				run()
			}
			b.StopTimer()
			b.ReportMetric(float64(scratchCPU()-start)/float64(b.N), "cpu-ns/op")
		})
	}
}
