package querier

import (
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
)

const (
	// labelBatchRows bounds the number of rows in a label batch and the stack scratch space for row IDs.
	labelBatchRows = 64
	// labelBatchBytes bounds the serialized data considered by one native sizing or writing call.
	labelBatchBytes = 16 << 10
)

//
// labelBatchCursor
//

// labelBatchCursor keeps only the current serialized label batch and its position in the shard result.
type labelBatchCursor struct {
	snapshot *cppbridge.LabelSetSnapshot
	batch    cppbridge.SerializedLabelSets
	first    int
	err      error
}

// at decodes the labels at index within a previously loaded batch.
func (c *labelBatchCursor) at(index int) labels.Labels {
	return labels.FromSerialized(c.batch.At(index - c.first))
}

// contains reports whether index belongs to the current batch in forward iteration.
func (c *labelBatchCursor) contains(index int) bool {
	return uint(index-c.first) < uint(c.batch.Len())
}

// loadIDs replaces the current batch with a bounded prefix starting at first.
func (c *labelBatchCursor) loadIDs(ids []uint32, first, end int) {
	c.batch, c.err = c.snapshot.SerializeLabelSetsPrefix(ids, labelBatchBytes)
	c.first = first
	c.releaseSnapshotAtEnd(end)
}

// loadRefs replaces the current batch with a bounded prefix of refs starting at first.
func (c *labelBatchCursor) loadRefs(refs cppbridge.SeriesRefsView, first int) {
	end := refs.Len()
	c.batch, c.err = refs.SerializeLabelSetsPrefix(c.snapshot, first, batchEnd(first, end), labelBatchBytes)
	c.first = first
	c.releaseSnapshotAtEnd(end)
}

// releaseSnapshotAtEnd drops the native snapshot once no more labels can be requested.
func (c *labelBatchCursor) releaseSnapshotAtEnd(end int) {
	if c.err != nil || c.batch.Len() == end-c.first {
		c.snapshot = nil
	}
}

// batchEnd caps a batch by row count before entering the native byte-budget check.
func batchEnd(first, end int) int {
	return first + min(labelBatchRows, end-first)
}
