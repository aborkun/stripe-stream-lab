// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package fec

import "encoding/binary"

// Block is a fixed set of sources, of which repairs are made, as many as are
// ever wanted: where an Encoder decides at sealing how many repairs a
// generation gets, the holder of a Block makes another whenever its receiver
// turns out to need one.
//
// A repair of it is what encodeRepair makes of the same sources as generation
// 0: Rebuild, or a Decoder given the sources that arrived at their indices in
// generation 0 and the repairs with RepairMeta{K: K(), E: E(), Mixed: true},
// rebuilds the rest.
type Block struct {
	k, e int
	syms [][]byte // each source, its length before it, padded with zeros to e bytes
	// Or, with a SIMD sum kernel and at most four distinct source lengths,
	// the sources themselves kept in place without copying.
	src  [][]byte
	lens []int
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

// padded lays sources out as symbols of e bytes, in one allocation of its
// own (see layOut).
func padded(src [][]byte, e int) [][]byte {
	return layOut(wideBuf(len(src)*wide(e)), src, e)
}

// layOut lays sources out in all, which has room for them, as symbols of e
// bytes: each source with its length before it, and zeros after. Each begins
// wide(e) bytes after the one before and has room for whole runs of 64.
func layOut(all []byte, src [][]byte, e int) [][]byte {
	stride := wide(e)
	syms := make([][]byte, len(src))
	for i, s := range src {
		sym := all[i*stride : i*stride+e : (i+1)*stride]
		binary.BigEndian.PutUint16(sym, uint16(len(s)))
		n := copy(sym[symLenHdr:], s)
		clear(sym[symLenHdr+n : stride])
		syms[i] = sym
	}
	return syms
}

// NewBlock lays the sources out, or keeps them in place: callers must not
// mutate src or its elements while the Block is in use.
func NewBlock(src [][]byte) *Block {
	b := &Block{k: len(src), e: symbolSize(src)}
	if b.k == 0 {
		return b
	}
	if best != nil && best.sum {
		if lens, rest := lengths(src, b.e); !rest {
			b.src, b.lens = src, lens
			return b
		}
	}
	b.syms = padded(src, b.e)
	return b
}

// K is the number of sources.
func (b *Block) K() int { return b.k }

// E is the size of a repair symbol: the longest source and its length.
func (b *Block) E() int { return b.e }

// InPlace reports whether b references the caller's source slices directly
// without having copied them into an internal buffer.
func (b *Block) InPlace() bool { return b.syms == nil && b.src != nil }

// Repair makes repair r of the block: the seed of its coefficients, which
// goes with it, and the symbol. Repairs of different r are different
// equations (but for a clash of seeds, one in four thousand million).
func (b *Block) Repair(r int) (seed uint32, coded []byte) {
	rep := b.Repairs(r, 1)[0]
	return rep.Seed, rep.Coded
}

// Repairs makes repairs r0 to r0+n-1 of the block, as Repair makes each, at
// once: each source is read once for as many of them as the kernel adds it
// into together (Together).
func (b *Block) Repairs(r0, n int) []Repair {
	if n <= 0 {
		return nil
	}
	reps := make([]Repair, n)
	if b.e == 0 {
		for i := range reps {
			reps[i] = Repair{Seed: repairSeed(0, r0+i), Coded: []byte{}}
		}
		return reps
	}
	stride := wide(b.e)
	all := make([]byte, n*stride+63)
	base := align64Off(all)

	var dstsStack [4][]byte
	var csStack [4][]byte
	var dsts, cs [][]byte
	if n <= len(dstsStack) {
		dsts = dstsStack[:n]
		cs = csStack[:n]
	} else {
		dsts = make([][]byte, n)
		cs = make([][]byte, n)
	}

	cStride := (b.k + 7) &^ 7
	var cRef *pooledSlab
	var cAll []byte
	if b.k > 0 {
		cRef = getSlab(n * cStride)
		defer putSlab(cRef)
		cAll = cRef.buf
	}
	for i := range reps {
		seed := repairSeed(0, r0+i)
		off := base + i*stride
		dsts[i] = all[off : off+b.e : off+stride]
		if b.k > 0 {
			cs[i] = cAll[i*cStride : i*cStride+b.k]
			fillCoeffsMixed(seed, cs[i])
		}
		reps[i] = Repair{Seed: seed, Coded: all[off : off+b.e : off+b.e]}
	}
	if b.syms != nil {
		addSum(dsts, b.syms, cs)
	} else {
		for _, l := range b.lens {
			sumBy(dsts, b.src, cs, wide(l+symLenHdr), l)
		}
	}
	return reps
}

// Together is how many repairs of a Block are best made at once: four where
// the active kernel adds a source into four destinations at once, else one.
func Together() int {
	if best != nil && best.sum {
		return 4
	}
	return 1
}
