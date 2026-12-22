// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package fec

import (
	"bytes"
	"fmt"
	"math/rand"
	"testing"
)

func refXorMany(dst, srcBase []byte, stride int, indices []int32) {
	n := len(dst)
	for _, idx := range indices {
		src := srcBase[int(idx)*stride : int(idx)*stride+n]
		for i := 0; i < n; i++ {
			dst[i] ^= src[i]
		}
	}
}

func TestXorManyBitExact(t *testing.T) {
	rng := rand.New(rand.NewSource(20261219))
	const rows = 80
	const stride = 1344 // > max tested n + unaligned offset

	slab := make([]byte, rows*stride+37)
	rng.Read(slab)

	lengths := []int{
		0, 1, 2, 7, 8, 9, 15, 16, 17, 24, 31, 32, 33,
		47, 48, 63, 64, 65, 95, 96, 127, 128, 129,
		192, 193, 216, 224, 255, 256, 257, 278, 288, 320, 384, 511, 512, 513, 536, 544, 545,
		620, 640, 1023, 1024, 1025, 1201, 1203, 1238, 1240, 1280, 1296, 1302, 1344,
	}
	counts := []int{0, 1, 2, 3, 4, 5, 7, 8, 15, 16, 37, 64}
	// Test both aligned (0) and unaligned (1, 3, 7, 13) destination & source base offsets.
	offsets := []int{0, 1, 3, 7, 13}

	for _, off := range offsets {
		srcBase := slab[off : off+rows*stride]
		for _, n := range lengths {
			for _, k := range counts {
				indices := make([]int32, k)
				for i := range indices {
					indices[i] = int32(rng.Intn(rows))
				}
				initDst := make([]byte, n+off+17)
				rng.Read(initDst)

				want := append([]byte(nil), initDst...)
				refXorMany(want[off:off+n], srcBase, stride, indices)

				got := append([]byte(nil), initDst...)
				xorMany(got[off:off+n], srcBase, stride, indices)
				if !bytes.Equal(got, want) {
					t.Fatalf("xorMany mismatch: off=%d n=%d k=%d", off, n, k)
				}

				// Verify xorManyFrom against distinct init and pre-dirtied dst + guard bytes.
				initSrc := make([]byte, n+off+17)
				rng.Read(initSrc)
				wantFrom := append([]byte(nil), initDst...)
				copy(wantFrom[off:off+n], initSrc[off:off+n])
				refXorMany(wantFrom[off:off+n], srcBase, stride, indices)

				gotFrom := append([]byte(nil), initDst...)
				xorManyFrom(gotFrom[off:off+n], initSrc[off:off+n], srcBase, stride, indices)
				if !bytes.Equal(gotFrom, wantFrom) {
					t.Fatalf("xorManyFrom mismatch: off=%d n=%d k=%d", off, n, k)
				}

				// Verify xorCopyMany against pre-dirtied dst + guard bytes.
				wantCopy := append([]byte(nil), initDst...)
				clear(wantCopy[off : off+n])
				refXorMany(wantCopy[off:off+n], srcBase, stride, indices)

				gotCopy := append([]byte(nil), initDst...)
				xorCopyMany(gotCopy[off:off+n], srcBase, stride, indices)
				if !bytes.Equal(gotCopy, wantCopy) {
					t.Fatalf("xorCopyMany mismatch: off=%d n=%d k=%d", off, n, k)
				}
			}
		}
	}
}

func BenchmarkXorMany(b *testing.B) {
	const rows = 268
	const stride = 1344
	rng := rand.New(rand.NewSource(42))
	slab := make([]byte, rows*stride)
	rng.Read(slab)

	for _, tc := range []struct {
		name string
		n    int
		k    int
	}{
		{"1280B_k38", 1280, 38},
		{"1240B_k38", 1240, 38},
		{"1302B_k38", 1302, 38},
		{"1344B_k38", 1344, 38},
		{"1280B_k20", 1280, 20},
		{"1280B_k4", 1280, 4},
	} {
		indices := make([]int32, tc.k)
		perm := rng.Perm(rows)
		for i := range indices {
			indices[i] = int32(perm[i])
		}
		dst := make([]byte, tc.n)
		b.Run(fmt.Sprintf("%s", tc.name), func(b *testing.B) {
			b.SetBytes(int64(tc.k * tc.n))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				xorMany(dst, slab, stride, indices)
			}
		})
		b.Run(fmt.Sprintf("Copy_%s", tc.name), func(b *testing.B) {
			b.SetBytes(int64(tc.k * tc.n))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				xorCopyMany(dst, slab, stride, indices)
			}
		})
	}
}
