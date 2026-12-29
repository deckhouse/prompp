package storage

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-kit/log"
	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/config"
	"github.com/prometheus/prometheus/pp/go/storage/catalog"
	"github.com/prometheus/prometheus/pp/go/storage/head/container"
	"github.com/prometheus/prometheus/pp/go/storage/head/head"
	"github.com/prometheus/prometheus/pp/go/storage/head/keeper"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
	"github.com/prometheus/prometheus/pp/go/storage/head/services/mock"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
	"github.com/prometheus/prometheus/pp/go/storage/ready"
	"github.com/prometheus/prometheus/pp/go/util/locker"
)

const (
	// rotationTestSeed is the original unpinned actual shard count.
	rotationTestSeed = 2
	// rotationTestTarget is an odd automatic candidate, exercising the unequal-shard path.
	rotationTestTarget = 3
	// rotationTestPin is the manual target used to supersede a pending automatic request.
	rotationTestPin = 5
	// rotationTestMinInterval is the ordinary pause used by native rotation fixtures.
	rotationTestMinInterval = time.Second
)

// RotationRequestsSuite exercises the serialized owner, priority publication and real catalog/WAL lifecycle.
type RotationRequestsSuite struct {
	suite.Suite
}

func TestRotationRequestsSuite(t *testing.T) {
	suite.Run(t, new(RotationRequestsSuite))
}

func (s *RotationRequestsSuite) TestAppliedReceiptSurvivesCleanupFailure() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange
		f := newRotationFixture(t)
		cleanupErr := errors.New("catalog status write failed")
		f.informer.SetActiveStatusFunc = func(string) error { return cleanupErr }
		f.start()
		old := f.manager.proxy.Get()

		// Act
		result := <-f.submit(t.Context(), f.request())

		// Assert
		check := require.New(t)
		check.True(result.Applied)
		check.ErrorIs(result.Err, cleanupErr)
		check.Equal(f.source(), result.Actual)
		check.NotZero(result.PublishedAt)
		check.True(old.IsReadOnly())
		request := f.request()
		request.Target = rotationTestPin
		_, err := f.manager.rotationRequests.Submit(t.Context(), request, rotationTestBudget())
		check.ErrorIs(err, services.ErrRotationDegraded)
		check.Nil(result.Return)
		check.True(f.manager.proxy.HasSlot(), "cleanup failure must release the return slot")
	})
}

func (s *RotationRequestsSuite) TestRegistrationFailureDiscardsCandidateAndReleasesKeeper() {
	synctest.Test(s.T(), func(t *testing.T) {
		f := newRotationFixture(t)
		old := f.manager.proxy.Get()
		writeErr := errors.New("catalog write failed")
		f.journal.beforeWrite = func() error { return writeErr }
		f.start()

		result := <-f.submit(t.Context(), f.request())
		candidate := <-f.prepared

		require.ErrorIs(t, result.Err, writeErr)
		require.False(t, result.Applied)
		require.Same(t, old, f.manager.proxy.Get())
		require.Empty(t, f.manager.proxy.Heads())
		require.NoDirExists(t, filepath.Join(f.dir, candidate))
		require.Len(t, f.catalog.List(nil, nil), 1)
		slots, err := f.manager.proxy.ReserveRotation()
		require.NoError(t, err, "both keeper slots must be reusable")
		f.manager.proxy.ReleaseRotation(slots)
	})
}

func (s *RotationRequestsSuite) TestClosedContainerPreservesRegisteredCandidateForRecovery() {
	synctest.Test(s.T(), func(t *testing.T) {
		f := newRotationFixture(t)
		old := f.manager.proxy.Get()
		started, release := f.journal.blockNextWrite()
		defer release()
		f.start()
		completion := f.submit(t.Context(), f.request())
		<-started
		candidate := <-f.prepared

		// Exercise a closed container independently of the coordinated Manager shutdown.
		require.NoError(t, f.closeProxy())
		release()
		result := <-completion

		require.ErrorIs(t, result.Err, locker.ErrSemaphoreClosed)
		require.False(t, result.Applied)
		require.Same(t, old, f.manager.proxy.Get())
		require.Empty(t, f.manager.proxy.Heads())
		record, err := f.catalog.Get(candidate)
		require.NoError(t, err)
		require.Equal(t, catalog.StatusNew, record.Status())
		require.DirExists(t, filepath.Join(f.dir, candidate))
		require.Zero(t, record.ReferenceCount(), "the unpublished candidate must be closed")
		slots, err := f.manager.proxy.ReserveRotation()
		require.NoError(t, err)
		f.manager.proxy.ReleaseRotation(slots)
	})
}

func (s *RotationRequestsSuite) TestPinAndCancellationDuringRegistrationDoNotVetoSwap() {
	synctest.Test(s.T(), func(t *testing.T) {
		f := newRotationFixture(t)
		started, release := f.journal.blockNextWrite()
		defer release()
		f.start()
		old := f.manager.proxy.Get()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		request := f.request()
		request.PublishBefore = f.clock.Now().Add(time.Second)
		completion := f.submit(ctx, request)
		<-started

		cancel()
		f.clock.Advance(time.Second)
		synctest.Wait()
		require.Empty(t, completion)
		require.Same(t, old, f.manager.proxy.Get())

		pinStarted, pinRead := make(chan struct{}), make(chan *Head, 1)
		go func() {
			close(pinStarted)
			var seen *Head
			f.manager.rotationRequests.Reconfigure(rotationTestTarget, func() uint16 {
				seen = f.manager.proxy.Get()
				return seen.NumberOfShards()
			})
			pinRead <- seen
		}()
		<-pinStarted

		release()
		result := <-completion
		seenByReload := <-pinRead
		require.NoError(t, result.Err)
		require.True(t, result.Applied)
		require.Equal(t, result.Actual, f.source())
		require.Same(t, f.manager.proxy.Get(), seenByReload)
		require.Equal(t, uint16(rotationTestTarget), f.manager.ShardingState().PinnedShards)
		require.Equal(t, []*Head{old}, f.manager.proxy.Heads())
	})
}

