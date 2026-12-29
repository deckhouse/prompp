package storage

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp-pkg/storage/autosharding"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/appender"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/query"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/resource"
	"github.com/prometheus/prometheus/pp/go/storage/catalog"
	"github.com/prometheus/prometheus/pp/go/storage/head/keeper"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/util/stats"
)

const (
	// nativeTrialPressure crosses the append target on the original head.
	nativeTrialPressure = 60 * time.Millisecond
	// nativeTrialQueryBudget is the absolute query ceiling in the test policy.
	nativeTrialQueryBudget = 128 * time.Millisecond
	// nativeTrialWindow is the fixed interval between controller observations.
	nativeTrialWindow = time.Second
	// nativeLateReturnInterval leaves time for the idle trial to expire before another change is due.
	nativeLateReturnInterval = 14 * time.Second
	// nativeTrialQueryBreach is above the upper bound of the test query budget.
	nativeTrialQueryBreach = 300 * time.Millisecond
)

// nativeTrialFixture feeds measured boundaries to the real controller and native rotation owner.
type nativeTrialFixture struct {
	*rotationFixture
	append       *appender.Observations
	query        *query.Observations
	report       autosharding.TrialReport
	returnReason autosharding.Reason
}

func TestExperimentalTrialCompensatesThroughNativeRotator(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Arrange
		f := newNativeTrialFixture(t)
		original := f.manager.proxy.Get()
		probe := f.publishProbe()

		// Act: proven harmful append latency triggers the reserved return.
		f.window(300 * time.Millisecond)
		f.window(300 * time.Millisecond)

		// Assert: the original and probe heads remain queryable; return published a fresh generation.
		f.requireReturn(original, probe)
	})
}

func TestExperimentalTrialCompensatesWhenQueriesResume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Arrange: fixed2 exceeds the append target; the explicit idle policy permits one probe.
		f := newNativeTrialFixture(t)
		original := f.manager.proxy.Get()
		probe := f.publishProbe()
		f.window(time.Millisecond)
		f.window(time.Millisecond)
		require.Equal(t, autosharding.TrialWarmup, f.report.Phase)

		// Act: fixed3 serves append within budget, but the returning range query exceeds its absolute budget.
		f.recordQuery(300 * time.Millisecond)
		f.window(time.Millisecond)

		// Assert: use the reserved return, then hold even if fixed2 remains under append pressure.
		require.Equal(t, autosharding.Reason("query_budget"), f.returnReason)
		f.requireReturn(original, probe)
		for range 6 {
			f.recordQuery(8 * time.Millisecond)
			f.window(nativeTrialPressure)
		}
		require.Equal(t, autosharding.TrialObserve, f.report.Phase)
		require.Equal(t, autosharding.Reason("trial_exploration_budget"), f.report.Reason)
		require.Equal(t, uint64(2), f.report.Reshard.Publications)
		require.Len(t, f.prepared, 2, "must not start another build")
	})
}

func TestExperimentalTrialDoesNotReturnWithoutWALSpace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Arrange: the reservation is live, but usable WAL space disappears after publication.
		f := newNativeTrialFixture(t)
		probe := f.publishProbe()
		f.window(time.Millisecond)
		f.capacity.WALAvailableBytes = 0

		// Act
		f.recordQuery(300 * time.Millisecond)
		f.window(time.Millisecond)

		// Assert: do not start a second build or retry an unsafe return.
		require.Equal(t, autosharding.TrialDegraded, f.report.Phase)
		require.ErrorIs(t, f.report.Err, services.ErrRotationBudget)
		require.Same(t, probe, f.manager.proxy.Get())
		require.Equal(t, f.source(), f.report.Actual)
		require.Equal(t, uint64(1), f.report.Reshard.Publications)
		require.Len(t, f.prepared, 1)
		require.True(t, f.manager.proxy.HasSlot(), "release the unused keeper slot")
	})
}

func TestExperimentalTrialReturnsLateUsingLastKeeperSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Arrange: an idle probe uses one slot and expires before the interval ends.
		f := newNativeTrialFixtureWithPolicy(t, nativeLateReturnPolicy())
		original := f.manager.proxy.Get()
		probe := f.expireIdleProbe()
		f.capacity.WALAvailableBytes = rotationTestBudget().Probe.WALBytes

		// Act: keep the breach observable before and after the minimum interval.
		f.recordQuery(nativeTrialQueryBreach)
		f.window(time.Millisecond)
		require.Equal(t, autosharding.Reason("minimum_interval"), f.report.Reason)
		require.Positive(t, f.report.Reshard.Remaining)
		require.Same(t, probe, f.manager.proxy.Get())
		require.True(t, f.manager.proxy.HasSlot())

		f.advanceToLateReturn()

		// Assert
		require.Equal(t, autosharding.Reason("query_budget"), f.returnReason)
		f.requireReturn(original, probe)
		require.Equal(t, nativeLateReturnInterval, f.report.Reshard.Remaining)
		require.False(t, f.manager.proxy.HasSlot(), "the return consumed the last free slot")
	})
}

