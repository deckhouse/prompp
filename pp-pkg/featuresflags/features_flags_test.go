package featuresflags

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-kit/log"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/pp-pkg/storage/autosharding"
	"github.com/prometheus/prometheus/pp/go/storage/querier"
)

const differFromDefaultMetric = "prompp_features_differ_from_default"

type ParseFeaturesSuite struct {
	suite.Suite
}

func TestParseFeaturesSuite(t *testing.T) {
	suite.Run(t, new(ParseFeaturesSuite))
}

func (s *ParseFeaturesSuite) TestEmpty() {
	s.Empty(parseFeatures(""))
}

func (s *ParseFeaturesSuite) TestTrimsSpacesAndSkipsEmptyTokens() {
	features := parseFeatures(" a = 1 ,, b ,")

	s.Equal(map[string]string{"a": "1", "b": ""}, features)
}

func (s *ParseFeaturesSuite) TestValueWithEqualSign() {
	features := parseFeatures("a=b=c")

	s.Equal(map[string]string{"a": "b=c"}, features)
}

func (s *ParseFeaturesSuite) TestDuplicateLastWins() {
	features := parseFeatures("a=1,a=2")

	s.Equal(map[string]string{"a": "2"}, features)
}

type DiffFeaturesSuite struct {
	suite.Suite
}

func TestDiffFeaturesSuite(t *testing.T) {
	suite.Run(t, new(DiffFeaturesSuite))
}

func (s *DiffFeaturesSuite) TestEqualRegardlessOfOrder() {
	diff := diffFeatures(parseFeatures("a=1,b"), parseFeatures("b, a=1"))

	s.True(diff.isEmpty())
}

func (s *DiffFeaturesSuite) TestBothEmpty() {
	diff := diffFeatures(parseFeatures(""), parseFeatures(""))

	s.True(diff.isEmpty())
}

func (s *DiffFeaturesSuite) TestAddedRemovedChanged() {
	diff := diffFeatures(parseFeatures("a=1,b,c=2"), parseFeatures("a=1,c=3,d=4"))

	s.Equal(featuresDiff{
		added:   []string{"b"},
		removed: []string{"d=4"},
		changed: []string{"c=3 -> c=2"},
	}, diff)
}

func (s *DiffFeaturesSuite) TestUnknownFeatureValuesComparedAsIs() {
	diff := diffFeatures(parseFeatures("a"), parseFeatures("a=1"))

	s.Equal([]string{"a=1 -> a"}, diff.changed)
}

func (s *DiffFeaturesSuite) TestHeadReadConcurrencyEmptyEqualsOne() {
	diff := diffFeatures(parseFeatures("head_read_concurrency"), parseFeatures("head_read_concurrency=1"))

	s.True(diff.isEmpty())
}

func (s *DiffFeaturesSuite) TestIntValuesComparedByMeaning() {
	diff := diffFeatures(
		parseFeatures("head_read_concurrency=04,head_default_number_of_shards=+8,federation_split_families=010"),
		parseFeatures("head_read_concurrency=4,head_default_number_of_shards=8,federation_split_families=10"),
	)

	s.True(diff.isEmpty())
}

func (s *DiffFeaturesSuite) TestDurationValuesComparedByMeaning() {
	diff := diffFeatures(parseFeatures("default_sample_age_limit=60m"), parseFeatures("default_sample_age_limit=1h"))

	s.True(diff.isEmpty())
}

func (s *DiffFeaturesSuite) TestDifferentDurationValuesDiffer() {
	diff := diffFeatures(parseFeatures("default_sample_age_limit=30m"), parseFeatures("default_sample_age_limit=1h"))

	s.Equal([]string{"default_sample_age_limit=1h -> default_sample_age_limit=30m"}, diff.changed)
}

func (s *DiffFeaturesSuite) TestUnparsableValuesComparedAsIs() {
	diff := diffFeatures(parseFeatures("head_default_number_of_shards=abc"), parseFeatures("head_default_number_of_shards=8"))

	s.Equal([]string{"head_default_number_of_shards=8 -> head_default_number_of_shards=abc"}, diff.changed)
}

type FeaturesDefaultSuite struct {
	suite.Suite

	registry *prometheus.Registry
}

func TestFeaturesDefaultSuite(t *testing.T) {
	suite.Run(t, new(FeaturesDefaultSuite))
}

func (s *FeaturesDefaultSuite) SetupTest() {
	s.registry = prometheus.NewRegistry()
}

func (s *FeaturesDefaultSuite) setEnv(features, defaults string) {
	s.T().Setenv(featuresEnv, features)
	s.T().Setenv(featuresDefaultEnv, defaults)
}

func (s *FeaturesDefaultSuite) readFeatures() {
	ReadPromPPFeatures(log.NewNopLogger(), noopFlagConfig{}, s.registry)
}

