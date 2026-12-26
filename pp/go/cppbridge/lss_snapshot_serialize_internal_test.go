package cppbridge

import (
	"encoding/binary"
	"fmt"
	"math"
	"runtime"
	"strconv"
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
			batch, err := snapshot.serializeSizedLabelSets(tc.ids, total)
			require.NoError(t, err)

			// Assert
			require.Equal(t, len(tc.expected), batch.Len())
			for i, want := range tc.expected {
				require.Equal(t, want, batch.At(i))
			}
		})
	}
}

func TestSerializeLabelSetsPrefix(t *testing.T) {
	// Arrange
	const kindLabel = "kind"
	const manyLabels = 1024
	const longNameBytes = 69
	const twoByteVarintValueBytes = 128
	const batchBudget = 8 << 10

	lss := NewQueryableLssStorage()
	shortID := lss.FindOrEmplace(model.NewLabelSetBuilder().Set(kindLabel, "short").Build()).LabelSetID
	emptyID := lss.FindOrEmplace(model.EmptyLabelSet()).LabelSetID
	finalID := lss.FindOrEmplace(model.NewLabelSetBuilder().Set(kindLabel, "final").Build()).LabelSetID

	longValue := strings.Repeat("an oversized value ", 1<<12)
	longID := lss.FindOrEmplace(model.NewLabelSetBuilder().Set(kindLabel, longValue).Build()).LabelSetID

	many := model.NewLabelSetBuilderSize(manyLabels)
	for i := range manyLabels {
		many.Set(fmt.Sprintf("tag_%04d", i), strconv.Itoa(i))
	}

	manyID := lss.FindOrEmplace(many.Build()).LabelSetID
	varintID := lss.FindOrEmplace(model.NewLabelSetBuilder().
		Set(strings.Repeat("k", longNameBytes), strings.Repeat("v", twoByteVarintValueBytes)).
		Build()).LabelSetID
	ids := []uint32{shortID, emptyID, longID, manyID, varintID, finalID}
	snapshot := lss.CreateLabelSetSnapshot()
	bulk, err := snapshot.SerializeLabelSetsPrefix(ids, math.MaxUint64)
	require.NoError(t, err)

	ds := NewDataStorage(false, true)
	for i, id := range ids {
		ds.Encode(id, 1, float64(i+1))
	}

	interval := TimeInterval{MinT: 0, MaxT: 2}
	result := ds.Query(DataStorageQuery{
		StartTimestampMs: interval.MinT,
		EndTimestampMs:   interval.MaxT,
		LabelSetIDs:      ids,
	}, NoDownsampling, nil)
	require.Equal(t, DataStorageQueryStatusSuccess, result.Status)
	t.Cleanup(result.SerializedData.Close)
	recoder, refs := NewSerializedChunkRecoder(result.SerializedData, interval)
	t.Cleanup(recoder.Close)
	chunk := recoder.RecodeNextChunk()
	require.Equal(t, shortID, chunk.SeriesId)
	require.NotEmpty(t, chunk.ChunkData)
	require.Equal(t, len(ids), refs.Len())

	for _, source := range []struct {
		name      string
		serialize func(start, end int, maxBytes uint64) (SerializedLabelSets, error)
	}{
		{
			name: "ids",
			serialize: func(start, end int, maxBytes uint64) (SerializedLabelSets, error) {
				return snapshot.SerializeLabelSetsPrefix(ids[start:end], maxBytes)
			},
		},
		{
			name: "series references",
			serialize: func(start, end int, maxBytes uint64) (SerializedLabelSets, error) {
				return refs.SerializeLabelSetsPrefix(snapshot, start, end, maxBytes)
			},
		},
	} {
		t.Run(source.name, func(t *testing.T) {
			for _, tc := range []struct {
				name      string
				start     int
				end       int
				maxBytes  uint64
				batchLens []int
			}{
				{name: "empty input", start: 1, end: 1, batchLens: []int{0}},
				{name: "empty row fits zero bytes", start: 1, end: 2, batchLens: []int{1}},
				{name: "zero budget still returns one nonempty row", end: 2, batchLens: []int{1}},
				{
					name:      "exact budget includes the following empty row",
					end:       3,
					maxBytes:  uint64(len(bulk.At(0))),
					batchLens: []int{2},
				},
				{
					name:      "defer then serialize oversized rows individually",
					end:       len(ids),
					maxBytes:  batchBudget,
					batchLens: []int{2, 1, 1, 2},
				},
				{
					name:      "split a value length prefix across fragments",
					start:     4,
					end:       5,
					maxBytes:  1 + longNameBytes + 1, // Encoded name and the first byte of the value length.
					batchLens: []int{1},
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					// Act
					batches := make([]SerializedLabelSets, 0, len(tc.batchLens))
					start := tc.start
					for _, want := range tc.batchLens {
						batch, err := source.serialize(start, tc.end, tc.maxBytes)
						require.NoError(t, err)
						require.Equal(t, want, batch.Len())
						batches = append(batches, batch)
						start += batch.Len()
					}

					// Assert: later calls must not overwrite previously returned batches.
					start = tc.start
					for _, batch := range batches {
						for i := range batch.Len() {
							require.Equal(t, bulk.At(start+i), batch.At(i))
						}

						start += batch.Len()
					}
				})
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

	t.Run("oversized row rejects a mismatched size without publishing a batch", func(t *testing.T) {
		for _, size := range []uint64{uint64(packedSize - 1), uint64(packedSize + 1)} {
			// Act
			var cursor serializedLabelSetCursor
			batch, err := snapshot.writeOversizedLabelSet(id, size, uint64(packedSize/2), &cursor)

			// Assert
			require.ErrorIs(t, err, errSerializedLabelSetSizeMismatch)
			require.Equal(t, SerializedLabelSets{}, batch)
		}
	})

	for _, writer := range []struct {
		name           string
		serialize      func(uint64) (SerializedLabelSets, error)
		serializeEmpty func(uint64) (SerializedLabelSets, error)
		write          func([]byte, []uint64) bool
	}{
		{
			name:      "IDs",
			serialize: func(size uint64) (SerializedLabelSets, error) { return snapshot.serializeSizedLabelSets(ids, size) },
			serializeEmpty: func(size uint64) (SerializedLabelSets, error) {
				return snapshot.serializeSizedLabelSets(nil, size)
			},
			write: func(data []byte, offsets []uint64) bool {
				return primitivesSnapshotSerializeLabelSets(snapshot.pointer, ids, data, offsets)
			},
		},
		{
			name:      "series references",
			serialize: func(size uint64) (SerializedLabelSets, error) { return snapshot.serializeSeriesRefLabels(refs, size) },
			serializeEmpty: func(size uint64) (SerializedLabelSets, error) {
				return snapshot.serializeSeriesRefLabels(nil, size)
			},
			write: func(data []byte, offsets []uint64) bool {
				return seriesDataSerializeSeriesRefLabels(snapshot.pointer, refs, data, offsets)
			},
		},
	} {
		t.Run(writer.name, func(t *testing.T) {
			for _, tc := range []struct {
				name string
				size uint64
				err  error
			}{
				{name: "zero", size: 0, err: errSerializedLabelSetSizeMismatch},
				{name: "short", size: uint64(packedSize - 1), err: errSerializedLabelSetSizeMismatch},
				{name: "long", size: uint64(packedSize + 1), err: errSerializedLabelSetSizeMismatch},
				{name: "int overflow", size: math.MaxInt + 1, err: errSerializedLabelSetsTooLarge},
			} {
				t.Run(tc.name, func(t *testing.T) {
					batch, err := writer.serialize(tc.size)
					require.ErrorIs(t, err, tc.err)
					require.Zero(t, batch.Len())
				})
			}

			t.Run("no series with nonzero size", func(t *testing.T) {
				batch, err := writer.serializeEmpty(1)
				require.ErrorIs(t, err, errSerializedLabelSetSizeMismatch)
				require.Zero(t, batch.Len())
			})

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
