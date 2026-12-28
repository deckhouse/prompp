package cppbridge_test

import (
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/storage"

	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
)

type HeadSuite struct {
	suite.Suite
	lss         *cppbridge.LabelSetStorage
	dataStorage *cppbridge.DataStorage
}

func TestHeadSuite(t *testing.T) {
	suite.Run(t, new(HeadSuite))
}

func (s *HeadSuite) SetupTest() {
	s.lss = cppbridge.NewQueryableLssStorage()
	s.dataStorage = cppbridge.NewDataStorage(false, true)
}

func (s *HeadSuite) TestChunkRecoder() {
	// Arrange
	s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "1").Build())
	s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "2").Build())

	s.dataStorage.Encode(0, 1, 1.0)
	s.dataStorage.Encode(0, 2, 1.0)
	s.dataStorage.Encode(1, 3, 2.0)
	s.dataStorage.Encode(1, 4, 2.0)
	recoder := cppbridge.NewChunkRecoder(s.lss, 2, s.dataStorage, cppbridge.TimeInterval{MinT: 0, MaxT: 4}, cppbridge.NoDownsampling)

	// Act
	chunk2 := recoder.RecodeNextChunk()
	chunk2.ChunkData = append([]byte(nil), chunk2.ChunkData...)
	chunk4 := recoder.RecodeNextChunk()

	// Assert
	s.Equal(cppbridge.RecodedChunk{
		TimeInterval: cppbridge.TimeInterval{
			MinT: 1,
			MaxT: 2,
		},
		SamplesCount: 2,
		SeriesId:     0,
		HasMoreData:  true,
		ChunkData:    []byte{0x00, 0x02, 0x02, 0x3f, 0xf0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00},
	}, chunk2)
	s.Equal(cppbridge.RecodedChunk{
		TimeInterval: cppbridge.TimeInterval{
			MinT: 3,
			MaxT: 4,
		},
		SamplesCount: 2,
		SeriesId:     1,
		HasMoreData:  false,
		ChunkData:    []byte{0x00, 0x02, 0x06, 0x40, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00},
	}, chunk4)
}

func (s *HeadSuite) TestChunkRecoderWithBatchIterator() {
	// Arrange
	s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "1").Build())
	s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "2").Build())

	s.dataStorage.Encode(0, 1, 1.0)
	s.dataStorage.Encode(0, 2, 1.0)
	s.dataStorage.Encode(1, 3, 2.0)
	s.dataStorage.Encode(1, 4, 2.0)

	recoder := cppbridge.NewChunkRecoder(s.lss, 1, s.dataStorage, cppbridge.TimeInterval{MinT: 0, MaxT: 4}, cppbridge.NoDownsampling)

	// Act
	chunk2 := recoder.RecodeNextChunk()
	chunk2.ChunkData = append([]byte(nil), chunk2.ChunkData...)
	recoder.NextBatch()
	chunk4 := recoder.RecodeNextChunk()

	// Assert
	s.Equal(cppbridge.RecodedChunk{
		TimeInterval: cppbridge.TimeInterval{
			MinT: 1,
			MaxT: 2,
		},
		SamplesCount: 2,
		SeriesId:     0,
		HasMoreData:  false,
		ChunkData:    []byte{0x00, 0x02, 0x02, 0x3f, 0xf0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00},
	}, chunk2)
	s.Equal(cppbridge.RecodedChunk{
		TimeInterval: cppbridge.TimeInterval{
			MinT: 3,
			MaxT: 4,
		},
		SamplesCount: 2,
		SeriesId:     1,
		HasMoreData:  false,
		ChunkData:    []byte{0x00, 0x02, 0x06, 0x40, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00},
	}, chunk4)
}

func (s *HeadSuite) TestGoHeadHashdexInputSize() {
	s.dataStorage = cppbridge.NewDataStorage(false, false)
	s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "1").Build())
	s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "2").Build())
	s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "empty").Build())

	for timestamp := int64(1); timestamp <= 300; timestamp++ {
		s.dataStorage.Encode(0, timestamp, 1.0)
	}

	s.dataStorage.Encode(0, 0, 2.0)
	s.dataStorage.Encode(1, 1, 3.0)

	hashdex := cppbridge.NewGoHeadHashdex(s.lss, s.dataStorage)
	s.Equal(uint32(302), hashdex.InputSize().Samples)
	s.Equal(uint32(302), hashdex.InputSize().Samples)
	s.Equal(cppbridge.HashdexSize{Series: 3, Samples: 302}, hashdex.InputSize())
}

