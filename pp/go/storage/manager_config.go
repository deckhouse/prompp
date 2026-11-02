package storage

import "sync/atomic"

// shardCountPinned marks a manual pin alongside the effective uint16 shard count.
const shardCountPinned uint32 = 1 << 16

// Config holds the effective shard count and manual pin for [Manager] in one atomic snapshot.
type Config struct {
	numberOfShards uint32
}

// NewConfig initializes an unpinned [Config] from the startup seed.
func NewConfig(numberOfShards uint16) *Config {
	if numberOfShards == 0 {
		numberOfShards = DefaultNumberOfShards
	}

	return &Config{numberOfShards: uint32(numberOfShards)}
}

// NumberOfShards returns the effective shard count.
func (c *Config) NumberOfShards() uint16 {
	return uint16(atomic.LoadUint32(&c.numberOfShards)) // #nosec G115 // upper bits contain the pin flag
}

// PinnedNumberOfShards returns the manual target, or zero when no manual pin is active.
func (c *Config) PinnedNumberOfShards() uint16 {
	state := atomic.LoadUint32(&c.numberOfShards)
	if state&shardCountPinned == 0 {
		return 0
	}

	return uint16(state) // #nosec G115 // upper bits contain the pin flag
}

// SetNumberOfShards updates the count and pin together, reporting only an effective count change.
func (c *Config) SetNumberOfShards(numberOfShards uint16, pinned bool) bool {
	if numberOfShards == 0 {
		numberOfShards = DefaultNumberOfShards
	}

	state := uint32(numberOfShards)
	if pinned {
		state |= shardCountPinned
	}

	previous := atomic.SwapUint32(&c.numberOfShards, state)

	return uint16(previous) != numberOfShards // #nosec G115 // upper bits contain the pin flag
}
