package querier

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/prometheus/prometheus/pp/go/util/stagestats"
)

const (
	instantEnqueueToStart stagestats.Stage = iota
	instantIndex
	instantValues
	instantShardOther
	instantFinishToWait
)

func newInstantPathRecorder(r prometheus.Registerer, source string) *stagestats.Recorder {
	return stagestats.NewRecorder(r, stagestats.Opts{
		Name: "prompp_querier_query_instant_path",
		Help: "Elapsed time from enqueue to Wait return for fused instant selections, " +
			"split using the last shard to finish, including unsuccessful attempts.",
		ConstLabels: prometheus.Labels{"source": source, "operation": operationNames[operationSelectInstant]},
	}, []string{
		instantEnqueueToStart: "enqueue_to_start",
		instantIndex:          lssQueryStageName,
		instantValues:         "data_storage_query",
		instantShardOther:     "shard_other",
		instantFinishToWait:   "finish_to_wait",
	})
}

func finishInstantShard(slots stagestats.ShardSlots, id uint16) {
	slots.Set(id, slotInstantFinish, stagestats.Now())
}

// observeInstantPath runs only after all primary tasks have completed. Adding
// the existing maxima for LSS and value lookup would combine different shards
// and can exceed the caller's latency. Use one row for the entire breakdown.
// The leading interval includes enqueue fan-out, queueing and scheduling.
// The trailing interval includes waking the caller and collecting task errors.
// Every segment gets one observation, even when a lookup found no matching
// series. Deferred disk loads happen after Wait and retain their own timer.
func (m *Metrics) observeInstantPath(slots stagestats.ShardSlots, enqueued, waited int64) {
	if len(slots) == 0 {
		return
	}
	last := &slots[0]
	for i := 1; i < len(slots); i++ {
		if slots[i][slotInstantFinish] > last[slotInstantFinish] {
			last = &slots[i]
		}
	}
	start, finish := last[slotInstantStart], last[slotInstantFinish]
	if finish == 0 {
		// No callback ran. There is no worker timeline to publish.
		return
	}
	index, values := last[slotLSS], last[slotDataStorageQuery]
	stripe := m.instantPath.RandomStripe()
	stripe.Observe(instantEnqueueToStart, start-enqueued)
	stripe.Observe(instantIndex, index)
	stripe.Observe(instantValues, values)
	stripe.Observe(instantShardOther, finish-start-index-values)
	stripe.Observe(instantFinishToWait, waited-finish)
}
