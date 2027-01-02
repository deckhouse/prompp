//go:build !slicelabels && !dedupelabels

package promql

import "github.com/prometheus/prometheus/model/labels"

func instantProjection(metric labels.Labels, buf []byte, names []string, on bool) (string, []byte) {
	return metric.SelectedBytesView(buf, names, on)
}
