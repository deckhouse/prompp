package block

import (
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"

	"github.com/oklog/ulid"
	"github.com/thanos-io/thanos/pkg/block/metadata"

	"github.com/prometheus/prometheus/pp-pkg/blocks/block"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/logger"
	"github.com/prometheus/prometheus/tsdb"
	"github.com/prometheus/prometheus/tsdb/fileutil"
)

const (
	tmpForCreationBlockDirSuffix = ".tmp-for-creation"

	// tmpForCreationBlockDirPerm is the requested directory mode before the umask is applied.
	tmpForCreationBlockDirPerm os.FileMode = 0o777
)

// WrittenBlock represents a written block.
type WrittenBlock struct {
	Dir  string
	Meta metadata.Meta
}

// ChunkDir returns the chunk directory.
func (wb *WrittenBlock) ChunkDir() string {
	return filepath.Join(wb.Dir, block.ChunksDirname)
}

// IndexFilename returns the index filename.
func (wb *WrittenBlock) IndexFilename() string {
	return filepath.Join(wb.Dir, block.IndexFilename)
}

// MetaFilename returns the meta filename.
func (wb *WrittenBlock) MetaFilename() string {
	return filepath.Join(wb.Dir, block.MetaFilename)
}

// blockWriter is a writer for a block.
//
// The temporary block dir, its files and the [IndexWriter] are created on the first chunk write:
// a shard is split into one writer per block-duration quant, and on a wide time interval
// (e.g. samples with a far-future timestamp) most of the quants are empty.
type blockWriter struct {
	WrittenBlock

	dataDir                  string
	maxBlockChunkSegmentSize int64
	lss                      *cppbridge.LabelSetStorage

	chunkWriter     *ChunkWriter
	indexFileWriter *FileWriter
	indexWriter     IndexWriter

	chunkRecoder chunkRecoder
	opened       bool
	finished     bool
}

func newBlockWriter(
	dataDir string,
	maxBlockChunkSegmentSize int64,
	lss *cppbridge.LabelSetStorage,
	chunkIterator ChunkIterator,
	tLabels map[string]string,
) blockWriter {
	return blockWriter{
		WrittenBlock: WrittenBlock{
			Meta: metadata.Meta{
				BlockMeta: tsdb.BlockMeta{
					MinTime: math.MaxInt64,
					MaxTime: math.MinInt64,
					Version: block.MetaVersion1,
					Compaction: tsdb.BlockMetaCompaction{
						Level: 1,
					},
				},
				Thanos: metadata.Thanos{
					Version: metadata.ThanosVersion1,
					Labels:  tLabels,
					Source:  "pp_block_writer",
				},
			},
		},
		dataDir:                  dataDir,
		maxBlockChunkSegmentSize: maxBlockChunkSegmentSize,
		lss:                      lss,
		chunkRecoder:             newChunkRecoder(chunkIterator),
	}
}

// open creates the temporary block dir, its writers and the [IndexWriter], if not created yet.
func (writer *blockWriter) open() (err error) {
	if writer.opened {
		return nil
	}

	uid := ulid.MustNew(ulid.Now(), rand.Reader)
	writer.Dir = filepath.Join(writer.dataDir, uid.String()) + tmpForCreationBlockDirSuffix
	if err := createTmpDir(writer.Dir); err != nil {
		return err
	}

	defer func() {
		if !writer.opened {
			err = errors.Join(err, writer.Flush(), os.RemoveAll(writer.Dir))
		}
	}()

	if err := writer.createWriters(); err != nil {
		return err
	}

	writer.Meta.ULID = uid
	writer.Meta.Compaction.Sources = []ulid.ULID{uid}
	writer.indexWriter = NewIndexWriter(writer.lss)
	writer.opened = true
	return nil
}

// isEmpty returns true if [IndexWriter] contains no samples, an empty block.
func (writer *blockWriter) isEmpty() bool {
	return !writer.opened || writer.indexWriter.isEmpty()
}

