package v1

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/grafana/regexp"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/prometheus/common/route"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp-pkg/querysplit"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/promql/promqltest"
)

func TestQuerySplitHeaderPreflight(t *testing.T) {
	// Arrange
	const origin = "https://grafana.example.com"
	r := route.New().WithInstrumentation(querysplit.Instrument)
	api := &API{
		ready:      func(f http.HandlerFunc) http.HandlerFunc { return f },
		CORSOrigin: regexp.MustCompile(`^https://grafana\.example\.com$`),
	}
	api.Register(r)
	s := httptest.NewServer(r)
	defer s.Close()

	req, err := http.NewRequest(http.MethodOptions, s.URL+"/query_range", nil)
	require.NoError(t, err)
	req.Header.Set("Origin", origin)
	req.Header.Set("Access-Control-Request-Method", http.MethodPost)
	req.Header.Set("Access-Control-Request-Headers", strings.ToLower(querysplit.Header))

	// Act
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	// Assert
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	require.Equal(t, origin, resp.Header.Get("Access-Control-Allow-Origin"))
	var allowed []string
	for _, h := range strings.Split(resp.Header.Get("Access-Control-Allow-Headers"), ",") {
		allowed = append(allowed, http.CanonicalHeaderKey(strings.TrimSpace(h)))
	}
	require.Contains(t, allowed, http.CanonicalHeaderKey(querysplit.Header))
}

func TestRangeQuerySplitWithDownsampling(t *testing.T) {
	// Arrange
	st := promqltest.LoadedStorage(t, `
load 4m
  split_metric _ _ _ 7 _ _ _ _ _ _ 9
`)
	t.Cleanup(func() { require.NoError(t, st.Close()) })

	reg := prometheus.NewRegistry()
	const rawStart = 18 * time.Minute
	const rawRetention = 45*time.Minute - time.Millisecond
	api := &API{
		Queryable:                 st,
		QueryEngine:               testEngine(t),
		minTimeBlocks:             rawStart.Milliseconds,
		downsamplingLookbackDelta: 20 * time.Minute,
	}
	bounds := make([]int64, 0, 7)
	for bound := rawStart; bound <= 90*time.Minute; bound += 12 * time.Minute {
		bounds = append(bounds, bound.Milliseconds())
	}
	api.EnableRangeQuerySplit(
		func() []int64 { return bounds },
		querysplit.Options{
			AllowSplitRange: func(mint, maxt int64) bool {
				return maxt-mint <= rawRetention.Milliseconds()
			},
			Registerer: reg,
		},
	)

	for _, tc := range []struct {
		name  string
		start string
		end   string
		want  []promql.FPoint
	}{
		{
			name:  "lookback reaches historical data",
			start: "1200",
			end:   "3600",
			want: []promql.FPoint{
				{T: (20 * time.Minute).Milliseconds(), F: 7},
				{T: (30 * time.Minute).Milliseconds(), F: 7},
				{T: (40 * time.Minute).Milliseconds(), F: 9},
				{T: (50 * time.Minute).Milliseconds(), F: 9},
			},
		},
		{
			name:  "lookback stays within raw data at the retention limit",
			start: "2400",
			end:   "4800",
			want:  []promql.FPoint{{T: (40 * time.Minute).Milliseconds(), F: 9}},
		},
		{
			name:  "raw lookback exceeds the retention limit by one millisecond",
			start: "2400",
			end:   "4800.001",
			want:  []promql.FPoint{{T: (40 * time.Minute).Milliseconds(), F: 9}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			ctx := querysplit.WithSettings(t.Context(), querysplit.Settings{Parallelism: 2})
			target := "/query_range?query=split_metric&start=" + tc.start + "&end=" + tc.end + "&step=600"
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)

			// Act
			result := api.queryRange(req)
			if result.finalizer != nil {
				defer result.finalizer()
			}

			// Assert
			require.Nil(t, result.err)
			matrix := result.data.(*QueryData).Result.(promql.Matrix)
			require.Len(t, matrix, 1)
			require.Equal(t, tc.want, matrix[0].Floats)
		})
	}

	require.NoError(t, testutil.GatherAndCompare(reg, strings.NewReader(`
# HELP prompp_query_range_split_total Number of range queries, by whether the server split them by block bounds.
# TYPE prompp_query_range_split_total counter
prompp_query_range_split_total{result="not_split"} 2
prompp_query_range_split_total{result="split"} 1
`), "prompp_query_range_split_total"))
}
