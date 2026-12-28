//go:build slicelabels || dedupelabels

package labels

import "sync"

// builderPool reuses scratch space when converting packed labels to another representation.
var builderPool = sync.Pool{
	New: func() any {
		b := NewScratchBuilder(10)
		return &b
	},
}

// FromSerialized reads sorted name/value pairs with unsigned varint length prefixes.
// The input must be valid; returned labels may retain the input string.
func FromSerialized(data string) Labels {
	if data == "" {
		return EmptyLabels()
	}

	builder := builderPool.Get().(*ScratchBuilder)

	for i := 0; i < len(data); {
		nameLen, nameStart := decodeSize(data, i)
		nameEnd := nameStart + nameLen
		valueLen, valueStart := decodeSize(data, nameEnd)
		i = valueStart + valueLen
		builder.Add(data[nameStart:nameEnd], data[valueStart:i])
	}

	result := builder.Labels()
	// Reset alone leaves references to the entire packed buffer in the pooled backing slice.
	clear(builder.add)
	builder.Reset()
	builderPool.Put(builder)

	return result
}
