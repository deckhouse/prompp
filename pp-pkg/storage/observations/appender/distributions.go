package appender

import "github.com/prometheus/prometheus/pp-pkg/storage/observations"

//
// Distributions
//

// Distributions stores cumulative append sizes and monotonic durations in fixed-memory histograms.
// Series are decoded input entries, not unique label sets or newly inserted series.
// Durations use nanoseconds internally; metric export converts them to seconds.
type Distributions struct {
	InputSamples    observations.Histogram
	InputSeries     observations.Histogram
	AcceptedSamples observations.Histogram
	AcceptedSeries  observations.Histogram
	AdmissionWait   observations.Histogram
	Latency         observations.Histogram
}

// Merge adds disjoint stripe observations with the same histogram schema.
func (d *Distributions) Merge(other *Distributions) {
	d.InputSamples.Merge(&other.InputSamples)
	d.InputSeries.Merge(&other.InputSeries)
	d.AcceptedSamples.Merge(&other.AcceptedSamples)
	d.AcceptedSeries.Merge(&other.AcceptedSeries)
	d.AdmissionWait.Merge(&other.AdmissionWait)
	d.Latency.Merge(&other.Latency)
}

//
// ProfileSnapshot
//

// ProfileSnapshot captures distributions and lifecycle counters at one observation boundary.
// Consumers must discard windows crossing the head epoch returned by [ProfileSnapshot.Load].
type ProfileSnapshot struct {
	observedAt    int64
	load          LoadSnapshot
	distributions Distributions
}

// Distributions returns a copy of the append size and latency distributions.
func (s *ProfileSnapshot) Distributions() Distributions {
	return s.distributions
}

// Load returns a copy of the lifecycle counters, live integrals and actual-head identity.
func (s *ProfileSnapshot) Load() LoadSnapshot {
	return s.load
}

// ObservedAt returns the snapshot boundary in the observation owner's monotonic nanosecond domain.
func (s *ProfileSnapshot) ObservedAt() int64 {
	return s.observedAt
}
