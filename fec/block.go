// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package fec

import "encoding/binary"

// Block is a fixed set of sources laid out for coding, of which repairs are
// made one at a time, as many as are ever wanted: where an Encoder decides at
// sealing how many repairs a generation gets, the holder of a Block makes
// another whenever its receiver turns out to need one.
//
// A repair of it is what encodeRepair makes of the same sources as generation
// 0: Rebuild, or a Decoder given the sources that arrived at their indices in
// generation 0 and the repairs with RepairMeta{K: K(), E: E(), Mixed: true},
// rebuilds the rest.
type Block struct {
	k, e, stride int
	syms         []byte // k symbols of stride bytes: each source, its length before it, zero-padded to stride

	hasBatch    bool
	batchBase   int
	batchSeed   [4]uint32
	batchCoded  [4][]byte
	batchCoeffs []byte // reusable 4*k coefficient buffer for fillBatch
}

// Repair is a repair of a Block as it arrived: the seed of its coefficients
// and the symbol.
type Repair struct {
	Seed  uint32
	Coded []byte
}

// Rebuild returns the sources of a Block missing from have (nil where
// missing), by index, from repairs of it of e bytes, or nil while those do
// not determine them. It keeps no reference to have or the repairs.
func Rebuild(have [][]byte, repairs []Repair, e int) map[int][]byte {
	rows := make([]repairRow, len(repairs))
	for i, r := range repairs {
		rows[i] = repairRow{seed: r.Seed, coded: r.Coded, mixed: true}
	}
	return rebuild(have, rows, e)
}

// NewBlock lays the sources out. It keeps no reference to them.
func NewBlock(src [][]byte) *Block {
	e := symbolSize(src)
	stride := rowStride(e)
	b := &Block{k: len(src), e: e, stride: stride}
	b.syms = make([]byte, b.k*stride)
	for i, s := range src {
		sym := b.syms[i*stride : i*stride+e]
		binary.BigEndian.PutUint16(sym, uint16(len(s)))
		copy(sym[symLenHdr:], s)
	}
	return b
}

// K is the number of sources.
func (b *Block) K() int { return b.k }

// E is the size of a repair symbol: the longest source and its length.
func (b *Block) E() int { return b.e }

// Repair makes repair r of the block: the seed of its coefficients, which
// goes with it, and the symbol. Repairs of different r are different
// equations (but for a clash of seeds, one in four thousand million).
func (b *Block) Repair(r int) (seed uint32, coded []byte) {
	if b.hasBatch && r >= b.batchBase && r < b.batchBase+4 {
		slot := r - b.batchBase
		if c := b.batchCoded[slot]; c != nil {
			b.batchCoded[slot] = nil
			return b.batchSeed[slot], c
		}
		return b.repairOne(r)
	}
	if !b.hasBatch || r >= b.batchBase+4 {
		b.fillBatch(r)
		c := b.batchCoded[0]
		b.batchCoded[0] = nil
		return b.batchSeed[0], c
	}
	return b.repairOne(r)
}

func (b *Block) fillBatch(base int) {
	stride := b.stride
	slab := make([]byte, 4*stride)
	d0 := slab[0:stride]
	d1 := slab[stride : 2*stride]
	d2 := slab[2*stride : 3*stride]
	d3 := slab[3*stride : 4*stride]

	s0 := repairSeed(0, base)
	s1 := repairSeed(0, base+1)
	s2 := repairSeed(0, base+2)
	s3 := repairSeed(0, base+3)

	if b.k > 0 && stride > 0 {
		need := 4 * b.k
		if len(b.batchCoeffs) < need {
			b.batchCoeffs = make([]byte, need)
		}
		coeffs := b.batchCoeffs[:need]
		fillMixedCoeffs4(s0, s1, s2, s3, b.k, coeffs)
		addMul4Batch(d0, d1, d2, d3, b.syms, stride, b.k, stride, coeffs)
	}

	e := b.e
	b.batchBase = base
	b.hasBatch = true
	b.batchSeed = [4]uint32{s0, s1, s2, s3}
	b.batchCoded = [4][]byte{
		slab[0:e:e],
		slab[stride : stride+e : stride+e],
		slab[2*stride : 2*stride+e : 2*stride+e],
		slab[3*stride : 3*stride+e : 3*stride+e],
	}
}

func (b *Block) repairOne(r int) (seed uint32, coded []byte) {
	seed = repairSeed(0, r)
	g := newMixedCoeffStream(seed)
	stride := b.stride
	buf := make([]byte, stride)
	syms := b.syms
	for i, off := 0, 0; i < b.k; i, off = i+1, off+stride {
		addMul(buf, syms[off:off+stride], g.next())
	}
	return seed, buf[:b.e:b.e]
}
