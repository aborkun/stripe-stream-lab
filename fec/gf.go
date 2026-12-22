// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package fec is tsubasa's forward-error-correction core: a generation-based
// random linear code over GF(256). Source datagrams are sent verbatim
// (systematic -- zero decode cost when nothing is lost); a tunable number of
// repair symbols per generation lets the receiver reconstruct losses, including
// bursts, without a retransmit round trip. This is the loss-resilience half of
// "a good experience even on a bad line"; the redundancy ratio is meant to be
// driven by the measured loss rate.
//
// GF(256) uses the primitive polynomial 0x11D (x^8+x^4+x^3+x^2+1), the same
// field as Reed-Solomon. The two operations the code spends its time in --
// a symbol times a coefficient, added to another or in place -- go through a
// table of products, and on processors that have them through vector
// instructions (kernel.go).
package fec

import (
	"encoding/binary"
	"unsafe"
)

// The field's tables. They are initialised as variables, not in an init
// function: the tables the kernels use are made from them, and a variable is
// initialised after those it is made from, whatever file it stands in.
var gfExp, gfLog = func() (exp [512]byte, log [256]byte) {
	x := 1
	for i := 0; i < 255; i++ {
		exp[i] = byte(x)
		log[x] = byte(i)
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11D
		}
	}
	for i := 255; i < 512; i++ {
		exp[i] = exp[i-255]
	}
	return exp, log
}()

// gfMul[c][x] is c times x: a symbol is multiplied by a coefficient with one
// row of it, a lookup a byte and no branch.
var gfMul = func() *[256][256]byte {
	var t [256][256]byte
	for c := 1; c < 256; c++ {
		for x := 1; x < 256; x++ {
			t[c][x] = gfExp[int(gfLog[c])+int(gfLog[x])]
		}
	}
	return &t
}()

func gmul(a, b byte) byte {
	if a == 0 || b == 0 {
		return 0
	}
	return gfExp[int(gfLog[a])+int(gfLog[b])]
}

// ginv returns 1/a in GF(256); a must be non-zero.
func ginv(a byte) byte { return gfExp[255-int(gfLog[a])] }

// rowStride rounds a symbol byte length up to a 64-byte multiple so internal
// working rows never hit a scalar tail across AVX-512, AVX2, SSSE3, or NEON.
func rowStride(e int) int {
	return (e + 63) &^ 63
}

// wide is n rounded up to whole runs of 64 bytes.
func wide(n int) int { return (n + 63) &^ 63 }

// align64Off returns the byte offset in [0, 63] that aligns b to 64 bytes.
func align64Off(b []byte) int {
	if len(b) == 0 {
		return 0
	}
	return int(-uintptr(unsafe.Pointer(unsafe.SliceData(b))) & 63)
}

// wideBuf is n bytes with room for whole runs of 64 after them, the first at
// an address that is a multiple of 64.
func wideBuf(n int) []byte {
	if n == 0 {
		return []byte{}
	}
	b := make([]byte, wide(n)+63)
	off := align64Off(b)
	return b[off : off+n : off+wide(n)]
}

// addSum does dsts[j] ^= coeffs[j][i]*srcs[i] over GF(256) for every
// destination j and source i: the destinations of one length, the sources at
// least as long, and all of them with room for whole runs of 64 bytes (laid
// out by wideBuf and layOut), which a kernel that has sum reads and writes up
// to. It keeps up to four destinations in registers while every source is
// read once and added into all of them.
func addSum(dsts, srcs, coeffs [][]byte) {
	if len(dsts) == 0 || len(dsts[0]) == 0 || len(srcs) == 0 {
		return
	}
	if k := best; k == nil || !k.sum {
		for j, d := range dsts {
			for i, s := range srcs {
				addMul(d, s[:len(d)], coeffs[j][i])
			}
		}
		return
	}
	sumBy(dsts, srcs, coeffs, wide(len(dsts[0])), 0)
}

