package storage

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	appendobservations "github.com/prometheus/prometheus/pp-pkg/storage/observations/appender"
	pp_storage "github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/head/container"
)

// AdapterAppendConcurrencySuite creates its real head and all workers inside each synctest bubble.
type AdapterAppendConcurrencySuite struct {
	suite.Suite
}

func TestAdapterAppendConcurrencySuite(t *testing.T) {
	suite.Run(t, new(AdapterAppendConcurrencySuite))
}

func (s *AdapterAppendConcurrencySuite) TestCancelledQueuePreservesOfferedLoad() {
	s.inBubble(func(t *testing.T, f *AdapterAppendSuite) {
		release := f.holdAdmission(t)
		defer release()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		batch := f.batch(3)
		done := make(chan error, 1)
		go func() {
			_, err := f.adapter.AppendTimeSeries(ctx, batch, f.state, false)
			done <- err
		}()
		synctest.Wait()
		snapshot := f.adapter.appendObservations.Snapshot()
		require.Equal(t, uint64(1), snapshot.Load().Waiting)
		snapshot = f.adapter.appendObservations.Snapshot()
		require.Equal(t, uint64(3), snapshot.Load().WaitingSamples)
		f.clock.Advance(4 * time.Second)

		cancel()
		synctest.Wait()

		require.NoError(t, <-done, "Go-model append must preserve the legacy admission result")
		require.Equal(t, 1, batch.destroyed)
		snapshot = f.adapter.appendObservations.Snapshot()
		require.Equal(t, appendobservations.LoadSnapshot{
			Offered: appendobservations.LoadCount{Calls: 1, Samples: 3}, Canceled: appendobservations.LoadCount{Calls: 1, Samples: 3},
			WaitingSeconds: 4,
		}, snapshot.Load())
		duration := &dto.Metric{}
		require.NoError(t, f.adapter.appendDuration.Write(duration))
		require.Equal(t, float64(4000000), duration.GetHistogram().GetSampleSum())
		require.Equal(t, uint64(1), duration.GetHistogram().GetSampleCount())
	})
}

func (s *AdapterAppendConcurrencySuite) TestInflightGaugeEndsWithTheAppend() {
	s.inBubble(func(t *testing.T, f *AdapterAppendSuite) {
		batch := &blockingAppendBatch{
			appendBatch: *f.batch(3), entered: make(chan struct{}), release: make(chan struct{}),
		}
		unblock := sync.OnceFunc(func() { close(batch.release) })
		defer unblock()
		done := make(chan error, 1)
		go func() {
			_, err := f.adapter.AppendTimeSeries(f.ctx, batch, f.state, false)
			done <- err
		}()
		<-batch.entered
		synctest.Wait()
		snapshot := f.adapter.appendObservations.Snapshot()
		load := snapshot.Load()
		require.Equal(t, uint64(1), load.Inflight)
		require.Equal(t, uint64(3), load.InflightSamples)
		require.Zero(t, load.Waiting)
		f.clock.Advance(6 * time.Second)

		unblock()
		synctest.Wait()

		require.NoError(t, <-done)
		require.Equal(t, 1, batch.destroyed)
		snapshot = f.adapter.appendObservations.Snapshot()
		require.Equal(t, appendobservations.LoadSnapshot{
			Offered: appendobservations.LoadCount{Calls: 1, Samples: 3}, Admitted: appendobservations.LoadCount{Calls: 1, Samples: 3},
			Completed: appendobservations.LoadCount{Calls: 1, Samples: 3}, AcceptedSamples: 3, CacheMissSeries: 1,
			InflightSeconds: 6, HeadID: f.proxy.Get().ID(), HeadEpoch: 1,
		}, snapshot.Load())
		duration := &dto.Metric{}
		require.NoError(t, f.adapter.appendDuration.Write(duration))
		require.Equal(t, float64(6000000), duration.GetHistogram().GetSampleSum())
		require.Equal(t, uint64(1), duration.GetHistogram().GetSampleCount())
		families, err := f.registry.Gather()
		require.NoError(t, err)
		var stageNanoseconds float64

		for _, family := range families {
			if family.GetName() == "prompp_head_append_stage_duration_nanoseconds_total" {
				for _, metric := range family.GetMetric() {
					stageNanoseconds += metric.GetCounter().GetValue()
				}
			}
		}

		require.Equal(t, float64(6000000000), stageNanoseconds)
	})
}

