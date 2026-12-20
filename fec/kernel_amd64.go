// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build amd64 && !purego

package fec

import (
	"unsafe"

	"golang.org/x/sys/cpu"
)

// The processor's own report of what it has (leaf 7 of CPUID): x/sys/cpu
// reports GFNI only together with AVX-512, and the 256-bit form needs AVX
// alone.
func cpuid7() (ebx, ecx, edx uint32)

//go:noescape
func mulAddSSSE3(tab *[32]byte, dst, src *byte, n int)

//go:noescape
func mulSSSE3(tab *[32]byte, dst, src *byte, n int)

//go:noescape
func mulAdd4SSSE3(d0, d1, d2, d3, src *byte, n int, c0, c1, c2, c3 byte)

//go:noescape
func mulAdd4BatchSSSE3(d0, d1, d2, d3, srcBase *byte, srcStride, k, rowBytes int, coeffs *byte)

//go:noescape
func mulAddAVX128(tab *[32]byte, dst, src *byte, n int)

//go:noescape
func mulAVX128(tab *[32]byte, dst, src *byte, n int)

//go:noescape
func mulAdd4AVX128(d0, d1, d2, d3, src *byte, n int, c0, c1, c2, c3 byte)

//go:noescape
func mulAdd4BatchAVX128(d0, d1, d2, d3, srcBase *byte, srcStride, k, rowBytes int, coeffs *byte)

//go:noescape
func mulAddAVX2(tab *[32]byte, dst, src *byte, n int)

//go:noescape
func mulAVX2(tab *[32]byte, dst, src *byte, n int)

//go:noescape
func mulAdd4AVX2(d0, d1, d2, d3, src *byte, n int, c0, c1, c2, c3 byte)

//go:noescape
func mulAdd4BatchAVX2(d0, d1, d2, d3, srcBase *byte, srcStride, k, rowBytes int, coeffs *byte)

//go:noescape
func mulAddGFNI512(m uint64, dst, src *byte, n int)

//go:noescape
func mulGFNI512(m uint64, dst, src *byte, n int)

//go:noescape
func mulAdd4GFNI512(d0, d1, d2, d3, src *byte, n int, c0, c1, c2, c3 byte)

//go:noescape
func mulAdd4BatchGFNI512(d0, d1, d2, d3, srcBase *byte, srcStride, k, rowBytes int, coeffs *byte)

//go:generate go run gen_sum.go

//go:noescape
func sumGFNI512(dst *byte, n int, srcs *[]byte, nsrc int, c0 *byte, tab *[256]uint64)

//go:noescape
func sum2GFNI512(dst0, dst1 *byte, n int, srcs *[]byte, nsrc int, c0, c1 *byte, tab *[256]uint64)

//go:noescape
func sum4GFNI512(dst0, dst1, dst2, dst3 *byte, n int, srcs *[]byte, nsrc int, c0, c1, c2, c3 *byte, tab *[256]uint64)

//go:noescape
func sumInGFNI512(dst *byte, n int, srcs *[]byte, nsrc int, c0 *byte, tab *[256]uint64, l int)

//go:noescape
func sumIn2GFNI512(dst0, dst1 *byte, n int, srcs *[]byte, nsrc int, c0, c1 *byte, tab *[256]uint64, l int)

//go:noescape
func sumIn4GFNI512(dst0, dst1, dst2, dst3 *byte, n int, srcs *[]byte, nsrc int, c0, c1, c2, c3 *byte, tab *[256]uint64, l int)

//go:noescape
func mulAddGFNI(m uint64, dst, src *byte, n int)

//go:noescape
func mulGFNI(m uint64, dst, src *byte, n int)

//go:noescape
func mulAdd4GFNI(d0, d1, d2, d3, src *byte, n int, c0, c1, c2, c3 byte)

//go:noescape
func mulAdd4BatchGFNI(d0, d1, d2, d3, srcBase *byte, srcStride, k, rowBytes int, coeffs *byte)

// affine[c] is multiplication by c as GF2P8AFFINEQB takes it: eight rows of
// eight bits, the row for bit i of the product in byte 7-i, its bit j set
// when bit i of c times 2^j is. (The instruction's own multiply, GF2P8MULB,
// is in another field: AES's, 0x11B.)
var affine = func() (t [256]uint64) {
	for c := 0; c < 256; c++ {
		var m uint64
		for i := 0; i < 8; i++ {
			var row uint64
			for j := 0; j < 8; j++ {
				if gmul(byte(c), 1<<j)>>i&1 == 1 {
					row |= 1 << j
				}
			}
			m |= row << (8 * (7 - i))
		}
		t[c] = m
	}
	return t
}()