func (s *RotationRequestsSuite) TestCancellationBeforePublicationDiscardsCandidate() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange
		f := newRotationFixture(t)
		f.start()
		old := f.manager.proxy.Get()
		release := f.holdPreparation()
		defer release()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		completion := f.submit(ctx, f.request())
		synctest.Wait()
		candidate := <-f.prepared

		// Act
		cancel()
		release()
		result := <-completion

		// Assert
		check := require.New(t)
		check.ErrorIs(result.Err, context.Canceled)
		check.False(result.Applied)
		check.Zero(result.PublishedAt)
		check.Same(old, f.manager.proxy.Get())
		check.Empty(f.manager.proxy.Heads())
		check.NoDirExists(filepath.Join(f.dir, candidate))
		check.Len(f.catalog.List(nil, nil), 1)
		slots, err := f.manager.proxy.ReserveRotation()
		check.NoError(err, "cancellation must release both keeper slots")
		f.manager.proxy.ReleaseRotation(slots)
	})
}

func (s *RotationRequestsSuite) TestEarlierPeriodicDeadlineRejectsCandidateAtPublication() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange
		f := newRotationFixture(t)
		f.start()
		old := f.source()
		release := f.holdPreparation()
		defer release()
		request := f.request()
		request.ProbeBefore = f.clock.Now().Add(time.Minute)
		request.PublishBefore = f.clock.Now().Add(2 * time.Minute)
		completion := f.submit(t.Context(), request)
		synctest.Wait()
		candidate := <-f.prepared

		// Act: the timer still lies in the future, but no longer leaves room for return.
		f.scheduledRotation = f.clock.Now().Add(90 * time.Second)
		release()
		result := <-completion

		// Assert
		check := require.New(t)
		check.ErrorIs(result.Err, services.ErrStaleRotation)
		check.False(result.Applied)
		check.Zero(result.PublishedAt)
		check.Equal(old, f.source())
		check.NoDirExists(filepath.Join(f.dir, candidate))
	})
}

func (s *RotationRequestsSuite) TestExpiredProbeDoesNotBuild() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange
		f := newRotationFixture(t)
		request := f.request()
		request.ProbeBefore = f.clock.Now().Add(time.Second)
		request.PublishBefore = f.clock.Now().Add(time.Minute)
		completion := f.submit(t.Context(), request)

		// Act
		f.clock.Advance(time.Second)
		f.start()
		result := <-completion

		// Assert
		check := require.New(t)
		check.ErrorIs(result.Err, services.ErrStaleRotation)
		check.False(result.Applied)
		check.Equal(request.Source, f.source())
		check.Empty(f.prepared)
	})
}

func (s *RotationRequestsSuite) TestExpiredReturnIsStale() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange
		f := newRotationFixture(t)
		f.start()
		request := f.request()
		request.ProbeBefore = f.clock.Now().Add(time.Second)
		request.PublishBefore = f.clock.Now().Add(time.Minute)
		requests, scheduled := f.manager.ExperimentalRotation()
		probe := <-f.submit(t.Context(), request)
		check := require.New(t)
		check.NoError(probe.Err)
		check.NotNil(probe.Return)
		check.Equal(f.clock.Now(), probe.PublishedAt)
		check.Equal(f.scheduledRotation, scheduled())
		<-f.prepared

		// Act
		f.clock.Advance(time.Minute)
		result, err := requests.SubmitReturn(t.Context(), probe.Return)

		// Assert
		check.ErrorIs(err, services.ErrStaleRotation)
		check.Nil(result)
		check.Equal(probe.Actual, f.source())
		check.Empty(f.prepared)
		check.True(f.manager.proxy.HasSlot(), "expired return must release the unused slot")
	})
}

func (s *RotationRequestsSuite) TestKeeperWithoutReturnSlotRejectsProbeBeforeBuild() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange
		f := newRotationFixture(t)
		check := require.New(t)
		h, err := f.manager.builder.Build(0, rotationTestSeed)
		check.NoError(err)
		_, err = f.catalog.SetStatus(h.ID(), catalog.StatusPersisted)
		check.NoError(err)
		check.NoError(f.manager.proxy.Add(h, 0))
		check.True(f.manager.proxy.HasSlot(), "one slot is not enough for a probe")

		old, retained := f.manager.proxy.Get(), f.manager.proxy.Heads()
		f.start()

		// Act
		result := <-f.submit(t.Context(), f.request())

		// Assert
		check.False(result.Applied)
		check.ErrorIs(result.Err, keeper.ErrorNoSlots)
		check.Same(old, f.manager.proxy.Get())
		check.ElementsMatch(retained, f.manager.proxy.Heads())
		check.Empty(f.prepared)
		check.Nil(result.Return)
	})
}

func (s *RotationRequestsSuite) TestInsufficientProbeAndReturnBudgetDoesNotBuild() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange: the probe alone fits, but the combined WAL projection does not.
		f := newRotationFixture(t)
		f.capacity.WALAvailableBytes = rotationTestBudget().Probe.WALBytes
		old := f.manager.proxy.Get()
		f.start()

		// Act
		result := <-f.submit(t.Context(), f.request())

		// Assert
		check := require.New(t)
		check.ErrorIs(result.Err, services.ErrRotationBudget)
		check.False(result.Applied)
		check.Nil(result.Return)
		check.Empty(f.prepared)
		check.Same(old, f.manager.proxy.Get())
		check.Empty(f.manager.proxy.Heads())
	})
}

