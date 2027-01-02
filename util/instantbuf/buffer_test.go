package instantbuf

import (
	"fmt"
	"sync"
	"testing"
)

func TestInstantBuffers(t *testing.T) {
	p := New[*int](1024)
	x := p.Take(770)
	for i := range x {
		x[i] = new(int)
	}
	p.Put(x[:1])
	if p.idle.Load() != 1024 {
		t.Fatal("unexpected idle budget")
	}
	a := p.Take(903)
	if len(a) != 903 || p.idle.Load() != 0 {
		t.Fatal("wrong class")
	}
	for _, v := range a[:cap(a)] {
		if v != nil {
			t.Fatal("released array retained a pointer")
		}
	}
	b := p.Take(903)
	if &a[0] == &b[0] {
		t.Fatal("two owners")
	}
	p.Put(a)
	p.Put(b)
	if p.idle.Load() != 1024 {
		t.Fatal("exceeded idle cap")
	}
	for _, n := range []int{0, 1, width - 1, largest + 1} {
		got := p.Take(n)
		if len(got) != n || cap(got) != n {
			t.Fatal("out-of-range slice was rounded")
		}
		p.Put(got)
	}
}

func TestInstantBuffersConcurrent(t *testing.T) {
	p := New[string](16384)
	var wg sync.WaitGroup
	for w := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := range 200 {
				n := 512 + ((99*w + 7*k) % 2048)
				rows := p.Take(n)
				if rows[0] != "" || rows[n-1] != "" {
					t.Error("unexpected stale reference")
					return
				}
				rows[0] = fmt.Sprint(w, k)
				rows[n-1] = rows[0]
				p.Put(rows)
			}
		}()
	}
	wg.Wait()
	var retained int64
	for _, bin := range p.bins {
		for len(bin) > 0 {
			retained += int64(cap(<-bin))
		}
	}
	if p.idle.Load() != retained || retained > p.limit {
		t.Fatalf("misaccounted retention %d vs %d", p.idle.Load(), retained)
	}
}
