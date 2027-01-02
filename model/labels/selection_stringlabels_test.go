//go:build !slicelabels && !dedupelabels

package labels

import (
	"slices"
	"strings"
	"testing"
)

func TestSelectedBytesView(t *testing.T) {
	all := []string{"__name__", "a", "b", "c", "d", "missing", "λ", strings.Repeat("x", 130)}
	slices.Sort(all)
	v := []Labels{
		EmptyLabels(), FromStrings("a", "a"), FromStrings("__name__", "m", "a", "1", "c", "3", "λ", "🤓"),
		FromStrings("a", "1", "b", "", "c", "3", "d", "x\x00y", strings.Repeat("x", 130), strings.Repeat("z", 260), "λ", "v"),
	}
	var scratch []byte
	for _, ls := range v {
		for mask := 0; mask < (1 << len(all)); mask++ {
			var names []string
			for i, n := range all {
				if mask&(1<<i) != 0 {
					names = append(names, n)
					if n == "b" {
						names = append(names, n)
					}
				}
			}
			for _, keep := range []bool{false, true} {
				var expected []byte
				if keep {
					expected = ls.BytesWithLabels(nil, names...)
				} else {
					expected = ls.BytesWithoutLabels(nil, names...)
				}
				var got string
				got, scratch = ls.SelectedBytesView(scratch, names, keep)
				if len(scratch) != 0 {
					if got != "" {
						t.Fatal("inconsistent projection")
					}
					got = string(scratch)
				}
				if got != string(expected) {
					t.Fatalf("ls=%v names=%v keep=%t got %q, want %q", ls, names, keep, got, expected)
				}
			}
		}
	}
}
