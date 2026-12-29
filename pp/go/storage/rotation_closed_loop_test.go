package storage

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp-pkg/storage/autosharding"
	appendobs "github.com/prometheus/prometheus/pp-pkg/storage/observations/appender"
	queryobs "github.com/prometheus/prometheus/pp-pkg/storage/observations/query"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/resource"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
	"github.com/prometheus/prometheus/pp/go/storage/appender"
	"github.com/prometheus/prometheus/pp/go/storage/block"
	"github.com/prometheus/prometheus/pp/go/storage/catalog"
	"github.com/prometheus/prometheus/pp/go/storage/head/keeper"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/promql"
	promstorage "github.com/prometheus/prometheus/storage"
)

const (
	// closedLoopKeeperSlots retains three predecessors and leaves room for another probe and its return.
	closedLoopKeeperSlots = 5
	// closedLoopPhaseWindows fixes each load step independently of controller output.
	closedLoopPhaseWindows = 8
	// closedLoopHighCalls is the offered load that two shards cannot serve at the target latency.
	closedLoopHighCalls = 6
	// closedLoopLowCalls leaves headroom to scale down.
	closedLoopLowCalls = 2
	// closedLoopServicePerShard defines synthetic append capacity per window, not measured throughput.
	closedLoopServicePerShard = 2
	// closedLoopMetric identifies the one stable series used by the append and query workload.
	closedLoopMetric = "e4_cycle"
	// closedLoopQueryDelay is synthetic, positive and invariant across shard counts.
	closedLoopQueryDelay = 4 * time.Millisecond
	// closedLoopQueryNoise allows identical latency buckets to overlap for this correctness test.
	closedLoopQueryNoise = 100
	// closedLoopHeadRetention matches the server retention after block persistence.
	closedLoopHeadRetention = 5 * time.Minute
)

func TestTimedRotationDoesNotBlockAppendDuringRegistration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newClosedLoopFixture(t, keeper.MinHeadConvertingQueueSize)
		old := f.manager.proxy.Get()
		started, release := f.journal.blockNextWrite()
		defer release()

		f.timer <- struct{}{}
		<-started
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		f.appendSample(ctx, 0)
		snapshot := f.appendStats.Snapshot()
		load := snapshot.Load()
		require.Equal(t, old.ID(), load.HeadID)
		require.Equal(t, uint64(1), load.AcceptedSamples)

		heads := make(chan []*Head, 1)
		go func() { heads <- f.manager.proxy.Heads() }()
		synctest.Wait()
		require.NotEmpty(t, heads, "keeper reads must not wait for the catalog")
		require.Empty(t, <-heads)

		f.stop()
		release()
		synctest.Wait()
		require.Equal(t, old.Generation()+1, f.source().Generation)
		require.Equal(t, old.NumberOfShards(), f.source().Shards)
		require.Equal(t, []*Head{old}, f.manager.proxy.Heads())
		require.True(t, old.IsReadOnly())
	})
}

func TestExperimentalTrialTracksLoadCycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Arrange: a deterministic load model exercises the real controller, WAL, and query paths.
		f := newClosedLoopFixture(t, closedLoopKeeperSlots)
		policy := closedLoopTestPolicy()
		policy.Evaluation.Core.MaxShards = rotationTestTarget + 1
		policy.MaxProbes = closedLoopKeeperSlots
		f.startController(&policy)
		steps := [...]struct {
			calls  int
			shards uint16
		}{
			{closedLoopHighCalls, rotationTestTarget},
			{closedLoopLowCalls, rotationTestSeed},
			{closedLoopHighCalls, rotationTestTarget},
		}

		// Act: only the offered write rate changes; queries continue across every transition.
		var actual [len(steps)]uint16
		for i, step := range steps {
			for range closedLoopPhaseWindows {
				f.runWindow(step.calls)
				require.NoError(t, f.report.Err)
				require.NotEqual(t, autosharding.TrialReturning, f.report.Phase)
				require.NotEqual(t, autosharding.TrialDegraded, f.report.Phase)
			}
			actual[i] = f.source().Shards
		}

		// Assert: each step accepted one transition; no compensation, repeated probe, or sample loss.
		want := [len(steps)]uint16{steps[0].shards, steps[1].shards, steps[2].shards}
		require.Equal(t, want, actual)
		require.Equal(t, want[:], f.accepted)
		require.Equal(t, len(steps), f.submissions)
		require.Equal(t, uint64(len(steps)), f.report.Reshard.Publications)
		require.Len(t, f.manager.proxy.Heads(), len(steps))
		require.Zero(t, f.manager.ShardingState().PinnedShards)
		f.runQuery(closedLoopMetric+"[1m]", func(result *promql.Result) {
			matrix, err := result.Matrix()
			require.NoError(t, err)
			require.Len(t, matrix, 1)
			require.Equal(t, f.offered, matrix[0].Floats)
		})
		t.Logf("accepted S=%v, publications=%d, samples=%d", f.accepted, f.report.Reshard.Publications, len(f.offered))
	})
}