func TestAppendDrivenTrialCompensatesOnceAfterQueriesResume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		policy := nativeLateReturnPolicy()
		policy.Evaluation.Core.AllowQueryIdle, policy.Evaluation.Core.AllowSparseQueries = false, true
		f := newNativeTrialFixtureWithPolicy(t, policy)
		original := f.manager.proxy.Get()
		probe := f.expireIdleProbe()

		f.advanceToLateReturn()

		require.Equal(t, autosharding.Reason("query_budget"), f.returnReason)
		f.requireReturn(original, probe)
		actual := f.manager.proxy.Get()
		f.recordQuery(nativeTrialQueryBreach)
		f.window(time.Millisecond)
		require.Same(t, actual, f.manager.proxy.Get())
		require.EqualValues(t, 2, f.report.Reshard.Publications)
	})
}

func TestExperimentalTrialDoesNotReturnOnPreIntervalQueryBreach(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Arrange: the single breach precedes the minimum interval.
		f := newNativeTrialFixtureWithPolicy(t, nativeLateReturnPolicy())
		probe := f.expireIdleProbe()
		f.recordQuery(nativeTrialQueryBreach)
		f.window(time.Millisecond)
		require.Equal(t, autosharding.Reason("minimum_interval"), f.report.Reason)

		// Act: append continues, but there is no new evidence of harmful queries.
		for range nativeLateReturnInterval / nativeTrialWindow {
			f.window(time.Millisecond)
		}

		// Assert
		require.Zero(t, f.report.Reshard.Remaining)
		require.Same(t, probe, f.manager.proxy.Get())
		require.Equal(t, uint64(1), f.report.Reshard.Publications)
		require.Len(t, f.prepared, 1)
	})
}

func TestExperimentalTrialRefusesUnsafeLateReturn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fault func(*nativeTrialFixture) func()
		err   error
	}{
		{
			name: "WAL space",
			fault: func(f *nativeTrialFixture) func() {
				before := f.capacity.WALAvailableBytes
				f.capacity.WALAvailableBytes = 0

				return func() { f.capacity.WALAvailableBytes = before }
			},
			err: services.ErrRotationBudget,
		},
		{
			name:  "keeper full",
			fault: (*nativeTrialFixture).fillLastKeeperSlot,
			err:   keeper.ErrorNoSlots,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Arrange
				f := newNativeTrialFixtureWithPolicy(t, nativeLateReturnPolicy())
				probe := f.expireIdleProbe()
				restore := tc.fault(f)
				retained := f.manager.proxy.Heads()

				// Act
				f.advanceToLateReturn()
				require.ErrorIs(t, f.report.Err, tc.err)
				require.ElementsMatch(t, retained, f.manager.proxy.Heads(), "the return must not evict")
				restore()
				require.True(t, f.manager.proxy.HasSlot())
				f.recordQuery(nativeTrialQueryBreach)
				f.window(time.Millisecond)

				// Assert
				require.Equal(t, autosharding.TrialDegraded, f.report.Phase)
				require.Same(t, probe, f.manager.proxy.Get())
				require.Equal(t, uint64(1), f.report.Reshard.Publications)
				require.Len(t, f.prepared, 1, "the rejected return must not start a build")
			})
		})
	}
}

func TestExperimentalTrialHoldsLateReturnWithStaleBaseline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Arrange: the baseline expires before the trial releases its reservation.
		policy := nativeLateReturnPolicy()
		policy.Evaluation.MaxBaselineAge = 4 * time.Second
		f := newNativeTrialFixtureWithPolicy(t, policy)
		probe := f.expireIdleProbe()

		// Act
		f.advanceToLateReturn()

		// Assert: harmful queries do not make stale write evidence safe.
		require.Equal(t, autosharding.TrialObserve, f.report.Phase)
		require.Equal(t, autosharding.Reason("trial_baseline_stale"), f.report.Reason)
		require.Equal(t, uint64(1), f.report.Reshard.Publications)
		require.Same(t, probe, f.manager.proxy.Get())
		require.Len(t, f.prepared, 1)
		require.True(t, f.manager.proxy.HasSlot())
	})
}

// nativeLateReturnPolicy keeps the baseline usable past the trial but delays unreserved changes.
func nativeLateReturnPolicy() *autosharding.TrialPolicy {
	policy := nativeTrialTestPolicy()
	policy.Evaluation.Core.MinReshardInterval = nativeLateReturnInterval
	policy.Evaluation.MaxRetainedHeadsDifference = keeper.MinHeadConvertingQueueSize

	return &policy
}

