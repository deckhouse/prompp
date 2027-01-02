package cppbridge

// #include "entrypoint.h"
import "C"

import (
	"runtime"
	"unsafe"

	"github.com/prometheus/prometheus/pp/go/cppbridge/fastcgo"
)

// LSSQueryStatusMissingSortIndex reports misuse of a label-only snapshot.
const LSSQueryStatusMissingSortIndex uint32 = 1<<32 - 1

// CreateUnsortedLabelSetSnapshot returns a decoder for metadata and unsorted
// selectors. Do not use it for copying series, or for queries that require
// ordered results. A later full snapshot owns its own immutable rank view.
func (lss *LabelSetStorage) CreateUnsortedLabelSetSnapshot() *LabelSetSnapshot {
	args := struct{ lss uintptr }{lss.pointer}
	var res struct{ snapshot uintptr }
	testGC()
	fastcgo.UnsafeCall2(C.prompp_create_unsorted_snapshot_lss, uintptr(unsafe.Pointer(&args)), uintptr(unsafe.Pointer(&res)))
	runtime.KeepAlive(lss)
	snapshot := newLabelSetSnapshot(res.snapshot)
	snapshot.unsortedOnly = true
	return snapshot
}
