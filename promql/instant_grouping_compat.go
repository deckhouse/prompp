//go:build slicelabels || dedupelabels

package promql

import "github.com/prometheus/prometheus/model/labels"

// Other label implementations have different formats for BytesWithLabels.
func instantGroupingLabels(enh *EvalNodeHelper, metric labels.Labels, grouping []string, _ string) labels.Labels {
	return generateGroupingLabels(enh, metric, false, grouping)
}

const packedPlanLabels = false
