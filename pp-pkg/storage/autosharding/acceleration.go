package autosharding

import (
	"fmt"
	"time"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/resource"
)

const (
	// probeStepFactor doubles the last useful upward step or halves the current shard count.
	probeStepFactor = 2
	// minAcceptedUpscaleSteps requires more than one useful trial before geometric growth.
	minAcceptedUpscaleSteps = 2
)

// AccelerationPolicy limits experimental proposals; it never bypasses transition admission.
// MaxJump is the greatest permitted change in shard count, not an absolute shard limit.
// StrongAppendP95 is a lower-bound test, stricter than ordinary pressure, for geometric growth.
// CoarseDownWindows counts consecutive reserve windows, including the ordinary downscale confirmations.
type AccelerationPolicy struct {
	StrongAppendP95     time.Duration
	MinAcceptedUpscales uint32
	CoarseDownWindows   uint32
	MaxJump             uint16
}

// validate rejects missing experimental thresholds and weaker-than-neighbor guards.
func (a *AccelerationPolicy) validate(policy *Policy) error {
	if a.MaxJump < probeStepFactor || a.MinAcceptedUpscales < minAcceptedUpscaleSteps {
		return fmt.Errorf("%w: accelerated jump size or accepted steps", ErrPolicy)
	}

	if a.StrongAppendP95 <= policy.AppendP95 || a.StrongAppendP95 >= policy.AppendSafetyP95 {
		return fmt.Errorf("%w: strong append pressure must be between target and safety", ErrPolicy)
	}

	if a.CoarseDownWindows <= policy.DownWindows {
		return fmt.Errorf("%w: coarse downscale requires more reserve windows", ErrPolicy)
	}

	return nil
}

// ProbeProfile binds evidence to the current policy, calibrated workload and CPU budget.
// Profile is the caller's nonzero [Observation.Profile], not a head ID or just a config file revision.
// When supplying acceleration evidence, the caller must change it on leaving the measured workload envelope,
// including changes in worker/admission, WAL, offered load, append/cache and query mix.
type ProbeProfile struct {
	Epoch   uint64
	Profile uint64
	CPU     resource.CPUBudget
}

// matches checks the explicit evidence identity against the current qualified window's endpoint.
func (p *ProbeProfile) matches(point *Observation) bool {
	return p.Epoch == point.Epoch && p.Profile == point.Profile && p.CPU == point.Resource.Process().Budget
}

// ProfileHint is an optional, versioned upward suggestion for one measured starting shard count.
// ValidUntil is exclusive and uses the same clock as [Input.Now]. Zero values do not apply.
type ProfileHint struct {
	Profile    ProbeProfile
	From       uint16
	Target     uint16
	ValidUntil int64
}

// target returns zero if the hint cannot propose a bounded, genuinely non-neighbor step.
func (h *ProfileHint) target(input *Input, current uint16, policy *Policy, maxJump uint16) uint16 {
	if h.From != current || h.Target <= current || h.Target > policy.MaxShards || input.Now >= h.ValidUntil {
		return 0
	}

	step := h.Target - current
	if step < probeStepFactor || step > maxJump || !h.Profile.matches(&input.Observation) {
		return 0
	}

	return h.Target
}

// UpscaleProgress records consecutive published upward trials accepted by [Evaluator] under one [ProbeProfile].
// PublicationAt is the actual publication of the last accepted trial, not its evaluation or request time.
// The owner discards the streak on manual or downward reshard, lost comparability or an unaccepted trial.
type UpscaleProgress struct {
	Profile        ProbeProfile
	PublicationAt  int64
	AcceptedSteps  uint32
	PreviousShards uint16
	CurrentShards  uint16
}

// target doubles the last useful step in a wider integer type and bounds it before narrowing.
func (p *UpscaleProgress) target(c *Core, input *Input, current uint16) uint16 {
	if !input.PublicationKnown || p.PublicationAt != input.LastReshardAt || p.PublicationAt != c.lastReshard {
		return 0
	}

	if p.AcceptedSteps < c.acceleration.MinAcceptedUpscales || p.CurrentShards != current ||
		p.PreviousShards < c.policy.MinShards || p.PreviousShards >= current {
		return 0
	}

	if !p.Profile.matches(&input.Observation) {
		return 0
	}

	delta := min(uint32(c.acceleration.MaxJump), probeStepFactor*uint32(current-p.PreviousShards))
	target := min(uint32(c.policy.MaxShards), uint32(current)+delta)
	if target-uint32(current) < probeStepFactor {
		return 0
	}

	return uint16(target) // #nosec G115 -- bounded by the uint16 policy maximum.
}

