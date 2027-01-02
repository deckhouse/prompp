//go:build !slicelabels && !dedupelabels

package labels

// SelectedBytesView is equivalent to BytesWithLabels (keep=true) or
// BytesWithoutLabels (keep=false), where names must be sorted. The common
// case of one contiguous span borrows an immutable view from ls. The other
// case returns the selected bytes in scratch and an empty view. The caller
// must copy non-empty scratch before storing it beyond this iteration.
func (ls Labels) SelectedBytesView(scratch []byte, names []string, keep bool) (string, []byte) {
	buf := scratch[:0]
	j, first, end := 0, -1, 0
	for pos := 0; pos < len(ls.data); {
		if j == len(names) {
			if !keep {
				if first < 0 {
					first = pos
				} else if pos != end {
					buf = append(buf, ls.data[first:end]...)
					first = pos
				}
				end = len(ls.data)
			}
			break
		}
		name, next := decodeString(ls.data, pos)
		_, next = decodeString(ls.data, next)
		for j < len(names) && names[j] < name {
			j++
		}
		match := j < len(names) && names[j] == name
		if match == keep {
			if first < 0 {
				first = pos
			} else if pos != end {
				buf = append(buf, ls.data[first:end]...)
				first = pos
			}
			end = next
		}
		if match {
			j++
		}
		pos = next
	}
	if first < 0 {
		return "", buf
	}
	if len(buf) == 0 {
		return ls.data[first:end], buf
	}
	return "", append(buf, ls.data[first:end]...)
}
