package manager

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-kit/log"
	"github.com/oklog/ulid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp-pkg/blocks/block"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
	"github.com/prometheus/prometheus/tsdb/chunks"
)

const (
	// blockMetricsTimeout bounds the time allowed for a concurrent gather or reload to finish.
	blockMetricsTimeout = 5 * time.Second
	// loadedBlocksMetric is the exported count of persisted blocks.
	loadedBlocksMetric = "prometheus_tsdb_blocks_loaded"
	// blocksByDurationMetric is the exported count grouped by block duration.
	blocksByDurationMetric = "prometheus_tsdb_blocks_loaded_by_duration"
	// symbolTableSizeMetric is the exported total symbol table size in bytes.
	symbolTableSizeMetric = "prometheus_tsdb_symbol_table_size_bytes"
)

// ManagerSuite exercises reload and retention against on-disk blocks.
type ManagerSuite struct {
	suite.Suite

	dir       string
	compactor noopCompactor
	logger    log.Logger
	chunkPool chunkenc.Pool
}

func TestManagerSuite(t *testing.T) {
	suite.Run(t, new(ManagerSuite))
}

func (s *ManagerSuite) SetupTest() {
	s.dir = filepath.Join(s.T().TempDir(), "blocks")
	s.Require().NoError(os.Mkdir(s.dir, 0o700))
	s.createTestBlock(1000, 1001, "metric_a")
	s.createTestBlock(5000, 65000, "metric_b")

	s.logger = log.NewNopLogger()
	s.chunkPool = chunkenc.NewPool()
}

func (s *ManagerSuite) TestGatherWhileDurationVectorIsCollecting() {
	// Arrange
	m := s.openManager(nil)
	resumeReload, reloaded := s.pauseReload(m, nil)
	drain, unblockCollect := context.WithCancel(s.T().Context())
	reg := prometheus.NewRegistry()
	reg.MustRegister(&reloadCycleCollector{
		GaugeFunc:    m.metrics.loadedBlocks,
		durations:    m.metrics.loadedBlocksByDuration,
		resumeReload: resumeReload,
		gaugeWritten: make(chan struct{}),
		drain:        drain.Done(),
	})

	// Act
	gathered := make(chan error, 1)

	go func() {
		_, err := reg.Gather()
		gathered <- err
		close(gathered)
	}()

	defer func() {
		resumeReload()
		unblockCollect()
		<-gathered
	}()

	// Assert
	s.waitForMetrics(gathered, "gather with duration collection in progress")
	s.waitForMetrics(reloaded, "reload with duration collection in progress")
}

func (s *ManagerSuite) TestManagerAppliesBlocksToDeleteOnInitialReload() {
	var marked ulid.ULID
	blocksToDelete := func(blocks []*block.Block) map[ulid.ULID]struct{} {
		if len(blocks) == 0 {
			return nil
		}
		if marked.Compare(ulid.ULID{}) == 0 {
			marked = blocks[0].Meta().ULID
		}
		return map[ulid.ULID]struct{}{marked: {}}
	}

	m, err := NewManager(s.dir, nil, s.compactor, blocksToDelete, s.chunkPool, nil, s.logger, nil)
	s.Require().NoError(err)
	s.T().Cleanup(m.Close)

	blocks := m.Blocks()
	s.Require().Len(blocks, 1)
	s.Require().NotEqual(marked, blocks[0].Meta().ULID)

	_, err = os.Stat(filepath.Join(s.dir, marked.String()))
	s.Require().True(os.IsNotExist(err), "expected deleted block dir to be removed")
}

func (s *ManagerSuite) TestManagerClearsBlockCountAndSymbolBytesOnClose() {
	// Arrange
	reg := prometheus.NewRegistry()
	m := s.openManager(reg)
	s.Require().NoError(compareBlockMetrics(reg, 2, totalSymbolBytes(m.Blocks()), 0, 1))

	// Act
	m.Close()

	// Assert
	s.Require().NoError(compareBlockMetrics(reg, 0, 0, 0, 1))
}

