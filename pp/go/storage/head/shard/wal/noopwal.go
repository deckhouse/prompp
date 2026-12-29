package wal

import (
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard/wal/size"
)

// NoopWal no operation write-ahead log for [Shard].
type NoopWal struct{}

// NewNoopWal init new [NoopWal].
func NewNoopWal() NoopWal {
	return NoopWal{}
}

// Close implementation of [NoopWal], do nothing.
func (NoopWal) Close() error {
	return nil
}

// Commit implementation of [NoopWal], do nothing.
func (NoopWal) Commit() error {
	return nil
}

// LongCommit implementation of [NoopWal], do nothing.
func (NoopWal) LongCommit() error {
	return nil
}

// SizeCounter returns nil because [NoopWal] has no WAL file.
func (NoopWal) SizeCounter() *size.Counter {
	return nil
}

// IndependentCommit implementation of [NoopWal], always returns false.
func (NoopWal) IndependentCommit() bool {
	return false
}

// Flush implementation of [NoopWal], do nothing.
func (NoopWal) Flush() error {
	return nil
}

// WrittenSeriesIDSentinel implementation of [NoopWal], do nothing.
func (NoopWal) WrittenSeriesIDSentinel() uint32 {
	return 0
}

// Sync implementation of [NoopWal], do nothing.
func (NoopWal) Sync() error {
	return nil
}

// Write implementation of [NoopWal], do nothing.
func (NoopWal) Write([]cppbridge.InnerSeries) (bool, error) {
	return false, nil
}
