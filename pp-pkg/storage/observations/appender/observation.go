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
	stripe  *observationStripe
	samples uint64
	known   bool
	stage   observationStage
	started int64
	waiting int64
}

// Admit records admission against the actual head acquired by the request and returns its locked boundary time.
func (o *Observation) Admit(headID string, generation uint64) int64 {
	r := o.stripe
	r.mu.Lock()
	now := r.owner.Now()
	r.integrate(now)
	r.profile.AdmissionWait.Observe(uint64(now - o.waiting)) // #nosec G115 // Monotonic elapsed time.
	r.load.Waiting--
	r.load.WaitingSamples -= o.samples
	r.load.Inflight++
	r.load.InflightSamples += o.samples
	r.load.Admitted.Calls++
	r.load.Admitted.Samples += o.samples

	head := r.owner.head.Load()

	for head.id != headID || head.generation != generation {
		next := &observationHead{id: headID, generation: generation, epoch: head.epoch + 1}

		if r.owner.head.CompareAndSwap(head, next) {
			break
		}

		head = r.owner.head.Load()
	}

	o.stage = observationInflight
	r.mu.Unlock()

	return now
}

// DropHA records a decoded request filtered by HA selection, before [Observation.SetInput] or admission.
func (o *Observation) DropHA(samples uint64) {
	r := o.stripe
	r.mu.Lock()
	r.load.Preparing--
	r.load.Undecoded--
	r.load.Offered.Samples += samples
	r.load.HADropped.Calls++
	r.load.HADropped.Samples += samples
	r.mu.Unlock()
}

// Finish accounts completed input and accepted output or a returned error, then releases outstanding gauges.
// It returns the boundary time shared with the concurrency integrals.
func (o *Observation) Finish(added, series, cacheMissSeries uint64, err error) int64 {
	r := o.stripe
	r.mu.Lock()
	now := o.release()

	switch {
	case err == nil:
		r.load.Completed.Calls++
		r.load.Completed.Samples += o.samples
		r.load.AcceptedSamples += added
		r.load.CacheMissSeries += cacheMissSeries
		r.profile.AcceptedSamples.Observe(added)
		r.profile.AcceptedSeries.Observe(series)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		r.load.Canceled.Calls++
		r.load.Canceled.Samples += o.samples
	default:
		r.load.Failed.Calls++
		r.load.Failed.Samples += o.samples
	}

	r.mu.Unlock()

	return now
}

// Reject accounts invalid input without treating it as a completed append.
func (o *Observation) Reject() {
	r := o.stripe
	r.mu.Lock()
	o.release()
	r.load.Rejected.Calls++
	r.load.Rejected.Samples += o.samples
	r.mu.Unlock()
}

// SetInput records decoded input counts after HA selection, or before rejecting known invalid input.
// It is called once per observation; unknown input must not be supplied as zero.
func (o *Observation) SetInput(samples, series uint64) {
	o.samples = samples
	o.known = true
	o.stripe.mu.Lock()
	o.stripe.load.Undecoded--
	o.stripe.load.Offered.Samples += samples
	o.stripe.profile.InputSamples.Observe(samples)
	o.stripe.profile.InputSeries.Observe(series)
	o.stripe.mu.Unlock()
}

// Wait moves a decoded, non-HA-dropped request to the admission queue and returns its locked boundary time.
func (o *Observation) Wait() int64 {
	r := o.stripe
	r.mu.Lock()
	now := r.owner.Now()
	r.integrate(now)
	r.load.Preparing--
	r.load.Waiting++
	r.load.WaitingSamples += o.samples
	o.stage = observationWaiting
	o.waiting = now
	r.mu.Unlock()

	return now
}

// release updates concurrency integrals and removes the call from its current outstanding gauges.
// It also counts calls with an unknown input sample count.
// The caller must hold the stripe's mutex and invoke this method only once per observation.
func (o *Observation) release() int64 {
	r := o.stripe
	now := r.owner.Now()
	r.integrate(now)
	r.profile.Latency.Observe(uint64(now - o.started)) // #nosec G115 // Monotonic elapsed time.

	switch o.stage {
	case observationPreparing:
		r.load.Preparing--
	case observationWaiting:
		r.profile.AdmissionWait.Observe(uint64(now - o.waiting)) // #nosec G115 // Monotonic elapsed time.
		r.load.Waiting--
		r.load.WaitingSamples -= o.samples
	case observationInflight:
		r.load.Inflight--
		r.load.InflightSamples -= o.samples
	}

	if !o.known {
		r.load.Undecoded--
		r.load.UnknownSamples++
	}

	return now
}
