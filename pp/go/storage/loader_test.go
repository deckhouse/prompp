package storage_test

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
	"github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/appender"
	"github.com/prometheus/prometheus/pp/go/storage/catalog"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard/wal"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard/wal/writer"
	"github.com/prometheus/prometheus/pp/go/storage/storagetest"
	"github.com/prometheus/prometheus/pp/go/util"

	prom_storage "github.com/prometheus/prometheus/storage"
)

type idGeneratorStub struct {
	uuid uuid.UUID
}

func newIDGeneratorStub() *idGeneratorStub {
	return &idGeneratorStub{
		uuid: uuid.New(),
	}
}

func (g *idGeneratorStub) Generate() uuid.UUID {
	return g.uuid
}

func (g *idGeneratorStub) last() string {
	return g.uuid.String()
}

type HeadLoadSuite struct {
	suite.Suite
	dataDir         string
	clock           clockwork.Clock
	headIDGenerator *idGeneratorStub
	catalog         *catalog.Catalog
}

func TestHeadLoadSuite(t *testing.T) {
	suite.Run(t, new(HeadLoadSuite))
}

func (s *HeadLoadSuite) SetupTest() {
	dataDir, err := storagetest.CreateDataDirectory(s.T().TempDir())
	s.Require().NoError(err)
	s.dataDir = dataDir

	s.clock = clockwork.NewFakeClockAt(time.Now())
	s.headIDGenerator = newIDGeneratorStub()
	s.createCatalog()
}

func (s *HeadLoadSuite) createCatalog() {
	ctlg, err := storagetest.CreateCatalog(s.clock, filepath.Join(s.dataDir, "catalog.log"), s.headIDGenerator)
	s.Require().NoError(err)
	s.catalog = ctlg
}

func (s *HeadLoadSuite) headDir() string {
	return filepath.Join(s.dataDir, s.headIDGenerator.last())
}

func (s *HeadLoadSuite) createHead(unloadDataStorageInterval time.Duration) (*storage.Head, error) {
	return storage.NewBuilder(
		s.catalog,
		s.dataDir,
		storagetest.MaxSegmentSize,
		prometheus.DefaultRegisterer,
		unloadDataStorageInterval,
	).Build(0, storagetest.NumberOfShards)
}

func (s *HeadLoadSuite) loadNonWritableHead() (*storage.Head, error) {
	rec, err := s.catalog.Create(1)
	s.Require().NoError(err)
	headDir := filepath.Join(s.dataDir, rec.Dir())
	s.Require().NoError(os.Mkdir(headDir, 0o777))
	shardFilePath := storage.GetShardWalFilename(headDir, 0)
	shardFile, err := util.CreateFileAppender(shardFilePath, 0o666)
	s.Require().NoError(err)

	_, err = writer.WriteHeader(shardFile, wal.FileFormatVersion, cppbridge.EncodersVersion()-1)
	s.Require().NoError(err)
	s.Require().NoError(shardFile.Close())

	loader := storage.NewLoader(s.dataDir, storagetest.MaxSegmentSize, prometheus.DefaultRegisterer, storagetest.UnloadDataStorageInterval)
	return loader.Load(rec, 0)
}

func (s *HeadLoadSuite) mustCreateHead(unloadDataStorageInterval time.Duration) *storage.Head {
	h, err := s.createHead(unloadDataStorageInterval)
	s.Require().NoError(err)

	s.catalog.SetStatus(h.ID(), catalog.StatusActive)

	return h
}

func (s *HeadLoadSuite) loadHead(unloadDataStorageInterval time.Duration) (*storage.Head, error) {
	record, err := s.catalog.Get(s.headIDGenerator.last())
	s.Require().NoError(err)

	return storage.NewLoader(s.dataDir, storagetest.MaxSegmentSize, prometheus.DefaultRegisterer, unloadDataStorageInterval).Load(record, 0)
}

