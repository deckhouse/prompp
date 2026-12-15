package v1

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-kit/log"
	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/common/route"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	pp_pkg_storage "github.com/prometheus/prometheus/pp-pkg/storage"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
	pp_storage "github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/head/container"
	"github.com/prometheus/prometheus/pp/go/storage/head/head"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard/wal"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
)

func TestHeadStatusCountsInheritedSeries(t *testing.T) {
	t.Parallel()

	// Arrange
	source, target := shard.NewLSS(), shard.NewLSS()
	source.Target().FindOrEmplace(model.LabelSetFromMap(map[string]string{labels.MetricName: "carried"}))
	source.CopyAddedSeriesTo(target)
	s := shard.NewShard(target, shard.NewDataStorage(false, false), nil, nil, wal.NewNoopWal(), 0)

	reg := prometheus.NewRegistry()
	h := head.NewHead("status-tsdb", []*shard.Shard{s}, shard.NewPerGoroutineShard[wal.NoopWal], nil, 0, reg)
	t.Cleanup(func() { require.NoError(t, h.Close()) })
	proxy := pp_storage.NewProxy(container.NewWeighted(h, container.DefaultBackPressure), nil, nil)
	api := &API{
		adapter: pp_pkg_storage.NewAdapter(clockwork.NewFakeClock(), proxy, nil, nil, reg),
		ready:   func(handler http.HandlerFunc) http.HandlerFunc { return handler },
		logger:  log.NewNopLogger(),
	}
	api.InstallCodec(JSONCodec{})
	router := route.New().WithPrefix("/api/v1")
	api.Register(router)

	readHeadStatus := func(t *testing.T, path string) querier.HeadStatus {
		t.Helper()
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusOK, response.Code)

		var payload struct {
			Data querier.HeadStatus `json:"data"`
		}
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))

		return payload.Data
	}

	t.Run("inherited series not yet marked", func(t *testing.T) {
		// Act
		status := readHeadStatus(t, "/api/v1/status/tsdb")

		// Assert
		require.Equal(t, uint64(1), status.HeadStats.NumSeries)
	})

	t.Run("limit applies to the top list but not the count", func(t *testing.T) {
		// Arrange
		require.NoError(t, s.LSSWithLock(func(lss, _ *cppbridge.LabelSetStorage) error {
			lss.FindOrEmplace(model.LabelSetFromMap(map[string]string{labels.MetricName: "active_a"}))
			lss.FindOrEmplace(model.LabelSetFromMap(map[string]string{labels.MetricName: "active_b"}))

			return nil
		}))

		// Act
		status := readHeadStatus(t, "/api/v1/status/tsdb?limit=1")
		defaultStatus := readHeadStatus(t, "/api/v1/status/tsdb")

		// Assert
		require.Equal(t, uint64(3), status.HeadStats.NumSeries)
		require.Equal(t, status.HeadStats.NumSeries, defaultStatus.HeadStats.NumSeries)
		require.Len(t, status.SeriesCountByMetricName, 1)
	})
}