func (s *RotationRequestsSuite) TestInvalidDeadlineOrderRejectsProbe() {
	// Arrange
	t := s.T()
	f := newRotationFixture(t)
	request := f.request()
	request.ProbeBefore = f.clock.Now().Add(time.Second)
	request.PublishBefore = request.ProbeBefore

	// Act
	result, err := f.manager.rotationRequests.Submit(t.Context(), request, rotationTestBudget())

	// Assert
	s.Require().ErrorIs(err, services.ErrInvalidRotation)
	s.Nil(result)
}

func (s *RotationRequestsSuite) TestLateReturnAdmissionCannotReplayAfterResourceRefusal() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange: release the original lease and give the new admission no usable WAL capacity.
		f := newRotationFixture(t)
		f.start()
		check := require.New(t)
		probe := <-f.submit(t.Context(), f.request())
		check.NoError(probe.Err)
		check.NotNil(probe.Return)
		requests := f.manager.rotationRequests
		requests.ReleaseReturn(probe.Return)
		f.clock.Advance(rotationTestMinInterval)
		f.capacity.WALAvailableBytes = 0
		request := services.RotationRequest{
			Source: probe.Actual, Target: rotationTestSeed, PolicyEpoch: requests.PolicyEpoch(),
			PublishBefore: f.clock.Now().Add(time.Second),
		}
		publication := requests.ReshardStatus().Publications
		budget := rotationTestBudget()

		// Act: recovering the disk cannot replay a failed late attempt for the same publication.
		completion, err := requests.SubmitLateReturn(t.Context(), &request, budget, publication)
		check.NoError(err)
		refused := <-completion
		f.capacity.WALAvailableBytes = budget.Return.WALBytes
		replay, replayErr := requests.SubmitLateReturn(t.Context(), &request, budget, publication)

		// Assert
		check.ErrorIs(refused.Err, services.ErrRotationBudget)
		check.False(refused.Applied)
		check.Nil(refused.Return)
		check.Equal(probe.Actual, refused.Actual)
		check.ErrorIs(replayErr, services.ErrStaleRotation)
		check.Nil(replay)
		check.Equal(probe.Actual, f.source())
		check.Equal(publication, requests.ReshardStatus().Publications)
		check.Len(f.prepared, 1)
		check.True(f.manager.proxy.HasSlot())
	})
}

func (s *RotationRequestsSuite) TestLateReturnCutoffBeforeRegistrationDiscardsCandidate() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange: pause after building the candidate, before durable registration.
		f := newRotationFixture(t)
		f.start()
		check := require.New(t)
		probe := <-f.submit(t.Context(), f.request())
		check.NoError(probe.Err)
		check.NotNil(probe.Return)
		<-f.prepared
		requests := f.manager.rotationRequests
		requests.ReleaseReturn(probe.Return)
		f.clock.Advance(rotationTestMinInterval)
		release := f.holdPreparation()
		defer release()
		request := services.RotationRequest{
			Source: probe.Actual, Target: rotationTestSeed, PolicyEpoch: requests.PolicyEpoch(),
			PublishBefore: f.clock.Now().Add(time.Second),
		}
		publication := requests.ReshardStatus().Publications

		// Act
		completion, err := requests.SubmitLateReturn(t.Context(), &request, rotationTestBudget(), publication)
		check.NoError(err)
		synctest.Wait()
		candidate := <-f.prepared
		f.clock.Advance(time.Second)
		release()
		refused := <-completion

		// Assert
		check.ErrorIs(refused.Err, services.ErrStaleRotation)
		check.False(refused.Applied)
		check.Nil(refused.Return)
		check.Equal(probe.Actual, f.source())
		check.Equal(publication, requests.ReshardStatus().Publications)
		check.NoDirExists(filepath.Join(f.dir, candidate))
		check.True(f.manager.proxy.HasSlot())
	})
}

func (s *RotationRequestsSuite) TestManualPinInvalidatesPublishedProbeReturn() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange
		f := newRotationFixture(t)
		check := require.New(t)
		f.start()
		probe := <-f.submit(t.Context(), f.request())
		check.NoError(probe.Err)
		check.NotNil(probe.Return)

		// Act: pin the already active count without replacing the head.
		f.applyPin(rotationTestTarget)
		synctest.Wait()
		_, err := f.manager.rotationRequests.SubmitReturn(t.Context(), probe.Return)

		// Assert
		check.ErrorIs(err, services.ErrStaleRotation)
		check.Equal(probe.Actual, f.source())
		check.True(f.manager.proxy.HasSlot())
	})
}

func (s *RotationRequestsSuite) TestManualReloadSupersedesCandidateAtPublication() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange
		f := newRotationFixture(t)
		check := require.New(t)
		f.start()
		old := f.manager.proxy.Get()
		release := f.holdPreparation()
		defer release()
		completion := f.submit(t.Context(), f.request())
		synctest.Wait()
		candidate := <-f.prepared
		check.DirExists(filepath.Join(f.dir, candidate))
		check.Len(f.catalog.List(nil, nil), 1)
		check.Empty(f.manager.proxy.Heads())
		check.Empty(completion)

		// Act
		f.applyPin(rotationTestPin)
		release()
		result := <-completion
		synctest.Wait()

		// Assert
		check.ErrorIs(result.Err, services.ErrStaleRotation)
		check.False(result.Applied)
		check.Equal(old.ID(), result.Actual.ID)
		check.NoDirExists(filepath.Join(f.dir, candidate))
		check.Equal(uint16(rotationTestPin), f.manager.proxy.Get().NumberOfShards())
		check.Equal(uint64(1), f.manager.proxy.Get().Generation())
		check.Equal([]*Head{old}, f.manager.proxy.Heads())
	})
}

