package cppbridge

import (
	"math"
	"runtime"
	"unsafe"
)

const (
	NormalNaN uint64 = 0x7ff8000000000001

	StaleNaN uint64 = 0x7ff0000000000002

	NoDownsampling = 0
)

func IsStaleNaN(v float64) bool {
	return math.Float64bits(v) == StaleNaN
}

const (
	MaxPointsInChunk            = 240
	Uint32Size                  = 4
	SerializedChunkMetadataSize = 13

	DataStorageQueryStatusSuccess      uint8 = 0
	DataStorageQueryStatusNeedDataLoad uint8 = 1
)

type TimeInterval struct {
	MinT int64
	MaxT int64
}

func NewInvalidTimeInterval() TimeInterval {
	return TimeInterval{
		MinT: math.MaxInt64,
		MaxT: math.MinInt64,
	}
}

func newInvalidTimeIntervalPtr() *TimeInterval {
	return &TimeInterval{
		MinT: math.MaxInt64,
		MaxT: math.MinInt64,
	}
}

func (t *TimeInterval) IsInvalid() bool {
	return t.MinT == math.MaxInt64 && t.MaxT == math.MinInt64
}

type Sample struct {
	Timestamp int64
	Value     float64
}

type RecodedChunk struct {
	TimeInterval
	SeriesId     uint32
	SamplesCount uint8
	HasMoreData  bool
	ChunkData    []byte
}

const (
	InvalidSeriesId = math.MaxUint32

	UnlimitedLsIdBatchSize uint32 = math.MaxUint32
)

// ChunkRecoder is Go wrapper around C++ ChunkRecoder.
type ChunkRecoder struct {
	recoder      uintptr
	recodedChunk RecodedChunk

	lss            *LabelSetStorage
	dataStorage    *DataStorage
	serializedData *DataStorageSerializedData
}

func NewChunkRecoder(
	lss *LabelSetStorage,
	lsIdBatchSize uint32,
	dataStorage *DataStorage,
	timeInterval TimeInterval,
	downsamplingMs int64,
) *ChunkRecoder {
	return initializeChunkRecoder(
		lss,
		dataStorage,
		nil,
		seriesDataChunkRecoderCtor(lss.Pointer(), lsIdBatchSize, dataStorage.dataStorage, timeInterval, downsamplingMs),
	)
}

// NewSerializedChunkRecoder returns the recoder, its ordered [SeriesRefsView], and Go-owned packed labels.
// The snapshot must be the one used to select the result's series.
func NewSerializedChunkRecoder(
	serializedData *DataStorageSerializedData, snapshot *LabelSetSnapshot, timeInterval TimeInterval,
) (*ChunkRecoder, SeriesRefsView, SerializedLabelSets, error) {
	pointer, refs, size := seriesDataSerializedChunkRecoderCtor(
		serializedData.serializedData,
		snapshot.pointer,
		timeInterval,
	)
	batch, err := snapshot.serializeSeriesRefLabels(refs, size)
	if err != nil {
		seriesDataChunkRecoderDtor(pointer)
		runtime.KeepAlive(serializedData)

		return nil, SeriesRefsView{}, SerializedLabelSets{}, err
	}

	recoder := initializeChunkRecoder(nil, nil, serializedData, pointer)
	runtime.KeepAlive(serializedData)

	return recoder, SeriesRefsView{owner: serializedData, refs: refs}, batch, nil
}

func initializeChunkRecoder(
	lss *LabelSetStorage,
	dataStorage *DataStorage,
	serializedData *DataStorageSerializedData,
	recoder uintptr,
) *ChunkRecoder {
	chunkRecoder := &ChunkRecoder{
		recoder:        recoder,
		lss:            lss,
		dataStorage:    dataStorage,
		serializedData: serializedData,
	}

	runtime.SetFinalizer(chunkRecoder, func(chunkRecoder *ChunkRecoder) {
		seriesDataChunkRecoderDtor(chunkRecoder.recoder)
	})

	return chunkRecoder
}

func (recoder *ChunkRecoder) RecodeNextChunk() RecodedChunk {
	seriesDataChunkRecoderRecodeNextChunk(recoder.recoder, &recoder.recodedChunk)
	runtime.KeepAlive(recoder)

	return recoder.recodedChunk
}

func (recoder *ChunkRecoder) NextBatch() bool {
	result := seriesDataChunkRecoderNextBatch(recoder.recoder)
	runtime.KeepAlive(recoder)
	return result
}

