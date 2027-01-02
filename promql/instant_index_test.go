package promql

import (
	"fmt"
	"slices"
	"testing"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
)

// Each label grouping has both adjacent and disjoint layouts. Fill several
// scratch chunks so that buffer reuse cannot silently change returned labels.
func TestInstantIndexOwnership(t *testing.T) {
	groups := []string{"a", "z"}
	n := 5000
	in := make(Vector, 2*n)
	for i := range in {
		name := fmt.Sprintf("id-%d", i%n)
		m := labels.FromStrings("a", name, "b", "ignored", "z", "total")
		if i%2 == 0 {
			m = labels.FromStrings("a", name, "z", "total")
		}
		in[i] = Sample{Metric: m, F: float64(i)}
	}
	out := instantAggregateFloats(in, groups, parser.MAX, 7)
	if len(out) != n {
		t.Fatal(len(out))
	}
	for i, s := range out {
		if s.F != float64(i+n) || s.Metric.Get("a") != fmt.Sprintf("id-%d", i) || s.Metric.Get("z") != "total" || s.Metric.Has("b") {
			t.Fatalf("group %d, got %v", i, s)
		}
	}
}

func TestInstantRowLookup(t *testing.T) {
	row := func(name, node string) Sample {
		return Sample{Metric: labels.FromStrings("a", name, "node", node, "z", "total")}
	}
	build := Vector{row("c", "1"), row("a", "2"), row("b", "3")}
	probe := Vector{row("a", "4"), row("other", "4"), row("b", "3"), row("c", "4"), row("a", "5")}
	for _, card := range []parser.VectorMatchCardinality{parser.CardOneToOne, parser.CardManyToOne, parser.CardOneToMany} {
		m := &parser.VectorMatching{On: true, MatchingLabels: []string{"z", "a"}, Card: card}
		for _, dup := range []bool{false, true} {
			lhs, rhs, k := probe, build, 0
			if dup {
				rhs = append(slices.Clone(rhs), row("c", "2"))
			}
			if card == parser.CardOneToMany {
				lhs, rhs, k = rhs, lhs, 1
			}
			h, n, unique, direct := instantSignatures(m, lhs, rhs)
			if dup {
				if direct {
					t.Fatal("duplicate build keys must take standard path")
				}
				continue
			}
			if !direct || unique || n != 3 || len(h[k]) != 5 {
				t.Fatal(card, direct, unique, n, h)
			}
			for i, want := range []int{1, -1, 2, 0, 1} {
				if got := h[k][i].sigOrdinal; got != want {
					t.Fatalf("%v row %d: got %d want %d", card, i, got, want)
				}
			}
		}
	}
}
