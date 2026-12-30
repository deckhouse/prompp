package promql

import "strconv"

// naturalLabelLess compares label values by alternating runs of ASCII digits and other bytes.
func naturalLabelLess(left, right string) bool {
	for left != "" && right != "" {
		leftEnd, leftNumeric := naturalSortChunk(left)
		rightEnd, rightNumeric := naturalSortChunk(right)
		a, b := left[:leftEnd], right[:rightEnd]

		if a != b {
			if !leftNumeric || !rightNumeric {
				return a < b
			}

			x, errX := strconv.Atoi(a)
			y, errY := strconv.Atoi(b)
			if errX != nil || errY != nil {
				return a < b
			}

			if x != y {
				return x < y
			}
		}

		left, right = left[leftEnd:], right[rightEnd:]
		// Preserve the legacy prefix ordering even when the last runs are numerically equal.
		if left == "" {
			return true
		}
	}

	return false
}

func naturalSortChunk(s string) (int, bool) {
	numeric := isASCIIDigit(s[0])
	i := 1
	for i < len(s) && isASCIIDigit(s[i]) == numeric {
		i++
	}

	return i, numeric
}

func isASCIIDigit(c byte) bool {
	return c >= '0' && c <= '9'
}
