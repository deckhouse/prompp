package cppbridge

import (
	"runtime"
	"slices"
	"sync/atomic"
	"unsafe"
)

// DataStorage is Go wrapper around series_data::Data_storage.
type DataStorage struct {
	dataStorage       uintptr
	gcDestroyDetector *uint64
	timeInterval      atomic.Pointer[TimeInterval]
}

// NewDataStorage - constructor.
func NewDataStorage(collectMetrics, useArenas bool) *DataStorage {
	ds := &DataStorage{
		dataStorage:       seriesDataDataStorageCtor(collectMetrics, useArenas),
		gcDestroyDetector: &gcDestroyDetector,
		timeInterval:      atomic.Pointer[TimeInterval]{},
	}
	ds.timeInterval.Store(newInvalidTimeIntervalPtr())

	runtime.SetFinalizer(ds, func(ds *DataStorage) {
		seriesDataDataStorageDtor(ds.dataStorage)
	})

	return ds
}

// NonEmptyQuants returns the sorted start timestamps of the quantDuration-aligned quants that hold at least
// one sample, the unloaded and the outdated samples included.
func (ds *DataStorage) NonEmptyQuants(quantDuration int64) []int64 {
	cppQuants := seriesDataDataStorageNonEmptyQuants(ds.dataStorage, quantDuration)
	runtime.KeepAlive(ds)

	quants := slices.Clone(cppQuants)
	freeBytes(*(*[]byte)(unsafe.Pointer(&cppQuants))) // #nosec G103 // it's meant to be that way

	return quants
}

// TimeInterval returns the timestamp bounds of the stored data, [NewInvalidTimeInterval] if there is none.
//
// The bounds are cached: computing them from the storage walks every series and decodes the first
// timestamp of each. [DataStorage.EncodeInnerSeriesSlice] keeps the cache up to date, so a storage that is
// only appended to never needs a rescan.
//
// The cache of a storage filled through [HeadWalDecoder.DecodeToDataStorage], which does not maintain it,
// must be primed with invalidateCache before the first append: an invalid cache is indistinguishable from
// the cache of an empty storage, and extending it with the bounds of one appended batch would report the
// restored data as absent.
func (ds *DataStorage) TimeInterval(invalidateCache bool) TimeInterval {
	if invalidateCache || ds.timeInterval.Load().IsInvalid() {
		timeInterval := seriesDataDataStorageTimeInterval(ds.dataStorage)
		ds.timeInterval.Store(&timeInterval)
		runtime.KeepAlive(ds)
	}

	return *ds.timeInterval.Load()
}

// extendTimeInterval widens the cached time interval to cover interval. The bounds of the data
// only ever grow, so the cache is never narrowed.
func (ds *DataStorage) extendTimeInterval(interval TimeInterval) {
	if interval.IsInvalid() {
		return
	}

	for {
		cached := ds.timeInterval.Load()
		minT := min(cached.MinT, interval.MinT)
		maxT := max(cached.MaxT, interval.MaxT)

		// Return before taking the address of an interval, so the common case of an append that widens
		// nothing does not move one to the heap.
		if minT == cached.MinT && maxT == cached.MaxT {
			return
		}

		if ds.timeInterval.CompareAndSwap(cached, &TimeInterval{MinT: minT, MaxT: maxT}) {
			return
		}
	}
}

func (ds *DataStorage) GetPinnedSeriesBitset() []byte {
	size := seriesDataDataStoragePinnedSeriesBitsetSize(ds.dataStorage)
	bitset := seriesDataDataStoragePinnedSeriesBitset(ds.dataStorage, make([]byte, 0, size))
	runtime.KeepAlive(ds)
	return bitset
}

func (ds *DataStorage) SetPinnedSeriesBitset(bitset []byte) bool {
	result := seriesDataDataStoragePinnedSeriesSetBitset(ds.dataStorage, bitset)
	runtime.KeepAlive(ds)
	return result
}

func (ds *DataStorage) Pointer() uintptr {
	return ds.dataStorage
}

func (ds *DataStorage) AllocatedMemory() uint64 {
	res := seriesDataDataStorageAllocatedMemory(ds.dataStorage)
	runtime.KeepAlive(ds)
	return res
}

// Encode encodes single triplet into the data storage.
func (ds *DataStorage) Encode(seriesID uint32, timestamp int64, value float64) {
	seriesDataEncoderEncode(ds.dataStorage, seriesID, timestamp, value)
	runtime.KeepAlive(ds)
}