func (s *HeadSuite) TestSerializedChunkRecoder() {
	// Arrange
	s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "1").Build())
	s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "2").Build())

	s.dataStorage.Encode(0, 1, 1.0)
	s.dataStorage.Encode(0, 2, 1.0)
	s.dataStorage.Encode(1, 3, 2.0)
	s.dataStorage.Encode(1, 4, 2.0)

	timeInterval := cppbridge.TimeInterval{MinT: 0, MaxT: 4}
	result := s.dataStorage.Query(cppbridge.DataStorageQuery{
		StartTimestampMs: timeInterval.MinT,
		EndTimestampMs:   timeInterval.MaxT,
		LabelSetIDs:      []uint32{0, 1},
	}, cppbridge.NoDownsampling, unsafe.Pointer(&storage.SelectHints{}))
	defer result.SerializedData.Close()

	recoder, _ := cppbridge.NewSerializedChunkRecoder(result.SerializedData, timeInterval)
	defer recoder.Close()

	// Act
	chunk1 := recoder.RecodeNextChunk()
	chunk1.ChunkData = append([]byte(nil), chunk1.ChunkData...)
	chunk2 := recoder.RecodeNextChunk()

	// Assert
	s.Equal(cppbridge.DataStorageQueryStatusSuccess, result.Status)
	s.Equal(cppbridge.RecodedChunk{
		TimeInterval: cppbridge.TimeInterval{
			MinT: 1,
			MaxT: 2,
		},
		SamplesCount: 2,
		SeriesId:     0,
		HasMoreData:  true,
		ChunkData:    []byte{0x00, 0x02, 0x02, 0x3f, 0xf0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00},
	}, chunk1)
	s.Equal(cppbridge.RecodedChunk{
		TimeInterval: cppbridge.TimeInterval{
			MinT: 3,
			MaxT: 4,
		},
		SamplesCount: 2,
		SeriesId:     1,
		HasMoreData:  false,
		ChunkData:    []byte{0x00, 0x02, 0x06, 0x40, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00},
	}, chunk2)
}

func (s *HeadSuite) TestTimeInterval() {
	// Arrange
	dataStorage := cppbridge.NewDataStorage(false, false)
	dataStorage.Encode(0, 1, 1.0)
	dataStorage.Encode(0, 2, 1.0)
	dataStorage.Encode(1, 2, 1.0)
	dataStorage.Encode(1, 3, 1.0)

	// Act
	timeInterval := dataStorage.TimeInterval(false)
	dataStorage.Encode(1, 4, 1.0)
	cachedTimeInterval := dataStorage.TimeInterval(false)
	actualTimeInterval := dataStorage.TimeInterval(true)

	// Assert
	s.Equal(cppbridge.TimeInterval{MinT: 1, MaxT: 3}, timeInterval)
	s.Equal(cppbridge.TimeInterval{MinT: 1, MaxT: 3}, cachedTimeInterval)
	s.Equal(cppbridge.TimeInterval{MinT: 1, MaxT: 4}, actualTimeInterval)
}

// TestTimeIntervalIsComputedWhenCacheIsUnknown pins the guarantee the head range check relies on: a
// storage written through a path that does not maintain the cached interval reports computed bounds on
// read, never the invalid interval that stands for "no data". [DataStorage.Encode] is such a path, as is
// [HeadWalDecoder.DecodeToDataStorage]; only [DataStorage.EncodeInnerSeriesSlice] maintains the cache.
func (s *HeadSuite) TestTimeIntervalIsComputedWhenCacheIsUnknown() {
	// Arrange
	dataStorage := cppbridge.NewDataStorage(false, false)
	dataStorage.Encode(0, 100, 1.0)
	dataStorage.Encode(0, 200, 1.0)

	// Act
	timeInterval := dataStorage.TimeInterval(false)

	// Assert
	s.Equal(cppbridge.TimeInterval{MinT: 100, MaxT: 200}, timeInterval)
}

func (s *HeadSuite) TestNonEmptyQuants() {
	// Arrange
	dataStorage := cppbridge.NewDataStorage(false, false)
	dataStorage.Encode(0, 1, 1.0)
	dataStorage.Encode(0, 100_000, 1.0)
	dataStorage.Encode(1, 150, 1.0)

	// Act
	quants := dataStorage.NonEmptyQuants(100)

	// Assert
	s.Equal([]int64{0, 100, 100_000}, quants)
}

