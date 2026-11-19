package storage

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp-pkg/storage/autosharding"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/appender"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/resource"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
)

func TestExperimentalTrialCompensatesThroughNativeRotator(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Arrange: feed synthetic workload measurements to the real controller and native rotation owner.
		f := newRotationFixtureInDir(t, t.TempDir())
		check := require.New(t)
		f.start()
		original := f.manager.proxy.Get()
		appendStats := appender.NewObservations(f.clock)
		observations := resource.NewObservations(
			f.clock,
			appendStats,
			func(context.Context) (resource.Head, error) {
				head := f.manager.proxy.Get()
				createdAt, err := f.manager.builder.CreatedAt(head.ID())

				return resource.Head{
					ID: head.ID(), Generation: head.Generation(), Shards: head.NumberOfShards(), CreatedAt: createdAt,
					Series: 1, RetainedHeads: len(f.manager.proxy.Heads()), Append: appendStats.Snapshot(),
				}, err
			},
			func(context.Context) (resource.Process, error) {
				return resource.Process{
					RSSBytes: f.capacity.RSSBytes, OpenFDs: f.capacity.OpenFDs, MaxFDs: f.capacity.MaxFDs,
					MemoryAvailableBytes: f.capacity.MemoryAvailableBytes,
					Budget:               resource.CPUBudget{GOMAXPROCS: 2, AllowedCPUs: "0-1", EffectiveCPUs: 2},
				}, nil
			},
		)
		requests, next := f.manager.ExperimentalRotation()
		var report autosharding.TrialReport
		source := &autosharding.TrialSource{
			Clock: f.clock, Now: appendStats.Now, NextTimer: next, Rotations: requests,
			Budget: func(_, _ uint16) (services.RotationBudget, error) { return *rotationTestBudget(), nil },
			Report: func(current *autosharding.TrialReport) { report = *current },
			Read: func(ctx context.Context) autosharding.TrialSample {
				point := observations.Snapshot(ctx)
				now := appendStats.Now()

				return autosharding.TrialSample{Input: autosharding.Input{
					Observation: autosharding.Observation{
						Resource: point, Epoch: requests.PolicyEpoch(), Profile: 1,
						QueryStartedAt: now, QueryFinishedAt: now,
					},
					Now: now,
				}}
			},
		}
		policy := nativeTrialTestPolicy()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- autosharding.RunTrialController(ctx, &policy, source) }()
		t.Cleanup(func() {
			cancel()
			check.ErrorIs(<-done, context.Canceled)
		})
		synctest.Wait()

		// Act: sustained pressure publishes a probe; proven harmful latency returns through its reserved slot.
		recordNativeTrialWindow(f, appendStats, 60*time.Millisecond)
		recordNativeTrialWindow(f, appendStats, 60*time.Millisecond)
		probe := f.manager.proxy.Get()
		check.Equal(autosharding.TrialWarmup, report.Phase, "reason=%s err=%v", report.Reason, report.Err)
		check.Equal(uint16(rotationTestTarget), probe.NumberOfShards())
		recordNativeTrialWindow(f, appendStats, 300*time.Millisecond)
		recordNativeTrialWindow(f, appendStats, 300*time.Millisecond)

		// Assert: the original and probe heads remain queryable; return published a fresh generation.
		actual := f.manager.proxy.Get()
		check.Equal(autosharding.TrialObserve, report.Phase, "reason=%s err=%v", report.Reason, report.Err)
		check.Equal(autosharding.EvaluationRejected, report.Evaluation.Outcome)
		check.Equal(f.source(), report.Actual)
		check.Equal(original.NumberOfShards(), actual.NumberOfShards())
		check.Equal(probe.Generation()+1, actual.Generation())
		check.Equal(uint64(2), report.Reshard.Publications)
		check.ElementsMatch([]*Head{original, probe}, f.manager.proxy.Heads())
	})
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

// recordNativeTrialWindow supplies append telemetry at the real generation and advances one sampling tick.
func recordNativeTrialWindow(f *rotationFixture, stats *appender.Observations, latency time.Duration) {
	started := f.clock.Now()
	actual := f.source()
	for range 2 {
		call := stats.Begin()
		call.SetInput(1, 1)
		call.Wait()
		f.clock.Advance(latency)
		call.Admit(actual.ID, actual.Generation)
		call.Finish(1, 1, 0, nil)
	}

	f.clock.Advance(time.Second - f.clock.Since(started))
	synctest.Wait()
}
