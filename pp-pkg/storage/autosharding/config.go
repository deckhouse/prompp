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
)

// configIntegerBase is the decimal radix for integer configuration values.
const configIntegerBase = 10

//
// Config
//

// Config configures observation only. Observe records the requested mode;
// an Err blocks it without authorizing head publication.
type Config struct {
	Observe  bool
	Policy   Policy
	Interval time.Duration
	Err      error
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

// ParseConfig parses the active-head auto-sharding namespace without reading the environment.
// Acceptance limits are checked when present, but do not implement relative guards
// or establish readiness for production actuation.
//
//revive:disable-next-line:function-length // this is a complex algorithm.
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
//revive:disable-next-line:cognitive-complexity // this is a complex algorithm.
func ParseConfig(features map[string]string) Config {
	var cfg Config
	for _, key := range []string{"enable_auto_sharding_observe", "enable_auto_sharding"} {
		value, present := features[key]
		if !present {
			continue
		}

		enabled := true
		var err error

		if value != "" {
			enabled, err = strconv.ParseBool(value)
		}

		if err != nil {
			cfg.Err = errors.Join(cfg.Err, fmt.Errorf("%w: %s: %w", ErrPolicy, key, err))
		}

		if key == "enable_auto_sharding_observe" {
			cfg.Observe = enabled
		} else if enabled {
			if cfg.Observe {
				cfg.Err = errors.Join(cfg.Err, fmt.Errorf("%w: observe and production modes conflict", ErrPolicy))
			} else {
				cfg.Err = errors.Join(cfg.Err, fmt.Errorf("%w: production actuation is unsupported", ErrPolicy))
			}
		}
	}

	policy := Policy{MinShards: 1, MaxShards: uint16(min(math.MaxUint16, max(1, runtime.GOMAXPROCS(0))))}
	fields := newConfigFields(&policy, &cfg.Interval)
	haveSettings := false

	for _, key := range slices.Sorted(maps.Keys(features)) {
		if !strings.HasPrefix(key, "auto_sharding_") {
			continue
		}

		haveSettings = true
		if err := fields.parse(key, features[key], &policy); err != nil {
			cfg.Err = errors.Join(cfg.Err, fmt.Errorf("%w: %s: %w", ErrPolicy, key, err))
		}
	}

	if cfg.Observe {
		for _, key := range fields.required() {
			if _, present := features[key]; !present {
				cfg.Err = errors.Join(cfg.Err, fmt.Errorf("%w: missing %s", ErrPolicy, key))
			}
		}

		validated := NewConfig(&policy, cfg.Interval)
		cfg.Err = errors.Join(cfg.Err, validated.Err)
	} else if policy.MaxShards < policy.MinShards {
		cfg.Err = errors.Join(cfg.Err, fmt.Errorf("%w: shard bounds", ErrPolicy))
	}

	if cfg.Observe || haveSettings {
		cfg.Policy = policy
	}

	return cfg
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
			switch value {
			case "hold":
			case "absolute_budget":
				policy.AllowQueryIdle = true
			default:
				err = errors.New("query idle policy must be hold or absolute_budget")
			}

		case "auto_sharding_max_query_regression_pct",
			"auto_sharding_max_stationary_regret_pct",
			"auto_sharding_max_total_regret_pct",
			"auto_sharding_max_observe_append_p95_regression_pct":
			var parsed float64
			parsed, err = strconv.ParseFloat(value, 64) //revive:disable-line:add-constant // it's bitSize
			if err == nil && (math.IsNaN(parsed) || math.IsInf(parsed, 0) || parsed < 0) {
				err = errors.New("percentage must be finite and nonnegative")
			}

		case "auto_sharding_convergence_up_budget", "auto_sharding_convergence_down_budget":
			var parsed time.Duration
			parsed, err = time.ParseDuration(value)
			if err == nil && parsed <= 0 {
				err = errors.New("duration must be positive")
			}

		default:
			err = errors.New("unknown auto-sharding setting")
		}
	}

	return err
}

// required lists the numeric settings without production calibration defaults.
func (fields configFields) required() []string {
	keys := slices.Collect(maps.Keys(fields.durations))
	keys = append(keys, slices.Collect(maps.Keys(fields.counts))...)
	keys = append(keys, slices.Collect(maps.Keys(fields.windows))...)
	keys = append(keys, "auto_sharding_max_retained_heads")
	slices.Sort(keys)

	return keys
}
