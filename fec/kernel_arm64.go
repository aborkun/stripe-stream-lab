// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build arm64 && !purego

package fec

import (
	"unsafe"

	"golang.org/x/sys/cpu"
)

//go:noescape
func mulAddEOR3(tab *[32]byte, dst, src *byte, n int)

//go:noescape
func mulAdd4EOR3(d0, d1, d2, d3, src *byte, n int, c0, c1, c2, c3 byte)

//go:noescape
func mulAdd4BatchEOR3(d0, d1, d2, d3, srcBase *byte, srcStride, k, rowBytes int, coeffs *byte)

//go:noescape
func mulAddNEON(tab *[32]byte, dst, src *byte, n int)

//go:noescape
func mulNEON(tab *[32]byte, dst, src *byte, n int)

//go:noescape
func mulAdd4NEON(d0, d1, d2, d3, src *byte, n int, c0, c1, c2, c3 byte)

//go:noescape
func mulAdd4BatchNEON(d0, d1, d2, d3, srcBase *byte, srcStride, k, rowBytes int, coeffs *byte)

//go:noescape
func sumPtr1NEON(d0 *byte, ptrs **byte, k, rowBytes int, coeffs, tailDst *byte, tailBack int)

//go:noescape
func sumPtr2NEON(d0, d1 *byte, ptrs **byte, k, rowBytes int, coeffs, tailDst *byte, tailBack int)

//go:noescape
func sumPtr4NEON(d0, d1, d2, d3 *byte, ptrs **byte, k, rowBytes int, coeffs, tailDst *byte, tailBack int)

//go:noescape
func sumPtr1EOR3(d0 *byte, ptrs **byte, k, rowBytes int, coeffs, tailDst *byte, tailBack int)

//go:noescape
func sumPtr2EOR3(d0, d1 *byte, ptrs **byte, k, rowBytes int, coeffs, tailDst *byte, tailBack int)

//go:noescape
func sumPtr4EOR3(d0, d1, d2, d3 *byte, ptrs **byte, k, rowBytes int, coeffs, tailDst *byte, tailBack int)

const (
	sumKindEOR3 uint8 = iota + 1
	sumKindNEON
)

func sumRuns(kr *kernel, dsts, srcs, coeffs [][]byte, l int) {
	sumByPtr(kr, dsts, srcs, coeffs, len(dsts[0]), l)
}

func sumPtrArch(kr *kernel, r int, d0, d1, d2, d3 *byte, ptrs **byte, k, rowBytes int, coeffs, tailDst *byte, tailBack int) {
	switch kr.sumKind {
	case sumKindEOR3:
		switch r {
		case 1:
			sumPtr1EOR3(d0, ptrs, k, rowBytes, coeffs, tailDst, tailBack)
		case 2:
			sumPtr2EOR3(d0, d1, ptrs, k, rowBytes, coeffs, tailDst, tailBack)
		default:
			sumPtr4EOR3(d0, d1, d2, d3, ptrs, k, rowBytes, coeffs, tailDst, tailBack)
		}
	case sumKindNEON:
		switch r {
		case 1:
			sumPtr1NEON(d0, ptrs, k, rowBytes, coeffs, tailDst, tailBack)
		case 2:
			sumPtr2NEON(d0, d1, ptrs, k, rowBytes, coeffs, tailDst, tailBack)
		default:
			sumPtr4NEON(d0, d1, d2, d3, ptrs, k, rowBytes, coeffs, tailDst, tailBack)
		}
	}
}

// Every arm64 processor has NEON. Those with the SHA-3 instructions (Apple's
// since the A13 and M1, Arm's Neoverse V1 and N2 and later) add three values
// in one instruction, EOR3, where the sum of the two halves' products and
// what was there takes NEON two.
var kernels = []kernel{
	{name: "neon-eor3", block: 16, block4: 16, block4Batch: 16, sum: true, sumUnit: 16, sumFusedTail: true, sumKind: sumKindEOR3, usable: cpu.ARM64.HasSHA3, why: "no SHA-3 instructions",
		mulAdd: func(dst, src []byte, c byte) {
			mulAddEOR3(&nibbles[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
		},
		mul: func(dst, src []byte, c byte) {
			mulNEON(&nibbles[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
		},
		mulAdd4: func(d0, d1, d2, d3, src []byte, c0, c1, c2, c3 byte) {
			mulAdd4EOR3(unsafe.SliceData(d0), unsafe.SliceData(d1), unsafe.SliceData(d2), unsafe.SliceData(d3), unsafe.SliceData(src), len(src), c0, c1, c2, c3)
		},
		mulAdd4Batch: func(d0, d1, d2, d3, srcBase []byte, srcStride, k, rowBytes int, coeffs []byte) {
			mulAdd4BatchEOR3(unsafe.SliceData(d0), unsafe.SliceData(d1), unsafe.SliceData(d2), unsafe.SliceData(d3), unsafe.SliceData(srcBase), srcStride, k, rowBytes, unsafe.SliceData(coeffs))
		}},
	{name: "neon", block: 16, block4: 16, block4Batch: 16, sum: true, sumUnit: 16, sumFusedTail: true, sumKind: sumKindNEON, usable: true,
		mulAdd: func(dst, src []byte, c byte) {
			mulAddNEON(&nibbles[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
		},
		mul: func(dst, src []byte, c byte) {
			mulNEON(&nibbles[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
		},
		mulAdd4: func(d0, d1, d2, d3, src []byte, c0, c1, c2, c3 byte) {
			mulAdd4NEON(unsafe.SliceData(d0), unsafe.SliceData(d1), unsafe.SliceData(d2), unsafe.SliceData(d3), unsafe.SliceData(src), len(src), c0, c1, c2, c3)
		},
		mulAdd4Batch: func(d0, d1, d2, d3, srcBase []byte, srcStride, k, rowBytes int, coeffs []byte) {
			mulAdd4BatchNEON(unsafe.SliceData(d0), unsafe.SliceData(d1), unsafe.SliceData(d2), unsafe.SliceData(d3), unsafe.SliceData(srcBase), srcStride, k, rowBytes, unsafe.SliceData(coeffs))
		}},
}
