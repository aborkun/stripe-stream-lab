// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package fec

import (
	"encoding/binary"
	"errors"
	"math/bits"
	"unsafe"
)

const (
	hybridH      = 12
	hybridTile   = 16
	hybridPConst = 0x504345434f444500
	hybridRConst = 0x584f524c41420000
	sm64Inc      = 0x9e3779b97f4a7c15
)

var (
	errHybridInvalidCount  = errors.New("fec: invalid source count")
	errHybridInvalidSymLen = errors.New("fec: invalid symbol size")
	errHybridReleased      = errors.New("fec: hybrid encoder released")
	errHybridShortDst      = errors.New("fec: destination buffer too short")
	errHybridBadEqLen      = errors.New("fec: equation length mismatch")
	errHybridBadSrcLen     = errors.New("fec: source packet exceeds symbol size")
	errHybridCorruptLen    = errors.New("fec: decoded packet length exceeds symbol size")
)

type sm64 uint64

func (s *sm64) next() uint64 {
	*s += sm64Inc
	z := uint64(*s)
	z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
	z = (z ^ z>>27) * 0x94d049bb133111eb
	return z ^ z>>31
}

// Equation is a single received Hybrid12 repair symbol tagged with its row index.
type Equation struct {
	Row  uint32
	Data []byte
}

// SolveResult holds the outcome of (*Workspace).Solve12.
//
// When Deficit == 0, Exact is true and Packets holds the reconstructed source
// payloads (length prefix stripped) in 1:1 correspondence with ascending Missing.
// When Deficit > 0, Packets is nil; Exact is true if Deficit is the exact rank
// deficit of the residual core, or false if Deficit is a lower bound from the
// binary stage. Callers must call Release once on every non-nil SolveResult.
// Do not copy a SolveResult by value; pass pointers only so Release is never
// invoked on a shallow copy.
type SolveResult struct {
	Missing []int
	Packets [][]byte
	Deficit int
	Exact   bool

	buf *solveResultBuf
}

// Release returns pooled buffers owned by r. It is safe to call on nil or more
// than once.
func (r *SolveResult) Release() {
	if r == nil || r.buf == nil {
		return
	}
	b := r.buf
	r.buf = nil
	r.Packets = nil
	r.Missing = nil
	putSolveBuf(b)
}

// Hybrid12 is a pre-coded sparse-XOR + GF(256) repair generator.
//
// Twelve dense GF(256) pre-code rows Z = P*X are computed once at construction
// using the SIMD addMul4Batch kernel. Each repair row r is then a sparse XOR of
// ~1/8 of the source packets X and ~1/2 of Z, generated on demand without
// knowing the final repair count in advance.
// Do not copy a Hybrid12 by value after creation; pass pointers only so Release
// is never invoked on a shallow copy.
type Hybrid12 struct {
	n      int32
	e      int32
	stride int32
	idxOff int32
	salt   uint64

	// slab layout:
	//   [0, n*stride)                        : length-prefixed zero-padded sources X
	//   [n*stride, (n+hybridH)*stride)       : 12 GF(256) pre-code rows Z = P*X
	//   [(n+hybridH)*stride, idxOff)         : scratch row (also holds tile coeffs in NewHybrid12)
	//   [idxOff, idxOff+4*(n+hybridH))       : reusable int32 index buffer for RepairInto
	slab    []byte
	slabRef *pooledSlab
}