func (s *HeadLoadSuite) mustLoadHead(unloadDataStorageInterval time.Duration) *storage.Head {
	loadedHead, err := s.loadHead(unloadDataStorageInterval)
	s.Require().NoError(err)

	return loadedHead
}

func (s *HeadLoadSuite) lockFileForCreation(fileName string) {
	s.Require().NoError(os.RemoveAll(fileName))
	s.Require().NoError(os.Mkdir(fileName, os.ModeDir))
}

func (s *HeadLoadSuite) appendTimeSeries(head *storage.Head, timeSeries []storagetest.TimeSeries) {
	storagetest.MustAppendTimeSeries(s.T().Context(), s.Require().NoError, head, timeSeries)
}

func (*HeadLoadSuite) shards(head *storage.Head) (result []*shard.Shard) {
	for sd := range head.RangeShards() {
		result = append(result, sd)
	}

	return result
}

func (s *HeadLoadSuite) TestErrorCreateShardFileInOneShard() {
	// Arrange
	s.Require().NoError(os.Mkdir(s.headDir(), 0), os.ModeDir)
	s.lockFileForCreation(storage.GetShardWalFilename(s.headDir(), 0))

	// Act
	head, err := s.createHead(0)

	// Assert
	s.Require().Error(err)
	s.Nil(head)
}

func (s *HeadLoadSuite) TestErrorOpenShardFileInOneShard() {
	// Arrange
	sourceHead := s.mustCreateHead(0)
	s.NoError(sourceHead.Close())

	s.Require().NoError(os.Remove(storage.GetShardWalFilename(s.headDir(), 0)))

	// Act
	head, err := s.loadHead(0)

	// Assert
	s.Require().Error(err)
	s.Nil(s.shards(head)[0].UnloadedDataStorage())
	s.Require().NoError(head.Close())
}

func (s *HeadLoadSuite) TestErrorOpenShardFileInAllShards() {
	// Arrange
	sourceHead := s.mustCreateHead(0)
	s.NoError(sourceHead.Close())

	s.Require().NoError(os.Remove(storage.GetShardWalFilename(s.headDir(), 0)))
	s.Require().NoError(os.Remove(storage.GetShardWalFilename(s.headDir(), 1)))

	// Act
	head, err := s.loadHead(0)

	// Assert
	s.Require().Error(err)
	s.Nil(s.shards(head)[0].UnloadedDataStorage())
	s.Nil(s.shards(head)[1].UnloadedDataStorage())
	s.Require().NoError(head.Close())
}

func (s *HeadLoadSuite) TestLoadWithDisabledDataUnloading() {
	// Arrange
	sourceHead := s.mustCreateHead(0)
	s.appendTimeSeries(sourceHead, []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "wal_metric"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 1},
				{Timestamp: 1, Value: 2},
				{Timestamp: 2, Value: 3},
			},
		},
	})
	s.Require().NoError(sourceHead.Close())

	// Act
	loadedHead := s.mustLoadHead(0)

	queryResult := s.shards(loadedHead)[0].DataStorage().Query(cppbridge.DataStorageQuery{
		StartTimestampMs: 0,
		EndTimestampMs:   2,
		LabelSetIDs:      []uint32{0},
	}, cppbridge.NoDownsampling, &prom_storage.SelectHints{})
	defer queryResult.SerializedData.Close()

	err := loadedHead.Close()

	// Assert
	s.Require().NoError(err)
	s.Nil(s.shards(loadedHead)[0].UnloadedDataStorage())
	s.Nil(s.shards(loadedHead)[0].PinnedSeriesStorage())
	s.Nil(s.shards(loadedHead)[1].UnloadedDataStorage())
	s.Nil(s.shards(loadedHead)[1].PinnedSeriesStorage())
	s.Equal(cppbridge.DataStorageQueryStatusSuccess, queryResult.Status)
	s.Equal(storagetest.SamplesMap{
		0: []cppbridge.Sample{
			{Timestamp: 0, Value: 1},
			{Timestamp: 1, Value: 2},
			{Timestamp: 2, Value: 3},
		},
	}, storagetest.GetSamplesFromSerializedData(queryResult.SerializedData))
	s.Equal([]cppbridge.Labels{
		{{Name: "__name__", Value: "wal_metric"}},
	}, s.shards(loadedHead)[0].LSS().Target().GetLabelSets([]uint32{0}).LabelsSets())
}

