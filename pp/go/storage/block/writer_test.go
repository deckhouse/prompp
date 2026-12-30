package block_test

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/oklog/ulid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/block"
	"github.com/prometheus/prometheus/pp/go/storage/catalog"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
	"github.com/prometheus/prometheus/pp/go/storage/storagetest"
	"github.com/prometheus/prometheus/tsdb"
)

const (
	numberOfShards uint16 = 1

	maxSegmentSize uint32 = 1024

	unloadDataStorageInterval time.Duration = time.Second

	blockDuration = 2 * time.Hour
)

type WriterSuite struct {
	suite.Suite
	dataDir     string
	head        *storage.Head
	blockWriter *block.Writer[*shard.Shard]
}

func TestMain(m *testing.M) {
	code := m.Run()
	// The head's data storage, encoders and index writer are C++-backed objects owned through
	// runtime finalizers. Under -asan LeakSanitizer runs its check at process exit, where these
	// finalizers may not have run yet, so it reports the still-alive C++ allocations as leaks.
	// Force a few GC cycles and give the finalizer goroutine a chance to free them first.
	for i := 0; i < 3; i++ {
		runtime.GC()
		time.Sleep(100 * time.Millisecond)
	}
	os.Exit(code)
}

func TestWriterSuite(t *testing.T) {
	suite.Run(t, new(WriterSuite))
}

func (s *WriterSuite) SetupTest() {
	s.dataDir = s.createDataDirectory()
	s.head = s.mustCreateHead()
	s.blockWriter = block.NewWriter[*shard.Shard](
		s.dataDir,
		block.DefaultChunkSegmentSize,
		blockDuration,
		0,
		0,
		clockwork.NewRealClock(),
		prometheus.DefaultRegisterer,
	)
}

func (s *WriterSuite) TearDownTest() {
	// Close the head so its background goroutines stop and release the references that keep the
	// C++-backed shards, data storage and encoders alive; otherwise they are never collected and
	// their finalizers never run, which -asan LeakSanitizer reports as leaks at process exit.
	if s.head != nil {
		s.Require().NoError(s.head.Close())
		s.head = nil
	}
}

func (s *WriterSuite) createDataDirectory() string {
	dataDir := filepath.Join(s.T().TempDir(), "data")
	s.Require().NoError(os.MkdirAll(dataDir, os.ModeDir))
	return dataDir
}

func (s *WriterSuite) mustCreateCatalog() *catalog.Catalog {
	l, err := catalog.NewFileLogV2(filepath.Join(s.dataDir, "catalog.log"))
	s.Require().NoError(err)

	c, err := catalog.New(
		clockwork.NewFakeClock(),
		l,
		&catalog.DefaultIDGenerator{},
		catalog.DefaultMaxLogFileSize,
		nil,
	)
	s.Require().NoError(err)

	return c
}

func (s *WriterSuite) mustCreateHead() *storage.Head {
	h, err := storage.NewBuilder(
		s.mustCreateCatalog(),
		s.dataDir,
		maxSegmentSize,
		prometheus.DefaultRegisterer,
		unloadDataStorageInterval,
	).Build(0, numberOfShards)
	s.Require().NoError(err)
	return h
}

func (s *WriterSuite) mustReadFile(filename string) []byte {
	b, err := os.ReadFile(filename)
	s.Require().NoError(err)
	return b
}

func (s *WriterSuite) mustReadBlockMeta(filename string) tsdb.BlockMeta {
	var meta tsdb.BlockMeta
	s.NoError(json.Unmarshal(s.mustReadFile(filename), &meta))
	return meta
}

func (s *WriterSuite) shard() *shard.Shard {
	for sd := range s.head.RangeShards() {
		return sd
	}

	return nil
}

