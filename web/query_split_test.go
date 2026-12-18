// PP_CHANGES.md: split range queries by block bounds

package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/config"
	"github.com/prometheus/prometheus/notifier"
	"github.com/prometheus/prometheus/pp-pkg/querysplit"
	"github.com/prometheus/prometheus/pp-pkg/rules"
	"github.com/prometheus/prometheus/pp-pkg/scrape"
	"github.com/prometheus/prometheus/util/testutil"
)

// invalidQuerySplitHeader is a value of [querysplit.Header] that the server must reject.
const invalidQuerySplitHeader = "query_range_split_parallelism=0"

// startQuerySplitServer runs a web handler with the given block bounds function and returns the
// URL of an API endpoint that does not need a storage or a query engine.
func startQuerySplitServer(t *testing.T, bounds querysplit.BoundsFunc) string {
	t.Helper()

	port := fmt.Sprintf(":%d", testutil.RandomUnprivilegedPort(t))
	opts := &Options{
		ListenAddresses: []string{port},
		ReadTimeout:     30 * time.Second,
		MaxConnections:  512,
		ScrapeManager:   &scrape.Manager{},
		RuleManager:     &rules.Manager{},
		RoutePrefix:     "/",
		ExternalURL:     &url.URL{Scheme: "http", Host: "localhost" + port, Path: "/"},
		Version:         &PrometheusVersion{},
		Gatherer:        prometheus.NewRegistry(),
		Flags:           map[string]string{},
		IsAgent:         true,

		QueryRangeSplitBounds: bounds,
	}

	webHandler := New(nil, opts, nil)
	webHandler.SetReady(true)
	webHandler.config = &config.Config{}
	webHandler.notifier = &notifier.Manager{}
	listeners, err := webHandler.Listeners()
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- webHandler.Run(ctx, listeners, "") }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done)
	})

	endpoint := "http://localhost" + port + "/api/v1/status/flags"
	require.Eventually(t, func() bool {
		resp, err := http.Get(endpoint) //nolint:noctx // a readiness probe of a local test server.
		if err != nil {
			return false
		}
		_ = resp.Body.Close()

		return resp.StatusCode == http.StatusOK
	}, 10*time.Second, 50*time.Millisecond)

	return endpoint
}

// getWithQuerySplitHeader sends a GET request with the given value of [querysplit.Header] and
// returns the status code of the response.
func getWithQuerySplitHeader(t *testing.T, endpoint, value string) int {
	t.Helper()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, endpoint, http.NoBody)
	require.NoError(t, err)
	req.Header.Set(querysplit.Header, value)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	cleanupTestResponse(t, resp)

	return resp.StatusCode
}

func TestQuerySplitHeaderIgnoredWithoutBounds(t *testing.T) {
	t.Parallel()

	// Arrange
	endpoint := startQuerySplitServer(t, nil)

	// Act
	status := getWithQuerySplitHeader(t, endpoint, invalidQuerySplitHeader)

	// Assert
	require.Equal(t, http.StatusOK, status)
}

func TestQuerySplitHeaderValidatedWithBounds(t *testing.T) {
	t.Parallel()

	// Arrange
	endpoint := startQuerySplitServer(t, func() []int64 { return nil })

	// Act
	status := getWithQuerySplitHeader(t, endpoint, invalidQuerySplitHeader)

	// Assert
	require.Equal(t, http.StatusBadRequest, status)
}
