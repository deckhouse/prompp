package services_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
	"github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/head/container"
	"github.com/prometheus/prometheus/pp/go/storage/head/head"
	"github.com/prometheus/prometheus/pp/go/storage/head/keeper"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
	"github.com/prometheus/prometheus/pp/go/storage/head/services/mock"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard/wal"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard/wal/size"
	"github.com/prometheus/prometheus/pp/go/storage/head/task"
)

type RotatorSuite struct {
	suite.Suite

	baseCtx context.Context
}

func TestRotatorSuite(t *testing.T) {
	suite.Run(t, new(RotatorSuite))
}

func (s *RotatorSuite) SetupSuite() {
	s.baseCtx = context.Background()
}

func (s *RotatorSuite) TestCopySeriesOnRotate() {
	trigger := make(chan struct{}, 1)
	start := make(chan struct{})
	mediator := &mock.MediatorMock{
		CFunc: func() <-chan struct{} {
			close(start)
			return trigger
		},
	}

	segmentWriters := make([]*mock.SegmentWriterMock, shardsCount)
	for shardID := range shardsCount {
		segmentWriters[shardID] = &mock.SegmentWriterMock{
			WriteFunc:       func(*cppbridge.HeadEncodedSegment) error { return nil },
			FlushFunc:       func() error { return nil },
			SyncFunc:        func() error { return nil },
			CloseFunc:       func() error { return nil },
			SizeCounterFunc: func() *size.Counter { return nil },
		}
	}
	removedHeadNotifier := &mock.RemovedHeadNotifierMock{NotifyFunc: func() {}}
	rotatedCounter := uint64(0)
	rotatedTrigger := func() { rotatedCounter++ }

	proxyHead := storage.NewProxy(
		container.NewWeighted(
			s.createHead(s.nameIDGenerator(rotatedCounter), segmentWriters, rotatedCounter, shardsCount),
			container.DefaultBackPressure,
		),
		keeper.NewKeeper[storage.Head](2, removedHeadNotifier),
		func(*storage.Head) error { return nil },
	)

	headBuilder := &mock.HeadBuilderMock[
		*task.Generic[*shard.PerGoroutineShard],
		*shard.Shard,
		*shard.PerGoroutineShard,
		*storage.Head,
	]{BuildFunc: func(generation uint64, numberOfShards uint16) (*storage.Head, error) {
		return s.createHead(s.nameIDGenerator(generation), segmentWriters, generation, numberOfShards), nil
	}}
	cfg := &mock.RotatorConfigMock{NumberOfShardsFunc: func() uint16 { return shardsCount }}
	headInformer := &mock.HeadInformerMock{
		SetActiveStatusFunc:  func(string) error { return nil },
		SetRotatedStatusFunc: func(string, cppbridge.TimeInterval) error { return nil },
		CreatedAtFunc:        func(string) time.Duration { return time.Duration(time.Now().UnixMilli()) },
	}

	rotator := services.NewRotator(
		proxyHead,
		prepareInMemoryHead(headBuilder.Build),
		mediator,
		cfg,
		headInformer,
		head.CopyAddedSeries[*shard.Shard, *shard.PerGoroutineShard](shard.CopyLSSWithShrink),
		rotatedTrigger,
		nil,
		nil,
	)

	aHead := proxyHead.Get()
	s.addLabelSetToHead(aHead)
	expectedNumSeries := s.getNumSeriesFromHead(aHead)

	done := make(chan struct{})

	s.T().Run("execute", func(t *testing.T) {
		t.Parallel()

		err := rotator.Execute(s.baseCtx)
		close(done)
		s.NoError(err)
	})

	s.T().Run("tick", func(t *testing.T) {
		t.Parallel()

		<-start
		trigger <- struct{}{}
		close(trigger)
		<-done

		s.Require().NoError(proxyHead.Close())

		s.Equal(uint64(1), rotatedCounter)
		aHead := proxyHead.Get()
		s.Equal(uint64(1), aHead.Generation())
		s.Equal(s.nameIDGenerator(rotatedCounter), aHead.ID())
		s.Equal(headInformer.SetActiveStatusCalls()[0].HeadID, aHead.ID())
		actualNumSeries := s.getNumSeriesFromHead(aHead)
		s.Equal(expectedNumSeries, actualNumSeries)

		for _, segmentWriter := range segmentWriters {
			if !s.Len(segmentWriter.WriteCalls(), 3) {
				return
			}
			if !s.Len(segmentWriter.FlushCalls(), 3) {
				return
			}
			if !s.Len(segmentWriter.SyncCalls(), 3) {
				return
			}

			for _, call := range segmentWriter.WriteCalls() {
				s.Equal(uint32(0), call.Segment.Samples())
			}
		}

		rHeads := proxyHead.Heads()
		s.Len(rHeads, 1)
		s.Equal(s.nameIDGenerator(rotatedCounter-1), rHeads[0].ID())
		s.Equal(headInformer.SetRotatedStatusCalls()[0].HeadID, rHeads[0].ID())
		s.True(rHeads[0].IsReadOnly())
	})
}

