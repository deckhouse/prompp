package autosharding

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// BenchmarkCoreQualifiedObservation includes cloning a fixed-size baseline before a qualified decision.
// It excludes snapshot collection and does not measure a production sampling loop or head transitions.
func BenchmarkCoreQualifiedObservation(b *testing.B) {
	cases := []struct {
		name    string
		wait    time.Duration
		execute time.Duration
		action  Action
	}{
		{"increase", 64 * time.Millisecond, 8 * time.Millisecond, Increase},
		{"decrease", time.Millisecond, 7 * time.Millisecond, Decrease},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			fixture := newCoreFixture(b)
			fixture.policy.UpWindows, fixture.policy.DownWindows = 1, 1
			fixture.restart()
			baseline := *fixture.core
			input := fixture.prepare(tc.wait, tc.execute, 8*time.Millisecond)
			require.Equal(b, tc.action, fixture.core.Observe(&input).Action)
			var decision Decision
			b.ReportAllocs()

			for b.Loop() {
				state := baseline
				decision = state.Observe(&input)
			}

			require.Equal(b, tc.action, decision.Action)
		})
	}
}

// BenchmarkWindowQualification measures immutable deltas and bounds with resource/query eligibility.
func BenchmarkWindowQualification(b *testing.B) {
	fixture := newCoreFixture(b)
	before := fixture.capture().Observation
	after := fixture.prepare(64*time.Millisecond, 8*time.Millisecond, 8*time.Millisecond)
	var reason Reason
	var measured window
	b.ReportAllocs()

	for b.Loop() {
		measured, reason = newWindow(&before, &after.Observation, after.Now, &fixture.policy)
	}

	require.Equal(b, reasonQualified, reason)
	require.Equal(b, uint64(2), measured.latency.Count)
}
