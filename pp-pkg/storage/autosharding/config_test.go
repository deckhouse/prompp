package autosharding

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

const (
	// configTestDisableObserve names the public opt-out key.
	configTestDisableObserve = "disable_auto_sharding_observe"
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
	require.False(t, cfg.Policy.AllowSparseQueries)

	features[configTestQueryIdlePolicy] = "hold"
	cfg = ParseConfig(features)
	require.NoError(t, cfg.Err)
	require.False(t, cfg.Policy.AllowQueryIdle)
	require.False(t, cfg.Policy.AllowSparseQueries)
}

func (s *ConfigSuite) TestParseAppendDrivenWithoutEnablingProduction() {
	t := s.T()
	features := explicitConfigFeatures()
	features[configTestQueryIdlePolicy] = "append_driven"

	cfg := ParseConfig(features)
	require.NoError(t, cfg.Err)
	require.True(t, cfg.Policy.AllowSparseQueries)
	require.False(t, cfg.Policy.AllowQueryIdle)

	features[configTestEnableAutoSharding] = ""
	require.ErrorIs(t, ParseConfig(features).Err, ErrPolicy)
}

func (s *ConfigSuite) TestEstimateProfileRequiresValidMeasuredBudgets() {
	t := s.T()
	features := make(map[string]string)
	cfg := ParseConfig(nil)
	require.NoError(t, cfg.Err)
	f := newCoreFixture(t)
	f.policy = cfg.Policy
	profile := observerTestEstimateProfile(f)
	path := filepath.Join(t.TempDir(), "estimate.json")
	features[estimateProfileKey] = path

	store := func() {
		t.Helper()
		data, err := json.Marshal(profile)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, data, 0o600))
	}

	store()
	require.NoError(t, ParseConfig(features).Err)
	profile.WaitP95++
	store()
	require.ErrorIs(t, ParseConfig(features).Err, ErrPolicy)

	features[configTestDisableObserve] = ""
	disabled := ParseConfig(features)
	require.NoError(t, disabled.Err)
	require.False(t, disabled.Observe)
}

func (s *ConfigSuite) TestParseConfigRejectsStandOnlySettings() {
	cfg := ParseConfig(map[string]string{
		"auto_sharding_acceptance_manifest": "trial.json",
		"auto_sharding_acceptance_profile":  "controlled-scrape",
	})
	s.Require().ErrorIs(cfg.Err, ErrPolicy)
	s.False(cfg.Observe)
}

func (s *ConfigSuite) TestParseConfigDisabled() {
	t := s.T()
	for _, features := range []map[string]string{
		{configTestDisableObserve: ""},
		{configTestDisableObserve: configTestEnabled, configTestSampleInterval: "5s"},
	} {
		cfg := ParseConfig(features)
		require.NoError(t, cfg.Err)
		require.False(t, cfg.Observe)
	}
}

func (s *ConfigSuite) TestParseConfigRejectsRemovedShadowFlags() {
	for _, key := range []string{"auto_sharding_shadow_instant_adjacent", "auto_sharding_shadow_sparse_range"} {
		s.Run(key, func() {
			// Arrange
			features := map[string]string{key: configTestEnabled}

			// Act
			cfg := ParseConfig(features)

			// Assert
			s.Require().ErrorIs(cfg.Err, ErrPolicy)
			s.False(cfg.Observe)
		})
	}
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

func (s *ConfigSuite) TestParseConfigRejectsInvalidSettingsWithOrWithoutOptOut() {
	t := s.T()
	// Arrange
	for _, features := range []map[string]string{
		{configTestEnableAutoSharding: ""},
		{configTestEnableAutoSharding: configTestEnabled},
		{configTestDisableObserve: configTestInvalidValue},
		{configTestDisableObserve: configTestEnabled, configTestSampleInterval: configTestInvalidValue},
		{configTestMaxShards: "65536"},
		{configTestDownPendingSamples: "-1"},
		{configTestMaxRetainedHeads: "-1"},
		{configTestQueryIdlePolicy: "unknown"},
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
		{"bad boolean", configTestDisableObserve, "maybe"},
		{"bad production boolean", configTestEnableAutoSharding, "maybe"},
		{"unsupported production mode", configTestEnableAutoSharding, configTestEnabled},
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

func (s *ConfigSuite) TestParseConfigRejectsAcceptanceLimits() {
	for _, test := range []struct {
		key   string
		value string
	}{
		{"auto_sharding_max_query_regression_pct", "25"},
		{"auto_sharding_max_stationary_regret_pct", "5.5"},
		{"auto_sharding_max_total_regret_pct", "0"},
		{"auto_sharding_max_observe_append_p95_regression_pct", "5"},
		{"auto_sharding_convergence_up_budget", "10m"},
		{"auto_sharding_convergence_down_budget", "1h"},
	} {
		s.Run(test.key, func() {
			cfg := ParseConfig(map[string]string{test.key: test.value})

			s.Require().ErrorIs(cfg.Err, ErrPolicy)
			s.Require().ErrorContains(cfg.Err, test.key)
			s.False(cfg.Observe)
		})
	}
}

func (s *ConfigSuite) TestParseConfigUsesDefaultsWithoutExplicitPolicy() {
	t := s.T()
	for _, features := range []map[string]string{
		nil,
		{"unrelated": "ignored"},
		{configTestDisableObserve: configTestDisabled},
		{configTestEnableAutoSharding: configTestDisabled},
	} {
		cfg := ParseConfig(features)
		require.NoError(t, cfg.Err)
		require.True(t, cfg.Observe)
		require.Equal(t, 5*time.Second, cfg.Interval)
		require.Equal(t, 100*time.Millisecond, cfg.Policy.AppendP95)
		require.Equal(t, 16*time.Millisecond, cfg.Policy.WaitP95)
		require.Equal(t, 500*time.Millisecond, cfg.Policy.QueryP95)
	}

	cfg := ParseConfig(map[string]string{configTestSampleInterval: "4s"})
	require.NoError(t, cfg.Err)
	require.True(t, cfg.Observe)
	require.Equal(t, 4*time.Second, cfg.Interval)
	require.Equal(t, 100*time.Millisecond, cfg.Policy.AppendP95)
}

// explicitConfigFeatures supplies explicit synthetic settings for parsing contracts.
func explicitConfigFeatures() map[string]string {
	return map[string]string{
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
