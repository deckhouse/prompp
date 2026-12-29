package featuresflags

import (
	"fmt"
	"strings"

	"github.com/go-kit/log"
	"github.com/go-kit/log/level"

	"github.com/prometheus/prometheus/pp-pkg/storage/autosharding"
)

// autoShardingConfigMessage identifies the startup policy result in logs.
const autoShardingConfigMessage = "Active-head auto-sharding configuration."

// autoShardingStateKey is the log field for the observer's startup state.
const autoShardingStateKey = "state"

// isAutoShardingFeature routes the whole namespace through one atomic configuration parser.
func isAutoShardingFeature(name string) bool {
	switch name {
	case "disable_auto_sharding_observe", "enable_auto_sharding_observe", "enable_auto_sharding":
		return true
	default:
		return strings.HasPrefix(name, "auto_sharding_")
	}
}

// setAutoSharding applies one complete startup configuration and logs its effective state.
func setAutoSharding(logger log.Logger, cfg FlagConfig, features map[string]string) {
	config := autosharding.ParseConfig(features)
	cfg.SetAutoSharding(&config)

	switch {
	case config.Err != nil:
		_ = level.Warn(logger).Log(
			msgStr, autoShardingConfigMessage,
			autoShardingStateKey, "blocked_config",
			errStr, config.Err,
		)
	case !config.Observe:
		_ = level.Info(logger).Log(
			msgStr, autoShardingConfigMessage,
			autoShardingStateKey, "disabled",
		)
	default:
		_ = level.Info(logger).Log(
			msgStr, autoShardingConfigMessage,
			autoShardingStateKey, "observe",
			"sample_interval", config.Interval,
			"policy", fmt.Sprintf("%+v", config.Policy),
		)
	}
}