func getSeriesIDFromBytes(data []byte) uint32 {
	return *(*uint32)(unsafe.Pointer(&data[0])) // #nosec G103 // it's meant to be that way
}

type HeadDataStorageSerializedChunks struct {
	data []byte
}

type HeadDataStorageSerializedChunkMetadata [SerializedChunkMetadataSize]byte

func (cm HeadDataStorageSerializedChunkMetadata) SeriesID() uint32 {
	return *(*uint32)(unsafe.Pointer(&cm[0]))
}

func (r *HeadDataStorageSerializedChunks) NumberOfChunks() int {
	if len(r.data) == 0 {
		return 0
	}

	return int(*(*int32)(unsafe.Pointer(&r.data[0])))
}

func (r *HeadDataStorageSerializedChunks) Len() int {
	return len(r.data)
}

func (r *HeadDataStorageSerializedChunks) Data() []byte {
	return r.data
}

func (r *HeadDataStorageSerializedChunks) Metadata(chunkIndex int) HeadDataStorageSerializedChunkMetadata {
	offset := Uint32Size + chunkIndex*SerializedChunkMetadataSize
	return HeadDataStorageSerializedChunkMetadata(r.data[offset : offset+SerializedChunkMetadataSize])
}

type HeadDataStorageSerializedChunkIndex struct {
	m map[uint32][]int
}

func (r *HeadDataStorageSerializedChunks) MakeIndex() HeadDataStorageSerializedChunkIndex {
	m := make(map[uint32][]int)
	offset := Uint32Size
	n := r.NumberOfChunks()
	for i := 0; i < n; i, offset = i+1, offset+SerializedChunkMetadataSize {
		sID := getSeriesIDFromBytes(r.data[offset : offset+4])
		m[sID] = append(m[sID], offset)
	}
	return HeadDataStorageSerializedChunkIndex{m}
}

func (i HeadDataStorageSerializedChunkIndex) Has(seriesID uint32) bool {
	return len(i.m[seriesID]) > 0
}

func (i HeadDataStorageSerializedChunkIndex) Len() int {
	return len(i.m)
}

func (i HeadDataStorageSerializedChunkIndex) Chunks(r *HeadDataStorageSerializedChunks, seriesID uint32) []HeadDataStorageSerializedChunkMetadata {
	offsets, ok := i.m[seriesID]
	if !ok {
		return nil
	}
	res := make([]HeadDataStorageSerializedChunkMetadata, len(offsets))
	for i, offset := range offsets {
		res[i] = HeadDataStorageSerializedChunkMetadata(r.data[offset : offset+SerializedChunkMetadataSize])
	}
	return res
}

type DataStorageSerializedData struct {
	serializedData uintptr
	ds             *DataStorage
}

func NewDataStorageSerializedData(ds *DataStorage) *DataStorageSerializedData {
	sd := &DataStorageSerializedData{
		ds: ds,
	}
	runtime.SetFinalizer(sd, func(sd *DataStorageSerializedData) {
		seriesDataSerializedDataDtor(sd.serializedData)
	})
	return sd
}

// SeriesRefs returns a read-only [SeriesRefsView] that keeps sd alive.
func (sd *DataStorageSerializedData) SeriesRefs() SeriesRefsView {
	refs, _ := seriesDataSerializedDataSeriesRefs(sd.serializedData, 0)
	runtime.KeepAlive(sd)

	return SeriesRefsView{owner: sd, refs: refs}
}

// SeriesRefsWithLabels returns [DataStorageSerializedData.SeriesRefs] and Go-owned labels in that order.
// The snapshot must be the one used to select the result's series.
func (sd *DataStorageSerializedData) SeriesRefsWithLabels(snapshot *LabelSetSnapshot) (
	SeriesRefsView,
	SerializedLabelSets,
	error,
) {
	refs, size := seriesDataSerializedDataSeriesRefs(sd.serializedData, snapshot.pointer)
	batch, err := snapshot.serializeSeriesRefLabels(refs, size)
	runtime.KeepAlive(snapshot)
	runtime.KeepAlive(sd)
	if err != nil {
		return SeriesRefsView{}, SerializedLabelSets{}, err
	}

	return SeriesRefsView{owner: sd, refs: refs}, batch, nil
}

// SeriesRef identifies a series and the first chunk of that series in the serialized result.
type SeriesRef struct {
	SeriesID uint32
	ChunkRef uint32
}