func (s *WriterSuite) fillHead() {
	ts := time.UnixMilli(1753805651969)
	storagetest.MustAppendTimeSeries(s.T().Context(), s.Require().NoError, s.head, []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "value1"),
			Samples: []cppbridge.Sample{
				{Timestamp: ts.UnixMilli(), Value: 0},
				{Timestamp: ts.Add(time.Minute).UnixMilli(), Value: 1},
				{Timestamp: ts.Add(time.Hour * 2).UnixMilli(), Value: 2},
			},
		},
		{
			Labels: labels.FromStrings("__name__", "value2"),
			Samples: []cppbridge.Sample{
				{Timestamp: ts.UnixMilli(), Value: 0},
				{Timestamp: ts.Add(time.Minute).UnixMilli(), Value: 1},
				{Timestamp: ts.Add(time.Hour * 2).UnixMilli(), Value: 2},
			},
		},
	})
}

func (s *WriterSuite) assertWrittenBlocks(blocks []block.WrittenBlock, err error) {
	s.Require().NoError(err)

	s.Require().Len(blocks, 2)

	meta1 := s.mustReadBlockMeta(blocks[0].MetaFilename())
	s.Equal(tsdb.BlockMeta{
		MinTime: 1753805651969,
		MaxTime: 1753805711970,
		Stats: tsdb.BlockStats{
			NumSamples: 4,
			NumSeries:  2,
			NumChunks:  2,
		},
		ULID: meta1.ULID,
		Compaction: tsdb.BlockMetaCompaction{
			Level:   1,
			Sources: []ulid.ULID{meta1.ULID},
		},
		Version: 1,
	}, meta1)

	meta2 := s.mustReadBlockMeta(blocks[1].MetaFilename())
	s.Equal(tsdb.BlockMeta{
		MinTime: 1753812851969,
		MaxTime: 1753812851970,
		Stats: tsdb.BlockStats{
			NumSamples: 2,
			NumSeries:  2,
			NumChunks:  2,
		},
		ULID: meta2.ULID,
		Compaction: tsdb.BlockMetaCompaction{
			Level:   1,
			Sources: []ulid.ULID{meta2.ULID},
		},
		Version: 1,
	}, meta2)

	s.Equal([]byte{
		0xba, 0xaa, 0xd7, 0x00, 0x02, 0x00, 0x00, 0x00, 0x1c, 0x00, 0x00, 0x00, 0x04, 0x00, 0x08, 0x5f,
		0x5f, 0x6e, 0x61, 0x6d, 0x65, 0x5f, 0x5f, 0x06, 0x76, 0x61, 0x6c, 0x75, 0x65, 0x31, 0x06, 0x76,
		0x61, 0x6c, 0x75, 0x65, 0x32, 0x4b, 0x1c, 0x0b, 0x1f, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x0e, 0x01, 0x01, 0x02, 0x01, 0x82, 0x80, 0xb4, 0xef, 0x8a, 0x66, 0xe0, 0xd4, 0x03, 0x08, 0xfc,
		0x04, 0xb8, 0xde, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x0e, 0x01, 0x01, 0x03, 0x01, 0x82, 0x80, 0xb4, 0xef, 0x8a, 0x66, 0xe0, 0xd4, 0x03, 0x24, 0xa0,
		0x8b, 0x2d, 0xe0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x10, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00, 0x02,
		0x00, 0x00, 0x00, 0x03, 0xfc, 0x41, 0x54, 0x42, 0x00, 0x00, 0x00, 0x0c, 0x00, 0x00, 0x00, 0x02,
		0x00, 0x00, 0x00, 0x03, 0x00, 0x00, 0x00, 0x05, 0xbb, 0x33, 0xcb, 0xd4, 0x00, 0x00, 0x00, 0x08,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x03, 0xa7, 0x69, 0x2e, 0xd2, 0x00, 0x00, 0x00, 0x08,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x05, 0x81, 0xc8, 0xc9, 0x3a, 0x00, 0x00, 0x00, 0x0f,
		0x00, 0x00, 0x00, 0x01, 0x01, 0x08, 0x5f, 0x5f, 0x6e, 0x61, 0x6d, 0x65, 0x5f, 0x5f, 0x70, 0x10,
		0x86, 0x91, 0x1b, 0x00, 0x00, 0x00, 0x2f, 0x00, 0x00, 0x00, 0x03, 0x02, 0x00, 0x00, 0x88, 0x01,
		0x02, 0x08, 0x5f, 0x5f, 0x6e, 0x61, 0x6d, 0x65, 0x5f, 0x5f, 0x06, 0x76, 0x61, 0x6c, 0x75, 0x65,
		0x31, 0x9c, 0x01, 0x02, 0x08, 0x5f, 0x5f, 0x6e, 0x61, 0x6d, 0x65, 0x5f, 0x5f, 0x06, 0x76, 0x61,
		0x6c, 0x75, 0x65, 0x32, 0xac, 0x01, 0xb4, 0x22, 0x64, 0x7c, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x00, 0x05, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x29, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x00, 0x70, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xbc, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x00, 0x88, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xd3, 0x13, 0xb6, 0x16, 0x2c,
	}, s.mustReadFile(blocks[0].IndexFilename()))

	s.Equal([]byte{
		0xba, 0xaa, 0xd7, 0x00, 0x02, 0x00, 0x00, 0x00, 0x1c, 0x00, 0x00, 0x00, 0x04, 0x00, 0x08, 0x5f,
		0x5f, 0x6e, 0x61, 0x6d, 0x65, 0x5f, 0x5f, 0x06, 0x76, 0x61, 0x6c, 0x75, 0x65, 0x31, 0x06, 0x76,
		0x61, 0x6c, 0x75, 0x65, 0x32, 0x4b, 0x1c, 0x0b, 0x1f, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x0c, 0x01, 0x01, 0x02, 0x01, 0x82, 0xf4, 0xa2, 0xf6, 0x8a, 0x66, 0x00, 0x08, 0xbe, 0xfa, 0x4f,
		0x7a, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x0c, 0x01, 0x01, 0x03, 0x01, 0x82, 0xf4, 0xa2, 0xf6, 0x8a, 0x66, 0x00, 0x1e, 0x43, 0x53, 0x14,
		0x58, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x10, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00, 0x02,
		0x00, 0x00, 0x00, 0x03, 0xfc, 0x41, 0x54, 0x42, 0x00, 0x00, 0x00, 0x0c, 0x00, 0x00, 0x00, 0x02,
		0x00, 0x00, 0x00, 0x03, 0x00, 0x00, 0x00, 0x05, 0xbb, 0x33, 0xcb, 0xd4, 0x00, 0x00, 0x00, 0x08,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x03, 0xa7, 0x69, 0x2e, 0xd2, 0x00, 0x00, 0x00, 0x08,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x05, 0x81, 0xc8, 0xc9, 0x3a, 0x00, 0x00, 0x00, 0x0f,
		0x00, 0x00, 0x00, 0x01, 0x01, 0x08, 0x5f, 0x5f, 0x6e, 0x61, 0x6d, 0x65, 0x5f, 0x5f, 0x70, 0x10,
		0x86, 0x91, 0x1b, 0x00, 0x00, 0x00, 0x2f, 0x00, 0x00, 0x00, 0x03, 0x02, 0x00, 0x00, 0x88, 0x01,
		0x02, 0x08, 0x5f, 0x5f, 0x6e, 0x61, 0x6d, 0x65, 0x5f, 0x5f, 0x06, 0x76, 0x61, 0x6c, 0x75, 0x65,
		0x31, 0x9c, 0x01, 0x02, 0x08, 0x5f, 0x5f, 0x6e, 0x61, 0x6d, 0x65, 0x5f, 0x5f, 0x06, 0x76, 0x61,
		0x6c, 0x75, 0x65, 0x32, 0xac, 0x01, 0xb4, 0x22, 0x64, 0x7c, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x00, 0x05, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x29, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x00, 0x70, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xbc, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x00, 0x88, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xd3, 0x13, 0xb6, 0x16, 0x2c,
	}, s.mustReadFile(blocks[1].IndexFilename()))

	s.Equal([]byte{
		0x85, 0xBD, 0x40, 0xDD, 0x01, 0x00, 0x00, 0x00, 0x16, 0x01, 0x00, 0x02, 0x82, 0x80, 0xB4, 0xEF,
		0x8A, 0x66, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xE0, 0xD4, 0x03, 0xC4, 0x57, 0xFE,
		0xC0, 0xEE, 0xF0, 0x5E, 0x16, 0x01, 0x00, 0x02, 0x82, 0x80, 0xB4, 0xEF, 0x8A, 0x66, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0xE0, 0xD4, 0x03, 0xC4, 0x57, 0xFE, 0xC0, 0xEE, 0xF0, 0x5E,
	}, s.mustReadFile(filepath.Join(blocks[0].ChunkDir(), "000000")))

	s.Equal([]byte{
		0x85, 0xBD, 0x40, 0xDD, 0x01, 0x00, 0x00, 0x00, 0x10, 0x01, 0x00, 0x01, 0x82, 0xF4, 0xA2, 0xF6,
		0x8A, 0x66, 0x40, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x29, 0x21, 0xAB, 0xF9, 0x10, 0x01,
		0x00, 0x01, 0x82, 0xF4, 0xA2, 0xF6, 0x8A, 0x66, 0x40, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x29, 0x21, 0xAB, 0xF9,
	}, s.mustReadFile(filepath.Join(blocks[1].ChunkDir(), "000000")))
}

