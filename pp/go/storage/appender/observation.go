package appender

import (
	"context"
	"errors"
)

// observationStage identifies the outstanding part of an append call's lifecycle.
type observationStage uint8

const (
	// observationPreparing covers decoding and HA selection before admission.
	observationPreparing observationStage = iota
	// observationWaiting covers waiting for active-head admission.
	observationWaiting
	// observationInflight covers execution under the active-head admission lock.
	observationInflight
)

// Observation owns exactly one call's lifecycle. Only one copy may be used after [Observations.Begin].
type Observation struct {
	owner   *Observations
	samples uint64
	known   bool
	stage   observationStage
}

// Admit records admission against the actual head acquired by the request.
func (o *Observation) Admit(headID string, generation uint64) {
	r := o.owner
	r.mu.Lock()
	r.integrate()
	r.load.Waiting--
	r.load.WaitingSamples -= o.samples
	r.load.Inflight++
	r.load.InflightSamples += o.samples
	r.load.Admitted.Calls++
	r.load.Admitted.Samples += o.samples

	if r.load.HeadID != headID || r.load.Generation != generation {
		r.load.HeadID = headID
		r.load.Generation = generation
		r.load.HeadEpoch++
	}

	o.stage = observationInflight
	r.mu.Unlock()
}

// Finish accounts completed input and accepted output or a returned error, then releases outstanding gauges.
func (o *Observation) Finish(added uint64, err error) {
	r := o.owner
	r.mu.Lock()
	o.release()

	switch {
	case err == nil:
		r.load.Completed.Calls++
		r.load.Completed.Samples += o.samples
		r.load.AcceptedSamples += added
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		r.load.Canceled.Calls++
		r.load.Canceled.Samples += o.samples
	default:
		r.load.Failed.Calls++
		r.load.Failed.Samples += o.samples
	}

	r.mu.Unlock()
}

// Reject accounts invalid input or an HA drop without treating it as a completed append.
func (o *Observation) Reject() {
	r := o.owner
	r.mu.Lock()
	o.release()
	r.load.Rejected.Calls++
	r.load.Rejected.Samples += o.samples
	r.mu.Unlock()
}

// SetSamples records the decoded input count before the request waits for admission.
func (o *Observation) SetSamples(samples uint64) {
	o.samples = samples
	o.known = true
	o.owner.mu.Lock()
	o.owner.load.Offered.Samples += samples
	o.owner.mu.Unlock()
}

// Wait moves a decoded, non-HA-dropped request to the admission queue.
func (o *Observation) Wait() {
	r := o.owner
	r.mu.Lock()
	r.integrate()
	r.load.Preparing--
	r.load.Waiting++
	r.load.WaitingSamples += o.samples
	o.stage = observationWaiting
	r.mu.Unlock()
}

// release updates concurrency integrals and removes the call from its current outstanding gauges.
// It also counts calls with an unknown input sample count.
// The caller must hold the owner's mutex and invoke this method only once per observation.
func (o *Observation) release() {
	r := o.owner
	r.integrate()

	switch o.stage {
	case observationPreparing:
		r.load.Preparing--
	case observationWaiting:
		r.load.Waiting--
		r.load.WaitingSamples -= o.samples
	case observationInflight:
		r.load.Inflight--
		r.load.InflightSamples -= o.samples
	}

	if !o.known {
		r.load.UnknownSamples++
	}
}
