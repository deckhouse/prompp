package scrape

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/config"
)

func TestManagerScrapePoolConfig(t *testing.T) {
	cfg := &config.ScrapeConfig{JobName: "node"}
	m := &Manager{scrapePools: map[string]*scrapePool{"node": {config: cfg}}}

	t.Run("returns the config of the pool", func(t *testing.T) {
		got, err := m.ScrapePoolConfig("node")

		require.NoError(t, err)
		require.Same(t, cfg, got)
	})

	t.Run("reports an unknown pool", func(t *testing.T) {
		_, err := m.ScrapePoolConfig("missing")

		require.EqualError(t, err, `scrape pool "missing" not found`)
	})
}
