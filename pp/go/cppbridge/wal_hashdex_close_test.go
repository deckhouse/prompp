package cppbridge

import (
	"runtime"
	"testing"
	"unsafe"

	"github.com/golang/snappy"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/prompb"
)

func TestWALProtobufHashdexClose(t *testing.T) {
	req := &prompb.WriteRequest{Timeseries: []prompb.TimeSeries{{
		Labels: []prompb.Label{
			{Name: "__name__", Value: "hashdex_test"},
			{Name: "__replica__", Value: "replica-a"},
			{Name: "cluster", Value: "cluster-a"},
		},
		Samples: []prompb.Sample{{Timestamp: 1654608420000, Value: 42}},
	}}}
	raw, err := req.Marshal()
	require.NoError(t, err)
	data, err := NewWALSnappyProtobufHashdex(snappy.Encode(nil, raw), DefaultWALHashdexLimits())
	require.NoError(t, err)
	h := data.(*WALProtobufHashdex)
	require.NotZero(t, h.hashdex)
	cluster, replica := h.Cluster(), h.Replica()
	// HA tracker stores both strings beyond the lifetime of the native data.
	require.False(t, unsafe.StringData(cluster) == unsafe.StringData(h.cluster))
	require.False(t, unsafe.StringData(replica) == unsafe.StringData(h.replica))
	h.Close()
	require.Zero(t, *h)
	h.Close()
	runtime.GC()
	require.Equal(t, "cluster-a", cluster)
	require.Equal(t, "replica-a", replica)
}

func TestWALProtobufHashdexCloseAfterDecodeError(t *testing.T) {
	data, err := NewWALSnappyProtobufHashdex(snappy.Encode(nil, []byte("1111")), DefaultWALHashdexLimits())
	require.Error(t, err)
	h := data.(*WALProtobufHashdex)
	require.NotZero(t, h.hashdex)
	h.Close()
	require.Zero(t, *h)
	h.Close()
	require.NotEmpty(t, err.Error())
}