func (s *FeaturesDefaultSuite) requireDifferFromDefault(value string) {
	expected := `
# HELP prompp_features_differ_from_default Whether PROMPP_FEATURES differs from PROMPP_FEATURES_DEFAULT (1) or matches it (0).
# TYPE prompp_features_differ_from_default gauge
prompp_features_differ_from_default ` + value + "\n"

	s.Require().NoError(testutil.GatherAndCompare(s.registry, strings.NewReader(expected), differFromDefaultMetric))
}

func (s *FeaturesDefaultSuite) TestDefaultNotDeclared() {
	s.setEnv("unknown_a", "")
	s.Require().NoError(os.Unsetenv(featuresDefaultEnv))

	s.readFeatures()

	count, err := testutil.GatherAndCount(s.registry, differFromDefaultMetric)
	s.Require().NoError(err)
	s.Equal(0, count)
}

func (s *FeaturesDefaultSuite) TestMatchesDefault() {
	s.setEnv("unknown_a=1, unknown_b", "unknown_b,unknown_a=1")

	s.readFeatures()

	s.requireDifferFromDefault("0")
}

func (s *FeaturesDefaultSuite) TestBothEmptyMatch() {
	s.setEnv("", "")

	s.readFeatures()

	s.requireDifferFromDefault("0")
}

func (s *FeaturesDefaultSuite) TestDiffersFromDefault() {
	s.setEnv("unknown_a=1", "unknown_a=2")

	s.readFeatures()

	s.requireDifferFromDefault("1")
}

func (s *FeaturesDefaultSuite) TestEmptyFeaturesDiffersFromNonEmptyDefault() {
	s.setEnv("", "unknown_a")

	s.readFeatures()

	s.requireDifferFromDefault("1")
}

func (s *FeaturesDefaultSuite) TestEmptyDefaultDiffersFromNonEmptyFeatures() {
	s.setEnv("unknown_a", "")

	s.readFeatures()

	s.requireDifferFromDefault("1")
}

// noopFlagConfig implements FlagConfig.
type noopFlagConfig struct{}

// DisableNewSDManager implements FlagConfig.
func (noopFlagConfig) DisableNewSDManager() {}

// DisableBlockManagerStorage implements FlagConfig.
func (noopFlagConfig) DisableBlockManagerStorage() {}

// EnableNewUI implements FlagConfig.
func (noopFlagConfig) EnableNewUI() {}

// EnableQueryRangeSplit implements FlagConfig.
func (noopFlagConfig) EnableQueryRangeSplit() {}

// EnableRuleInstantSelectCache implements [FlagConfig].
func (noopFlagConfig) EnableRuleInstantSelectCache() {}

// SetAutoSharding implements [FlagConfig].
func (noopFlagConfig) SetAutoSharding(*autosharding.Config) {}

// SetLabelReplaceCacheSize implements FlagConfig.
func (noopFlagConfig) SetLabelReplaceCacheSize(int) {}

// SetLabelReplaceRegexCacheSize implements FlagConfig.
func (noopFlagConfig) SetLabelReplaceRegexCacheSize(int) {}

// recordingFlagConfig implements [FlagConfig] and records applied server settings.
type recordingFlagConfig struct {
	noopFlagConfig

	autoSharding                 *autosharding.Config
	disableNewSDManager          bool
	enableQueryRangeSplit        bool
	enableRuleInstantSelectCache bool
	labelReplaceCacheSize        int
	labelReplaceRegexCacheSize   int
}

// DisableNewSDManager implements [FlagConfig].
func (c *recordingFlagConfig) DisableNewSDManager() {
	c.disableNewSDManager = true
}

// EnableQueryRangeSplit implements [FlagConfig].
func (c *recordingFlagConfig) EnableQueryRangeSplit() {
	c.enableQueryRangeSplit = true
}

// EnableRuleInstantSelectCache implements [FlagConfig].
func (c *recordingFlagConfig) EnableRuleInstantSelectCache() {
	c.enableRuleInstantSelectCache = true
}

// SetAutoSharding implements [FlagConfig].
func (c *recordingFlagConfig) SetAutoSharding(cfg *autosharding.Config) {
	c.autoSharding = cfg
}

// SetLabelReplaceCacheSize implements FlagConfig.
func (c *recordingFlagConfig) SetLabelReplaceCacheSize(size int) {
	c.labelReplaceCacheSize = size
}

// SetLabelReplaceRegexCacheSize implements FlagConfig.
func (c *recordingFlagConfig) SetLabelReplaceRegexCacheSize(size int) {
	c.labelReplaceRegexCacheSize = size
}

