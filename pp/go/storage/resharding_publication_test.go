package storage_test

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
	"github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/appender"
	"github.com/prometheus/prometheus/pp/go/storage/head/container"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
	"github.com/prometheus/prometheus/pp/go/storage/head/services/mock"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/pp/go/storage/storagetest"
)

func TestReshardingPublication(t *testing.T) {
	for _, transition := range []bool{false, true} {
		name := "ordinary_state"

		if transition {
			name = "transition_state"
		}

		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given
				s := &ReshardingSuite{}
				s.SetT(t)
				s.SetupTest()
				old := s.proxy.Get()
				state := s.newState()

				if transition {
					state = cppbridge.NewTransitionStateV2WithoutLock()
				}

				state.SetDefTimestamp(100)
				data := []model.TimeSeries{{
					LabelSet: model.LabelSetFromPairs("__name__", "e0_queued"), Timestamp: 100, Value: 1,
				}}
				s.appendData(old, state, data)
				state.SetDefTimestamp(200)
				data[0].Timestamp = 200
				data[0].Value = 2
				queuedData := storagetest.NewIncomingData(require.New(t).NoError, data)
				inflightState := s.newState()
				inflightState.SetDefTimestamp(100)
				inflightData := storagetest.NewIncomingData(require.New(t).NoError, []model.TimeSeries{{
					LabelSet: model.LabelSetFromPairs("__name__", "e0_inflight"), Timestamp: 100, Value: 7,
				}})
				release := make(chan struct{})
				t.Cleanup(func() {
					select {
					case <-release:
					default:
						close(release)
					}
				})
				finished := make(chan error, 1)
				go func() {
					finished <- s.proxy.With(s.ctx, func(h *storage.Head) error {
						_, err := appender.New(h, func(h *storage.Head, mask []bool) error {
							<-release

							return services.CFViaRangeByMask(h, mask)
						}, appender.Stats{}).Append(s.ctx, inflightData, inflightState, true)

						return err
					})
				}()
				capacity := old.Concurrency() * container.DefaultBackPressure
				held := make(chan error, capacity-1)

				for range capacity - 1 {
					go func() {
						held <- s.proxy.With(s.ctx, func(*storage.Head) error {
							<-release

							return nil
						})
					}()
				}

				synctest.Wait()
				queued := make(chan error, 1)
				observed := make(chan *storage.Head, 1)
				go func() {
					queued <- s.proxy.With(s.ctx, func(h *storage.Head) error {
						observed <- h
						_, err := appender.New(h, services.CFViaRangeByMask, appender.Stats{}).
							Append(s.ctx, queuedData, state, true)

						return err
					})
				}()
				synctest.Wait()
				require.Empty(t, observed)

				// When
				s.nextShards = 2
				s.trigger <- struct{}{}
				synctest.Wait()
				require.Empty(t, s.rotated)
				require.Same(t, old, s.proxy.Get())
				close(release)
				synctest.Wait()

				// Then
				require.NoError(t, <-finished)

				for range capacity - 1 {
					require.NoError(t, <-held)
				}

				require.NoError(t, <-queued)
				require.Len(t, s.rotated, 1)
				require.Same(t, s.proxy.Get(), <-observed)
				require.Equal(t, uint16(2), s.proxy.Get().NumberOfShards())
				require.True(t, old.IsReadOnly())
				expected := map[string][]reshardingSample{
					labels.FromStrings("__name__", "e0_inflight").String(): {
						{timestamp: 100, valueBits: 0x401c000000000000},
					},
					labels.FromStrings("__name__", "e0_queued").String(): {
						{timestamp: 100, valueBits: 0x3ff0000000000000},
						{timestamp: 200, valueBits: 0x4000000000000000},
					},
				}
				require.Equal(t, expected, s.query(old, s.proxy.Get()))
			})
		})
	}
}

