// Shard - TODO write description on package

package shard

import (
	"errors"
	"fmt"
	"time"

	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard/wal"
)

// Wal the minimum required Wal implementation for a [Shard].
type Wal interface {
	// Close closes the wal segmentWriter.
	Close() error

	// Commit finalize segment from encoder and write to wal.
	Commit() error

	// LongCommit finalize segment from encoder and write to wal,
	// intended for a long-running finalization (e.g. after copying all added series into a new head).
	LongCommit() error

	// CurrentSize returns current wal size.
	CurrentSize() int64

	// Flush flush all contetnt into wal.
	Flush() error

	// IndependentCommit reports whether the wal can be committed without committing the other shards.
	IndependentCommit() bool

	// WrittenSeriesIDSentinel returns written series id sentinel.
	WrittenSeriesIDSentinel() uint32

	// Sync commits the current contents of the [Wal].
	Sync() error

	// Write append the incoming inner series to wal encoder.
	Write(innerSeriesSlice []cppbridge.InnerSeries) (bool, error)
}

//
// Shard
//

// Shard bridge to labelset storage, data storage and wal.
type Shard struct {
	lss                 *LSS
	dataStorage         *DataStorage
	unloadedDataStorage *UnloadedDataStorage
	pinnedSeriesStorage *PinnedSeriesStorage
	loadAndQueryTask    *LoadAndQuerySeriesDataTask
	wal                 Wal
	id                  uint16
}

// NewShard init new [Shard].
func NewShard(
	lss *LSS,
	dataStorage *DataStorage,
	unloadedDataStorage *UnloadedDataStorage,
	pinnedSeriesStorage *PinnedSeriesStorage,
	wal Wal,
	shardID uint16,
) *Shard {
	return &Shard{
		id:                  shardID,
		lss:                 lss,
		dataStorage:         dataStorage,
		unloadedDataStorage: unloadedDataStorage,
		pinnedSeriesStorage: pinnedSeriesStorage,
		loadAndQueryTask:    &LoadAndQuerySeriesDataTask{},
		wal:                 wal,
	}
}

// AppendInnerSeriesSlice add InnerSeries to [DataStorage].
func (s *Shard) AppendInnerSeriesSlice(innerSeriesSlice []cppbridge.InnerSeries) {
	s.dataStorage.AppendInnerSeriesSlice(innerSeriesSlice)
}

// Close closes the wal segmentWriter.
func (s *Shard) Close() error {
	err := s.wal.Close()

	if s.unloadedDataStorage != nil {
		err = errors.Join(err, s.unloadedDataStorage.Close())
	}

	if s.pinnedSeriesStorage != nil {
		err = errors.Join(err, s.pinnedSeriesStorage.Close())
	}

	return err
}

// CloseWal closes the WAL and swaps it for [wal.ClosedWal]. After this call
// all Wal* methods on the shard are safe to call: WalCommit/WalFlush/WalSync
// and WalWrite return [wal.ErrWalClosed], WalCurrentSize returns 0, and
// CloseWal itself becomes a no-op. CloseWal is idempotent.
//
// The wal field is mutated without synchronization, so callers must ensure
// that no other goroutine reads or writes the WAL while CloseWal runs. In
// practice the rotator calls CloseWal while the head is still !IsReadOnly()
// and has already been swapped out of the active slot, which is sufficient
// to exclude all known readers (writers, Persistener, MetricsUpdater).
func (s *Shard) CloseWal() error {
	if _, ok := s.wal.(wal.ClosedWal); ok {
		return nil
	}

	err := s.wal.Close()
	s.wal = wal.ClosedWal{}

	return err
}

// DSAllocatedMemory return size of allocated memory for [DataStorage].
func (s *Shard) DSAllocatedMemory() uint64 {
	return s.dataStorage.AllocatedMemory()
}

// DataStorage returns shard [DataStorage].
func (s *Shard) DataStorage() *DataStorage {
	return s.dataStorage
}

