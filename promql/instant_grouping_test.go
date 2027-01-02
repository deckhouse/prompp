package promql

import (
	"strings"
	"testing"

	"github.com/prometheus/prometheus/model/labels"
)

func TestInstantGroupingLabels(t *testing.T) {
	long := strings.Repeat("a", 136)
	metrics := []labels.Labels{
		labels.EmptyLabels(),
		labels.FromStrings(labels.MetricName, "temperature", "rack", "east", "unit", "K"),
		labels.FromStrings(labels.MetricName, "temperature", "rack", "", "unit", "K"),
		labels.FromStrings("rack", "east", "unit", ""),
		labels.FromStrings(long, strings.Repeat("x", 1025), "rack", "a\x00b", "unit", "℃"),
	}
	groupings := [][]string{
		{labels.MetricName},
		{"missing"},
		{"rack"},
		{"rack", "rack", "unit"},
		{labels.MetricName, "rack", "unit"},
		{long, "rack", "unit"},
		{"rack", "unit"},
	}
	var old, fast EvalNodeHelper
	var scratch []byte
	for _, grouping := range groupings {
		for _, metric := range metrics {
			want := generateGroupingLabels(&old, metric, false, grouping)
			scratch = metric.BytesWithLabels(scratch, grouping...)
			key := string(scratch)
			got := instantGroupingLabels(&fast, metric, grouping, key)
			clear(scratch) // The next input reuses this buffer.
			if !labels.Equal(got, want) {
				t.Fatalf("group by %v on %v: got %v, want %v", grouping, metric, got, want)
			}
		}
	}
}