func (s *HeadLoadSuite) TestAppendAfterLoad() {
	// Arrange
	sourceHead := s.mustCreateHead(0)
	s.appendTimeSeries(sourceHead, []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "wal_metric"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 1},
				{Timestamp: 1, Value: 2},
				{Timestamp: 2, Value: 3},
			},
		},
	})
	walPath := storage.GetShardWalFilename(s.headDir(), 0)
	walBefore, err := os.Stat(walPath)
	s.Require().NoError(err)
	s.Positive(walBefore.Size())
	s.Equal(walBefore.Size(), s.shards(sourceHead)[0].WalCurrentSize())
	s.Require().NoError(sourceHead.Close())

	// Act
	loadedHead := s.mustLoadHead(0)
	loadedShard := s.shards(loadedHead)[0]
	s.Equal(walBefore.Size(), loadedShard.WalCurrentSize())
	s.appendTimeSeries(loadedHead, []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "wal_metric"),
			Samples: []cppbridge.Sample{
				{Timestamp: 3, Value: 4},
			},
		},
	})
	walAfter, err := os.Stat(walPath)
	s.Require().NoError(err)
	s.Greater(walAfter.Size(), walBefore.Size())
	s.Equal(walAfter.Size(), loadedShard.WalCurrentSize())

	var observedSize int64
	var reader sync.WaitGroup
	reader.Go(func() {
		observedSize = loadedShard.WalCurrentSize()
	})
	closeErr := loadedShard.CloseWal()
	reader.Wait()
	s.Require().NoError(closeErr)
	s.Contains([]int64{0, walAfter.Size()}, observedSize)
	s.Zero(loadedShard.WalCurrentSize())

	queryResult := loadedShard.DataStorage().Query(cppbridge.DataStorageQuery{
		StartTimestampMs: 0,
		EndTimestampMs:   4,
		LabelSetIDs:      []uint32{0},
	}, cppbridge.NoDownsampling, &prom_storage.SelectHints{})
	defer queryResult.SerializedData.Close()

	err = loadedHead.Close()

	// Assert
	s.Require().NoError(err)
	s.Equal(cppbridge.DataStorageQueryStatusSuccess, queryResult.Status)
	s.Equal(storagetest.SamplesMap{
		0: []cppbridge.Sample{
			{Timestamp: 0, Value: 1},
			{Timestamp: 1, Value: 2},
			{Timestamp: 2, Value: 3},
			{Timestamp: 3, Value: 4},
		},
	}, storagetest.GetSamplesFromSerializedData(queryResult.SerializedData))
	s.Equal([]cppbridge.Labels{
		{{Name: "__name__", Value: "wal_metric"}},
	}, loadedShard.LSS().Target().GetLabelSets([]uint32{0}).LabelsSets())
}

// TestTimeIntervalAfterLoad checks that a loaded head reports the time interval of the restored data.
func (s *HeadLoadSuite) TestTimeIntervalAfterLoad() {
	// Arrange
	s.createHeadWithRestorableSamples()

	// Act
	loadedHead := s.mustLoadHead(0)
	timeInterval := services.HeadTimeInterval(loadedHead)

	err := loadedHead.Close()

	// Assert
	s.Require().NoError(err)
	s.Equal(cppbridge.TimeInterval{MinT: 100, MaxT: 200}, timeInterval)
}