func (writer *blockWriter) createWriters() error {
	chunkWriter, err := NewChunkWriter(writer.ChunkDir(), writer.maxBlockChunkSegmentSize)
	if err != nil {
		return fmt.Errorf("failed to create chunk writer: %w", err)
	}
	writer.chunkWriter = chunkWriter

	indexFileWriter, err := NewFileWriter(writer.IndexFilename())
	if err != nil {
		return fmt.Errorf("failed to create index file writer: %w", err)
	}

	writer.indexFileWriter = indexFileWriter
	return nil
}

// Flush all temporary data.
func (writer *blockWriter) Flush() (err error) {
	if writer.chunkWriter != nil {
		if cwErr := writer.chunkWriter.Close(); cwErr != nil {
			err = errors.Join(err, cwErr)
		}
		writer.chunkWriter = nil
	}
	if writer.indexFileWriter != nil {
		if iwErr := writer.indexFileWriter.Close(); iwErr != nil {
			err = errors.Join(err, iwErr)
		}
		writer.indexFileWriter = nil
	}
	return err
}

// Close closes the block writer.
func (writer *blockWriter) Close() error {
	err := writer.Flush()
	if writer.opened && !writer.finished {
		err = errors.Join(err, os.RemoveAll(writer.Dir))
	}
	return err
}

func (writer *blockWriter) recodeAndWriteChunksBatch() error {
	return writer.chunkRecoder.recode(writer.writeChunk, &writer.Meta.BlockMeta, writer.writeSeries)
}

func (writer *blockWriter) writeChunk(chunk Chunk) (ChunkMetadata, error) {
	if maxT := chunk.MaxT(); maxT == math.MaxInt64 {
		return ChunkMetadata{}, fmt.Errorf("sample timestamp %d has no representable exclusive block end", maxT)
	}

	if err := writer.open(); err != nil {
		return ChunkMetadata{}, err
	}

	return writer.chunkWriter.Write(chunk)
}

func (writer *blockWriter) writeRestOfRecodedChunks() error {
	return writer.writeSeries(writer.chunkRecoder.previousSeriesID, writer.chunkRecoder.chunksMetadata)
}

func (writer *blockWriter) writeSeries(seriesID uint32, chunksMetadata []ChunkMetadata) error {
	if len(chunksMetadata) > 0 {
		if _, err := writer.indexWriter.WriteSeriesTo(seriesID, chunksMetadata, writer.indexFileWriter); err != nil {
			return fmt.Errorf("failed to write series %d: %w", seriesID, err)
		}
	}

	return nil
}

func (writer *blockWriter) writeIndex() error {
	if _, err := writer.indexWriter.WriteRestTo(writer.indexFileWriter); err != nil {
		return fmt.Errorf("failed to write index: %w", err)
	}

	writer.Meta.MaxTime++
	if _, err := block.WriteThanosMetaFile(logger.Log, writer.Dir, &writer.Meta); err != nil {
		return fmt.Errorf("failed to write block meta file: %w", err)
	}

	return nil
}

func (writer *blockWriter) moveTmpDirToDir() error {
	if err := syncDir(writer.Dir); err != nil {
		return fmt.Errorf("failed to sync temporary block dir: %w", err)
	}

	dir := writer.Dir[:len(writer.Dir)-len(tmpForCreationBlockDirSuffix)]

	if err := fileutil.Replace(writer.Dir, dir); err != nil {
		return fmt.Errorf("failed to move temporary block dir {%s} to {%s}: %w", writer.Dir, dir, err)
	}

	writer.Dir = dir
	writer.finished = true
	return nil
}

type blockWriters []blockWriter

// append appends a writer to the block writers.

func (bw *blockWriters) append(writer blockWriter) {
	*bw = append(*bw, writer)
}

// Close closes the block writers.
func (bw *blockWriters) Close() (err error) {
	for i := range *bw {
		err = errors.Join(err, (*bw)[i].Close())
	}
	return err
}

// recodeAndWriteChunksBatch recodes and writes the chunks batch.
func (bw *blockWriters) recodeAndWriteChunksBatch() error {
	for i := range *bw {
		if err := (*bw)[i].recodeAndWriteChunksBatch(); err != nil {
			return err
		}
	}

	return nil
}