// EncodeInnerSeriesSlice encodes InnerSeries slice produced by relabeler into the data storage
// and keeps the cached time interval in sync with the appended samples.
func (ds *DataStorage) EncodeInnerSeriesSlice(innerSeriesSlice []InnerSeries) {
	seriesDataEncoderEncodeInnerSeriesSlice(ds.dataStorage, innerSeriesSlice)
	runtime.KeepAlive(ds)

	appended := NewInvalidTimeInterval()
	for i := range innerSeriesSlice {
		interval := innerSeriesSlice[i].TimeInterval()
		appended.MinT = min(appended.MinT, interval.MinT)
		appended.MaxT = max(appended.MaxT, interval.MaxT)
	}

	ds.extendTimeInterval(appended)
}

// MergeOutOfOrderChunks merges out of order chunks in the data storage.
func (ds *DataStorage) MergeOutOfOrderChunks() {
	seriesDataEncoderMergeOutOfOrderChunks(ds.dataStorage)
	runtime.KeepAlive(ds)
}

type UnusedSeriesDataUnloader struct {
	unloader uintptr
	ds       *DataStorage
}

func (u *UnusedSeriesDataUnloader) CreateSnapshot() []byte {
	snapshot := seriesDataUnusedSeriesDataUnloaderCreateSnapshot(u.unloader)
	runtime.KeepAlive(u)
	return snapshot
}

func (u *UnusedSeriesDataUnloader) Unload() {
	seriesDataUnusedSeriesDataUnloaderUnload(u.unloader)
	runtime.KeepAlive(u)
}

func (ds *DataStorage) CreateUnusedSeriesDataUnloader() *UnusedSeriesDataUnloader {
	unloader := &UnusedSeriesDataUnloader{
		unloader: seriesDataUnusedSeriesDataUnloaderCtor(ds.dataStorage),
		ds:       ds,
	}

	runtime.SetFinalizer(unloader, func(u *UnusedSeriesDataUnloader) {
		seriesDataUnusedSeriesDataUnloaderDtor(u.unloader)
	})

	return unloader
}

// DataStorageQuery identifies the time interval and series to serialize.
type DataStorageQuery struct {
	StartTimestampMs int64
	EndTimestampMs   int64
	LabelSetIDs      []uint32
}

// Query returns an owned range result. If loading is deferred, the caller must
// keep the result reachable until the query handle is finalized or discarded.
//
// Keep this call out of line so the returned Go object escapes. A deferred
// native query retains the address of its serializedData field across calls.
//
//go:noinline
func (ds *DataStorage) Query(query DataStorageQuery) DataStorageQueryResult {
	sd := NewDataStorageSerializedData(ds)
	querier, status := seriesDataDataStorageQueryV2(ds.dataStorage, query, sd)
	runtime.KeepAlive(ds)

	return DataStorageQueryResult{
		Querier:        querier,
		Status:         status,
		SerializedData: sd,
	}
}

// InstantQuery writes the closest sample at or before targetTimestamp for each ID into the native-layout sample slice.
// If loading is deferred, keep labelSetIDs and the samples backing storage reachable
// until the query handle is finalized or discarded.
func (ds *DataStorage) InstantQuery(
	targetTimestamp int64,
	labelSetIDs []uint32,
	samples uintptr,
) InstantQueryResult {
	r := seriesDataDataStorageInstantQuery(ds.dataStorage, labelSetIDs, targetTimestamp, samples)
	runtime.KeepAlive(ds)
	runtime.KeepAlive(labelSetIDs)

	return r
}

// QueryFirstTimestamps fills timestamps with the first sample timestamp (Prometheus ms) for each series in seriesIDs
func (ds *DataStorage) QueryFirstTimestamps(seriesIDs []uint32, timestamps []int64) {
	seriesDataDataStorageQueryFirstTimestamps(ds.dataStorage, seriesIDs, timestamps)
	runtime.KeepAlive(ds)
}

// QueryStaleNaNSeries writes the first sample timestamp and ID for each series into the native-layout series slice.
func (ds *DataStorage) QueryStaleNaNSeries(seriesIDs []uint32, series uintptr) {
	seriesDataDataStorageQueryStaleNaNSeries(ds.dataStorage, seriesIDs, series)
	runtime.KeepAlive(ds)
	runtime.KeepAlive(seriesIDs)
}

// QueryFinal completes and destroys all deferred queries after a successful load.
// Their borrowed inputs and outputs must stay reachable through this call.
func (ds *DataStorage) QueryFinal(queriers []uintptr) {
	seriesDataDataStorageQueryFinal(queriers)
	runtime.KeepAlive(queriers)
	runtime.KeepAlive(ds)
}

// DiscardDataStorageQueries destroys deferred queries without writing to their outputs.
// The handles in queriers are zeroed before it returns.
func DiscardDataStorageQueries(queriers []uintptr) {
	seriesDataDataStorageQueryDiscard(queriers)
	runtime.KeepAlive(queriers)
}