// advanceToLateReturn supplies fresh append and query evidence on both sides of the interval boundary.
func (f *nativeTrialFixture) advanceToLateReturn() {
	f.t.Helper()
	for range int(nativeLateReturnInterval / nativeTrialWindow) {
		if f.report.Reshard.Publications > 1 || f.report.Phase == autosharding.TrialDegraded {
			return
		}
		f.recordQuery(nativeTrialQueryBreach)
		f.window(time.Millisecond)
	}
}

// expireIdleProbe waits for the trial to release its reserved return slot.
func (f *nativeTrialFixture) expireIdleProbe() *Head {
	f.t.Helper()
	probe := f.publishProbe()
	for range 10 {
		if f.report.Phase == autosharding.TrialObserve {
			break
		}
		f.window(time.Millisecond)
	}
	require.Equal(f.t, autosharding.Reason("trial_deadline"), f.report.Reason)
	require.True(f.t, f.manager.proxy.HasSlot())
	f.window(time.Millisecond)

	return probe
}

// fillLastKeeperSlot adds a persisted head and returns a function that frees its slot.
func (f *nativeTrialFixture) fillLastKeeperSlot() func() {
	f.t.Helper()
	h, err := f.manager.builder.Build(0, rotationTestSeed)
	require.NoError(f.t, err)
	_, err = f.catalog.SetStatus(h.ID(), catalog.StatusPersisted)
	require.NoError(f.t, err)
	require.NoError(f.t, f.manager.proxy.Add(h, 0))

	return func() { f.manager.proxy.Remove([]*Head{h}) }
}

// newNativeTrialFixture runs one controller with stable resource samples and no initial queries.
func newNativeTrialFixture(t *testing.T) *nativeTrialFixture {
	policy := nativeTrialTestPolicy()

	return newNativeTrialFixtureWithPolicy(t, &policy)
}

// newNativeTrialFixtureWithPolicy advances past the startup interval before starting the owner and controller.
func newNativeTrialFixtureWithPolicy(t *testing.T, policy *autosharding.TrialPolicy) *nativeTrialFixture {
	t.Helper()
	f := &nativeTrialFixture{rotationFixture: newRotationFixtureInDir(t, t.TempDir())}
	f.clock.Advance(policy.Evaluation.Core.MinReshardInterval)
	f.start()
	f.append = appender.NewObservations(f.clock)
	f.query = query.NewObservations(f.append)
	observations := resource.NewObservations(f.clock, f.append, f.readHead, f.readProcess)
	requests, next := f.manager.ExperimentalRotation()
	source := &autosharding.TrialSource{
		Clock: f.clock, Now: f.append.Now, NextTimer: next, Rotations: requests,
		Budget: func(from, _ uint16) (services.RotationBudget, error) {
			budget := rotationTestBudget()
			if from == rotationTestTarget {
				// Only the forward estimate for this direction fits the late-return test.
				budget.Return.WALBytes += budget.Probe.WALBytes
			}

			return *budget, nil
		},
		Report: f.recordReport,
		Read: func(ctx context.Context) autosharding.TrialSample {
			point := observations.Snapshot(ctx)
			started := f.append.Now()
			queries := f.query.Snapshot()
			now := f.append.Now()

			return autosharding.TrialSample{Input: autosharding.Input{
				Observation: autosharding.Observation{
					Resource: point, Epoch: requests.PolicyEpoch(), Profile: 1, Queries: queries,
					QueryStartedAt: started, QueryFinishedAt: now,
				},
				Now: now,
			}}
		},
	}
	policy.Evaluation.Core.QueryP95 = nativeTrialQueryBudget
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- autosharding.RunTrialController(ctx, policy, source) }()
	t.Cleanup(func() {
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
	})
	synctest.Wait()

	return f
}

// recordReport preserves the guard reason before the return acknowledgement replaces it.
func (f *nativeTrialFixture) recordReport(report *autosharding.TrialReport) {
	f.report = *report
	if report.Phase == autosharding.TrialReturning {
		f.returnReason = report.Reason
	}
}

// readHead snapshots the active generation and all retired heads without changing the test workload.
func (f *nativeTrialFixture) readHead(context.Context) (resource.Head, error) {
	head := f.manager.proxy.Get()
	createdAt, err := f.manager.builder.CreatedAt(head.ID())

	return resource.Head{
		ID: head.ID(), Generation: head.Generation(), Shards: head.NumberOfShards(), CreatedAt: createdAt,
		Series: 1, RetainedHeads: len(f.manager.proxy.Heads()), Append: f.append.Snapshot(),
	}, err
}

