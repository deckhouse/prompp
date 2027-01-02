//go:build !slicelabels && !dedupelabels

package promql

import (
	"testing"

	"github.com/prometheus/prometheus/storage"
)

func BenchmarkColdInstantLayout(b *testing.B) {
	for _, grouped := range []bool{true, false} {
		name := "raw"
		if grouped {
			name = "groups"
		}
		b.Run(name, func(b *testing.B) {
			f := planFixture(35000, 5000)
			bs := []storage.InstantFloatBatch{f}
			k := layoutKey{firstDomain: f.Domain(), n: f.Rows(), grouped: grouped}
			g := []string{"name", "namespace"}
			for b.Loop() {
				p := makeInstantLayout(b.Context(), k, bs, g)
				if p == nil || len(p.ids) != k.n || (grouped && len(p.metrics) != 5000) || (!grouped && len(p.metrics) != 35000) {
					b.Fatal("invalid layout")
				}
			}
		})
	}
}