// LSS returns shard labelset storage [LSS].
func (s *Shard) LSS() *LSS {
	return s.lss
}

// LSSAllocatedMemory return size of allocated memory for the target and the input labelset
// storages separately.
func (s *Shard) LSSAllocatedMemory() (target, input uint64) {
	return s.lss.AllocatedMemory()
}

// LSSWithLock calls fn on raws [cppbridge.LabelSetStorage] with write lock.
func (s *Shard) LSSWithLock(fn func(target, input *cppbridge.LabelSetStorage) error) error {
	return s.lss.WithLock(fn)
}

// LSSWithRLock calls fn on raws [cppbridge.LabelSetStorage] with read lock.
func (s *Shard) LSSWithRLock(fn func(target, input *cppbridge.LabelSetStorage) error) error {
	return s.lss.WithRLock(fn)
}

// LSSReleaseIngestionStructures releases label set -> ls id hash set of lss and drops input lss.
// Attention: works only with QueryableEncodingBimap type of LSS. After release lss can't find or add label sets,
// so it's allowed only for read-only lss.
func (s *Shard) LSSReleaseIngestionStructures() {
	s.lss.ReleaseIngestionStructures()
}

// LSSReleaseLSIDSet releases sorted ls id set and label set -> ls id hash set of lss,
// sorting index is built beforehand.
// Attention: works only with QueryableEncodingBimap type of LSS. After release lss can't find or add label sets and
// ls id set is empty, so it's allowed only for read-only lss after chunk recoding and data loading are done.
func (s *Shard) LSSReleaseLSIDSet() {
	s.lss.ReleaseLSIDSet()
}

// LSSResetSnapshot resets the current snapshot. Use only WithLock.
func (s *Shard) LSSResetSnapshot() {
	s.lss.ResetSnapshot()
}

// MergeOutOfOrderChunks merge chunks with out of order data chunks in [DataStorage].
func (s *Shard) MergeOutOfOrderChunks() {
	s.dataStorage.MergeOutOfOrderChunks()
}

// ShardID returns the shard ID.
func (s *Shard) ShardID() uint16 {
	return s.id
}

// WalCommit finalize segment from encoder and write to wal.
func (s *Shard) WalCommit() error {
	return s.wal.Commit()
}

// WalLongCommit finalize segment from encoder and write to wal,
// intended for a long-running finalization (e.g. after copying all added series into a new head).
func (s *Shard) WalLongCommit() error {
	return s.wal.LongCommit()
}

// WalCurrentSize returns current [Wal] size.
func (s *Shard) WalCurrentSize() int64 {
	return s.wal.CurrentSize()
}

// WalFlush flush all contetnt into wal.
func (s *Shard) WalFlush() error {
	return s.wal.Flush()
}

// WalIndependentCommit reports whether the [Wal] can be committed without committing the other shards.
func (s *Shard) WalIndependentCommit() bool {
	return s.wal.IndependentCommit()
}

// WalSync commits the current contents of the [Wal].
func (s *Shard) WalSync() error {
	return s.wal.Sync()
}

// WalWrite append the incoming inner series to wal encoder.
func (s *Shard) WalWrite(innerSeriesSlice []cppbridge.InnerSeries) (bool, error) {
	return s.wal.Write(innerSeriesSlice)
}

// TimeInterval get time interval from [DataStorage].
func (s *Shard) TimeInterval(invalidateCache bool) cppbridge.TimeInterval {
	return s.dataStorage.TimeInterval(invalidateCache)
}

// UnloadedDataStorage get unloaded data storage.
func (s *Shard) UnloadedDataStorage() *UnloadedDataStorage {
	return s.unloadedDataStorage
}

// PinnedSeriesStorage get pinned series storage.
func (s *Shard) PinnedSeriesStorage() *PinnedSeriesStorage {
	return s.pinnedSeriesStorage
}