func TestReadPromPPFeaturesAutoSharding(t *testing.T) {
	// Arrange
	const (
		observe = "observe"
		blocked = "blocked_config"
	)

	tests := []struct {
		name     string
		raw      string
		state    string
		interval time.Duration
	}{
		{
			name:     "enabled by default",
			state:    observe,
			interval: 5 * time.Second,
		},
		{
			name:  "explicitly disabled",
			raw:   "disable_auto_sharding_observe",
			state: "disabled",
		},
		{
			name:     "explicit false keeps observation enabled",
			raw:      "disable_auto_sharding_observe=false,auto_sharding_sample_interval=1s",
			state:    observe,
			interval: time.Second,
		},
		{
			name:  "actuation is unsupported",
			raw:   "enable_auto_sharding",
			state: blocked,
		},
		{
			name:     "explicitly disabled actuation does not disable observation",
			raw:      "enable_auto_sharding=false",
			state:    observe,
			interval: 5 * time.Second,
		},
		{
			name:  "retired opt-in is rejected",
			raw:   "enable_auto_sharding_observe=false",
			state: blocked,
		},
		{
			name:  "unknown observer setting blocks observation",
			raw:   "auto_sharding_unknown=1",
			state: blocked,
		},
		{
			name:  "bad opt-out value blocks observation",
			raw:   "disable_auto_sharding_observe=bad",
			state: blocked,
		},
		{
			name:  "bad setting is rejected even when disabled",
			raw:   "disable_auto_sharding_observe,auto_sharding_sample_interval=bad",
			state: blocked,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := tt.raw + ",enable_query_range_split"
			t.Setenv(featuresEnv, raw)
			t.Setenv(featuresDefaultEnv, raw)
			cfg := new(recordingFlagConfig)
			var logs bytes.Buffer

			// Act
			ReadPromPPFeatures(log.NewLogfmtLogger(&logs), cfg, prometheus.NewRegistry())

			// Assert
			require.NotNil(t, cfg.autoSharding)
			require.Equal(t, tt.state == observe, cfg.autoSharding.Observe)
			if tt.state == observe {
				require.Equal(t, tt.interval, cfg.autoSharding.Interval)
			}

			logLevel := "info"
			if tt.state == blocked {
				require.ErrorIs(t, cfg.autoSharding.Err, autosharding.ErrPolicy)
				logLevel = "warn"
			} else {
				require.NoError(t, cfg.autoSharding.Err)
			}

			require.True(t, cfg.enableQueryRangeSplit)
			output := logs.String()
			var observerLog string

			for line := range strings.SplitSeq(output, "\n") {
				if strings.Contains(line, `msg="Active-head auto-sharding configuration."`) {
					observerLog = line
					break
				}
			}

			require.Contains(t, observerLog, "level="+logLevel)
			require.Contains(t, observerLog, "state="+tt.state)
			require.NotContains(t, output, "Unknown PROMPP_FEATURES option.")
		})
	}
}

func TestRuleInstantSelectCacheFeature(t *testing.T) {
	// Arrange
	cfg := &recordingFlagConfig{}
	t.Setenv(featuresEnv, "enable_rule_instant_select_cache")

	// Act
	ReadPromPPFeatures(log.NewNopLogger(), cfg, prometheus.NewRegistry())

	// Assert
	require.True(t, cfg.enableRuleInstantSelectCache)
}

func TestDisableNewSDManagerFeature(t *testing.T) {
	// Arrange
	cfg := &recordingFlagConfig{}
	t.Setenv(featuresEnv, "disable_new_sd_manager")

	// Act
	ReadPromPPFeatures(log.NewNopLogger(), cfg, prometheus.NewRegistry())

	// Assert
	require.True(t, cfg.disableNewSDManager)
}

func TestQueryRangeSplitFeature(t *testing.T) {
	// Arrange
	cfg := &recordingFlagConfig{}
	t.Setenv(featuresEnv, "enable_query_range_split")

	// Act
	ReadPromPPFeatures(log.NewNopLogger(), cfg, prometheus.NewRegistry())

	// Assert
	require.True(t, cfg.enableQueryRangeSplit)
}

func TestQueryRangeSplitFeatureIsOffByDefault(t *testing.T) {
	// Arrange
	cfg := &recordingFlagConfig{}
	t.Setenv(featuresEnv, "")

	// Act
	ReadPromPPFeatures(log.NewNopLogger(), cfg, prometheus.NewRegistry())

	// Assert
	require.False(t, cfg.enableQueryRangeSplit)
}

type LabelReplaceCacheSizeSuite struct {
	suite.Suite

	cfg *recordingFlagConfig
}

func TestLabelReplaceCacheSizeSuite(t *testing.T) {
	suite.Run(t, new(LabelReplaceCacheSizeSuite))
}

