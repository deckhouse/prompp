package autosharding

import (
	"context"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/appender"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/query"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/resource"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/util/stats"
)

const (
	// coreTestHead identifies the initial actual head, independently of proposed candidates.
	coreTestHead = "core-head"
	// coreTestMiB converts the synthetic fixture's process counters to bytes.
	coreTestMiB = 1 << 20
	// coreTestConfirmingUp pins the public explanation for incomplete upscale evidence.
	coreTestConfirmingUp = "confirming_up"
	// coreTestConfirmingDown pins the public explanation for incomplete downscale evidence.
	coreTestConfirmingDown = "confirming_down"
	// coreTestClockChanged pins the explanation for invalid control-plane timestamps.
	coreTestClockChanged = "clock_changed"
	// coreTestInterval pins the public explanation for the actual-publication rate guard.
	coreTestInterval = "minimum_interval"
	// coreTestPressure pins the public explanation for a qualified upscale proposal.
	coreTestPressure = "append_pressure"
	// coreTestPolicyCase names policy-epoch scenarios shared by the controller test suites.
	coreTestPolicyCase = "policy"
)

// coreFixture drives real immutable observers and controlled process telemetry in one fake clock domain.
type coreFixture struct {
	tb           testing.TB
	clock        *clockwork.FakeClock
	append       *appender.Observations
	queries      *query.Observations
	resources    *resource.Observations
	process      resource.Process
	processError error
	head         resource.Head
	headError    error
	policy       Policy
	core         *Core
	input        Input
	interval     time.Duration
	queryKind    query.Type
	emitQueries  bool
	queryError   error
	querySeries  int
	querySamples int64
	inputSamples uint64
	inputSeries  uint64
}

func newCoreFixture(tb testing.TB) *coreFixture {
	tb.Helper()
	f := &coreFixture{
		tb: tb, clock: clockwork.NewFakeClockAt(time.Unix(0, 0)),
		policy: experimentalPolicy(), interval: time.Second, emitQueries: true, querySeries: 1, querySamples: 4,
		inputSamples: 16, inputSeries: 4,
		head: resource.Head{ID: coreTestHead, Generation: 1, Shards: 2, CreatedAt: time.Unix(0, 0)},
		process: resource.Process{
			CPUSeconds: 1, RSSBytes: 64 * coreTestMiB, MemoryAvailableBytes: 1024 * coreTestMiB,
			OpenFDs: 4, MaxFDs: 128,
			Budget: resource.CPUBudget{GOMAXPROCS: 4, AllowedCPUs: "0-3", QuotaCPUs: 4, EffectiveCPUs: 4},
		},
	}
	f.append = appender.NewObservations(f.clock)
	f.queries = query.NewObservations(f.append)
	f.resources = resource.NewObservations(f.clock, f.append, f.readHead, f.readProcess)
	f.input.PublicationKnown = true
	f.input.Observation.Epoch, f.input.Observation.Profile = 1, 1
	f.clock.Advance(10 * time.Second)
	f.recordAppend(0, 0)
	f.restart()

	return f
}

func (f *coreFixture) capture() Input {
	input := f.input
	input.Observation.Resource = f.resources.Snapshot(f.tb.Context())
	input.Observation.QueryStartedAt = f.append.Now()
	input.Observation.Queries = f.queries.Snapshot()
	input.Observation.QueryFinishedAt = f.append.Now()
	input.Now = f.append.Now()

	return input
}

func (f *coreFixture) high() Decision {
	return f.step(64*time.Millisecond, 8*time.Millisecond, 8*time.Millisecond)
}

func (f *coreFixture) low() Decision {
	return f.step(time.Millisecond, 7*time.Millisecond, 8*time.Millisecond)
}

func (f *coreFixture) prepare(wait, execute, queryLatency time.Duration) Input {
	f.clock.Advance(f.interval)

	for range 2 {
		f.recordAppend(wait, execute)
		if f.emitQueries {
			f.recordQuery(queryLatency)
		}
	}

	f.process.CPUSeconds += 0.1

	return f.capture()
}

func (f *coreFixture) readHead(context.Context) (resource.Head, error) {
	head := f.head
	head.Append = f.append.Snapshot()

	return head, f.headError
}

func (f *coreFixture) readProcess(context.Context) (resource.Process, error) {
	return f.process, f.processError
}

func (f *coreFixture) recordAppend(wait, execute time.Duration) {
	call := f.append.Begin()
	call.SetInput(f.inputSamples, f.inputSeries)
	call.Wait()
	f.clock.Advance(wait)
	call.Admit(f.head.ID, f.head.Generation)
	f.clock.Advance(execute)
	call.Finish(f.inputSamples, f.inputSeries, 1, nil)
}

func (f *coreFixture) recordQuery(duration time.Duration) {
	var statement parser.Statement

	switch f.queryKind {
	case query.Instant:
		statement = &parser.EvalStmt{Start: time.Unix(0, 0), End: time.Unix(0, 0)}
	case query.Range:
		statement = &parser.EvalStmt{Start: time.Unix(0, 0), End: time.Unix(1, 0), Interval: time.Second}
	case query.Unknown:
	}

	token := f.queries.BeginQuery(statement)
	f.clock.Advance(duration)
	f.finishQuery(token)
}

// finishQuery records the fixture's result without changing when its execution began.
func (f *coreFixture) finishQuery(token promql.QueryObservation) {
	f.queries.EndQuery(
		token, &promql.Result{Value: make(promql.Vector, f.querySeries), Err: f.queryError},
		&stats.QuerySamples{TotalSamples: f.querySamples},
	)
}

func (f *coreFixture) restart() {
	f.restartInMode(confirmationExact)
}

// restartInMode installs the selected mode before reading the initial observation.
func (f *coreFixture) restartInMode(mode confirmationMode) {
	f.tb.Helper()
	core, err := newCore(&f.policy, f.append.Now(), mode)
	require.NoError(f.tb, err)
	f.core = core
	input := f.capture()
	require.Equal(f.tb, Hold, f.core.Observe(&input).Action)
}

func (f *coreFixture) step(wait, execute, queryLatency time.Duration) Decision {
	input := f.prepare(wait, execute, queryLatency)

	return f.core.Observe(&input)
}

// experimentalPolicy contains synthetic test parameters, never production calibration or defaults.
func experimentalPolicy() Policy {
	return Policy{
		MinShards: 1, MaxShards: 64,
		Window: resource.Requirements{
			MinDuration: time.Second, MaxDuration: 5 * time.Second, MaxStaleness: time.Second,
			MinCalls: 2, MinSamples: 16,
		},
		MinQueryCalls: 2, MaxQuerySkew: 100 * time.Millisecond, QueryP95: 128 * time.Millisecond,
		AppendP95: 64 * time.Millisecond, AppendSafetyP95: 512 * time.Millisecond,
		DownAppendP95: 16 * time.Millisecond, WaitP95: 32 * time.Millisecond, DownWaitP95: 4 * time.Millisecond,
		PendingSamples: 64, DownPendingSamples: 16, UpWindows: 2, DownWindows: 3,
		MinReshardInterval: 4 * time.Second, Backoff: 4 * time.Second,
		MinAvailableBytes: 32 * coreTestMiB, MaxRSSBytes: 256 * coreTestMiB, MinFreeFDs: 4, MaxRetainedHeads: 2,
	}
}
