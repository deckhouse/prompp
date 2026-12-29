// Package autosharding qualifies bounded observation windows and proposes active-head shard counts.
// Proposals do not authorize, publish or acknowledge a head transition.
package autosharding

import (
	"errors"
	"fmt"
	"time"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/resource"
)

// ErrPolicy identifies an incomplete or inconsistent experimental policy.
var ErrPolicy = errors.New("invalid auto-sharding policy")

// Policy contains explicit experimental parameters; it has no production defaults.
// Durations use the append observer's monotonic nanosecond domain.
// Resource ceilings describe current headroom, not a reservation for a transition.
type Policy struct {
	MinShards      uint16
	MaxShards      uint16
	AllowQueryIdle bool
	Window         resource.Requirements

	// AllowSparseQueries enables append-driven probes, including when PromQL is absent.
	// It does not relax absolute or applicable relative query budgets.
	AllowSparseQueries bool

	MinQueryCalls uint64
	MaxQuerySkew  time.Duration
	QueryP95      time.Duration

	AppendP95          time.Duration
	AppendSafetyP95    time.Duration
	DownAppendP95      time.Duration
	WaitP95            time.Duration
	DownWaitP95        time.Duration
	PendingSamples     uint64
	DownPendingSamples uint64
	UpWindows          uint32
	DownWindows        uint32

	MinReshardInterval time.Duration
	Backoff            time.Duration
	MinAvailableBytes  uint64
	MaxRSSBytes        uint64
	MinFreeFDs         uint64
	MaxRetainedHeads   int
}

// hasDownscaleNeighbor requires both the current shard count and its predecessor to be in bounds.
func (p *Policy) hasDownscaleNeighbor(shards uint16) bool {
	return p.MinShards < shards && shards <= p.MaxShards
}

// validate checks policy once at the construction boundary.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (p *Policy) validate() error {
	if p.MinShards == 0 || p.MaxShards < p.MinShards {
		return fmt.Errorf("%w: shard bounds", ErrPolicy)
	}

	if p.AllowQueryIdle && p.AllowSparseQueries {
		return fmt.Errorf("%w: query policies are mutually exclusive", ErrPolicy)
	}

	if p.Window.MinDuration <= 0 || p.Window.MaxDuration < p.Window.MinDuration ||
		p.Window.MaxStaleness <= 0 || p.Window.MinCalls == 0 || p.Window.MinSamples == 0 {
		return fmt.Errorf("%w: observation window", ErrPolicy)
	}

	if p.MinQueryCalls == 0 || p.MaxQuerySkew <= 0 || p.MaxQuerySkew > p.Window.MaxStaleness || p.QueryP95 <= 0 {
		return fmt.Errorf("%w: query exposure or timing", ErrPolicy)
	}

	if p.AppendP95 <= 0 || p.AppendSafetyP95 < p.AppendP95 ||
		p.DownAppendP95 <= 0 || p.DownAppendP95 >= p.AppendP95 ||
		p.WaitP95 <= 0 || p.DownWaitP95 <= 0 || p.DownWaitP95 >= p.WaitP95 ||
		p.PendingSamples == 0 || p.DownPendingSamples >= p.PendingSamples {
		return fmt.Errorf("%w: pressure and downscale margins", ErrPolicy)
	}

	if p.UpWindows == 0 || p.DownWindows < p.UpWindows || p.MinReshardInterval <= 0 || p.Backoff <= 0 {
		return fmt.Errorf("%w: confirmations or transition timing", ErrPolicy)
	}

	if p.MinAvailableBytes == 0 || p.MaxRSSBytes == 0 || p.MinFreeFDs == 0 || p.MaxRetainedHeads < 0 {
		return fmt.Errorf("%w: resource headroom", ErrPolicy)
	}

	return nil
}
