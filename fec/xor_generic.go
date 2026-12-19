// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build (!amd64 && !arm64) || purego

package fec

import "crypto/subtle"

func xorManyArch(dst, srcBase []byte, stride int, indices []int32) int {
	n := len(dst)
	for _, idx := range indices {
		off := int(idx) * stride
		subtle.XORBytes(dst, dst, srcBase[off:off+n])
	}
	return n
}