// sumBy hands the destinations to the active SIMD kernel four, two, or one at
// a time, cut to n bytes: the sources laid out when l == 0, else those of
// length l among them in-place (each taken as the symbol layOut would make of
// it, and the rest passed over; n is then wide(l+symLenHdr), and the
// coefficients are of every source).
func sumBy(dsts, srcs, coeffs [][]byte, n, l int) {
	kr := best
	if kr.sumUnit < 64 {
		if l == 0 {
			sumByPtrFlat(kr, dsts, srcs, coeffs, n)
		} else {
			sumByPtrInPlace(kr, dsts, srcs, coeffs, l)
		}
		return
	}
	var group [4][]byte
	for len(dsts) > 0 {
		r := 1
		if len(dsts) >= 4 {
			r = 4
		} else if len(dsts) >= 2 {
			r = 2
		}
		for j := 0; j < r; j++ {
			group[j] = dsts[j][:n]
		}
		sumRuns(kr, group[:r], srcs, coeffs[:r], l)
		dsts, coeffs = dsts[r:], coeffs[r:]
	}
}

func sumByPtrFlat(kr *kernel, dsts, srcs, coeffs [][]byte, n int) {
	if len(dsts) == 0 || len(srcs) == 0 {
		return
	}
	if len(srcs) <= 64 {
		var ptrStack [64]*byte
		var cStack [4 * 64]byte
		sumByPtrFlatBuf(kr, dsts, srcs, coeffs, n, ptrStack[:len(srcs)], cStack[:])
		return
	}
	sumByPtrFlatLarge(kr, dsts, srcs, coeffs, n)
}

//go:noinline
func sumByPtrFlatLarge(kr *kernel, dsts, srcs, coeffs [][]byte, n int) {
	if len(srcs) <= 512 {
		var ptrStack [512]*byte
		var cStack [4 * 512]byte
		sumByPtrFlatBuf(kr, dsts, srcs, coeffs, n, ptrStack[:len(srcs)], cStack[:])
		return
	}
	ptrs := make([]*byte, len(srcs))
	cBuf := make([]byte, 4*len(srcs))
	sumByPtrFlatBuf(kr, dsts, srcs, coeffs, n, ptrs, cBuf)
}

func sumByPtrFlatBuf(kr *kernel, dsts, srcs, coeffs [][]byte, n int, ptrs []*byte, cBuf []byte) {
	cnt := len(srcs)
	for i, s := range srcs {
		ptrs[i] = unsafe.SliceData(s)
	}
	ptrData := unsafe.SliceData(ptrs)
	cData := unsafe.SliceData(cBuf)
	for len(dsts) > 0 {
		r := 1
		if len(dsts) >= 4 {
			r = 4
		} else if len(dsts) >= 2 {
			r = 2
		}
		switch r {
		case 1:
			sumPtrArch(kr, 1, unsafe.SliceData(dsts[0]), nil, nil, nil,
				ptrData, cnt, n, unsafe.SliceData(coeffs[0]), nil, 0)
		case 2:
			c0, c1 := coeffs[0], coeffs[1]
			for m := 0; m < cnt; m++ {
				cBuf[2*m] = c0[m]
				cBuf[2*m+1] = c1[m]
			}
			sumPtrArch(kr, 2, unsafe.SliceData(dsts[0]), unsafe.SliceData(dsts[1]), nil, nil,
				ptrData, cnt, n, cData, nil, 0)
		default:
			c0, c1, c2, c3 := coeffs[0], coeffs[1], coeffs[2], coeffs[3]
			for m := 0; m < cnt; m++ {
				off := 4 * m
				cBuf[off] = c0[m]
				cBuf[off+1] = c1[m]
				cBuf[off+2] = c2[m]
				cBuf[off+3] = c3[m]
			}
			sumPtrArch(kr, 4,
				unsafe.SliceData(dsts[0]), unsafe.SliceData(dsts[1]),
				unsafe.SliceData(dsts[2]), unsafe.SliceData(dsts[3]),
				ptrData, cnt, n, cData, nil, 0)
		}
		dsts, coeffs = dsts[r:], coeffs[r:]
	}
}