// TestTimeIntervalAfterAppendToLoadedHead checks that the time interval of a loaded head covers the
// restored data as well as the appended data, without reading the interval in between. Restoring from
// the wal does not maintain the cached interval of the data storage, so it is computed on load;
// an append widens it instead of replacing it with the bounds of its own samples.
func (s *HeadLoadSuite) TestTimeIntervalAfterAppendToLoadedHead() {
	// Arrange
	s.createHeadWithRestorableSamples()
	loadedHead := s.mustLoadHead(0)

	// Act
	s.appendTimeSeries(loadedHead, []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "wal_metric"),
			Samples: []cppbridge.Sample{
				{Timestamp: 300, Value: 3},
			},
		},
	})
	timeInterval := services.HeadTimeInterval(loadedHead)

	err := loadedHead.Close()

	// Assert
	s.Require().NoError(err)
	s.Equal(cppbridge.TimeInterval{MinT: 100, MaxT: 300}, timeInterval)
}

// createHeadWithRestorableSamples writes a series spanning [100, 200] to a head and closes it,
// leaving the wal to be restored by a load.
func (s *HeadLoadSuite) createHeadWithRestorableSamples() {
	sourceHead := s.mustCreateHead(0)
	s.appendTimeSeries(sourceHead, []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "wal_metric"),
			Samples: []cppbridge.Sample{
				{Timestamp: 100, Value: 1},
				{Timestamp: 200, Value: 2},
			},
		},
	})
	s.Require().NoError(sourceHead.Close())
}

func (s *HeadLoadSuite) TestLoadWithEnabledDataUnloading() {
	// Arrange
	sourceHead := s.mustCreateHead(0)
	s.appendTimeSeries(sourceHead, []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "wal_metric"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 1},
				{Timestamp: 1, Value: 2},
				{Timestamp: 2, Value: 3},
			},
		},
	})
	s.appendTimeSeries(sourceHead, []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "wal_metric"),
			Samples: []cppbridge.Sample{
				{Timestamp: 100, Value: 1},
				{Timestamp: 101, Value: 2},
				{Timestamp: 102, Value: 3},
			},
		},
	})

	s.Require().NoError(sourceHead.Close())

	// Act
	loadedHead := s.mustLoadHead(storagetest.UnloadDataStorageInterval)

	// Assert
	s.Require().NotNil(s.shards(loadedHead)[0].UnloadedDataStorage())
	s.Require().NotNil(s.shards(loadedHead)[1].UnloadedDataStorage())
	s.True(s.shards(loadedHead)[0].UnloadedDataStorage().IsEmpty())
	s.True(s.shards(loadedHead)[1].UnloadedDataStorage().IsEmpty())
	s.Require().NoError(loadedHead.Close())
}

func (s *HeadLoadSuite) TestLoadWithDataUnloading() {
	// Arrange
	sourceHead := s.mustCreateHead(storagetest.UnloadDataStorageInterval)
	s.appendTimeSeries(sourceHead, []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "wal_metric"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 1},
				{Timestamp: 1, Value: 2},
				{Timestamp: 2, Value: 3},
			},
		},
	})
	s.appendTimeSeries(sourceHead, []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "wal_metric"),
			Samples: []cppbridge.Sample{
				{Timestamp: 100, Value: 1},
				{Timestamp: 101, Value: 2},
				{Timestamp: 102, Value: 3},
			},
		},
	})

	s.Require().NoError(services.UnloadUnusedSeriesDataWithHead(sourceHead))
	s.Require().NoError(sourceHead.Close())

	// Act
	loadedHead := s.mustLoadHead(storagetest.UnloadDataStorageInterval)

	// Assert
	s.NotNil(s.shards(loadedHead)[0].UnloadedDataStorage())
	s.NotNil(s.shards(loadedHead)[1].UnloadedDataStorage())
	s.False(s.shards(loadedHead)[0].UnloadedDataStorage().IsEmpty())
	s.True(s.shards(loadedHead)[1].UnloadedDataStorage().IsEmpty())
	s.Require().NoError(loadedHead.Close())
}

