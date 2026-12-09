package cppbridge

import (
	"runtime"
	"slices"
	"sync/atomic"
	"unsafe"
)

// DataStorage is Go wrapper around series_data::Data_storage.
type DataStorage struct {
	dataStorage  uintptr
	timeInterval atomic.Pointer[TimeInterval]
}

// NewDataStorage - constructor.
func NewDataStorage(collectMetrics, useArenas bool) *DataStorage {
	ds := &DataStorage{
		dataStorage:  seriesDataDataStorageCtor(collectMetrics, useArenas),
		timeInterval: atomic.Pointer[TimeInterval]{},
	}
	ds.timeInterval.Store(newInvalidTimeIntervalPtr())

	runtime.SetFinalizer(ds, func(ds *DataStorage) {
		seriesDataDataStorageDtor(ds.dataStorage)
	})

	return ds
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

// NonEmptyQuants returns the sorted start timestamps of the quantDuration-aligned quants that hold at least
// one sample, the unloaded and the outdated samples included.
func (ds *DataStorage) NonEmptyQuants(quantDuration int64) []int64 {
	cppQuants := seriesDataDataStorageNonEmptyQuants(ds.dataStorage, quantDuration)
	runtime.KeepAlive(ds)

	quants := slices.Clone(cppQuants)
	freeBytes(*(*[]byte)(unsafe.Pointer(&cppQuants))) // #nosec G103 // it's meant to be that way
	return quants
}

func (ds *DataStorage) GetQueriedSeriesBitset() []byte {
	size := seriesDataDataStorageQueriedSeriesBitsetSize(ds.dataStorage)
	bitset := seriesDataDataStorageQueriedSeriesBitset(ds.dataStorage, make([]byte, 0, size))
	runtime.KeepAlive(ds)
	return bitset
}

func (ds *DataStorage) SetQueriedSeriesBitset(bitset []byte) bool {
	result := seriesDataDataStorageQueriedSeriesSetBitset(ds.dataStorage, bitset)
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

type DataStorageQuery struct {
	StartTimestampMs int64
	EndTimestampMs   int64
	LabelSetIDs      []uint32
}

func (ds *DataStorage) Query(query DataStorageQuery, downsamplingMs int64, selectHints unsafe.Pointer) DataStorageQueryResult {
	sd := NewDataStorageSerializedData(ds)
	querier, status := seriesDataDataStorageQueryV2(ds.dataStorage, query, sd, downsamplingMs, selectHints)
	runtime.KeepAlive(selectHints)
	return DataStorageQueryResult{
		Querier:        querier,
		Status:         status,
		SerializedData: sd,
	}
}

// InstantQuery writes the closest sample at or before targetTimestamp for each ID into the native-layout sample slice.
// The result includes the exact packed label size for all IDs from snapshot, even when samples require loading.
// The caller must keep the IDs and sample slots valid through [DataStorage.QueryFinal] if loading is needed.
func (ds *DataStorage) InstantQuery(
	snapshot *LabelSetSnapshot,
	targetTimestamp int64,
	labelSetIDs []uint32,
	samples uintptr,
) InstantQueryResult {
	r := seriesDataDataStorageInstantQuery(ds.dataStorage, snapshot.pointer, labelSetIDs, targetTimestamp, samples)
	runtime.KeepAlive(ds)
	runtime.KeepAlive(snapshot)
	runtime.KeepAlive(labelSetIDs)

	return r
}

// QueryStaleNaNSeries writes the first sample timestamp and ID for each series into the native-layout series slice.
// It returns the exact packed label size for all input IDs from snapshot, including those without samples.
func (ds *DataStorage) QueryStaleNaNSeries(snapshot *LabelSetSnapshot, seriesIDs []uint32, series uintptr) uint64 {
	labelBytes := seriesDataDataStorageQueryStaleNaNSeries(ds.dataStorage, snapshot.pointer, seriesIDs, series)
	runtime.KeepAlive(ds)
	runtime.KeepAlive(snapshot)
	runtime.KeepAlive(seriesIDs)

	return labelBytes
}

func (ds *DataStorage) QueryFinal(queriers []uintptr) {
	seriesDataDataStorageQueryFinal(queriers)
	runtime.KeepAlive(queriers)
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
