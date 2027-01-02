package model

// LabelSetBatch builds many independent label sets with a common lifetime.
// Recording rules often produce two small labels per output row. Allocating
// the encoded bytes and offsets as separate heap objects *per row* makes the
// GC visit hundreds of thousands of tiny objects on every evaluation.
//
// Both backing arrays contain no pointers. Each result owns a disjoint,
// capacity-limited slice of each array; earlier rows remain valid after
// advancing to a new block or dropping the builder. There is no global
// pool: the C++ hashdex can still hold views after Go finishes appending.
type LabelSetBatch struct {
	data  []byte
	pairs []pair
}

// Keep each block within the small-object range. Oversized rows use the
// ordinary builder. Capping each row at one eighth of a block bounds
// unused space at rollover, including runs of unusually large labels.
const (
	labelBytesPerBlock = 32 * 1024
	labelPairsPerBlock = 2048 // 16 bytes per pair in the Go/C++ layout.
)

// Build produces exactly the same key:value; bytes and row-relative offsets
// as LabelSetSimpleBuilder.Build. The builder has already removed empty
// values. Fall back to its sort for unsorted or duplicate names.
func (b *LabelSetBatch) Build(src *LabelSetSimpleBuilder) LabelSet {
	n := len(src.pairs)
	if n == 0 || n > labelPairsPerBlock/8 {
		return src.Build()
	}
	size := 0
	for i, l := range src.pairs {
		if i > 0 && l.Name <= src.pairs[i-1].Name {
			return src.Build()
		}
		size += len(l.Name) + len(l.Value) + additionalSymbols
	}
	if size > labelBytesPerBlock/8 {
		return src.Build()
	}
	if len(b.data) < size {
		b.data = make([]byte, labelBytesPerBlock)
	}
	if len(b.pairs) < n {
		b.pairs = make([]pair, labelPairsPerBlock)
	}
	// Start both slices at length zero so append computes offsets from
	// this row's first byte. Fence capacity at the row boundary too.
	// An append through a row must never overwrite its next neighbor,
	// even when both rows share the same backing block.
	ls := LabelSet{data: b.data[:0:size], pairs: b.pairs[:0:n]}
	b.data = b.data[size:]
	b.pairs = b.pairs[n:]
	for _, l := range src.pairs {
		ls.append(l.Name, l.Value)
	}
	return ls
}
