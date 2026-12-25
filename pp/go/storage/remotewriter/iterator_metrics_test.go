package remotewriter

import (
	"cmp"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/jonboulle/clockwork"
	"github.com/prometheus/client_golang/prometheus/testutil"
	config_util "github.com/prometheus/common/config"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/config"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/pp/go/logger"
	"github.com/prometheus/prometheus/pp/go/storage/remotewriter/mock"
)

const (
	// respondReset makes the fake receiver close the connection without a response.
	respondReset = -1
	// respondCancel makes the fake receiver cancel the send and hold the request until the client goes away.
	respondCancel = -2
	// respondHold makes the fake receiver hold the request until the client goes away on its own timeout.
	respondHold = -3
)

const (
	metricsTestSampleCount     = 10
	metricsTestTargetSegmentID = 7
)

// sampleCountersCase is a single scenario of the receiver answers and the expected counters.
type sampleCountersCase struct {
	name string
	// responses lists the answers of the fake receiver for each message body, one answer per request.
	responses map[string][]int
	// remoteTimeout is the timeout of a single request, 10s when zero.
	remoteTimeout time.Duration

	expectedErr         error
	expectedRequests    map[string]int
	expectedSamples     float64
	expectedFailed      float64
	expectedRetried     float64
	expectedSentBytes   float64
	expectedHighestSent bool
	expectedAck         bool
}

// sampleCountersResult is what a single scenario produced.
type sampleCountersResult struct {
	err         error
	requests    map[string]int
	samples     float64
	failed      float64
	retried     float64
	sentBytes   float64
	highestSent float64
	ack         bool
}

type SampleCountersSuite struct {
	suite.Suite

	maxTimestamp int64
}

func TestSampleCountersSuite(t *testing.T) {
	suite.Run(t, new(SampleCountersSuite))
}

func (s *SampleCountersSuite) SetupTest() {
	s.maxTimestamp = time.Now().UnixMilli()
	logger.Errorf = func(string, ...any) {}
	s.T().Cleanup(logger.Unset)
}