func (s *WriterSuite) TestWrite() {
	// Arrange
	s.fillHead()

	// Act
	block.LsIDBatchSize = 2
	blocks, err := s.blockWriter.Write(s.shard(), s.head.NumberOfShards())

	// Assert
	s.assertWrittenBlocks(blocks, err)
}

func (s *WriterSuite) TestWriteAtTimestampLimits() {
	// Arrange
	storagetest.MustAppendTimeSeries(s.T().Context(), s.Require().NoError, s.head, []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "early"),
			Samples: []cppbridge.Sample{
				{Timestamp: math.MinInt64 + 7, Value: 1},
				{Timestamp: math.MinInt64 + 8, Value: 2},
				{Timestamp: math.MinInt64 + 9, Value: 3},
			},
		},
		{
			Labels:  labels.FromStrings("__name__", "late"),
			Samples: []cppbridge.Sample{{Timestamp: math.MaxInt64 - 1, Value: 1}},
		},
	})
	writer := s.writerWithShortWindows()

	// Act
	blocks, err := writer.Write(s.shard(), s.head.NumberOfShards())

	// Assert
	s.Require().NoError(err)
	s.Require().Len(blocks, 3)
	for i, want := range []struct {
		minTime, maxTime int64
		samples          uint64
	}{
		{minTime: math.MinInt64 + 7, maxTime: math.MinInt64 + 8, samples: 1},
		{minTime: math.MinInt64 + 8, maxTime: math.MinInt64 + 10, samples: 2},
		{minTime: math.MaxInt64 - 1, maxTime: math.MaxInt64, samples: 1},
	} {
		meta := s.mustReadBlockMeta(blocks[i].MetaFilename())
		s.Equal(want.minTime, meta.MinTime)
		s.Equal(want.maxTime, meta.MaxTime)
		s.Equal(want.samples, meta.Stats.NumSamples)
	}
}