// SeriesRefsView keeps the serialized result alive while exposing its native references by value.
// Its zero value is empty.
type SeriesRefsView struct {
	owner *DataStorageSerializedData
	refs  []SeriesRef
}

// At returns the reference at index by value. It panics if index is out of bounds.
func (v SeriesRefsView) At(index int) SeriesRef {
	ref := v.refs[index]
	runtime.KeepAlive(v.owner)

	return ref
}

// Len returns the number of references in the view.
func (v SeriesRefsView) Len() int {
	return len(v.refs)
}

// DataStorageSerializedDataSamplesIteratorControlBlock mirrors the native current sample and remaining count.
type DataStorageSerializedDataSamplesIteratorControlBlock struct {
	timestamp        int64
	value            float64
	remainingSamples uint8
}

// DataStorageSerializedDataSamplesIterator holds native state for decoding a single series.
// The caller must keep the associated [DataStorageSerializedData] alive while using the iterator.
type DataStorageSerializedDataSamplesIterator struct {
	DataStorageSerializedDataSamplesIteratorControlBlock
	cppInternalData [unsafe.Sizeof(CppSerializedDataSamplesIterator{}) -
		unsafe.Sizeof(DataStorageSerializedDataSamplesIteratorControlBlock{})]byte
}

// NewDataStorageSerializedDataSamplesIterator initializes a decoder at the first sample.
func NewDataStorageSerializedDataSamplesIterator(
	serializedData *DataStorageSerializedData,
	chunkRef uint32,
) DataStorageSerializedDataSamplesIterator {
	var it DataStorageSerializedDataSamplesIterator
	seriesDataSerializedDataSamplesIteratorCtor(&it, serializedData.serializedData, chunkRef)
	runtime.KeepAlive(serializedData)

	return it
}

// HasData reports whether the iterator is positioned at a sample.
func (it *DataStorageSerializedDataSamplesIterator) HasData() bool {
	return it.remainingSamples != 0
}

// Next advances past the current sample.
func (it *DataStorageSerializedDataSamplesIterator) Next() {
	seriesDataSerializedDataSamplesIteratorNext(it)
	runtime.KeepAlive(it)
}

// Reset initializes the decoder to read a different series.
func (it *DataStorageSerializedDataSamplesIterator) Reset(serializedData *DataStorageSerializedData, chunkRef uint32) {
	seriesDataSerializedDataSamplesIteratorReset(it, serializedData.serializedData, chunkRef)
	runtime.KeepAlive(serializedData)
	runtime.KeepAlive(it)
}

// Seek discards samples strictly before timestamp without consuming the first matching sample.
func (it *DataStorageSerializedDataSamplesIterator) Seek(timestamp int64) {
	seriesDataSerializedDataSamplesIteratorSeek(it, timestamp)
	runtime.KeepAlive(it)
}

// Timestamp returns the current sample's timestamp in milliseconds.
func (it *DataStorageSerializedDataSamplesIterator) Timestamp() int64 {
	return it.timestamp
}

// Value returns the current sample's value.
func (it *DataStorageSerializedDataSamplesIterator) Value() float64 {
	return it.value
}

// sampleControlBlock mirrors the native current sample, using the minimum timestamp to mark exhaustion.
type sampleControlBlock struct {
	timestamp int64
	value     float64
}

// HasData reports whether the iterator is positioned at a sample.
func (it *sampleControlBlock) HasData() bool {
	return it.timestamp != math.MinInt64
}

// Timestamp returns the current sample's timestamp in milliseconds.
func (it *sampleControlBlock) Timestamp() int64 {
	return it.timestamp
}

// Value returns the current sample's value.
func (it *sampleControlBlock) Value() float64 {
	return it.value
}

// DataStorageSerializedDataAggregationIterator holds native state for a windowed series.
// The caller must keep the associated [DataStorageSerializedData] alive while using the iterator.
type DataStorageSerializedDataAggregationIterator struct {
	sampleControlBlock
	cppInternalData [unsafe.Sizeof(CppSerializedDataAggregationIterator{}) - unsafe.Sizeof(sampleControlBlock{})]byte
}

// NewDataStorageSerializedDataAggregationIterator initializes an aggregation at its first sample.
func NewDataStorageSerializedDataAggregationIterator(
	serializedData *DataStorageSerializedData,
	chunkRef uint32,
) DataStorageSerializedDataAggregationIterator {
	var it DataStorageSerializedDataAggregationIterator
	seriesDataSerializedDataAggregationIteratorCtor(&it, serializedData.serializedData, chunkRef)
	runtime.KeepAlive(serializedData)

	return it
}