func TestAppendDrivenTrialTracksLoadCycleWithTwoSlots(t *testing.T) {
	for _, workload := range []struct {
		name    string
		queries int
	}{
		{name: "without_queries"},
		{name: "sparse_queries", queries: 1},
	} {
		t.Run(workload.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newClosedLoopFixture(t, keeper.MinHeadConvertingQueueSize)
				policy := closedLoopTestPolicy()
				policy.Evaluation.Core.AllowSparseQueries = true
				policy.Evaluation.Core.MinQueryCalls = closedLoopPhaseWindows
				policy.Evaluation.MaxHeadAgeDifference = 3 * closedLoopHeadRetention
				steps := [...]struct {
					calls  int
					shards uint16
				}{
					{closedLoopHighCalls, rotationTestTarget},
					{closedLoopLowCalls, rotationTestSeed},
					{closedLoopHighCalls, rotationTestTarget},
				}
				policy.MaxProbes = uint32(len(steps)) + 1
				f.startController(&policy)
				persist := f.retentionPass()

				for i, step := range steps {
					if i != 0 {
						persist()
						f.clock.Advance(closedLoopHeadRetention + time.Millisecond)
						synctest.Wait()
						persist()
						require.Empty(t, f.manager.proxy.Heads())
					}
					if step.shards == rotationTestSeed {
						for range closedLoopPhaseWindows {
							f.runWindowWithQueries(0, workload.queries)
						}
						require.EqualValues(t, i, f.report.Reshard.Publications)
						require.EqualValues(t, rotationTestTarget, f.source().Shards)
					}
					for range closedLoopPhaseWindows {
						f.runWindowWithQueries(step.calls, workload.queries)
						require.NoError(t, f.report.Err)
						require.NotEqual(t, autosharding.TrialReturning, f.report.Phase)
						require.NotEqual(t, autosharding.TrialDegraded, f.report.Phase)
					}
					require.Equal(t, step.shards, f.source().Shards, "step %d: %s", i, f.report.Reason)
					require.EqualValues(t, i+1, f.report.Reshard.Publications)
				}
				require.Equal(t, []uint16{rotationTestTarget, rotationTestSeed, rotationTestTarget}, f.accepted)
				require.Equal(t, len(steps), f.submissions)
			})
		})
	}
}

