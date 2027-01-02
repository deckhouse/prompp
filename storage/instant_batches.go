// Copyright 2026 The Prometheus Authors
// Licensed under the Apache License, Version 2.0 (the "License").

package storage

import (
	"context"

	"github.com/prometheus/prometheus/model/labels"
)

// InstantFloatBatch is an optional borrowed view, valid until Querier.Close.
// Each slot contains a single scalar at or before the requested end. A domain
// must be unique per immutable series-ID mapping (including the shard).
// Holding a domain token must not retain the storage or any native allocation.
// Labels must be Go-owned, immutable, and requested in ascending index order.
type InstantFloatBatch interface {
	Domain() *byte
	Rows() int
	Row(i int) (id uint32, t int64, value float64)
	RowLabels(i int) (labels.Labels, error)
}

// InstantBatchSet may expose a direct view before iteration. On success
// batches cover the entire set in order, with no pending warnings or errors.
// A false return leaves the cursor untouched.
type InstantBatchSet interface {
	InstantBatches() ([]InstantFloatBatch, bool)
}

type instantBatchKey struct{}

// WithInstantBatches lets storage expose a borrowed, single-step view
// when all parents of this selector can consume it.
func WithInstantBatches(ctx context.Context) context.Context {
	return context.WithValue(ctx, instantBatchKey{}, true)
}

// WantsInstantBatches reports whether the caller can consume instant batches.
func WantsInstantBatches(ctx context.Context) bool {
	return ctx != nil && ctx.Value(instantBatchKey{}) == true
}
