package storage

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/pp/go/cppbridge"
	pp_model "github.com/prometheus/prometheus/pp/go/model"
	pp_storage "github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/catalog"
	"github.com/prometheus/prometheus/pp/go/storage/head/container"
	"github.com/prometheus/prometheus/pp/go/storage/head/keeper"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
	"github.com/prometheus/prometheus/pp/go/storage/head/services/mock"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
)

// appendBatch tracks ownership of Go input at the active-head boundary.
type appendBatch struct {
	timeSeriesBatch
	destroyed int
}

func (b *appendBatch) Destroy() {
	b.destroyed++
	b.timeSeriesBatch.Destroy()
}

// appendProtobuf owns a compressed remote-write payload in append lifecycle tests.
type appendProtobuf struct {
	data      []byte
	destroyed int
}

func (b *appendProtobuf) Bytes() []byte { return b.data }

func (b *appendProtobuf) Destroy() {
	b.destroyed++
	b.data = nil
}

// AdapterAppendSuite exercises all active-head ingress paths with a real file-backed head.
type AdapterAppendSuite struct {
	suite.Suite
	adapter  *Adapter
	builder  *pp_storage.Builder
	proxy    *pp_storage.Proxy
	clock    *clockwork.FakeClock
	registry *prometheus.Registry
	ctx      context.Context
	state    *cppbridge.StateV2
}

func TestAdapterAppendSuite(t *testing.T) {
	suite.Run(t, new(AdapterAppendSuite))
}

func (s *AdapterAppendSuite) SetupTest() {
	s.setup()
	s.adapter.enableObservations(s.registry)
}

// setup creates a real file-backed adapter without auto-sharding instrumentation.
func (s *AdapterAppendSuite) setup() {
	s.ctx = s.T().Context()
	s.clock = clockwork.NewFakeClockAt(time.Unix(0, 0))
	s.registry = prometheus.NewRegistry()
	dir := s.T().TempDir()
	fileLog, err := catalog.NewFileLogV2(filepath.Join(dir, "catalog.log"))
	s.Require().NoError(err)
	s.T().Cleanup(func() { s.NoError(fileLog.Close()) })
	ctlg, err := catalog.New(
		s.clock, fileLog, catalog.DefaultIDGenerator{}, catalog.DefaultMaxLogFileSize, s.registry,
	)
	s.Require().NoError(err)
	s.builder = pp_storage.NewBuilder(ctlg, dir, maxSegmentSize, s.registry, 0)
	active, err := s.builder.Build(0, 2)
	s.Require().NoError(err)
	s.proxy = pp_storage.NewProxy(
		container.NewWeighted(active, container.DefaultBackPressure),
		keeper.NewKeeper[pp_storage.Head](2, &mock.RemovedHeadNotifierMock{NotifyFunc: func() {}}),
		services.CFSViaRange[*shard.Shard, *pp_storage.Head],
	)
	s.T().Cleanup(func() { s.NoError(s.proxy.Close()) })
	s.adapter = NewAdapter(s.clock, s.proxy, s.builder, func() {}, s.registry)
	s.T().Cleanup(func() { s.NoError(s.adapter.Close()) })
	s.state = cppbridge.NewTransitionStateV2()
	s.state.SetDefTimestamp(1000)
	s.state.SetRelabelerOptions(&cppbridge.RelabelerOptions{HonorTimestamps: true})
}

func (*AdapterAppendSuite) batch(samples int) *appendBatch {
	batch := &appendBatch{}

	for i := range samples {
		batch.timeSeries = append(batch.timeSeries, pp_model.TimeSeries{
			LabelSet:  pp_model.LabelSetFromPairs("__name__", "append_observation"),
			Timestamp: uint64(i + 1), Value: float64(i + 1),
		})
	}

	return batch
}

// prepareTestRotation uses the release's keeper and head swap APIs to publish a new identity.
func prepareTestRotation(
	t *testing.T, builder *pp_storage.Builder, proxy *pp_storage.Proxy, generation uint64, shards uint16,
) (*pp_storage.Head, func(context.Context) error) {
	t.Helper()
	old := proxy.Get()
	next, err := builder.Build(generation, shards)
	require.NoError(t, err)

	return next, func(ctx context.Context) error {
		if err := proxy.AddWithReplace(old, 0); err != nil {
			return errors.Join(err, next.Close())
		}
		if err := proxy.Replace(ctx, next); err != nil {
			return errors.Join(err, next.Close())
		}

		return nil
	}
}