// NewHybrid12 snapshots src, pre-computes the 12 GF(256) pre-code rows for salt,
// and returns an encoder ready for on-demand RepairInto calls. It retains no
// references to src.
func NewHybrid12(src [][]byte, salt uint64) (*Hybrid12, error) {
	n := len(src)
	if n == 0 || n > MaxGenK {
		return nil, errHybridInvalidCount
	}
	maxLen := 0
	for _, s := range src {
		if len(s) > maxLen {
			maxLen = len(s)
		}
	}
	e := maxLen + symLenHdr
	if e > MaxSymE {
		return nil, errHybridInvalidSymLen
	}

	stride := rowStride(e)
	zBase := n * stride
	scratchOff := (n + hybridH) * stride
	scratchBytes := rowStride(max(stride, hybridH*hybridTile))
	idxOff := scratchOff + scratchBytes
	totalBytes := idxOff + 4*(n+hybridH)

	slabRef := getSlab(totalBytes)
	slab := slabRef.buf
	clear(slab[zBase : zBase+hybridH*stride])

	z0 := slab[zBase : zBase+stride]
	z1 := slab[zBase+stride : zBase+2*stride]
	z2 := slab[zBase+2*stride : zBase+3*stride]
	z3 := slab[zBase+3*stride : zBase+4*stride]
	z4 := slab[zBase+4*stride : zBase+5*stride]
	z5 := slab[zBase+5*stride : zBase+6*stride]
	z6 := slab[zBase+6*stride : zBase+7*stride]
	z7 := slab[zBase+7*stride : zBase+8*stride]
	z8 := slab[zBase+8*stride : zBase+9*stride]
	z9 := slab[zBase+9*stride : zBase+10*stride]
	z10 := slab[zBase+10*stride : zBase+11*stride]
	z11 := slab[zBase+11*stride : zBase+12*stride]
	coeffBuf := slab[scratchOff : scratchOff+hybridH*hybridTile]

	// Fuse copying each L1-sized strip of sources into slab with accumulating all
	// 12 pre-code rows Z = P*X while those source rows remain hot in L1D cache.
	st := sm64(salt ^ hybridPConst)
	for base := 0; base < n; base += hybridTile {
		cnt := min(hybridTile, n-base)
		c0 := coeffBuf[0 : 4*cnt]
		c1 := coeffBuf[4*cnt : 8*cnt]
		c2 := coeffBuf[8*cnt : 12*cnt]
		for j := 0; j < cnt; j++ {
			s := src[base+j]
			row := slab[(base+j)*stride : (base+j+1)*stride]
			binary.BigEndian.PutUint16(row, uint16(len(s)))
			copy(row[symLenHdr:], s)
			clear(row[symLenHdr+len(s):])

			w0 := st.next()
			w1 := st.next()
			off := 4 * j
			binary.LittleEndian.PutUint32(c0[off:], uint32(w0))
			binary.LittleEndian.PutUint32(c1[off:], uint32(w0>>32))
			binary.LittleEndian.PutUint32(c2[off:], uint32(w1))
		}
		strip := slab[base*stride:]
		addMul4Batch(z0, z1, z2, z3, strip, stride, cnt, stride, c0)
		addMul4Batch(z4, z5, z6, z7, strip, stride, cnt, stride, c1)
		addMul4Batch(z8, z9, z10, z11, strip, stride, cnt, stride, c2)
	}

	return &Hybrid12{
		n:       int32(n),
		e:       int32(e),
		stride:  int32(stride),
		idxOff:  int32(idxOff),
		salt:    salt,
		slab:    slab,
		slabRef: slabRef,
	}, nil
}

// E returns the wire size of each coded repair symbol (longest source + 2 bytes).
func (h *Hybrid12) E() int { return int(h.e) }

// RepairInto writes the E-byte coded repair symbol for row into dst[:E()].
// dst does not need to be pre-zeroed; bytes beyond E() are never written.
// Safe for single-writer use per Hybrid12 instance.
func (h *Hybrid12) RepairInto(dst []byte, row uint32) error {
	if h == nil || h.slab == nil {
		return errHybridReleased
	}
	e := int(h.e)
	if len(dst) < e {
		return errHybridShortDst
	}
	out := dst[:e]

	n := int(h.n)
	stride := int(h.stride)
	slab := h.slab
	idxBuf := unsafe.Slice((*int32)(unsafe.Pointer(&slab[h.idxOff])), n+hybridH)
	cnt := 0

	st := sm64(h.salt ^ (uint64(row) << 16) ^ hybridRConst)
	words := (n + 63) / 64
	for w := 0; w < words; w++ {
		s0 := st.next()
		s1 := st.next()
		s2 := st.next()
		mask := s0 & s1 & s2
		if w == words-1 {
			if rem := n & 63; rem != 0 {
				mask &= (uint64(1) << uint(rem)) - 1
			}
		}
		base := w * 64
		for mask != 0 {
			bit := bits.TrailingZeros64(mask)
			mask &= mask - 1
			idxBuf[cnt] = int32(base + bit)
			cnt++
		}
	}

	jMask := st.next() & 0xfff
	for jMask != 0 {
		j := bits.TrailingZeros64(jMask)
		jMask &= jMask - 1
		idxBuf[cnt] = int32(n + j)
		cnt++
	}

	if cnt == 0 {
		clear(out)
		return nil
	}
	off0 := int(idxBuf[0]) * stride
	if cnt == 1 {
		copy(out, slab[off0:off0+e])
		return nil
	}
	// When e is not a 64B multiple (e.g. E=1240, stride=1280), accumulate into
	// the pre-allocated stride-aligned scratch row so xorMany runs pure
	// 256B AVX / 64B NEON tiles with zero tail and zero stack zeroing.
	if e != stride {
		sOff := (n + hybridH) * stride
		s := slab[sOff : sOff+stride]
		copy(s, slab[off0:off0+stride])
		xorMany(s, slab, stride, idxBuf[1:cnt])
		copy(out, s[:e])
		return nil
	}
	copy(out, slab[off0:off0+e])
	xorMany(out, slab, stride, idxBuf[1:cnt])
	return nil
}

