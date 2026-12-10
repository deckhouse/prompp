package storage

import (
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strconv"
	"testing"
)

// adapterObservationProfiler captures one benchmark leaf in a unique process directory.
// CPU and allocation profiling must run in separate processes, with -count=1 and
// -benchtime=OBSERVER_PROFILE_OPSx. Allocation profiles cover Go allocations only;
// native allocations are not Go heap allocations. Profile and dump machinery may
// contribute allocations to the delta reported by pprof -base=allocs-before.pprof
// allocs-after.pprof.
type adapterObservationProfiler struct {
	kind          string
	dir           string
	cpuFile       *os.File
	running       bool
	memRate       int
	memRateActive bool
}

// newAdapterObservationProfiler validates profiling settings before fixture creation.
// With no OBSERVER_PROFILE_* settings it returns an inactive helper. Fixed-count
// calibration probes remain inactive unless their b.N is the requested final count.
func newAdapterObservationProfiler(b *testing.B) *adapterObservationProfiler {
	b.Helper()
	p := &adapterObservationProfiler{}
	kind, hasKind := os.LookupEnv("OBSERVER_PROFILE_KIND")
	dir, hasDir := os.LookupEnv("OBSERVER_PROFILE_DIR")
	rawOps, hasOps := os.LookupEnv("OBSERVER_PROFILE_OPS")
	if !hasKind && !hasDir && !hasOps {
		return p
	}

	if !hasKind || !hasDir || !hasOps {
		b.Fatal("OBSERVER_PROFILE_KIND, OBSERVER_PROFILE_DIR and OBSERVER_PROFILE_OPS must all be set")
	}
	if kind != "cpu" && kind != "allocs" {
		b.Fatalf("invalid OBSERVER_PROFILE_KIND %q: want cpu or allocs", kind)
	}
	if !filepath.IsAbs(dir) {
		b.Fatalf("invalid OBSERVER_PROFILE_DIR %q: want an absolute unique process directory", dir)
	}
	ops, err := strconv.Atoi(rawOps)
	if err != nil || ops <= 0 {
		b.Fatalf("invalid OBSERVER_PROFILE_OPS %q: want a positive int", rawOps)
	}
	if flag.Lookup("test.benchtime").Value.String() != strconv.Itoa(ops)+"x" {
		b.Fatalf("profiling requires -benchtime=%dx to match OBSERVER_PROFILE_OPS", ops)
	}
	if b.N != ops {
		return p
	}

	p.kind = kind
	p.dir = dir
	if err := os.MkdirAll(dir, 0o700); err != nil {
		b.Fatalf("create profile directory: %v", err)
	}
	if kind == "allocs" {
		p.memRate = runtime.MemProfileRate
		p.memRateActive = true
		runtime.MemProfileRate = 1
		b.Cleanup(p.restoreMemProfileRate)
	}

	return p
}

// Start begins profiling after writers are ready and before ResetTimer releases work.
// Exclusive file creation rejects repeated runs or leaves sharing an output directory.
func (p *adapterObservationProfiler) Start(b *testing.B) {
	b.Helper()
	if p.kind == "" {
		return
	}

	b.Cleanup(func() { p.Stop(b) })
	switch p.kind {
	case "cpu":
		file, err := os.OpenFile(filepath.Join(p.dir, "cpu.pprof"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			b.Fatalf("create CPU profile: %v", err)
		}
		p.cpuFile = file
		if err := pprof.StartCPUProfile(file); err != nil {
			b.Fatalf("start CPU profile: %v", err)
		}
		p.running = true
	case "allocs":
		p.writeAllocs(b, "allocs-before.pprof")
		p.running = true
	}
}

// Stop ends profiling immediately after StopTimer, before validation and fixture cleanup.
// Benchmark cleanup also calls Stop so failures release profiling resources.
func (p *adapterObservationProfiler) Stop(b *testing.B) {
	b.Helper()
	defer p.restoreMemProfileRate()
	if p.kind == "cpu" {
		if p.running {
			pprof.StopCPUProfile()
			p.running = false
		}
		if p.cpuFile != nil {
			err := p.cpuFile.Close()
			p.cpuFile = nil
			if err != nil {
				b.Fatalf("close CPU profile: %v", err)
			}
		}
	} else if p.kind == "allocs" && p.running {
		p.running = false
		p.writeAllocs(b, "allocs-after.pprof")
	}
}

// restoreMemProfileRate restores process sampling after the allocation snapshot or a failure.
func (p *adapterObservationProfiler) restoreMemProfileRate() {
	if p.memRateActive {
		runtime.MemProfileRate = p.memRate
		p.memRateActive = false
	}
}

// writeAllocs flushes completed Go allocation records and writes a binary cumulative profile.
func (p *adapterObservationProfiler) writeAllocs(b *testing.B, name string) {
	b.Helper()
	runtime.GC()
	file, err := os.OpenFile(filepath.Join(p.dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		b.Fatalf("create %s: %v", name, err)
	}
	writeErr := pprof.Lookup("allocs").WriteTo(file, 0)
	closeErr := file.Close()
	if writeErr != nil {
		b.Errorf("write %s: %v", name, writeErr)
	}
	if closeErr != nil {
		b.Errorf("close %s: %v", name, closeErr)
	}
	if writeErr != nil || closeErr != nil {
		b.FailNow()
	}
}