func (s *AdapterAppendConcurrencySuite) TestQueuedAppendIsAttributedToPublishedHead() {
	s.inBubble(func(t *testing.T, f *AdapterAppendSuite) {
		_, err := f.adapter.AppendTimeSeries(f.ctx, f.batch(1), f.state, false)
		require.NoError(t, err)
		release := f.holdAdmission(t)
		defer release()
		old := f.proxy.Get()
		next, publish := prepareTestRotation(
			t,
			f.builder,
			f.proxy,
			old.Generation()+1,
			3,
		)
		done := make(chan error, 1)
		go func() {
			_, err := f.adapter.AppendTimeSeries(f.ctx, f.batch(3), f.state, false)
			done <- err
		}()
		synctest.Wait()
		replaced := make(chan error, 1)
		go func() { replaced <- publish(f.ctx) }()
		synctest.Wait()
		snapshot := f.adapter.appendObservations.Snapshot()
		require.Equal(t, uint64(1), snapshot.Load().Waiting)
		snapshot = f.adapter.appendObservations.Snapshot()
		require.Equal(t, old.ID(), snapshot.Load().HeadID)

		release()
		synctest.Wait()

		require.NoError(t, <-replaced)
		require.NoError(t, <-done)
		snapshot = f.adapter.appendObservations.Snapshot()
		require.Equal(t, next.ID(), snapshot.Load().HeadID)
		snapshot = f.adapter.appendObservations.Snapshot()
		require.Equal(t, uint64(1), snapshot.Load().Generation)
		snapshot = f.adapter.appendObservations.Snapshot()
		require.Equal(t, uint64(2), snapshot.Load().HeadEpoch)
		snapshot = f.adapter.appendObservations.Snapshot()
		require.Equal(t, appendobservations.LoadCount{Calls: 2, Samples: 4},
			snapshot.Load().Offered,
		)
		snapshot = f.adapter.appendObservations.Snapshot()
		require.Equal(t, appendobservations.LoadCount{Calls: 2, Samples: 4},
			snapshot.Load().Completed,
		)
		snapshot = f.adapter.appendObservations.Snapshot()
		require.Zero(t, snapshot.Load().Waiting)
		snapshot = f.adapter.appendObservations.Snapshot()
		require.Zero(t, snapshot.Load().Inflight)
	})
}

func (s *AdapterAppendConcurrencySuite) inBubble(fn func(*testing.T, *AdapterAppendSuite)) {
	synctest.Test(s.T(), func(t *testing.T) {
		fixture := new(AdapterAppendSuite)
		fixture.SetT(t)
		fixture.SetupTest()
		fn(t, fixture)
	})
}

func (s *AdapterAppendSuite) holdAdmission(t *testing.T) func() {
	capacity := s.proxy.Get().Concurrency() * container.DefaultBackPressure
	release := make(chan struct{})
	done := make(chan error, capacity)

	for range capacity {
		go func() {
			done <- s.proxy.With(s.ctx, func(*pp_storage.Head) error {
				<-release

				return nil
			})
		}()
	}

	synctest.Wait()

	return sync.OnceFunc(func() {
		close(release)

		for range capacity {
			require.NoError(t, <-done)
		}
	})
}

// blockingAppendBatch pauses input cleanup after admission to observe a real inflight append.
type blockingAppendBatch struct {
	appendBatch
	entered chan struct{}
	release chan struct{}
}

// Destroy implementation [model.TimeSeriesBatch].
func (b *blockingAppendBatch) Destroy() {
	close(b.entered)
	<-b.release
	b.appendBatch.Destroy()
}
