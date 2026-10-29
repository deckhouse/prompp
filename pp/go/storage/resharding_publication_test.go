package storage_test

import (
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
	"github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/appender"
	"github.com/prometheus/prometheus/pp/go/storage/head/container"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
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