func (s *HeadSuite) TestNonEmptyQuantsOfEmptyStorage() {
	// Arrange
	dataStorage := cppbridge.NewDataStorage(false, false)

	// Act
	quants := dataStorage.NonEmptyQuants(100)

	// Assert
	s.Empty(quants)
}

func (s *HeadSuite) TestInstantQuery() {
	// Arrange
	dataStorage := cppbridge.NewDataStorage(false, false)
	series := []struct {
		SeriesID uint32
		cppbridge.Sample
	}{
		{0, cppbridge.Sample{7, 1.0}},
		{0, cppbridge.Sample{10, 1.0}},
		{1, cppbridge.Sample{3, 1.0}},
		{1, cppbridge.Sample{11, 1.0}},
		{2, cppbridge.Sample{1, 2.0}},
		{2, cppbridge.Sample{4, 2.0}},
		{3, cppbridge.Sample{2, 2.0}},
		{3, cppbridge.Sample{8, 2.0}},
	}

	for _, serie := range series {
		dataStorage.Encode(serie.SeriesID, serie.Timestamp, serie.Value)
	}

	jobs := [...]string{"zero", "one", "two", "three"}
	seriesIDs := make([]uint32, 0, len(jobs))
	for _, job := range jobs {
		seriesIDs = append(seriesIDs, s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", job).Build()).LabelSetID)
	}
	snapshot := s.lss.CreateLabelSetSnapshot()
	targetTimestamp := int64(5)
	defaultTimestamp := int64(-1)
	instantSeries := make([]querier.InstantSeries, len(seriesIDs))
	for i := range instantSeries {
		instantSeries[i].Timestamp = defaultTimestamp
	}
	// Act

	result := dataStorage.InstantQuery(
		targetTimestamp, seriesIDs,
		uintptr(unsafe.Pointer(unsafe.SliceData(instantSeries))), // #nosec G103 -- native sample slots.
	)
	batch, err := snapshot.SerializeLabelSetsPrefix(seriesIDs, 1<<10)
	s.Require().NoError(err)

	// Assert
	s.Require().Equal(cppbridge.DataStorageQueryStatusSuccess, result.Status)

	s.Equal(defaultTimestamp, instantSeries[0].Timestamp)
	s.Equal(cppbridge.Sample{Timestamp: instantSeries[1].Timestamp, Value: instantSeries[1].Value}, series[2].Sample)
	s.Equal(cppbridge.Sample{Timestamp: instantSeries[2].Timestamp, Value: instantSeries[2].Value}, series[5].Sample)
	s.Equal(cppbridge.Sample{Timestamp: instantSeries[3].Timestamp, Value: instantSeries[3].Value}, series[6].Sample)
	s.Equal("zero", labels.FromSerialized(batch.At(0)).Get("job"))
	s.Equal("three", labels.FromSerialized(batch.At(3)).Get("job"))
}

// testStaleNaNSeries is a struct that represents a series that has been marked as stale NaN.
type testStaleNaNSeries struct {
	timestamp int64
	seriesID  uint32
	labelSet  string
}

func (s *HeadSuite) TestQueryStaleNaNSeriesRotatedLSS() {
	// Arrange
	id0 := s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "1").Build()).LabelSetID
	id1 := s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "2").Build()).LabelSetID

	// Act
	series := make([]testStaleNaNSeries, 2)
	series[0].timestamp = -1
	series[1].timestamp = -1
	s.dataStorage.QueryStaleNaNSeries(
		[]uint32{id1, id0},
		uintptr(unsafe.Pointer(unsafe.SliceData(series))), // #nosec G103 // it's meant to be that way
	)

	// Assert
	s.Equal([]testStaleNaNSeries{{timestamp: -1, seriesID: 1}, {timestamp: -1, seriesID: 0}}, series)
}

func (s *HeadSuite) TestQueryStaleNaNSeriesRotatedLSSWithEmptySeries() {
	// Arrange
	id0 := s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "1").Build()).LabelSetID
	id1 := s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "2").Build()).LabelSetID

	s.dataStorage.Encode(1, 5, 1.0)
	s.dataStorage.Encode(1, 9, 1.0)

	// Act
	series := make([]testStaleNaNSeries, 2)
	series[0].timestamp = -1
	series[1].timestamp = -1
	s.dataStorage.QueryStaleNaNSeries(
		[]uint32{id1, id0},
		uintptr(unsafe.Pointer(unsafe.SliceData(series))), // #nosec G103 // it's meant to be that way
	)

	// Assert
	s.Equal([]testStaleNaNSeries{{timestamp: 5, seriesID: 1}, {timestamp: -1, seriesID: 0}}, series)
}

