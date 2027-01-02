//go:build !slicelabels && !dedupelabels

package labels

import "strings"

// NewMetricNameSetter returns the equivalent of Builder.Reset, Set(MetricName,
// name) and Labels for a batch of label sets. Use the setter sequentially.
// The outputs are immutable and can outlive the setter.
//
// The usual recording rule only prepends a constant encoded name to a
// sorted aggregation key. A dedicated backing string per sample makes
// hundreds of thousands of small objects for one such rule. strings.Builder
// exposes an immutable prefix, so appending the next row cannot change any
// prior result. Reset drops a full block without recycling its storage.
func NewMetricNameSetter(name string) func(Labels) Labels {
	b := NewBuilder(EmptyLabels())
	standard := func(src Labels) Labels {
		b.Reset(src)
		b.Set(MetricName, name)
		return b.Labels()
	}

	const block = 32 * 1024
	if name == "" || len(name) > block/8 {
		return standard
	}
	prefix := FromStrings(MetricName, name).data
	var buf strings.Builder
	return func(src Labels) Labels {
		// Builder.Reset drops *any* empty value. Other tricky inputs
		// include keys sorting before __name__, duplicate names and a
		// non-leading metric key. Let the existing builder handle them.
		start := 0
		var last string
		for pos := 0; pos < len(src.data); {
			key, next := decodeString(src.data, pos)
			val, end := decodeString(src.data, next)
			if val == "" || key < MetricName || key <= last {
				return standard(src)
			}
			if key == MetricName {
				start = end
			}
			last, pos = key, end
		}
		suffix := src.data[start:]
		n := len(prefix) + len(suffix)
		// Avoid turning one unusually large row into a mostly empty block.
		if n > block/8 {
			return standard(src)
		}
		if buf.Cap()-buf.Len() < n {
			buf.Reset()
			buf.Grow(block)
		}
		offset := buf.Len()
		buf.WriteString(prefix)
		buf.WriteString(suffix)
		return Labels{data: buf.String()[offset:]}
	}
}
