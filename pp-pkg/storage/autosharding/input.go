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

// Rejection records evaluated negative feedback, not an unacknowledged proposal.
// Its timestamp and CPU/policy/profile identities belong to the rejected candidate.
// From is the source shard count; zero supports exact-target backoff without direction.
type Rejection struct {
	From    uint16
	Target  uint16
	At      int64
	Epoch   uint64
	Profile uint64
	CPU     resource.CPUBudget
}

// Input adds control-plane facts to one observation.
// ReadyAt is the earliest allowed time after external warmup/cleanup/cooldown.
// LastReshardAt describes an actual unequal-S publication; proposals and same-S rotations are excluded.
// Unknown publication time causes a full initial interval. Rejected has at most two candidate records.
// Acceleration optionally supplies hints and accepted feedback to a [NewAccelerated] kernel.
// The future transition owner must still serialize requests and reserve probe/return resources.
type Input struct {
	Observation      Observation
	Now              int64
	PinnedShards     uint16
	RotationPending  bool
	PublicationKnown bool
	ReadyAt          int64
	LastReshardAt    int64
	Rejected         [2]Rejection
	Acceleration     *AccelerationInput
}