func (s *WriterSuite) TestWriteRejectsSampleAtMaxTimestamp() {
	// Arrange
	storagetest.MustAppendTimeSeries(s.T().Context(), s.Require().NoError, s.head, []storagetest.TimeSeries{
		{
			Labels:  labels.FromStrings("__name__", "late"),
			Samples: []cppbridge.Sample{{Timestamp: math.MaxInt64, Value: 1}},
		},
	})
	writer := s.writerWithShortWindows()

	// Act
	_, err := writer.Write(s.shard(), s.head.NumberOfShards())

	// Assert
	s.Require().ErrorContains(err, "no representable exclusive block end")
}

func (s *WriterSuite) TestWriteInBatches() {
	// Arrange
	s.fillHead()

	// Act
	block.LsIDBatchSize = 1
	blocks, err := s.blockWriter.Write(s.shard(), s.head.NumberOfShards())

	// Assert
	s.assertWrittenBlocks(blocks, err)
}

func (s *WriterSuite) TestWriteWithDataUnloading() {
	// Arrange
	s.fillHead()
	s.Require().NoError(services.UnloadUnusedSeriesDataWithHead(s.head))

	// Act
	block.LsIDBatchSize = 2
	blocks, err := s.blockWriter.Write(s.shard(), s.head.NumberOfShards())

	// Assert
	s.assertWrittenBlocks(blocks, err)
}

