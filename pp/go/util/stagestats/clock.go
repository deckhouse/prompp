package stagestats

import "time"

// epoch is the reference point of [Now].
var epoch = time.Now()

// Clock supplies monotonic nanoseconds relative to a fixed origin.
// All boundaries of a [Lap] must use the same Clock.
type Clock interface {
	Now() int64
}

// Now returns the monotonic time in nanoseconds since the package initialization.
// It does not depend on the system wall clock changes.
func Now() int64 {
	return int64(time.Since(epoch))
}
