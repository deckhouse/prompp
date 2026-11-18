package autosharding

import (
	"maps"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

const (
	// configTestEnableObserve names the observation-mode feature key used by parsing tests.
	configTestEnableObserve = "enable_auto_sharding_observe"
	// configTestEnableAutoSharding names the production-mode feature key used by parsing tests.
	configTestEnableAutoSharding = "enable_auto_sharding"
	// configTestSampleInterval names the observation cadence feature key used by parsing tests.
	configTestSampleInterval = "auto_sharding_sample_interval"
	// configTestMinShards names the lower shard bound feature key used by parsing tests.
	configTestMinShards = "auto_sharding_min_shards"
	// configTestMaxShards names the upper shard bound feature key used by parsing tests.
	configTestMaxShards = "auto_sharding_max_shards"
	// configTestDownPendingSamples names the downscale queue limit feature key used by parsing tests.
	configTestDownPendingSamples = "auto_sharding_down_pending_samples"
	// configTestMaxRetainedHeads names the retained-head limit feature key used by parsing tests.
	configTestMaxRetainedHeads = "auto_sharding_max_retained_heads"
	// configTestQueryIdlePolicy names the query-idle policy feature key used by parsing tests.
	configTestQueryIdlePolicy = "auto_sharding_query_idle_policy"
	// configTestConvergenceDownBudget names the downscale convergence budget key used by parsing tests.
	configTestConvergenceDownBudget = "auto_sharding_convergence_down_budget"
	// configTestMaxQueryRegressionPct names the query regression limit key used by parsing tests.
	configTestMaxQueryRegressionPct = "auto_sharding_max_query_regression_pct"
	// configTestAppendP95Budget supplies the append latency budget used by parsing tests.
	configTestAppendP95Budget = "100ms"
	// configTestEnabled explicitly enables a feature in parsing tests.
	configTestEnabled = "true"
	// configTestDisabled explicitly disables a feature in parsing tests.
	configTestDisabled = "false"
	// configTestInvalidValue supplies malformed input for typed configuration fields.
	configTestInvalidValue = "bad"
)

// ConfigSuite checks the complete public feature configuration boundary.
type ConfigSuite struct {
	suite.Suite
}

func TestConfigSuite(t *testing.T) {
	suite.Run(t, new(ConfigSuite))
}

func (s *ConfigSuite) TestNewConfigValidation() {
	t := s.T()
	// Arrange
	valid := ParseConfig(explicitConfigFeatures())

	// Act
	cfg := NewConfig(&valid.Policy, valid.Interval)

	// Assert
	require.NoError(t, cfg.Err)
	require.True(t, cfg.Observe)
	require.ErrorIs(t, NewConfig(&Policy{}, valid.Interval).Err, ErrPolicy)
	require.ErrorIs(t, NewConfig(&valid.Policy, 0).Err, ErrPolicy)
}

func (s *ConfigSuite) TestParseConfigDefaultsAndIdlePolicy() {
	t := s.T()
	// Arrange
	features := explicitConfigFeatures()
	delete(features, configTestMinShards)
	delete(features, configTestMaxShards)
	features[configTestQueryIdlePolicy] = "absolute_budget"

	// Act

	cfg := ParseConfig(features)

	// Assert

	require.NoError(t, cfg.Err)
	require.Equal(t, uint16(1), cfg.Policy.MinShards)
	require.Equal(t, uint16(min(65535, max(1, runtime.GOMAXPROCS(0)))), cfg.Policy.MaxShards)
	require.True(t, cfg.Policy.AllowQueryIdle)
}

func (s *ConfigSuite) TestParseConfigDisabled() {
	t := s.T()
	// Arrange
	for _, features := range []map[string]string{
		nil,
		{},
		{"unrelated": "invalid"},
		{configTestEnableObserve: configTestDisabled},
		{configTestEnableAutoSharding: configTestDisabled},
		{"auto_sharding_append_p95_budget": configTestAppendP95Budget},
	} {
		// Act
		cfg := ParseConfig(features)

		// Assert
		require.NoError(t, cfg.Err)
		require.False(t, cfg.Observe)
	}
	require.Equal(t, Config{}, ParseConfig(nil))
}

func (s *ConfigSuite) TestParseConfigExplicitPolicy() {
	t := s.T()
	// Arrange
	features := explicitConfigFeatures()

	// Act
	cfg := ParseConfig(features)

	// Assert

	require.NoError(t, cfg.Err)
	require.True(t, cfg.Observe)
	require.Equal(t, time.Second, cfg.Interval)
	require.Equal(t, uint16(1), cfg.Policy.MinShards)
	require.Equal(t, uint16(16), cfg.Policy.MaxShards)
	require.Equal(t, 10*time.Second, cfg.Policy.Window.MinDuration)
	require.Equal(t, 30*time.Second, cfg.Policy.Window.MaxDuration)
	require.Equal(t, 5*time.Second, cfg.Policy.Window.MaxStaleness)
	require.Equal(t, uint64(10), cfg.Policy.Window.MinCalls)
	require.Equal(t, uint64(100), cfg.Policy.Window.MinSamples)
	require.Equal(t, uint64(5), cfg.Policy.MinQueryCalls)
	require.Equal(t, time.Second, cfg.Policy.MaxQuerySkew)
	require.Equal(t, 500*time.Millisecond, cfg.Policy.QueryP95)
	require.Equal(t, 100*time.Millisecond, cfg.Policy.AppendP95)
	require.Equal(t, time.Second, cfg.Policy.AppendSafetyP95)
	require.Equal(t, 50*time.Millisecond, cfg.Policy.DownAppendP95)
	require.Equal(t, 10*time.Millisecond, cfg.Policy.WaitP95)
	require.Equal(t, 5*time.Millisecond, cfg.Policy.DownWaitP95)
	require.Equal(t, uint64(100), cfg.Policy.PendingSamples)
	require.Zero(t, cfg.Policy.DownPendingSamples)
	require.Equal(t, uint32(2), cfg.Policy.UpWindows)
	require.Equal(t, uint32(3), cfg.Policy.DownWindows)
	require.Equal(t, 10*time.Minute, cfg.Policy.MinReshardInterval)
	require.Equal(t, 20*time.Minute, cfg.Policy.Backoff)
	require.Equal(t, uint64(1000), cfg.Policy.MinAvailableBytes)
	require.Equal(t, uint64(10000), cfg.Policy.MaxRSSBytes)
	require.Equal(t, uint64(10), cfg.Policy.MinFreeFDs)
	require.Zero(t, cfg.Policy.MaxRetainedHeads)
	require.False(t, cfg.Policy.AllowQueryIdle)
}

func (s *ConfigSuite) TestParseConfigInvalidDisabledSettings() {
	t := s.T()
	// Arrange
	for _, features := range []map[string]string{
		{configTestEnableAutoSharding: ""},
		{configTestEnableAutoSharding: configTestEnabled},
		{configTestEnableObserve: configTestInvalidValue},
		{configTestEnableObserve: configTestDisabled, configTestSampleInterval: configTestInvalidValue},
		{configTestMaxShards: "65536"},
		{configTestDownPendingSamples: "-1"},
		{configTestMaxRetainedHeads: "-1"},
		{configTestQueryIdlePolicy: "unknown"},
		{"auto_sharding_max_observe_append_p95_regression_pct": "NaN"},
		{configTestConvergenceDownBudget: "-1m"},
		{"auto_sharding_unknown": "1"},
	} {
		// Act
		cfg := ParseConfig(features)

		// Assert
		require.ErrorIs(t, cfg.Err, ErrPolicy)
	}
}

func (s *ConfigSuite) TestParseConfigInvalidSettings() {
	t := s.T()
	// Arrange
	for _, test := range []struct {
		name  string
		key   string
		value string
	}{
		{"bad boolean", configTestEnableObserve, "maybe"},
		{"bad production boolean", configTestEnableAutoSharding, "maybe"},
		{"conflicting modes", configTestEnableAutoSharding, configTestEnabled},
		{"bad duration", configTestSampleInterval, "later"},
		{"zero duration", configTestSampleInterval, "0s"},
		{"cadence exceeds window", configTestSampleInterval, "1m"},
		{"negative duration", "auto_sharding_backoff", "-1s"},
		{"overflow duration", "auto_sharding_window_min_duration", "1000000000000000h"},
		{"uint16 overflow", configTestMaxShards, "65536"},
		{"zero shards", configTestMinShards, "0"},
		{"negative shards", configTestMinShards, "-1"},
		{"reversed bounds", configTestMinShards, "17"},
		{"uint32 overflow", "auto_sharding_up_windows", "4294967296"},
		{"uint64 overflow", "auto_sharding_min_free_fds", "18446744073709551616"},
		{"negative count", "auto_sharding_pending_samples", "-1"},
		{"zero count", "auto_sharding_window_min_calls", "0"},
		{"negative retained", configTestMaxRetainedHeads, "-1"},
		{"retained overflow", configTestMaxRetainedHeads, "18446744073709551616"},
		{"negative percentage", configTestMaxQueryRegressionPct, "-1"},
		{"NaN percentage", configTestMaxQueryRegressionPct, "NaN"},
		{"infinite percentage", "auto_sharding_max_total_regret_pct", "+Inf"},
		{"invalid percentage", "auto_sharding_max_stationary_regret_pct", configTestInvalidValue},
		{"bad convergence", "auto_sharding_convergence_up_budget", configTestInvalidValue},
		{"zero convergence", configTestConvergenceDownBudget, "0s"},
		{"bad idle policy", configTestQueryIdlePolicy, "ignore"},
		{"unknown namespace key", "auto_sharding_typo", "1"},
		{"incompatible safety", "auto_sharding_append_safety_p95_budget", "1ms"},
		{"incompatible downscale", "auto_sharding_down_append_p95", configTestAppendP95Budget},
		{"incompatible query skew", "auto_sharding_max_query_skew", "6s"},
		{"incompatible confirmations", "auto_sharding_down_windows", "1"},
		{"incompatible pending", configTestDownPendingSamples, "100"},
		{"incompatible window", "auto_sharding_window_max_duration", "1s"},
	} {
		t.Run(test.name, func(t *testing.T) {
			features := explicitConfigFeatures()
			features[test.key] = test.value

			// Act

			cfg := ParseConfig(features)

			// Assert

			require.ErrorIs(t, cfg.Err, ErrPolicy)
			if test.key != configTestEnableObserve {
				require.True(t, cfg.Observe)
			}
		})
	}
}

func (s *ConfigSuite) TestParseConfigNumericBoundaries() {
	t := s.T()
	// Arrange
	features := explicitConfigFeatures()
	features[configTestMinShards] = "65535"
	features[configTestMaxShards] = "65535"
	features[configTestDownPendingSamples] = "99"
	features[configTestMaxRetainedHeads] = "2"

	// Act

	cfg := ParseConfig(features)

	// Assert

	require.NoError(t, cfg.Err)
	require.Equal(t, uint16(65535), cfg.Policy.MaxShards)
	require.Equal(t, uint64(99), cfg.Policy.DownPendingSamples)
	require.Equal(t, 2, cfg.Policy.MaxRetainedHeads)
}

func (s *ConfigSuite) TestParseConfigOptionalAcceptanceLimits() {
	t := s.T()
	// Arrange
	features := explicitConfigFeatures()
	maps.Copy(features, map[string]string{
		configTestMaxQueryRegressionPct:                       "0",
		"auto_sharding_max_stationary_regret_pct":             "5.5",
		"auto_sharding_max_total_regret_pct":                  "10",
		"auto_sharding_max_observe_append_p95_regression_pct": "1",
		"auto_sharding_convergence_up_budget":                 "10m",
		configTestConvergenceDownBudget:                       "1h",
		configTestQueryIdlePolicy:                             "hold",
		configTestEnableObserve:                               configTestEnabled,
		configTestEnableAutoSharding:                          configTestDisabled,
		"unrelated":                                           "invalid",
	})

	// Act

	cfg := ParseConfig(features)

	// Assert

	require.NoError(t, cfg.Err)
	require.True(t, cfg.Observe)
	require.False(t, cfg.Policy.AllowQueryIdle)
}

func (s *ConfigSuite) TestParseConfigRequiresExplicitCoreSettings() {
	t := s.T()
	// Arrange
	for key := range explicitConfigFeatures() {
		if key == configTestEnableObserve || key == configTestMinShards || key == configTestMaxShards {
			continue
		}
		t.Run(key, func(t *testing.T) {
			features := explicitConfigFeatures()
			delete(features, key)

			// Act

			cfg := ParseConfig(features)

			// Assert

			require.True(t, cfg.Observe)
			require.ErrorIs(t, cfg.Err, ErrPolicy)
			require.ErrorContains(t, cfg.Err, "missing "+key)
		})
	}
}

// explicitConfigFeatures supplies explicit synthetic settings for parsing contracts.
func explicitConfigFeatures() map[string]string {
	return map[string]string{
		configTestEnableObserve:                  "",
		configTestMinShards:                      "1",
		configTestMaxShards:                      "16",
		configTestSampleInterval:                 "1s",
		"auto_sharding_window_min_duration":      "10s",
		"auto_sharding_window_max_duration":      "30s",
		"auto_sharding_window_max_staleness":     "5s",
		"auto_sharding_window_min_calls":         "10",
		"auto_sharding_window_min_samples":       "100",
		"auto_sharding_min_query_calls":          "5",
		"auto_sharding_max_query_skew":           "1s",
		"auto_sharding_query_p95_budget":         "500ms",
		"auto_sharding_append_p95_budget":        configTestAppendP95Budget,
		"auto_sharding_append_safety_p95_budget": "1s",
		"auto_sharding_down_append_p95":          "50ms",
		"auto_sharding_wait_p95":                 "10ms",
		"auto_sharding_down_wait_p95":            "5ms",
		"auto_sharding_pending_samples":          "100",
		configTestDownPendingSamples:             "0",
		"auto_sharding_up_windows":               "2",
		"auto_sharding_down_windows":             "3",
		"auto_sharding_min_reshard_interval":     "10m",
		"auto_sharding_backoff":                  "20m",
		"auto_sharding_min_available_bytes":      "1000",
		"auto_sharding_max_rss_bytes":            "10000",
		"auto_sharding_min_free_fds":             "10",
		configTestMaxRetainedHeads:               "0",
	}
}
