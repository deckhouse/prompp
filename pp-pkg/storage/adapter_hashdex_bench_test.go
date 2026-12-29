//go:build linux

package storage

import (
	"fmt"
	"strings"
	"testing"

	"github.com/golang/snappy"
	promtestutil "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/prompb"
)

// nativeHashdexBenchInputs holds equivalent batches in the three native input formats.
type nativeHashdexBenchInputs struct {
	prometheusText []byte
	openMetrics    []byte
	remoteWrite    []byte
}

// newNativeHashdexBenchInputs builds a stable batch with one sample per series and no timestamp override.
func newNativeHashdexBenchInputs(b *testing.B, series int) nativeHashdexBenchInputs {
	b.Helper()
	var text strings.Builder
	request := prompb.WriteRequest{Timeseries: make([]prompb.TimeSeries, series)}
	for i := range series {
		name := fmt.Sprintf("hashdex_bench_%d", i)
		fmt.Fprintf(&text, "%s 1\n", name)
		request.Timeseries[i] = prompb.TimeSeries{
			Labels: []prompb.Label{{Name: labels.MetricName, Value: name}}, Samples: []prompb.Sample{{Value: 1}},
		}
	}
	raw, err := request.Marshal()
	require.NoError(b, err)

	return nativeHashdexBenchInputs{
		prometheusText: []byte(text.String()), openMetrics: []byte(text.String() + "# EOF\n"),
		remoteWrite: snappy.Encode(nil, raw),
	}
}

// BenchmarkHashdexInputSize isolates the cost of reading the same decoded size through [cppbridge.ShardedData].
func BenchmarkHashdexInputSize(b *testing.B) {
	input := newNativeHashdexBenchInputs(b, 1)
	prom := cppbridge.NewPrometheusScraperHashdex()
	_, err := prom.Parse(input.prometheusText, cppbridge.NullTimestamp)
	require.NoError(b, err)
	om := cppbridge.NewOpenMetricsScraperHashdex()
	_, err = om.Parse(input.openMetrics, cppbridge.NullTimestamp)
	require.NoError(b, err)
	rw, err := cppbridge.NewWALSnappyProtobufHashdex(input.remoteWrite, cppbridge.DefaultWALHashdexLimits())
	require.NoError(b, err)

	for _, tc := range []struct {
		name    string
		hashdex cppbridge.ShardedData
	}{{"prometheus", prom}, {"openmetrics", om}, {"remote-write", rw}} {
		b.Run(tc.name, func(b *testing.B) {
			var size cppbridge.HashdexSize
			for b.Loop() {
				size = tc.hashdex.InputSize()
			}
			require.Equal(b, cppbridge.HashdexSize{Series: 1, Samples: 1}, size)
		})
	}
}

// BenchmarkAdapterNativeHashdex includes native decoding, observation, admission and buffered WAL encoding.
func BenchmarkAdapterNativeHashdex(b *testing.B) {
	for _, samples := range []int{1, 512} {
		input := newNativeHashdexBenchInputs(b, samples)
		for _, format := range []string{"prometheus", "openmetrics", "remote-write"} {
			b.Run(fmt.Sprintf("%s/samples=%d", format, samples), func(b *testing.B) {
				f := newAdapterObservationBench(b, samples, 1)
				f.adapter.enableObservations(f.registry)
				f.states[0].SetRelabelerOptions(&cppbridge.RelabelerOptions{})
				appendBatch := f.nativeHashdexAppend(format, &input)
				for ts := int64(1); b.Loop(); ts++ {
					f.states[0].SetDefTimestamp(ts)
					if err := appendBatch(ts); err != nil {
						b.Fatal(err)
					}
				}

				require.Equal(b, float64(b.N*samples), promtestutil.ToFloat64(f.adapter.samplesAppended))
				snapshot := f.adapter.appendObservations.Snapshot()
				require.Equal(b, uint64(b.N*samples), snapshot.Load().Completed.Samples)
			})
		}
	}
}

// nativeHashdexAppend binds one format to the single writer's active head.
func (f *adapterObservationBench) nativeHashdexAppend(format string, input *nativeHashdexBenchInputs) func(int64) error {
	switch format {
	case "prometheus":
		return f.scrapeHashdexAppend(
			func() scrapeBenchHashdex { return cppbridge.NewPrometheusScraperHashdex() }, input.prometheusText,
		)
	case "openmetrics":
		return f.scrapeHashdexAppend(
			func() scrapeBenchHashdex { return cppbridge.NewOpenMetricsScraperHashdex() }, input.openMetrics,
		)
	default:
		return func(int64) error {
			return f.adapter.AppendSnappyProtobuf(f.ctx, &appendProtobuf{data: input.remoteWrite}, f.states[0], false)
		}
	}
}

// scrapeBenchHashdex is the common native text parser interface for the two scrape formats.
type scrapeBenchHashdex interface {
	cppbridge.ShardedData
	Parse([]byte, int64) (uint32, error)
}

// scrapeHashdexAppend decodes each scrape in a new hashdex backed by the writer's mutable scrape buffer.
func (f *adapterObservationBench) scrapeHashdexAppend(newHashdex func() scrapeBenchHashdex, input []byte) func(int64) error {
	buf := make([]byte, len(input))

	return func(ts int64) error {
		copy(buf, input)
		hashdex := newHashdex()
		if _, err := hashdex.Parse(buf, ts); err != nil {
			return err
		}
		_, err := f.adapter.AppendHashdex(f.ctx, hashdex, f.states[0], false)

		return err
	}
}
