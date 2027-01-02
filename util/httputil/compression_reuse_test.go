package httputil

import (
	"bytes"
	stdgzip "compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/klauspost/compress/gzip"
)

func gzipRequest() *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Encoding", "gzip, deflate")
	return r
}

func readGzip(t *testing.T, rec *httptest.ResponseRecorder, expected []byte) {
	t.Helper()
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Error("missing gzip header")
		return
	}
	rd, err := stdgzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Error(err)
		return
	}
	data, err := io.ReadAll(rd)
	if err != nil || !bytes.Equal(data, expected) {
		t.Errorf("invalid gzip body len=%d want=%d, err=%v", len(data), len(expected), err)
	}
	if err := rd.Close(); err != nil {
		t.Error(err)
	}
}

func TestResponseGzipStream(t *testing.T) {
	for _, body := range [][]byte{nil, []byte("hello"), bytes.Repeat([]byte("large independent body"), 12000), []byte("next"), nil} {
		rec := httptest.NewRecorder()
		writer := newCompressedResponseWriter(rec, gzipRequest())
		var want bytes.Buffer
		ref := gzip.NewWriter(&want)
		if len(body) != 0 {
			for _, part := range [][]byte{body[:len(body)/2], body[len(body)/2:]} {
				if n, err := writer.Write(part); n != len(part) || err != nil {
					t.Fatal(n, err)
				}
				if _, err := ref.Write(part); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := ref.Flush(); err != nil {
			t.Fatal(err)
		}
		if err := ref.Close(); err != nil {
			t.Fatal(err)
		}
		writer.Close()
		writer.Close()
		if _, err := writer.Write(nil); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatal("stale compressor alias", err)
		}
		readGzip(t, rec, body)
		if !bytes.Equal(want.Bytes(), rec.Body.Bytes()) {
			t.Fatal("compressed bytes or flush boundary changed")
		}
	}
}

type interruptedResponse struct {
	*httptest.ResponseRecorder
	failAt int
	writes int
}

func (w *interruptedResponse) Write(b []byte) (int, error) {
	w.writes++
	if w.writes == w.failAt {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseRecorder.Write(b)
}

func TestResponseGzipInterrupted(t *testing.T) {
	for _, at := range []int{1, 2, 3} {
		dst := &interruptedResponse{ResponseRecorder: httptest.NewRecorder(), failAt: at}
		w := newCompressedResponseWriter(dst, gzipRequest())
		bad := w.writer.(*gzip.Writer)
		_, err := w.Write(bytes.Repeat([]byte("aborted-client"), 200))
		if at == 1 && !errors.Is(err, io.ErrClosedPipe) {
			t.Fatal("lost destination error", err)
		}
		w.Close()
		if dst.writes < at {
			t.Fatalf("failed to trigger injected failure %d", at)
		}
		before := dst.writes
		another := httptest.NewRecorder()
		z := newCompressedResponseWriter(another, gzipRequest())
		if z.writer == bad {
			t.Fatal("recycled failed stream")
		}
		if _, err := z.Write([]byte("clean")); err != nil {
			t.Fatal(err)
		}
		z.Close()
		readGzip(t, another, []byte("clean"))
		if dst.writes != before {
			t.Fatal("wrote to previous response")
		}
	}
}

func TestResponseGzipConcurrency(t *testing.T) {
	// Acquire more than the idle cap before letting a single stream close.
	// A blocking gate on active requests would deadlock here.
	const n = 16
	var begun, done sync.WaitGroup
	begun.Add(n)
	done.Add(n)
	release := make(chan struct{})
	for id := range n {
		go func() {
			defer done.Done()
			data := bytes.Repeat([]byte(fmt.Sprintf("stream-%d\n", id)), 1000)
			dst := httptest.NewRecorder()
			w := newCompressedResponseWriter(dst, gzipRequest())
			begun.Done()
			<-release
			if _, err := w.Write(data); err != nil {
				t.Error(err)
			}
			w.Close()
			readGzip(t, dst, data)
		}()
	}
	begun.Wait()
	close(release)
	done.Wait()
	if len(idleResponseGzip) > 8 {
		t.Fatal("idle cap exceeded")
	}
}

func BenchmarkResponseGzip(b *testing.B) {
	payload := bytes.Repeat([]byte(`{"metric":{"name":"vm-1234","namespace":"ns-1"},"value":[1000,"1.000"]}`), 8)
	for _, mode := range []string{"fresh", "reused"} {
		b.Run(mode, func(b *testing.B) {
			r := gzipRequest()
			b.ReportAllocs()
			for b.Loop() {
				dst := httptest.NewRecorder()
				if mode == "fresh" {
					dst.Header().Set(contentEncodingHeader, gzipEncoding)
					z := gzip.NewWriter(dst)
					if _, err := z.Write(payload); err != nil {
						b.Fatal(err)
					}
					if err := z.Flush(); err != nil {
						b.Fatal(err)
					}
					if err := z.Close(); err != nil {
						b.Fatal(err)
					}
				} else {
					z := newCompressedResponseWriter(dst, r)
					if _, err := z.Write(payload); err != nil {
						b.Fatal(err)
					}
					z.Close()
				}
				if dst.Body.Len() == 0 {
					b.Fatal("no body")
				}
			}
		})
	}
}