// writeRestOfRecodedChunks writes the rest of the recoded chunks.
func (bw *blockWriters) writeRestOfRecodedChunks() error {
	for i := range *bw {
		if err := (*bw)[i].writeRestOfRecodedChunks(); err != nil {
			return err
		}
	}

	return nil
}

// writeIndexCloseAndMoveTmpDirToDir writes the index and moves the temporary directory to the directory.
func (bw *blockWriters) writeIndexCloseAndMoveTmpDirToDir() ([]WrittenBlock, error) {
	writtenBlocks := make([]WrittenBlock, 0, len(*bw))
	for i := range *bw {
		if (*bw)[i].isEmpty() {
			continue
		}

		if err := (*bw)[i].writeIndex(); err != nil {
			return nil, err
		}

		if err := (*bw)[i].Flush(); err != nil {
			return nil, err
		}

		if err := (*bw)[i].moveTmpDirToDir(); err != nil {
			return nil, err
		}

		writtenBlocks = append(writtenBlocks, (*bw)[i].WrittenBlock)
	}

	return writtenBlocks, nil
}

type chunkRecoder struct {
	chunkIterator    ChunkIterator
	chunksMetadata   []ChunkMetadata
	previousSeriesID uint32
}

func (recoder *chunkRecoder) recode(
	writeChunk func(chunk Chunk) (ChunkMetadata, error),
	blockMeta *tsdb.BlockMeta,
	writeSeries func(seriesID uint32, chunksMetadata []ChunkMetadata) error,
) (err error) {
	for chunk := range recoder.chunkIterator.RangeBatch {
		var chunkMetadata ChunkMetadata
		if chunkMetadata, err = writeChunk(chunk); err != nil {
			return fmt.Errorf("failed to write chunk: %w", err)
		}

		adjustBlockMetaTimeRange(blockMeta, chunk.MinT(), chunk.MaxT())
		blockMeta.Stats.NumChunks++
		blockMeta.Stats.NumSamples += uint64(chunk.SampleCount())
		seriesID := chunk.SeriesID()

		if recoder.previousSeriesID == seriesID {
			recoder.chunksMetadata = append(recoder.chunksMetadata, chunkMetadata)
		} else {
			if err = writeSeries(recoder.previousSeriesID, recoder.chunksMetadata); err != nil {
				return err
			}
			blockMeta.Stats.NumSeries++
			recoder.chunksMetadata = append(recoder.chunksMetadata[:0], chunkMetadata)
			recoder.previousSeriesID = seriesID
		}
	}

	recoder.chunkIterator.NextBatch()
	return nil
}

func newChunkRecoder(chunkIterator ChunkIterator) chunkRecoder {
	return chunkRecoder{
		chunkIterator:    chunkIterator,
		previousSeriesID: math.MaxUint32,
	}
}

func adjustBlockMetaTimeRange(blockMeta *tsdb.BlockMeta, mint, maxt int64) {
	if mint < blockMeta.MinTime {
		blockMeta.MinTime = mint
	}

	if maxt > blockMeta.MaxTime {
		blockMeta.MaxTime = maxt
	}
}

// createTmpDir creates dir exclusively. The caller owns it only on success.
func createTmpDir(dir string) error {
	if err := os.MkdirAll( //nolint:gosec // preserve permissions
		filepath.Dir(dir),
		tmpForCreationBlockDirPerm,
	); err != nil {
		return fmt.Errorf("create parent directory for %q: %w", dir, err)
	}

	if err := os.Mkdir(dir, tmpForCreationBlockDirPerm); err != nil { //nolint:gosec // preserve permissions
		return fmt.Errorf("create temporary directory %q: %w", dir, err)
	}

	return nil
}

func syncDir(dir string) error {
	df, err := fileutil.OpenDir(dir)
	if err != nil {
		return err
	}
	defer func() {
		if df != nil {
			_ = df.Close()
		}
	}()

	if err = df.Sync(); err != nil {
		return err
	}

	return df.Close()
}
