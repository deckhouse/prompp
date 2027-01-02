package services_test

import (
	"os"
	"path/filepath"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/catalog"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
	"github.com/prometheus/prometheus/pp/go/storage/head/services/mock"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
	"github.com/prometheus/prometheus/pp/go/storage/head/task"
	"github.com/prometheus/prometheus/pp/go/storage/storagetest"
)

// A large head can take minutes to copy and flush. The old proxy is still
// current when the persister ticks. Loading the pending head a second time
// aliases the owner's unloaded_N.ds files: closing the twin unlinks them.
func (s *PersistenerServiceSuite) TestSlowRotationOwnsItsShardFiles() {
	service := services.NewPersistenerService[
		*task.Generic[*shard.PerGoroutineShard], *shard.Shard, *shard.PerGoroutineShard,
		*mock.HeadBlockWriterMock[*shard.Shard], *storage.Head, *storage.Proxy, *storage.Loader,
	](s.proxy, s.loader, s.catalog, s.blockWriter, s.writeNotifier, s.clock, nil, 12*time.Hour, retentionPeriod, nil)
	defer s.proxy.Close()
	pending := s.mustCreateHead()
	defer pending.Close()
	storagetest.MustAppendTimeSeries(s.T().Context(), s.Require().NoError, pending, []storagetest.TimeSeries{
		{Labels: labels.FromStrings("__name__", "rotation"), Samples: []cppbridge.Sample{
			{Timestamp: 1, Value: 19}, {Timestamp: 2, Value: 1.25}, {Timestamp: 3, Value: 2.75},
		}},
	})
	// Use native snapshots from the real unloader. Both shards have distinct
	// files, but only the shard with the varying series needs cold chunks.
	files := map[string][]byte{}
	for _, sh := range pending.Shards() {
		s.Require().NoError(sh.UnloadUnusedSeriesData())
		if sh.UnloadedDataStorage().IsEmpty() {
			continue
		}
		path := storage.GetUnloadedDataStorageFilename(filepath.Join(s.dataDir, pending.ID()), sh.ShardID())
		before, err := os.ReadFile(path)
		s.Require().NoError(err)
		s.Require().NotEmpty(before)
		files[path] = before
	}
	s.Require().NotEmpty(files)
	// Reproduce the observed long rotation without sleeping or relying on
	// machine speed. The pending head has no proxy entry and is older than
	// the recovery threshold, yet its owner is still writing snapshots.
	s.clock.Advance(157 * time.Second)
	service.ProcessHeads()
	twins := s.proxy.Heads()
	s.Empty(twins, "a slow writable head must never be recovered as a read-only orphan")
	// Deliberately close any duplicate before checking the files. Checking
	// only that a duplicate can be opened misses the destructive unlink.
	if len(twins) > 0 {
		s.proxy.Remove(twins)
	}
	for path, before := range files {
		data, err := os.ReadFile(path)
		s.NoError(err, "removing a read-only twin lost the active head's file")
		s.Equal(before, data)
	}
	// Validate the native file header and CRC, not just existence.
	for _, sh := range pending.Shards() {
		s.NoError(sh.UnloadedDataStorage().ForEachSnapshot(func(_ []byte, _ bool) {}))
	}
	// A real orphan must still be recoverable, including with an unrelated WAL reader.
	s.Require().NoError(pending.Close())
	rec, err := s.catalog.Get(pending.ID())
	s.Require().NoError(err)
	s.Equal(catalog.StatusNew, rec.Status())
	release := rec.Acquire()
	defer release()
	service.ProcessHeads()
	s.Require().Len(s.proxy.Heads(), 1)
	s.Equal(pending.ID(), s.proxy.Heads()[0].ID())
}