func TestReshardingShardMetrics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Arrange
		s := &ReshardingSuite{}
		s.SetT(t)
		s.SetupTest()
		const (
			wideShards   = 5
			narrowShards = 3
		)
		wideIDs := []string{"0", "1", "2", "3", "4"}
		narrowIDs := []string{"0", "1", "2"}
		s.rotate(wideShards)
		old := s.proxy.Get()
		ticks := make(chan struct{})
		updater := services.NewMetricsUpdater(
			s.proxy,
			&mock.MediatorMock{CFunc: func() <-chan struct{} { return ticks }},
			querier.QueryHeadStatus,
			s.registry,
		)
		metricsCtx, cancel := context.WithCancel(s.ctx)
		done := make(chan struct{})
		var updateErr error
		go func() {
			defer close(done)
			updateErr = updater.Execute(metricsCtx)
		}()
		t.Cleanup(func() {
			cancel()
			<-done
			require.NoError(t, updateErr)
		})
		ticks <- struct{}{}
		synctest.Wait()
		requireReshardingShardGauges(t, s.registry, old.ID(), wideIDs)

		stoppedTicks := make(chan struct{})
		close(stoppedTicks)
		duplicate := services.NewMetricsUpdater(
			s.proxy,
			&mock.MediatorMock{CFunc: func() <-chan struct{} { return stoppedTicks }},
			querier.QueryHeadStatus,
			s.registry,
		)
		var registerErr prometheus.AlreadyRegisteredError
		require.ErrorAs(t, duplicate.Execute(metricsCtx), &registerErr)
		require.Same(t, updater, registerErr.ExistingCollector)

		// After publication, a scrape returns the last sample until the next tick.
		s.rotate(narrowShards)
		require.Contains(t, s.proxy.Heads(), old)
		requireReshardingShardGauges(t, s.registry, old.ID(), wideIDs)

		// The tick publishes the new topology even while rotation holds write admission.
		require.NoError(t, s.proxy.ReplaceWith(s.ctx, s.proxy.Get(), func(*storage.Head, func()) error {
			ticks <- struct{}{}
			synctest.Wait()
			requireReshardingShardGauges(t, s.registry, old.ID(), narrowIDs)

			return nil
		}))

		s.rotate(wideShards)
		requireReshardingShardGauges(t, s.registry, old.ID(), narrowIDs)
		ticks <- struct{}{}
		synctest.Wait()
		requireReshardingShardGauges(t, s.registry, old.ID(), wideIDs)

		cancel()
		<-done
		requireReshardingShardGauges(t, s.registry, old.ID(), nil)
	})
}

// requireReshardingShardGauges checks active topology and the original head's memory series.
func requireReshardingShardGauges(t *testing.T, registry *prometheus.Registry, oldID string, activeIDs []string) {
	t.Helper()
	const (
		queueMetric  = "prompp_head_queue_tasks_size"
		walMetric    = "prompp_head_current_wal_size"
		memoryMetric = "prompp_head_cgo_memory_bytes"
	)
	families, err := registry.Gather()
	require.NoError(t, err)
	grouped := make(map[string][]string)
	for _, family := range families {
		name := family.GetName()
		if name != queueMetric && name != walMetric && name != memoryMetric {
			continue
		}
		for _, metric := range family.GetMetric() {
			values := make(map[string]string, len(metric.GetLabel()))
			for _, label := range metric.GetLabel() {
				values[label.GetName()] = label.GetValue()
			}
			if name == memoryMetric && (values["head_id"] != oldID || values["allocator"] != "data_storage") {
				continue
			}
			grouped[name] = append(grouped[name], values["shard_id"])
		}
	}
	require.ElementsMatch(t, activeIDs, grouped[queueMetric])
	require.ElementsMatch(t, activeIDs, grouped[walMetric])
	require.ElementsMatch(t, []string{"0", "1", "2", "3", "4"}, grouped[memoryMetric])
}
