package labels

import (
	"strconv"
	"strings"
	"testing"
)

func TestMetricNameSetterBlocks(t *testing.T) {
	for _, name := range []string{"", "test:sum", strings.Repeat("x", 4100)} {
		set := NewMetricNameSetter(name)
		builder := NewBuilder(EmptyLabels())
		var got, want []Labels
		for i := 0; i < 1500; i++ {
			src := FromStrings("__name__", "old", "pod", strconv.Itoa(i))
			switch i % 9 {
			case 1:
				src = FromStrings("A", "aaa", "job", "")
			case 2:
				src = EmptyLabels()
			case 3:
				src = FromStrings("node", strings.Repeat("x", 4250))
			case 4:
				src = FromStrings("pod", "p", "zone", "я")
			}
			builder.Reset(src)
			builder.Set(MetricName, name)
			got = append(got, set(src))
			want = append(want, builder.Labels())
		}
		for i, g := range got {
			if !Equal(g, want[i]) {
				t.Fatalf("row %d got %v want %v", i, g, want[i])
			}
		}
	}
}
