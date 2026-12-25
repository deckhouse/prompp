package cppbridge_test

import (
	"testing"
	"unsafe"

	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
	"github.com/stretchr/testify/suite"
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
	recoder := cppbridge.NewChunkRecoder(s.lss, 2, s.dataStorage, cppbridge.TimeInterval{MinT: 0, MaxT: 4})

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

	recoder := cppbridge.NewChunkRecoder(s.lss, 1, s.dataStorage, cppbridge.TimeInterval{MinT: 0, MaxT: 4})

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
		LabelSetIDs:      []uint32{0, 1}},
	)
	defer result.SerializedData.Close()

	recoder := cppbridge.NewSerializedChunkRecoder(result.SerializedData, timeInterval)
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

	seriesIDs := []uint32{0, 1, 2, 3}
	targetTimestamp := int64(5)
	defaultTimestamp := int64(-1)
	instantSeries := make([]querier.InstantSeries, len(seriesIDs))
	for i := range instantSeries {
		instantSeries[i].Timestamp = defaultTimestamp
	}
	// Act

	result := dataStorage.InstantQuery(targetTimestamp, seriesIDs, uintptr(unsafe.Pointer(unsafe.SliceData(instantSeries))))

	// Assert
	require.Equal(s.T(), cppbridge.DataStorageQueryStatusSuccess, result.Status)

	s.Equal(defaultTimestamp, instantSeries[0].Timestamp)
	s.Equal(series[2].Sample, cppbridge.Sample{Timestamp: instantSeries[1].Timestamp, Value: instantSeries[1].Value})
	s.Equal(series[5].Sample, cppbridge.Sample{Timestamp: instantSeries[2].Timestamp, Value: instantSeries[2].Value})
	s.Equal(series[6].Sample, cppbridge.Sample{Timestamp: instantSeries[3].Timestamp, Value: instantSeries[3].Value})
}

func (s *HeadSuite) TestQueryFirstTimestampsWithEmptySeriesIds() {
	// Arrange

	// Act
	s.dataStorage.QueryFirstTimestamps(nil, nil)

	// Assert
}

func (s *HeadSuite) TestQueryFirstTimestamps() {
	// Arrange
	s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "1").Build())
	s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "2").Build())

	s.dataStorage.Encode(0, 5, 1.0)
	s.dataStorage.Encode(0, 9, 1.0)
	s.dataStorage.Encode(1, 2, 2.0)
	s.dataStorage.Encode(1, 7, 2.0)

	// Act
	timestamps := make([]int64, 2)
	s.dataStorage.QueryFirstTimestamps([]uint32{1, 0}, timestamps)

	// Assert
	s.Equal([]int64{2, 5}, timestamps)
}

func (s *HeadSuite) TestQueryFirstTimestampsInFinalizedChunk() {
	// Arrange
	s.lss.FindOrEmplace(model.NewLabelSetBuilder().Set("job", "1").Build())

	s.dataStorage.Encode(0, 9, 1.0)
	s.dataStorage.Encode(0, 5, 1.0)

	s.dataStorage.MergeOutOfOrderChunks()

	// Act
	timestamps := make([]int64, 1)
	s.dataStorage.QueryFirstTimestamps([]uint32{0}, timestamps)

	// Assert
	s.Equal([]int64{5}, timestamps)
}
