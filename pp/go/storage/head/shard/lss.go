package shard

import (
	"fmt"
	"runtime"
	"sync"

	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
)

// LSS labelset storage for [shard].
type LSS struct {
	input    *cppbridge.LabelSetStorage
	target   *cppbridge.LabelSetStorage
	snapshot *cppbridge.LabelSetSnapshot
	// writes are unlocked because these fields are read only after rotation completes (no concurrent readers).
	dstSrcLsIDsMapping   *cppbridge.IdsMapping
	newToOldLsIDsMapping *cppbridge.IdsMapping
	mappedSnapshot       *cppbridge.LabelSetSnapshot
	locker               sync.RWMutex
	once                 sync.Once
}

// NewLSS init new [LSS].
func NewLSS() *LSS {
	return &LSS{
		input:  cppbridge.NewLssStorage(),
		target: cppbridge.NewQueryableLssStorage(),
	}
}

// AllocatedMemory return size of allocated memory for the target and the input labelset storages
// separately. The input lss is dropped by [LSS.ReleaseIngestionStructures], its memory is 0 then.
func (l *LSS) AllocatedMemory() (target, input uint64) {
	l.locker.RLock()
	target = l.target.AllocatedMemory()
	if l.input != nil {
		input = l.input.AllocatedMemory()
	}
	l.locker.RUnlock()

	return target, input
}

// CopyAddedSeriesTo copy the label sets from the source lss to the destination lss that were added source lss.
func (l *LSS) CopyAddedSeriesTo(destination *LSS) {
	// Capture both inputs together and exclude concurrent atomic accesses to the live bitset.
	l.locker.Lock()
	snapshot := l.getSnapshot()
	bitsetSeries := l.target.BitsetSeries()
	l.locker.Unlock()

	// The post-copy writes to destination.dstSrcLsIDsMapping, l.mappedSnapshot
	// and l.newToOldLsIDsMapping are performed without holding any locker: it is
	// safe because these fields are read only after the rotation completes (by
	// [LSS.FinalizeCopyAndShrink] and [Shard.DstSrcLsIDsMapping] from the
	// post-rotation path).
	destination.dstSrcLsIDsMapping = snapshot.CopyAddedSeries(bitsetSeries, destination.target)
}

// FinalizeCopyAndShrink finalize copy and shrink the lss.
func (l *LSS) FinalizeCopyAndShrink() {
	l.locker.Lock()
	l.target.FinalizeCopyAndShrink(l.mappedSnapshot, l.newToOldLsIDsMapping)
	l.newToOldLsIDsMapping = nil
	l.ResetSnapshot()
	l.locker.Unlock()
}

// FreezeAndCopyAddedSeries freeze the lss by shrink boundary and copy the added series to the destination lss.
func (l *LSS) FreezeAndCopyAddedSeries(destination *LSS, shrinkBoundary uint32) {
	l.locker.Lock()
	snapshot := l.getSnapshot()
	bitsetSeries := l.target.BitsetSeries()
	l.target.SetPendingShrinkBoundary(shrinkBoundary)
	l.locker.Unlock()

	// The post-copy writes to destination.dstSrcLsIDsMapping, l.mappedSnapshot
	// and l.newToOldLsIDsMapping are performed without holding any locker: it is
	// safe because these fields are read only after the rotation completes (by
	// [LSS.FinalizeCopyAndShrink] and [Shard.DstSrcLsIDsMapping] from the
	// post-rotation path).
	destination.dstSrcLsIDsMapping = snapshot.CopyAddedSeries(bitsetSeries, destination.target)
	l.mappedSnapshot = destination.target.CreateLabelSetSnapshot()
	l.newToOldLsIDsMapping = destination.dstSrcLsIDsMapping
}

// GroupSeriesByLabelNames group series by label names.
func (l *LSS) GroupSeriesByLabelNames(seriesIDs, labelNameIDs []uint32) *cppbridge.SeriesGroups {
	l.locker.RLock()
	snapshot := l.getSnapshot()
	l.locker.RUnlock()

	return snapshot.GroupSeriesByLabelNames(seriesIDs, labelNameIDs)
}

// Input returns input lss.
func (l *LSS) Input() *cppbridge.LabelSetStorage {
	return l.input
}

// LabelNameToIDs get label name ids from lss.
func (l *LSS) LabelNameToIDs(names []string, namesIDs []uint32) {
	l.locker.RLock()
	l.target.LabelNameToIDs(names, namesIDs)
	l.locker.RUnlock()
}

