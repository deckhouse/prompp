package autosharding

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/resource"
)

// configIntegerBase is the decimal radix for integer configuration values.
const configIntegerBase = 10

// configFieldErrorFormat wraps [ErrPolicy] and the cause with the invalid feature key.
const configFieldErrorFormat = "%w: %s: %w"

const (
	// disableObserveKey stops periodic sampling without granting any publication capability.
	disableObserveKey = "disable_auto_sharding_observe"
	// obsoleteObserveKey is rejected so a formerly disabled deployment cannot start sampling unexpectedly.
	obsoleteObserveKey = "enable_auto_sharding_observe"
	// enableActuationKey is reserved and never authorizes production rotation.
	enableActuationKey = "enable_auto_sharding"
	// observeDownscaleSourceShards limits the observe-only query exceptions to the two-to-one step.
	observeDownscaleSourceShards = 2
	// defaultObserveInterval matches the frozen observe-only cost experiment.
	defaultObserveInterval = 5 * time.Second
)

// Observe-only defaults are not calibrated for actuation.
const (
	// defaultObserveWindowMinDuration is the shortest usable interval between snapshots.
	defaultObserveWindowMinDuration = 4900 * time.Millisecond
	// defaultObserveWindowMaxDuration lets sparse appends accumulate across sampling ticks.
	defaultObserveWindowMaxDuration = 30 * time.Second
	// observeDownscaleWindowMinDur limits only the observe-only recommendation from two shards to one.
	observeDownscaleWindowMinDur = 25 * time.Second
	// observeDownscaleWindowMaxDur leaves time to acquire a valid sample after the downscale minimum.
	observeDownscaleWindowMaxDur = 35 * time.Second
	// defaultObserveWindowMaxStaleness bounds the age of a resource snapshot.
	defaultObserveWindowMaxStaleness = time.Second
	// defaultObserveWindowMinCalls is the minimum append call count per window.
	defaultObserveWindowMinCalls = 8
	// defaultObserveWindowMinSamples is the minimum append sample count per window.
	defaultObserveWindowMinSamples = 2000

	// defaultObserveMinQueryCalls is the minimum query call count for query evidence.
	defaultObserveMinQueryCalls = 2
	// defaultObserveMaxQuerySkew bounds the time skew between query and resource snapshots.
	defaultObserveMaxQuerySkew = 100 * time.Millisecond
	// defaultObserveQueryP95 is the absolute query latency budget.
	defaultObserveQueryP95 = 500 * time.Millisecond

	// defaultObserveAppendP95 is the append latency budget used to detect pressure.
	defaultObserveAppendP95 = 100 * time.Millisecond
	// defaultObserveAppendSafetyP95 is the append latency ceiling for a safe proposal.
	defaultObserveAppendSafetyP95 = time.Second
	// defaultObserveDownAppendP95 is the append latency limit for proposing fewer shards.
	defaultObserveDownAppendP95 = 25 * time.Millisecond
	// defaultObserveWaitP95 is the write admission wait threshold for detecting pressure.
	defaultObserveWaitP95 = 16 * time.Millisecond
	// defaultObserveDownWaitP95 is the write admission wait limit for proposing fewer shards.
	defaultObserveDownWaitP95 = 5 * time.Millisecond

	// defaultObservePendingSamples is the pending sample threshold for detecting pressure.
	defaultObservePendingSamples = 32768
	// defaultObserveDownPendingSamples is the pending sample limit for proposing fewer shards.
	defaultObserveDownPendingSamples = 16384
	// defaultObserveUpWindows is the required number of consecutive upscale windows.
	defaultObserveUpWindows = 2
	// defaultObserveDownWindows is the required number of consecutive downscale windows.
	defaultObserveDownWindows = 2
	// defaultObserveMinReshardInterval is the minimum time between shard count changes.
	defaultObserveMinReshardInterval = 3 * time.Second
	// defaultObserveBackoff suppresses a recently rejected target.
	defaultObserveBackoff = 6 * time.Second

	// defaultObserveMinAvailableBytes is the minimum available memory for proposals.
	defaultObserveMinAvailableBytes = 256 << 20
	// defaultObserveMaxRSSBytes is the process RSS ceiling for proposals.
	defaultObserveMaxRSSBytes = 3 << 30
	// defaultObserveMinFreeFDs is the minimum file descriptor reserve for proposals.
	defaultObserveMinFreeFDs = 64
	// defaultObserveMaxRetainedHeads is the retained head limit for proposals.
	defaultObserveMaxRetainedHeads = 6
)

//
// Config
//

// Config requests observe-only sampling. Err blocks observation.
type Config struct {
	Observe  bool
	Policy   Policy
	Interval time.Duration
	Err      error
	estimate *estimateProfile
}

