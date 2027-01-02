//go:build !slicelabels && !dedupelabels

package promql

import "github.com/prometheus/prometheus/model/labels"

// With stringlabels, BytesWithLabels produces the same sorted, length-prefixed
// representation as a Labels value. Reuse the map's immutable key. As in
// Builder.Reset, empty label values are omitted from the output only.
func instantGroupingLabels(_ *EvalNodeHelper, _ labels.Labels, _ []string, key string) labels.Labels {
	return labels.FromSerialized(key).WithoutEmpty()
}

const packedPlanLabels = true