func (s *RotationRequestsSuite) TestPinABAInvalidatesOlderEpoch() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange
		f := newRotationFixture(t)
		f.start()
		release := f.holdPreparation()
		defer release()
		completion := f.submit(t.Context(), f.request())
		synctest.Wait()
		candidate := <-f.prepared

		// Act
		f.applyPin(rotationTestSeed)
		f.applyPin(0)
		release()
		result := <-completion

		// Assert
		check := require.New(t)
		check.ErrorIs(result.Err, services.ErrStaleRotation)
		check.False(result.Applied)
		check.Equal(uint16(rotationTestSeed), f.manager.proxy.Get().NumberOfShards())
		check.Empty(f.manager.proxy.Heads())
		check.NoDirExists(filepath.Join(f.dir, candidate))
	})
}

func (s *RotationRequestsSuite) TestPinDuringProbeCleanupDiscardsReturnReservation() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange: wait after publication, before the owner hands out a return token.
		f := newRotationFixture(t)
		cleanup := make(chan struct{})
		resume := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(resume) })
		defer unblock()
		setActive := f.informer.SetActiveStatusFunc
		f.informer.SetActiveStatusFunc = func(id string) error {
			close(cleanup)
			<-resume

			return setActive(id)
		}

		f.start()
		completion := f.submit(t.Context(), f.request())
		<-cleanup

		// Act
		f.applyPin(rotationTestTarget)
		unblock()
		result := <-completion

		// Assert
		check := require.New(t)
		check.NoError(result.Err)
		check.True(result.Applied)
		check.Nil(result.Return)
		check.Equal(result.Actual, f.source())
		check.True(f.manager.proxy.HasSlot())
	})
}

func (s *RotationRequestsSuite) TestPreparedHeadDiscardIsIdempotent() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange
		f := newRotationFixture(t)
		check := require.New(t)
		prepared, err := f.manager.builder.PrepareRotation(1, rotationTestTarget)
		check.NoError(err)
		id := prepared.Head().ID()
		check.DirExists(filepath.Join(f.dir, id))
		_, err = f.catalog.Get(id)
		check.Error(err)

		// Act
		first, second := prepared.Discard(), prepared.Discard()

		// Assert
		check.NoError(first)
		check.NoError(second)
		check.Error(prepared.Register())
		check.NoDirExists(filepath.Join(f.dir, id))
		check.Len(f.catalog.List(nil, nil), 1)
	})
}

func (s *RotationRequestsSuite) TestPublicationAcknowledgesActualAndTimerKeepsTarget() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange
		f := newRotationFixture(t)
		check := require.New(t)
		f.start()
		old := f.manager.proxy.Get()
		release := f.holdPreparation()
		defer release()
		request := f.request()
		completion := f.submit(t.Context(), request)
		synctest.Wait()
		check.Empty(completion)
		check.Same(old, f.manager.proxy.Get())
		_, err := f.manager.rotationRequests.Submit(t.Context(), request, rotationTestBudget())
		check.ErrorIs(err, services.ErrRotationBusy)

		// Act
		f.clock.Advance(rotationTestMinInterval / 2)
		release()
		result, received := <-completion
		_, acceptsAnotherResult := <-completion
		afterAuto := f.source()
		_, busyErr := f.manager.rotationRequests.Submit(t.Context(), request, rotationTestBudget())
		f.clock.Advance(rotationTestMinInterval / 2)
		f.timer <- struct{}{}
		synctest.Wait()
		_, returnErr := f.manager.rotationRequests.SubmitReturn(t.Context(), result.Return)
		replay := <-f.submit(t.Context(), request)

		// Assert
		check.True(received)
		check.NotNil(result.Return)
		check.ErrorIs(busyErr, services.ErrRotationBusy)
		check.ErrorIs(returnErr, services.ErrStaleRotation)
		check.NotNil(result)
		check.False(acceptsAnotherResult)
		check.NoError(result.Err)
		check.True(result.Applied)
		check.NotZero(result.PublishedAt)
		check.Equal(afterAuto, result.Actual)
		check.Equal(uint16(rotationTestTarget), result.Actual.Shards)
		check.Equal(old.Generation()+1, result.Actual.Generation)
		check.ErrorIs(replay.Err, services.ErrStaleRotation)
		check.Equal(result.Actual.Generation+1, f.source().Generation)
		check.Equal(result.Actual.Shards, f.source().Shards)
		check.Equal(result.Actual.Shards, f.manager.ShardingState().DesiredShards)
		check.Equal(services.ReshardStatus{Publications: 1, Remaining: rotationTestMinInterval / 2},
			f.manager.rotationRequests.ReshardStatus())
		check.Len(f.manager.proxy.Heads(), 2)
	})
}

func (s *RotationRequestsSuite) TestReleaseReturnAcceptsProbeWithoutRotating() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange
		f := newRotationFixture(t)
		check := require.New(t)
		f.start()
		probe := <-f.submit(t.Context(), f.request())
		check.NoError(probe.Err)
		check.NotNil(probe.Return)

		// Act
		f.manager.rotationRequests.ReleaseReturn(probe.Return)
		f.manager.rotationRequests.ReleaseReturn(probe.Return)
		_, err := f.manager.rotationRequests.SubmitReturn(t.Context(), probe.Return)

		// Assert
		check.ErrorIs(err, services.ErrStaleRotation)
		check.Equal(probe.Actual, f.source())
		check.True(f.manager.proxy.HasSlot())
	})
}

