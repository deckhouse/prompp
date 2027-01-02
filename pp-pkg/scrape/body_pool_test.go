package scrape

import (
	"bytes"
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/go-kit/log"

	"github.com/prometheus/prometheus/pp/go/cppbridge"
)

func TestBoundedScrapeBodyPool(t *testing.T) {
	var pool scrapeBodyPool
	var wg sync.WaitGroup
	for i := 0; i < 18; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 1; j <= 15; j++ {
				n := scrapeBodyCapacity(bodyMin + j*bodyQuantum)
				b := pool.take(n)
				if len(b) != 0 || cap(b) != n {
					t.Error("slot mismatch")
					return
				}
				b = append(b, 42)
				pool.give(b)
			}
		}()
	}
	wg.Wait()
	total := 0
	for _, b := range pool.spare {
		total += cap(b)
	}
	if total != pool.bytes || total > bodyBudget || total == 0 {
		t.Fatal(total, pool.bytes)
	}
	for _, sz := range []int{-1, 0, bodyMin - 1, bodyMax, bodyMax + 1} {
		if scrapeBodyCapacity(sz) != 0 {
			t.Fatal(sz)
		}
	}
}

type responseProbe struct {
	*admissionProbe
	initialCap int
}

func (p *responseProbe) scrape(context.Context) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK}, nil
}

func (p *responseProbe) readResponse(_ context.Context, _ *http.Response, b *bytes.Buffer) (string, error) {
	p.initialCap = b.Cap()
	b.WriteString("example 1\n")
	return "text/plain", nil
}

// Check the actual loop with no admission cap. A sudden change in payload
// size must switch the next read back to the ordinary small-body pool.
func TestBoundedScrapeBodyWithoutAdmission(t *testing.T) {
	ctx := context.Background()
	probe := &responseProbe{admissionProbe: &admissionProbe{resume: make(chan struct{})}}
	close(probe.resume)
	buffers := newScrapeBuffers(100e6)
	sl := &scrapeLoop{
		ctx: ctx, appenderCtx: ctx, parentCtx: ctx, timeout: time.Second,
		scraper: probe, adapter: probe, logger: log.NewNopLogger(), cache: newScrapeCache(nil),
		state: cppbridge.NewStateV2WithoutLock(), bufferBatches: newbatchesPool(),
		buffers: buffers, lastScrapeSize: 3 << 20,
	}
	expected := scrapeBodyCapacity(sl.lastScrapeSize)
	for _, want := range []int{expected, 1000} {
		probe.report = make(chan struct{})
		probe.appended = false
		sl.scrapeAndReport(time.Time{}, time.Now(), nil)
		if probe.initialCap != want || !probe.appended || buffers.sized.bytes != expected {
			t.Fatalf("capacity=%d want=%d, appended=%t, retained=%d", probe.initialCap, want, probe.appended, buffers.sized.bytes)
		}
	}
}

// After a reload, none of the new targets may use the previous sizes.
// Repeated misses must replace the obsolete buffers within the budget.
func TestBoundedScrapeBodySizeChange(t *testing.T) {
	var p scrapeBodyPool
	for range bodyBudget / bodyMax {
		p.give(make([]byte, 0, bodyMax))
	}
	if p.bytes != bodyBudget {
		t.Fatal("expected a full pool")
	}
	const next = 3 << 20
	b := p.take(next)
	p.give(b)
	reused := p.take(next)
	if &b[:1][0] != &reused[:1][0] {
		t.Fatal("new response size could not enter a full pool")
	}
	if p.bytes != bodyBudget-bodyMax || p.count != bodyBudget/bodyMax-1 {
		t.Fatalf("unexpected retained storage: %d bytes in %d slots", p.bytes, p.count)
	}
	for _, slot := range p.spare[p.count:] {
		if slot != nil {
			t.Fatal("retained slot outside the free list")
		}
	}
}
