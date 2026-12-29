//go:build linux

package storage

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/stretchr/testify/require"
)

const (
	// observationExportInterval matches a common metrics scrape interval and the export cache TTL.
	observationExportInterval = 15 * time.Second
	// observationExportCPU identifies successful resource refreshes in encoded HTTP responses.
	observationExportCPU = `prompp_observer_resource{resource="process_cpu_seconds"} `
)

// observationExportReceipt records a complete HTTP scrape without writing logs during the measured interval.
type observationExportReceipt struct {
	StartedNanoseconds  int64   `json:"started_ns"`
	DurationNanoseconds int64   `json:"duration_ns"`
	Bytes               int     `json:"bytes"`
	ProcessCPUSeconds   float64 `json:"process_cpu_seconds"`
}

// adapterObservationExport owns one periodic HTTP scraper of the complete Adapter registry.
// The first cold scrape starts at the same barrier as append writers.
type adapterObservationExport struct {
	server   *httptest.Server
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
	receipts []observationExportReceipt
	err      error
}

// newAdapterObservationExport creates the actual HTTP endpoint before timing starts.
func newAdapterObservationExport(b *testing.B, registry *prometheus.Registry) *adapterObservationExport {
	b.Helper()
	exporter := &adapterObservationExport{
		server: httptest.NewServer(promhttp.HandlerFor(registry, promhttp.HandlerOpts{})),
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}
	exporter.server.Client().Timeout = 5 * time.Second
	b.Cleanup(exporter.server.Close)

	return exporter
}

// Report checks successful resource/append/query export and reports actual scrape and refresh counts.
func (e *adapterObservationExport) Report(b *testing.B) {
	b.Helper()
	require.NoError(b, e.err)
	require.NotEmpty(b, e.receipts, "no HTTP export occurred")
	refreshes := 0
	bytes := 0
	previous := -1.0

	for _, receipt := range e.receipts {
		bytes += receipt.Bytes

		if receipt.ProcessCPUSeconds != previous {
			refreshes++
			previous = receipt.ProcessCPUSeconds
		}
	}

	b.ReportMetric(float64(len(e.receipts)), "export-scrapes")
	b.ReportMetric(float64(refreshes), "export-refreshes")
	b.ReportMetric(float64(bytes), "export-bytes")
	record := struct {
		Iterations int                        `json:"iterations"`
		Interval   int64                      `json:"interval_ns"`
		Receipts   []observationExportReceipt `json:"receipts"`
	}{Iterations: b.N, Interval: int64(observationExportInterval), Receipts: e.receipts}
	data, err := json.Marshal(record)
	require.NoError(b, err)
	b.Logf("OBSERVER_EXPORT %s", data)
}

// Start schedules cold export and subsequent real-time scrapes alongside the append writers.
func (e *adapterObservationExport) Start(start <-chan struct{}) {
	go func() {
		defer close(e.done)
		<-start
		ticker := time.NewTicker(observationExportInterval)
		defer ticker.Stop()
		e.err = e.scrape()

		for e.err == nil {
			select {
			case <-e.stop:
				return
			case <-ticker.C:
				e.err = e.scrape()
			}
		}
	}()
}

// Stop stops scheduling and joins an already-started HTTP request before the timer ends.
func (e *adapterObservationExport) Stop() {
	e.stopOnce.Do(func() { close(e.stop) })
	<-e.done
}

// scrape consumes and checks a complete response, including real resource snapshot data.
func (e *adapterObservationExport) scrape() error {
	started := time.Now()
	response, err := e.server.Client().Get(e.server.URL + "/metrics")
	if err != nil {
		return err
	}

	body, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()

	if readErr != nil {
		return readErr
	}

	if closeErr != nil {
		return closeErr
	}

	text := string(body)

	if response.StatusCode != http.StatusOK || !strings.Contains(text, "\nprompp_observer_resources_valid 1\n") ||
		!strings.Contains(text, "\nprompp_head_append_operations_total{") ||
		!strings.Contains(text, "\nprompp_query_operations_total{") {
		return fmt.Errorf("incomplete metrics response: status=%d bytes=%d", response.StatusCode, len(body))
	}

	for line := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(line, observationExportCPU) {
			value, err := strconv.ParseFloat(strings.TrimPrefix(line, observationExportCPU), 64)
			if err != nil {
				return err
			}

			e.receipts = append(e.receipts, observationExportReceipt{
				StartedNanoseconds: started.UnixNano(), DurationNanoseconds: time.Since(started).Nanoseconds(),
				Bytes: len(body), ProcessCPUSeconds: value,
			})

			return nil
		}
	}

	return fmt.Errorf("resource CPU metric missing from HTTP export")
}

// BenchmarkAdapterObservationsExport measures the full Adapter under cold and periodic metrics export.
func BenchmarkAdapterObservationsExport(b *testing.B) {
	for _, samples := range []int{1, 1000} {
		for _, writers := range []int{1, 4} {
			b.Run(fmt.Sprintf("samples=%d/writers=%d", samples, writers), func(b *testing.B) {
				fixture := newAdapterObservationBench(b, samples, writers)
				fixture.adapter.enableObservations(fixture.registry)
				fixture.warmup(b)
				fixture.exporter = newAdapterObservationExport(b, fixture.registry)
				fixture.measure(b)
			})
		}
	}
}
