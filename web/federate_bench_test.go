package web

import (
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/go-kit/log"
	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/config"
	"github.com/prometheus/prometheus/model/histogram"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	ppadapter "github.com/prometheus/prometheus/pp-pkg/storage"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	ppstorage "github.com/prometheus/prometheus/pp/go/storage"
	"github.com/prometheus/prometheus/pp/go/storage/head/container"
	"github.com/prometheus/prometheus/pp/go/storage/head/head"
	"github.com/prometheus/prometheus/pp/go/storage/head/keeper"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
	"github.com/prometheus/prometheus/pp/go/storage/head/shard/wal"
	"github.com/prometheus/prometheus/pp/go/storage/storagetest"
	"github.com/prometheus/prometheus/storage"
	"github.com/prometheus/prometheus/tsdb"
)

const (
	// federationBenchSeries is the number of float series split across the Prom++ head shards.
	federationBenchSeries = 8192
	// federationBenchHistograms is the number of native histogram series in the on-disk fixture.
	federationBenchHistograms = 128
	// federationBenchWorkers is the fixed maximum number of concurrent requests in the parallel cases.
	federationBenchWorkers = 4
	// federationBenchLatencyWindow bounds the number of recent latency samples per parallel worker.
	federationBenchLatencyWindow = 2048
	// federationBenchNow is the fixed request time, in Unix milliseconds.
	federationBenchNow = 3_600_000
	// federationBenchScrapeInterval is the distance between successive head samples.
	federationBenchScrapeInterval = 15 * time.Second
	// federationBenchFresh is the usual timestamp of the latest sample in a fresh head series.
	federationBenchFresh = federationBenchNow - int64(federationBenchScrapeInterval/time.Millisecond)
	// federationBenchLookback is the lookback window used by the federation handler.
	federationBenchLookback = 5 * time.Minute
	// federationBenchClusterLabel is supplied by the handler rather than stored with each series.
	federationBenchClusterLabel = "cluster"
	// federationBenchIDLabel identifies rows for the response probe independently of response order.
	federationBenchIDLabel = "target_id"
	// federationBenchCluster is the value of the external cluster label added by the handler.
	federationBenchCluster = "federation-bench"
)

// federationBenchWriter measures the first nonempty body write and counts bytes without retaining them.
type federationBenchWriter struct {
	header     http.Header
	start      time.Time
	firstWrite time.Duration
	bytes      int
	status     int
}

// Header returns the headers for one federation response.
func (w *federationBenchWriter) Header() http.Header {
	return w.header
}

// Write observes body writes, not header writes or network activity.
func (w *federationBenchWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}

	if len(p) > 0 && w.bytes == 0 {
		w.firstWrite = time.Since(w.start)
	}

	w.bytes += len(p)

	return len(p), nil
}

