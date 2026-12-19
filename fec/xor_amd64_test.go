// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build amd64 && !purego

package fec

import (
	"bytes"
	"math/rand"
	"testing"
	"unsafe"
)

func TestXorManyAMD64BothPaths(t *testing.T) {
	rng := rand.New(rand.NewSource(777))
	const rows = 48
	const stride = 1344
	slab := make([]byte, rows*stride+19)
	rng.Read(slab)

	lengths := []int{16, 32, 48, 64, 96, 128, 160, 192, 224, 256, 288, 320, 384, 512, 640, 1216, 1280}
	counts := []int{1, 2, 3, 4, 5, 17, 38}
	offsets := []int{0, 1, 5, 13}

	for _, off := range offsets {
		srcBase := slab[off : off+rows*stride]
		for _, n := range lengths {
			for _, k := range counts {
				indices := make([]int32, k)
				for i := range indices {
					indices[i] = int32(rng.Intn(rows))
				}
				initDst := make([]byte, n+off+16)
				rng.Read(initDst)

				want := append([]byte(nil), initDst...)
				refXorMany(want[off:off+n], srcBase, stride, indices)

				// Always test pure SSE2 path directly (verifies unaligned MOVOU+PXOR).
				gotSSE := append([]byte(nil), initDst...)
				xorManySSE2(unsafe.SliceData(gotSSE[off:]), unsafe.SliceData(srcBase), stride, unsafe.SliceData(indices), k, n)
				if !bytes.Equal(gotSSE, want) {
					t.Fatalf("xorManySSE2 mismatch: off=%d n=%d k=%d", off, n, k)
				}

				// Test AVX1 path when CPU has AVX and n is a multiple of 32.
				if xorHasAVX && n%32 == 0 {
					gotAVX := append([]byte(nil), initDst...)
					xorManyAVX(unsafe.SliceData(gotAVX[off:]), unsafe.SliceData(srcBase), stride, unsafe.SliceData(indices), k, n)
					if !bytes.Equal(gotAVX, want) {
						t.Fatalf("xorManyAVX mismatch: off=%d n=%d k=%d", off, n, k)
					}
				}
			}
		}
	}
}
