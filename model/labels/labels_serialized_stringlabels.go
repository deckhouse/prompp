//go:build !slicelabels && !dedupelabels

package labels

// FromSerialized wraps sorted name/value pairs with unsigned varint length prefixes.
// The input must be valid; the returned labels retain it without copying.
func FromSerialized(data string) Labels {
	return Labels{data: data}
}