// Next advances past the current sample.
func (it *DataStorageSerializedDataAggregationIterator) Next() {
	seriesDataSerializedDataAggregationIteratorNext(it)
	runtime.KeepAlive(it)
}

// Reset initializes the decoder to read a different series.
func (it *DataStorageSerializedDataAggregationIterator) Reset(serializedData *DataStorageSerializedData, chunkRef uint32) {
	seriesDataSerializedDataAggregationIteratorReset(it, serializedData.serializedData, chunkRef)
	runtime.KeepAlive(serializedData)
	runtime.KeepAlive(it)
}

// DataStorageSerializedDataMultiSeriesIterator holds native state for a group of series.
// The caller must keep the associated [DataStorageSerializedData] alive while using the iterator.
type DataStorageSerializedDataMultiSeriesIterator struct {
	sampleControlBlock
	cppInternalData [unsafe.Sizeof(CppSerializedDataMultiSeriesIterator{}) - unsafe.Sizeof(sampleControlBlock{})]byte
}

// NewDataStorageSerializedDataMultiSeriesIterator initializes an iterator and owns its native state until Close.
func NewDataStorageSerializedDataMultiSeriesIterator(
	serializedData *DataStorageSerializedData,
	seriesIDs []uint32,
) DataStorageSerializedDataMultiSeriesIterator {
	var it DataStorageSerializedDataMultiSeriesIterator
	seriesDataSerializedDataMultiSeriesIteratorCtor(&it, serializedData.serializedData, seriesIDs)
	runtime.KeepAlive(serializedData)

	return it
}

// Close destroys native state. Do not copy the iterator or use it after calling Close.
func (it *DataStorageSerializedDataMultiSeriesIterator) Close() {
	seriesDataSerializedDataMultiSeriesIteratorDtor(it)
	runtime.KeepAlive(it)
}

// Next advances past the current sample.
func (it *DataStorageSerializedDataMultiSeriesIterator) Next() {
	seriesDataSerializedDataMultiSeriesIteratorNext(it)
	runtime.KeepAlive(it)
}

// Reset initializes the decoder to read a different group.
func (it *DataStorageSerializedDataMultiSeriesIterator) Reset(
	serializedData *DataStorageSerializedData,
	seriesIDs []uint32,
) {
	seriesDataSerializedDataMultiSeriesIteratorReset(it, serializedData.serializedData, seriesIDs)
	runtime.KeepAlive(serializedData)
	runtime.KeepAlive(it)
}

// UnloadedDataLoader is Go wrapper around series_data::Loader.
type UnloadedDataLoader struct {
	loader uintptr
	ds     *DataStorage
}

func (loader *UnloadedDataLoader) Load(snapshot []byte, isLast bool) {
	seriesDataUnloadedDataLoaderLoad(loader.loader, snapshot, isLast)
	runtime.KeepAlive(loader)
}

func (ds *DataStorage) CreateLoader(queriers []uintptr) *UnloadedDataLoader {
	result := &UnloadedDataLoader{
		loader: seriesDataUnloadedDataLoaderCtor(ds.dataStorage, queriers),
		ds:     ds,
	}
	runtime.KeepAlive(queriers)

	runtime.SetFinalizer(result, func(loader *UnloadedDataLoader) {
		seriesDataUnloadedDataLoaderDtor(loader.loader)
	})

	return result
}

// UnloadedDataRevertableLoader is Go wrapper around series_data::RevertableLoader.
type UnloadedDataRevertableLoader struct {
	UnloadedDataLoader
	lss *LabelSetStorage
}

func (loader *UnloadedDataRevertableLoader) NextBatch() bool {
	result := seriesDataUnloadedDataRevertableLoaderNextBatch(loader.loader)
	runtime.KeepAlive(loader)
	return result
}

func (ds *DataStorage) CreateRevertableLoader(lss *LabelSetStorage, lsIdBatchSize uint32) *UnloadedDataRevertableLoader {
	result := &UnloadedDataRevertableLoader{
		UnloadedDataLoader: UnloadedDataLoader{
			loader: seriesDataUnloadedDataRevertableLoaderCtor(lss.pointer, lsIdBatchSize, ds.dataStorage),
			ds:     ds,
		},
		lss: lss,
	}

	runtime.SetFinalizer(result, func(loader *UnloadedDataRevertableLoader) {
		seriesDataUnloadedDataLoaderDtor(loader.loader)
	})

	return result
}