// NewConfig enables observation and validates the supplied policy and sample interval.
// It copies policy, which must not be nil.
// Use the zero [Config] to disable observation.
func NewConfig(policy *Policy, interval time.Duration) Config {
	cfg := Config{Observe: true, Policy: *policy, Interval: interval}

	cfg.Err = policy.validate()
	if interval <= 0 || interval > policy.Window.MaxDuration {
		cfg.Err = errors.Join(cfg.Err, fmt.Errorf("%w: sample interval must fit the maximum window", ErrPolicy))
	}

	return cfg
}

// ParseConfig enables observe-only by default and validates startup overrides atomically.
// It never grants production actuation.
func ParseConfig(features map[string]string) Config {
	disabled, disableErr := parseModeFlag(features, disableObserveKey)
	actuation, actuationErr := parseModeFlag(features, enableActuationKey)
	cfg := Config{Err: errors.Join(disableErr, actuationErr)}
	if actuation {
		cfg.Err = errors.Join(cfg.Err, fmt.Errorf("%w: production actuation is unsupported", ErrPolicy))
	}
	if _, obsolete := features[obsoleteObserveKey]; obsolete {
		cfg.Err = errors.Join(cfg.Err, fmt.Errorf("%w: remove %s; use %s to stop sampling",
			ErrPolicy, obsoleteObserveKey, disableObserveKey))
	}

	policy, interval := defaultObservePolicy(), defaultObserveInterval
	haveSettings := cfg.setPolicyOverrides(features, &policy, &interval)
	if cfg.Err != nil || (disabled && !haveSettings) {
		return cfg
	}

	cfg = NewConfig(&policy, interval)
	cfg.Observe = !disabled && cfg.Err == nil
	if cfg.Observe {
		cfg.setEstimateProfile(features)
	}

	return cfg
}

// setPolicyOverrides validates optional observe-only overrides and reports whether any were supplied.
func (c *Config) setPolicyOverrides(features map[string]string, policy *Policy, interval *time.Duration) bool {
	var fields configFields
	haveSettings := false

	for _, key := range slices.Sorted(maps.Keys(features)) {
		if !strings.HasPrefix(key, "auto_sharding_") {
			continue
		}
		haveSettings = true
		if key == estimateProfileKey {
			continue
		}
		if fields.durations == nil {
			fields = newConfigFields(policy, interval)
		}
		if err := fields.parse(key, features[key], policy); err != nil {
			c.Err = errors.Join(c.Err, fmt.Errorf(configFieldErrorFormat, ErrPolicy, key, err))
		}
	}

	return haveSettings
}

// setEstimateProfile loads an optional calibration only for an otherwise valid observer.
func (c *Config) setEstimateProfile(features map[string]string) {
	path, exists := features[estimateProfileKey]
	if !exists || c.Err != nil {
		return
	}
	if strings.TrimSpace(path) == "" {
		c.Err = fmt.Errorf("%w: %s requires a profile file", ErrPolicy, estimateProfileKey)

		return
	}

	profile, err := loadEstimateProfile(path, &c.Policy)
	if err != nil {
		c.Err = fmt.Errorf(configFieldErrorFormat, ErrPolicy, estimateProfileKey, err)

		return
	}

	c.estimate = profile
}

//
// configFields
//

// configFields binds supported numeric keys to their typed startup destinations.
type configFields struct {
	durations map[string]*time.Duration
	counts    map[string]*uint64
	windows   map[string]*uint32
	bounds    map[string]*uint16
}

// newConfigFields builds the startup-only numeric key schema.
func newConfigFields(policy *Policy, interval *time.Duration) configFields {
	return configFields{
		durations: map[string]*time.Duration{
			"auto_sharding_sample_interval":          interval,
			"auto_sharding_window_min_duration":      &policy.Window.MinDuration,
			"auto_sharding_window_max_duration":      &policy.Window.MaxDuration,
			"auto_sharding_window_max_staleness":     &policy.Window.MaxStaleness,
			"auto_sharding_max_query_skew":           &policy.MaxQuerySkew,
			"auto_sharding_query_p95_budget":         &policy.QueryP95,
			"auto_sharding_append_p95_budget":        &policy.AppendP95,
			"auto_sharding_append_safety_p95_budget": &policy.AppendSafetyP95,
			"auto_sharding_down_append_p95":          &policy.DownAppendP95,
			"auto_sharding_wait_p95":                 &policy.WaitP95,
			"auto_sharding_down_wait_p95":            &policy.DownWaitP95,
			"auto_sharding_min_reshard_interval":     &policy.MinReshardInterval,
			"auto_sharding_backoff":                  &policy.Backoff,
		},
		counts: map[string]*uint64{
			"auto_sharding_window_min_calls":     &policy.Window.MinCalls,
			"auto_sharding_window_min_samples":   &policy.Window.MinSamples,
			"auto_sharding_min_query_calls":      &policy.MinQueryCalls,
			"auto_sharding_pending_samples":      &policy.PendingSamples,
			"auto_sharding_down_pending_samples": &policy.DownPendingSamples,
			"auto_sharding_min_available_bytes":  &policy.MinAvailableBytes,
			"auto_sharding_max_rss_bytes":        &policy.MaxRSSBytes,
			"auto_sharding_min_free_fds":         &policy.MinFreeFDs,
		},
		windows: map[string]*uint32{
			"auto_sharding_up_windows":   &policy.UpWindows,
			"auto_sharding_down_windows": &policy.DownWindows,
		},
		bounds: map[string]*uint16{
			"auto_sharding_min_shards": &policy.MinShards,
			"auto_sharding_max_shards": &policy.MaxShards,
		},
	}
}