//revive:disable-next-line:cyclomatic // this is test.
//revive:disable-next-line:cognitive-complexity // this is test.
func (s *RotatorSuite) TestRotate() {
	// Arrange
	ctx, cancel := context.WithTimeout(s.baseCtx, 5*time.Second)
	s.T().Cleanup(cancel)
	trigger := make(chan struct{}, 1)
	closeTrigger := sync.OnceFunc(func() { close(trigger) })
	start := make(chan struct{})
	buildStarted := make(chan struct{})
	continueBuild := make(chan struct{})
	unblockBuild := sync.OnceFunc(func() { close(continueBuild) })
	cleanupStarted := make(chan struct{})
	continueCleanup := make(chan struct{})
	unblockCleanup := sync.OnceFunc(func() { close(continueCleanup) })
	wait := func(t *testing.T, signal <-chan struct{}, description string) {
		t.Helper()
		select {
		case <-signal:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", description)
		}
	}
	mediator := &mock.MediatorMock{
		CFunc: func() <-chan struct{} {
			close(start)
			return trigger
		},
	}

	segmentWriters := make([]*mock.SegmentWriterMock, shardsCount)
	for shardID := range shardsCount {
		segmentWriters[shardID] = &mock.SegmentWriterMock{
			WriteFunc:       func(*cppbridge.HeadEncodedSegment) error { return nil },
			FlushFunc:       func() error { return nil },
			SyncFunc:        func() error { return nil },
			CloseFunc:       func() error { return nil },
			SizeCounterFunc: func() *size.Counter { return nil },
		}
	}
	removedHeadNotifier := &mock.RemovedHeadNotifierMock{NotifyFunc: func() {}}
	rotatedCounter := uint64(0)
	rotatedTrigger := func() { rotatedCounter++ }

	proxyHead := storage.NewProxy(
		container.NewWeighted(
			s.createHead(s.nameIDGenerator(rotatedCounter), segmentWriters, rotatedCounter, shardsCount),
			container.DefaultBackPressure,
		),
		keeper.NewKeeper[storage.Head](2, removedHeadNotifier),
		func(*storage.Head) error { return nil },
	)

	headBuilder := &mock.HeadBuilderMock[
		*task.Generic[*shard.PerGoroutineShard],
		*shard.Shard,
		*shard.PerGoroutineShard,
		*storage.Head,
	]{BuildFunc: func(generation uint64, numberOfShards uint16) (*storage.Head, error) {
		close(buildStarted)
		select {
		case <-continueBuild:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return s.createHead(s.nameIDGenerator(generation), segmentWriters, generation, numberOfShards), nil
	}}
	cfg := &mock.RotatorConfigMock{NumberOfShardsFunc: func() uint16 { return shardsCount }}
	headInformer := &mock.HeadInformerMock{
		SetActiveStatusFunc: func(string) error { return nil },
		SetRotatedStatusFunc: func(string, cppbridge.TimeInterval) error {
			close(cleanupStarted)
			select {
			case <-continueCleanup:
			case <-ctx.Done():
				return ctx.Err()
			}
			return nil
		},
		CreatedAtFunc: func(string) time.Duration { return time.Duration(time.Now().UnixMilli()) },
	}

	rotator := services.NewRotator(
		proxyHead,
		prepareInMemoryHead(headBuilder.Build),
		mediator,
		cfg,
		headInformer,
		head.CopyAddedSeries[*shard.Shard, *shard.PerGoroutineShard](shard.CopyLSSWithShrink),
		rotatedTrigger,
		nil,
		nil,
	)

	aHead := proxyHead.Get()
	s.addLabelSetToHead(aHead)

	done := make(chan struct{})
	closeProxy := sync.OnceValue(proxyHead.Close)

	// Act
	s.T().Run("execute", func(t *testing.T) {
		t.Parallel()

		err := rotator.Execute(ctx)
		close(done)
		s.NoError(err)
	})

	s.T().Run("tick", func(t *testing.T) {
		t.Parallel()
		t.Cleanup(func() {
			closeTrigger()
			unblockBuild()
			unblockCleanup()
			cancel()
			select {
			case <-done:
				s.Require().NoError(closeProxy())
			case <-time.After(5 * time.Second):
				t.Error("rotator did not stop during cleanup")
			}
		})

		wait(t, start, "rotator startup")
		s.Zero(rotator.RotationEpoch())
		trigger <- struct{}{}
		closeTrigger()
		wait(t, buildStarted, "head build")

		// Assert
		s.Equal(uint64(1), rotator.RotationEpoch())
		s.Same(aHead, proxyHead.Get())
		unblockBuild()
		wait(t, cleanupStarted, "post-publication cleanup")
		s.Equal(uint64(1), rotator.RotationEpoch())
		s.NotSame(aHead, proxyHead.Get())
		s.False(aHead.IsReadOnly())
		unblockCleanup()
		wait(t, done, "rotation completion")
		s.Equal(uint64(2), rotator.RotationEpoch())

		s.Require().NoError(closeProxy())

		s.Equal(uint64(1), rotatedCounter)
		aHead := proxyHead.Get()
		s.Equal(uint64(1), aHead.Generation())
		s.Equal(s.nameIDGenerator(rotatedCounter), aHead.ID())
		s.Equal(headInformer.SetActiveStatusCalls()[0].HeadID, aHead.ID())
		actualNumSeries := s.getNumSeriesFromHead(aHead)
		s.Equal(uint32(2), actualNumSeries)

		for _, segmentWriter := range segmentWriters {
			if !s.Len(segmentWriter.WriteCalls(), 3) {
				return
			}
			if !s.Len(segmentWriter.FlushCalls(), 3) {
				return
			}
			if !s.Len(segmentWriter.SyncCalls(), 3) {
				return
			}

			for _, call := range segmentWriter.WriteCalls() {
				s.Equal(uint32(0), call.Segment.Samples())
			}
		}

		rHeads := proxyHead.Heads()
		s.Len(rHeads, 1)
		s.Equal(s.nameIDGenerator(rotatedCounter-1), rHeads[0].ID())
		s.Equal(headInformer.SetRotatedStatusCalls()[0].HeadID, rHeads[0].ID())
		s.Equal(services.HeadTimeInterval(rHeads[0]), headInformer.SetRotatedStatusCalls()[0].TimeInterval)
		s.True(rHeads[0].IsReadOnly())
	})
}

func (s *RotatorSuite) TestRotationEpochBuildFailure() {
	// Arrange
	ctx, cancel := context.WithTimeout(s.baseCtx, 5*time.Second)
	defer cancel()
	trigger := make(chan struct{}, 1)
	closeTrigger := sync.OnceFunc(func() { close(trigger) })
	buildStarted := make(chan struct{})
	continueBuild := make(chan struct{})
	unblockBuild := sync.OnceFunc(func() { close(continueBuild) })
	done := make(chan struct{})
	result := make(chan error, 1)
	segmentWriter := &mock.SegmentWriterMock{
		WriteFunc:       func(*cppbridge.HeadEncodedSegment) error { return nil },
		FlushFunc:       func() error { return nil },
		SyncFunc:        func() error { return nil },
		CloseFunc:       func() error { return nil },
		SizeCounterFunc: func() *size.Counter { return nil },
	}
	active := s.createHead("active", []*mock.SegmentWriterMock{segmentWriter}, 0, 1)
	proxy := storage.NewProxy(
		container.NewWeighted(active, container.DefaultBackPressure),
		keeper.NewKeeper[storage.Head](2, &mock.RemovedHeadNotifierMock{NotifyFunc: func() {}}),
		func(*storage.Head) error { return nil },
	)
	builder := &mock.HeadBuilderMock[
		*task.Generic[*shard.PerGoroutineShard],
		*shard.Shard,
		*shard.PerGoroutineShard,
		*storage.Head,
	]{BuildFunc: func(uint64, uint16) (*storage.Head, error) {
		close(buildStarted)
		select {
		case <-continueBuild:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return nil, errors.New("build failed")
	}}
	rotator := services.NewRotator(
		proxy,
		prepareInMemoryHead(builder.Build),
		&mock.MediatorMock{CFunc: func() <-chan struct{} { return trigger }},
		&mock.RotatorConfigMock{NumberOfShardsFunc: func() uint16 { return shardsCount }},
		&mock.HeadInformerMock{},
		func(*storage.Head, *storage.Head) { s.Fail("unexpected series copy") },
		func() { s.Fail("unexpected publication trigger") },
		nil,
		nil,
	)
	s.T().Cleanup(func() {
		closeTrigger()
		unblockBuild()
		cancel()
		select {
		case <-done:
			s.Require().NoError(proxy.Close())
		case <-time.After(5 * time.Second):
			s.T().Error("rotator did not stop during cleanup")
		}
	})

	// Act
	s.Zero(rotator.RotationEpoch())
	go func() {
		defer close(done)
		result <- rotator.Execute(ctx)
	}()
	trigger <- struct{}{}
	closeTrigger()
	select {
	case <-buildStarted:
	case <-ctx.Done():
		s.T().Fatal("timed out waiting for head build")
	}

	// Assert
	s.Equal(uint64(1), rotator.RotationEpoch())
	s.Same(active, proxy.Get())
	unblockBuild()
	select {
	case <-done:
	case <-ctx.Done():
		s.T().Fatal("timed out waiting for failed rotation")
	}
	s.Require().NoError(<-result)
	s.Equal(uint64(2), rotator.RotationEpoch())
	s.Same(active, proxy.Get())
}

func (s *RotatorSuite) addLabelSetToHead(h *storage.Head) {
	for sd := range h.RangeShards() {
		sd.LSSWithRLock(func(target, _ *cppbridge.LabelSetStorage) error {
			target.FindOrEmplace(model.LabelSetFromMap(map[string]string{"_name__": fmt.Sprintf("test0%d", sd.ShardID())}))
			return nil
		})

		s.Require().NoError(sd.WalCommit())
		s.Require().NoError(sd.WalFlush())
		s.Require().NoError(sd.WalSync())
	}
}

func (s *RotatorSuite) createHead(
	headID string,
	segmentWriters []*mock.SegmentWriterMock,
	generation uint64,
	numberOfShards uint16,
) *storage.Head {
	shards := make([]*shard.Shard, numberOfShards)
	for shardID, segmentWriter := range segmentWriters {
		shards[shardID] = s.createShardOnMemory(segmentWriter, maxSegmentSize, uint16(shardID))
	}

	return head.NewHead(
		headID,
		shards,
		shard.NewPerGoroutineShard[*storage.Wal],
		nil,
		generation,
		nil,
	)
}

func (*RotatorSuite) createShardOnMemory(
	segmentWriter *mock.SegmentWriterMock,
	maxSegmentSize uint32,
	shardID uint16,
) *shard.Shard {
	lss := shard.NewLSS()
	// logShards is 0 for single encoder
	shardWalEncoder := cppbridge.NewHeadWalEncoder(shardID, 0, lss.Target())

	return shard.NewShard(
		lss,
		shard.NewDataStorage(false, false),
		nil,
		nil,
		&testWal{
			Wal:                 wal.NewWal(shardWalEncoder, segmentWriter, wal.FileFormatVersion, lss, maxSegmentSize, shardID, nil),
			maxWrittenItemIndex: 1,
		},
		shardID,
	)
}

func (*RotatorSuite) getNumSeriesFromHead(h *storage.Head) uint32 {
	numSeries := uint32(0)
	for sd := range h.RangeShards() {
		status := cppbridge.NewHeadStatus()
		sd.LSSWithRLock(func(target, _ *cppbridge.LabelSetStorage) error {
			status.FromLSS(target, 0)
			return nil
		})
		numSeries += status.NumSeries
	}

	return numSeries
}

func (*RotatorSuite) nameIDGenerator(n uint64) string {
	return fmt.Sprintf("test-head-id-%d", n)
}

//
// testWal
//

// testWal is a mock implementation of wal.Wal.
type testWal struct {
	*wal.Wal[*cppbridge.HeadEncodedSegment, *mock.SegmentWriterMock]
	maxWrittenItemIndex uint32
}

// MaxWrittenItemIndex returns the max item index written to the wal.
func (w *testWal) MaxWrittenItemIndex() uint32 {
	return w.maxWrittenItemIndex
}

// preparedInMemoryHead holds a test head without a catalog entry.
type preparedInMemoryHead struct {
	head *storage.Head
}

// Discard releases the test head when publication fails.
func (p preparedInMemoryHead) Discard() error {
	return p.head.Close()
}

// Head returns the test head without transferring ownership.
func (p preparedInMemoryHead) Head() *storage.Head {
	return p.head
}

// Register succeeds without catalog I/O because the candidate is in memory.
func (preparedInMemoryHead) Register() error {
	return nil
}

// prepareInMemoryHead keeps the in-memory test fixture's native ownership without using a disk catalog.
func prepareInMemoryHead(
	build func(uint64, uint16) (*storage.Head, error),
) func(uint64, uint16) (preparedInMemoryHead, error) {
	return func(generation uint64, shards uint16) (preparedInMemoryHead, error) {
		h, err := build(generation, shards)
		if err != nil {
			return preparedInMemoryHead{}, err
		}

		return preparedInMemoryHead{head: h}, nil
	}
}
