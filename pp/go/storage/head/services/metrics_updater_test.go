package services_test

import (
	"context"
	"fmt"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/head/services"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
)

// singleTickMediator lets a service process one tick and return synchronously.
type singleTickMediator struct{}

// C returns one tick followed by the end of the stream.
func (singleTickMediator) C() <-chan struct{} {
	tick := make(chan struct{}, 1)
	tick <- struct{}{}
	close(tick)

	return tick
}

func (s *RotatorSuite) newSeriesGaugeCheck(proxy *storage.Proxy) func(context.Context, int, int) {
	registry := prometheus.NewRegistry()
	updater := services.NewMetricsUpdater(
		proxy,
		singleTickMediator{},
		querier.QueryHeadSeriesCounts,
		registry,
	)

	return func(ctx context.Context, active, total int) {
		s.T().Helper()
		s.Require().NoError(updater.Execute(ctx))

		expected := fmt.Sprintf(`
# HELP prometheus_tsdb_head_series Total number of series in the head block.
# TYPE prometheus_tsdb_head_series gauge
prometheus_tsdb_head_series %d
# HELP prompp_head_active_series Number of series marked active in the current head.
# TYPE prompp_head_active_series gauge
prompp_head_active_series %d
`, total, active)
		s.Require().NoError(testutil.GatherAndCompare(
			registry,
			strings.NewReader(expected),
			"prometheus_tsdb_head_series",
			"prompp_head_active_series",
		))
	}
}
