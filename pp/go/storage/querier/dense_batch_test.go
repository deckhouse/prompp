package querier

import "testing"

// A one-row consumer should not pay for the wider scratch buffer in
// native serialization. Check tail bounds and rows crossing the switch.
func TestDenseBatchBoundaries(t *testing.T) {
	for _, tc := range []struct {
		first, end, want int
		budget           uint64
	}{
		{0, 1, 1, 16 << 10},
		{0, 2000, 64, 16 << 10},
		{1, 66, 65, 16 << 10},
		{63, 1000, 127, 16 << 10},
		{64, 800, 256, 32 << 10},
		{256, 257, 257, 32 << 10},
	} {
		if batchEnd(tc.first, tc.end) != tc.want || batchBudget(tc.first) != tc.budget {
			t.Fatalf("unexpected label prefix %+v", tc)
		}
	}
}
