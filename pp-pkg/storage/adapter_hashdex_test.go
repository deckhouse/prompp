package storage

import (
	"runtime"
	"time"

	"github.com/golang/snappy"

	"github.com/prometheus/prometheus/prompb"
)

type borrowedSnappyPayload struct {
	data     []byte
	destroys int
}

func (p *borrowedSnappyPayload) Bytes() []byte { return p.data }

func (p *borrowedSnappyPayload) Destroy() {
	clear(p.data)
	p.data = nil
	p.destroys++
}

func (s *AdapterPromQLSuite) TestAppendSnappyProtobufLifetime() {
	appendRaw := func(raw []byte) error {
		payload := &borrowedSnappyPayload{data: snappy.Encode(nil, raw)}
		err := s.adapter.AppendSnappyProtobuf(s.ctx, payload, s.state, false)
		s.Require().Equal(1, payload.destroys)
		return err
	}
	appendSample := func(replica string, ts int64, value float64) {
		req := &prompb.WriteRequest{Timeseries: []prompb.TimeSeries{{
			Labels: []prompb.Label{
				{Name: "__name__", Value: "hashdex_test"},
				{Name: "__replica__", Value: replica},
				{Name: "cluster", Value: "cluster-a"},
				{Name: "job", Value: "tester"},
			},
			Samples: []prompb.Sample{{Timestamp: ts, Value: value}},
		}}}
		raw, err := req.Marshal()
		s.Require().NoError(err)
		s.Require().NoError(appendRaw(raw))
	}

	appendSample("replica-a", 30000, 42)
	s.Require().Error(appendRaw([]byte("1111")))
	// The HA tracker must remember the primary after its hashdex was freed.
	appendSample("replica-b", 60000, 99)
	runtime.GC()
	v := s.queryAt("hashdex_test", time.UnixMilli(60000))
	s.Require().Len(v, 1)
	s.Require().Equal(42.0, v[0].F)
	s.Require().Equal("tester", v[0].Metric.Get("job"))

	appendSample("replica-a", 90000, 43)
	v = s.queryAt("hashdex_test", time.UnixMilli(90000))
	s.Require().Len(v, 1)
	s.Require().Equal(43.0, v[0].F)
}