func (s *ManagerSuite) TestManagerExportsLoadedBlocksMetrics() {
	// Arrange
	reg := prometheus.NewRegistry()
	m := s.openManager(reg)
	blocks := m.Blocks()
	s.Require().Len(blocks, 2)

	symbolBytes := totalSymbolBytes(blocks)
	s.Require().NoError(compareBlockMetrics(reg, 2, symbolBytes, 0, 1))

	movedDir := s.dir + "-offline"
	s.Require().NoError(os.Rename(s.dir, movedDir))
	err := m.reloadBlocks()
	s.Require().NoError(os.Rename(movedDir, s.dir))
	s.Require().ErrorIs(err, os.ErrNotExist)
	s.Require().NoError(compareBlockMetrics(reg, 2, symbolBytes, 0, 1))

	// Act
	resumeReload, reloaded := s.pauseReload(m, map[ulid.ULID]struct{}{blocks[1].Meta().ULID: {}})
	gathered := make(chan error, 1)

	go func() {
		gathered <- compareBlockMetrics(reg, 2, symbolBytes, 0, 1)
		close(gathered)
	}()

	defer func() {
		resumeReload()
		<-gathered
	}()

	// Assert
	s.waitForMetrics(gathered, "gather before reload publishes the new block set")
	resumeReload()
	s.waitForMetrics(reloaded, "reload removing the longer block")
	s.Require().NoError(compareBlockMetrics(reg, 1, blocks[0].GetSymbolTableSize(), 0))

	m.blocksToDelete = func([]*block.Block) map[ulid.ULID]struct{} {
		return map[ulid.ULID]struct{}{blocks[0].Meta().ULID: {}}
	}
	s.Require().NoError(m.reloadBlocks())
	s.Require().NoError(compareBlockMetrics(reg, 0, 0))
}

func (s *ManagerSuite) TestManagerLoadsExistingBlocksOnStartup() {
	m, err := NewManager(s.dir, nil, s.compactor, nil, s.chunkPool, nil, s.logger, nil)
	s.Require().NoError(err)
	s.T().Cleanup(m.Close)

	blocks := m.Blocks()
	s.Require().Len(blocks, 2)
	s.Require().LessOrEqual(blocks[0].Meta().MinTime, blocks[1].Meta().MinTime)
}

func (s *ManagerSuite) TestManagerReturnsErrorOnInitialReloadFailure() {
	tmp := s.T().TempDir()
	notDir := filepath.Join(tmp, "not-a-directory")
	s.Require().NoError(os.WriteFile(notDir, []byte("x"), 0o600))

	m, err := NewManager(notDir, nil, s.compactor, nil, s.chunkPool, nil, s.logger, nil)
	s.Require().Error(err)
	s.Require().Nil(m)
}

func (s *ManagerSuite) createTestBlock(mint, maxt int, metric string) {
	s.T().Helper()

	samples := []chunks.Sample{chunks.GenerateSamples(mint, 1)[0], chunks.GenerateSamples(maxt, 1)[0]}
	series := []storage.Series{storage.NewListSeries(labels.FromStrings(labels.MetricName, metric), samples)}
	_, err := tsdb.CreateBlock(series, s.dir, 0, log.NewNopLogger())
	s.Require().NoError(err)
}

func (s *ManagerSuite) openManager(reg prometheus.Registerer) *Manager {
	s.T().Helper()

	m, err := NewManager(s.dir, nil, s.compactor, nil, s.chunkPool, nil, s.logger, reg)
	s.Require().NoError(err)
	s.T().Cleanup(m.Close)

	// Only the test drives reloads after the initial load.
	m.stopOnce.Do(func() { close(m.stopc) })
	<-m.stoppedc

	return m
}