func (s *RotationRequestsSuite) TestReservedReturnUsesFinalSlotWithoutEviction() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange
		f := newRotationFixture(t)
		check := require.New(t)
		f.start()
		old := f.manager.proxy.Get()
		request := f.request()
		request.ProbeBefore = f.clock.Now().Add(time.Second)
		request.PublishBefore = f.clock.Now().Add(time.Minute)
		probe := <-f.submit(t.Context(), request)
		check.NoError(probe.Err)
		check.NotNil(probe.Return)
		trial := f.manager.proxy.Get()
		check.False(f.manager.proxy.HasSlot(), "ordinary admission must see the return slot as reserved")

		// Act
		f.clock.Advance(rotationTestMinInterval / 2)
		completion, err := f.manager.rotationRequests.SubmitReturn(t.Context(), probe.Return)
		check.NoError(err)
		result := <-completion
		_, acceptsAnotherResult := <-completion
		_, replayErr := f.manager.rotationRequests.SubmitReturn(t.Context(), probe.Return)
		early := <-f.submit(t.Context(), f.request())

		// Assert
		check.NoError(result.Err)
		check.True(result.Applied)
		check.Nil(result.Return)
		check.False(acceptsAnotherResult)
		check.ErrorIs(replayErr, services.ErrStaleRotation)
		check.ErrorIs(early.Err, services.ErrRotationInterval)
		check.Equal(services.ReshardStatus{Publications: 2, Remaining: rotationTestMinInterval},
			f.manager.rotationRequests.ReshardStatus())
		check.Equal(f.source(), result.Actual)
		check.Equal(trial.Generation()+1, result.Actual.Generation)
		check.Equal(old.NumberOfShards(), result.Actual.Shards)
		check.Equal(result.Actual.Shards, f.manager.ShardingState().DesiredShards)
		check.ElementsMatch([]*Head{old, trial}, f.manager.proxy.Heads())
	})
}

func (s *RotationRequestsSuite) TestReturnRechecksHeadroomAndCannotBeRetried() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange
		f := newRotationFixture(t)
		check := require.New(t)
		f.start()
		probe := <-f.submit(t.Context(), f.request())
		check.NoError(probe.Err)
		check.NotNil(probe.Return)
		<-f.prepared
		f.capacity.MaxFDs = f.capacity.OpenFDs

		// Act
		completion, err := f.manager.rotationRequests.SubmitReturn(t.Context(), probe.Return)
		check.NoError(err)
		result := <-completion
		_, replayErr := f.manager.rotationRequests.SubmitReturn(t.Context(), probe.Return)

		// Assert
		check.ErrorIs(result.Err, services.ErrRotationBudget)
		check.False(result.Applied)
		check.ErrorIs(replayErr, services.ErrRotationDegraded)
		check.Equal(probe.Actual, f.source())
		check.Empty(f.prepared)
		check.True(f.manager.proxy.HasSlot(), "failed return must release the unused slot")
	})
}

func (s *RotationRequestsSuite) TestReshardIntervalStartsAtSwap() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange: require an explicit interval and start with no publication history.
		f := newRotationFixtureInDir(t, t.TempDir())
		check := require.New(t)
		f.start()
		requests := f.manager.rotationRequests
		request := f.request()
		_, err := requests.Submit(t.Context(), request, rotationTestBudget())
		check.ErrorIs(err, services.ErrRotationIntervalPolicy)
		check.ErrorIs(requests.ConfigureReshardInterval(0), services.ErrRotationIntervalPolicy)
		check.NoError(requests.ConfigureReshardInterval(rotationTestMinInterval))
		check.ErrorIs(requests.ConfigureReshardInterval(time.Nanosecond), services.ErrRotationIntervalPolicy)
		f.clock.Advance(rotationTestMinInterval - time.Nanosecond)
		tooEarly := <-f.submit(t.Context(), request)
		check.ErrorIs(tooEarly.Err, services.ErrRotationInterval)
		check.Empty(f.prepared)

		// Act: durable registration completes, but the swap still waits for the admitted append.
		f.clock.Advance(time.Nanosecond)
		release := f.holdAppend()
		defer release()
		completion := f.submit(t.Context(), request)
		synctest.Wait()
		check.NotEmpty(f.prepared)
		check.Empty(completion)
		check.Equal(request.Source, f.source())
		check.Len(f.catalog.List(nil, nil), 2)
		f.clock.Advance(rotationTestMinInterval)
		release()
		result := <-completion

		// Assert: the whole interval remains after swap, not after submission or preparation.
		check.NoError(result.Err)
		check.True(result.Applied)
		check.Equal(f.clock.Now(), result.PublishedAt)
		check.Equal(services.ReshardStatus{Publications: 1, Remaining: rotationTestMinInterval},
			requests.ReshardStatus())
	})
}

func (s *RotationRequestsSuite) TestShutdownResolvesPendingRequest() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange
		f := newRotationFixture(t)
		completion := f.submit(t.Context(), f.request())
		f.stop()

		// Act
		f.start()
		result, received := <-completion
		_, acceptsAnotherResult := <-completion
		_, err := f.manager.rotationRequests.Submit(t.Context(), f.request(), rotationTestBudget())

		// Assert
		check := require.New(t)
		check.True(received)
		check.NotNil(result)
		check.False(acceptsAnotherResult)
		check.False(result.Applied)
		check.ErrorIs(result.Err, services.ErrRotationStopped)
		check.ErrorIs(err, services.ErrRotationStopped)
		check.Equal(uint16(rotationTestSeed), f.source().Shards)
	})
}

func (s *RotationRequestsSuite) TestSubmitSnapshotsRequestBeforeRotationStarts() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange
		f := newRotationFixture(t)
		request := f.request()
		target := request.Target
		completion := f.submit(t.Context(), request)

		// Act
		request.Target = rotationTestPin
		f.start()
		result := <-completion

		// Assert
		check := require.New(t)
		check.NoError(result.Err)
		check.True(result.Applied)
		check.Equal(target, f.source().Shards)
	})
}