func TestExperimentalTrialRequalifiesAfterKeeperRetirement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Arrange: a same-shard timer rotation leaves one persisted predecessor in the two-slot keeper.
		f := newClosedLoopFixture(t, keeper.MinHeadConvertingQueueSize)
		retired := f.manager.proxy.Get()
		f.appendSample(t.Context(), 0)
		f.timer <- struct{}{}
		synctest.Wait()
		require.Len(t, f.prepared, 1)
		<-f.prepared
		source := f.manager.proxy.Get()
		require.NotSame(t, retired, source)
		require.Equal(t, retired.NumberOfShards(), source.NumberOfShards())
		persist := f.retentionPass()
		persist()
		record, err := f.catalog.Get(retired.ID())
		require.NoError(t, err)
		require.Equal(t, catalog.StatusPersisted, record.Status())
		expiry := time.UnixMilli(record.UpdatedAt()).Add(closedLoopHeadRetention)

		policy := closedLoopTestPolicy()
		f.startController(&policy)
		for range closedLoopPhaseWindows {
			f.runWindow(closedLoopHighCalls)
			if f.report.Err != nil {
				break
			}
		}
		require.ErrorIs(t, f.report.Err, keeper.ErrorNoSlots, "last decision: %s", f.report.Reason)
		require.Equal(t, autosharding.TrialObserve, f.report.Phase)
		require.Zero(t, f.report.Reshard.Publications)
		require.Empty(t, f.prepared)
		require.Same(t, source, f.manager.proxy.Get())
		require.True(t, f.manager.proxy.HasSlot(), "one available slot is insufficient")

		// Act: pressure disappears before the normal cleanup pass frees the retained head.
		for range closedLoopPhaseWindows {
			f.runWindow(closedLoopLowCalls)
		}
		f.clock.Advance(expiry.Sub(f.clock.Now()) - time.Millisecond)
		synctest.Wait()
		persist()
		require.Equal(t, []*Head{retired}, f.manager.proxy.Heads())
		f.clock.Advance(time.Millisecond)
		synctest.Wait()
		persist()
		require.Empty(t, f.manager.proxy.Heads())
		for range closedLoopPhaseWindows {
			f.runWindow(closedLoopLowCalls)
		}

		// Assert: cleanup alone cannot publish; fresh pressure still has the single probe available.
		require.Same(t, source, f.manager.proxy.Get())
		require.Zero(t, f.report.Reshard.Publications)
		require.Empty(t, f.prepared)
		for range closedLoopPhaseWindows {
			f.runWindow(closedLoopHighCalls)
			if f.report.Reshard.Publications != 0 {
				break
			}
		}
		require.NoError(t, f.report.Err)
		require.Equal(t, autosharding.TrialWarmup, f.report.Phase)
		require.Equal(t, uint64(1), f.report.Reshard.Publications)
		require.Equal(t, uint16(rotationTestTarget), f.source().Shards)
		require.Equal(t, source.Generation()+1, f.source().Generation)
		require.Equal(t, []*Head{source}, f.manager.proxy.Heads())
		require.False(t, f.manager.proxy.HasSlot(), "the remaining slot belongs to the reserved return")
	})
}

// closedLoopFixture owns native writes, query observations and the controller for one simulated trace.
type closedLoopFixture struct {
	*rotationFixture
	appendStats *appendobs.Observations
	queryStats  *queryobs.Observations
	state       *cppbridge.StateV2
	engine      *promql.Engine
	labels      model.LabelSet
	offered     []promql.FPoint
	accepted    []uint16
	report      autosharding.TrialReport
	submissions int
}

// newClosedLoopFixture wires one real rotation owner to native WAL appends and PromQL queries.
func newClosedLoopFixture(t *testing.T, keeperCapacity int) *closedLoopFixture {
	t.Helper()
	rotations := newRotationFixtureWithKeeper(t, t.TempDir(), keeperCapacity)
	rotations.start()
	appendStats := appendobs.NewObservations(rotations.clock)
	queryStats := queryobs.NewObservations(appendStats)
	relabeler, err := cppbridge.NewStatelessRelabeler(nil)
	require.NoError(t, err)
	state := cppbridge.NewStateV2WithoutLock()
	state.SetStatelessRelabeler(relabeler)
	state.SetRelabelerOptions(&cppbridge.RelabelerOptions{HonorTimestamps: true})
	engine := promql.NewEngine(promql.EngineOpts{
		MaxSamples: 1024, Timeout: time.Second, LookbackDelta: time.Minute, QueryObserver: queryStats,
	})
	t.Cleanup(func() { require.NoError(t, engine.Close()) })
	f := &closedLoopFixture{
		rotationFixture: rotations, appendStats: appendStats, queryStats: queryStats,
		state: state, engine: engine, labels: model.LabelSetFromPairs("__name__", closedLoopMetric),
	}

	return f
}

// retentionPass runs the normal persistence and retirement logic at an explicit fake-clock boundary.
func (f *closedLoopFixture) retentionPass() func() {
	writer := block.NewWriter[*shard.Shard](
		f.dir,
		block.DefaultChunkSegmentSize,
		block.DefaultBlockDuration,
		block.DefaultBlockDuration,
		block.DefaultBlockDuration,
		f.clock,
		f.registry,
	)
	service := services.NewPersistenerService(
		f.manager.proxy,
		NewLoader(f.dir, f.manager.builder.maxSegmentSize, f.registry, 0),
		f.catalog,
		writer,
		NewTriggerNotifier(),
		f.clock,
		nil,
		block.DefaultBlockDuration,
		closedLoopHeadRetention,
		f.registry,
	)

	return service.ProcessHeads
}

