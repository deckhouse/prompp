package cppbridge

import (
	"encoding/binary"
	"runtime"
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

func TestPackedLabelSerializationRejectsMismatchedBuffers(t *testing.T) {
	// Arrange
	const key, value = "key", "value"
	const packedSize = 1 + len(key) + 1 + len(value)
	lss := NewQueryableLssStorage()
	id := lss.FindOrEmplace(model.LabelSetFromMap(map[string]string{key: value})).LabelSetID
	snapshot := lss.CreateLabelSetSnapshot()
	ids := []uint32{id}
	refs := []SeriesRef{{SeriesID: id}}

	for _, writer := range []struct {
		name      string
		serialize func(uint64)
		write     func([]byte, []uint64) bool
	}{
		{
			name:      "IDs",
			serialize: func(size uint64) { snapshot.SerializeSizedLabelSets(ids, size) },
			write: func(data []byte, offsets []uint64) bool {
				return primitivesSnapshotSerializeLabelSets(snapshot.pointer, ids, data, offsets)
			},
		},
		{
			name:      "series references",
			serialize: func(size uint64) { snapshot.serializeSeriesRefLabels(refs, size) },
			write: func(data []byte, offsets []uint64) bool {
				return seriesDataSerializeSeriesRefLabels(snapshot.pointer, refs, data, offsets)
			},
		},
	} {
		t.Run(writer.name, func(t *testing.T) {
			for _, tc := range []struct {
				name string
				size uint64
			}{
				{name: "zero", size: 0},
				{name: "short", size: uint64(packedSize - 1)},
				{name: "long", size: uint64(packedSize + 1)},
			} {
				t.Run(tc.name, func(t *testing.T) {
					require.PanicsWithValue(t, serializedLabelSetSizeMismatch, func() { writer.serialize(tc.size) })
				})
			}

			t.Run("wrong offset count", func(t *testing.T) {
				data := make([]byte, packedSize)
				offsets := []uint64{1}
				ok := writer.write(data, offsets)
				runtime.KeepAlive(snapshot)
				require.False(t, ok)
				require.Equal(t, []uint64{1}, offsets)
			})
		})
	}
}
