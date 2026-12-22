// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build arm64 && !purego

package fec

import "unsafe"

//go:noescape
func xorManyNEON(dst, init, srcBase *byte, stride int, indices *int32, count, n int)

func xorManyArch(dst, srcBase []byte, stride int, indices []int32) int {
	n := len(dst)
	if n >= 16 {
		done := n &^ 15
		d := unsafe.SliceData(dst)
		xorManyNEON(d, d, unsafe.SliceData(srcBase), stride, unsafe.SliceData(indices), len(indices), done)
		return done
	}
	return 0
}

// xorManyFromArch computes dst[0:n] = init[0:n] ^ XOR_i srcBase[indices[i]*stride : ...].
// Because dst does not overlap init or srcBase, non-multiple-of-16 tails are
// handled in-kernel via an unmasked overlapping final vector with zero extra
// copy or scalar Go tail.
func xorManyFromArch(dst, init, srcBase []byte, stride int, indices []int32) int {
	n := len(dst)
	if n >= 16 {
		xorManyNEON(unsafe.SliceData(dst), unsafe.SliceData(init), unsafe.SliceData(srcBase), stride, unsafe.SliceData(indices), len(indices), n)
		return n
	}
	return 0
}
