package querier

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp/go/util/stagestats"
)

func TestInstantPathUsesOneShard(t *testing.T) {
	registry := prometheus.NewRegistry()
	m := &Metrics{instantPath: newInstantPathRecorder(registry, QueryableAppenderSource)}
	slots := stagestats.NewShardSlots(3)
	// One worker has the most index work, another has the most data work,
	// but a third worker ends last. Adding maxima would overstate elapsed time.
	slots[0][slotInstantStart], slots[0][slotInstantFinish], slots[0][slotLSS] = 101, 194, 90
	slots[1][slotInstantStart], slots[1][slotInstantFinish], slots[1][slotDataStorageQuery] = 110, 196, 80
	slots[2][slotInstantStart], slots[2][slotInstantFinish] = 140, 200
	slots[2][slotLSS], slots[2][slotDataStorageQuery] = 20, 30
	m.observeInstantPath(slots, 100, 210)
	slots.Reset()
	// A failed selector executes no data read. The count still advances
	// and the previous values from these pooled rows must not leak.
	slots[0][slotInstantStart], slots[0][slotInstantFinish], slots[0][slotLSS] = 305, 315, 10
	m.observeInstantPath(slots, 300, 318)
	slots.Reset()
	m.observeInstantPath(slots, 400, 401)
	m.observeInstantPath(nil, 402, 403)
	families, err := registry.Gather()
	require.NoError(t, err)
	require.Len(t, families, 2)
	expected := map[string]float64{
		"enqueue_to_start": 45, "lss_query": 30, "data_storage_query": 30, "shard_other": 10, "finish_to_wait": 13,
	}
	for _, family := range families {
		require.Len(t, family.Metric, len(expected))
		for _, metric := range family.Metric {
			labels := make(map[string]string)
			for _, label := range metric.Label {
				labels[label.GetName()] = label.GetValue()
			}
			require.Equal(t, QueryableAppenderSource, labels["source"])
			require.Equal(t, "select_instant", labels["operation"])
			require.Contains(t, expected, labels["stage"])
			value := metric.GetCounter().GetValue()
			switch family.GetName() {
			case "prompp_querier_query_instant_path_duration_nanoseconds_total":
				require.Equal(t, expected[labels["stage"]], value)
			case "prompp_querier_query_instant_path_executions_total":
				require.Equal(t, float64(2), value)
			default:
				t.Fatalf("unexpected family %q", family.GetName())
			}
		}
	}
}
