package featuresflags

import (
	"fmt"
	"strings"

	"github.com/go-kit/log"
	"github.com/go-kit/log/level"

	"github.com/prometheus/prometheus/pp-pkg/storage/autosharding"
)

// isAutoShardingFeature routes the whole namespace through one atomic configuration parser.
func isAutoShardingFeature(name string) bool {
	return name == "disable_auto_sharding_observe" || name == "enable_auto_sharding_observe" ||
		name == "enable_auto_sharding" || strings.HasPrefix(name, "auto_sharding_")
}

// setAutoSharding applies one complete startup configuration and logs its effective policy.
func setAutoSharding(logger log.Logger, cfg FlagConfig, features map[string]string) {
	config := autosharding.ParseConfig(features)
	cfg.SetAutoSharding(config)
	state := "disabled"
	if config.Err != nil {
		state = "blocked_config"
	} else if config.Observe {
		state = "observe"
	}
	_ = level.Info(logger).Log(
		msgStr, "Active-head auto-sharding configuration.",
		"state", state,
		"observe", config.Observe,
		"sample_interval", config.Interval,
		"policy", fmt.Sprintf("%+v", config.Policy),
		"policy_version", "observe-v1",
		"policy_epoch", uint64(1),
		errStr, config.Err,
	)
}