func (s *SampleCountersSuite) TestReceiverAnswers() {
	cases := []sampleCountersCase{
		{
			name:                "2xx is delivered",
			responses:           map[string][]int{"message-0": {http.StatusNoContent}},
			expectedRequests:    map[string]int{"message-0": 1},
			expectedSamples:     metricsTestSampleCount,
			expectedSentBytes:   float64(len("message-0")),
			expectedHighestSent: true,
			expectedAck:         true,
		},
		{
			name:                "500 is retried and delivered",
			responses:           map[string][]int{"message-0": {http.StatusInternalServerError, http.StatusOK}},
			expectedRequests:    map[string]int{"message-0": 2},
			expectedSamples:     metricsTestSampleCount,
			expectedRetried:     metricsTestSampleCount,
			expectedSentBytes:   float64(len("message-0")),
			expectedHighestSent: true,
			expectedAck:         true,
		},
		{
			name: "503 twice is retried twice and delivered",
			responses: map[string][]int{
				"message-0": {http.StatusServiceUnavailable, http.StatusServiceUnavailable, http.StatusOK},
			},
			expectedRequests:    map[string]int{"message-0": 3},
			expectedSamples:     metricsTestSampleCount,
			expectedRetried:     2 * metricsTestSampleCount,
			expectedSentBytes:   float64(len("message-0")),
			expectedHighestSent: true,
			expectedAck:         true,
		},
		{
			name:                "429 is retried and delivered",
			responses:           map[string][]int{"message-0": {http.StatusTooManyRequests, http.StatusOK}},
			expectedRequests:    map[string]int{"message-0": 2},
			expectedSamples:     metricsTestSampleCount,
			expectedRetried:     metricsTestSampleCount,
			expectedSentBytes:   float64(len("message-0")),
			expectedHighestSent: true,
			expectedAck:         true,
		},
		{
			name:                "connection reset is retried and delivered",
			responses:           map[string][]int{"message-0": {respondReset, http.StatusOK}},
			expectedRequests:    map[string]int{"message-0": 2},
			expectedSamples:     metricsTestSampleCount,
			expectedRetried:     metricsTestSampleCount,
			expectedSentBytes:   float64(len("message-0")),
			expectedHighestSent: true,
			expectedAck:         true,
		},
		{
			name:                "400 is dropped as failed",
			responses:           map[string][]int{"message-0": {http.StatusBadRequest}},
			expectedRequests:    map[string]int{"message-0": 1},
			expectedSamples:     metricsTestSampleCount,
			expectedFailed:      metricsTestSampleCount,
			expectedSentBytes:   float64(len("message-0")),
			expectedHighestSent: true,
			expectedAck:         true,
		},
		{
			name:                "403 is dropped as failed",
			responses:           map[string][]int{"message-0": {http.StatusForbidden}},
			expectedRequests:    map[string]int{"message-0": 1},
			expectedSamples:     metricsTestSampleCount,
			expectedFailed:      metricsTestSampleCount,
			expectedSentBytes:   float64(len("message-0")),
			expectedHighestSent: true,
			expectedAck:         true,
		},
		{
			name:                "request timeout is retried and delivered",
			responses:           map[string][]int{"message-0": {respondHold, http.StatusOK}},
			remoteTimeout:       100 * time.Millisecond,
			expectedRequests:    map[string]int{"message-0": 2},
			expectedSamples:     metricsTestSampleCount,
			expectedRetried:     metricsTestSampleCount,
			expectedSentBytes:   float64(len("message-0")),
			expectedHighestSent: true,
			expectedAck:         true,
		},
		{
			name:                "3xx without redirects is dropped as failed",
			responses:           map[string][]int{"message-0": {http.StatusFound}},
			expectedRequests:    map[string]int{"message-0": 1},
			expectedSamples:     metricsTestSampleCount,
			expectedFailed:      metricsTestSampleCount,
			expectedSentBytes:   float64(len("message-0")),
			expectedHighestSent: true,
			expectedAck:         true,
		},
		{
			name: "each message of a list is counted by its own outcome",
			responses: map[string][]int{
				"message-0": {http.StatusBadRequest},
				"message-1": {http.StatusInternalServerError, http.StatusOK},
			},
			expectedRequests:    map[string]int{"message-0": 1, "message-1": 2},
			expectedSamples:     2 * metricsTestSampleCount,
			expectedFailed:      metricsTestSampleCount,
			expectedRetried:     metricsTestSampleCount,
			expectedSentBytes:   float64(len("message-0") + len("message-1")),
			expectedHighestSent: true,
			expectedAck:         true,
		},
		{
			name:             "cancelled send is neither failed nor retried",
			responses:        map[string][]int{"message-0": {respondCancel}},
			expectedErr:      context.Canceled,
			expectedRequests: map[string]int{"message-0": 1},
			expectedSamples:  metricsTestSampleCount,
		},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			tc.remoteTimeout = cmp.Or(tc.remoteTimeout, 10*time.Second)

			// Act
			actual := s.sendToFakeReceiver(tc)

			// Assert
			s.Require().ErrorIs(actual.err, tc.expectedErr)
			s.Equal(tc.expectedRequests, actual.requests)
			s.Equal(tc.expectedSamples, actual.samples, "samples_total")
			s.Equal(tc.expectedFailed, actual.failed, "samples_failed_total")
			s.Equal(tc.expectedRetried, actual.retried, "samples_retried_total")
			s.Equal(tc.expectedSentBytes, actual.sentBytes, "bytes_total")
			s.Equal(s.expectedHighestSent(tc.expectedHighestSent), actual.highestSent, "highest_sent_timestamp")
			s.Equal(tc.expectedAck, actual.ack, "ack")
		})
	}
}

// expectedHighestSent returns the highest sent timestamp in seconds, zero if nothing was sent.
func (s *SampleCountersSuite) expectedHighestSent(sent bool) float64 {
	if !sent {
		return 0
	}

	return float64(s.maxTimestamp) / 1000
}