func (s *RotationRequestsSuite) TestUnpinnedReloadKeepsPublishedCount() {
	synctest.Test(s.T(), func(t *testing.T) {
		// Arrange
		f := newRotationFixture(t)
		check := require.New(t)
		f.start()
		probe := <-f.submit(t.Context(), f.request())
		check.NoError(probe.Err)
		check.NotNil(probe.Return)

		// Act: reload with no pin while the return reservation is still live.
		f.clock.Advance(rotationTestMinInterval / 2)
		f.applyPin(0)
		synctest.Wait()
		_, err := f.manager.rotationRequests.SubmitReturn(t.Context(), probe.Return)

		// Assert
		check.ErrorIs(err, services.ErrStaleRotation)
		check.Equal(probe.Actual, f.source())
		check.Equal(probe.Actual.Shards, f.manager.ShardingState().DesiredShards)
		check.Equal(services.ReshardStatus{Publications: 1, Remaining: rotationTestMinInterval / 2},
			f.manager.rotationRequests.ReshardStatus())

		// A manual pin still changes the count, and removing it keeps the new head.
		f.applyPin(rotationTestPin)
		synctest.Wait()
		pinned := f.source()
		check.Equal(uint16(rotationTestPin), pinned.Shards)
		check.Equal(pinned.Shards, f.manager.ShardingState().PinnedShards)

		f.applyPin(0)
		synctest.Wait()
		check.Equal(pinned, f.source())
		state := f.manager.ShardingState()
		check.Zero(state.PinnedShards)
		check.Equal(pinned.Shards, state.DesiredShards)
		check.Equal(services.ReshardStatus{Publications: 2, Remaining: rotationTestMinInterval},
			f.manager.rotationRequests.ReshardStatus())
		next := f.request()
		check.ErrorIs((<-f.submit(t.Context(), next)).Err, services.ErrRotationInterval)
	})
}

func TestManagerRestartAppliesFallbackShardPin(t *testing.T) {
	// Arrange: leave a two-shard head in the catalog before restarting with a pin.
	dir := t.TempDir()
	var saved services.RotationHead
	var restartedAt time.Time
	t.Run("persist active head", func(t *testing.T) {
		f := newRotationFixtureInDir(t, dir)
		saved, restartedAt = f.source(), f.clock.Now()
	})

	synctest.Test(t, func(t *testing.T) {
		const featurePin = 1
		clock := clockwork.NewFakeClockAt(restartedAt)
		manager := newShardStartupTestManager(t, clock, &Options{
			DataDir: dir, NumberOfShards: rotationTestTarget, FallbackShardPin: featurePin,
		})
		require.Equal(t, saved.ID, manager.Proxy().Get().ID())
		require.Equal(t, uint16(featurePin), manager.ShardingState().PinnedShards)

		// Act: run the startup reconciliation.
		runErr := make(chan error, 1)
		go func() { runErr <- manager.Run() }()
		defer func() {
			require.NoError(t, manager.Shutdown(t.Context()))
			require.NoError(t, <-runErr)
		}()
		synctest.Wait()

		// Assert: the pin was applied through a new head, not by reinterpreting the catalog head.
		require.Equal(t, uint16(featurePin), manager.Proxy().Get().NumberOfShards())
		require.NotEqual(t, saved.ID, manager.Proxy().Get().ID())

		// An explicit YAML pin still wins, and deleting it restores the feature pin, not the seed.
		yaml, err := config.Load("number_of_shards: 3\n", false, log.NewNopLogger())
		require.NoError(t, err)
		require.NoError(t, manager.ApplyConfig(yaml))
		synctest.Wait()
		require.Equal(t, uint16(rotationTestTarget), manager.Proxy().Get().NumberOfShards())
		require.Equal(t, uint16(rotationTestTarget), manager.ShardingState().PinnedShards)

		require.NoError(t, manager.ApplyConfig(&config.DefaultConfig))
		synctest.Wait()
		require.Equal(t, uint16(featurePin), manager.Proxy().Get().NumberOfShards())
		require.Equal(t, uint16(featurePin), manager.ShardingState().PinnedShards)
	})
}

func TestManagerRestartKeepsPublishedShardCount(t *testing.T) {
	// Arrange: publish a native head at a different shard count, then close the owner and catalog.
	dir := t.TempDir()
	var published services.RotationHead
	var restartedAt time.Time
	t.Run("publish probe", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newRotationFixtureInDir(t, dir)
			f.start()
			require.NoError(t, f.manager.rotationRequests.ConfigureReshardInterval(rotationTestMinInterval))
			f.clock.Advance(rotationTestMinInterval)
			result := <-f.submit(t.Context(), f.request())
			require.NoError(t, result.Err)
			require.True(t, result.Applied)
			published, restartedAt = result.Actual, f.clock.Now().Add(rotationTestMinInterval/2)
		})
	})
	require.Equal(t, uint16(rotationTestTarget), published.Shards)

	// Act: reopen the catalog and load startup config without a manual pin.
	clock := clockwork.NewFakeClockAt(restartedAt)
	manager := newShardStartupTestManager(t, clock, &Options{DataDir: dir, NumberOfShards: rotationTestSeed})
	require.Equal(t, published.Shards, manager.ShardingState().DesiredShards)
	require.NoError(t, manager.ApplyConfig(&config.DefaultConfig))

	// Assert: neither the seed nor startup ApplyConfig replaced the recovered target.
	actual := manager.Proxy().Get()
	require.Equal(t, published.ID, actual.ID())
	require.Equal(t, published.Shards, actual.NumberOfShards())
	require.Equal(t, ShardingState{DesiredShards: published.Shards}, manager.ShardingState())

	requests, _ := manager.ExperimentalRotation()
	require.NoError(t, requests.ConfigureReshardInterval(rotationTestMinInterval))
	require.Equal(t, services.ReshardStatus{Remaining: rotationTestMinInterval}, requests.ReshardStatus())
	clock.Advance(rotationTestMinInterval / 2)
	require.NoError(t, requests.ConfigureReshardInterval(rotationTestMinInterval))
	require.Equal(t, services.ReshardStatus{Remaining: rotationTestMinInterval / 2}, requests.ReshardStatus())
	clock.Advance(rotationTestMinInterval / 2)
	require.Zero(t, requests.ReshardStatus().Remaining)
}