// sumByPtrInPlace implements zero-copy in-place sumBy (l > 0) for pointer-array
// SIMD kernels (GFNI-256, AVX2, AVX128, SSSE3, NEON, NEON-EOR3).
//
// Matching source pointers are filtered ONCE across all destination groups so
// large multi-repair / multi-missing batches avoid repeating pointer filtering
// and stack zeroing:
//   - Header bytes 0..1 are folded by GF(256) linearity (2 table lookups/dst).
//   - On amd64 (non-fused tail), when l >= 2*unit, the tail uses a full 2*unit
//     (64B on AVX2/GFNI, 32B on AVX128/SSSE3) 4x2 tile pass so no extra 4x1
//     remainder pass is executed.
//   - On arm64 (sumFusedTail), the 16B tail pass executes inside the same
//     source-pair outer loop with zero nibble-table reloads.
func sumByPtrInPlace(kr *kernel, dsts, srcs, coeffs [][]byte, l int) {
	if len(dsts) == 0 || len(srcs) == 0 {
		return
	}
	if len(srcs) <= 64 {
		var ptrStack [64]*byte
		var idxStack [64]int32
		var cStack [4 * 64]byte
		sumByPtrInPlaceBuf(kr, dsts, srcs, coeffs, l, ptrStack[:0], idxStack[:0], cStack[:])
		return
	}
	sumByPtrInPlaceLarge(kr, dsts, srcs, coeffs, l)
}

//go:noinline
func sumByPtrInPlaceLarge(kr *kernel, dsts, srcs, coeffs [][]byte, l int) {
	if len(srcs) <= 512 {
		var ptrStack [512]*byte
		var idxStack [512]int32
		var cStack [4 * 512]byte
		sumByPtrInPlaceBuf(kr, dsts, srcs, coeffs, l, ptrStack[:0], idxStack[:0], cStack[:])
		return
	}
	ptrs := make([]*byte, 0, len(srcs))
	idxs := make([]int32, 0, len(srcs))
	cBuf := make([]byte, 4*len(srcs))
	sumByPtrInPlaceBuf(kr, dsts, srcs, coeffs, l, ptrs, idxs, cBuf)
}

func sumByPtrInPlaceBuf(kr *kernel, dsts, srcs, coeffs [][]byte, l int, ptrs []*byte, idxs []int32, cBuf []byte) {
	// Filter matching sources ONCE for all destinations.
	for i, s := range srcs {
		if len(s) == l {
			ptrs = append(ptrs, unsafe.SliceData(s))
			idxs = append(idxs, int32(i))
		}
	}
	cnt := len(ptrs)
	if cnt == 0 {
		return
	}

	hi, lo := byte(l>>8), byte(l)
	unit := kr.sumUnit
	if l < unit {
		for j, dFull := range dsts {
			cj := coeffs[j]
			var cx byte
			for m := 0; m < cnt; m++ {
				cx ^= cj[idxs[m]]
			}
			if cx != 0 {
				dFull[0] ^= gfMul[cx][hi]
				dFull[1] ^= gfMul[cx][lo]
			}
			d := dFull[symLenHdr : symLenHdr+l]
			for m := 0; m < cnt; m++ {
				idx := idxs[m]
				addMul(d, srcs[idx], cj[idx])
			}
		}
		return
	}

	tailUnit := unit
	if !kr.sumFusedTail && l >= 2*unit {
		tailUnit = 2 * unit
	}
	aligned := l &^ (tailUnit - 1)
	rem := l - aligned

	if rem > 0 && !kr.sumFusedTail {
		sumByPtrInPlaceWithTail(kr, dsts, coeffs, ptrs, idxs, cBuf, l, aligned, tailUnit, rem, hi, lo)
		return
	}

	tailBack := 0
	if rem > 0 {
		tailBack = unit - rem
	}
	ptrData := unsafe.SliceData(ptrs)
	cData := unsafe.SliceData(cBuf)
	for len(dsts) > 0 {
		r := 1
		if len(dsts) >= 4 {
			r = 4
		} else if len(dsts) >= 2 {
			r = 2
		}
		packInPlaceCoeffs(r, cnt, dsts, coeffs, idxs, cBuf, hi, lo)

		var d0, d1, d2, d3 *byte
		d0 = &dsts[0][symLenHdr]
		if r >= 2 {
			d1 = &dsts[1][symLenHdr]
		}
		if r == 4 {
			d2 = &dsts[2][symLenHdr]
			d3 = &dsts[3][symLenHdr]
		}

		if kr.sumFusedTail {
			var acc [4][16]byte
			var tailPtr *byte
			if rem > 0 {
				tailPtr = &acc[0][0]
			}
			sumPtrArch(kr, r, d0, d1, d2, d3, ptrData, cnt, aligned, cData, tailPtr, tailBack)
			if rem > 0 {
				for j := 0; j < r; j++ {
					d := dsts[j][symLenHdr+aligned : symLenHdr+l]
					a := acc[j][16-rem : 16]
					for x := 0; x < rem; x++ {
						d[x] ^= a[x]
					}
				}
			}
		} else {
			sumPtrArch(kr, r, d0, d1, d2, d3, ptrData, cnt, aligned, cData, nil, 0)
		}
		dsts, coeffs = dsts[r:], coeffs[r:]
	}
}

