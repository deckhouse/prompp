package autosharding

import (
	"fmt"
	"time"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/appender"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/resource"
)

//
// TargetCoverage
//

// TargetCoverage reports distinct target counts from a trusted experimental source for one trial sample.
// Warmed counts only targets in Active that have populated their caches. Zero Active is not evidence of readiness.
type TargetCoverage struct {
	Active uint64
	Warmed uint64
}

// meets checks known, consistent target counts against a validated coverage threshold.
func (c TargetCoverage) meets(minimum float64) bool {
	if c.Active == 0 || c.Warmed > c.Active {
		return false
	}

	if minimum == 1 {
		return c.Warmed == c.Active
	}

	return float64(c.Warmed)/float64(c.Active) >= minimum
}

//
// WarmupPolicy
//

// WarmupPolicy sets calibrated prerequisites for starting a trial evaluation window.
// Its zero value is invalid; there are no production defaults.
type WarmupPolicy struct {
	// MinAge is the minimum age of the published trial head, independent of the first sample time.
	MinAge time.Duration
	// MinSeries is the minimum observed active-head cardinality, not a cache miss count.
	MinSeries uint64
	// MinCoverage is the minimum warmed fraction of known active targets, in (0, 1].
	MinCoverage float64
	// MinCompletedSamples is the minimum decoded input completed after the first trial sample.
	MinCompletedSamples uint64
	// MaxCacheMissFraction limits cache misses per accepted output sample over the same interval, in [0, 1].
	MaxCacheMissFraction float64
}

// validate rejects missing or out-of-range thresholds before using the gate.
func (p *WarmupPolicy) validate() error {
	if p == nil {
		return fmt.Errorf("%w: missing warmup policy", ErrPolicy)
	}

	positiveExposure := p.MinAge > 0 && p.MinSeries > 0 && p.MinCompletedSamples > 0
	if !positiveExposure {
		return fmt.Errorf("%w: warmup age, series and completed samples must be positive", ErrPolicy)
	}

	if !(p.MinCoverage > 0 && p.MinCoverage <= 1) {
		return fmt.Errorf("%w: warmup target coverage must be in (0, 1]", ErrPolicy)
	}

	if !(p.MaxCacheMissFraction >= 0 && p.MaxCacheMissFraction <= 1) {
		return fmt.Errorf("%w: warmup cache miss fraction must be in [0, 1]", ErrPolicy)
	}

	return nil
}

// warmupComparable requires ordered resource samples from one policy and workload epoch.
func warmupComparable(baseline, current *Observation) bool {
	hasEpoch := baseline.Epoch != 0 && baseline.Epoch == current.Epoch
	hasProfile := baseline.Profile != 0 && baseline.Profile == current.Profile
	if !hasEpoch || !hasProfile {
		return false
	}

	before, after := &baseline.Resource, &current.Resource
	if before.Err() != nil || after.Err() != nil {
		return false
	}

	return before.ObservedAt() >= 0 && after.ObservedAt() > before.ObservedAt() && after.Age() >= before.Age()
}

// warmupExposureReady checks deltas only after ruling out a change of head epoch and counter resets.
func warmupExposureReady(policy *WarmupPolicy, before, after *appender.LoadSnapshot) bool {
	if before.HeadEpoch == 0 || before.HeadEpoch != after.HeadEpoch {
		return false
	}

	completed := after.Completed.Calls > before.Completed.Calls && after.Completed.Samples > before.Completed.Samples
	accepted := after.AcceptedSamples > before.AcceptedSamples
	if !completed || !accepted || after.CacheMissSeries < before.CacheMissSeries {
		return false
	}

	if after.Completed.Samples-before.Completed.Samples < policy.MinCompletedSamples {
		return false
	}

	misses := after.CacheMissSeries - before.CacheMissSeries
	samples := after.AcceptedSamples - before.AcceptedSamples

	return misses <= samples && float64(misses)/float64(samples) <= policy.MaxCacheMissFraction
}

// warmupHeadReady verifies that cardinality and append observations refer to the same actual head.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func warmupHeadReady(policy *WarmupPolicy, before, after *resource.Head) bool {
	sameHead := before.ID != "" && before.ID == after.ID && before.Generation == after.Generation
	knownShards := before.Shards != 0 && before.Shards == after.Shards
	if !sameHead || !knownShards || after.CreatedAt.IsZero() {
		return false
	}

	if after.Series < policy.MinSeries || after.Series < before.Series {
		return false
	}

	oldLoad, newLoad := before.Append.Load(), after.Append.Load()
	oldHeadObserved := oldLoad.HeadID == before.ID && oldLoad.Generation == before.Generation
	newHeadObserved := newLoad.HeadID == after.ID && newLoad.Generation == after.Generation

	return oldHeadObserved && newHeadObserved && warmupExposureReady(policy, &oldLoad, &newLoad)
}

// warmupReady checks whether a validated policy can start evaluation at current.
// Baseline is the first sample of the trial head, not the pre-trial evaluation baseline.
// The caller must confirm that coverage belongs to the current trial sample before calling.
func warmupReady(policy *WarmupPolicy, baseline, current *Observation, coverage TargetCoverage) bool {
	if policy == nil || baseline == nil || current == nil {
		return false
	}

	if !coverage.meets(policy.MinCoverage) || !warmupComparable(baseline, current) {
		return false
	}

	if current.Resource.Age() < policy.MinAge {
		return false
	}

	before, after := baseline.Resource.Head(), current.Resource.Head()

	return warmupHeadReady(policy, &before, &after)
}
