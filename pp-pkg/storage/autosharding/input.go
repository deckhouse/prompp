package autosharding

import (
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/query"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/resource"
)

// Observation copies protected head/append telemetry and brackets the independent query snapshot.
// QueryStartedAt/QueryFinishedAt must surround [query.Observations.Snapshot]
// in the append observer's clock domain.
// Epoch identifies policy, Profile identifies the caller's workload/configuration profile.
// Both identifiers must be nonzero; relevant WAL/worker/query configuration changes require a new Profile.
type Observation struct {
	Resource        resource.Snapshot
	Queries         query.Snapshot
	QueryStartedAt  int64
	QueryFinishedAt int64
	Epoch           uint64
	Profile         uint64
}

// Input describes a fresh observation and the current manual shard and rotation state.
type Input struct {
	Observation     Observation
	Now             int64
	PinnedShards    uint16
	RotationPending bool
}