func (s *HeadLoadSuite) TestErrorDataUnloading() {
	// Arrange
	sourceHead := s.mustCreateHead(storagetest.UnloadDataStorageInterval)
	s.appendTimeSeries(sourceHead, []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "wal_metric"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 1},
				{Timestamp: 1, Value: 2},
				{Timestamp: 2, Value: 3},
			},
		},
	})
	s.appendTimeSeries(sourceHead, []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "wal_metric"),
			Samples: []cppbridge.Sample{
				{Timestamp: 100, Value: 1},
				{Timestamp: 101, Value: 2},
				{Timestamp: 102, Value: 3},
			},
		},
	})

	s.Require().NoError(services.UnloadUnusedSeriesDataWithHead(sourceHead))
	s.Require().NoError(sourceHead.Close())

	// Act
	s.lockFileForCreation(storage.GetUnloadedDataStorageFilename(s.headDir(), 0))
	s.lockFileForCreation(storage.GetUnloadedDataStorageFilename(s.headDir(), 1))
	loadedHead, err := s.loadHead(storagetest.UnloadDataStorageInterval)

	// Assert
	s.Require().Error(err)
	s.NotNil(s.shards(loadedHead)[0].UnloadedDataStorage())
	s.NotNil(s.shards(loadedHead)[1].UnloadedDataStorage())
	s.Require().NoError(loadedHead.Close())
}

func (s *HeadLoadSuite) TestInvalidEncoderVersion() {
	// Arrange
	// Act
	head, err := s.loadNonWritableHead()
	// Assert
	s.Require().ErrorIs(err, cppbridge.ErrInvalidEncoderVersion)
	s.Require().NoError(head.Close())
}

func (s *HeadLoadSuite) TestLoadWalV2() {
	rec, err := s.catalog.Create(1)
	s.Require().NoError(err)
	headDir := filepath.Join(s.dataDir, rec.Dir())
	s.Require().NoError(os.Mkdir(headDir, 0o777))
	shardFilePath := storage.GetShardWalFilename(headDir, 0)
	shardFile, err := util.CreateFileAppender(shardFilePath, 0o666)
	s.Require().NoError(err)

	shardWalEncoder := cppbridge.NewHeadWalEncoder(0, 0, cppbridge.NewQueryableLssStorage())

	_, err = writer.WriteHeader(shardFile, wal.FileFormatVersionV2, shardWalEncoder.Version())
	s.Require().NoError(err)

	encodedSegment, err := shardWalEncoder.Finalize()
	s.Require().NoError(err)

	encodedSegment.SetSegmentID(rec.NextSegmentID())
	_, err = writer.WriteSegmentV2(shardFile, encodedSegment)
	s.Require().NoError(err)

	s.Require().NoError(shardFile.Close())

	s.Require().Equal(uint16(math.MaxUint16), rec.GetShardBySegmentID(encodedSegment.ID()))

	h, err := storage.NewLoader(
		s.dataDir,
		storagetest.MaxSegmentSize,
		prometheus.DefaultRegisterer,
		storagetest.UnloadDataStorageInterval,
	).Load(rec, 0)
	s.Require().NoError(err)
	s.Require().NoError(h.Close())
	s.Require().Equal(uint16(math.MaxUint16), rec.GetShardBySegmentID(encodedSegment.ID()))
}

