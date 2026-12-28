package storage

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/go-kit/log"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/common/route"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/config"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
	"github.com/prometheus/prometheus/promql"
	v1 "github.com/prometheus/prometheus/web/api/v1"
)

// BenchmarkHeadQueryHTTP measures routing, head lookup, query execution and JSON response generation.
func BenchmarkHeadQueryHTTP(b *testing.B) {
	registry := prometheus.NewRegistry()
	adapter := newEngineBenchmarkAdapter(b, registry)
	engine := promql.NewEngine(promql.EngineOpts{MaxSamples: 1_000_000, Timeout: 10 * time.Second})
	b.Cleanup(func() { require.NoError(b, engine.Close()) })
	previousInstant := querier.InstantQueryFeature
	querier.InstantQueryFeature = true
	b.Cleanup(func() { querier.InstantQueryFeature = previousInstant })

	router := route.New().WithPrefix("/api/v1")
	api := v1.NewAPI(
		engine, adapter, nil, nil, adapter, nil, 0,
		nil, nil, nil, func() config.Config { return config.DefaultConfig }, nil,
		v1.GlobalURLOptions{}, func(f http.HandlerFunc) http.HandlerFunc { return f },
		nil, "", false, log.NewNopLogger(), nil,
		0, 1, 0, false, nil, nil, nil, registry, registry, nil, false, nil, false,
	)
	api.Register(router)

	const first, last = 8, 24
	from := strconv.FormatInt(engineBenchmarkTime(first).Unix(), 10)
	to := strconv.FormatInt(engineBenchmarkTime(last).Unix(), 10)
	grouped := "sum by (job) (" + engineBenchMetric + ")"
	for _, tc := range []struct {
		name      string
		path      string
		params    url.Values
		count     int
		result    string
		truncated bool
	}{
		{
			name: "instant_aggregate", path: "/query", count: engineBenchJobs, result: "vector",
			params: url.Values{"time": {to}, "query": {grouped}},
		},
		{
			name: "range_aggregate", path: "/query_range", count: engineBenchJobs, result: "matrix",
			params: url.Values{"start": {from}, "end": {to}, "step": {"120"}, "query": {grouped}},
		},
		{
			name: "series_all", path: "/series", count: engineBenchSeries,
			params: url.Values{"match[]": {engineBenchMetric}, "start": {from}, "end": {to}},
		},
		{
			name: "series_limit", path: "/series", count: 1, truncated: true,
			params: url.Values{"match[]": {engineBenchMetric}, "start": {from}, "end": {to}, "limit": {"1"}},
		},
		{
			name: "series_limit_overlap", path: "/series", count: 1, truncated: true,
			params: url.Values{
				"match[]": {engineBenchMetric, engineBenchMetric + `{job="job-0"}`},
				"start":   {from}, "end": {to}, "limit": {"1"},
			},
		},
	} {
		b.Run(tc.name, func(b *testing.B) {
			request := httptest.NewRequest(http.MethodGet, "/api/v1"+tc.path+"?"+tc.params.Encode(), nil)
			probe := httptest.NewRecorder()
			router.ServeHTTP(probe, request.Clone(b.Context()))
			require.Equal(b, http.StatusOK, probe.Code, probe.Body.String())

			var response struct {
				Status   string
				Data     json.RawMessage
				Warnings []string
			}
			require.NoError(b, json.Unmarshal(probe.Body.Bytes(), &response))
			require.Equal(b, "success", response.Status)
			if tc.truncated {
				require.Contains(b, response.Warnings, "results truncated due to limit")
			} else {
				require.Empty(b, response.Warnings)
			}

			if tc.result == "" {
				var rows []map[string]string
				require.NoError(b, json.Unmarshal(response.Data, &rows))
				require.Len(b, rows, tc.count)
				require.Equal(b, engineBenchMetric, rows[0]["__name__"])
				if tc.truncated {
					require.Equal(b, "host-0:9090", rows[0]["instance"])
				}
			} else {
				var data struct {
					ResultType string
					Result     []struct{ Metric map[string]string }
				}
				require.NoError(b, json.Unmarshal(response.Data, &data))
				require.Equal(b, tc.result, data.ResultType)
				require.Len(b, data.Result, tc.count)
				jobs := make(map[string]struct{}, tc.count)
				for _, row := range data.Result {
					require.NotEmpty(b, row.Metric["job"])
					jobs[row.Metric["job"]] = struct{}{}
				}
				require.Len(b, jobs, tc.count)
			}

			b.ReportAllocs()
			for b.Loop() {
				response := httptest.NewRecorder()
				router.ServeHTTP(response, request.Clone(b.Context()))
				if response.Code != http.StatusOK {
					b.Fatalf("unexpected response %d: %s", response.Code, response.Body)
				}
			}
		})
	}
}
