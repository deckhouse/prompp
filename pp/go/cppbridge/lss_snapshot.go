package cppbridge

import (
	"errors"
	"math"
	"runtime"
	"unsafe"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// maxLabelSetWriteStepBytes caps the copy work of a single fastcgo step for an oversized label set.
const maxLabelSetWriteStepBytes = 64 << 10

var (
	// errSerializedLabelSetSizeMismatch reports a mismatch between the measured and written label batch.
	errSerializedLabelSetSizeMismatch = errors.New("cppbridge: serialized label set buffer size mismatch")
	// errSerializedLabelSetsTooLarge reports a packed byte size that cannot be represented as a Go slice length.
	errSerializedLabelSetsTooLarge = errors.New("cppbridge: serialized label sets exceed maximum Go buffer size")
)

var (
	snapshotCreate = promauto.NewCounter(
		prometheus.CounterOpts{
			Name: "prompp_cppbridge_snapshot_create_count",
			Help: "Current number of created snapshots.",
		},
	)

	snapshotFinalize = promauto.NewCounter(
		prometheus.CounterOpts{
			Name: "prompp_cppbridge_snapshot_finalize_count",
			Help: "Current number of finalized snapshots.",
		},
	)
)

// gcDestroyDetector for field for the GC to destroy the structure.
var gcDestroyDetector uint64

// serializedLabelSetCursor holds an opaque native cursor with references into the immutable snapshot.
// It must match the storage size and alignment checked by the native LabelSetCursor.
type serializedLabelSetCursor [12]uint64

// serializedLabelSetPrefixSize holds either the exact size of count rows or
// a partial first row size when count is zero.
type serializedLabelSetPrefixSize struct {
	count int
	bytes uint64
}

// serializedLabelSetWriteStep mirrors the arguments to the native writer for one fragment.
// A nonzero snapshot resets the cursor; the destination is only borrowed for the duration of the call.
type serializedLabelSetWriteStep struct {
	snapshot uintptr
	data     []byte
	id       uint32
	isLast   bool
}

//
// LabelSetSnapshot
//

// LabelDomain identifies the immutable ID-to-label assignment. A new snapshot
// gets a new token. This is NOT a version of the postings or sample values.
func (lss *LabelSetSnapshot) LabelDomain() *byte { return lss.labelDomain }

// LabelSetSnapshot pins the native decoding tables for active readers.
// A label-only view cannot be promoted in place when an ordered query arrives.
type LabelSetSnapshot struct {
	unsortedOnly      bool
	labelDomain       *byte
	pointer           uintptr
	gcDestroyDetector *uint64 // field for the GC to destroy the structure.
}

// newLabelSetSnapshot init new LabelSetSnapshot.
func newLabelSetSnapshot(snapshotPtr uintptr) *LabelSetSnapshot {
	// Layouts may outlive this snapshot. A live *byte keeps its identity
	// unique without retaining the native tables. A raw native address can
	// be recycled after finalization, and Go may give distinct zero-sized
	// objects the same address. Either could turn a new ID into a false hit.
	lsst := &LabelSetSnapshot{labelDomain: new(byte), pointer: snapshotPtr, gcDestroyDetector: &gcDestroyDetector}
	runtime.SetFinalizer(lsst, func(l *LabelSetSnapshot) {
		primitivesSnapshotDtor(l.pointer)

		snapshotFinalize.Inc()
	})

	snapshotCreate.Inc()

	return lsst
}

// Pointer return c-pointer.
func (lss *LabelSetSnapshot) Pointer() uintptr {
	return lss.pointer
}

// RangeLabelSet serialize to slice labels from snapshot and calls f on each label.
func (lss *LabelSetSnapshot) RangeLabelSet(lsID uint32, do func(l Label) error) error {
	labelSet := labelSetSerializeFromSnapshot(lss.pointer, lsID)
	for i := range labelSet {
		if err := do(labelSet[i]); err != nil {
			labelSetFree(labelSet)
			return err
		}
	}
	runtime.KeepAlive(lss)
	labelSetFree(labelSet)

	return nil
}

// Query returns the matches for selector. The caller must close the result.
// With sortSeries the ids are ordered by label sets; otherwise they stay in ascending series id order.
func (lss *LabelSetSnapshot) Query(selector uintptr, sortSeries bool) *LSSQueryResult {
	// A selector is a one-shot native allocation. Consume it even on
	// invalid use, but never dereference a missing rank table.
	if sortSeries && lss.unsortedOnly {
		matches, _ := primitivesSnapshotQuery(lss.pointer, selector, false)
		runtime.KeepAlive(lss)
		return newLSSQueryResult(matches, LSSQueryStatusMissingSortIndex)
	}
	result := newLSSQueryResult(primitivesSnapshotQuery(lss.pointer, selector, sortSeries))
	runtime.KeepAlive(lss)
	return result
}

// SeriesGroups group series by label names.
type SeriesGroups struct {
	Groups [][]uint32
}

// GroupSeriesByLabelNames group series by label names.
func (lss *LabelSetSnapshot) GroupSeriesByLabelNames(seriesIDs, labelNameIDs []uint32) *SeriesGroups {
	result := &SeriesGroups{
		Groups: primitivesGroupSeriesByLabelNames(lss.pointer, seriesIDs, labelNameIDs),
	}
	runtime.SetFinalizer(result, func(result *SeriesGroups) {
		primitivesGroupSeriesByLabelNamesFree(result.Groups)
	})

	runtime.KeepAlive(lss)
	return result
}

type IdsMapping struct {
	pointer           uintptr
	gcDestroyDetector *uint64
}

func (m *IdsMapping) IsEmpty() bool {
	return m.pointer == uintptr(0)
}

// CopyAddedSeries copy the label sets from the source lss to the destination lss
// that were added source lss.
func (lss *LabelSetSnapshot) CopyAddedSeries(bitsetSeries *BitsetSeries, destination *LabelSetStorage) *IdsMapping {
	if lss.unsortedOnly {
		panic("cppbridge: copying series requires a full label-set snapshot")
	}
	idsMapping := &IdsMapping{
		pointer:           primitivesSnapshotLSSCopyAddedSeries(lss.pointer, bitsetSeries.pointer, destination.pointer),
		gcDestroyDetector: &gcDestroyDetector,
	}
	runtime.SetFinalizer(idsMapping, func(idsMapping *IdsMapping) {
		primitivesFreeLsIdsMapping(idsMapping.pointer)
	})

	runtime.KeepAlive(lss)
	runtime.KeepAlive(bitsetSeries)
	runtime.KeepAlive(destination)

	return idsMapping
}

// SerializeLabelSetsPrefix returns the longest prefix fitting maxBytes, or only the first set if that set exceeds it.
// The caller bounds the number of IDs independently. IDs must belong to this snapshot and remain valid until return.
// The returned batch is Go-owned and does not retain the IDs or snapshot.
func (lss *LabelSetSnapshot) SerializeLabelSetsPrefix(ids []uint32, maxBytes uint64) (SerializedLabelSets, error) {
	if len(ids) == 0 {
		return SerializedLabelSets{}, nil
	}

	var cursor serializedLabelSetCursor
	prefix := primitivesSnapshotLabelSetsPrefixSize(lss.pointer, ids, maxBytes, &cursor)
	runtime.KeepAlive(lss)
	runtime.KeepAlive(ids)
	runtime.KeepAlive(&cursor)

	if prefix.count != 0 {
		return lss.serializeSizedLabelSets(ids[:prefix.count], prefix.bytes)
	}

	return lss.serializeOversizedLabelSet(ids[0], prefix.bytes, maxBytes, &cursor)
}

// serializeSizedLabelSets writes label sets in the order of ids using their exact packed byte size.
// The size must have been calculated for those IDs on this snapshot, and the IDs must remain valid during the call.
// The returned batch is Go-owned and does not retain the IDs or snapshot.
// It returns an error if size is not exact or does not fit in an int.
func (lss *LabelSetSnapshot) serializeSizedLabelSets(ids []uint32, size uint64) (SerializedLabelSets, error) {
	if len(ids) == 0 {
		if size != 0 {
			return SerializedLabelSets{}, errSerializedLabelSetSizeMismatch
		}

		return SerializedLabelSets{}, nil
	}

	data, offsets, err := allocateSerializedLabelSetBuffers(size, len(ids))
	if err != nil {
		return SerializedLabelSets{}, err
	}

	written := primitivesSnapshotSerializeLabelSets(lss.pointer, ids, data, offsets)
	runtime.KeepAlive(lss)
	runtime.KeepAlive(ids)
	runtime.KeepAlive(data)
	runtime.KeepAlive(offsets)

	if !written {
		return SerializedLabelSets{}, errSerializedLabelSetSizeMismatch
	}

	return freezeSerializedLabelSets(data, offsets), nil
}

// serializeOversizedLabelSet finishes sizing the first set from the cursor left by the prefix scan.
// It then writes the set in bounded steps into a single Go-owned buffer.
func (lss *LabelSetSnapshot) serializeOversizedLabelSet(
	id uint32,
	size, maxBytes uint64,
	cursor *serializedLabelSetCursor,
) (SerializedLabelSets, error) {
	for {
		added, hasMore := primitivesSnapshotLabelSetSizeStep(cursor)
		runtime.KeepAlive(lss)
		runtime.KeepAlive(cursor)

		if size > math.MaxInt || added > math.MaxInt-size {
			return SerializedLabelSets{}, errSerializedLabelSetsTooLarge
		}

		size += added

		if !hasMore {
			break
		}
	}

	return lss.writeOversizedLabelSet(id, size, maxBytes, cursor)
}

// serializeSeriesRefLabels writes label sets in the order of the [SeriesRef] values, without copying their IDs.
// The size must be the exact encoded size of those label sets on this snapshot, and refs must remain valid during the call.
// The returned batch is Go-owned and does not retain the refs or snapshot.
func (lss *LabelSetSnapshot) serializeSeriesRefLabels(refs []SeriesRef, size uint64) (SerializedLabelSets, error) {
	if len(refs) == 0 {
		if size != 0 {
			return SerializedLabelSets{}, errSerializedLabelSetSizeMismatch
		}

		return SerializedLabelSets{}, nil
	}

	data, offsets, err := allocateSerializedLabelSetBuffers(size, len(refs))
	if err != nil {
		return SerializedLabelSets{}, err
	}

	written := seriesDataSerializeSeriesRefLabels(lss.pointer, refs, data, offsets)
	runtime.KeepAlive(lss)
	runtime.KeepAlive(refs)
	runtime.KeepAlive(data)
	runtime.KeepAlive(offsets)

	if !written {
		return SerializedLabelSets{}, errSerializedLabelSetSizeMismatch
	}

	return freezeSerializedLabelSets(data, offsets), nil
}

// writeOversizedLabelSet restarts the cursor at the beginning of the set and writes it in bounded fragments.
// It returns the fragments as one serialized set without copying the output.
func (lss *LabelSetSnapshot) writeOversizedLabelSet(
	id uint32,
	size, maxBytes uint64,
	cursor *serializedLabelSetCursor,
) (SerializedLabelSets, error) {
	data, offsets, err := allocateSerializedLabelSetBuffers(size, 1)
	if err != nil {
		return SerializedLabelSets{}, err
	}

	// A zero byte budget still has to make progress on the oversized first row.
	stepBytes := int(min(max(1, maxBytes), maxLabelSetWriteStepBytes))
	step := serializedLabelSetWriteStep{snapshot: lss.pointer, id: id}

	for start := 0; ; {
		end := start + min(stepBytes, len(data)-start)
		step.data = data[start:end]
		step.isLast = end == len(data)
		written := primitivesSnapshotWriteLabelSetStep(step, cursor)
		runtime.KeepAlive(lss)
		runtime.KeepAlive(data)
		runtime.KeepAlive(cursor)

		if !written {
			return SerializedLabelSets{}, errSerializedLabelSetSizeMismatch
		}

		if step.isLast {
			break
		}

		step.snapshot = 0
		start = end
	}

	offsets[1] = size

	return freezeSerializedLabelSets(data, offsets), nil
}

// SerializedLabelSets holds an immutable, Go-owned batch of encoded label sets.
// Its zero value is an empty batch.
type SerializedLabelSets struct {
	data    string
	offsets []uint64
}

// At returns the encoded label set at index. An empty label set returns an empty string.
func (s SerializedLabelSets) At(index int) string {
	return s.data[s.offsets[index]:s.offsets[index+1]]
}

// Len returns the number of encoded label sets in the batch.
func (s SerializedLabelSets) Len() int {
	return max(0, len(s.offsets)-1)
}

//
// LSSQueryResult
//

// LSSQueryResult owns the native series ID buffer returned by [LabelSetSnapshot.Query].
// It must not be copied.
type LSSQueryResult struct {
	matches []uint32 // C-allocated.
	status  uint32
}

// newLSSQueryResult wraps the native result, freeing the buffer immediately on non-matches.
func newLSSQueryResult(matches []uint32, status uint32) *LSSQueryResult {
	lqr := &LSSQueryResult{matches: matches, status: status}

	if status != LSSQueryStatusMatch {
		lqr.Close()
	}

	return lqr
}

// Close frees the native series ID buffer and invalidates its borrowed slice.
// Subsequent calls are no-ops.
func (r *LSSQueryResult) Close() {
	if r.matches == nil {
		return
	}

	primitivesLabelSetMatchesFree(r)
	r.matches = nil
}

func (r *LSSQueryResult) IndexOf(seriesID uint32) int {
	for i, match := range r.matches {
		if match == seriesID {
			return i
		}
	}
	return -1
}

// IDs returns the series IDs, borrowed until [LSSQueryResult.Close].
func (r *LSSQueryResult) IDs() []uint32 {
	return r.matches
}

// Len of result.
func (r *LSSQueryResult) Len() int {
	return len(r.matches)
}

// Status query execution.
func (r *LSSQueryResult) Status() uint32 {
	return r.status
}

// allocateSerializedLabelSetBuffers allocates size bytes and seriesCount+1 offsets for a packed label batch.
// The extra offset holds the end of the last set. The function returns an error if size does not fit in an int.
func allocateSerializedLabelSetBuffers(size uint64, seriesCount int) (data []byte, offsets []uint64, err error) {
	if size > math.MaxInt {
		return nil, nil, errSerializedLabelSetsTooLarge
	}

	return make([]byte, int(size)), make([]uint64, seriesCount+1), nil
}

// freezeSerializedLabelSets wraps successfully filled buffers as an immutable [SerializedLabelSets] without copying.
// The caller must not modify either buffer after this call.
func freezeSerializedLabelSets(data []byte, offsets []uint64) SerializedLabelSets {
	return SerializedLabelSets{
		data:    unsafe.String(unsafe.SliceData(data), len(data)), // #nosec G103 // it's meant to be that way
		offsets: offsets,
	}
}