func (s *ManagerSuite) pauseReload(m *Manager, deletable map[ulid.ULID]struct{}) (func(), <-chan error) {
	s.T().Helper()

	paused := make(chan struct{})
	gate, resume := context.WithCancel(s.T().Context())
	m.blocksToDelete = func([]*block.Block) map[ulid.ULID]struct{} {
		close(paused)
		<-gate.Done()

		return deletable
	}
	done := make(chan error, 1)

	go func() {
		done <- m.reloadBlocks()
		close(done)
	}()

	s.T().Cleanup(func() {
		resume()
		<-done
	})

	select {
	case <-paused:
	case <-time.After(blockMetricsTimeout):
		s.T().Fatal("reload did not reach the retention callback")
	}

	return resume, done
}

func (s *ManagerSuite) waitForMetrics(done <-chan error, operation string) {
	s.T().Helper()

	select {
	case err := <-done:
		s.Require().NoError(err, operation)
	case <-time.After(blockMetricsTimeout):
		s.T().Fatalf("timed out waiting for %s", operation)
	}
}

//
// NoopCompactor
//

// noopCompactor is a compaction runner that does nothing.
type noopCompactor struct{}

// Compact implements the compactionRunner interface.
func (noopCompactor) Compact([]*block.Block) ([]ulid.ULID, error) {
	return nil, nil
}

// OverlappingBlocks implements the compactionRunner interface.
func (noopCompactor) OverlappingBlocks([]*block.Block) (block.Overlaps, error) {
	return nil, nil
}

// reloadCycleCollector keeps [prometheus.GaugeVec.Collect] from sending its remaining values
// until the scrape has serialized the block count. This emulates a full collection channel.
type reloadCycleCollector struct {
	prometheus.GaugeFunc
	durations    *prometheus.GaugeVec
	resumeReload func()
	gaugeWritten chan struct{}
	drain        <-chan struct{}
}

func (c *reloadCycleCollector) Collect(out chan<- prometheus.Metric) {
	durations := make(chan prometheus.Metric)

	go func() {
		c.durations.Collect(durations)
		close(durations)
	}()

	// Two duration groups exist, so the vector still holds its read lock after the first value.
	first := <-durations
	out <- c

	select {
	case <-c.gaugeWritten:
	case <-c.drain:
	}

	out <- first

	for metric := range durations {
		out <- metric
	}
}

func (c *reloadCycleCollector) Describe(out chan<- *prometheus.Desc) {
	c.GaugeFunc.Describe(out)
	c.durations.Describe(out)
}

func (c *reloadCycleCollector) Write(out *dto.Metric) error {
	c.resumeReload()
	err := c.GaugeFunc.Write(out)
	close(c.gaugeWritten)

	return err
}

func compareBlockMetrics(reg prometheus.Gatherer, count int, symbolBytes uint64, durations ...int) error {
	var want strings.Builder

	fmt.Fprintf(&want, `
# HELP %[1]s Number of currently loaded data blocks.
# TYPE %[1]s gauge
%[1]s %[2]d
# HELP %[3]s Size of symbol table in memory for loaded blocks.
# TYPE %[3]s gauge
%[3]s %[4]d
`, loadedBlocksMetric, count, symbolTableSizeMetric, symbolBytes)

	if len(durations) > 0 {
		fmt.Fprintf(&want, `
# HELP %[1]s Number of currently loaded blocks grouped by block duration in minutes.
# TYPE %[1]s gauge
`, blocksByDurationMetric)

		for _, duration := range durations {
			fmt.Fprintf(&want, "%s{duration_minutes=\"%d\"} 1\n", blocksByDurationMetric, duration)
		}
	}

	return testutil.GatherAndCompare(
		reg,
		strings.NewReader(want.String()),
		loadedBlocksMetric,
		symbolTableSizeMetric,
		blocksByDurationMetric,
	)
}

func totalSymbolBytes(blocks []*block.Block) uint64 {
	var bytes uint64

	for _, b := range blocks {
		bytes += b.GetSymbolTableSize()
	}

	return bytes
}