// Release returns the encoder's internal buffers to the pool. It is safe to
// call on nil or more than once.
func (h *Hybrid12) Release() {
	if h == nil || h.slab == nil {
		return
	}
	ref := h.slabRef
	h.slab = nil
	h.slabRef = nil
	putSlab(ref)
}

// Workspace holds reusable scratch buffers for (*Workspace).Solve12.
// Its zero value is ready to use; a Workspace must be used by at most one
// goroutine at a time and must not be copied by value after first use. All
// scratch slices hold non-pointer primitives so GC never scans them.
type Workspace struct {
	missing      []int
	known        []int
	colOf        []int
	knownIdxOf   []int
	missMask     []uint64
	knownMask    []uint64
	pivRowOfCol  []int
	freeCols     []int
	basisEqIdx   []int
	basisMat     []uint64
	basisSrcMask []uint64
	curRow       []uint64
	srcMaskTmp   []uint64
	opStart      []int
	opEnd        []int
	elimOps      []int32
	idxBuf       []int32

	lowerCol  [][2]uint64
	pKnown    [3][]byte
	cUpper    [3][]byte
	knownSlab []byte
	rhsUpper  []byte
	rhsLower  []byte
	dummyRow  []byte
	augCoeffs [4 * hybridH]byte
}

func growLowerCols(s [][2]uint64, n int) [][2]uint64 {
	if cap(s) < n {
		return make([][2]uint64, n)
	}
	return s[:n]
}

func growInts(s []int, n int) []int {
	if cap(s) < n {
		return make([]int, n)
	}
	return s[:n]
}

func growUint64s(s []uint64, n int) []uint64 {
	if cap(s) < n {
		return make([]uint64, n)
	}
	return s[:n]
}

func growBytes(s []byte, n int) []byte {
	if cap(s) < n {
		return make([]byte, n)
	}
	return s[:n]
}

