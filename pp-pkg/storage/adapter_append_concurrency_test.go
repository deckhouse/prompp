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

	pp_storage "github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/appender/observations"
	"github.com/prometheus/prometheus/pp/go/storage/head/container"
)

// blockingAppendBatch pauses input cleanup after admission to observe a real inflight append.
type blockingAppendBatch struct {
	appendBatch
	entered chan struct{}
	release chan struct{}
}

func (b *blockingAppendBatch) Destroy() {
	close(b.entered)
	<-b.release
	b.appendBatch.Destroy()
}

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
		require.Equal(t, uint64(1), f.adapter.AppendLoad().Waiting)
		require.Equal(t, uint64(3), f.adapter.AppendLoad().WaitingSamples)
		f.clock.Advance(4 * time.Second)

		cancel()
		synctest.Wait()

		require.ErrorIs(t, <-done, context.Canceled)
		require.Equal(t, 1, batch.destroyed)
		require.Equal(t, observations.LoadSnapshot{
			Offered: observations.LoadCount{Calls: 1, Samples: 3}, Canceled: observations.LoadCount{Calls: 1, Samples: 3},
			WaitingSeconds: 4,
		}, f.adapter.AppendLoad())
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
		load := f.adapter.AppendLoad()
		require.Equal(t, uint64(1), load.Inflight)
		require.Equal(t, uint64(3), load.InflightSamples)
		require.Zero(t, load.Waiting)
		f.clock.Advance(6 * time.Second)

		unblock()
		synctest.Wait()

		require.NoError(t, <-done)
		require.Equal(t, 1, batch.destroyed)
		require.Equal(t, observations.LoadSnapshot{
			Offered: observations.LoadCount{Calls: 1, Samples: 3}, Admitted: observations.LoadCount{Calls: 1, Samples: 3},
			Completed: observations.LoadCount{Calls: 1, Samples: 3}, AcceptedSamples: 3,
			InflightSeconds: 6, HeadID: f.proxy.Get().ID(), HeadEpoch: 1,
		}, f.adapter.AppendLoad())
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
		next, err := f.builder.Build(1, 3)
		require.NoError(t, err)
		require.NoError(t, f.proxy.AddWithReplace(old, 0))
		done := make(chan error, 1)
		go func() {
			_, err := f.adapter.AppendTimeSeries(f.ctx, f.batch(3), f.state, false)
			done <- err
		}()
		synctest.Wait()
		replaced := make(chan error, 1)
		go func() { replaced <- f.proxy.Replace(f.ctx, next) }()
		synctest.Wait()
		require.Equal(t, uint64(1), f.adapter.AppendLoad().Waiting)
		require.Equal(t, old.ID(), f.adapter.AppendLoad().HeadID)

		release()
		synctest.Wait()

		require.NoError(t, <-replaced)
		require.NoError(t, <-done)
		require.Equal(t, next.ID(), f.adapter.AppendLoad().HeadID)
		require.Equal(t, uint64(1), f.adapter.AppendLoad().Generation)
		require.Equal(t, uint64(2), f.adapter.AppendLoad().HeadEpoch)
		require.Equal(t, observations.LoadCount{Calls: 2, Samples: 4}, f.adapter.AppendLoad().Offered)
		require.Equal(t, observations.LoadCount{Calls: 2, Samples: 4}, f.adapter.AppendLoad().Completed)
		require.Zero(t, f.adapter.AppendLoad().Waiting)
		require.Zero(t, f.adapter.AppendLoad().Inflight)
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
