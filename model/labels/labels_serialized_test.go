package labels

import (
	"encoding/binary"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFromSerialized(t *testing.T) {
	t.Parallel()

	// Arrange
	longValue := strings.Repeat("xyz", 23_000)
	encode := func(value string) string {
		var data []byte
		for _, field := range []string{"empty", "", "long", value} {
			data = binary.AppendUvarint(data, uint64(len(field)))
			data = append(data, field...)
		}

		return string(data)
	}

	// Act
	packed := "x" + encode(longValue)
	first := FromSerialized(packed[1:])
	retained := first.Get("long")
	second := FromSerialized(encode("replacement"))
	runtime.GC()
	runtime.GC()

	// Assert
	require.True(t, Equal(FromStrings("empty", "", "long", longValue), first))
	require.Equal(t, longValue, retained)
	require.True(t, Equal(FromStrings("empty", "", "long", "replacement"), second))
	require.Positive(t, Compare(first, second))
	require.True(t, FromSerialized("").IsEmpty())
}
