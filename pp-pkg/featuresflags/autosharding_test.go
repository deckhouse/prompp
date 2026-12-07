package featuresflags

import (
	"bytes"
	"strings"
	"testing"

	"github.com/go-kit/log"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/pp-pkg/storage/autosharding"
)

// autoShardingFlagConfig records the applied configuration alongside an independent feature.
type autoShardingFlagConfig struct {
	noopFlagConfig
	configs []autosharding.Config
	newUI   bool
}

// EnableNewUI records unrelated feature delivery when auto-sharding is blocked.
// EnableNewUI records unrelated feature delivery when auto-sharding is blocked.
func (cfg *autoShardingFlagConfig) EnableNewUI() {
	cfg.newUI = true
}

// SetAutoSharding records each complete configuration applied by the feature parser.
// SetAutoSharding records each complete configuration applied by the feature parser.
func (cfg *autoShardingFlagConfig) SetAutoSharding(config autosharding.Config) { //nolint:gocritic // test
	cfg.configs = append(cfg.configs, config)
}

// AutoShardingFeaturesSuite checks env parsing through the actual feature application boundary.
type AutoShardingFeaturesSuite struct {
	suite.Suite
}

func TestAutoShardingFeaturesSuite(t *testing.T) {
	suite.Run(t, new(AutoShardingFeaturesSuite))
}

func (s *AutoShardingFeaturesSuite) TestReadPromPPFeaturesAutoSharding() {
	t := s.T()
	// Arrange
	for _, test := range []struct {
		name    string
		raw     string
		observe bool
		blocked bool
	}{
		{name: "default observe", observe: true},
		{name: "explicitly disabled", raw: "disable_auto_sharding_observe"},
		{name: "explicitly observe", raw: "disable_auto_sharding_observe=false", observe: true},
		{name: "production unsupported", raw: "enable_auto_sharding", blocked: true},
		{name: "retired enable flag", raw: "enable_auto_sharding_observe=false", blocked: true},
		{name: "unknown namespace", raw: "auto_sharding_unknown=1", blocked: true},
		{name: "bad boolean", raw: "disable_auto_sharding_observe=bad", blocked: true},
		{
			name: "bad disabled setting", raw: "disable_auto_sharding_observe,auto_sharding_sample_interval=bad",
			blocked: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(featuresEnv, test.raw+",enable_new_ui")
			t.Setenv(featuresDefaultEnv, "")
			cfg := new(autoShardingFlagConfig)
			var logs bytes.Buffer

			// Act
			ReadPromPPFeatures(log.NewLogfmtLogger(&logs), cfg, prometheus.NewRegistry())

			// Assert

			require.Len(t, cfg.configs, 1)
			require.Equal(t, test.observe, cfg.configs[0].Observe)
			require.True(t, cfg.newUI)
			if test.blocked {
				require.ErrorIs(t, cfg.configs[0].Err, autosharding.ErrPolicy)
				require.Contains(t, logs.String(), "state=blocked_config")
			} else {
				require.NoError(t, cfg.configs[0].Err)
				if test.observe {
					require.Contains(t, logs.String(), "state=observe")
				} else {
					require.Contains(t, logs.String(), "state=disabled")
				}
			}
			require.Contains(t, logs.String(), "level=info")
			require.Contains(t, logs.String(), "policy_version=observe-v1")
			require.Contains(t, logs.String(), "policy_epoch=1")
			require.NotContains(t, logs.String(), "Unknown PROMPP_FEATURES option.")
		})
	}
}

func (s *AutoShardingFeaturesSuite) TestReadPromPPFeaturesAutoShardingObserve() {
	t := s.T()
	// Arrange
	features := []string{
		"auto_sharding_sample_interval=1s",
		"auto_sharding_window_min_duration=10s",
		"auto_sharding_window_max_duration=30s",
		"auto_sharding_window_max_staleness=5s",
		"auto_sharding_window_min_calls=10",
		"auto_sharding_window_min_samples=100",
		"auto_sharding_min_query_calls=5",
		"auto_sharding_max_query_skew=1s",
		"auto_sharding_query_p95_budget=500ms",
		"auto_sharding_append_p95_budget=100ms",
		"auto_sharding_append_safety_p95_budget=1s",
		"auto_sharding_down_append_p95=50ms",
		"auto_sharding_wait_p95=10ms",
		"auto_sharding_down_wait_p95=5ms",
		"auto_sharding_pending_samples=100",
		"auto_sharding_down_pending_samples=0",
		"auto_sharding_up_windows=2",
		"auto_sharding_down_windows=3",
		"auto_sharding_min_reshard_interval=10m",
		"auto_sharding_backoff=20m",
		"auto_sharding_min_available_bytes=1000",
		"auto_sharding_max_rss_bytes=10000",
		"auto_sharding_min_free_fds=10",
		"auto_sharding_max_retained_heads=0",
	}
	t.Setenv(featuresEnv, strings.Join(features, ","))
	t.Setenv(featuresDefaultEnv, "")
	cfg := new(autoShardingFlagConfig)
	var logs bytes.Buffer

	// Act
	ReadPromPPFeatures(log.NewLogfmtLogger(&logs), cfg, prometheus.NewRegistry())

	// Assert

	require.Len(t, cfg.configs, 1)
	require.NoError(t, cfg.configs[0].Err)
	require.True(t, cfg.configs[0].Observe)
	require.Contains(t, logs.String(), "state=observe")
	require.Contains(t, logs.String(), "sample_interval=1s")
	require.Contains(t, logs.String(), "AppendP95:100ms")
	require.NotContains(t, logs.String(), "Unknown PROMPP_FEATURES option.")
}
