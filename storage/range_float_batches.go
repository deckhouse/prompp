// Copyright 2026 The Prometheus Authors
// Licensed under the Apache License, Version 2.0 (the "License").

package storage

import (
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

// RangeFloatBatch borrows a completed, float-only range selection until
// Querier.Close. Domain has the same identity contract as InstantFloatBatch.
// Only labels are Go-owned and immutable. Iterator must read this selection's
// fresh values, window bounds and chunk refs, never the previous selection's.
type RangeFloatBatch interface {
	Domain() *byte
	Rows() int
	SeriesID(i int) uint32
	RowLabels(i int) (labels.Labels, error) // Called in increasing row order.
	Iterator(i int, reuse chunkenc.Iterator) chunkenc.Iterator
}

// RangeFloatBatchSet covers the entire set in iteration order, with no
// pending annotations or errors. Building or reading a batch must not move
// the original cursor. Failed label preparation falls back to that cursor.
type RangeFloatBatchSet interface {
	RangeFloatBatches() ([]RangeFloatBatch, bool)
}
