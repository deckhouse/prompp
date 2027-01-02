// Copyright 2017 The Prometheus Authors
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package index

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"slices"
	"testing"

	"github.com/prometheus/prometheus/storage"
)

func blockCandidates(refs []storage.SeriesRef) Postings {
	buf := make([]byte, 4*len(refs))
	for i, v := range refs {
		if v > math.MaxUint32 {
			panic("block reference exceeds 32 bits")
		}
		binary.BigEndian.PutUint32(buf[i*4:], uint32(v))
	}
	return newBigEndianPostings(buf)
}

// Compare against an independent membership oracle. The output is an
// unordered set of original candidate indexes, including equal lists.
func TestPostingsSkipDifferential(t *testing.T) {
	rng := rand.New(rand.NewSource(82371))
	makeRefs := func(n, stride int, offset storage.SeriesRef) []storage.SeriesRef {
		refs := make([]storage.SeriesRef, n)
		for i := range refs {
			offset += storage.SeriesRef(1 + rng.Intn(stride))
			refs[i] = offset
		}
		return refs
	}
	for trial := 0; trial < 300; trial++ {
		var selector []storage.SeriesRef
		switch trial % 5 {
		case 0:
			selector = makeRefs(180, 2, 0)
		case 1:
			selector = makeRefs(25, 31, 180)
		case 2:
			selector = []storage.SeriesRef{100, 500, 10000, math.MaxUint32}
		case 3:
			selector = []storage.SeriesRef{math.MaxUint32 + 4, math.MaxUint32 + 999}
		}
		hit := make(map[storage.SeriesRef]bool)
		for _, v := range selector {
			hit[v] = true
		}
		lists := [][]storage.SeriesRef{
			nil,
			{7},
			{1, 2, 3, 4, 5, 100, 501},
			{1, 2, 3, 4, 5, 100, 501},
			{1, 3, 7, math.MaxUint32},
			{1, 2, 3, math.MaxUint32 + 4},
		}
		for i := 0; i < 20; i++ {
			lists = append(lists, makeRefs(rng.Intn(170), 1+rng.Intn(20), storage.SeriesRef(rng.Intn(60))))
		}
		var want []int
		for i, refs := range lists {
			for _, v := range refs {
				if hit[v] {
					want = append(want, i)
					break
				}
			}
		}
		// Exercise memory, on-disk and wrapped iterators against the same
		// answer. A reference above MaxUint32 cannot be encoded on disk,
		// but it can be a selector target for a valid block candidate.
		for variant := 0; variant < 3; variant++ {
			candidates := make([]Postings, len(lists))
			for i, refs := range lists {
				switch {
				case len(refs) == 0:
					candidates[i] = EmptyPostings()
				case refs[len(refs)-1] > math.MaxUint32 || variant == 0:
					candidates[i] = NewListPostings(refs)
				case variant == 1:
					candidates[i] = blockCandidates(refs)
				default:
					candidates[i] = Without(blockCandidates(refs), NewListPostings([]storage.SeriesRef{math.MaxUint32 - 1}))
				}
			}
			p := NewListPostings(selector)
			if variant == 1 && len(selector) > 0 && selector[len(selector)-1] <= math.MaxUint32 {
				p = blockCandidates(selector)
			}
			got, err := FindIntersectingPostings(p, candidates)
			slices.Sort(got)
			if err != nil || !slices.Equal(want, got) {
				t.Fatalf("trial=%d variant=%d got=%v want=%v err=%v", trial, variant, got, want, err)
			}
		}
	}
}

// A custom candidate is allowed to fail during sequential decoding of a gap.
// Preserve that observable error even when its underlying list can seek.
type skipDecodeFailure struct {
	Postings
	left    int
	failure error
}

func (it *skipDecodeFailure) Next() bool {
	it.left--
	return it.left > 0 && it.Postings.Next()
}

func (it *skipDecodeFailure) Err() error {
	if it.left == 0 {
		return it.failure
	}
	return it.Postings.Err()
}

func TestPostingsSkipDecodeFailure(t *testing.T) {
	want := errors.New("invalid entry in candidate gap")
	bad := &skipDecodeFailure{NewListPostings([]storage.SeriesRef{1, 2, 3, 4, 5, 6, 100}), 3, want}
	_, err := FindIntersectingPostings(NewListPostings([]storage.SeriesRef{100}), []Postings{EmptyPostings(), bad})
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want wrapped %v", err, want)
	}
	_, err = FindIntersectingPostings(ErrPostings(want), []Postings{blockCandidates([]storage.SeriesRef{1, 3, 7})})
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want selector error", err)
	}
}

// Benchmark the exact same call against stock and patched overlays. Build
// the lists once. Reset only the iterators between calls. Sparse cases model
// namespaces across a prefix of unrelated metrics plus 25 matching values.
// Dense cases cover early exits and selectors interleaved with every other ID.
func BenchmarkPostingsSkip(b *testing.B) {
	for _, tc := range []struct {
		name        string
		values, per int
	}{
		{"DenseEarly", 1000, 16}, {"Interleaved", 32, 512}, {"Sparse", 1000, 2000}, {"SparseFull", 1000, 20000},
	} {
		for _, block := range []bool{true, false} {
			kind := "Block"
			if !block {
				kind = "List"
			}
			b.Run(fmt.Sprintf("%s/%s", tc.name, kind), func(b *testing.B) {
				var refs []storage.SeriesRef
				var data [][]byte
				var lists [][]storage.SeriesRef
				add := func(ids []storage.SeriesRef) {
					if block {
						data = append(data, blockCandidates(ids).(*bigEndianPostings).list)
					} else {
						lists = append(lists, ids)
					}
				}
				for i := 0; i < tc.values; i++ {
					ids := make([]storage.SeriesRef, tc.per)
					for j := range ids {
						ids[j] = storage.SeriesRef(2*(j*tc.values+i) + 1)
					}
					add(ids)
				}
				want := 0
				switch tc.name {
				case "DenseEarly":
					for i := 0; i < tc.values; i++ {
						refs = append(refs, storage.SeriesRef(2*i+1))
					}
					want = tc.values
				case "Interleaved":
					for i := 0; i < tc.values*tc.per; i++ {
						refs = append(refs, storage.SeriesRef(2*i+2))
					}
				default:
					for i := 0; i < 25; i++ {
						v := storage.SeriesRef(2*(tc.values*tc.per+i) + 1)
						add([]storage.SeriesRef{v})
						refs = append(refs, v)
					}
					want = 25
				}
				candidates := make([]Postings, len(lists)+len(data))
				b.ReportAllocs()
				b.ResetTimer()
				for n := 0; n < b.N; n++ {
					for i, ids := range lists {
						candidates[i] = NewListPostings(ids)
					}
					for i, buf := range data {
						candidates[i] = newBigEndianPostings(buf)
					}
					got, err := FindIntersectingPostings(NewListPostings(refs), candidates)
					if err != nil || len(got) != want {
						b.Fatalf("got=%d want=%d err=%v", len(got), want, err)
					}
				}
			})
		}
	}
}