// createHeadWithSegmentIDs creates on disk a head in which the shard i contains
// the segments with the through IDs segmentIDsByShard[i], written in the wal format walVersion.
func (s *HeadLoadSuite) createHeadWithSegmentIDs(walVersion uint8, segmentIDsByShard [][]uint32) *catalog.Record {
	rec, err := s.catalog.Create(uint16(len(segmentIDsByShard))) // #nosec G115 // no overflow
	s.Require().NoError(err)
	headDir := filepath.Join(s.dataDir, rec.Dir())
	s.Require().NoError(os.Mkdir(headDir, 0o777))

	for i, segmentIDs := range segmentIDsByShard {
		shardID := uint16(i) // #nosec G115 // no overflow
		shardFile, err := util.CreateFileAppender(storage.GetShardWalFilename(headDir, shardID), 0o666)
		s.Require().NoError(err)

		shardWalEncoder := cppbridge.NewHeadWalEncoder(shardID, 0, cppbridge.NewQueryableLssStorage())
		_, err = writer.WriteHeader(shardFile, walVersion, shardWalEncoder.Version())
		s.Require().NoError(err)

		for _, segmentID := range segmentIDs {
			encodedSegment, err := shardWalEncoder.Finalize()
			s.Require().NoError(err)

			if walVersion == wal.FileFormatVersionV2 {
				encodedSegment.SetSegmentID(segmentID)
				_, err = writer.WriteSegmentV2(shardFile, encodedSegment)
			} else {
				_, err = writer.WriteSegment(shardFile, encodedSegment)
			}
			s.Require().NoError(err)
		}

		s.Require().NoError(shardFile.Close())
	}

	return rec
}

func (s *HeadLoadSuite) loadRecord(rec *catalog.Record) (*storage.Head, error) {
	h, err := storage.NewLoader(
		s.dataDir,
		storagetest.MaxSegmentSize,
		prometheus.DefaultRegisterer,
		storagetest.UnloadDataStorageInterval,
	).Load(rec, 0)
	s.T().Cleanup(func() { s.Require().NoError(h.Close()) })

	return h, err
}

func (s *HeadLoadSuite) TestLoadWalV2DifferentNumberOfSegmentsInShards() {
	// Arrange
	rec := s.createHeadWithSegmentIDs(wal.FileFormatVersionV2, [][]uint32{{0, 2, 3}, {1}})

	// Act
	h, err := s.loadRecord(rec)

	// Assert
	s.Require().NoError(err)
	s.False(h.IsReadOnly())
	s.Equal(uint16(0), rec.GetShardBySegmentID(0))
	s.Equal(uint16(1), rec.GetShardBySegmentID(1))
	s.Equal(uint16(0), rec.GetShardBySegmentID(2))
	s.Equal(uint16(0), rec.GetShardBySegmentID(3))
	s.Equal(uint32(4), rec.NextSegmentID())
}

func (s *HeadLoadSuite) TestLoadWalV2WithoutSegmentsStartsSegmentIDsFromZero() {
	// Arrange
	rec := s.createHeadWithSegmentIDs(wal.FileFormatVersionV2, [][]uint32{{}, {}})

	// Act
	h, err := s.loadRecord(rec)

	// Assert
	s.Require().NoError(err)
	s.False(h.IsReadOnly())
	s.Equal(uint32(0), rec.NextSegmentID())
}

func (s *HeadLoadSuite) TestLoadWalV2DuplicateSegmentIDInShards() {
	// Arrange
	rec := s.createHeadWithSegmentIDs(wal.FileFormatVersionV2, [][]uint32{{0, 1}, {1}})

	// Act
	h, err := s.loadRecord(rec)

	// Assert
	s.Require().ErrorContains(err, "segment ids mismatch")
	s.True(h.IsReadOnly())
}

func (s *HeadLoadSuite) TestLoadWalV2MissingFirstSegmentID() {
	// Arrange
	rec := s.createHeadWithSegmentIDs(wal.FileFormatVersionV2, [][]uint32{{1, 2}, {3}})

	// Act
	h, err := s.loadRecord(rec)

	// Assert
	s.Require().ErrorContains(err, "missing segments by shard")
	s.True(h.IsReadOnly())
}

