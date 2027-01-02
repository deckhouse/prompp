package promql

import (
	"strconv"
	"testing"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
)

func TestInstantScratchMaps(t *testing.T) {
	p := newInstantMapPool[string, int]()
	for _, n := range []int{512, 2048, 2049, 10000, 16384} {
		m := p.take(n, n)
		m["old"] = 1
		p.put(n, m)
		x := p.take(n, n)
		if len(x) != 0 {
			t.Fatal("old key survives")
		}
	}
	for _, n := range []int{0, 255, 16385} {
		if p.bin(n) != nil {
			t.Fatal("incorrect bounds")
		}
	}
	vec := make(Vector, 5000)
	for i := range vec {
		vec[i].Metric = labels.FromStrings("a", strconv.Itoa(i))
	}
	orig := vec[2]
	vec[2] = vec[0]
	if !vec.ContainsSameLabelset() {
		t.Fatal("duplicate not detected")
	}
	vec[2] = orig
	for range 3 {
		if vec.ContainsSameLabelset() {
			t.Fatal("stale hash")
		}
	}
}

func TestInstantScratchAggregate(t *testing.T) {
	for _, op := range []parser.ItemType{parser.AVG, parser.SUM} {
		for k := range 2 {
			input := make(Vector, 10000)
			for i := range input {
				input[i] = Sample{Metric: labels.FromStrings("g", strconv.Itoa(i%5000)), F: float64(k + i)}
			}
			out := instantAggregateFloats(input, []string{"g"}, op, 11)
			if len(out) != 5000 {
				t.Fatal(len(out))
			}
			for i, x := range out {
				expected := float64(2*(i+k) + 5000)
				if op == parser.AVG {
					expected /= 2
				}
				if x.F != expected || x.Metric.Get("g") != strconv.Itoa(i) {
					t.Fatal(i, x)
				}
			}
		}
	}
}

func TestInstantScratchOwnership(t *testing.T) {
	for _, n := range []int{0, 1, 5000} {
		in := Vector(instantVectors.Take(5000))
		in[0] = Sample{F: 42, Metric: labels.FromStrings("a", "b")}
		out := in[:n]
		recycleOperand(in, out)
		next := instantVectors.Take(5000)
		if &next[0] == &in[0] || in[0].F != 42 || in[0].Metric.Get("a") != "b" {
			t.Fatal("live prefix recycled")
		}
		recycleOperand(in, nil)
	}
}