// readProcess supplies the same stable CPU budget on both sides of a native rotation.
func (f *nativeTrialFixture) readProcess(context.Context) (resource.Process, error) {
	return resource.Process{
		RSSBytes: f.capacity.RSSBytes, OpenFDs: f.capacity.OpenFDs, MaxFDs: f.capacity.MaxFDs,
		MemoryAvailableBytes: f.capacity.MemoryAvailableBytes,
		Budget:               resource.CPUBudget{GOMAXPROCS: 2, AllowedCPUs: "0-1", EffectiveCPUs: 2},
	}, nil
}

// publishProbe establishes a qualified baseline and waits for the actual publication receipt.
func (f *nativeTrialFixture) publishProbe() *Head {
	f.t.Helper()
	f.window(nativeTrialPressure)
	f.window(nativeTrialPressure)
	probe := f.manager.proxy.Get()
	require.Equal(f.t, autosharding.TrialWarmup, f.report.Phase, "reason=%s err=%v", f.report.Reason, f.report.Err)
	require.Equal(f.t, uint16(rotationTestTarget), probe.NumberOfShards())

	return probe
}

// recordQuery supplies one completed range query with controlled Exec latency.
func (f *nativeTrialFixture) recordQuery(latency time.Duration) {
	start := f.clock.Now()
	call := f.query.BeginQuery(&parser.EvalStmt{Start: start, End: start.Add(time.Second), Interval: time.Second})
	f.clock.Advance(latency)
	f.query.EndQuery(call, &promql.Result{}, &stats.QuerySamples{})
}

// requireReturn checks the receipt and that a newer generation took over without evicting either head.
func (f *nativeTrialFixture) requireReturn(original, probe *Head) {
	f.t.Helper()
	actual := f.manager.proxy.Get()
	require.Equal(f.t, autosharding.TrialObserve, f.report.Phase, "reason=%s err=%v", f.report.Reason, f.report.Err)
	require.Equal(f.t, autosharding.EvaluationRejected, f.report.Evaluation.Outcome)
	require.Equal(f.t, f.source(), f.report.Actual)
	require.Equal(f.t, original.NumberOfShards(), actual.NumberOfShards())
	require.Equal(f.t, probe.Generation()+1, actual.Generation())
	require.Equal(f.t, uint64(2), f.report.Reshard.Publications)
	require.ElementsMatch(f.t, []*Head{original, probe}, f.manager.proxy.Heads())
}

// nativeTrialTestPolicy is deliberately short and applies only to synthetic fixture measurements.
func nativeTrialTestPolicy() autosharding.TrialPolicy {
	return autosharding.TrialPolicy{
		Evaluation: autosharding.EvaluationPolicy{
			Core: autosharding.Policy{
				MinShards: rotationTestSeed, MaxShards: rotationTestTarget, AllowQueryIdle: true,
				Window: resource.Requirements{
					MinDuration: time.Second, MaxDuration: 3 * time.Second,
					MaxStaleness: time.Second, MinCalls: 2, MinSamples: 2,
				},
				MinQueryCalls: 1, MaxQuerySkew: 100 * time.Millisecond, QueryP95: time.Second,
				AppendP95: 32 * time.Millisecond, AppendSafetyP95: 128 * time.Millisecond, DownAppendP95: time.Millisecond,
				WaitP95: 16 * time.Millisecond, DownWaitP95: time.Millisecond, PendingSamples: 16,
				UpWindows: 1, DownWindows: 2, MinReshardInterval: rotationTestMinInterval, Backoff: 4 * time.Second,
				MinAvailableBytes: 1, MaxRSSBytes: 1 << 30, MinFreeFDs: 1, MaxRetainedHeads: 2,
			},
			MinHeadAge: time.Second, MinHeadSeries: 1,
			MaxHeadAgeDifference: time.Minute, MaxBaselineAge: time.Minute, MaxRetainedHeadsDifference: 1,
		},
		Warmup:         autosharding.WarmupPolicy{MinAge: time.Second, MinSeries: 1, MinCoverage: 1, MinCompletedSamples: 2},
		SampleInterval: time.Second, PublishTimeout: time.Second, TrialTimeout: 8 * time.Second,
		ReturnTimeout: time.Second, Cooldown: time.Second, MaxProbes: 1,
	}
}

// window records append telemetry at the active generation and advances one sampling tick.
func (f *nativeTrialFixture) window(latency time.Duration) {
	started := f.clock.Now().Truncate(nativeTrialWindow)
	actual := f.source()
	for range 2 {
		call := f.append.Begin()
		call.SetInput(1, 1)
		call.Wait()
		f.clock.Advance(latency)
		call.Admit(actual.ID, actual.Generation)
		call.Finish(1, 1, 0, nil)
	}

	f.clock.Advance(nativeTrialWindow - f.clock.Since(started))
	synctest.Wait()
}