func (s *HeadLoadSuite) TestLoadWalV2MissingFirstSegmentIDAndDuplicateSegmentID() {
	// Arrange
	rec := s.createHeadWithSegmentIDs(wal.FileFormatVersionV2, [][]uint32{{1, 2}, {2}})

	// Act
	h, err := s.loadRecord(rec)

	// Assert
	s.Require().ErrorContains(err, "missing segments by shard")
	s.True(h.IsReadOnly())
}

func (s *HeadLoadSuite) TestLoadWalV2MissingSegmentID() {
	// Arrange
	rec := s.createHeadWithSegmentIDs(wal.FileFormatVersionV2, [][]uint32{{0, 1}, {3}})

	// Act
	h, err := s.loadRecord(rec)

	// Assert
	s.Require().ErrorContains(err, "missing segments by shard")
	s.True(h.IsReadOnly())
}

func (s *HeadLoadSuite) TestLoadWalV2NonIncreasingSegmentIDsInShard() {
	// Arrange
	rec := s.createHeadWithSegmentIDs(wal.FileFormatVersionV2, [][]uint32{{1, 0}, {2}})

	// Act
	h, err := s.loadRecord(rec)

	// Assert
	s.Require().ErrorContains(err, "segment id 0 is not greater than previous 1")
	s.True(h.IsReadOnly())
}

func (s *HeadLoadSuite) TestLoadWalV2CorruptedShardTailReportsOnlyShardError() {
	// Arrange
	rec := s.createHeadWithSegmentIDs(wal.FileFormatVersionV2, [][]uint32{{0, 2}, {1}})
	shardFilePath := storage.GetShardWalFilename(filepath.Join(s.dataDir, rec.Dir()), 0)
	shardFile, err := os.OpenFile(shardFilePath, os.O_APPEND|os.O_WRONLY, 0o666)
	s.Require().NoError(err)
	_, err = shardFile.Write([]byte{0xff, 0xff, 0xff})
	s.Require().NoError(err)
	s.Require().NoError(shardFile.Close())

	// Act
	h, err := s.loadRecord(rec)

	// Assert
	s.Require().Error(err)
	s.NotContains(err.Error(), "segment ids mismatch")
	s.NotContains(err.Error(), "missing segments by shard")
	s.Require().ErrorContains(err, "failed to read segment")
	s.True(h.IsReadOnly())
}

func (s *HeadLoadSuite) TestLoadWalV1DifferentNumberOfSegmentsInShards() {
	// Arrange
	rec := s.createHeadWithSegmentIDs(wal.FileFormatVersion, [][]uint32{{0, 1}, {0}})

	// Act
	h, err := s.loadRecord(rec)

	// Assert
	s.Require().ErrorContains(err, "segment count mismatch")
	s.True(h.IsReadOnly())
}