// appendSample commits one ordinary sample to the active WAL under the real append gate.
func (f *closedLoopFixture) appendSample(ctx context.Context, wait time.Duration) {
	point := promql.FPoint{T: int64(len(f.offered)) + 1, F: float64(len(f.offered))}
	batch := []model.TimeSeries{{LabelSet: f.labels, Timestamp: uint64(point.T), Value: point.F}}
	hashdex, err := (cppbridge.HashdexFactory{}).GoModel(batch, cppbridge.DefaultWALHashdexLimits())
	require.NoError(f.t, err)
	observation := f.appendStats.Begin()
	observation.SetInput(1, 1)
	observation.Wait()
	f.clock.Advance(wait)
	err = f.manager.proxy.With(ctx, func(h *Head) error {
		observation.Admit(h.ID(), h.Generation())
		stats, errAppend := appender.New(h, services.CFViaRangeByMask, appender.Stats{}).Append(
			ctx, &appender.IncomingData{Hashdex: hashdex}, f.state, true,
		)
		observation.Finish(uint64(stats.SamplesAdded), uint64(stats.SeriesAccepted), uint64(stats.SeriesAdded), errAppend)

		return errAppend
	})
	require.NoError(f.t, err)
	f.offered = append(f.offered, point)
}

// appendWait models saturation as a function of offered calls and current capacity, never of the step number.
func (f *closedLoopFixture) appendWait(calls int) time.Duration {
	switch {
	case calls > int(f.source().Shards)*closedLoopServicePerShard:
		return 60 * time.Millisecond
	case calls > closedLoopLowCalls:
		return 12 * time.Millisecond
	default:
		return 2 * time.Millisecond
	}
}

// readHead observes the cardinality of the currently admitted native head.
func (f *closedLoopFixture) readHead(ctx context.Context) (result resource.Head, err error) {
	err = f.manager.proxy.With(ctx, func(h *Head) error {
		createdAt, errWith := f.manager.builder.CreatedAt(h.ID())
		if errWith != nil {
			return errWith
		}

		status, errWith := querier.QueryHeadStatus(ctx, h, 0)
		if errWith != nil {
			return errWith
		}

		result = resource.Head{
			ID: h.ID(), Generation: h.Generation(), Shards: h.NumberOfShards(), CreatedAt: createdAt,
			Series: status.NumSeries(), RetainedHeads: len(f.manager.proxy.Heads()), Append: f.appendStats.Snapshot(),
		}

		return nil
	})

	return result, err
}

// recordReport records accepted trials separately from submitted probes and actual publications.
func (f *closedLoopFixture) recordReport(report *autosharding.TrialReport) {
	f.report = *report
	if report.Phase == autosharding.TrialPending {
		f.submissions++
	}
	if report.Evaluation.Outcome == autosharding.EvaluationAccepted {
		f.accepted = append(f.accepted, report.Actual.Shards)
	}
}

// runQuery executes an ordinary PromQL selector over the active and all retained heads.
func (f *closedLoopFixture) runQuery(expr string, check func(*promql.Result)) {
	f.t.Helper()
	queryable := promstorage.QueryableFunc(func(mint, maxt int64) (promstorage.Querier, error) {
		f.clock.Advance(closedLoopQueryDelay)
		retained := f.manager.proxy.Heads()
		headQuerier := func(h *Head) promstorage.Querier {
			return querier.NewQuerier(h, querier.NewNoOpShardedDeduplicator, mint, maxt, 1, 0, nil)
		}
		qs := make([]promstorage.Querier, 0, len(retained)+1)
		qs = append(qs, headQuerier(f.manager.proxy.Get()))
		for _, h := range retained {
			qs = append(qs, headQuerier(h))
		}

		return querier.NewMultiQuerier(qs), nil
	})
	at := time.UnixMilli(f.offered[len(f.offered)-1].T)
	query, err := f.engine.NewInstantQuery(f.t.Context(), queryable, nil, expr, at)
	require.NoError(f.t, err)
	defer query.Close()

	result := query.Exec(f.t.Context())
	require.NoError(f.t, result.Err)
	check(result)
}