//go:noinline
func sumByPtrInPlaceWithTail(kr *kernel, dsts, coeffs [][]byte, ptrs []*byte, idxs []int32, cBuf []byte, l, aligned, tailUnit, rem int, hi, lo byte) {
	cnt := len(ptrs)
	var tailPtrStack [512]*byte
	var tailPtrs []*byte
	if cnt <= len(tailPtrStack) {
		tailPtrs = tailPtrStack[:cnt]
	} else {
		tailPtrs = make([]*byte, cnt)
	}
	tailOff := l - tailUnit
	for m := 0; m < cnt; m++ {
		tailPtrs[m] = (*byte)(unsafe.Add(unsafe.Pointer(ptrs[m]), tailOff))
	}
	ptrData := unsafe.SliceData(ptrs)
	tailPtrData := unsafe.SliceData(tailPtrs)
	cData := unsafe.SliceData(cBuf)
	for len(dsts) > 0 {
		r := 1
		if len(dsts) >= 4 {
			r = 4
		} else if len(dsts) >= 2 {
			r = 2
		}
		packInPlaceCoeffs(r, cnt, dsts, coeffs, idxs, cBuf, hi, lo)

		var d0, d1, d2, d3 *byte
		d0 = &dsts[0][symLenHdr]
		if r >= 2 {
			d1 = &dsts[1][symLenHdr]
		}
		if r == 4 {
			d2 = &dsts[2][symLenHdr]
			d3 = &dsts[3][symLenHdr]
		}
		sumPtrArch(kr, r, d0, d1, d2, d3, ptrData, cnt, aligned, cData, nil, 0)
		var acc [4][64]byte
		sumPtrArch(kr, r, &acc[0][0], &acc[1][0], &acc[2][0], &acc[3][0],
			tailPtrData, cnt, tailUnit, cData, nil, 0)
		for j := 0; j < r; j++ {
			d := dsts[j][symLenHdr+aligned : symLenHdr+l]
			a := acc[j][tailUnit-rem : tailUnit]
			for x := 0; x < rem; x++ {
				d[x] ^= a[x]
			}
		}
		dsts, coeffs = dsts[r:], coeffs[r:]
	}
}