// Solve12 attempts to reconstruct all nil entries in have from the received
// Hybrid12 equations eq of wire length e bytes using salt.
//
// Phase 1 runs purely on equation coefficients; if the system is rank-deficient,
// Solve12 returns a SolveResult with Deficit > 0 without touching payload bytes.
// Input slices have and eq are borrowed only for the duration of the call; the
// returned SolveResult owns its output memory independently of Workspace.
func (w *Workspace) Solve12(salt uint64, have [][]byte, eq []Equation, e int) (*SolveResult, error) {
	n := len(have)
	if n == 0 || n > MaxGenK {
		return nil, errHybridInvalidCount
	}
	if e < symLenHdr || e > MaxSymE {
		return nil, errHybridInvalidSymLen
	}
	maxPayload := e - symLenHdr
	for _, s := range have {
		if s != nil && len(s) > maxPayload {
			return nil, errHybridBadSrcLen
		}
	}
	for i := range eq {
		if len(eq[i].Data) != e {
			return nil, errHybridBadEqLen
		}
	}

	srcWords := (n + 63) / 64
	w.missing = w.missing[:0]
	w.known = w.known[:0]
	w.colOf = growInts(w.colOf, n)
	w.knownIdxOf = growInts(w.knownIdxOf, n)
	w.missMask = growUint64s(w.missMask, srcWords)
	w.knownMask = growUint64s(w.knownMask, srcWords)
	clear(w.missMask)
	clear(w.knownMask)
	for i, s := range have {
		bit := uint64(1) << (uint(i) & 63)
		sw := i >> 6
		if s == nil {
			w.colOf[i] = len(w.missing)
			w.knownIdxOf[i] = -1
			w.missMask[sw] |= bit
			w.missing = append(w.missing, i)
		} else {
			w.colOf[i] = -1
			w.knownIdxOf[i] = len(w.known)
			w.knownMask[sw] |= bit
			w.known = append(w.known, i)
		}
	}

	m := len(w.missing)
	if m == 0 {
		return &SolveResult{Deficit: 0, Exact: true}, nil
	}
	if len(eq) < m {
		return &SolveResult{Deficit: m - len(eq), Exact: false}, nil
	}

	nKnown := len(w.known)
	totalCols := m + hybridH
	nWords := (totalCols + 63) / 64

	// ---- Phase 1a: Bitset GF(2) elimination on [B_missing | J] ----
	w.pivRowOfCol = growInts(w.pivRowOfCol, totalCols)
	for i := range w.pivRowOfCol {
		w.pivRowOfCol[i] = -1
	}
	w.basisEqIdx = growInts(w.basisEqIdx, totalCols)
	w.basisMat = growUint64s(w.basisMat, totalCols*nWords)
	w.basisSrcMask = growUint64s(w.basisSrcMask, totalCols*srcWords)
	w.srcMaskTmp = growUint64s(w.srcMaskTmp, srcWords)
	w.opStart = growInts(w.opStart, totalCols)
	w.opEnd = growInts(w.opEnd, totalCols)
	w.elimOps = w.elimOps[:0]

	colOf := w.colOf
	missMask := w.missMask
	knownMask := w.knownMask
	pivRowOfCol := w.pivRowOfCol
	basisMat := w.basisMat
	srcMaskTmp := w.srcMaskTmp
	jWord := m >> 6
	jShift := uint(m & 63)
	tailMask := ^uint64(0)
	if rem := n & 63; rem != 0 {
		tailMask = (uint64(1) << uint(rem)) - 1
	}

	t := 0
	switch nWords {
	case 1:
		for eqIdx := range eq {
			if t == totalCols {
				break
			}
			var c0 uint64
			st := sm64(salt ^ (uint64(eq[eqIdx].Row) << 16) ^ hybridRConst)
			for sw := 0; sw < srcWords; sw++ {
				s0 := st.next()
				s1 := st.next()
				s2 := st.next()
				raw := s0 & s1 & s2
				if sw == srcWords-1 {
					raw &= tailMask
				}
				srcMaskTmp[sw] = raw & knownMask[sw]
				mm := raw & missMask[sw]
				base := sw * 64
				for mm != 0 {
					bit := bits.TrailingZeros64(mm)
					mm &= mm - 1
					c0 |= uint64(1) << uint(colOf[base+bit])
				}
			}
			c0 |= (st.next() & 0xfff) << jShift

			opsStart := len(w.elimOps)
			accepted := false
			for c0 != 0 {
				col := bits.TrailingZeros64(c0)
				p := pivRowOfCol[col]
				if p < 0 {
					pivRowOfCol[col] = t
					w.basisEqIdx[t] = eqIdx
					basisMat[t] = c0
					copy(w.basisSrcMask[t*srcWords:(t+1)*srcWords], srcMaskTmp)
					w.opStart[t] = opsStart
					w.opEnd[t] = len(w.elimOps)
					t++
					accepted = true
					break
				}
				c0 ^= basisMat[p]
				w.elimOps = append(w.elimOps, int32(p))
			}
			if !accepted {
				w.elimOps = w.elimOps[:opsStart]
			}
		}

	case 2:
		for eqIdx := range eq {
			if t == totalCols {
				break
			}
			var c0, c1 uint64
			st := sm64(salt ^ (uint64(eq[eqIdx].Row) << 16) ^ hybridRConst)
			for sw := 0; sw < srcWords; sw++ {
				s0 := st.next()
				s1 := st.next()
				s2 := st.next()
				raw := s0 & s1 & s2
				if sw == srcWords-1 {
					raw &= tailMask
				}
				srcMaskTmp[sw] = raw & knownMask[sw]
				mm := raw & missMask[sw]
				base := sw * 64
				for mm != 0 {
					bit := bits.TrailingZeros64(mm)
					mm &= mm - 1
					mc := colOf[base+bit]
					if mc < 64 {
						c0 |= uint64(1) << uint(mc)
					} else {
						c1 |= uint64(1) << uint(mc-64)
					}
				}
			}
			jm := st.next() & 0xfff
			if jWord == 0 {
				c0 |= jm << jShift
				if jShift > 52 {
					c1 |= jm >> (64 - jShift)
				}
			} else {
				c1 |= jm << jShift
			}

			opsStart := len(w.elimOps)
			accepted := false
			for c0 != 0 {
				col := bits.TrailingZeros64(c0)
				p := pivRowOfCol[col]
				if p < 0 {
					pivRowOfCol[col] = t
					w.basisEqIdx[t] = eqIdx
					basisMat[2*t] = c0
					basisMat[2*t+1] = c1
					copy(w.basisSrcMask[t*srcWords:(t+1)*srcWords], srcMaskTmp)
					w.opStart[t] = opsStart
					w.opEnd[t] = len(w.elimOps)
					t++
					accepted = true
					break
				}
				c0 ^= basisMat[2*p]
				c1 ^= basisMat[2*p+1]
				w.elimOps = append(w.elimOps, int32(p))
			}
			if !accepted {
				for c1 != 0 {
					col := 64 + bits.TrailingZeros64(c1)
					p := pivRowOfCol[col]
					if p < 0 {
						pivRowOfCol[col] = t
						w.basisEqIdx[t] = eqIdx
						basisMat[2*t] = 0
						basisMat[2*t+1] = c1
						copy(w.basisSrcMask[t*srcWords:(t+1)*srcWords], srcMaskTmp)
						w.opStart[t] = opsStart
						w.opEnd[t] = len(w.elimOps)
						t++
						accepted = true
						break
					}
					c1 ^= basisMat[2*p+1]
					w.elimOps = append(w.elimOps, int32(p))
				}
			}
			if !accepted {
				w.elimOps = w.elimOps[:opsStart]
			}
		}

	default:
		w.curRow = growUint64s(w.curRow, nWords)
		cur := w.curRow
		for eqIdx := range eq {
			if t == totalCols {
				break
			}
			clear(cur)

			st := sm64(salt ^ (uint64(eq[eqIdx].Row) << 16) ^ hybridRConst)
			for sw := 0; sw < srcWords; sw++ {
				s0 := st.next()
				s1 := st.next()
				s2 := st.next()
				raw := s0 & s1 & s2
				if sw == srcWords-1 {
					raw &= tailMask
				}
				srcMaskTmp[sw] = raw & knownMask[sw]
				mm := raw & missMask[sw]
				base := sw * 64
				for mm != 0 {
					bit := bits.TrailingZeros64(mm)
					mm &= mm - 1
					mc := colOf[base+bit]
					cur[mc>>6] |= uint64(1) << (uint(mc) & 63)
				}
			}

			jm := st.next() & 0xfff
			cur[jWord] |= jm << jShift
			if jShift > 52 {
				cur[jWord+1] |= jm >> (64 - jShift)
			}

			opsStart := len(w.elimOps)
			accepted := false
			startW := 0
			for startW < nWords {
				word := cur[startW]
				if word == 0 {
					startW++
					continue
				}
				col := startW*64 + bits.TrailingZeros64(word)
				p := pivRowOfCol[col]
				if p < 0 {
					pivRowOfCol[col] = t
					w.basisEqIdx[t] = eqIdx
					copy(basisMat[t*nWords:(t+1)*nWords], cur)
					copy(w.basisSrcMask[t*srcWords:(t+1)*srcWords], srcMaskTmp)
					w.opStart[t] = opsStart
					w.opEnd[t] = len(w.elimOps)
					t++
					accepted = true
					break
				}
				piv := basisMat[p*nWords : (p+1)*nWords]
				for k := startW; k < nWords; k++ {
					cur[k] ^= piv[k]
				}
				w.elimOps = append(w.elimOps, int32(p))
			}
			if !accepted {
				w.elimOps = w.elimOps[:opsStart]
			}
		}
	}

	if t < m {
		return &SolveResult{Deficit: m - t, Exact: false}, nil
	}

	u := totalCols - t // 0 <= u <= 12

	// ---- Phase 1b: Substitute binary pivots into 12 GF(256) rows & check 12 x u core ----
	// Store the 12 lower rows column-major in lowerCol[col] = [lo(h=0..7), hi(h=8..11)]
	// so eliminating all 12 GF(256) rows at a set bit k takes two 64-bit XORs.
	var aug [hybridH][hybridH]byte
	w.freeCols = w.freeCols[:0]
	if u > 0 {
		w.lowerCol = growLowerCols(w.lowerCol, totalCols)
		lowerCol := w.lowerCol
		for h := 0; h < 8; h++ {
			lowerCol[m+h] = [2]uint64{uint64(1) << uint(8*h), 0}
		}
		for h := 0; h < 4; h++ {
			lowerCol[m+8+h] = [2]uint64{0, uint64(1) << uint(8*h)}
		}

		for g := 0; g < 3; g++ {
			w.pKnown[g] = growBytes(w.pKnown[g], 4*nKnown)
			w.cUpper[g] = growBytes(w.cUpper[g], 4*t)
		}

		st := sm64(salt ^ hybridPConst)
		pK0, pK1, pK2 := w.pKnown[0], w.pKnown[1], w.pKnown[2]
		ki := 0
		for i := 0; i < n; i++ {
			w0 := st.next()
			w1 := st.next()
			if mc := colOf[i]; mc >= 0 {
				lowerCol[mc] = [2]uint64{w0, uint64(uint32(w1))}
			} else {
				off := 4 * ki
				binary.LittleEndian.PutUint32(pK0[off:], uint32(w0))
				binary.LittleEndian.PutUint32(pK1[off:], uint32(w0>>32))
				binary.LittleEndian.PutUint32(pK2[off:], uint32(w1))
				ki++
			}
		}

		cU0, cU1, cU2 := w.cUpper[0], w.cUpper[1], w.cUpper[2]
		for col := 0; col < totalCols; col++ {
			b := pivRowOfCol[col]
			if b < 0 {
				w.freeCols = append(w.freeCols, col)
				continue
			}

			v := lowerCol[col]
			lo, hi := v[0], v[1]
			boff := 4 * b
			binary.LittleEndian.PutUint32(cU0[boff:], uint32(lo))
			binary.LittleEndian.PutUint32(cU1[boff:], uint32(lo>>32))
			binary.LittleEndian.PutUint32(cU2[boff:], uint32(hi))
			if lo|hi == 0 {
				continue
			}

			brow := basisMat[b*nWords : (b+1)*nWords]
			startW := col >> 6
			firstMask := ^uint64(0) << (uint(col&63) + 1)
			for sw := startW; sw < nWords; sw++ {
				word := brow[sw]
				if sw == startW {
					word &= firstMask
				}
				base := sw * 64
				for word != 0 {
					bit := bits.TrailingZeros64(word)
					word &= word - 1
					k := base + bit
					lowerCol[k][0] ^= lo
					lowerCol[k][1] ^= hi
				}
			}
		}

		// Extract 12 x u core and Gauss-Jordan reduce [core | I_12].
		var core [hybridH][hybridH]byte
		for h := 0; h < hybridH; h++ {
			aug[h][h] = 1
		}
		for j, fc := range w.freeCols {
			v := lowerCol[fc]
			lo, hi := v[0], v[1]
			core[0][j] = byte(lo)
			core[1][j] = byte(lo >> 8)
			core[2][j] = byte(lo >> 16)
			core[3][j] = byte(lo >> 24)
			core[4][j] = byte(lo >> 32)
			core[5][j] = byte(lo >> 40)
			core[6][j] = byte(lo >> 48)
			core[7][j] = byte(lo >> 56)
			core[8][j] = byte(hi)
			core[9][j] = byte(hi >> 8)
			core[10][j] = byte(hi >> 16)
			core[11][j] = byte(hi >> 24)
		}

		rank := 0
		for j := 0; j < u; j++ {
			piv := -1
			for r := rank; r < hybridH; r++ {
				if core[r][j] != 0 {
					piv = r
					break
				}
			}
			if piv < 0 {
				continue
			}
			if piv != rank {
				core[rank], core[piv] = core[piv], core[rank]
				aug[rank], aug[piv] = aug[piv], aug[rank]
			}
			if inv := ginv(core[rank][j]); inv != 1 {
				tMul := &gfMul[inv]
				for c := j; c < u; c++ {
					core[rank][c] = tMul[core[rank][c]]
				}
				for c := 0; c < hybridH; c++ {
					aug[rank][c] = tMul[aug[rank][c]]
				}
			}
			for r := 0; r < hybridH; r++ {
				if r == rank {
					continue
				}
				f := core[r][j]
				if f == 0 {
					continue
				}
				tMul := &gfMul[f]
				for c := j; c < u; c++ {
					core[r][c] ^= tMul[core[rank][c]]
				}
				for c := 0; c < hybridH; c++ {
					aug[r][c] ^= tMul[aug[rank][c]]
				}
			}
			rank++
		}

		if rank < u {
			return &SolveResult{Deficit: u - rank, Exact: true}, nil
		}
	}

	// ---- Phase 2: Solvable! Execute payload elimination & back-substitution ----
	stride := rowStride(e)

	var rhsLower []byte
	var rl0, rl1, rl2, rl3, rl4, rl5, rl6, rl7, rl8, rl9, rl10, rl11 []byte
	if u > 0 {
		w.rhsLower = growBytes(w.rhsLower, hybridH*stride)
		rhsLower = w.rhsLower
		clear(rhsLower)
		rl0 = rhsLower[0*stride : 1*stride]
		rl1 = rhsLower[1*stride : 2*stride]
		rl2 = rhsLower[2*stride : 3*stride]
		rl3 = rhsLower[3*stride : 4*stride]
		rl4 = rhsLower[4*stride : 5*stride]
		rl5 = rhsLower[5*stride : 6*stride]
		rl6 = rhsLower[6*stride : 7*stride]
		rl7 = rhsLower[7*stride : 8*stride]
		rl8 = rhsLower[8*stride : 9*stride]
		rl9 = rhsLower[9*stride : 10*stride]
		rl10 = rhsLower[10*stride : 11*stride]
		rl11 = rhsLower[11*stride : 12*stride]
	}

	// Pack known sources into contiguous stride-padded rows in L1-sized strips,
	// fusing P_known * X_known accumulation while each strip is hot in L1D cache.
	if nKnown > 0 {
		w.knownSlab = growBytes(w.knownSlab, nKnown*stride)
		knownSlab := w.knownSlab
		if u > 0 {
			for base := 0; base < nKnown; base += hybridTile {
				cnt := min(hybridTile, nKnown-base)
				for j := 0; j < cnt; j++ {
					s := have[w.known[base+j]]
					row := knownSlab[(base+j)*stride : (base+j+1)*stride]
					binary.BigEndian.PutUint16(row, uint16(len(s)))
					copy(row[symLenHdr:], s)
					clear(row[symLenHdr+len(s):])
				}
				strip := knownSlab[base*stride:]
				co := 4 * base
				addMul4Batch(rl0, rl1, rl2, rl3, strip, stride, cnt, stride, w.pKnown[0][co:])
				addMul4Batch(rl4, rl5, rl6, rl7, strip, stride, cnt, stride, w.pKnown[1][co:])
				addMul4Batch(rl8, rl9, rl10, rl11, strip, stride, cnt, stride, w.pKnown[2][co:])
			}
		} else {
			for ki, srcIdx := range w.known {
				s := have[srcIdx]
				row := knownSlab[ki*stride : (ki+1)*stride]
				binary.BigEndian.PutUint16(row, uint16(len(s)))
				copy(row[symLenHdr:], s)
				clear(row[symLenHdr+len(s):])
			}
		}
	}

	// Build RHS_upper (Y_r ^ B_known*X_known + forward elim), then accumulate
	// C * RHS_upper in three addMul4Batch passes (rhsUpper fits in L2).
	w.rhsUpper = growBytes(w.rhsUpper, t*stride)
	rhsUpper := w.rhsUpper
	knownSlab := w.knownSlab
	knownIdxOf := w.knownIdxOf
	for b := 0; b < t; b++ {
		dst := rhsUpper[b*stride : (b+1)*stride]
		copy(dst[:e], eq[w.basisEqIdx[b]].Data)
		clear(dst[e:])
		if nKnown > 0 {
			w.idxBuf = w.idxBuf[:0]
			sm := w.basisSrcMask[b*srcWords : (b+1)*srcWords]
			for sw := 0; sw < srcWords; sw++ {
				mask := sm[sw]
				wBase := sw * 64
				for mask != 0 {
					bit := bits.TrailingZeros64(mask)
					mask &= mask - 1
					w.idxBuf = append(w.idxBuf, int32(knownIdxOf[wBase+bit]))
				}
			}
			if len(w.idxBuf) > 0 {
				xorMany(dst, knownSlab, stride, w.idxBuf)
			}
		}
		if start, end := w.opStart[b], w.opEnd[b]; start < end {
			xorMany(dst, rhsUpper, stride, w.elimOps[start:end])
		}
	}
	if u > 0 {
		addMul4Batch(rl0, rl1, rl2, rl3, rhsUpper, stride, t, stride, w.cUpper[0])
		addMul4Batch(rl4, rl5, rl6, rl7, rhsUpper, stride, t, stride, w.cUpper[1])
		addMul4Batch(rl8, rl9, rl10, rl11, rhsUpper, stride, t, stride, w.cUpper[2])
	}

	// Pooled output slab owned independently by SolveResult (holds V[0..totalCols-1]).
	sbuf := getSolveBuf(m)
	sbuf.slab = getSlab(totalCols * stride)
	valSlab := sbuf.slab.buf

	if u > 0 {
		// Solve free variables: V[freeCols[j]] = sum_{h=0..11} aug[j][h] * rhsLower[h].
		// Clear free-column rows explicitly since valSlab comes from the pool.
		w.dummyRow = growBytes(w.dummyRow, stride)
		dummy := w.dummyRow
		augCoeffs := w.augCoeffs[:]
		for j := 0; j < u; j += 4 {
			var dsts [4][]byte
			for lane := 0; lane < 4; lane++ {
				if j+lane < u {
					off := w.freeCols[j+lane] * stride
					row := valSlab[off : off+stride]
					clear(row)
					dsts[lane] = row
				} else {
					dsts[lane] = dummy
				}
			}
			for h := 0; h < hybridH; h++ {
				off := 4 * h
				for lane := 0; lane < 4; lane++ {
					if j+lane < u {
						augCoeffs[off+lane] = aug[j+lane][h]
					} else {
						augCoeffs[off+lane] = 0
					}
				}
			}
			addMul4Batch(dsts[0], dsts[1], dsts[2], dsts[3], rhsLower, stride, hybridH, stride, augCoeffs)
		}
	}

	// Back-substitute binary pivot variables in reverse column order across full stride.
	for col := totalCols - 1; col >= 0; col-- {
		b := pivRowOfCol[col]
		if b < 0 {
			continue
		}
		dst := valSlab[col*stride : (col+1)*stride]
		copy(dst, rhsUpper[b*stride:(b+1)*stride])

		w.idxBuf = w.idxBuf[:0]
		brow := w.basisMat[b*nWords : (b+1)*nWords]
		startW := col >> 6
		firstMask := ^uint64(0) << (uint(col&63) + 1)
		for sw := startW; sw < nWords; sw++ {
			word := brow[sw]
			if sw == startW {
				word &= firstMask
			}
			base := sw * 64
			for word != 0 {
				bit := bits.TrailingZeros64(word)
				word &= word - 1
				w.idxBuf = append(w.idxBuf, int32(base+bit))
			}
		}
		if len(w.idxBuf) > 0 {
			xorMany(dst, valSlab, stride, w.idxBuf)
		}
	}

	// Validate lengths and strip 2-byte length prefixes for missing sources [0..m).
	copy(sbuf.missing, w.missing)
	for i := 0; i < m; i++ {
		row := valSlab[i*stride : i*stride+e]
		pktLen := int(binary.BigEndian.Uint16(row))
		if pktLen > maxPayload {
			putSolveBuf(sbuf)
			return nil, errHybridCorruptLen
		}
		sbuf.packets[i] = row[symLenHdr : symLenHdr+pktLen : symLenHdr+pktLen]
	}

	return &SolveResult{
		Missing: sbuf.missing,
		Packets: sbuf.packets,
		Deficit: 0,
		Exact:   true,
		buf:     sbuf,
	}, nil
}