// runWindow offers a fixed amount of work and executes a query before the controller's next sampling tick.
func (f *closedLoopFixture) runWindow(calls int) {
	f.runWindowWithQueries(calls, 1)
}

// runWindowWithQueries holds the sampling cadence fixed when query exposure changes.
func (f *closedLoopFixture) runWindowWithQueries(calls, queries int) {
	f.t.Helper()
	started := f.clock.Now()
	wait := f.appendWait(calls)
	for range calls {
		f.appendSample(f.t.Context(), wait)
	}

	for range queries {
		f.runQuery(closedLoopMetric, func(result *promql.Result) {
			vector, err := result.Vector()
			require.NoError(f.t, err)
			require.Len(f.t, vector, 1)
			require.Equal(f.t, f.offered[len(f.offered)-1].F, vector[0].F)
		})
	}
	f.clock.Advance(time.Second - f.clock.Since(started))
	synctest.Wait()
}

// startController uses explicit test-only parameters without enabling the production feature.
func (f *closedLoopFixture) startController(policy *autosharding.TrialPolicy) {
	observations := resource.NewObservations(f.clock, f.appendStats, f.readHead, f.readProcess)
	requests, next := f.manager.ExperimentalRotation()
	source := autosharding.TrialSource{
		Clock: f.clock, Now: f.appendStats.Now, NextTimer: next, Rotations: requests,
		Report: f.recordReport,
		Budget: func(_, _ uint16) (services.RotationBudget, error) {
			budget := rotationTestBudget()
			budget.MaxBacklog = closedLoopKeeperSlots

			return *budget, nil
		},
		Read: func(ctx context.Context) autosharding.TrialSample {
			point := observations.Snapshot(ctx)
			queryStartedAt := f.appendStats.Now()
			queries := f.queryStats.Snapshot()
			now := f.appendStats.Now()
			var warmed uint64
			if point.Err() == nil && point.Head().Series > 0 {
				warmed = 1
			}

			return autosharding.TrialSample{
				Input: autosharding.Input{
					Observation: autosharding.Observation{
						Resource: point, Queries: queries, Epoch: requests.PolicyEpoch(), Profile: 1,
						QueryStartedAt: queryStartedAt, QueryFinishedAt: now,
					},
					Now: now,
				},
				Coverage: autosharding.TargetCoverage{Active: 1, Warmed: warmed},
			}
		},
	}
	ctx, cancel := context.WithCancel(f.t.Context())
	done := make(chan error, 1)
	go func() { done <- autosharding.RunTrialController(ctx, policy, &source) }()
	f.t.Cleanup(func() {
		cancel()
		require.ErrorIs(f.t, <-done, context.Canceled)
	})
	synctest.Wait()
}

// closedLoopTestPolicy qualifies fresh append and query windows for this controlled load model.
func closedLoopTestPolicy() autosharding.TrialPolicy {
	policy := nativeTrialTestPolicy()
	policy.Evaluation.MaxQueryRegressionPct = closedLoopQueryNoise
	core := &policy.Evaluation.Core
	core.AllowQueryIdle = false
	core.UpWindows = core.DownWindows
	core.DownAppendP95, core.DownWaitP95 = 8*time.Millisecond, 8*time.Millisecond
	core.MaxRetainedHeads = closedLoopKeeperSlots

	return policy
}

// readProcess supplies fixed process capacity for the clock simulation, not performance evidence.
func (f *closedLoopFixture) readProcess(context.Context) (resource.Process, error) {
	return resource.Process{
		RSSBytes: f.capacity.RSSBytes, OpenFDs: f.capacity.OpenFDs, MaxFDs: f.capacity.MaxFDs,
		MemoryAvailableBytes: f.capacity.MemoryAvailableBytes,
		Budget:               resource.CPUBudget{GOMAXPROCS: 2, AllowedCPUs: "0-1", EffectiveCPUs: 2},
	}, nil
}