func (s *WriterSuite) TestWriteWithDataUnloadingInBatches() {
	// Arrange
	s.fillHead()
	s.Require().NoError(services.UnloadUnusedSeriesDataWithHead(s.head))

	// Act
	block.LsIDBatchSize = 1
	blocks, err := s.blockWriter.Write(s.shard(), s.head.NumberOfShards())

	// Assert
	s.assertWrittenBlocks(blocks, err)
}

func (s *WriterSuite) TestSkipEmptyBlock() {
	// Arrange
	storagetest.MustAppendTimeSeries(s.T().Context(), s.Require().NoError, s.head, []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "value1"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 0},
				{Timestamp: blockDuration.Milliseconds() * 2, Value: 1},
			},
		},
	})

	// Act
	blocks, err := s.blockWriter.Write(s.shard(), s.head.NumberOfShards())

	// Assert
	s.Require().NoError(err)
	s.Len(blocks, 2)
}

func (s *WriterSuite) TestCreateWritersOnlyForNonEmptyQuants() {
	// Arrange
	storagetest.MustAppendTimeSeries(s.T().Context(), s.Require().NoError, s.head, []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "value1"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 0},
				{Timestamp: blockDuration.Milliseconds() * 1000, Value: 1},
			},
		},
	})

	// Act
	count, err := s.blockWriter.CreatedWritersCount(s.shard(), s.head.NumberOfShards())

	// Assert
	s.Require().NoError(err)
	s.Equal(2, count)
}

func (s *WriterSuite) TestSkipBlocksBeyondRetention() {
	// Arrange
	storagetest.MustAppendTimeSeries(s.T().Context(), s.Require().NoError, s.head, []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "value1"),
			Samples: []cppbridge.Sample{
				{Timestamp: (10*time.Hour + 15*time.Minute).Milliseconds(), Value: 0},
			},
		},
	})
	blockWriter := block.NewWriter[*shard.Shard](
		s.dataDir,
		block.DefaultChunkSegmentSize,
		blockDuration,
		time.Hour,
		0,
		clockwork.NewFakeClockAt(time.UnixMilli((11*time.Hour + 30*time.Minute).Milliseconds())),
		prometheus.NewRegistry(),
	)

	// Act
	blocks, err := blockWriter.Write(s.shard(), s.head.NumberOfShards())

	// Assert
	s.Require().NoError(err)
	s.Empty(blocks)
}

func (s *WriterSuite) TestKeepBlockThatHoldsRetentionCutoff() {
	// Arrange
	storagetest.MustAppendTimeSeries(s.T().Context(), s.Require().NoError, s.head, []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "value1"),
			Samples: []cppbridge.Sample{
				{Timestamp: (10*time.Hour + 15*time.Minute).Milliseconds(), Value: 0},
				{Timestamp: (10*time.Hour + 45*time.Minute).Milliseconds(), Value: 1},
			},
		},
	})
	blockWriter := block.NewWriter[*shard.Shard](
		s.dataDir,
		block.DefaultChunkSegmentSize,
		blockDuration,
		time.Hour,
		0,
		clockwork.NewFakeClockAt(time.UnixMilli((11*time.Hour + 30*time.Minute).Milliseconds())),
		prometheus.NewRegistry(),
	)

	// Act
	blocks, err := blockWriter.Write(s.shard(), s.head.NumberOfShards())

	// Assert
	s.Require().NoError(err)
	s.Require().Len(blocks, 1)
	s.Equal((10*time.Hour + 15*time.Minute).Milliseconds(), blocks[0].Meta.MinTime)
}