// WriteHeader observes explicit response status codes without counting them as body writes.
func (w *federationBenchWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

// federationBenchTimings accumulates request-local durations without synchronization between workers.
type federationBenchTimings struct {
	firstWrite time.Duration
	request    time.Duration
	samples    []time.Duration
	count      int
}

func (t *federationBenchTimings) measure(
	b *testing.B,
	h *Handler,
	template *http.Request,
	wantBytes int,
) {
	req := *template // ParseForm mutates only the request copy; the template header and URL are read-only.
	w := federationBenchWriter{header: make(http.Header), start: time.Now()}
	h.federation(&w, &req)
	elapsed := time.Since(w.start)

	if w.status != http.StatusOK || w.bytes != wantBytes {
		b.Errorf(
			"federation wrote %d bytes with status %d, want %d bytes with status 200",
			w.bytes,
			w.status,
			wantBytes,
		)

		return
	}

	t.firstWrite += w.firstWrite
	t.request += elapsed

	if len(t.samples) > 0 {
		t.samples[t.count%len(t.samples)] = elapsed
	}

	t.count++
}

// BenchmarkHeadFederation measures the actual federation handler with a multi-shard Prom++ head and a
// read-only TSDB block containing only native histograms. first-write-ns/op is not network TTFB.
// Parallel cases report p99 over the latest bounded window of requests on each worker.
// To measure peak RSS on Linux, use GNU time on the compiled test binary, running exactly one leaf
// benchmark per process with a fixed iteration count. RSS includes fixture construction and the untimed probes.
func BenchmarkHeadFederation(b *testing.B) {
	h := newFederationBenchHandler(b)

	for _, matcher := range []struct {
		name      string
		selectors []string
	}{
		{name: "wide", selectors: []string{`{job=~"federate-.+"}`}},
		{
			name: "overlap",
			selectors: []string{
				`{job=~"federate-left|federate-shared"}`,
				`{job=~"federate-right|federate-shared"}`,
			},
		},
	} {
		query := url.Values{"match[]": matcher.selectors}

		for _, format := range []struct {
			name string
			kind expfmt.FormatType
		}{
			{name: "text", kind: expfmt.TypeTextPlain},
			{name: "protobuf", kind: expfmt.TypeProtoDelim},
		} {
			for _, mode := range []string{"serial", "parallel-4"} {
				b.Run(matcher.name+"/"+format.name+"/"+mode, func(b *testing.B) {
					req := httptest.NewRequestWithContext(b.Context(), http.MethodGet, "/federate?"+query.Encode(), nil)
					req.Header.Set("Accept", string(expfmt.NewFormat(format.kind)))
					wantBytes := checkFederationBenchResponse(b, h, req, format.kind)
					b.ReportAllocs()
					b.SetBytes(int64(wantBytes))

					if mode == "serial" {
						var timings federationBenchTimings
						for b.Loop() {
							timings.measure(b, h, req, wantBytes)
						}

						reportFederationBenchTimings(b, []federationBenchTimings{timings})
					} else {
						measureParallelFederationBench(b, h, req, wantBytes)
					}

					require.Equal(b, wantBytes, checkFederationBenchResponse(b, h, req, format.kind))
				})
			}
		}
	}
}

func checkFederationBenchResponse(b *testing.B, h *Handler, req *http.Request, kind expfmt.FormatType) int {
	b.Helper()

	w := httptest.NewRecorder()
	probe := *req
	h.federation(w, &probe)

	require.Equal(b, http.StatusOK, w.Code)
	format := expfmt.ResponseFormat(w.Header())
	require.Equal(b, kind, format.FormatType())

	dec := expfmt.NewDecoder(w.Body, format)
	bodyBytes := w.Body.Len()
	seen := make([]bool, federationBenchSeries+federationBenchHistograms)
	families := map[string]dto.MetricType{}

	for {
		var family dto.MetricFamily
		err := dec.Decode(&family)

		if errors.Is(err, io.EOF) {
			break
		}

		require.NoError(b, err)
		name := family.GetName()
		require.NotContains(b, families, name, "family split across multiple messages")
		families[name] = family.GetType()

		for _, metric := range family.Metric {
			metricLabels := make(map[string]string, len(metric.Label))
			for _, pair := range metric.Label {
				metricLabels[pair.GetName()] = pair.GetValue()
			}

			require.Len(b, metricLabels, len(metric.Label), "duplicate label in %s", name)
			id, err := strconv.Atoi(metricLabels[federationBenchIDLabel])
			require.NoError(b, err)
			require.Truef(b, 0 <= id && id < len(seen), "unexpected target_id %d", id)
			require.Falsef(b, seen[id], "duplicate target_id %d (overlapping selectors must deduplicate)", id)
			seen[id] = true

			seriesLabels, metricType := federationBenchLabels(id)
			wantLabels := seriesLabels.Map()
			require.Equal(b, wantLabels[labels.MetricName], name)
			require.Equal(b, metricType, family.GetType(), "family %s", name)
			delete(wantLabels, labels.MetricName)
			wantLabels[federationBenchClusterLabel] = federationBenchCluster
			require.Equal(b, wantLabels, metricLabels)

			if id < federationBenchSeries {
				require.Equal(b, federationBenchSampleTime(id), metric.GetTimestampMs())
				require.NotNil(b, metric.Untyped)
				require.Equal(b, float64(id), metric.Untyped.GetValue())
			} else {
				checkFederationBenchHistogram(b, id, metric)
			}
		}
	}

	for id, present := range seen {
		want := id%11 > 1
		if id >= federationBenchSeries {
			want = kind == expfmt.TypeProtoDelim
		}

		require.Equalf(b, want, present, "target_id %d: stale, out-of-window and text histogram rows must be absent", id)
	}

	wantFamilies := 3
	if kind == expfmt.TypeProtoDelim {
		wantFamilies += 2
	}

	require.Len(b, families, wantFamilies)

	return bodyBytes
}

func checkFederationBenchHistogram(b *testing.B, id int, metric *dto.Metric) {
	b.Helper()

	require.EqualValues(b, federationBenchNow, metric.GetTimestampMs())
	h := metric.Histogram
	require.NotNil(b, h)
	require.EqualValues(b, 6, h.GetSampleCountFloat())
	require.Equal(b, federationBenchHistogramSum(id), h.GetSampleSum())
	require.EqualValues(b, 1, h.GetSchema())
	require.Equal(b, 0.001, h.GetZeroThreshold())
	require.EqualValues(b, 1, h.GetZeroCountFloat())
	require.Equal(b, []float64{2, 3}, h.PositiveCount)
	require.Len(b, h.PositiveSpan, 1)
	require.EqualValues(b, 0, h.PositiveSpan[0].GetOffset())
	require.EqualValues(b, 2, h.PositiveSpan[0].GetLength())
	require.Empty(b, h.NegativeSpan)
	require.Empty(b, h.NegativeCount)
}

func federationBenchHistogramSum(id int) float64 {
	return 5 + float64(id%8)/16
}

func federationBenchLabels(id int) (labels.Labels, dto.MetricType) {
	var name string
	typ := dto.MetricType_UNTYPED

	switch {
	case id < federationBenchSeries:
		name = [...]string{"federate_bench_cpu", "federate_bench_memory", "federate_bench_io"}[id%3]
	case id%2 == 0:
		name = "federate_bench_latency"
		typ = dto.MetricType_HISTOGRAM
	default:
		name = "federate_bench_distribution"
		typ = dto.MetricType_GAUGE_HISTOGRAM
	}

	return labels.FromStrings(
		labels.MetricName, name,
		federationBenchIDLabel, strconv.Itoa(id),
		"instance", "host-"+strconv.Itoa(id)+".example.net:9100",
		"job", [...]string{"federate-left", "federate-shared", "federate-right"}[(id/3)%3],
		"namespace", "monitoring",
		"region", "region-"+strconv.Itoa(id%8),
		"service", "prometheus-node-exporter",
		"pod", "node-exporter-"+strconv.Itoa(id),
	), typ
}

func federationBenchSampleTime(id int) int64 {
	switch id % 11 {
	case 1:
		return federationBenchNow - federationBenchLookback.Milliseconds() - 1
	case 2:
		return federationBenchNow
	default:
		return federationBenchFresh
	}
}

func measureParallelFederationBench(b *testing.B, h *Handler, req *http.Request, wantBytes int) {
	n := b.N
	workers := min(federationBenchWorkers, n)
	timings := make([]federationBenchTimings, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup

	for i := range timings {
		stats := &timings[i]
		stats.samples = make([]time.Duration, min(federationBenchLatencyWindow, (n-1-i)/workers+1))

		wg.Go(func() {
			<-start

			for j := i; j < n; j += workers {
				stats.measure(b, h, req, wantBytes)
			}
		})
	}

	b.ResetTimer()
	close(start)
	wg.Wait()
	b.StopTimer()

	reportFederationBenchTimings(b, timings)
}

func newFederationBenchHandler(b *testing.B) *Handler {
	b.Helper()

	const shardCount = 4
	shards := make([]*shard.Shard, shardCount)

	for shardID := range shards {
		lss, ds := shard.NewLSS(), shard.NewDataStorage(false, false)
		series := make([]storagetest.TimeSeries, 0, federationBenchSeries/shardCount)

		for id := shardID; id < federationBenchSeries; id += shardCount {
			seriesLabels, _ := federationBenchLabels(id)
			current := cppbridge.Sample{Timestamp: federationBenchSampleTime(id), Value: float64(id)}
			previous := cppbridge.Sample{
				Timestamp: current.Timestamp - federationBenchScrapeInterval.Milliseconds(),
				Value:     float64(-id - 1),
			}

			if id%11 == 0 {
				current.Value = math.Float64frombits(value.StaleNaN)
			}

			series = append(series, storagetest.TimeSeries{
				Labels:  seriesLabels,
				Samples: []cppbridge.Sample{previous, current},
			})
		}

		storagetest.MustAppendTimeSeriesToLSSAndDataStorage(lss, ds, series...)
		shards[shardID] = shard.NewShard(lss, ds, nil, nil, wal.NewNoopWal(), uint16(shardID)) // #nosec G115 -- four shards.
	}

	h := head.NewHead(federationBenchCluster, shards, shard.NewPerGoroutineShard[wal.NoopWal], nil, 0, nil)
	proxy := ppstorage.NewProxy(
		container.NewWeighted(h, container.DefaultBackPressure),
		keeper.NewKeeper[ppstorage.Head, *ppstorage.Head](0, nil),
		func(*ppstorage.Head) error { return nil },
	)
	b.Cleanup(func() { require.NoError(b, proxy.Close()) })

	cfg := &config.Config{
		GlobalConfig: config.GlobalConfig{
			ScrapeInterval: model.Duration(federationBenchScrapeInterval),
			ExternalLabels: labels.FromStrings(federationBenchClusterLabel, federationBenchCluster),
		},
	}
	adapter := ppadapter.NewAdapter(
		clockwork.NewRealClock(),
		proxy,
		nil,
		&ppadapter.AdapterOptions{},
		nil,
		prometheus.NewRegistry(),
	)
	b.Cleanup(func() { require.NoError(b, adapter.Close()) })
	require.NoError(b, adapter.ApplyConfig(cfg))

	logger := log.NewNopLogger()
	disk := newFederationBenchHistogramStorage(b, logger)

	return &Handler{
		logger:        logger,
		storage:       storage.NewFanout(logger, adapter, disk),
		lookbackDelta: federationBenchLookback,
		now:           func() model.Time { return federationBenchNow },
		config:        cfg,
	}
}

func newFederationBenchHistogramStorage(b *testing.B, logger log.Logger) *tsdb.DB {
	b.Helper()

	// The Prom++ appender's AppendHistogram is a no-op, and cppbridge.Sample has only a float value.
	// Flush actual histogram chunks to disk so the block is the sole source of histogram rows.
	ctx, dir := b.Context(), b.TempDir()
	writer, err := tsdb.NewBlockWriter(logger, dir, tsdb.DefaultBlockDuration)
	require.NoError(b, err)

	defer func() { require.NoError(b, writer.Close()) }()

	app := writer.Appender(ctx)
	for id := federationBenchSeries; id < federationBenchSeries+federationBenchHistograms; id++ {
		seriesLabels, typ := federationBenchLabels(id)
		sample := &histogram.Histogram{
			Count:           6,
			Sum:             federationBenchHistogramSum(id),
			Schema:          1,
			ZeroThreshold:   0.001,
			ZeroCount:       1,
			PositiveSpans:   []histogram.Span{{Offset: 0, Length: 2}},
			PositiveBuckets: []int64{2, 1},
		}

		if typ == dto.MetricType_GAUGE_HISTOGRAM {
			sample.CounterResetHint = histogram.GaugeType
		}

		_, err = app.AppendHistogram(0, seriesLabels, federationBenchNow, sample, nil)
		require.NoError(b, err)
	}

	require.NoError(b, app.Commit())
	_, err = writer.Flush(ctx)
	require.NoError(b, err)

	opts := tsdb.DefaultOptions()
	opts.WALSegmentSize = -1
	db, err := tsdb.Open(dir, logger, nil, opts, nil)
	require.NoError(b, err)
	db.DisableCompactions()
	b.Cleanup(func() { require.NoError(b, db.Close()) })

	return db
}

func reportFederationBenchTimings(b *testing.B, timings []federationBenchTimings) {
	var firstWrite, request time.Duration
	var count int
	var samples []time.Duration

	for _, stats := range timings {
		firstWrite += stats.firstWrite
		request += stats.request
		count += stats.count
		samples = append(samples, stats.samples[:min(len(stats.samples), stats.count)]...)
	}

	require.Equal(b, b.N, count)
	b.ReportMetric(float64(firstWrite)/float64(count), "first-write-ns/op")
	b.ReportMetric(float64(request)/float64(count), "request-ns/op")

	if len(samples) > 0 {
		slices.Sort(samples)
		b.ReportMetric(float64(samples[len(samples)-1-len(samples)/100]), "request-p99-ns")
	}
}
