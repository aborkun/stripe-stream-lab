// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build amd64 && !purego

package fec

import (
	"unsafe"

	"golang.org/x/sys/cpu"
)

//go:noescape
func xorManyAVX512(dst, init, srcBase *byte, stride int, indices *int32, count, n int)

//go:noescape
func xorManyAVX(dst, init, srcBase *byte, stride int, indices *int32, count, n int)

//go:noescape
func xorManySSE2(dst, init, srcBase *byte, stride int, indices *int32, count, n int)

var (
	xorHasAVX = cpu.X86.HasAVX
	// Match gfni512 in kernel_amd64.go: gate 512-bit ZMM on GFNI+AVX512BW+BMI2 so
	// older Skylake-X parts without GFNI avoid AVX-512 frequency downclocking.
	xorHasAVX512 = cpu.X86.HasAVX512F && cpu.X86.HasAVX512BW && cpu.X86.HasAVX512GFNI && cpu.X86.HasBMI2
)

func xorManyArch(dst, srcBase []byte, stride int, indices []int32) int {
	n := len(dst)
	d := unsafe.SliceData(dst)
	if xorHasAVX512 && n >= 64 {
		done := n &^ 31
		xorManyAVX512(d, d, unsafe.SliceData(srcBase), stride, unsafe.SliceData(indices), len(indices), done)
		return done
	}
	if xorHasAVX && n >= 32 {
		done := n &^ 31
		xorManyAVX(d, d, unsafe.SliceData(srcBase), stride, unsafe.SliceData(indices), len(indices), done)
		return done
	}
	if n >= 16 {
		done := n &^ 15
		xorManySSE2(d, d, unsafe.SliceData(srcBase), stride, unsafe.SliceData(indices), len(indices), done)
		return done
	}
	return 0
}

// xorManyFromArch computes dst[0:n] = init[0:n] ^ XOR_i srcBase[indices[i]*stride : ...].
// Because dst does not overlap init or srcBase, non-multiple-of-32/16 tails are
// handled in-kernel via an unmasked overlapping final vector with zero extra
// copy or mask table.
func xorManyFromArch(dst, init, srcBase []byte, stride int, indices []int32) int {
	n := len(dst)
	d := unsafe.SliceData(dst)
	in := unsafe.SliceData(init)
	if xorHasAVX512 && n >= 64 {
		xorManyAVX512(d, in, unsafe.SliceData(srcBase), stride, unsafe.SliceData(indices), len(indices), n)
		return n
	}
	if xorHasAVX && n >= 32 {
		xorManyAVX(d, in, unsafe.SliceData(srcBase), stride, unsafe.SliceData(indices), len(indices), n)
		return n
	}
	if n >= 16 {
		xorManySSE2(d, in, unsafe.SliceData(srcBase), stride, unsafe.SliceData(indices), len(indices), n)
		return n
	}
	return 0
}