func (s *WriterSuite) TestSkipManyEmptyBlocks() {
	// Arrange
	storagetest.MustAppendTimeSeries(s.T().Context(), s.Require().NoError, s.head, []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "value1"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 0},
				{Timestamp: blockDuration.Milliseconds() * 1000, Value: 1},
			},
		},
	})

	// Act
	blocks, err := s.blockWriter.Write(s.shard(), s.head.NumberOfShards())

	// Assert
	s.Require().NoError(err)
	s.Require().Len(blocks, 2)
	s.Equal(int64(0), blocks[0].Meta.MinTime)
	s.Equal(blockDuration.Milliseconds()*1000, blocks[1].Meta.MinTime)
}

func (s *WriterSuite) TestKeepFutureSamplesOfCutoffQuant() {
	// Arrange
	storagetest.MustAppendTimeSeries(s.T().Context(), s.Require().NoError, s.head, []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "value1"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 0},
				{Timestamp: (3*time.Hour + 45*time.Minute).Milliseconds(), Value: 1},
				{Timestamp: (4 * time.Hour).Milliseconds(), Value: 2},
			},
		},
	})
	blockWriter := block.NewWriter[*shard.Shard](
		s.dataDir,
		block.DefaultChunkSegmentSize,
		blockDuration,
		0,
		blockDuration,
		clockwork.NewFakeClockAt(time.UnixMilli((time.Hour + 15*time.Minute).Milliseconds())),
		prometheus.NewRegistry(),
	)

	// Act
	blocks, err := blockWriter.Write(s.shard(), s.head.NumberOfShards())

	// Assert
	s.Require().NoError(err)
	s.Require().Len(blocks, 2)
	s.Equal(int64(0), blocks[0].Meta.MinTime)
	s.Equal((3*time.Hour + 45*time.Minute).Milliseconds(), blocks[1].Meta.MinTime)
}

func (s *WriterSuite) TestSkipFutureBlocks() {
	// Arrange
	storagetest.MustAppendTimeSeries(s.T().Context(), s.Require().NoError, s.head, []storagetest.TimeSeries{
		{
			Labels: labels.FromStrings("__name__", "value1"),
			Samples: []cppbridge.Sample{
				{Timestamp: 0, Value: 0},
				{Timestamp: blockDuration.Milliseconds(), Value: 1},
				{Timestamp: blockDuration.Milliseconds() * 2, Value: 2},
			},
		},
	})
	registry := prometheus.NewRegistry()
	blockWriter := block.NewWriter[*shard.Shard](
		s.dataDir,
		block.DefaultChunkSegmentSize,
		blockDuration,
		0,
		blockDuration,
		clockwork.NewFakeClockAt(time.UnixMilli(0)),
		registry,
	)

	// Act
	blocks, err := blockWriter.Write(s.shard(), s.head.NumberOfShards())

	// Assert
	s.Require().NoError(err)
	s.Require().Len(blocks, 2)
	s.Equal(int64(0), blocks[0].Meta.MinTime)
	s.Equal(blockDuration.Milliseconds(), blocks[1].Meta.MinTime)
	s.NoError(testutil.GatherAndCompare(registry, strings.NewReader(`
# HELP prompp_block_writer_dropped_future_blocks_total Number of blocks not written because they start later than now plus the future period, rounded down to a block boundary.
# TYPE prompp_block_writer_dropped_future_blocks_total counter
prompp_block_writer_dropped_future_blocks_total{shard_id="0"} 1
`), "prompp_block_writer_dropped_future_blocks_total"))
}

func (s *WriterSuite) writerWithShortWindows() *block.Writer[*shard.Shard] {
	return block.NewWriter[*shard.Shard](
		s.dataDir,
		block.DefaultChunkSegmentSize,
		10*time.Millisecond,
		0,
		0,
		nil,
		prometheus.NewRegistry(),
	)
}
