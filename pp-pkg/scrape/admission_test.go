package scrape

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/go-kit/log"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp-pkg/model"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
)

func TestScrapeAdmissionConfig(t *testing.T) {
	for _, raw := range []string{"", "0"} {
		a, err := newScrapeAdmission(raw)
		require.NoError(t, err)
		require.Nil(t, a)
		require.True(t, a.acquire(context.Background()))
		a.release()
	}
	reg := prometheus.NewRegistry()
	for _, bad := range []string{"-1", "1.5", "invalid", "4294967296"} {
		t.Setenv(scrapeMaxInflightEnv, bad)
		_, err := NewManager(nil, nil, nil, nil, reg)
		require.ErrorContains(t, err, scrapeMaxInflightEnv)
	}
	// A second manager must neither inherit a slot nor fail to register
	// the same metrics after the first one has been stopped.
	for _, tc := range []struct {
		raw   string
		limit float64
	}{{"1", 1}, {"2", 2}, {"0", 0}} {
		t.Setenv(scrapeMaxInflightEnv, tc.raw)
		m, err := NewManager(nil, nil, nil, nil, reg)
		require.NoError(t, err)
		t.Setenv(scrapeMaxInflightEnv, "99")
		require.Equal(t, tc.limit == 0, m.admission == nil)
		if m.admission != nil {
			require.Equal(t, tc.limit, testutil.ToFloat64(m.admission.limit))
		}
		m.Stop()
		m.UnregisterMetrics()
	}
}

func waitForScrapeQueue(t *testing.T, a *scrapeAdmission) {
	t.Helper()
	require.Eventually(t, func() bool { return testutil.ToFloat64(a.waiting) == 1 }, 5*time.Second, time.Millisecond)
}

func TestScrapeAdmissionCapacityAndShutdown(t *testing.T) {
	for _, parentStop := range []bool{false, true} {
		a, err := newScrapeAdmission("2")
		require.NoError(t, err)
		parent, stop := context.WithCancel(context.Background())
		t.Cleanup(stop)
		ctx, cancel := context.WithCancel(parent)
		t.Cleanup(cancel)
		require.True(t, a.acquire(ctx))
		require.True(t, a.acquire(ctx))
		require.Zero(t, testutil.ToFloat64(a.queued))

		// A removed target and a stopping pool both have to wake without
		// waiting for the active scrapes or writing a spurious up=0.
		sl := &scrapeLoop{
			admission: a, skipOffsetting: true, interval: time.Hour,
			parentCtx: parent, ctx: ctx, stopped: make(chan struct{}),
		}
		go sl.run(nil)
		waitForScrapeQueue(t, a)
		require.Equal(t, 1.0, testutil.ToFloat64(a.queued))
		require.Equal(t, 2.0, testutil.ToFloat64(a.inflight))
		if parentStop {
			stop()
		} else {
			cancel()
		}
		select {
		case <-sl.stopped:
		case <-time.After(5 * time.Second):
			t.Fatal("queue blocked shutdown")
		}
		require.False(t, a.acquire(ctx))
		require.Zero(t, testutil.ToFloat64(a.waiting))
		require.Equal(t, 1.0, testutil.ToFloat64(a.canceled))
		var waits dto.Metric
		require.NoError(t, a.wait.Write(&waits))
		require.Equal(t, uint64(1), waits.GetHistogram().GetSampleCount())
		a.release()
		a.release()
		require.Zero(t, testutil.ToFloat64(a.inflight))
	}
}

// Simulate a failed HTTP request. Its stale append and deferred report must
// still run under the original permit, even if the target is removed.
type admissionProbe struct {
	scraper
	Adapter
	deadline time.Time
	reported time.Time
	appended bool
	report   chan struct{}
	resume   chan struct{}
}

func (p *admissionProbe) scrape(ctx context.Context) (*http.Response, error) {
	p.deadline, _ = ctx.Deadline()
	return nil, context.DeadlineExceeded
}

func (p *admissionProbe) Report(start time.Time, _ time.Duration, _ error) {
	p.reported = start
}

func (p *admissionProbe) AppendHashdex(context.Context, cppbridge.ShardedData, *cppbridge.StateV2, bool) (cppbridge.RelabelerStats, error) {
	p.appended = true
	return cppbridge.RelabelerStats{}, nil
}

func (p *admissionProbe) AppendTimeSeries(ctx context.Context, b model.TimeSeriesBatch, _ *cppbridge.StateV2, _ bool) (cppbridge.RelabelerStats, error) {
	defer b.Destroy()
	close(p.report)
	select {
	case <-p.resume:
	case <-ctx.Done():
	}
	return cppbridge.RelabelerStats{}, nil
}

func TestScrapeAdmissionThroughReport(t *testing.T) {
	a, err := newScrapeAdmission("1")
	require.NoError(t, err)
	parent, stop := context.WithCancel(context.Background())
	defer stop()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	require.True(t, a.acquire(ctx))
	p := &admissionProbe{report: make(chan struct{}), resume: make(chan struct{})}
	sl := &scrapeLoop{
		admission: a, skipOffsetting: true, interval: time.Hour, timeout: time.Second,
		parentCtx: parent, appenderCtx: parent, ctx: ctx, stopped: make(chan struct{}),
		scraper: p, adapter: p, logger: log.NewNopLogger(), cache: newScrapeCache(nil),
		state: cppbridge.NewStateV2WithoutLock(), bufferBatches: newbatchesPool(),
		disabledEndOfRunStalenessMarkers: true,
	}
	go sl.run(nil)
	waitForScrapeQueue(t, a)
	released := time.Now()
	a.release()
	select {
	case <-p.report:
	case <-time.After(5 * time.Second):
		t.Fatal("waiting target never reached the report")
	}
	cancel()
	require.True(t, p.appended)
	require.False(t, p.reported.Before(released.Add(-ScrapeTimestampTolerance)))
	require.False(t, p.deadline.Before(released.Add(sl.timeout)))
	require.Equal(t, 1.0, testutil.ToFloat64(a.inflight))
	require.Zero(t, testutil.ToFloat64(a.waiting))
	close(p.resume)
	select {
	case <-sl.stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("loop did not stop after report")
	}
	require.Zero(t, testutil.ToFloat64(a.inflight))
	require.True(t, a.acquire(parent))
	a.release()
}
