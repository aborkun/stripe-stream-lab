// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build amd64 && !purego

package fec

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"testing"
	"unsafe"
)

func TestSumGFNI512Direct(t *testing.T) {
	if !kernels[0].usable || kernels[0].name != "gfni512" {
		t.Skipf("gfni512 not usable on this processor (active: %s)", Kernel())
	}
	rng := rand.New(rand.NewSource(42))
	const guard = 64
	wide64 := func(n int) int { return (n + 63) &^ 63 }
	room := func(n int) (b, all []byte) {
		all = everyByte(rng, guard+wide64(n)+guard+63)
		off := guard + int(-uintptr(unsafe.Pointer(&all[guard]))&63)
		return all[off : off+n : off+wide64(n)], all
	}
	// 1. Laid-out sumGFNI512 / sum2GFNI512 / sum4GFNI512 across run counts 1..32.
	for _, runs := range []int{1, 2, 5, 6, 7, 11, 12, 13, 15, 16, 17, 20, 32} {
		n := runs * 64
		for _, r := range []int{1, 2, 4} {
			const nsrc = 19
			srcs := make([][]byte, nsrc)
			for i := range srcs {
				srcs[i], _ = room(n)
			}
			dsts, alls, befores, coeffs := make([][]byte, r), make([][]byte, r), make([][]byte, r), make([][]byte, r)
			for j := range dsts {
				dsts[j], alls[j] = room(n)
				befores[j] = bytes.Clone(alls[j])
				coeffs[j] = make([]byte, nsrc)
				rng.Read(coeffs[j])
			}
			d := func(j int) *byte { return unsafe.SliceData(dsts[j]) }
			c := func(j int) *byte { return unsafe.SliceData(coeffs[j]) }
			switch r {
			case 1:
				sumGFNI512(d(0), runs, unsafe.SliceData(srcs), nsrc, c(0), &affine)
			case 2:
				sum2GFNI512(d(0), d(1), runs, unsafe.SliceData(srcs), nsrc, c(0), c(1), &affine)
			case 4:
				sum4GFNI512(d(0), d(1), d(2), d(3), runs, unsafe.SliceData(srcs), nsrc, c(0), c(1), c(2), c(3), &affine)
			}
			for j := range dsts {
				start := int(uintptr(unsafe.Pointer(&dsts[j][0])) - uintptr(unsafe.Pointer(&alls[j][0])))
				for i, got := range alls[j] {
					want := befores[j][i]
					if i >= start && i < start+n {
						for s := range srcs {
							want ^= product(coeffs[j][s], srcs[s][i-start])
						}
					}
					if got != want {
						t.Fatalf("sum%dGFNI512 runs=%d dst=%d byte=%d got=%#02x want=%#02x", r, runs, j, i-start, got, want)
					}
				}
			}
		}
	}
	// 2. In-place masked sumInGFNI512 / sumIn2GFNI512 / sumIn4GFNI512.
	const maxE = 1500
	for _, l := range []int{1, 2, 61, 62, 63, 64, 65, 125, 126, 382, 383, 384, 600, 601, 1022, 1023, 1238, maxE - symLenHdr} {
		runs := wide64(l+symLenHdr) / 64
		for _, r := range []int{1, 2, 4} {
			have := make([][]byte, 23)
			for i := range have {
				switch i % 5 {
				case 0:
				case 1:
					have[i] = []byte{}
				case 2:
					have[i] = everyByte(rng, 1+rng.Intn(maxE-symLenHdr))
				default:
					buf := everyByte(rng, l+130)
					off := rng.Intn(65)
					have[i] = buf[off : off+l : off+l]
				}
			}
			dsts, alls, want, coeffs := make([][]byte, r), make([][]byte, r), make([][]byte, r), make([][]byte, r)
			for j := range dsts {
				dsts[j], alls[j] = room(maxE)
				want[j] = bytes.Clone(alls[j])
				coeffs[j] = make([]byte, len(have))
				rng.Read(coeffs[j])
				start := int(uintptr(unsafe.Pointer(&dsts[j][0])) - uintptr(unsafe.Pointer(&alls[j][0])))
				for i, s := range have {
					if len(s) != l {
						continue
					}
					sym := make([]byte, l+symLenHdr)
					binary.BigEndian.PutUint16(sym, uint16(l))
					copy(sym[symLenHdr:], s)
					for x, v := range sym {
						want[j][start+x] ^= product(coeffs[j][i], v)
					}
				}
			}
			d := func(j int) *byte { return unsafe.SliceData(dsts[j]) }
			c := func(j int) *byte { return unsafe.SliceData(coeffs[j]) }
			switch r {
			case 1:
				sumInGFNI512(d(0), runs, unsafe.SliceData(have), len(have), c(0), &affine, l)
			case 2:
				sumIn2GFNI512(d(0), d(1), runs, unsafe.SliceData(have), len(have), c(0), c(1), &affine, l)
			case 4:
				sumIn4GFNI512(d(0), d(1), d(2), d(3), runs, unsafe.SliceData(have), len(have), c(0), c(1), c(2), c(3), &affine, l)
			}
			for j := range dsts {
				if !bytes.Equal(alls[j], want[j]) {
					t.Fatalf("sumIn%dGFNI512 l=%d dst=%d mismatch", r, l, j)
				}
			}
		}
	}
}