func packInPlaceCoeffs(r, cnt int, dsts, coeffs [][]byte, idxs []int32, cBuf []byte, hi, lo byte) {
	var hdrXor [4]byte
	switch r {
	case 1:
		c0 := coeffs[0]
		var h0 byte
		for m := 0; m < cnt; m++ {
			v0 := c0[idxs[m]]
			h0 ^= v0
			cBuf[m] = v0
		}
		hdrXor[0] = h0
	case 2:
		c0, c1 := coeffs[0], coeffs[1]
		var h0, h1 byte
		for m := 0; m < cnt; m++ {
			idx := idxs[m]
			v0, v1 := c0[idx], c1[idx]
			h0 ^= v0
			h1 ^= v1
			cBuf[2*m] = v0
			cBuf[2*m+1] = v1
		}
		hdrXor[0], hdrXor[1] = h0, h1
	default:
		c0, c1, c2, c3 := coeffs[0], coeffs[1], coeffs[2], coeffs[3]
		var h0, h1, h2, h3 byte
		for m := 0; m < cnt; m++ {
			idx := idxs[m]
			v0, v1, v2, v3 := c0[idx], c1[idx], c2[idx], c3[idx]
			h0 ^= v0
			h1 ^= v1
			h2 ^= v2
			h3 ^= v3
			off := 4 * m
			cBuf[off] = v0
			cBuf[off+1] = v1
			cBuf[off+2] = v2
			cBuf[off+3] = v3
		}
		hdrXor[0], hdrXor[1], hdrXor[2], hdrXor[3] = h0, h1, h2, h3
	}
	for j := 0; j < r; j++ {
		if cx := hdrXor[j]; cx != 0 {
			dsts[j][0] ^= gfMul[cx][hi]
			dsts[j][1] ^= gfMul[cx][lo]
		}
	}
}

// addMul does dst[i] ^= src[i]*c over GF(256), element-wise. dst and src must be
// the same length.
func addMul(dst, src []byte, c byte) {
	if c == 0 {
		return
	}
	src = src[:len(dst)]
	n := 0
	if k := best; k != nil && len(dst) >= k.block {
		if n = len(dst); !k.tail {
			n &^= k.block - 1
		}
		k.mulAdd(dst[:n], src[:n], c)
	}
	if n < len(dst) {
		row := &gfMul[c]
		for i := n; i < len(dst); i++ {
			dst[i] ^= row[src[i]]
		}
	}
}

// addMul4BatchTable computes d0..d3[0:rowBytes] ^= sum_{i=0..k-1} coeffs[i*4+j] * src[i][0:rowBytes]
// for j in 0..3 using the product table.
func addMul4BatchTable(d0, d1, d2, d3, srcBase []byte, srcStride, k, rowBytes int, coeffs []byte) {
	d0, d1, d2, d3 = d0[:rowBytes], d1[:rowBytes], d2[:rowBytes], d3[:rowBytes]
	for i := 0; i < k; i++ {
		co := i * 4
		c0, c1, c2, c3 := coeffs[co], coeffs[co+1], coeffs[co+2], coeffs[co+3]
		if c0|c1|c2|c3 == 0 {
			continue
		}
		src := srcBase[i*srcStride : i*srcStride+rowBytes]
		t0, t1, t2, t3 := &gfMul[c0], &gfMul[c1], &gfMul[c2], &gfMul[c3]
		for pos, x := range src {
			d0[pos] ^= t0[x]
			d1[pos] ^= t1[x]
			d2[pos] ^= t2[x]
			d3[pos] ^= t3[x]
		}
	}
}

// addMul4Batch computes d0..d3[0:rowBytes] ^= sum_{i=0..k-1} coeffs[i*4+j] * src[i][0:rowBytes]
// for j in 0..3, where src[i] begins at srcBase[i*srcStride:]. On SIMD kernels,
// dst0..3 stay live in vector registers across the entire k-source sum.
func addMul4Batch(d0, d1, d2, d3, srcBase []byte, srcStride, k, rowBytes int, coeffs []byte) {
	if k <= 0 || rowBytes <= 0 {
		return
	}
	done := 0
	if kr := best; kr != nil && kr.mulAdd4Batch != nil && rowBytes >= kr.block4Batch {
		done = rowBytes &^ (kr.block4Batch - 1)
		kr.mulAdd4Batch(d0[:done], d1[:done], d2[:done], d3[:done], srcBase, srcStride, k, done, coeffs)
	}
	if done < rowBytes {
		addMul4BatchTable(d0[done:rowBytes], d1[done:rowBytes], d2[done:rowBytes], d3[done:rowBytes],
			srcBase[done:], srcStride, k, rowBytes-done, coeffs)
	}
}