// parse converts one namespace setting without accepting unknown keys or lossy numeric casts.
//
//revive:disable-next-line:function-length // this is a complex algorithm.
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
//revive:disable-next-line:cognitive-complexity // this is a complex algorithm.
func (fields configFields) parse(key, value string, policy *Policy) error {
	var err error
	switch {
	case fields.durations[key] != nil:
		*fields.durations[key], err = time.ParseDuration(value)
		if err == nil && *fields.durations[key] <= 0 {
			err = errors.New("duration must be positive")
		}

	case fields.counts[key] != nil:
		//revive:disable-next-line:add-constant // bitSize
		*fields.counts[key], err = strconv.ParseUint(value, configIntegerBase, 64)
		if err == nil && *fields.counts[key] == 0 && key != "auto_sharding_down_pending_samples" {
			err = errors.New("count must be positive")
		}

	case fields.windows[key] != nil:
		var parsed uint64
		parsed, err = strconv.ParseUint(value, configIntegerBase, 32) //revive:disable-line:add-constant // bitSize
		*fields.windows[key] = uint32(parsed)
		if err == nil && parsed == 0 {
			err = errors.New("count must be positive")
		}

	case fields.bounds[key] != nil:
		var parsed uint64
		parsed, err = strconv.ParseUint(value, configIntegerBase, 16) //revive:disable-line:add-constant // bitSize
		*fields.bounds[key] = uint16(parsed)
		if err == nil && parsed == 0 {
			err = errors.New("shard bound must be positive")
		}

	default:
		switch key {
		case "auto_sharding_max_retained_heads":
			policy.MaxRetainedHeads, err = strconv.Atoi(value)
			if err == nil && policy.MaxRetainedHeads < 0 {
				err = errors.New("retained heads must be nonnegative")
			}

		case "auto_sharding_query_idle_policy":
			policy.AllowQueryIdle, policy.AllowSparseQueries = false, false

			switch value {
			case "hold":
			case "absolute_budget":
				policy.AllowQueryIdle = true
			case "append_driven":
				policy.AllowSparseQueries = true
			default:
				err = errors.New("query idle policy must be hold, append_driven, or absolute_budget")
			}

		default:
			err = errors.New("unknown auto-sharding setting")
		}
	}

	return err
}

// defaultObservePolicy describes observation across both sparse and busy workloads.
// It is not a calibrated actuation policy.
func defaultObservePolicy() Policy {
	return Policy{
		MinShards: 1,
		MaxShards: uint16(min(math.MaxUint16, max(1, runtime.GOMAXPROCS(0)))),
		Window: resource.Requirements{
			MinDuration:  defaultObserveWindowMinDuration,
			MaxDuration:  defaultObserveWindowMaxDuration,
			MaxStaleness: defaultObserveWindowMaxStaleness,
			MinCalls:     defaultObserveWindowMinCalls,
			MinSamples:   defaultObserveWindowMinSamples,
		},
		AllowSparseQueries: true,
		MinQueryCalls:      defaultObserveMinQueryCalls,
		MaxQuerySkew:       defaultObserveMaxQuerySkew,
		QueryP95:           defaultObserveQueryP95,
		AppendP95:          defaultObserveAppendP95,
		AppendSafetyP95:    defaultObserveAppendSafetyP95,
		DownAppendP95:      defaultObserveDownAppendP95,
		WaitP95:            defaultObserveWaitP95,
		DownWaitP95:        defaultObserveDownWaitP95,
		PendingSamples:     defaultObservePendingSamples,
		DownPendingSamples: defaultObserveDownPendingSamples,
		UpWindows:          defaultObserveUpWindows,
		DownWindows:        defaultObserveDownWindows,
		MinReshardInterval: defaultObserveMinReshardInterval,
		Backoff:            defaultObserveBackoff,
		MinAvailableBytes:  defaultObserveMinAvailableBytes,
		MaxRSSBytes:        defaultObserveMaxRSSBytes,
		MinFreeFDs:         defaultObserveMinFreeFDs,
		MaxRetainedHeads:   defaultObserveMaxRetainedHeads,
	}
}

// parseModeFlag accepts a bare feature key or an explicit boolean.
func parseModeFlag(features map[string]string, key string) (bool, error) {
	value, present := features[key]
	if value == "" {
		return present, nil
	}

	enabled, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf(configFieldErrorFormat, ErrPolicy, key, err)
	}

	return enabled, nil
}
