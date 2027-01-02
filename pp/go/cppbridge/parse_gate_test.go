package cppbridge

import (
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestScheduledParseOwnership(t *testing.T) {
	for _, s := range []string{"-1", "65", "abc", "0"} {
		if newParseGate(s, 7) != nil {
			t.Fatal(s)
		}
	}
	g := newParseGate("2", 7)
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h := NewPrometheusScraperHashdex()
			defer h.Close()
			for round := 0; round < 3; round++ {
				b := []byte("# HELP work some description\n" + strings.Repeat("work{l=\"a\"} 123\n", 6000))
				n, err := h.parseWithGate(b, 1000, g)
				if err != nil || n != 6000 || h.bodyPin == nil {
					t.Errorf("large %d %v", n, err)
					return
				}
				runtime.GC()
				found := false
				h.RangeMetadata(func(x WALScraperHashdexMetadata) bool { found = x.MetricName == "work"; return true })
				if !found {
					t.Error("lost metadata")
				}
				bad := append([]byte(nil), b...)
				bad[7] = 0xff
				if _, err = h.parseWithGate(bad, 1000, g); err == nil {
					t.Error("accepted invalid UTF-8")
				}
				if n, err = h.parseWithGate([]byte("small 1\n"), 1000, g); n != 1 || err != nil || h.bodyPin != nil {
					t.Error("failed to release prior pin")
				}
			}
			h.Close()
			if _, err := h.Parse(nil, 0); !errors.Is(err, ErrScraperHashdexClosed) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if len(g.slots) != 0 {
		t.Error("parser slot leaked")
	}
}

func TestScheduledParseAutomaticBudget(t *testing.T) {
	for _, tc := range []struct{ procs, slots int }{{1, 1}, {4, 1}, {5, 2}, {7, 2}, {16, 4}, {512, 64}} {
		for _, raw := range []string{"", "auto"} {
			g := newParseGate(raw, tc.procs)
			if g == nil || g.wait || cap(g.slots) != tc.slots {
				t.Fatalf("auto with %d processors: unexpected budget", tc.procs)
			}
			for range tc.slots {
				if !g.acquire() {
					t.Fatal("failed to use spare capacity")
				}
			}
			if g.acquire() {
				t.Fatal("exceeded the scheduled parse budget")
			}
			g.release()
			if !g.acquire() {
				t.Fatal("released slot not reusable")
			}
			for range tc.slots {
				g.release()
			}
		}
	}
	if g := newParseGate("2", 32); g == nil || !g.wait || cap(g.slots) != 2 {
		t.Fatal("numeric override must preserve strict admission")
	}
	if newParseGate("0", 7).acquire() {
		t.Fatal("disabled gate acquired a slot")
	}
}

// Exercise both transitions on the same parser. A burst can force an
// inline parse immediately after a scheduled one and vice versa. A new
// buffer must replace all views before the old pin is dropped.
func TestScheduledParseAutomaticBurst(t *testing.T) {
	g := newParseGate("auto", 1)
	h := NewPrometheusScraperHashdex()
	defer h.Close()
	parse := func(help string, wantPin bool) {
		b := []byte("# HELP work " + help + "\n" + strings.Repeat("work 42\n", 9000))
		n, err := h.parseWithGate(b, 1000, g)
		if err != nil || n != 9000 || (h.bodyPin != nil) != wantPin {
			t.Fatalf("help %q, n=%d, err=%v, pinned=%t", help, n, err, h.bodyPin != nil)
		}
		runtime.GC()
		found := false
		h.RangeMetadata(func(m WALScraperHashdexMetadata) bool {
			found = m.MetricName == "work" && m.Text == help
			return true
		})
		if !found {
			t.Fatal("expected current metadata", help)
		}
	}
	parse("initial", true)
	if !g.acquire() {
		t.Fatal("slot held after parse")
	}
	parse("burst", false)
	if len(g.slots) != 1 {
		t.Fatal("inline parse released another parse's slot")
	}
	g.release()
	parse("recovered", true)
	if len(g.slots) != 0 {
		t.Fatal("scheduled parse leaked a slot")
	}
}
