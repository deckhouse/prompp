package model

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestLabelSetBatchOwnership(t *testing.T) {
	var batch LabelSetBatch
	b := NewLabelSetSimpleBuilder()
	var got, want []LabelSet
	for i := 0; i < 5000; i++ {
		b.Reset()
		if i%11 == 0 {
			b.Add("z", "first")
		}
		b.Add("a", fmt.Sprintf("node:%d;я", i))
		if i%9 == 0 {
			b.Add("long", strings.Repeat("x", 4100))
		}
		b.Add("pod", "vm")
		got = append(got, batch.Build(b))
		want = append(want, b.Build())
	}
	// All rows must remain readable after many block rollovers and builder resets.
	b.Reset()
	batch = LabelSetBatch{}
	for i, g := range got {
		if !reflect.DeepEqual(g, want[i]) {
			t.Fatalf("row %d mismatch", i)
		}
	}
}
