//go:build slicelabels || dedupelabels

package labels

// NewMetricNameSetter returns a sequential metric-name setter for a batch of
// label sets. Only stringlabels supports the packed representation. Retain
// the ordinary builder for slice and symbol-table label representations.
func NewMetricNameSetter(name string) func(Labels) Labels {
	b := NewBuilder(EmptyLabels())
	return func(src Labels) Labels {
		b.Reset(src)
		b.Set(MetricName, name)
		return b.Labels()
	}
}
