// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package fec

import (
	"encoding/binary"
	"errors"
	"math/bits"
	"slices"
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
	scratchBytes := rowStride(hybridH * hybridTile)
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

	xorCopyMany(out, slab, stride, idxBuf[:cnt])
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
	pivOrder     []int
	freeCols     []int
	basisEqIdx   []int
	basisMat     []uint64
	basisSrcMask []uint64
	eqSrcMask    []uint64
	curRow       []uint64
	srcMaskTmp   []uint64
	opStart      []int
	opEnd        []int
	elimOps      []int32
	idxBuf       []int32

	lowerCol   [][2]uint64
	spRowMat   [128][2]uint64
	spRowOps   [128][2]uint64
	spColRows  [128][2]uint64
	spRowWt    [128]uint16
	sp3RowMat  [][3]uint64
	sp3RowOps  [][3]uint64
	sp3ColRows [][3]uint64
	sp3RowWt   []uint16
	coreAug    [hybridH][32]byte
	pKnown    []byte // row-major [hybridH][n]byte for solve12Small (zero-copy sumBy)
	pKnown4   [3][]byte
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

func growInt32s(s []int32, n int) []int32 {
	if cap(s) < n {
		return make([]int32, n)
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

	// Fast light-loss path (m < hybridH, i.e. 1..11 lost packets):
	// Expanding each equation directly to M_r = B_r + J_r * P evaluates only m
	// rows of M_known * X_known via zero-copy in-place sumBy instead of copying
	// all nKnown packets into knownSlab + evaluating all 12 dense pre-code rows
	// + sparse B_known XORs. For m=1 this is 12x less GF(256) work; for m=4 it
	// is a single 4-destination sumBy pass.
	if m < hybridH {
		return w.solve12Small(salt, have, eq, e, m, nKnown)
	}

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
	w.pivOrder = w.pivOrder[:0]
	if nWords <= 2 && len(eq) <= 128 {
		// Fast sparse-first GF(2) elimination using row-major + column-major bitsets
		// and O(1) weight-bucket bitmasks for minimum-weight pivot selection.
		// Workspace scratch arrays are cleared only over [:nEq] and [:totalCols].
		nEq := len(eq)
		rowMat := &w.spRowMat
		rowWt := &w.spRowWt
		rowOps := &w.spRowOps
		colRows := &w.spColRows
		clear(rowOps[:nEq])
		clear(colRows[:totalCols])
		var act0, act1 uint64
		var wtB [64][2]uint64
		var wtMask uint64

		w.eqSrcMask = growUint64s(w.eqSrcMask, nEq*srcWords)
		eqSrcMask := w.eqSrcMask

		for eqIdx := 0; eqIdx < nEq; eqIdx++ {
			var c0, c1 uint64
			st := sm64(salt ^ (uint64(eq[eqIdx].Row) << 16) ^ hybridRConst)
			smOff := eqIdx * srcWords
			for sw := 0; sw < srcWords; sw++ {
				raw := st.next() & st.next() & st.next()
				if sw == srcWords-1 {
					raw &= tailMask
				}
				eqSrcMask[smOff+sw] = raw & knownMask[sw]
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
			wt := bits.OnesCount64(c0) + bits.OnesCount64(c1)
			if wt == 0 {
				continue
			}
			rowMat[eqIdx] = [2]uint64{c0, c1}
			rowWt[eqIdx] = uint16(wt)
			wb := wt
			if wb > 63 {
				wb = 63
			}
			wtMask |= uint64(1) << uint(wb)
			if eqIdx < 64 {
				bit := uint64(1) << uint(eqIdx)
				act0 |= bit
				wtB[wb][0] |= bit
				for x := c0; x != 0; x &= x - 1 {
					colRows[bits.TrailingZeros64(x)][0] |= bit
				}
				for x := c1; x != 0; x &= x - 1 {
					colRows[64+bits.TrailingZeros64(x)][0] |= bit
				}
			} else {
				bit := uint64(1) << uint(eqIdx-64)
				act1 |= bit
				wtB[wb][1] |= bit
				for x := c0; x != 0; x &= x - 1 {
					colRows[bits.TrailingZeros64(x)][1] |= bit
				}
				for x := c1; x != 0; x &= x - 1 {
					colRows[64+bits.TrailingZeros64(x)][1] |= bit
				}
			}
		}

		for wtMask != 0 && t < totalCols {
			wb := bits.TrailingZeros64(wtMask)
			var piv int
			var bestW uint16
			if wb < 63 {
				bestW = uint16(wb)
				if wtB[wb][0] != 0 {
					piv = bits.TrailingZeros64(wtB[wb][0])
				} else {
					piv = 64 + bits.TrailingZeros64(wtB[wb][1])
				}
			} else {
				piv = -1
				bestW = 0xffff
				for a := wtB[63][0]; a != 0; a &= a - 1 {
					ri := bits.TrailingZeros64(a)
					if wt := rowWt[ri]; wt < bestW {
						bestW = wt
						piv = ri
					}
				}
				for a := wtB[63][1]; a != 0; a &= a - 1 {
					ri := 64 + bits.TrailingZeros64(a)
					if wt := rowWt[ri]; wt < bestW {
						bestW = wt
						piv = ri
					}
				}
			}
			if piv < 64 {
				pbit := uint64(1) << uint(piv)
				act0 &^= pbit
				wtB[wb][0] &^= pbit
			} else {
				pbit := uint64(1) << uint(piv-64)
				act1 &^= pbit
				wtB[wb][1] &^= pbit
			}
			if wtB[wb][0]|wtB[wb][1] == 0 {
				wtMask &^= uint64(1) << uint(wb)
			}

			p0, p1 := rowMat[piv][0], rowMat[piv][1]
			bestCol := -1
			if bestW == 1 {
				if p0 != 0 {
					bestCol = bits.TrailingZeros64(p0)
				} else {
					bestCol = 64 + bits.TrailingZeros64(p1)
				}
			} else if act1 == 0 {
				bestD := 1 << 30
				for x := p0; x != 0; x &= x - 1 {
					c := bits.TrailingZeros64(x)
					d := bits.OnesCount64(colRows[c][0] & act0)
					if d < bestD {
						bestD = d
						bestCol = c
						if d == 0 {
							break
						}
					}
				}
				if bestD > 0 {
					for x := p1; x != 0; x &= x - 1 {
						c := 64 + bits.TrailingZeros64(x)
						d := bits.OnesCount64(colRows[c][0] & act0)
						if d < bestD {
							bestD = d
							bestCol = c
							if d == 0 {
								break
							}
						}
					}
				}
			} else {
				bestD := 1 << 30
				for x := p0; x != 0; x &= x - 1 {
					c := bits.TrailingZeros64(x)
					d := bits.OnesCount64(colRows[c][0]&act0) + bits.OnesCount64(colRows[c][1]&act1)
					if d < bestD {
						bestD = d
						bestCol = c
						if d == 0 {
							break
						}
					}
				}
				if bestD > 0 {
					for x := p1; x != 0; x &= x - 1 {
						c := 64 + bits.TrailingZeros64(x)
						d := bits.OnesCount64(colRows[c][0]&act0) + bits.OnesCount64(colRows[c][1]&act1)
						if d < bestD {
							bestD = d
							bestCol = c
							if d == 0 {
								break
							}
						}
					}
				}
			}

			s := t
			pivRowOfCol[bestCol] = s
			w.pivOrder = append(w.pivOrder, bestCol)
			w.basisEqIdx[s] = piv
			if nWords == 1 {
				basisMat[s] = p0
			} else {
				basisMat[2*s] = p0
				basisMat[2*s+1] = p1
			}
			copy(w.basisSrcMask[s*srcWords:(s+1)*srcWords], eqSrcMask[piv*srcWords:(piv+1)*srcWords])
			opsStart := len(w.elimOps)
			for x := rowOps[piv][0]; x != 0; x &= x - 1 {
				w.elimOps = append(w.elimOps, int32(bits.TrailingZeros64(x)))
			}
			for x := rowOps[piv][1]; x != 0; x &= x - 1 {
				w.elimOps = append(w.elimOps, int32(64+bits.TrailingZeros64(x)))
			}
			w.opStart[s] = opsStart
			w.opEnd[s] = len(w.elimOps)
			t++

			hit0 := colRows[bestCol][0] & act0
			hit1 := colRows[bestCol][1] & act1
			if hit0|hit1 == 0 {
				continue
			}
			for x := p0; x != 0; x &= x - 1 {
				c := bits.TrailingZeros64(x)
				colRows[c][0] ^= hit0
				colRows[c][1] ^= hit1
			}
			for x := p1; x != 0; x &= x - 1 {
				c := 64 + bits.TrailingZeros64(x)
				colRows[c][0] ^= hit0
				colRows[c][1] ^= hit1
			}
			var sBit0, sBit1 uint64
			if s < 64 {
				sBit0 = uint64(1) << uint(s)
			} else {
				sBit1 = uint64(1) << uint(s-64)
			}
			for h := hit0; h != 0; h &= h - 1 {
				ri := bits.TrailingZeros64(h)
				rbit := uint64(1) << uint(ri)
				r0, r1 := rowMat[ri][0]^p0, rowMat[ri][1]^p1
				rowMat[ri][0], rowMat[ri][1] = r0, r1
				rowOps[ri][0] |= sBit0
				rowOps[ri][1] |= sBit1
				ow := int(rowWt[ri])
				nw := bits.OnesCount64(r0) + bits.OnesCount64(r1)
				rowWt[ri] = uint16(nw)
				ob := ow
				if ob > 63 {
					ob = 63
				}
				nb := nw
				if nb > 63 {
					nb = 63
				}
				if ob != nb {
					wtB[ob][0] &^= rbit
					if wtB[ob][0]|wtB[ob][1] == 0 {
						wtMask &^= uint64(1) << uint(ob)
					}
					if nw == 0 {
						act0 &^= rbit
					} else {
						wtB[nb][0] |= rbit
						wtMask |= uint64(1) << uint(nb)
					}
				}
			}
			for h := hit1; h != 0; h &= h - 1 {
				ri := 64 + bits.TrailingZeros64(h)
				rbit := uint64(1) << uint(ri-64)
				r0, r1 := rowMat[ri][0]^p0, rowMat[ri][1]^p1
				rowMat[ri][0], rowMat[ri][1] = r0, r1
				rowOps[ri][0] |= sBit0
				rowOps[ri][1] |= sBit1
				ow := int(rowWt[ri])
				nw := bits.OnesCount64(r0) + bits.OnesCount64(r1)
				rowWt[ri] = uint16(nw)
				ob := ow
				if ob > 63 {
					ob = 63
				}
				nb := nw
				if nb > 63 {
					nb = 63
				}
				if ob != nb {
					wtB[ob][1] &^= rbit
					if wtB[ob][0]|wtB[ob][1] == 0 {
						wtMask &^= uint64(1) << uint(ob)
					}
					if nw == 0 {
						act1 &^= rbit
					} else {
						wtB[nb][1] |= rbit
						wtMask |= uint64(1) << uint(nb)
					}
				}
			}
		}
	} else if nWords <= 3 && len(eq) <= 192 {
		t = w.solve12Sparse3(salt, eq, srcWords, totalCols, nWords, jWord, jShift, tailMask)
	} else {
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
		for col := 0; col < totalCols; col++ {
			if pivRowOfCol[col] >= 0 {
				w.pivOrder = append(w.pivOrder, col)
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
			w.pKnown4[g] = growBytes(w.pKnown4[g], 4*nKnown)
			w.cUpper[g] = growBytes(w.cUpper[g], 4*t)
		}

		st := sm64(salt ^ hybridPConst)
		pK0, pK1, pK2 := w.pKnown4[0], w.pKnown4[1], w.pKnown4[2]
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

		for col := 0; col < totalCols; col++ {
			if pivRowOfCol[col] < 0 {
				w.freeCols = append(w.freeCols, col)
			}
		}
		cU0, cU1, cU2 := w.cUpper[0], w.cUpper[1], w.cUpper[2]
		for _, col := range w.pivOrder {
			b := pivRowOfCol[col]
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
			colW := col >> 6
			colBit := uint64(1) << (uint(col) & 63)
			for sw := 0; sw < nWords; sw++ {
				word := brow[sw]
				if sw == colW {
					word &^= colBit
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

		// Extract 12 x u core and Gauss-Jordan reduce [core | I_12] packed in
		// w.coreAug ([12][32]byte: [0..u) = core, [16..28) = aug) so SIMD kernels
		// eliminate each row in one 32B vector op without touching the 64 KiB gfMul table.
		coreAug := &w.coreAug
		clear(coreAug[:])
		for h := 0; h < hybridH; h++ {
			coreAug[h][16+h] = 1
		}
		for j, fc := range w.freeCols {
			v := lowerCol[fc]
			lo, hi := v[0], v[1]
			coreAug[0][j] = byte(lo)
			coreAug[1][j] = byte(lo >> 8)
			coreAug[2][j] = byte(lo >> 16)
			coreAug[3][j] = byte(lo >> 24)
			coreAug[4][j] = byte(lo >> 32)
			coreAug[5][j] = byte(lo >> 40)
			coreAug[6][j] = byte(lo >> 48)
			coreAug[7][j] = byte(lo >> 56)
			coreAug[8][j] = byte(hi)
			coreAug[9][j] = byte(hi >> 8)
			coreAug[10][j] = byte(hi >> 16)
			coreAug[11][j] = byte(hi >> 24)
		}

		rank := 0
		for j := 0; j < u; j++ {
			piv := -1
			for r := rank; r < hybridH; r++ {
				if coreAug[r][j] != 0 {
					piv = r
					break
				}
			}
			if piv < 0 {
				continue
			}
			if piv != rank {
				coreAug[rank], coreAug[piv] = coreAug[piv], coreAug[rank]
			}
			if inv := ginv(coreAug[rank][j]); inv != 1 {
				scale(coreAug[rank][:], inv)
			}
			for r := 0; r < hybridH; r++ {
				if r == rank {
					continue
				}
				if f := coreAug[r][j]; f != 0 {
					addMul(coreAug[r][:], coreAug[rank][:], f)
				}
			}
			rank++
		}

		if rank < u {
			return &SolveResult{Deficit: u - rank, Exact: true}, nil
		}
		for h := 0; h < u; h++ {
			copy(aug[h][:], coreAug[h][16:16+hybridH])
		}
	}

	// ---- Phase 2: Solvable! Execute payload elimination & back-substitution ----
	stride := wide(e)

	var rhsLower []byte
	var rl [hybridH][]byte
	if u > 0 {
		w.rhsLower = growBytes(w.rhsLower, hybridH*stride+63)
		rlOff := align64Off(w.rhsLower)
		rhsLower = w.rhsLower[rlOff : rlOff+hybridH*stride]
		clear(rhsLower)
		for h := 0; h < hybridH; h++ {
			rl[h] = rhsLower[h*stride : h*stride+e : (h+1)*stride]
		}
	}

	// Pack known sources into a contiguous 64B-aligned knownSlab in L1-resident
	// strips so all 3 addMul4Batch passes run while each strip is L1d-hot and
	// sparse B_known XORs run flat-stride zero-tail xorMany.
	if nKnown > 0 {
		w.knownSlab = growBytes(w.knownSlab, nKnown*stride)
		knownSlab := w.knownSlab
		if u > 0 {
			rl0, rl1, rl2, rl3 := rl[0][:stride], rl[1][:stride], rl[2][:stride], rl[3][:stride]
			rl4, rl5, rl6, rl7 := rl[4][:stride], rl[5][:stride], rl[6][:stride], rl[7][:stride]
			rl8, rl9, rl10, rl11 := rl[8][:stride], rl[9][:stride], rl[10][:stride], rl[11][:stride]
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
				addMul4Batch(rl0, rl1, rl2, rl3, strip, stride, cnt, stride, w.pKnown4[0][co:])
				addMul4Batch(rl4, rl5, rl6, rl7, strip, stride, cnt, stride, w.pKnown4[1][co:])
				addMul4Batch(rl8, rl9, rl10, rl11, strip, stride, cnt, stride, w.pKnown4[2][co:])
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

	// Build RHS_upper (Y_r ^ B_known*X_known + forward elim) and fuse accumulating
	// C * RHS_upper in L1-resident strips of hybridTile rows while each strip is
	// hot in L1D cache.
	w.rhsUpper = growBytes(w.rhsUpper, t*stride)
	w.idxBuf = growInt32s(w.idxBuf, max(nKnown, totalCols))
	idxBuf := w.idxBuf
	rhsUpper := w.rhsUpper
	knownSlab := w.knownSlab
	knownIdxOf := w.knownIdxOf
	stripBase := 0
	for b := 0; b < t; b++ {
		dst := rhsUpper[b*stride : (b+1)*stride]
		eqData := eq[w.basisEqIdx[b]].Data
		if e < stride {
			clear(dst[e:])
		}
		if nKnown > 0 {
			cnt := 0
			sm := w.basisSrcMask[b*srcWords : (b+1)*srcWords]
			for sw := 0; sw < srcWords; sw++ {
				mask := sm[sw]
				wBase := sw * 64
				for mask != 0 {
					bit := bits.TrailingZeros64(mask)
					mask &= mask - 1
					idxBuf[cnt] = int32(knownIdxOf[wBase+bit])
					cnt++
				}
			}
			xorManyFrom(dst[:e], eqData, knownSlab, stride, idxBuf[:cnt])
		} else {
			copy(dst[:e], eqData)
		}
		if start, end := w.opStart[b], w.opEnd[b]; start < end {
			xorMany(dst, rhsUpper, stride, w.elimOps[start:end])
		}
		if u > 0 && (b+1-stripBase == hybridTile || b+1 == t) {
			cnt := b + 1 - stripBase
			strip := rhsUpper[stripBase*stride:]
			co := 4 * stripBase
			addMul4Batch(rl[0][:stride], rl[1][:stride], rl[2][:stride], rl[3][:stride], strip, stride, cnt, stride, w.cUpper[0][co:])
			addMul4Batch(rl[4][:stride], rl[5][:stride], rl[6][:stride], rl[7][:stride], strip, stride, cnt, stride, w.cUpper[1][co:])
			addMul4Batch(rl[8][:stride], rl[9][:stride], rl[10][:stride], rl[11][:stride], strip, stride, cnt, stride, w.cUpper[2][co:])
			stripBase = b + 1
		}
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

	// Back-substitute binary pivot variables in reverse elimination order across full stride.
	for si := len(w.pivOrder) - 1; si >= 0; si-- {
		col := w.pivOrder[si]
		b := pivRowOfCol[col]
		dst := valSlab[col*stride : (col+1)*stride]
		initRow := rhsUpper[b*stride : (b+1)*stride]

		cnt := 0
		brow := w.basisMat[b*nWords : (b+1)*nWords]
		colW := col >> 6
		colBit := uint64(1) << (uint(col) & 63)
		for sw := 0; sw < nWords; sw++ {
			word := brow[sw]
			if sw == colW {
				word &^= colBit
			}
			base := sw * 64
			for word != 0 {
				bit := bits.TrailingZeros64(word)
				word &= word - 1
				idxBuf[cnt] = int32(base + bit)
				cnt++
			}
		}
		xorManyFrom(dst, initRow, valSlab, stride, idxBuf[:cnt])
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

// solve12Sparse3 runs the same sparse-first GF(2) elimination as Solve12's
// <=128 fast path for larger loss bursts (128 < totalCols <= 192 or 128 < len(eq) <= 192),
// preventing the dense fallback cliff when m exceeds 116 on N=256 stripes.
func (w *Workspace) solve12Sparse3(salt uint64, eq []Equation, srcWords, totalCols, nWords, jWord int, jShift uint, tailMask uint64) int {
	nEq := len(eq)
	if cap(w.sp3RowMat) < nEq {
		w.sp3RowMat = make([][3]uint64, nEq)
		w.sp3RowOps = make([][3]uint64, nEq)
		w.sp3RowWt = make([]uint16, nEq)
	}
	if cap(w.sp3ColRows) < totalCols {
		w.sp3ColRows = make([][3]uint64, totalCols)
	}
	rowMat := w.sp3RowMat[:nEq]
	rowOps := w.sp3RowOps[:nEq]
	rowWt := w.sp3RowWt[:nEq]
	colRows := w.sp3ColRows[:totalCols]
	clear(rowOps)
	clear(colRows)

	var act [3]uint64
	var wtB [64][3]uint64
	var wtMask uint64

	w.eqSrcMask = growUint64s(w.eqSrcMask, nEq*srcWords)
	eqSrcMask := w.eqSrcMask
	colOf := w.colOf
	missMask := w.missMask
	knownMask := w.knownMask
	pivRowOfCol := w.pivRowOfCol
	basisMat := w.basisMat

	for eqIdx := 0; eqIdx < nEq; eqIdx++ {
		var c [3]uint64
		st := sm64(salt ^ (uint64(eq[eqIdx].Row) << 16) ^ hybridRConst)
		smOff := eqIdx * srcWords
		for sw := 0; sw < srcWords; sw++ {
			raw := st.next() & st.next() & st.next()
			if sw == srcWords-1 {
				raw &= tailMask
			}
			eqSrcMask[smOff+sw] = raw & knownMask[sw]
			mm := raw & missMask[sw]
			base := sw * 64
			for mm != 0 {
				bit := bits.TrailingZeros64(mm)
				mm &= mm - 1
				mc := colOf[base+bit]
				c[mc>>6] |= uint64(1) << (uint(mc) & 63)
			}
		}
		jm := st.next() & 0xfff
		c[jWord] |= jm << jShift
		if jShift > 52 {
			c[jWord+1] |= jm >> (64 - jShift)
		}
		wt := bits.OnesCount64(c[0]) + bits.OnesCount64(c[1]) + bits.OnesCount64(c[2])
		if wt == 0 {
			continue
		}
		rowMat[eqIdx] = c
		rowWt[eqIdx] = uint16(wt)
		wb := wt
		if wb > 63 {
			wb = 63
		}
		wtMask |= uint64(1) << uint(wb)
		rw := eqIdx >> 6
		rbit := uint64(1) << (uint(eqIdx) & 63)
		act[rw] |= rbit
		wtB[wb][rw] |= rbit
		for cw := 0; cw < 3; cw++ {
			base := cw * 64
			for x := c[cw]; x != 0; x &= x - 1 {
				colRows[base+bits.TrailingZeros64(x)][rw] |= rbit
			}
		}
	}

	t := 0
	for wtMask != 0 && t < totalCols {
		wb := bits.TrailingZeros64(wtMask)
		var piv int
		var bestW uint16
		if wb < 63 {
			bestW = uint16(wb)
			if wtB[wb][0] != 0 {
				piv = bits.TrailingZeros64(wtB[wb][0])
			} else if wtB[wb][1] != 0 {
				piv = 64 + bits.TrailingZeros64(wtB[wb][1])
			} else {
				piv = 128 + bits.TrailingZeros64(wtB[wb][2])
			}
		} else {
			piv = -1
			bestW = 0xffff
			for rw := 0; rw < 3; rw++ {
				base := rw * 64
				for a := wtB[63][rw]; a != 0; a &= a - 1 {
					ri := base + bits.TrailingZeros64(a)
					if wt := rowWt[ri]; wt < bestW {
						bestW = wt
						piv = ri
					}
				}
			}
		}
		prw := piv >> 6
		pbit := uint64(1) << (uint(piv) & 63)
		act[prw] &^= pbit
		wtB[wb][prw] &^= pbit
		if wtB[wb][0]|wtB[wb][1]|wtB[wb][2] == 0 {
			wtMask &^= uint64(1) << uint(wb)
		}

		p := rowMat[piv]
		bestCol := -1
		if bestW == 1 {
			if p[0] != 0 {
				bestCol = bits.TrailingZeros64(p[0])
			} else if p[1] != 0 {
				bestCol = 64 + bits.TrailingZeros64(p[1])
			} else {
				bestCol = 128 + bits.TrailingZeros64(p[2])
			}
		} else {
			bestD := 1 << 30
			for cw := 0; cw < 3 && bestD > 0; cw++ {
				base := cw * 64
				for x := p[cw]; x != 0; x &= x - 1 {
					c := base + bits.TrailingZeros64(x)
					d := bits.OnesCount64(colRows[c][0]&act[0]) +
						bits.OnesCount64(colRows[c][1]&act[1]) +
						bits.OnesCount64(colRows[c][2]&act[2])
					if d < bestD {
						bestD = d
						bestCol = c
						if d == 0 {
							break
						}
					}
				}
			}
		}

		s := t
		pivRowOfCol[bestCol] = s
		w.pivOrder = append(w.pivOrder, bestCol)
		w.basisEqIdx[s] = piv
		for cw := 0; cw < nWords; cw++ {
			basisMat[s*nWords+cw] = p[cw]
		}
		copy(w.basisSrcMask[s*srcWords:(s+1)*srcWords], eqSrcMask[piv*srcWords:(piv+1)*srcWords])
		opsStart := len(w.elimOps)
		for rw := 0; rw < 3; rw++ {
			base := rw * 64
			for x := rowOps[piv][rw]; x != 0; x &= x - 1 {
				w.elimOps = append(w.elimOps, int32(base+bits.TrailingZeros64(x)))
			}
		}
		w.opStart[s] = opsStart
		w.opEnd[s] = len(w.elimOps)
		t++

		hit0 := colRows[bestCol][0] & act[0]
		hit1 := colRows[bestCol][1] & act[1]
		hit2 := colRows[bestCol][2] & act[2]
		if hit0|hit1|hit2 == 0 {
			continue
		}
		for cw := 0; cw < 3; cw++ {
			base := cw * 64
			for x := p[cw]; x != 0; x &= x - 1 {
				c := base + bits.TrailingZeros64(x)
				colRows[c][0] ^= hit0
				colRows[c][1] ^= hit1
				colRows[c][2] ^= hit2
			}
		}
		sw := s >> 6
		sBit := uint64(1) << (uint(s) & 63)
		hits := [3]uint64{hit0, hit1, hit2}
		for rw := 0; rw < 3; rw++ {
			base := rw * 64
			for h := hits[rw]; h != 0; h &= h - 1 {
				ri := base + bits.TrailingZeros64(h)
				rbit := uint64(1) << (uint(ri) & 63)
				r0 := rowMat[ri][0] ^ p[0]
				r1 := rowMat[ri][1] ^ p[1]
				r2 := rowMat[ri][2] ^ p[2]
				rowMat[ri] = [3]uint64{r0, r1, r2}
				rowOps[ri][sw] |= sBit
				ow := int(rowWt[ri])
				nw := bits.OnesCount64(r0) + bits.OnesCount64(r1) + bits.OnesCount64(r2)
				rowWt[ri] = uint16(nw)
				ob := ow
				if ob > 63 {
					ob = 63
				}
				nb := nw
				if nb > 63 {
					nb = 63
				}
				if ob != nb {
					wtB[ob][rw] &^= rbit
					if wtB[ob][0]|wtB[ob][1]|wtB[ob][2] == 0 {
						wtMask &^= uint64(1) << uint(ob)
					}
					if nw == 0 {
						act[rw] &^= rbit
					} else {
						wtB[nb][rw] |= rbit
						wtMask |= uint64(1) << uint(nb)
					}
				}
			}
		}
	}
	return t
}

// lengthsInto collects up to 4 distinct non-zero payload lengths <= maxPayload
// into dst without heap allocation.
func lengthsInto(src [][]byte, maxPayload int, dst *[4]int) (n int, rest bool) {
	for _, p := range src {
		l := len(p)
		if l == 0 || l > maxPayload {
			rest = rest || l > 0
			continue
		}
		t := 0
		for t < n && dst[t] != l {
			t++
		}
		if t == n {
			if n == len(dst) {
				rest = true
				continue
			}
			dst[n] = l
			n++
		}
	}
	return n, rest
}

// solve12Small handles light-loss Hybrid12 solves (1 <= m < 12) directly on
// the m equations M_r = B_r + J_r * P over GF(256). Rather than computing all
// 12 dense pre-code rows P_known*X_known plus sparse B_known*X_known, it
// computes only m rows of M_known*X_known directly from have via zero-copy
// in-place sumBy and solves the tiny m x m missing-column system.
func (w *Workspace) solve12Small(salt uint64, have [][]byte, eq []Equation, e, m, nKnown int) (*SolveResult, error) {
	n := len(have)
	maxPayload := e - symLenHdr
	srcWords := (n + 63) / 64
	tailMask := ^uint64(0)
	if rem := n & 63; rem != 0 {
		tailMask = (uint64(1) << uint(rem)) - 1
	}

	// Materialize the 12xN pre-code matrix P once in column-major [2]uint64 form
	// (lo = rows 0..7, hi = rows 8..11) so evaluating J_r * P for any equation
	// is just a few 64-bit XORs per source column.
	w.lowerCol = growLowerCols(w.lowerCol, n)
	pCol := w.lowerCol
	stP := sm64(salt ^ hybridPConst)
	for i := 0; i < n; i++ {
		w0 := stP.next()
		w1 := stP.next()
		pCol[i] = [2]uint64{w0, uint64(uint32(w1))}
	}

	// Build missing-column matrix and pick m linearly independent equations
	// via scalar echelon reduction (m <= 11, so the matrix is at most 11x11).
	var basis [hybridH][hybridH]byte
	var lead [hybridH]int
	var missMat [hybridH][hybridH]byte
	var pickedIdx [hybridH]int
	var pickedJ [hybridH]uint16
	rank := 0

	for eqIdx := range eq {
		st := sm64(salt ^ (uint64(eq[eqIdx].Row) << 16) ^ hybridRConst)
		var eqMissBits uint64
		for sw := 0; sw < srcWords; sw++ {
			raw := st.next() & st.next() & st.next()
			if sw == srcWords-1 {
				raw &= tailMask
			}
			mm := raw & w.missMask[sw]
			base := sw * 64
			for mm != 0 {
				bit := bits.TrailingZeros64(mm)
				mm &= mm - 1
				eqMissBits |= uint64(1) << uint(w.colOf[base+bit])
			}
		}
		jm := uint16(st.next() & 0xfff)

		var maskLo, maskHi uint64
		for h := 0; h < 8; h++ {
			if (jm>>uint(h))&1 != 0 {
				maskLo |= uint64(0xff) << uint(8*h)
			}
		}
		for h := 0; h < 4; h++ {
			if (jm>>uint(8+h))&1 != 0 {
				maskHi |= uint64(0xff) << uint(8*h)
			}
		}

		var row [hybridH]byte
		for c := 0; c < m; c++ {
			col := pCol[w.missing[c]]
			x := (col[0] & maskLo) ^ (col[1] & maskHi)
			x ^= x >> 32
			x ^= x >> 16
			x ^= x >> 8
			row[c] = byte(x) ^ byte((eqMissBits>>uint(c))&1)
		}

		red := row
		for r := 0; r < rank; r++ {
			col := lead[r]
			if f := red[col]; f != 0 {
				tMul := &gfMul[f]
				for c := col; c < m; c++ {
					red[c] ^= tMul[basis[r][c]]
				}
			}
		}
		piv := 0
		for piv < m && red[piv] == 0 {
			piv++
		}
		if piv == m {
			continue
		}
		if inv := ginv(red[piv]); inv != 1 {
			tMul := &gfMul[inv]
			for c := piv; c < m; c++ {
				red[c] = tMul[red[c]]
			}
		}
		basis[rank] = red
		lead[rank] = piv
		missMat[rank] = row
		pickedIdx[rank] = eqIdx
		pickedJ[rank] = jm
		rank++
		if rank == m {
			break
		}
	}
	if rank < m {
		return &SolveResult{Deficit: m - rank, Exact: true}, nil
	}

	// Compute the m x m inverse over GF(256) in stack arrays (m <= 11).
	var invMat [hybridH][hybridH]byte
	if m == 1 {
		invMat[0][0] = ginv(missMat[0][0])
	} else {
		var a [hybridH][hybridH]byte
		for r := 0; r < m; r++ {
			a[r] = missMat[r]
			invMat[r][r] = 1
		}
		for col := 0; col < m; col++ {
			piv := col
			for piv < m && a[piv][col] == 0 {
				piv++
			}
			if piv == m {
				return &SolveResult{Deficit: 1, Exact: true}, nil
			}
			if piv != col {
				a[col], a[piv] = a[piv], a[col]
				invMat[col], invMat[piv] = invMat[piv], invMat[col]
			}
			if inv := ginv(a[col][col]); inv != 1 {
				tMul := &gfMul[inv]
				for c := col; c < m; c++ {
					a[col][c] = tMul[a[col][c]]
				}
				for c := 0; c < m; c++ {
					invMat[col][c] = tMul[invMat[col][c]]
				}
			}
			for r := 0; r < m; r++ {
				if r == col {
					continue
				}
				f := a[r][col]
				if f == 0 {
					continue
				}
				tMul := &gfMul[f]
				for c := col; c < m; c++ {
					a[r][c] ^= tMul[a[col][c]]
				}
				for c := 0; c < m; c++ {
					invMat[r][c] ^= tMul[invMat[col][c]]
				}
			}
		}
	}

	// Build the m full known-column coefficient rows M[r][0..n-1] (0 at missing).
	// Use a 64-bit byte-wise mask for J_r*P and fold 8 bytes -> 1 byte in 3
	// shift-XOR steps (zero inner bit loop, ~10x faster than iterating set bits).
	w.pKnown = growBytes(w.pKnown, m*n)
	mKnown := w.pKnown
	var mRows [hybridH][]byte
	for r := 0; r < m; r++ {
		row := mKnown[r*n : (r+1)*n]
		mRows[r] = row
		jm := pickedJ[r]
		if jm == 0 {
			clear(row)
		} else {
			var maskLo, maskHi uint64
			for h := 0; h < 8; h++ {
				if (jm>>uint(h))&1 != 0 {
					maskLo |= uint64(0xff) << uint(8*h)
				}
			}
			for h := 0; h < 4; h++ {
				if (jm>>uint(8+h))&1 != 0 {
					maskHi |= uint64(0xff) << uint(8*h)
				}
			}
			colOf := w.colOf
			for i := 0; i < n; i++ {
				if colOf[i] >= 0 {
					row[i] = 0
					continue
				}
				c := pCol[i]
				x := (c[0] & maskLo) ^ (c[1] & maskHi)
				x ^= x >> 32
				x ^= x >> 16
				x ^= x >> 8
				row[i] = byte(x)
			}
		}
		// XOR in B_r for known columns.
		st := sm64(salt ^ (uint64(eq[pickedIdx[r]].Row) << 16) ^ hybridRConst)
		for sw := 0; sw < srcWords; sw++ {
			raw := st.next() & st.next() & st.next()
			if sw == srcWords-1 {
				raw &= tailMask
			}
			km := raw & w.knownMask[sw]
			base := sw * 64
			for km != 0 {
				bit := bits.TrailingZeros64(km)
				km &= km - 1
				row[base+bit] ^= 1
			}
		}
	}

	stride := wide(e)
	sbuf := getSolveBuf(m)
	sbuf.slab = getSlab(m*stride + 63)
	outOff := align64Off(sbuf.slab.buf)
	outSlab := sbuf.slab.buf[outOff : outOff+m*stride]

	var dsts [hybridH][]byte
	if m == 1 {
		dsts[0] = outSlab[0:e:stride]
		copy(dsts[0], eq[pickedIdx[0]].Data)
		clear(dsts[0][e:stride])
	} else {
		w.rhsUpper = growBytes(w.rhsUpper, m*stride+63)
		rhsOff := align64Off(w.rhsUpper)
		rhsSlab := w.rhsUpper[rhsOff : rhsOff+m*stride]
		for r := 0; r < m; r++ {
			dsts[r] = rhsSlab[r*stride : r*stride+e : (r+1)*stride]
			copy(dsts[r], eq[pickedIdx[r]].Data)
			clear(dsts[r][e:stride])
		}
	}

	// Subtract M_known * X_known directly from have (zero-copy in-place sumBy!).
	if nKnown > 0 {
		if kr := best; kr != nil && kr.sum {
			var lenArr [4]int
			nLens, rest := lengthsInto(have, maxPayload, &lenArr)
			for li := 0; li < nLens; li++ {
				l := lenArr[li]
				sumBy(dsts[:m], have, mRows[:m], wide(l+symLenHdr), l)
			}
			if rest {
				var arrived [][]byte
				var cs [hybridH][]byte
				for i, p := range have {
					l := len(p)
					if l == 0 || (l <= maxPayload && slices.Contains(lenArr[:nLens], l)) {
						continue
					}
					arrived = append(arrived, p)
					for r := 0; r < m; r++ {
						cs[r] = append(cs[r], mRows[r][i])
					}
				}
				if len(arrived) > 0 {
					padRef := getSlab(len(arrived)*stride + 63)
					padOff := align64Off(padRef.buf)
					addSum(dsts[:m], layOut(padRef.buf[padOff:padOff+len(arrived)*stride], arrived, e), cs[:m])
					putSlab(padRef)
				}
			}
		} else {
			for i, s := range have {
				if s == nil {
					continue
				}
				l := len(s)
				hi, lo := byte(l>>8), byte(l)
				for r := 0; r < m; r++ {
					if c := mRows[r][i]; c != 0 {
						dsts[r][0] ^= gfMul[c][hi]
						dsts[r][1] ^= gfMul[c][lo]
						addMul(dsts[r][symLenHdr:symLenHdr+l], s, c)
					}
				}
			}
		}
	}

	if m == 1 {
		scale(dsts[0][:e], invMat[0][0])
	} else {
		clear(outSlab)
		var outRows [hybridH][]byte
		var invRows [hybridH][]byte
		for r := 0; r < m; r++ {
			outRows[r] = outSlab[r*stride : r*stride+e : (r+1)*stride]
			invRows[r] = invMat[r][:m]
		}
		addSum(outRows[:m], dsts[:m], invRows[:m])
	}

	copy(sbuf.missing, w.missing)
	for i := 0; i < m; i++ {
		row := outSlab[i*stride : i*stride+e]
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