// LoadAndQuerySeriesDataTask get load and query series data task.
func (s *Shard) LoadAndQuerySeriesDataTask() *LoadAndQuerySeriesDataTask {
	return s.loadAndQueryTask
}

// UnloadUnusedSeriesData unload unused series data.
func (s *Shard) UnloadUnusedSeriesData() error {
	if s.UnloadedDataStorage() == nil {
		return nil
	}

	unloader := s.DataStorage().CreateUnusedSeriesDataUnloader()

	var snapshot, pinnedSeries []byte
	_ = s.DataStorage().WithRLock(func(*cppbridge.DataStorage) error {
		snapshot = unloader.CreateSnapshot()
		return nil
	})

	header, err := s.UnloadedDataStorage().WriteSnapshot(snapshot)
	if err != nil {
		return fmt.Errorf("unable to write unloaded series data snapshot: %w", err)
	}

	_ = s.DataStorage().WithLock(func(*cppbridge.DataStorage) error {
		s.UnloadedDataStorage().WriteIndex(header)
		unloader.Unload()
		// Queries pin series atomically under the shared lock. Serializing
		// the bitmap copies raw words, so take that copy under the existing
		// exclusive commit lock. Keep both file writes outside this lock.
		pinnedSeries = s.DataStorage().GetPinnedSeriesBitset()
		return nil
	})

	if err = s.PinnedSeriesStorage().Write(pinnedSeries, time.Now().UnixMilli()); err != nil {
		return fmt.Errorf("unable to write pinned series data: %w", err)
	}

	return nil
}

// LoadAndQuerySeriesData completes the shard's deferred queries only after all
// snapshots load successfully. On failure it discards the queries without
// writing to their outputs before the task can report the error.
func (s *Shard) LoadAndQuerySeriesData() (err error) {
	var queriers []uintptr
	s.loadAndQueryTask.Release(func(q []uintptr) {
		queriers = q
		err = s.DataStorage().WithLock(func(*cppbridge.DataStorage) error {
			loader := s.DataStorage().CreateLoader(queriers)
			return s.UnloadedDataStorage().ForEachSnapshot(loader.Load)
		})
	})
	if err != nil {
		cppbridge.DiscardDataStorageQueries(queriers)

		return err
	}

	s.DataStorage().QueryFinal(queriers)

	return nil
}

// DstSrcLsIDsMapping return ids mapping after lss copying.
// Note: writes are unlocked because these fields are read only after rotation completes (no concurrent readers).
func (s *Shard) DstSrcLsIDsMapping() *cppbridge.IdsMapping {
	return s.lss.dstSrcLsIDsMapping
}

//
// PerGoroutineShard
//

// PerGoroutineShard wrapper of shard with [PerGoroutineRelabeler] for goroutines.
type PerGoroutineShard struct {
	relabeler *cppbridge.PerGoroutineRelabeler
	*Shard
}

// NewPerGoroutineShard init new [PerGoroutineShard].
func NewPerGoroutineShard[TWal Wal](s *Shard, numberOfShards uint16) *PerGoroutineShard {
	return &PerGoroutineShard{
		relabeler: cppbridge.NewPerGoroutineRelabeler(numberOfShards, s.ShardID()),
		Shard:     s,
	}
}

// Relabeler returns relabeler for shard goroutines.
func (s *PerGoroutineShard) Relabeler() *cppbridge.PerGoroutineRelabeler {
	return s.relabeler
}

//
// CopyAddedSeries
//

// CopyAddedSeries copy the label sets from the source lss to the destination lss that were added source lss.
func CopyAddedSeries(source, destination *Shard) {
	source.lss.CopyAddedSeriesTo(destination.lss)
}

// CopyLSSWithShrink freeze the lss by shrink boundary and copy the added series to the destination lss.
// Finalize copy and shrink the lss.
func CopyLSSWithShrink(source, destination *Shard) {
	source.lss.FreezeAndCopyAddedSeries(destination.lss, source.wal.WrittenSeriesIDSentinel())
	source.lss.FinalizeCopyAndShrink()
}