// AccelerationInput contains immutable owner evidence for one call to [Core.Observe].
// Missing or inapplicable evidence does not prevent adjacent probes.
type AccelerationInput struct {
	Hint    ProfileHint
	Upscale UpscaleProgress
}

// acceleratedTarget picks one possible jump without changing confirmations or publication history.
func (c *Core) acceleratedTarget(input *Input, neighbor *Decision) (uint16, Reason) {
	current := neighbor.CurrentShards
	if neighbor.Action == Decrease {
		half := max(c.policy.MinShards, current/probeStepFactor)
		if step := current - half; step >= probeStepFactor && step <= c.acceleration.MaxJump {
			return half, reasonCoarseDown
		}

		return 0, reasonQualified
	}

	evidence := input.Acceleration
	if evidence == nil {
		return 0, reasonQualified
	}

	if target := evidence.Hint.target(input, current, &c.policy, c.acceleration.MaxJump); target != 0 {
		return target, reasonProfileHint
	}

	if c.strongUp >= c.policy.UpWindows {
		return evidence.Upscale.target(c, input, current), reasonGeometricUp
	}

	return 0, reasonQualified
}

// accelerationBackoff rejects exact or directional large probes without excluding untested neighbors.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (c *Core) accelerationBackoff(input *Input, action Action, target uint16, proposal Reason) Reason {
	reason := reasonQualified
	for i := range input.Rejected {
		rejected := &input.Rejected[i]
		if !rejected.matches(&input.Observation) {
			continue
		}

		sameDirection := rejected.coarseDirection() == action
		if !sameDirection && rejected.Target != target {
			continue
		}

		if rejected.At < 0 || rejected.At > input.Now {
			return reasonClock
		}

		if !elapsed(input.Now, rejected.At, c.policy.Backoff) {
			reason = reasonBackoff

			continue
		}

		// A retained rejection disqualifies the same profile hint, even after directional backoff.
		if proposal == reasonProfileHint && rejected.Target == target {
			reason = reasonBackoff
		}

		// An expired rejection cannot revive the geometric streak that preceded it.
		if sameDirection && proposal == reasonGeometricUp && rejected.At >= input.Acceleration.Upscale.PublicationAt {
			reason = reasonBackoff
		}
	}

	return reason
}

// selectProbe upgrades a neighbor when extra evidence permits it, otherwise checks the neighbor's own backoff.
func (c *Core) selectProbe(input *Input, neighbor Decision) (Decision, Reason) {
	if c.acceleration.MaxJump != 0 {
		target, proposal := c.acceleratedTarget(input, &neighbor)
		if target != 0 {
			switch c.accelerationBackoff(input, neighbor.Action, target, proposal) {
			case reasonQualified:
				if proposal == reasonCoarseDown && c.down < c.acceleration.CoarseDownWindows {
					return neighbor, reasonConfirmingDown
				}

				neighbor.CandidateShards, neighbor.Reason = target, proposal

				return neighbor, reasonQualified
			case reasonClock:
				return neighbor, reasonClock
			}
		}
	}

	return neighbor, c.qualifyTarget(input, neighbor.CandidateShards)
}

// coarseDirection reports the direction only when the source and target describe a non-neighbor probe.
func (r *Rejection) coarseDirection() Action {
	if r.From == 0 || r.Target == 0 {
		return Hold
	}

	if r.Target > r.From && r.Target-r.From >= probeStepFactor {
		return Increase
	}

	if r.From > r.Target && r.From-r.Target >= probeStepFactor {
		return Decrease
	}

	return Hold
}

// matches restricts backoff to rejections under the same explicit workload, policy and CPU budget.
func (r *Rejection) matches(point *Observation) bool {
	return r.Epoch == point.Epoch && r.Profile == point.Profile && r.CPU == point.Resource.Process().Budget
}