// sendToFakeReceiver sends a message list to a fresh fake receiver through the real remote write client.
// A fresh receiver gives a fresh connection, so the transport never replays a request on its own.
func (s *SampleCountersSuite) sendToFakeReceiver(tc sampleCountersCase) sampleCountersResult {
	ctx, cancel := context.WithCancel(s.T().Context())
	defer cancel()

	receiver := newFakeReceiver(tc.responses, cancel)
	server := httptest.NewServer(receiver)
	defer server.Close()
	defer receiver.release()

	serverURL, err := url.Parse(server.URL)
	s.Require().NoError(err)
	httpConfig := config_util.DefaultHTTPClientConfig
	// a 3xx answer reaches the client as is
	httpConfig.FollowRedirects = false
	destinationConfig := DestinationConfig{
		RemoteWriteConfig: config.RemoteWriteConfig{
			Name:             "test",
			URL:              &config_util.URL{URL: serverURL},
			RemoteTimeout:    model.Duration(tc.remoteTimeout),
			HTTPClientConfig: httpConfig,
		},
	}

	metrics := newDestinationMetrics("test", server.URL)
	client, err := createClient(destinationConfig, metrics)
	s.Require().NoError(err)

	var ackMtx sync.Mutex
	ack := false
	it, err := newIterator(
		clockwork.NewRealClock(),
		config.QueueConfig{
			MinShards:         1,
			MaxShards:         2,
			MaxSamplesPerSend: metricsTestSampleCount,
			SampleAgeLimit:    model.Duration(time.Minute),
		},
		nil,
		&mock.TargetSegmentIDSetCloserMock{
			SetTargetSegmentIDFunc: func(uint32) error {
				ackMtx.Lock()
				defer ackMtx.Unlock()
				ack = true
				return nil
			},
			CloseFunc: func() error { return nil },
		},
		0,
		10*time.Second,
		newProtobufWriter(client),
		metrics,
		newDeliveryTarget("test", server.URL, "head-1"),
	)
	s.Require().NoError(err)
	it.retryInitialInterval = time.Millisecond

	messages := make([]cppbridge.RWMessage, 0, len(tc.responses))
	for _, body := range []string{"message-0", "message-1"} {
		if _, ok := tc.responses[body]; ok {
			messages = append(messages, cppbridge.RWMessage{
				Buffer:       []byte(body),
				MaxTimestamp: s.maxTimestamp,
				SampleCount:  metricsTestSampleCount,
			})
		}
	}
	msg := &cppbridge.RWMessageList{
		MaxTimestamp:    s.maxTimestamp,
		TargetSegmentID: metricsTestTargetSegmentID,
		Messages:        messages,
	}

	sendErr := it.SendMessage(ctx, msg)

	ackMtx.Lock()
	defer ackMtx.Unlock()
	return sampleCountersResult{
		err:         sendErr,
		requests:    receiver.requests(),
		samples:     testutil.ToFloat64(metrics.samplesTotal),
		failed:      testutil.ToFloat64(metrics.failedSamplesTotal),
		retried:     testutil.ToFloat64(metrics.retriedSamplesTotal),
		sentBytes:   testutil.ToFloat64(metrics.sentBytesTotal),
		highestSent: metrics.highestSentTimestamp.Get(),
		ack:         ack,
	}
}

// fakeReceiver answers each request with the next scripted answer for the request body.
type fakeReceiver struct {
	mtx        sync.Mutex
	responses  map[string][]int
	counts     map[string]int
	cancelSend context.CancelFunc
	released   chan struct{}
	once       sync.Once
}

// newFakeReceiver init new [fakeReceiver].
func newFakeReceiver(responses map[string][]int, cancelSend context.CancelFunc) *fakeReceiver {
	return &fakeReceiver{
		responses:  responses,
		counts:     make(map[string]int),
		cancelSend: cancelSend,
		released:   make(chan struct{}),
	}
}

// ServeHTTP implementation [http.Handler].
func (r *fakeReceiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	switch answer := r.nextAnswer(string(body)); answer {
	case respondReset:
		conn, _, hijackErr := http.NewResponseController(w).Hijack()
		if hijackErr == nil {
			_ = conn.Close()
		}
	case respondCancel:
		r.cancelSend()
		r.hold(req)
	case respondHold:
		r.hold(req)
	default:
		w.WriteHeader(answer)
	}
}

// hold blocks until the client goes away or the receiver is released.
func (r *fakeReceiver) hold(req *http.Request) {
	select {
	case <-req.Context().Done():
	case <-r.released:
	}
}

// nextAnswer returns the next scripted answer for the body, 200 when the script is over.
func (r *fakeReceiver) nextAnswer(body string) int {
	r.mtx.Lock()
	defer r.mtx.Unlock()

	attempt := r.counts[body]
	r.counts[body]++
	if attempt < len(r.responses[body]) {
		return r.responses[body][attempt]
	}

	return http.StatusOK
}

// requests returns the number of requests per body.
func (r *fakeReceiver) requests() map[string]int {
	r.mtx.Lock()
	defer r.mtx.Unlock()

	result := make(map[string]int, len(r.counts))
	for body, count := range r.counts {
		result[body] = count
	}
	return result
}

// release lets the held requests go, so the server is able to close.
func (r *fakeReceiver) release() {
	r.once.Do(func() { close(r.released) })
}
