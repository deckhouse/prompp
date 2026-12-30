package promql

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNaturalLabelLess(t *testing.T) {
	t.Parallel()

	// Arrange
	tests := []struct {
		name        string
		left, right string
		want        bool
	}{
		{name: "numeric run", left: "host-2", right: "host-10", want: true},
		{name: "reverse numeric run", left: "host-10", right: "host-2"},
		{name: "second numeric run", left: "10.2.9.2:9090", right: "10.2.9.11:9090", want: true},
		{name: "shorter input", left: "host-2", right: "host-2:9090", want: true},
		{name: "empty left input", left: "", right: "host-2"},
		{name: "empty right input", left: "host-2", right: ""},
		{name: "leading zeroes in a final run", left: "host-09", right: "host-9", want: true},
		{name: "leading zeroes before text", left: "host-09z", right: "host-9a"},
		{name: "overflow falls back to text", left: "host-1000000000000000000000", right: "host-2", want: true},
		{name: "non-ascii digits are text", left: "host-\u0662", right: "host-\u0661\u0660"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := naturalLabelLess(tt.left, tt.right)

			// Assert
			require.Equal(t, tt.want, got)
		})
	}
}
