package stagestats

//
// Lap
//

// Lap accounts consecutive stages: each [Lap.Mark] accounts the time since the previous mark (or the start)
// to the stage, so N stages take N+1 clock readings and their sum is the total time without gaps.
type Lap struct {
	stripe Stripe
	start  int64
	prev   int64
	clock  Clock
}

// Enabled reports whether the [Lap] accounts stages. A nil [Lap] is disabled.
func (l *Lap) Enabled() bool {
	return l != nil && l.stripe.Enabled()
}

// Mark accounts the time since the previous mark to the stage. A nil or disabled [Lap] does nothing.
func (l *Lap) Mark(stage Stage) {
	if !l.Enabled() {
		return
	}

	l.MarkAt(stage, l.now())
}

// MarkAt accounts a shared boundary from the clock supplied to [Stripe.StartAt], without reading it again.
func (l *Lap) MarkAt(stage Stage, now int64) {
	if !l.Enabled() {
		return
	}

	l.stripe.Observe(stage, now-l.prev)
	l.prev = now
}

// SinceMicroseconds returns the time elapsed since the start of the [Lap] in fractional microseconds.
func (l *Lap) SinceMicroseconds() float64 {
	return l.SinceMicrosecondsAt(l.now())
}

// SinceMicrosecondsAt returns the elapsed microseconds at a shared boundary from the same clock as the start.
func (l *Lap) SinceMicrosecondsAt(now int64) float64 {
	return float64(now-l.start) / 1e3
}

// now reads the lap's clock, or the monotonic system clock for a lap started with [Stripe.Start].
func (l *Lap) now() int64 {
	if l.clock != nil {
		return l.clock.Now()
	}

	return Now()
}