// QueryLabelNames add to dedup all the unique label names present in lss in sorted order.
func (l *LSS) QueryLabelNames(
	shardID uint16,
	matchers []model.LabelMatcher,
	dedupAdd func(shardID uint16, snapshot *cppbridge.LabelSetSnapshot, values []string),
) error {
	l.locker.RLock()
	defer l.locker.RUnlock()

	queryLabelNamesResult := l.target.QueryLabelNames(matchers)

	if queryLabelNamesResult.Status() != cppbridge.LSSQueryStatusMatch {
		return fmt.Errorf("no matches on shard: %d", shardID)
	}

	dedupAdd(shardID, l.getSnapshot(), queryLabelNamesResult.Names())
	runtime.KeepAlive(queryLabelNamesResult)

	return nil
}

// QueryLabelValues query labels values to [LSS] and add values to
// the dedup-container that matches the given label matchers.
func (l *LSS) QueryLabelValues(
	shardID uint16,
	name string,
	matchers []model.LabelMatcher,
	dedupAdd func(shardID uint16, snapshot *cppbridge.LabelSetSnapshot, values []string),
) error {
	l.locker.RLock()
	defer l.locker.RUnlock()

	queryLabelValuesResult := l.target.QueryLabelValues(name, matchers)

	if queryLabelValuesResult.Status() != cppbridge.LSSQueryStatusMatch {
		return fmt.Errorf("no matches on shard: %d", shardID)
	}

	dedupAdd(shardID, l.getSnapshot(), queryLabelValuesResult.Values())
	runtime.KeepAlive(queryLabelValuesResult)

	return nil
}

// QuerySelector returns a created selector that matches the given label matchers.
func (l *LSS) QuerySelector(shardID uint16, matchers []model.LabelMatcher) (
	uintptr,
	*cppbridge.LabelSetSnapshot,
	error,
) {
	l.locker.RLock()
	defer l.locker.RUnlock()

	selector, status := l.target.QuerySelector(matchers)
	switch status {
	case cppbridge.LSSQueryStatusMatch:
		return selector, l.getSnapshot(), nil

	case cppbridge.LSSQueryStatusNoMatch:
		return 0, nil, nil

	default:
		return 0, nil, fmt.Errorf(
			"failed to query selector from shard: %d, query status: %d", shardID, status,
		)
	}
}

// QueryStatus get head status from [LSS].
func (l *LSS) QueryStatus(status *cppbridge.HeadStatus, limit int) {
	l.locker.RLock()
	status.FromLSS(l.target, limit)
	l.locker.RUnlock()
}

// ReleaseIngestionStructures releases label set -> ls id hash set of target lss and drops input lss,
// it's only needed while the head accepts data.
// Attention: works only with QueryableEncodingBimap type of LSS. After release lss can't find or add label sets,
// so it's allowed only for read-only lss.
func (l *LSS) ReleaseIngestionStructures() {
	l.locker.Lock()
	l.input = nil
	l.target.ReleaseHashSet()
	l.locker.Unlock()
}

// ReleaseLSIDSet releases sorted ls id set and label set -> ls id hash set of target lss,
// sorting index is built beforehand.
// Attention: works only with QueryableEncodingBimap type of LSS. After release lss can't find or add label sets and
// ls id set is empty, so it's allowed only for read-only lss after chunk recoding and data loading are done.
func (l *LSS) ReleaseLSIDSet() {
	l.locker.Lock()
	l.target.ReleaseLSIDSet()
	l.locker.Unlock()
}

// RLock locks the resource for reading.
func (l *LSS) RLock() {
	l.locker.RLock()
}

// RUnlock unlocks the resource for reading.
func (l *LSS) RUnlock() {
	l.locker.RUnlock()
}

// ResetSnapshot resets the current snapshot. Use only WithLock.
func (l *LSS) ResetSnapshot() {
	l.snapshot = nil
	l.once = sync.Once{}
}

// Target returns main [LSS].
func (l *LSS) Target() *cppbridge.LabelSetStorage {
	return l.target
}

// WithLock calls fn on raws [cppbridge.LabelSetStorage] with write lock.
func (l *LSS) WithLock(fn func(target, input *cppbridge.LabelSetStorage) error) error {
	l.locker.Lock()
	err := fn(l.target, l.input)
	l.locker.Unlock()

	return err
}

// WithRLock calls fn on raws [cppbridge.LabelSetStorage] with read lock.
func (l *LSS) WithRLock(fn func(target, input *cppbridge.LabelSetStorage) error) error {
	l.locker.RLock()
	err := fn(l.target, l.input)
	l.locker.RUnlock()

	return err
}

// getSnapshot return the actual snapshot.
func (l *LSS) getSnapshot() *cppbridge.LabelSetSnapshot {
	l.once.Do(func() {
		l.snapshot = l.target.CreateLabelSetSnapshot()
	})

	return l.snapshot
}