func (s *HeadSuite) TestQueryStaleNaNSeriesRotatedLSSWithNonExistingSeries() {
	// Arrange
	id0 := s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "1").Build()).LabelSetID
	id1 := s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "2").Build()).LabelSetID

	s.dataStorage.Encode(0, 5, 1.0)
	s.dataStorage.Encode(0, 9, 1.0)

	// Act
	series := make([]testStaleNaNSeries, 2)
	series[0].timestamp = -1
	series[1].timestamp = -1
	snapshot := s.lss.CreateLabelSetSnapshot()
	ids := []uint32{id1, id0}
	s.dataStorage.QueryStaleNaNSeries(
		ids,
		uintptr(unsafe.Pointer(unsafe.SliceData(series))), // #nosec G103 // it's meant to be that way
	)
	batch, err := snapshot.SerializeLabelSetsPrefix(ids, 1<<10)
	s.Require().NoError(err)

	// Assert
	s.Equal([]testStaleNaNSeries{{timestamp: -1, seriesID: 1}, {timestamp: 5, seriesID: 0}}, series)
	s.Equal("2", labels.FromSerialized(batch.At(0)).Get("job"))
	s.Equal("1", labels.FromSerialized(batch.At(1)).Get("job"))
}

func (s *HeadSuite) TestSeriesRefsLabelBatches() {
	// Arrange
	largeValue := strings.Repeat("x", 1<<16)
	shortID := s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "short").Build()).LabelSetID
	skippedID := s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "outside").Build()).LabelSetID
	longID := s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", largeValue).Build()).LabelSetID
	s.dataStorage.Encode(shortID, 1, 1)
	s.dataStorage.Encode(skippedID, 10, 2)
	s.dataStorage.Encode(longID, 1, 3)
	snapshot := s.lss.CreateLabelSetSnapshot()

	for _, tc := range []struct {
		name   string
		mint   int64
		ids    []uint32
		values []string
	}{
		{name: "non-numeric order with a gap", mint: 0, ids: []uint32{longID, shortID}, values: []string{largeValue, "short"}},
		{name: "no chunks in range", mint: 20},
	} {
		s.Run(tc.name, func() {
			// Act
			result := s.dataStorage.Query(cppbridge.DataStorageQuery{
				StartTimestampMs: tc.mint,
				EndTimestampMs:   tc.mint + 2,
				LabelSetIDs:      []uint32{longID, skippedID, shortID},
			}, cppbridge.NoDownsampling, nil)
			s.Require().Equal(cppbridge.DataStorageQueryStatusSuccess, result.Status)
			defer result.SerializedData.Close()

			refs := result.SerializedData.SeriesRefs()
			runtime.GC()
			runtime.GC()

			// Assert
			s.Require().Equal(len(tc.ids), refs.Len())
			for i := range refs.Len() {
				ref := refs.At(i)
				s.Equal(tc.ids[i], ref.SeriesID)

				ref.SeriesID = skippedID
				s.NotEqual(ref, refs.At(i))
				batch, err := refs.SerializeLabelSetsPrefix(snapshot, i, refs.Len(), 16<<10)
				s.Require().NoError(err)
				s.Require().Equal(1, batch.Len())
				s.Equal(tc.values[i], labels.FromSerialized(batch.At(0)).Get("job"))
			}
		})
	}
}

type DataStorageSerializedDataMultiSeriesIteratorSuite struct {
	suite.Suite
	lss *cppbridge.LabelSetStorage
	ds  *cppbridge.DataStorage
}

func TestDataStorageSerializedDataMultiSeriesIteratorSuite(t *testing.T) {
	suite.Run(t, new(DataStorageSerializedDataMultiSeriesIteratorSuite))
}

func (s *DataStorageSerializedDataMultiSeriesIteratorSuite) SetupTest() {
	s.lss = cppbridge.NewQueryableLssStorage()
	s.ds = cppbridge.NewDataStorage(false, false)

	s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "a").Build())
	s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "b").Build())
}

type createIteratorMethod = func(*cppbridge.DataStorageSerializedData, []uint32) cppbridge.DataStorageSerializedDataMultiSeriesIterator

var (
	createMultiSeriesIterator         = cppbridge.NewDataStorageSerializedDataMultiSeriesIterator
	createAndResetMultiSeriesIterator = func(
		serializedData *cppbridge.DataStorageSerializedData,
		seriesIDs []uint32,
	) cppbridge.DataStorageSerializedDataMultiSeriesIterator {
		it := createMultiSeriesIterator(serializedData, seriesIDs)
		for it.HasData() {
			it.Next()
		}
		it.Reset(serializedData, seriesIDs)
		return it
	}
)

