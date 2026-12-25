package cppbridge_test

import (
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp/go/cppbridge"
)

func TestHashdexSizeNativeLayout(t *testing.T) {
	// Arrange
	var size cppbridge.HashdexSize

	// Act
	bytes := unsafe.Sizeof(size)
	samplesOffset := unsafe.Offsetof(size.Samples)

	// Assert
	require.Equal(t, uintptr(8), bytes)
	require.Equal(t, uintptr(4), samplesOffset)
}
