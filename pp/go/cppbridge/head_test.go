package cppbridge_test

import (
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"github.com/prometheus/prometheus/model/labels"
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
	require.Equal(s.T(), cppbridge.DataStorageQueryStatusSuccess, result.Status)

	s.Equal(defaultTimestamp, instantSeries[0].Timestamp)
	s.Equal(cppbridge.Sample{Timestamp: instantSeries[1].Timestamp, Value: instantSeries[1].Value}, series[2].Sample)
	s.Equal(cppbridge.Sample{Timestamp: instantSeries[2].Timestamp, Value: instantSeries[2].Value}, series[5].Sample)
	s.Equal(cppbridge.Sample{Timestamp: instantSeries[3].Timestamp, Value: instantSeries[3].Value}, series[6].Sample)
	s.Equal("zero", labels.FromSerialized(batch.At(0)).Get("job"))
	s.Equal("three", labels.FromSerialized(batch.At(3)).Get("job"))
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
			})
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
