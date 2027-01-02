package scrape

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp/go/cppbridge"
)

type observingScrapeAdapter struct {
	Adapter
	t *testing.T
	// Observe the release through the Go wrapper only. No native pointers
	// or borrowed metadata strings may survive AppendHashdex.
	observed ScraperHashdex
}

func (a *observingScrapeAdapter) AppendHashdex(
	ctx context.Context, data cppbridge.ShardedData, _ *cppbridge.StateV2, _ bool,
) (cppbridge.RelabelerStats, error) {
	a.observed = data.(ScraperHashdex)
	// Collection in the middle of a slow append must not reclaim the parser.
	runtime.GC()
	found := false
	data.RangeMetadata(func(md cppbridge.WALScraperHashdexMetadata) bool {
		found = found || (md.MetricName == "test_metric" && md.Text == "help text")
		return true
	})
	require.True(a.t, found)
	return cppbridge.RelabelerStats{}, ctx.Err()
}

func TestScraperHashdexLifetime(t *testing.T) {
	for _, format := range []struct{ media, suffix string }{
		{"text/plain; version=0.0.4", ""},
		{"application/openmetrics-text; version=1.0.0", "# EOF\n"},
	} {
		t.Run(format.media, func(t *testing.T) {
			for _, canceled := range []bool{false, true} {
				adapter := &observingScrapeAdapter{t: t}
				ctx, cancel := context.WithCancel(context.Background())
				if canceled {
					cancel()
				}
				sl := scrapeLoop{
					adapter:     adapter,
					appenderCtx: ctx,
					cache:       newScrapeCache(nil),
					state:       cppbridge.NewStateV2WithoutLock(),
				}
				body := []byte("# HELP test_metric help text\n# TYPE test_metric gauge\ntest_metric 1\n" + format.suffix)
				_, _, err := sl.appendCpp(body, format.media, time.Unix(1234, 0))
				cancel()
				if canceled {
					require.ErrorIs(t, err, context.Canceled)
				} else {
					require.NoError(t, err)
				}
				require.NotNil(t, adapter.observed)
				_, err = adapter.observed.Parse(nil, cppbridge.NullTimestamp)
				require.ErrorIs(t, err, cppbridge.ErrScraperHashdexClosed)
				// Emulate the caller recycling its HTTP buffer. Metadata has
				// to remain usable after both the parser and body are gone.
				clear(body)
				runtime.GC()
				md, ok := sl.cache.GetMetadata("test_metric")
				require.True(t, ok)
				require.Equal(t, "help text", md.Help)
			}
		})
	}
}