func TestManagerShardSettingsOnEmptyCatalog(t *testing.T) {
	cases := []struct {
		name       string
		yamlPin    uint16
		featurePin uint16
		wantShards uint16
		wantPin    uint16
	}{
		{name: "initial count is not pinned", wantShards: rotationTestTarget},
		{name: "feature pin wins over seed", featurePin: 1, wantShards: 1, wantPin: 1},
		{name: "YAML pin wins over feature pin", yamlPin: 5, featurePin: 1, wantShards: 5, wantPin: 5},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			clock := clockwork.NewFakeClockAt(time.Unix(1000, 0))
			opts := &Options{
				DataDir: t.TempDir(), NumberOfShards: rotationTestTarget,
				PinnedShards: tc.yamlPin, FallbackShardPin: tc.featurePin,
			}

			// Act
			manager := newShardStartupTestManager(t, clock, opts)

			// Assert
			require.Equal(t, tc.wantShards, manager.Proxy().Get().NumberOfShards())
			require.Equal(t, ShardingState{DesiredShards: tc.wantShards, PinnedShards: tc.wantPin}, manager.ShardingState())
		})
	}
}

// newShardStartupTestManager opens an actual catalog and leaves the services unstarted.
func newShardStartupTestManager(t *testing.T, clock clockwork.Clock, opts *Options) *Manager {
	t.Helper()
	opts.BlockDuration, opts.CommitInterval = time.Hour, time.Minute
	opts.KeeperCapacity = keeper.MinHeadConvertingQueueSize
	opts.MaxSegmentSize = 1024
	registry := prometheus.NewRegistry()
	journal, err := catalog.NewFileLogV2(filepath.Join(opts.DataDir, "catalog.log"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, journal.Close()) })
	ctlg, err := catalog.New(clock, journal, catalog.DefaultIDGenerator{}, catalog.DefaultMaxLogFileSize, registry)
	require.NoError(t, err)
	manager, err := NewManager(
		opts, clock, ctlg, NewTriggerNotifier(), NewTriggerNotifier(), ready.NewNotifiableNotifier(), registry,
	)
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		require.NoError(t, manager.Shutdown(ctx))
	})

	return manager
}

// rotationFixture owns native heads and lets a deterministic test hold append admission or service shutdown.
type rotationFixture struct {
	t                 *testing.T
	ctx               context.Context
	stop              context.CancelFunc
	closeProxy        func() error
	catalog           *catalog.Catalog
	journal           *rotationTestJournal
	manager           *Manager
	informer          *mock.HeadInformerMock
	registry          *prometheus.Registry
	dir               string
	prepared          chan string
	prepareGate       <-chan struct{}
	timer             chan struct{}
	capacity          services.RotationCapacity
	clock             *clockwork.FakeClock
	scheduledRotation time.Time
}

// newRotationFixture prepares one actual head, but starts the owner only on request.
func newRotationFixture(t *testing.T) *rotationFixture {
	t.Helper()
	f := newRotationFixtureInDir(t, t.TempDir())
	require.NoError(t, f.manager.rotationRequests.ConfigureReshardInterval(rotationTestMinInterval))
	f.clock.Advance(rotationTestMinInterval)

	return f
}

// newRotationFixtureInDir allows restart checks to reopen the fixture's durable storage.
func newRotationFixtureInDir(t *testing.T, dir string) *rotationFixture {
	t.Helper()
	return newRotationFixtureWithKeeper(t, dir, keeper.MinHeadConvertingQueueSize)
}

// newRotationFixtureWithKeeper sets the retention envelope for native rotation scenarios.
func newRotationFixtureWithKeeper(t *testing.T, dir string, capacity int) *rotationFixture {
	t.Helper()
	fileLog, err := catalog.NewFileLogV2(filepath.Join(dir, "catalog.log"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, fileLog.Close()) })
	journal := &rotationTestJournal{Log: fileLog}
	registry := prometheus.NewRegistry()
	clock := clockwork.NewFakeClockAt(time.Unix(1000, 0))
	ctlg, err := catalog.New(
		clock,
		journal,
		catalog.DefaultIDGenerator{},
		catalog.DefaultMaxLogFileSize,
		registry,
	)
	require.NoError(t, err)
	builder := NewBuilder(ctlg, dir, 1024, registry, 0)
	active, err := builder.Build(0, rotationTestSeed)
	require.NoError(t, err)
	info := &headInformer{catalog: ctlg}
	require.NoError(t, info.SetActiveStatus(active.ID()))
	proxy := NewProxy(
		container.NewWeighted(active, container.DefaultBackPressure),
		keeper.NewKeeper[Head](capacity, NewTriggerNotifier()),
		services.CFSViaRange[*shard.Shard, *Head],
	)
	closeProxy := sync.OnceValue(proxy.Close)
	t.Cleanup(func() { require.NoError(t, closeProxy()) })
	cfg := NewConfig(rotationTestSeed)
	manager := &Manager{cfg: cfg, proxy: proxy, builder: builder}
	ctx, stop := context.WithCancel(t.Context())
	t.Cleanup(stop)

	f := &rotationFixture{
		t: t, ctx: ctx, stop: stop, catalog: ctlg, journal: journal, manager: manager, registry: registry, dir: dir,
		closeProxy: closeProxy,
		informer: &mock.HeadInformerMock{
			CreatedAtFunc: info.CreatedAt, SetActiveStatusFunc: info.SetActiveStatus,
			SetRotatedStatusFunc: info.SetRotatedStatus,
		},
		prepared: make(chan string, 4), timer: make(chan struct{}, 1),
		clock: clock, scheduledRotation: clock.Now().Add(time.Hour),
		capacity: services.RotationCapacity{
			RSSBytes: 128 << 20, MemoryAvailableBytes: 1 << 30,
			MaxFDs: 1024, OpenFDs: 32, WALAvailableBytes: 1 << 30,
		},
	}
	manager.nextRotation = func() time.Time { return f.scheduledRotation }
	manager.rotationRequests = services.NewScheduledRotationRequests[*keeper.SlotReservation](
		cfg,
		func(context.Context) (services.RotationCapacity, error) {
			capacity := f.capacity
			capacity.Backlog = ctlg.PersistenceBacklog(proxy.Get().ID())

			return capacity, nil
		},
		clock,
		manager.nextRotation,
	)

	return f
}