var kernels = func() []kernel {
	// x/sys/cpu reports AVX2 only where the system keeps the wide registers
	// across switches of thread, which the 256-bit GFNI form needs as well.
	_, ecx, _ := cpuid7()
	gfni := ecx>>8&1 == 1
	// The 512-bit form wants AVX-512 with byte masks (for the last bytes of a
	// run, which it does itself) and BMI2 (to make the mask). Every processor
	// with GFNI and AVX-512 has both, and none of them slows its clock for
	// 512-bit instructions as light as these, as the first AVX-512
	// processors did -- which have no GFNI, and use the avx2 kernel.
	wide := cpu.X86.HasAVX512F && cpu.X86.HasAVX512BW && cpu.X86.HasAVX512GFNI && cpu.X86.HasBMI2
	ks := []kernel{
		{name: "gfni512", block: 1, block4: 64, block4Batch: 64, usable: wide, why: "no GFNI with AVX-512",
			mulAdd: func(dst, src []byte, c byte) {
				mulAddGFNI512(affine[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
			},
			mul: func(dst, src []byte, c byte) {
				mulGFNI512(affine[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
			},
			mulAdd4: func(d0, d1, d2, d3, src []byte, c0, c1, c2, c3 byte) {
				mulAdd4GFNI512(unsafe.SliceData(d0), unsafe.SliceData(d1), unsafe.SliceData(d2), unsafe.SliceData(d3), unsafe.SliceData(src), len(src), c0, c1, c2, c3)
			},
			mulAdd4Batch: func(d0, d1, d2, d3, srcBase []byte, srcStride, k, rowBytes int, coeffs []byte) {
				mulAdd4BatchGFNI512(unsafe.SliceData(d0), unsafe.SliceData(d1), unsafe.SliceData(d2), unsafe.SliceData(d3), unsafe.SliceData(srcBase), srcStride, k, rowBytes, unsafe.SliceData(coeffs))
			}},
		{name: "gfni", block: 16, block4: 32, block4Batch: 64, usable: cpu.X86.HasAVX2 && gfni, why: "no GFNI with AVX2",
			mulAdd: func(dst, src []byte, c byte) {
				mulAddGFNI(affine[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
			},
			mul: func(dst, src []byte, c byte) {
				mulGFNI(affine[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
			},
			mulAdd4: func(d0, d1, d2, d3, src []byte, c0, c1, c2, c3 byte) {
				mulAdd4GFNI(unsafe.SliceData(d0), unsafe.SliceData(d1), unsafe.SliceData(d2), unsafe.SliceData(d3), unsafe.SliceData(src), len(src), c0, c1, c2, c3)
			},
			mulAdd4Batch: func(d0, d1, d2, d3, srcBase []byte, srcStride, k, rowBytes int, coeffs []byte) {
				mulAdd4BatchGFNI(unsafe.SliceData(d0), unsafe.SliceData(d1), unsafe.SliceData(d2), unsafe.SliceData(d3), unsafe.SliceData(srcBase), srcStride, k, rowBytes, unsafe.SliceData(coeffs))
			}},
		{name: "avx2", block: 16, block4: 32, block4Batch: 64, usable: cpu.X86.HasAVX2, why: "no AVX2",
			mulAdd: func(dst, src []byte, c byte) {
				mulAddAVX2(&nibbles[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
			},
			mul: func(dst, src []byte, c byte) {
				mulAVX2(&nibbles[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
			},
			mulAdd4: func(d0, d1, d2, d3, src []byte, c0, c1, c2, c3 byte) {
				mulAdd4AVX2(unsafe.SliceData(d0), unsafe.SliceData(d1), unsafe.SliceData(d2), unsafe.SliceData(d3), unsafe.SliceData(src), len(src), c0, c1, c2, c3)
			},
			mulAdd4Batch: func(d0, d1, d2, d3, srcBase []byte, srcStride, k, rowBytes int, coeffs []byte) {
				mulAdd4BatchAVX2(unsafe.SliceData(d0), unsafe.SliceData(d1), unsafe.SliceData(d2), unsafe.SliceData(d3), unsafe.SliceData(srcBase), srcStride, k, rowBytes, unsafe.SliceData(coeffs))
			}},
		{name: "avx128", block: 16, block4: 16, block4Batch: 32, usable: cpu.X86.HasAVX && cpu.X86.HasSSSE3, why: "no AVX",
			mulAdd: func(dst, src []byte, c byte) {
				mulAddAVX128(&nibbles[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
			},
			mul: func(dst, src []byte, c byte) {
				mulAVX128(&nibbles[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
			},
			mulAdd4: func(d0, d1, d2, d3, src []byte, c0, c1, c2, c3 byte) {
				mulAdd4AVX128(unsafe.SliceData(d0), unsafe.SliceData(d1), unsafe.SliceData(d2), unsafe.SliceData(d3), unsafe.SliceData(src), len(src), c0, c1, c2, c3)
			},
			mulAdd4Batch: func(d0, d1, d2, d3, srcBase []byte, srcStride, k, rowBytes int, coeffs []byte) {
				mulAdd4BatchAVX128(unsafe.SliceData(d0), unsafe.SliceData(d1), unsafe.SliceData(d2), unsafe.SliceData(d3), unsafe.SliceData(srcBase), srcStride, k, rowBytes, unsafe.SliceData(coeffs))
			}},
		{name: "ssse3", block: 16, block4: 16, block4Batch: 32, usable: cpu.X86.HasSSSE3, why: "no SSSE3",
			mulAdd: func(dst, src []byte, c byte) {
				mulAddSSSE3(&nibbles[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
			},
			mul: func(dst, src []byte, c byte) {
				mulSSSE3(&nibbles[c], unsafe.SliceData(dst), unsafe.SliceData(src), len(dst))
			},
			mulAdd4: func(d0, d1, d2, d3, src []byte, c0, c1, c2, c3 byte) {
				mulAdd4SSSE3(unsafe.SliceData(d0), unsafe.SliceData(d1), unsafe.SliceData(d2), unsafe.SliceData(d3), unsafe.SliceData(src), len(src), c0, c1, c2, c3)
			},
			mulAdd4Batch: func(d0, d1, d2, d3, srcBase []byte, srcStride, k, rowBytes int, coeffs []byte) {
				mulAdd4BatchSSSE3(unsafe.SliceData(d0), unsafe.SliceData(d1), unsafe.SliceData(d2), unsafe.SliceData(d3), unsafe.SliceData(srcBase), srcStride, k, rowBytes, unsafe.SliceData(coeffs))
			}},
	}
	return ks
}()
