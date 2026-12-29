package resource

import (
	"time"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/appender"
)

//
// Head
//

// Head contains actual active-head resources sampled under publication protection.
// Series is target-LSS cardinality, sampled per shard; it is not relabel cache misses.
type Head struct {
	ID            string
	Generation    uint64
	Shards        uint16
	CreatedAt     time.Time
	Series        uint64
	NativeBytes   uint64
	WALBytes      int64
	RetainedHeads int
	Append        appender.ProfileSnapshot
}

//
// Requirements
//

// Requirements specifies policy-owned exposure and freshness budgets; zero values do not qualify a window.
type Requirements struct {
	MinDuration  time.Duration
	MaxDuration  time.Duration
	MaxStaleness time.Duration
	MinCalls     uint64
	MinSamples   uint64
}

//
// Snapshot
//

// Snapshot stores one resource probe and its append boundary; errors retain unavailable data as unknown.
type Snapshot struct {
	startedAt  int64
	observedAt int64
	process    Process
	head       Head
	age        time.Duration
	err        error
}

// Age returns persisted head-record age, not time since first admission.
func (s *Snapshot) Age() time.Duration {
	return s.age
}

// Err reports unavailable or invalid telemetry; callers must not treat it as zero utilization.
func (s *Snapshot) Err() error {
	return s.err
}

// Head returns a copy of the actual head identity and sampled resources.
func (s *Snapshot) Head() Head {
	return s.head
}

// ObservedAt returns the probe boundary in the append observer's monotonic nanosecond domain.
func (s *Snapshot) ObservedAt() int64 {
	return s.observedAt
}

// Process returns process resources, usable only when [Snapshot.Err] is nil.
func (s *Snapshot) Process() Process {
	return s.process
}

// Qualify returns a bounded reason for holding a window, or "qualified".
// It grants data eligibility only, never permission to reshard.
// The previous snapshot must be non-nil and is not modified.
//
//revive:disable-next-line:function-length // this is a complex algorithm.
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (s *Snapshot) Qualify(previous *Snapshot, now int64, requirements Requirements) string {
	if requirements.MinDuration <= 0 || requirements.MaxDuration < requirements.MinDuration ||
		requirements.MaxStaleness <= 0 || requirements.MinCalls == 0 || requirements.MinSamples == 0 {
		return "invalid_requirements"
	}

	if s.err != nil || previous.err != nil || s.head.ID == "" || previous.head.ID == "" {
		return "telemetry_unavailable"
	}

	current, before := s.head.Append.Load(), previous.head.Append.Load()
	if current.HeadEpoch == 0 || before.HeadEpoch == 0 ||
		current.HeadID != s.head.ID || current.Generation != s.head.Generation ||
		before.HeadID != previous.head.ID || before.Generation != previous.head.Generation {
		return "unobserved_head"
	}

	if s.head.ID != previous.head.ID || s.head.Generation != previous.head.Generation ||
		current.HeadEpoch != before.HeadEpoch || s.head.Shards != previous.head.Shards {
		return "head_changed"
	}

	if s.process.Budget != previous.process.Budget {
		return "cpu_changed"
	}

	elapsed := time.Duration(s.observedAt - previous.observedAt)
	staleness := time.Duration(now - s.observedAt)
	if elapsed <= 0 || elapsed > requirements.MaxDuration ||
		staleness < 0 || staleness > requirements.MaxStaleness ||
		time.Duration(now-s.startedAt) > requirements.MaxStaleness ||
		previous.startedAt < 0 || previous.observedAt < previous.startedAt ||
		time.Duration(previous.observedAt-previous.startedAt) > requirements.MaxStaleness ||
		s.startedAt < previous.observedAt {
		return "stale_window"
	}

	if current.Completed.Calls < before.Completed.Calls || current.Completed.Samples < before.Completed.Samples ||
		current.Offered.Calls < before.Offered.Calls || current.Offered.Samples < before.Offered.Samples ||
		current.HADropped.Calls < before.HADropped.Calls || current.HADropped.Samples < before.HADropped.Samples ||
		current.Admitted.Calls < before.Admitted.Calls || current.Admitted.Samples < before.Admitted.Samples ||
		current.AcceptedSamples < before.AcceptedSamples ||
		current.CacheMissSeries < before.CacheMissSeries || s.head.Series < previous.head.Series ||
		s.process.CPUSeconds < previous.process.CPUSeconds {
		return "counter_reset"
	}

	if s.age < previous.age {
		return "clock_changed"
	}

	if current.Canceled != before.Canceled || current.Rejected != before.Rejected ||
		current.Failed != before.Failed || current.UnknownSamples != before.UnknownSamples ||
		current.Undecoded != 0 || before.Undecoded != 0 {
		return "incomplete_input"
	}

	if elapsed < requirements.MinDuration ||
		current.Completed.Calls-before.Completed.Calls < requirements.MinCalls ||
		current.Completed.Samples-before.Completed.Samples < requirements.MinSamples {
		return "insufficient_exposure"
	}

	return "qualified"
}