// scale does v[i] *= c over GF(256), in place.
func scale(v []byte, c byte) {
	if c == 1 {
		return
	}
	if c == 0 {
		clear(v)
		return
	}
	n := 0
	if k := best; k != nil && len(v) >= k.block {
		n = len(v) &^ (k.block - 1)
		k.mul(v[:n], v[:n], c)
	}
	if n < len(v) {
		row := &gfMul[c]
		for i := n; i < len(v); i++ {
			v[i] = row[v[i]]
		}
	}
}

// genCoeffs deterministically derives n non-zero GF(256) coefficients from a
// seed. Encoder and decoder call this with the same (seed, n), so repair
// coefficients need not be transmitted.
//
// xorshift is linear over GF(2): the coefficients of seeds a^b are those of a
// plus those of b, byte by byte -- which is addition in GF(256). Repairs whose
// seeds are dependent over GF(2) are dependent equations, and no more than 33
// seeds can be independent: a generation that needs more repairs than that
// never decodes, and one that needs a score of them decodes only if its seeds
// happen to be independent. Seeds spread by a hash (repairSeed) make the
// latter likely; genCoeffsMixed, which peers must agree to use, removes the
// limit.
func genCoeffs(seed uint32, n int) []byte {
	out := make([]byte, n)
	fillCoeffs(seed, out)
	return out
}

func fillCoeffs(seed uint32, out []byte) {
	s := uint64(seed)<<1 | 1
	for i := range out {
		s ^= s << 13
		s ^= s >> 7
		s ^= s << 17
		c := byte(s)
		if c == 0 {
			c = 1
		}
		out[i] = c
	}
}

// genCoeffsMixed derives n non-zero coefficients through splitmix64, whose
// multiplications make them no linear function of the seed: repairs behave as
// random equations, as many as a generation needs.
func genCoeffsMixed(seed uint32, n int) []byte {
	const lo7 = 0x7f7f7f7f7f7f7f7f
	x := uint64(seed) * 0x9e3779b97f4a7c15
	out := make([]byte, (n+7)&^7)
	for i := 0; i < n; i += 8 {
		x += 0x9e3779b97f4a7c15
		z := x
		z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
		z = (z ^ z>>27) * 0x94d049bb133111eb
		z ^= z >> 31
		zero := ^((z&lo7 + lo7) | z | lo7)
		binary.LittleEndian.PutUint64(out[i:], z|zero>>7)
	}
	return out[:n]
}

func fillCoeffsMixed(seed uint32, out []byte) {
	const lo7 = 0x7f7f7f7f7f7f7f7f
	x := uint64(seed) * 0x9e3779b97f4a7c15
	n := len(out)
	i := 0
	for ; i+8 <= n; i += 8 {
		x += 0x9e3779b97f4a7c15
		z := x
		z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
		z = (z ^ z>>27) * 0x94d049bb133111eb
		z ^= z >> 31
		zero := ^((z&lo7 + lo7) | z | lo7)
		binary.LittleEndian.PutUint64(out[i:], z|zero>>7)
	}
	if i < n {
		x += 0x9e3779b97f4a7c15
		z := x
		z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
		z = (z ^ z>>27) * 0x94d049bb133111eb
		z ^= z >> 31
		zero := ^((z&lo7 + lo7) | z | lo7)
		z |= zero >> 7
		for ; i < n; i++ {
			out[i] = byte(z)
			z >>= 8
		}
	}
}

// coeffsFor is the coefficient row of a repair under either scheme.
func coeffsFor(seed uint32, n int, mixed bool) []byte {
	if mixed {
		return genCoeffsMixed(seed, n)
	}
	return genCoeffs(seed, n)
}

func fillCoeffsFor(seed uint32, out []byte, mixed bool) {
	if mixed {
		fillCoeffsMixed(seed, out)
		return
	}
	fillCoeffs(seed, out)
}
