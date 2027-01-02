package head

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp/go/storage/head/task"
	"github.com/prometheus/prometheus/pp/go/util/locker"
)

type laneShard struct {
	id     uint16
	closed atomic.Bool
}

func (s *laneShard) ShardID() uint16 { return s.id }
func (s *laneShard) Close() error {
	s.closed.Store(true)
	return nil
}

func laneHead() *Head[*laneShard, *laneShard] {
	return NewHead("lane", []*laneShard{{id: 0}, {id: 1}}, func(s *laneShard, _ uint16) *laneShard { return s }, nil, 1, nil)
}

func TestReadLaneOptInAndReuse(t *testing.T) {
	for _, setting := range []string{"", "0", "true", "1"} {
		t.Run("setting="+setting, func(t *testing.T) {
			t.Setenv("PROMPP_HEAD_READ_LANE", setting)
			h := laneHead()
			defer h.Close()
			enabled := setting == "1"
			require.Equal(t, enabled, h.readTaskChs != nil)
			require.Equal(t, int64((defaultNumberOfWorkers+ExtraWorkers)*2), h.Concurrency())
			for _, name := range []string{"lss_query_instant_query_selector", "data_storage_query_instant_querier", "lss_label_values_querier"} {
				job := h.CreateTask(name, nil)
				require.Equal(t, enabled, job.ReadLane())
				job.Reset(nil, nil)
				require.False(t, job.ReadLane())
				h.PutTask(job)
			}
			for _, name := range []string{"lss_input_relabeling", "data_storage_append_inner_series", "data_storage_load_and_query_series_data", "lss_label_values_chunk_querier", "lss_label_values_querier_suffix", "unknown"} {
				job := h.CreateTask(name, nil)
				require.False(t, job.ReadLane(), name)
				h.PutTask(job)
			}
		})
	}
}

func TestReadLaneBypassesBusyWorkers(t *testing.T) {
	t.Setenv("PROMPP_HEAD_READ_LANE", "1")
	h := laneHead()
	defer h.Close()
	release, err := h.AcquireQuery(t.Context())
	require.NoError(t, err)
	defer release()

	// A channel barrier, not a timing threshold, saturates regular workers
	// on both shards. The deadline only bounds a broken implementation.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	gate := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(gate) })
	defer unblock()
	started := make(chan struct{}, h.Concurrency())
	var jobs []*task.Generic[*laneShard]
	for range defaultNumberOfWorkers + ExtraWorkers {
		job := h.CreateTask("lss_input_relabeling", func(*laneShard) error {
			started <- struct{}{}
			<-gate
			return nil
		})
		jobs = append(jobs, job)
		h.Enqueue(job)
	}
	for range h.Concurrency() {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("regular workers did not start")
		}
	}
	// A single-shard request, even with a recognized name, must go through
	// the normal queue. It remains pending until we release the writers.
	single := h.CreateTask("data_storage_query_instant_querier", func(*laneShard) error { return nil })
	h.EnqueueOnShard(single, 1)
	require.Len(t, h.taskChs[1], 1)
	jobs = append(jobs, single)

	seen := make(chan uint16, 2)
	read := h.CreateTask("data_storage_query_instant_querier", func(s *laneShard) error {
		seen <- s.id
		return nil
	})
	h.Enqueue(read)
	var ids []uint16
	for range 2 {
		select {
		case id := <-seen:
			ids = append(ids, id)
		case <-ctx.Done():
			t.Fatal("instant read blocked behind ordinary work")
		}
	}
	require.ElementsMatch(t, []uint16{0, 1}, ids)
	require.NoError(t, read.Wait())
	h.PutTask(read)
	unblock()
	for _, job := range jobs {
		require.NoError(t, job.Wait())
		h.PutTask(job)
	}
}

func TestReadLaneCloseWaitsForOutstandingQuery(t *testing.T) {
	t.Setenv("PROMPP_HEAD_READ_LANE", "1")
	h := laneHead()
	defer h.Close()
	release, err := h.AcquireQuery(t.Context())
	require.NoError(t, err)
	finish := sync.OnceFunc(release)
	defer finish()
	gate := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(gate) })
	defer unblock()
	entered := make(chan struct{}, 2)
	first := h.CreateTask("lss_label_values_querier", func(*laneShard) error {
		entered <- struct{}{}
		<-gate
		return nil
	})
	h.Enqueue(first)
	<-entered
	<-entered
	next := h.CreateTask("lss_query_instant_query_selector", func(*laneShard) error { return nil })
	h.Enqueue(next)
	for id, n := range h.RangeQueueSize() {
		require.Equal(t, 1, n, "shard %d", id)
	}
	closed := make(chan error, 1)
	go func() { closed <- h.Close() }()
	unblock()
	for _, r := range []*task.Generic[*laneShard]{first, next} {
		require.NoError(t, r.Wait())
		h.PutTask(r)
	}
	for _, s := range h.shards {
		require.False(t, s.closed.Load())
	}
	finish()
	require.NoError(t, <-closed)
	for _, s := range h.shards {
		require.True(t, s.closed.Load())
	}
	_, err = h.AcquireQuery(context.Background())
	require.ErrorIs(t, err, locker.ErrSemaphoreClosed)
}
