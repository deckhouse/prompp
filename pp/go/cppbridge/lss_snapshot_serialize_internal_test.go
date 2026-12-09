package cppbridge

import (
	"encoding/binary"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp/go/model"
)

func TestSerializeLabelSetsWithEmptySets(t *testing.T) {
	// Arrange
	lss := NewQueryableLssStorage()
	shortID := lss.FindOrEmplace(model.LabelSetFromMap(map[string]string{"key": "a"})).LabelSetID
	longValue := strings.Repeat("x", 1<<16)
	longID := lss.FindOrEmplace(model.LabelSetFromMap(map[string]string{"key": longValue})).LabelSetID
	// Prime the LSS symbol stream before inserting the empty set.
	emptyID := lss.FindOrEmplace(model.EmptyLabelSet()).LabelSetID
	snapshot := lss.CreateLabelSetSnapshot()

	encodedLong := string(binary.AppendUvarint([]byte("\x03key"), uint64(len(longValue)))) + longValue
	for _, tc := range []struct {
		name     string
		ids      []uint32
		expected []string
	}{
		{
			name:     "all empty",
			ids:      []uint32{emptyID},
			expected: []string{""},
		},
		{
			name:     "empty between nonempty sets",
			ids:      []uint32{longID, emptyID, shortID},
			expected: []string{encodedLong, "", "\x03key\x01a"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			var total uint64
			for _, data := range tc.expected {
				total += uint64(len(data))
			}

			// Act
			batch := snapshot.SerializeSizedLabelSets(tc.ids, total)

			// Assert
			require.Equal(t, len(tc.expected), batch.Len())
			for i, want := range tc.expected {
				require.Equal(t, want, batch.At(i))
			}
		})
	}
}
