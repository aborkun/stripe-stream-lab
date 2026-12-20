// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package fec

// A kernel multiplies a run of bytes by one or four coefficients with the
// processor's vector instructions. On amd64 there are GFNI at 512 bits and at
// 256, AVX2, and SSSE3; on arm64 NEON, with and without the three-way
// exclusive-or of the SHA-3 instructions. Anything older, or of another kind,
// uses the table of products in Go, which is what the kernels are checked
// against, coefficient by coefficient.
//
// mulAdd and mul take slices of equal length, a multiple of block and not
// empty (a kernel whose block is 1 takes any length). mulAdd does
// dst[i] ^= c*src[i]; mul does dst[i] = c*src[i], and dst may be src.
// mulAdd4 takes five slices of equal length, a multiple of block4 and not
// empty, and computes d0..d3[i] ^= c0..c3*src[i] in a single pass over src.
// mulAdd4Batch computes d0..d3[0:rowBytes] ^= sum_{i=0..k-1} coeffs[i*4+j] *
// srcBase[i*srcStride : i*srcStride+rowBytes] for j in 0..3 with dst0..3 held
// live in SIMD registers across all k sources; rowBytes is a positive multiple
// of block4Batch and k > 0.
type kernel struct {
	name         string
	block        int // a power of two
	block4       int // a power of two
	block4Batch  int // a power of two
	sum          bool
	sumUnit      int   // minimum byte multiple for sumPtr (64 for gfni512, 32 for gfni/avx2, 16 for avx128/ssse3/neon)
	sumFusedTail bool  // true when sumPtrArch handles tailBack in the same source pass (arm64 NEON/EOR3)
	sumKind      uint8 // arch-specific dispatch tag for direct //go:noescape calls
	usable       bool
	why          string // when not usable: what the processor lacks
	mulAdd       func(dst, src []byte, c byte)
	mul          func(dst, src []byte, c byte)
	mulAdd4      func(d0, d1, d2, d3, src []byte, c0, c1, c2, c3 byte)
	mulAdd4Batch func(d0, d1, d2, d3, srcBase []byte, srcStride, k, rowBytes int, coeffs []byte)
}

// best is the kernel in use: the first usable one of this architecture's, or
// none.
var best = func() *kernel {
	for i := range kernels {
		if kernels[i].usable {
			return &kernels[i]
		}
	}
	return nil
}()

// Kernel names what multiplies symbols by coefficients on this processor.
func Kernel() string {
	if best == nil {
		return "table"
	}
	return best.name
}

// nibbles[c] is two tables of sixteen products of c: by the values a low half
// of a byte can take, and by those of a high half. A byte's product is the
// sum of the two, which a processor that shuffles bytes by a table (PSHUFB,
// TBL) finds sixteen or thirty-two at a time.
var nibbles = func() (t [256][32]byte) {
	for c := 0; c < 256; c++ {
		for x := 0; x < 16; x++ {
			t[c][x] = gmul(byte(c), byte(x))
			t[c][16+x] = gmul(byte(c), byte(x<<4))
		}
	}
	return t
}()
