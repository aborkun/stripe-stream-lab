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
	const stride = 1408
	slab := make([]byte, rows*stride+19)
	rng.Read(slab)

	lengths := []int{
		16, 17, 31, 32, 33, 47, 48, 63, 64, 65, 95, 96, 127, 128, 129,
		160, 192, 224, 255, 256, 257, 288, 320, 384,
		511, 512, 513, 536, 544, 576, 640, 768, 960, 1024, 1056, 1088, 1152,
		1201, 1203, 1216, 1240, 1248, 1280, 1312, 1344,
	}
	counts := []int{1, 2, 3, 4, 5, 17, 38, 64}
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
				initSrc := make([]byte, n+off+16)
				rng.Read(initSrc)

				want := append([]byte(nil), initDst...)
				refXorMany(want[off:off+n], srcBase, stride, indices)

				wantFrom := append([]byte(nil), initDst...)
				copy(wantFrom[off:off+n], initSrc[off:off+n])
				refXorMany(wantFrom[off:off+n], srcBase, stride, indices)

				// Pure SSE2 path: in-place (n%16==0) and fused non-overlapping (any n >= 16).
				if n%16 == 0 {
					gotSSE := append([]byte(nil), initDst...)
					d := unsafe.SliceData(gotSSE[off:])
					xorManySSE2(d, d, unsafe.SliceData(srcBase), stride, unsafe.SliceData(indices), k, n)
					if !bytes.Equal(gotSSE, want) {
						t.Fatalf("xorManySSE2 in-place mismatch: off=%d n=%d k=%d", off, n, k)
					}
				}
				if n >= 16 {
					gotSSE := append([]byte(nil), initDst...)
					xorManySSE2(unsafe.SliceData(gotSSE[off:]), unsafe.SliceData(initSrc[off:]), unsafe.SliceData(srcBase), stride, unsafe.SliceData(indices), k, n)
					if !bytes.Equal(gotSSE, wantFrom) {
						t.Fatalf("xorManySSE2 from mismatch: off=%d n=%d k=%d", off, n, k)
					}
				}

				// Pure AVX1 path: in-place (n%32==0) and fused non-overlapping (any n >= 32).
				if xorHasAVX && n >= 32 {
					if n%32 == 0 {
						gotAVX := append([]byte(nil), initDst...)
						d := unsafe.SliceData(gotAVX[off:])
						xorManyAVX(d, d, unsafe.SliceData(srcBase), stride, unsafe.SliceData(indices), k, n)
						if !bytes.Equal(gotAVX, want) {
							t.Fatalf("xorManyAVX in-place mismatch: off=%d n=%d k=%d", off, n, k)
						}
					}
					gotAVX := append([]byte(nil), initDst...)
					xorManyAVX(unsafe.SliceData(gotAVX[off:]), unsafe.SliceData(initSrc[off:]), unsafe.SliceData(srcBase), stride, unsafe.SliceData(indices), k, n)
					if !bytes.Equal(gotAVX, wantFrom) {
						t.Fatalf("xorManyAVX from mismatch: off=%d n=%d k=%d", off, n, k)
					}
				}

				// Pure AVX-512 path: in-place (n>=64 && n%32==0) and fused non-overlapping (any n >= 64).
				if xorHasAVX512 && n >= 64 {
					if n%32 == 0 {
						gotAVX512 := append([]byte(nil), initDst...)
						d := unsafe.SliceData(gotAVX512[off:])
						xorManyAVX512(d, d, unsafe.SliceData(srcBase), stride, unsafe.SliceData(indices), k, n)
						if !bytes.Equal(gotAVX512, want) {
							t.Fatalf("xorManyAVX512 in-place mismatch: off=%d n=%d k=%d", off, n, k)
						}
					}
					gotAVX512 := append([]byte(nil), initDst...)
					xorManyAVX512(unsafe.SliceData(gotAVX512[off:]), unsafe.SliceData(initSrc[off:]), unsafe.SliceData(srcBase), stride, unsafe.SliceData(indices), k, n)
					if !bytes.Equal(gotAVX512, wantFrom) {
						t.Fatalf("xorManyAVX512 from mismatch: off=%d n=%d k=%d", off, n, k)
					}
				}

				// Full dispatcher check (both xorMany and xorManyFrom).
				gotFull := append([]byte(nil), initDst...)
				xorMany(gotFull[off:off+n], srcBase, stride, indices)
				if !bytes.Equal(gotFull, want) {
					t.Fatalf("xorMany mismatch: off=%d n=%d k=%d", off, n, k)
				}
				gotFullFrom := append([]byte(nil), initDst...)
				xorManyFrom(gotFullFrom[off:off+n], initSrc[off:off+n], srcBase, stride, indices)
				if !bytes.Equal(gotFullFrom, wantFrom) {
					t.Fatalf("xorManyFrom mismatch: off=%d n=%d k=%d", off, n, k)
				}
			}
		}
	}
	t.Logf("xorMany amd64 paths checked: sse2=true avx=%v avx512=%v", xorHasAVX, xorHasAVX512)
}