func (s *DataStorageSerializedDataMultiSeriesIteratorSuite) collectSamples(
	hints storage.SelectHints,
	seriesToSerialize []uint32,
	series []uint32,
	createIterator createIteratorMethod,
) []cppbridge.Sample {
	result := s.ds.Query(cppbridge.DataStorageQuery{
		StartTimestampMs: hints.Start,
		EndTimestampMs:   hints.End,
		LabelSetIDs:      seriesToSerialize,
	}, cppbridge.NoDownsampling, unsafe.Pointer(&hints))
	defer result.SerializedData.Close()

	it := createIterator(result.SerializedData, series)

	out := make([]cppbridge.Sample, 0)
	for it.HasData() {
		out = append(out, cppbridge.Sample{Timestamp: it.Timestamp(), Value: it.Value()})
		it.Next()
	}

	it.Close()

	return out
}

func (s *DataStorageSerializedDataMultiSeriesIteratorSuite) TestSum() {
	s.testSum(createMultiSeriesIterator)
}

func (s *DataStorageSerializedDataMultiSeriesIteratorSuite) TestSumWithIteratorReset() {
	s.testSum(createAndResetMultiSeriesIterator)
}

func (s *DataStorageSerializedDataMultiSeriesIteratorSuite) testSum(method createIteratorMethod) {
	// Arrange
	s.ds.Encode(0, 50, 10.0)
	s.ds.Encode(1, 80, 20.0)
	s.ds.Encode(0, 150, 20.0)
	s.ds.Encode(1, 180, 30.0)

	// Act
	samples := s.collectSamples(storage.SelectHints{
		Start:         1,
		End:           200,
		Step:          100,
		LookbackDelta: 100,
		Func:          "sum",
	}, []uint32{0, 1}, []uint32{0, 1}, method)

	// Assert
	s.Equal([]cppbridge.Sample{
		{Timestamp: 100, Value: 30.0},
		{Timestamp: 200, Value: 50.0},
	}, samples)
}

func (s *DataStorageSerializedDataMultiSeriesIteratorSuite) TestMin() {
	// Arrange
	s.ds.Encode(0, 50, 10.0)
	s.ds.Encode(1, 130, 20.0)
	s.ds.Encode(0, 150, 30.0)
	s.ds.Encode(1, 180, 20.0)

	// Act
	samples := s.collectSamples(storage.SelectHints{
		Start:         1,
		End:           200,
		Step:          100,
		LookbackDelta: 50,
		Func:          "min",
	}, []uint32{0, 1}, []uint32{0, 1}, createMultiSeriesIterator)

	// Assert
	s.Equal([]cppbridge.Sample{
		{Timestamp: 50, Value: 10.0},
		{Timestamp: 150, Value: 20.0},
		{Timestamp: 200, Value: 20.0},
	}, samples)
}

func (s *DataStorageSerializedDataMultiSeriesIteratorSuite) TestMax() {
	// Arrange
	s.ds.Encode(0, 50, 20.0)
	s.ds.Encode(1, 80, 10.0)
	s.ds.Encode(0, 150, 20.0)
	s.ds.Encode(1, 180, 30.0)

	// Act
	samples := s.collectSamples(storage.SelectHints{
		Start:         1,
		End:           200,
		Step:          100,
		LookbackDelta: 50,
		Func:          "max",
	}, []uint32{0, 1}, []uint32{0, 1}, createMultiSeriesIterator)

	// Assert
	s.Equal([]cppbridge.Sample{
		{Timestamp: 50, Value: 20.0},
		{Timestamp: 150, Value: 20.0},
		{Timestamp: 200, Value: 30.0},
	}, samples)
}

func (s *DataStorageSerializedDataMultiSeriesIteratorSuite) TestNoSeries() {
	// Arrange
	s.ds.Encode(0, 50, 20.0)
	s.ds.Encode(1, 80, 10.0)
	s.ds.Encode(0, 150, 20.0)
	s.ds.Encode(1, 180, 30.0)
	s.ds.Encode(2, 180, 30.0)

	// Act
	samples := s.collectSamples(storage.SelectHints{
		Start: 0,
		End:   200,
		Step:  100,
		Range: 100,
		Func:  "max",
	}, []uint32{0, 1}, []uint32{2}, createMultiSeriesIterator)

	// Assert
	s.Equal([]cppbridge.Sample{}, samples)
}
