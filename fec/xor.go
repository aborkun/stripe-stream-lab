// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package fec

import (
	"encoding/binary"
	"sync"
)

// xorMany computes dst[i] ^= XOR_{k=0..len(indices)-1} srcBase[int(indices[k])*stride + i]
// for 0 <= i < len(dst). dst must not overlap any referenced source row.
func xorMany(dst, srcBase []byte, stride int, indices []int32) {
	n := len(dst)
	if n == 0 || len(indices) == 0 {
		return
	}
	done := xorManyArch(dst, srcBase, stride, indices)
	if done < n {
		xorManyTail(dst[done:n], srcBase, stride, done, indices)
	}
}

// xorManyFrom computes dst[i] = init[i] ^ XOR_{k=0..len(indices)-1} srcBase[int(indices[k])*stride + i]
// for 0 <= i < len(dst). len(init) must be >= len(dst), and dst must not overlap
// init or any referenced source row in srcBase.
func xorManyFrom(dst, init, srcBase []byte, stride int, indices []int32) {
	n := len(dst)
	if n == 0 {
		return
	}
	if len(indices) == 0 {
		copy(dst, init[:n])
		return
	}
	done := xorManyFromArch(dst, init[:n], srcBase, stride, indices)
	if done < n {
		copy(dst[done:n], init[done:n])
		xorManyTail(dst[done:n], srcBase, stride, done, indices)
	}
}

// xorCopyMany computes dst[i] = XOR_{k=0..len(indices)-1} srcBase[int(indices[k])*stride + i]
// for 0 <= i < len(dst) without pre-zeroing or pre-copying dst. dst must not
// overlap any referenced source row in srcBase.
func xorCopyMany(dst, srcBase []byte, stride int, indices []int32) {
	n := len(dst)
	if n == 0 {
		return
	}
	if len(indices) == 0 {
		clear(dst)
		return
	}
	off0 := int(indices[0]) * stride
	init := srcBase[off0 : off0+n]
	if len(indices) == 1 {
		copy(dst, init)
		return
	}
	xorManyFrom(dst, init, srcBase, stride, indices[1:])
}

func xorManyTail(tailDst, srcBase []byte, stride, offset int, indices []int32) {
	rem := len(tailDst)
	if rem >= 24 && rem < 32 {
		a0 := binary.LittleEndian.Uint64(tailDst[0:8])
		a1 := binary.LittleEndian.Uint64(tailDst[8:16])
		a2 := binary.LittleEndian.Uint64(tailDst[16:24])
		for _, idx := range indices {
			base := int(idx)*stride + offset
			src := srcBase[base : base+rem]
			a0 ^= binary.LittleEndian.Uint64(src[0:8])
			a1 ^= binary.LittleEndian.Uint64(src[8:16])
			a2 ^= binary.LittleEndian.Uint64(src[16:24])
			for i := 24; i < rem; i++ {
				tailDst[i] ^= src[i]
			}
		}
		binary.LittleEndian.PutUint64(tailDst[0:8], a0)
		binary.LittleEndian.PutUint64(tailDst[8:16], a1)
		binary.LittleEndian.PutUint64(tailDst[16:24], a2)
		return
	}
	for _, idx := range indices {
		base := int(idx)*stride + offset
		src := srcBase[base : base+rem]
		i := 0
		for ; i+8 <= rem; i += 8 {
			a := binary.LittleEndian.Uint64(tailDst[i:])
			b := binary.LittleEndian.Uint64(src[i:])
			binary.LittleEndian.PutUint64(tailDst[i:], a^b)
		}
		for ; i < rem; i++ {
			tailDst[i] ^= src[i]
		}
	}
}

// ---- Size-classed byte slab pool (noscan bytes, zero GC scan overhead) ----

var slabClassSizes = [...]int{
	8 << 10,   // 8 KiB
	32 << 10,  // 32 KiB
	64 << 10,  // 64 KiB
	128 << 10, // 128 KiB
	256 << 10, // 256 KiB
	512 << 10, // 512 KiB
	1024 << 10, // 1 MiB
}

type pooledSlab struct {
	buf   []byte
	class int // -1 if unpooled (> 1 MiB)
}

var slabPools [len(slabClassSizes)]sync.Pool

func slabClassFor(n int) int {
	for i, sz := range slabClassSizes {
		if n <= sz {
			return i
		}
	}
	return -1
}

// getSlab returns a pooledSlab whose buf has length >= n. Callers MUST NOT
// assume buf is zeroed and must return it with putSlab when done.
func getSlab(n int) *pooledSlab {
	c := slabClassFor(n)
	if c < 0 {
		return &pooledSlab{buf: make([]byte, n), class: -1}
	}
	if v := slabPools[c].Get(); v != nil {
		ps := v.(*pooledSlab)
		ps.buf = ps.buf[:n]
		return ps
	}
	sz := slabClassSizes[c]
	return &pooledSlab{buf: make([]byte, n, sz), class: c}
}

func putSlab(ps *pooledSlab) {
	if ps == nil || ps.class < 0 {
		return
	}
	slabPools[ps.class].Put(ps)
}

// solveResultBuf groups the reusable per-solve metadata slices and output slab
// attached to a SolveResult until Release is called.
type solveResultBuf struct {
	missing []int
	packets [][]byte
	slab    *pooledSlab
}

var solveBufPool sync.Pool

func getSolveBuf(m int) *solveResultBuf {
	var b *solveResultBuf
	if v := solveBufPool.Get(); v != nil {
		b = v.(*solveResultBuf)
	} else {
		b = &solveResultBuf{}
	}
	if cap(b.missing) < m {
		b.missing = make([]int, m)
	} else {
		b.missing = b.missing[:m]
	}
	if cap(b.packets) < m {
		b.packets = make([][]byte, m)
	} else {
		b.packets = b.packets[:m]
	}
	return b
}

func putSolveBuf(b *solveResultBuf) {
	if b == nil {
		return
	}
	if b.slab != nil {
		putSlab(b.slab)
		b.slab = nil
	}
	// Clear pointer-containing slice elements so the pool never retains slabs.
	clear(b.packets[:cap(b.packets)])
	b.packets = b.packets[:0]
	b.missing = b.missing[:0]
	solveBufPool.Put(b)
}