func (s *LabelReplaceCacheSizeSuite) SetupTest() {
	s.cfg = &recordingFlagConfig{}
}

func (s *LabelReplaceCacheSizeSuite) applyFeatures(features string) {
	s.T().Setenv(featuresEnv, features)
	ReadPromPPFeatures(log.NewNopLogger(), s.cfg, prometheus.NewRegistry())
}

func (s *LabelReplaceCacheSizeSuite) TestAbsentKeysKeepEngineDefaults() {
	s.applyFeatures("")

	s.Equal(0, s.cfg.labelReplaceCacheSize)
	s.Equal(0, s.cfg.labelReplaceRegexCacheSize)
}

func (s *LabelReplaceCacheSizeSuite) TestValidCapacityIsAppliedPerKey() {
	s.applyFeatures("label_replace_cache_size=1024,label_replace_regex_cache_size=32")

	s.Equal(1024, s.cfg.labelReplaceCacheSize)
	s.Equal(32, s.cfg.labelReplaceRegexCacheSize)
}

func (s *LabelReplaceCacheSizeSuite) TestZeroPassesThrough() {
	s.applyFeatures("label_replace_cache_size=0,label_replace_regex_cache_size=0")

	s.Equal(0, s.cfg.labelReplaceCacheSize)
	s.Equal(0, s.cfg.labelReplaceRegexCacheSize)
}

func (s *LabelReplaceCacheSizeSuite) TestNegativePassesThrough() {
	s.applyFeatures("label_replace_cache_size=-1,label_replace_regex_cache_size=-8")

	s.Equal(-1, s.cfg.labelReplaceCacheSize)
	s.Equal(-8, s.cfg.labelReplaceRegexCacheSize)
}

func (s *LabelReplaceCacheSizeSuite) TestInvalidValuesKeepPreviousValues() {
	s.applyFeatures("label_replace_cache_size=16,label_replace_regex_cache_size=4")
	s.applyFeatures("label_replace_cache_size=abc,label_replace_regex_cache_size=xyz")

	s.Equal(16, s.cfg.labelReplaceCacheSize)
	s.Equal(4, s.cfg.labelReplaceRegexCacheSize)
}

func (s *LabelReplaceCacheSizeSuite) TestEmptyValueKeepsPreviousValues() {
	s.applyFeatures("label_replace_cache_size=16,label_replace_regex_cache_size=4")
	s.applyFeatures("label_replace_cache_size,label_replace_regex_cache_size")

	s.Equal(16, s.cfg.labelReplaceCacheSize)
	s.Equal(4, s.cfg.labelReplaceRegexCacheSize)
}

func TestQueryStageMetricsFeature(t *testing.T) {
	previous := querier.QueryStageMetricsEnabled
	t.Cleanup(func() { querier.QueryStageMetricsEnabled = previous })
	t.Setenv(featuresDefaultEnv, "")

	for _, tc := range []struct {
		name     string
		features string
		enabled  bool
	}{
		{name: "disabled by default"},
		{name: "enabled explicitly", features: "enable_query_stage_metrics", enabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			querier.QueryStageMetricsEnabled = false
			t.Setenv(featuresEnv, tc.features)
			ReadPromPPFeatures(log.NewNopLogger(), noopFlagConfig{}, prometheus.NewRegistry())

			require.Equal(t, tc.enabled, querier.QueryStageMetricsEnabled)
		})
	}
}

type MadviseColdIntervalSuite struct {
	suite.Suite
}

func TestMadviseColdIntervalSuite(t *testing.T) {
	suite.Run(t, new(MadviseColdIntervalSuite))
}

func (s *MadviseColdIntervalSuite) TestEmptyValueIsDefault() {
	interval, err := parseMadviseColdInterval("")

	s.Require().NoError(err)
	s.Equal(defaultMadviseColdInterval, interval)
}

func (s *MadviseColdIntervalSuite) TestValueIsParsedAsDuration() {
	interval, err := parseMadviseColdInterval(" 2m ")

	s.Require().NoError(err)
	s.Equal(2*time.Minute, interval)
}

func (s *MadviseColdIntervalSuite) TestSmallValueIsRaisedToMinimum() {
	interval, err := parseMadviseColdInterval("1s")

	s.Require().NoError(err)
	s.Equal(minMadviseColdInterval, interval)
}

func (s *MadviseColdIntervalSuite) TestInvalidValueIsError() {
	_, err := parseMadviseColdInterval("often")

	s.Error(err)
}

func (s *MadviseColdIntervalSuite) TestEmptyValueEqualsDefaultInDiff() {
	diff := diffFeatures(parseFeatures("enable_madvise_cold"), parseFeatures("enable_madvise_cold=1m"))

	s.True(diff.isEmpty())
}