func (s *HeadLoadSuite) TestLoadWalV2AfterCommitsOfExhaustedShardOnly() {
	// Arrange
	storage.EnableWalWriterV2()
	s.T().Cleanup(storage.DisableWalWriterV2)
	sourceHead := s.mustCreateHead(0)
	headAppender := appender.New(sourceHead, services.CFViaRangeByMask, appender.Stats{})
	state := cppbridge.NewStateV2WithoutLock()
	statelessRelabeler, err := cppbridge.NewStatelessRelabeler([]*cppbridge.RelabelConfig{})
	s.Require().NoError(err)
	state.SetStatelessRelabeler(statelessRelabeler)

	const numberOfExhaustedSegments = 3
	timeSeries := make([]model.TimeSeries, 0, numberOfExhaustedSegments*storagetest.MaxSegmentSize)
	for ts := range uint64(numberOfExhaustedSegments * storagetest.MaxSegmentSize) {
		timeSeries = append(timeSeries, model.TimeSeries{
			LabelSet:  model.NewLabelSetBuilder().Set("__name__", "wal_metric").Build(),
			Timestamp: ts,
			Value:     1,
		})
	}

	// every append exhausts the segment limit of shard 0 only
	for i := range numberOfExhaustedSegments {
		batch := timeSeries[i*int(storagetest.MaxSegmentSize) : (i+1)*int(storagetest.MaxSegmentSize)]
		_, err = headAppender.Append(s.T().Context(), storagetest.NewIncomingData(s.Require().NoError, batch), state, false)
		s.Require().NoError(err)
	}
	s.Require().NoError(services.CFSViaRange(sourceHead))
	s.Require().NoError(sourceHead.Close())

	// Act
	loadedHead := s.mustLoadHead(0)
	s.T().Cleanup(func() { s.Require().NoError(loadedHead.Close()) })
	queryResult := s.shards(loadedHead)[0].DataStorage().Query(cppbridge.DataStorageQuery{
		StartTimestampMs: 0,
		EndTimestampMs:   math.MaxInt64,
		LabelSetIDs:      []uint32{0},
	}, cppbridge.NoDownsampling, &prom_storage.SelectHints{})
	defer queryResult.SerializedData.Close()

	record, err := s.catalog.Get(loadedHead.ID())
	s.Require().NoError(err)
	segmentsByShard := make([]uint16, 0, numberOfExhaustedSegments+storagetest.NumberOfShards)
	for sid := uint32(0); record.GetShardBySegmentID(sid) != math.MaxUint16; sid++ {
		segmentsByShard = append(segmentsByShard, record.GetShardBySegmentID(sid))
	}

	// Assert
	s.False(loadedHead.IsReadOnly())
	s.Equal([]uint16{0, 0, 0, 0, 1}, segmentsByShard)
	s.Equal(cppbridge.DataStorageQueryStatusSuccess, queryResult.Status)
	s.Len(storagetest.GetSamplesFromSerializedData(queryResult.SerializedData)[0], len(timeSeries))
}

type EnsureSameErrorTypesTestSuite struct {
	suite.Suite
}

func TestEnsureSameErrorTypesTestSuite(t *testing.T) {
	suite.Run(t, new(EnsureSameErrorTypesTestSuite))
}

func (s *EnsureSameErrorTypesTestSuite) TestEnsureSameErrorTypesNoErrors() {
	// Arrange
	targetErr := errors.New("target error")
	var errs []error

	// Act
	err := storage.EnsureSameErrorTypes(errs, targetErr)

	// Assert
	s.Require().NoError(err)
}

func (s *EnsureSameErrorTypesTestSuite) TestEnsureSameErrorTypesSingleNonTargetError() {
	// Arrange
	targetErr := errors.New("target error")
	anotherErr := errors.New("another error")
	errs := []error{anotherErr}

	// Act
	err := storage.EnsureSameErrorTypes(errs, targetErr)

	// Assert
	s.Require().Error(err)
	s.Require().ErrorIs(err, anotherErr)
	s.Require().NotErrorIs(err, targetErr)
}

func (s *EnsureSameErrorTypesTestSuite) TestEnsureSameErrorTypesAllErrorsOfTargetType() {
	// Arrange
	targetErr := errors.New("target error")
	errs := []error{fmt.Errorf("err1: %w", targetErr), fmt.Errorf("err2: %w", targetErr)}

	// Act
	err := storage.EnsureSameErrorTypes(errs, targetErr)

	// Assert
	s.Require().Error(err)
	s.Require().ErrorIs(err, targetErr)
}

func (s *EnsureSameErrorTypesTestSuite) TestEnsureSameErrorTypesNotAllErrorsOfTargetType() {
	// Arrange
	targetErr := errors.New("target error")
	anotherErr := errors.New("another error")
	errs := []error{fmt.Errorf("err1: %w", targetErr), fmt.Errorf("err2: %w", anotherErr)}

	// Act
	resultErr := storage.EnsureSameErrorTypes(errs, targetErr)

	// Assert
	s.Require().Error(resultErr)
	s.Require().ErrorIs(resultErr, anotherErr)
	s.Require().NotErrorIs(resultErr, targetErr)
}
