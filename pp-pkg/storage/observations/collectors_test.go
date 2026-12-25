package observations_test

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/appender"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/query"
)

//revive:disable-next-line:cognitive-complexity // this is test.
func TestCollectorsCacheExportWithoutCachingInProcessSnapshots(t *testing.T) {
	for _, kind := range []string{"appender", "query"} {
		t.Run(kind, func(t *testing.T) {
			// Arrange
			clock := clockwork.NewFakeClockAt(time.Unix(0, 0))
			appendObserver := appender.NewObservations(clock)
			queryObserver := query.NewObservations(appendObserver)
			var collector prometheus.Collector
			var advance func()
			var current func() uint64
			var name string
			var expected string

			switch kind {
			case "appender":
				collector = appendObserver
				advance = func() { appendObserver.Begin() }
				current = func() uint64 {
					snapshot := appendObserver.Snapshot()

					return snapshot.Load().Offered.Calls
				}
				name = "prompp_head_append_operations_total"
				expected = `prompp_head_append_operations_total{state="offered"} 2`
			case "query":
				collector = queryObserver
				advance = func() { queryObserver.BeginQuery(nil) }
				current = func() uint64 {
					snapshot := queryObserver.Snapshot()
					profile := snapshot.Profile(query.Unknown)

					return profile.Started()
				}
				name = "prompp_query_operations_total"
				expected = `prompp_query_operations_total{query_type="unknown",state="started"} 2`
			}

			registry := prometheus.NewPedanticRegistry()
			require.NoError(t, registry.Register(collector))
			count := func() float64 {
				families, err := registry.Gather()
				require.NoError(t, err)
				var total float64

				for _, family := range families {
					if family.GetName() == name {
						for _, metric := range family.Metric {
							total += metric.GetCounter().GetValue()
						}
					}
				}

				return total
			}
			advance()
			require.Equal(t, float64(1), count())
			advance()

			// Act
			cached := count()
			fresh := current()
			clock.Advance(15 * time.Second)
			refreshed := count()

			// Assert
			require.Equal(t, float64(1), cached)
			require.Equal(t, uint64(2), fresh)
			require.Equal(t, float64(2), refreshed)

			// Concurrent HTTP encoding exercises shared immutable histogram and counter metrics.
			handler := promhttp.HandlerFor(registry, promhttp.HandlerOpts{})
			responses := make(chan *httptest.ResponseRecorder, 16)
			var workers sync.WaitGroup

			for range cap(responses) {
				workers.Go(func() {
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", http.NoBody))
					responses <- response
				})
			}

			workers.Wait()
			close(responses)

			for response := range responses {
				require.Equal(t, http.StatusOK, response.Code)
				require.Contains(t, response.Body.String(), expected)
			}
		})
	}
}
