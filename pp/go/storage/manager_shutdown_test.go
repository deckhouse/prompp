package storage

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp/go/storage/catalog"
	"github.com/prometheus/prometheus/pp/go/storage/head/keeper"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/pp/go/storage/ready"
	"github.com/prometheus/prometheus/pp/go/util/locker"
)

func TestManagerShutdownAfterServiceError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		registry := prometheus.NewRegistry()
		allowRegistration := make(chan struct{})
		manager, readyChan, _ := newShutdownTestManager(t, metricsGateRegisterer{registry, allowRegistration})
		existing := services.NewMetricsUpdater(manager.Proxy(), nil, querier.QueryHeadStatus, registry)
		registry.MustRegister(existing)

		runErr := make(chan error, 1)
		go func() { runErr <- manager.Run() }()
		<-readyChan
		synctest.Wait()
		close(allowRegistration)

		var conflict prometheus.AlreadyRegisteredError
		require.ErrorAs(t, <-runErr, &conflict)
		require.Same(t, existing, conflict.ExistingCollector)
		require.NoError(t, manager.Shutdown(t.Context()))
	})
}

func TestManagerShutdownWaitsForServices(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager, readyChan, _ := newShutdownTestManager(t, nil)
		interrupt, finish := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(finish) })
		defer release()
		manager.g.Add(func() error {
			<-finish
			return nil
		}, func(error) { close(interrupt) })
		runErr := make(chan error, 1)
		go func() { runErr <- manager.Run() }()
		<-readyChan

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		require.ErrorIs(t, manager.Shutdown(ctx), context.DeadlineExceeded)
		<-interrupt
		readHead := func(*Head) error { return nil }
		require.NoError(t, manager.Proxy().With(t.Context(), readHead))

		release()
		require.NoError(t, <-runErr)
		require.NoError(t, manager.Shutdown(t.Context()))
		require.NoError(t, manager.Shutdown(t.Context()))
		require.ErrorIs(t, manager.Proxy().With(t.Context(), readHead), locker.ErrSemaphoreClosed)
	})
}

func TestManagerShutdownWaitsForRotationRegistration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager, readyChan, journal := newShutdownTestManager(t, nil)
		proxy := manager.Proxy()
		old := proxy.Get()
		started, release := journal.blockNextWrite()
		defer release()

		runErr := make(chan error, 1)
		go func() { runErr <- manager.Run() }()
		t.Cleanup(func() {
			require.NoError(t, manager.Shutdown(context.WithoutCancel(t.Context())))
			require.NoError(t, <-runErr)
		})
		<-readyChan
		target := old.NumberOfShards() + 1
		manager.rotationRequests.Reconfigure(target, old.NumberOfShards)
		<-started

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		require.ErrorIs(t, manager.Shutdown(ctx), context.DeadlineExceeded)
		require.NoError(t, proxy.With(t.Context(), func(h *Head) error {
			require.Same(t, old, h)

			return nil
		}))

		release()
		require.NoError(t, manager.Shutdown(t.Context()))
		require.Equal(t, old.Generation()+1, proxy.Get().Generation())
		require.Equal(t, target, proxy.Get().NumberOfShards())
		require.True(t, old.IsReadOnly())
	})
}

func TestManagerShutdownBeforeRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager, readyChan, _ := newShutdownTestManager(t, nil)
		require.NoError(t, manager.Shutdown(t.Context()))
		require.NoError(t, manager.Run())
		select {
		case <-readyChan:
			t.Fatal("manager started services after shutdown")
		default:
		}
	})
}

// newShutdownTestManager starts the native resources and leaves the service group unstarted.
func newShutdownTestManager(
	t *testing.T, registerer prometheus.Registerer,
) (*Manager, <-chan struct{}, *rotationTestJournal) {
	t.Helper()
	dir := t.TempDir()
	clock := clockwork.NewFakeClock()
	fileLog, err := catalog.NewFileLogV2(filepath.Join(dir, "catalog.log"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, fileLog.Close()) })
	journal := &rotationTestJournal{Log: fileLog}
	ctlg, err := catalog.New(clock, journal, catalog.DefaultIDGenerator{}, catalog.DefaultMaxLogFileSize, nil)
	require.NoError(t, err)
	notifier := ready.NewNotifiableNotifier()
	manager, err := NewManager(
		&Options{
			DataDir:        dir,
			BlockDuration:  time.Hour,
			CommitInterval: time.Minute,
			KeeperCapacity: keeper.MinHeadConvertingQueueSize,
			MaxSegmentSize: 1024,
		},
		clock,
		ctlg,
		NewTriggerNotifier(),
		NewTriggerNotifier(),
		notifier,
		registerer,
	)
	require.NoError(t, err)
	return manager, notifier.ReadyChan(), journal
}

// metricsGateRegisterer delays the service collector until the manager has announced readiness.
type metricsGateRegisterer struct {
	prometheus.Registerer
	allow <-chan struct{}
}

// Register delegates registration, blocking only the collector owned by a running service.
func (r metricsGateRegisterer) Register(c prometheus.Collector) error {
	if _, ok := c.(interface{ Execute(context.Context) error }); ok {
		<-r.allow
	}
	return r.Registerer.Register(c)
}
