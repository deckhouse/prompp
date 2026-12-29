//go:build linux

package storage

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/go-kit/log"
	"github.com/stretchr/testify/require"

	pp_storage "github.com/prometheus/prometheus/pp/go/storage"
)

// BenchmarkAdapterAutoSharding isolates sampling cost with workload instrumentation enabled in both cases.
// AUTO_SHARDING_BENCH_OBSERVE=1 enables the explicit synthetic policy at a 100ms stress cadence.
//
//revive:disable-next-line:cognitive-complexity // this is a benchmark.
func BenchmarkAdapterAutoSharding(b *testing.B) {
	for _, samples := range []int{1, 1000} {
		for _, writers := range []int{1, 4} {
			b.Run(fmt.Sprintf("samples=%d/writers=%d", samples, writers), func(b *testing.B) {
				f := newAdapterObservationBench(b, samples, writers)
				f.adapter.enableObservations(f.registry)
				f.warmup(b)
				cfg := autoShardingTestConfig()
				cfg.Observe = os.Getenv("AUTO_SHARDING_BENCH_OBSERVE") == "1"
				cfg.Interval = 100 * time.Millisecond
				require.NoError(b, cfg.Err)
				f.adapter.StartAutoSharding(b.Context(), cfg, func() pp_storage.ShardingState {
					return pp_storage.ShardingState{DesiredShards: 2}
				}, log.NewNopLogger(), f.registry)
				f.exporter = newAdapterObservationExport(b, f.registry)
				f.queries = newAutoShardingBenchQueries(b, f)
				f.measure(b)
				f.adapter.StopAutoSharding()
				families, err := f.registry.Gather()
				require.NoError(b, err)
				var count uint64

				for _, family := range families {
					if family.GetName() == "prompp_auto_sharding_sample_duration_seconds" {
						count = family.Metric[0].GetSummary().GetSampleCount()
					}
				}

				b.ReportMetric(float64(count), "control-samples")
				if cfg.Observe && b.Elapsed() >= time.Second {
					require.NotZero(b, count, "enabled sampling did not execute")
				}

				require.Equal(b, uint16(2), f.adapter.proxy.Get().NumberOfShards())
			})
		}
	}
}
