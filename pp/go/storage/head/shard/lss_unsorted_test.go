package shard

import (
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/model"
)

func appendSnapshotSeries(t *testing.T, l *LSS, instance string) cppbridge.FindOrEmplaceResult {
	t.Helper()
	var added cppbridge.FindOrEmplaceResult
	require.NoError(t, l.WithLock(func(target, _ *cppbridge.LabelSetStorage) error {
		added = target.FindOrEmplace(model.LabelSetFromPairs("__name__", "snapshot_test", "instance", instance))
		if added.LssHasReallocations {
			l.ResetSnapshot()
		}
		return nil
	}))
	return added
}

func readSnapshotIDs(l *LSS, sorted bool) (*cppbridge.LabelSetSnapshot, []uint32, error) {
	selectIDs := l.QueryUnsortedSelector
	if sorted {
		selectIDs = l.QuerySelector
	}
	selector, snapshot, err := selectIDs(0, []model.LabelMatcher{
		{Name: "__name__", Value: "snapshot_test", MatcherType: model.MatcherTypeExactMatch},
	})
	if err != nil || selector == 0 {
		return snapshot, nil, err
	}
	result := snapshot.Query(selector, sorted)
	defer result.Close()
	return snapshot, slices.Clone(result.IDs()), nil
}

func TestLSSUnsortedThenSorted(t *testing.T) {
	l := NewLSS()
	z := appendSnapshotSeries(t, l, "z").LabelSetID
	a := appendSnapshotSeries(t, l, "a").LabelSetID
	var metadata *cppbridge.LabelSetSnapshot
	require.NoError(t, l.QueryLabelNames(0, nil, func(_ uint16, snapshot *cppbridge.LabelSetSnapshot, values []string) {
		metadata = snapshot
		require.Equal(t, []string{"__name__", "instance"}, values)
	}))
	require.NoError(t, l.QueryLabelValues(0, "instance", nil, func(_ uint16, snapshot *cppbridge.LabelSetSnapshot, values []string) {
		require.Same(t, metadata, snapshot)
		require.Equal(t, []string{"a", "z"}, values)
	}))
	unsorted, ids, err := readSnapshotIDs(l, false)
	require.NoError(t, err)
	require.Equal(t, []uint32{z, a}, ids)
	require.Same(t, metadata, unsorted)
	require.Nil(t, l.snapshot)
	before, _ := l.AllocatedMemory()

	sorted, ids, err := readSnapshotIDs(l, true)
	require.NoError(t, err)
	require.NotSame(t, unsorted, sorted)
	require.Equal(t, []uint32{a, z}, ids)
	after, _ := l.AllocatedMemory()
	require.Greater(t, after, before, "the first sorted read should allocate the native sorting index")

	again, ids, err := readSnapshotIDs(l, false)
	require.NoError(t, err)
	require.Same(t, unsorted, again)
	require.Equal(t, []uint32{z, a}, ids)

	require.NoError(t, l.WithLock(func(_, _ *cppbridge.LabelSetStorage) error {
		l.ResetSnapshot()
		return nil
	}))
	require.Nil(t, l.snapshot)
	require.Nil(t, l.unsortedSnapshot)
	b := appendSnapshotSeries(t, l, "b").LabelSetID
	newSorted, ids, err := readSnapshotIDs(l, true)
	require.NoError(t, err)
	require.NotSame(t, sorted, newSorted)
	require.Equal(t, []uint32{a, b, z}, ids)
	newUnsorted, ids, err := readSnapshotIDs(l, false)
	require.NoError(t, err)
	require.NotSame(t, unsorted, newUnsorted)
	require.Equal(t, []uint32{z, a, b}, ids)
}

func TestLSSUnsortedAppendWithoutSortingIndex(t *testing.T) {
	l := NewLSS()
	var previous *cppbridge.LabelSetSnapshot
	var moved, reused bool
	for i := range 256 {
		instance := strconv.Itoa(i)
		added := appendSnapshotSeries(t, l, instance)
		current, ids, err := readSnapshotIDs(l, false)
		require.NoError(t, err)
		require.Len(t, ids, i+1)
		require.Equal(t, added.LabelSetID, ids[i])
		require.Nil(t, l.snapshot)
		if previous != nil {
			if added.LssHasReallocations {
				moved = true
				require.NotSame(t, previous, current)
			} else {
				reused = true
				require.Same(t, previous, current)
			}
		}
		// Seeing the ID in the postings alone does not establish that the
		// snapshot can still decode its labels after the append.
		found := false
		require.NoError(t, current.RangeLabelSet(added.LabelSetID, func(label cppbridge.Label) error {
			if label.Name == "instance" {
				found = true
				require.Equal(t, instance, label.Value)
			}
			return nil
		}))
		require.True(t, found)
		previous = current
	}
	require.True(t, moved)
	require.True(t, reused)
}

func TestLSSUnsortedConcurrentFirstRead(t *testing.T) {
	l := NewLSS()
	z := appendSnapshotSeries(t, l, "z").LabelSetID
	a := appendSnapshotSeries(t, l, "a").LabelSetID
	var wg sync.WaitGroup
	start := make(chan struct{})
	var snapshots [24]*cppbridge.LabelSetSnapshot
	for i := range snapshots {
		wg.Go(func() {
			<-start
			if i%3 == 2 {
				l.AllocatedMemory()
				return
			}
			sorted := i%3 == 1
			want := []uint32{z, a}
			if sorted {
				want = []uint32{a, z}
			}
			snapshot, ids, err := readSnapshotIDs(l, sorted)
			if err != nil || !slices.Equal(ids, want) {
				t.Errorf("sorted=%v, ids=%v, err=%v", sorted, ids, err)
			}
			snapshots[i] = snapshot
		})
	}
	close(start)
	wg.Wait()
	require.NotSame(t, snapshots[0], snapshots[1])
	for i, snapshot := range snapshots {
		if i%3 != 2 {
			require.Same(t, snapshots[i%3], snapshot)
		}
	}
}

// A label-only view must never index a missing rank table, even if a
// future caller asks for ordering or tries to reuse it during rotation.
func TestLSSUnsortedRejectsOrderedUse(t *testing.T) {
	l := NewLSS()
	appendSnapshotSeries(t, l, "z")
	appendSnapshotSeries(t, l, "a")
	sel, snap, err := l.QueryUnsortedSelector(0, []model.LabelMatcher{{Name: "__name__", Value: "snapshot_test", MatcherType: model.MatcherTypeExactMatch}})
	require.NoError(t, err)
	require.NotZero(t, sel)
	require.NotNil(t, snap)
	result := snap.Query(sel, true)
	defer result.Close()
	require.Equal(t, cppbridge.LSSQueryStatusMissingSortIndex, result.Status())
	require.Empty(t, result.IDs())
	require.PanicsWithValue(t, "cppbridge: copying series requires a full label-set snapshot", func() { snap.CopyAddedSeries(nil, nil) })
}