// applyPin exercises the actual receiver-config reload rather than changing test-only state.
func (f *rotationFixture) applyPin(shards uint16) {
	f.t.Helper()
	raw := ""
	if shards != 0 {
		raw = "number_of_shards: " + strconv.FormatUint(uint64(shards), 10) + "\n"
	}

	cfg, err := config.Load(raw, false, log.NewNopLogger())
	require.NoError(f.t, err)

	require.NoError(f.t, f.manager.ApplyConfig(cfg))
}

// holdPreparation pauses a detached candidate before the owner's final veto checks.
func (f *rotationFixture) holdPreparation() func() {
	gate := make(chan struct{})
	f.prepareGate = gate

	return sync.OnceFunc(func() { close(gate) })
}

// rotationTestJournal controls the next durable write while still using the real file log.
type rotationTestJournal struct {
	catalog.Log
	beforeWrite func() error
}

// blockNextWrite stops before delegating the next write and fsync to the actual journal.
func (j *rotationTestJournal) blockNextWrite() (<-chan struct{}, func()) {
	started, resume := make(chan struct{}), make(chan struct{})
	j.beforeWrite = func() error {
		close(started)
		<-resume

		return nil
	}

	return started, sync.OnceFunc(func() { close(resume) })
}

// Write runs the one-shot test hook and persists the record unless the hook fails.
func (j *rotationTestJournal) Write(record *catalog.SerializedRecord) error {
	if hook := j.beforeWrite; hook != nil {
		j.beforeWrite = nil
		if err := hook(); err != nil {
			return err
		}
	}

	return j.Log.Write(record)
}

// holdAppend keeps one admitted operation active until the test calls the returned release.
func (f *rotationFixture) holdAppend() func() {
	f.t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	unblock := sync.OnceFunc(func() { close(release) })
	f.t.Cleanup(func() {
		unblock()
		require.NoError(f.t, <-done)
	})
	go func() {
		done <- f.manager.proxy.With(f.ctx, func(*Head) error {
			close(entered)
			<-release

			return nil
		})
	}()
	<-entered

	return unblock
}

// request binds the currently visible head and configuration revision.
func (f *rotationFixture) request() *services.RotationRequest {
	return &services.RotationRequest{
		Source: f.source(), Target: rotationTestTarget, PolicyEpoch: f.manager.rotationRequests.PolicyEpoch(),
	}
}

// source reads the actual head without accessing the configured target.
func (f *rotationFixture) source() services.RotationHead {
	h := f.manager.proxy.Get()

	return services.RotationHead{ID: h.ID(), Generation: h.Generation(), Shards: h.NumberOfShards()}
}

// start launches the real owner and ensures it is joined before releasing the native fixture.
func (f *rotationFixture) start() {
	f.t.Helper()
	m := f.manager
	rotator := services.NewRotator(
		m.proxy,
		func(generation uint64, shards uint16) (*PreparedRotation, error) {
			prepared, err := m.builder.PrepareRotation(generation, shards)
			if err == nil {
				f.prepared <- prepared.Head().ID()
				if f.prepareGate != nil {
					<-f.prepareGate
				}
			}

			return prepared, err
		},
		&mock.MediatorMock{CFunc: func() <-chan struct{} { return f.timer }},
		m.cfg,
		f.informer,
		head.CopyAddedSeries[*shard.Shard, *shard.PerGoroutineShard](shard.CopyLSSWithShrink),
		func() {},
		f.registry,
		m.rotationRequests,
	)
	m.rotationEpoch = rotator.RotationEpoch
	done := make(chan error, 1)
	go func() { done <- rotator.Execute(f.ctx) }()
	f.t.Cleanup(func() {
		f.stop()
		require.NoError(f.t, <-done)
	})
}

// submit returns only after the owner accepted the single outstanding request.
func (f *rotationFixture) submit(
	ctx context.Context, request *services.RotationRequest,
) <-chan *services.RotationResult {
	f.t.Helper()
	result, err := f.manager.rotationRequests.Submit(ctx, request, rotationTestBudget())
	require.NoError(f.t, err)

	return result
}

// rotationTestBudget fits two small transitions against the fixture's sampled limits.
func rotationTestBudget() *services.RotationBudget {
	return &services.RotationBudget{
		Probe:       services.RotationResources{MemoryBytes: 64 << 20, FDs: 16, WALBytes: 32 << 20},
		Return:      services.RotationResources{MemoryBytes: 64 << 20, FDs: 16, WALBytes: 32 << 20},
		MaxRSSBytes: 1 << 30,
		MaxBacklog:  2,
	}
}
