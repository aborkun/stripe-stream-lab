// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package fec

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"strings"
	"testing"
	"unsafe"
)

// product is the field's product by logarithms: what the table and the
// kernels are checked against, and neither of them.
func product(c, x byte) byte {
	if c == 0 || x == 0 {
		return 0
	}
	return gfExp[int(gfLog[c])+int(gfLog[x])]
}

func TestTheTableHoldsTheFieldsProducts(t *testing.T) {
	// The field itself, by the long way: shift and add, reduced by 0x11D.
	slow := func(a, b byte) byte {
		var p byte
		for i := 0; i < 8; i++ {
			if b>>i&1 == 1 {
				p ^= a
			}
			hi := a & 0x80
			a <<= 1
			if hi != 0 {
				a ^= 0x1D
			}
		}
		return p
	}
	for c := 0; c < 256; c++ {
		for x := 0; x < 256; x++ {
			want := slow(byte(c), byte(x))
			if got := product(byte(c), byte(x)); got != want {
				t.Fatalf("by logarithms %d * %d = %d, want %d", c, x, got, want)
			}
			if got := gfMul[c][x]; got != want {
				t.Fatalf("the table has %d * %d = %d, want %d", c, x, got, want)
			}
		}
	}
}

// everyByte is n bytes in which each of the 256 values occurs, in an order of
// no use to anyone.
func everyByte(rng *rand.Rand, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i)
	}
	rng.Shuffle(n, func(i, j int) { b[i], b[j] = b[j], b[i] })
	return b
}

// Each kernel, for each of the 256 coefficients, gives what the field does:
// over runs of several lengths, at addresses that are and are not aligned,
// writing nothing outside the run it was given.
//
// A kernel this processor cannot run is not checked here, and the test says
// so. TSUBASA_FEC_KERNELS names the kernels that must have been checked
// (comma-separated, or "all" for every one of this architecture): where it is
// set, a kernel named and not run fails the test.
func TestEveryKernelMultipliesAsTheFieldDoes(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	const guard = 64
	var ran, notRun []string
	for ki := range kernels {
		k := &kernels[ki]
		if !k.usable {
			notRun = append(notRun, fmt.Sprintf("%s (%s)", k.name, k.why))
			continue
		}
		ran = append(ran, k.name)
		lengths := []int{k.block, 2 * k.block, 3 * k.block, 8 * k.block, 41 * k.block}
		if k.block == 1 { // takes any length: around its own steps as well
			lengths = append(lengths, 15, 16, 17, 31, 32, 33, 63, 64, 65, 127, 128, 129, 191, 1200, 1337)
		}
		for c := 0; c < 256; c++ {
			for _, n := range lengths {
				for _, off := range []int{0, 1, 7} {
					src := everyByte(rng, guard+off+n+guard)
					before := everyByte(rng, len(src))
					lo, hi := guard+off, guard+off+n

					// dst ^= c*src
					dst := bytes.Clone(before)
					k.mulAdd(dst[lo:hi], src[lo:hi], byte(c))
					for i := range dst {
						want := before[i]
						if i >= lo && i < hi {
							want ^= product(byte(c), src[i])
						}
						if dst[i] != want {
							t.Fatalf("%s mulAdd, coefficient %d, %d bytes at offset %d: byte %d is %#02x, want %#02x", k.name, c, n, off, i-lo, dst[i], want)
						}
					}
					// dst = c*src
					dst = bytes.Clone(before)
					k.mul(dst[lo:hi], src[lo:hi], byte(c))
					for i := range dst {
						want := before[i]
						if i >= lo && i < hi {
							want = product(byte(c), src[i])
						}
						if dst[i] != want {
							t.Fatalf("%s mul, coefficient %d, %d bytes at offset %d: byte %d is %#02x, want %#02x", k.name, c, n, off, i-lo, dst[i], want)
						}
					}
					// in place
					dst = bytes.Clone(src)
					k.mul(dst[lo:hi], dst[lo:hi], byte(c))
					for i := range dst {
						want := src[i]
						if i >= lo && i < hi {
							want = product(byte(c), src[i])
						}
						if dst[i] != want {
							t.Fatalf("%s mul in place, coefficient %d, %d bytes at offset %d: byte %d is %#02x, want %#02x", k.name, c, n, off, i-lo, dst[i], want)
						}
					}
				}
			}
		}
		if k.mulAdd4 != nil {
			lengths4 := []int{k.block4, 2 * k.block4, 3 * k.block4, 10 * k.block4}
			for c := 0; c < 256; c++ {
				coeffs := [4]byte{byte(c), byte((c * 73) & 0xff), byte((c*137 + 19) & 0xff), byte(255 - c)}
				for _, n := range lengths4 {
					for _, off := range []int{0, 1, 7} {
						src := everyByte(rng, guard+off+n+guard)
						lo, hi := guard+off, guard+off+n
						var before [4][]byte
						var dst [4][]byte
						for j := range dst {
							before[j] = everyByte(rng, len(src))
							dst[j] = bytes.Clone(before[j])
						}
						k.mulAdd4(dst[0][lo:hi], dst[1][lo:hi], dst[2][lo:hi], dst[3][lo:hi], src[lo:hi],
							coeffs[0], coeffs[1], coeffs[2], coeffs[3])
						for j := range dst {
							for i := range dst[j] {
								want := before[j][i]
								if i >= lo && i < hi {
									want ^= product(coeffs[j], src[i])
								}
								if dst[j][i] != want {
									t.Fatalf("%s mulAdd4 lane %d, coeff %d, %d bytes at offset %d: byte %d is %#02x, want %#02x",
										k.name, j, coeffs[j], n, off, i-lo, dst[j][i], want)
								}
							}
						}
					}
				}
			}
		}
		if k.mulAdd4Batch != nil {
			lengthsB := []int{k.block4Batch, 2 * k.block4Batch, 3 * k.block4Batch, 10 * k.block4Batch}
			for _, ks := range []int{1, 2, 7, 19, 256} {
				coeffs := make([]byte, 4*ks)
				for i := 0; i < ks; i++ {
					coeffs[4*i] = byte(i & 0xff)
					coeffs[4*i+1] = byte((i * 73) & 0xff)
					coeffs[4*i+2] = byte((i*137 + 19) & 0xff)
					coeffs[4*i+3] = byte((255 - i) & 0xff)
				}
				for _, n := range lengthsB {
					for _, extraStride := range []int{0, 64} {
						srcStride := n + extraStride
						for _, off := range []int{0, 1, 7} {
							srcSlab := everyByte(rng, off+ks*srcStride+guard)
							var before [4][]byte
							var dst [4][]byte
							lo, hi := guard+off, guard+off+n
							for j := range dst {
								before[j] = everyByte(rng, guard+off+n+guard)
								dst[j] = bytes.Clone(before[j])
							}
							k.mulAdd4Batch(dst[0][lo:hi], dst[1][lo:hi], dst[2][lo:hi], dst[3][lo:hi],
								srcSlab[off:], srcStride, ks, n, coeffs)
							var want [4][]byte
							for j := range want {
								want[j] = bytes.Clone(before[j])
							}
							addMul4BatchTable(want[0][lo:hi], want[1][lo:hi], want[2][lo:hi], want[3][lo:hi],
								srcSlab[off:], srcStride, ks, n, coeffs)
							for j := range dst {
								if !bytes.Equal(dst[j], want[j]) {
									t.Fatalf("%s mulAdd4Batch k=%d n=%d stride=%d off=%d lane %d mismatch",
										k.name, ks, n, srcStride, off, j)
								}
							}
						}
					}
				}
			}
		}
	}
	t.Logf("kernels checked on this processor: %v; in use: %s", ran, Kernel())
	if len(notRun) > 0 {
		t.Logf("KERNELS NOT RUN ON THIS PROCESSOR: %v", notRun)
	}
	if want := os.Getenv("TSUBASA_FEC_KERNELS"); want != "" {
		names := strings.Split(want, ",")
		if want == "all" {
			names = names[:0]
			for _, k := range kernels {
				names = append(names, k.name)
			}
		}
		for _, name := range names {
			found := false
			for _, r := range ran {
				found = found || r == strings.TrimSpace(name)
			}
			if !found {
				t.Errorf("kernel %q was to be checked and was not run (checked: %v; not run: %v)", name, ran, notRun)
			}
		}
	}
}

// with runs f with each kernel in use in turn, and with none.
func with(t *testing.T, f func(name string)) {
	t.Helper()
	old := best
	defer func() { best = old }()
	best = nil
	f("table")
	for i := range kernels {
		if kernels[i].usable {
			best = &kernels[i]
			f(kernels[i].name)
		}
	}
}

// The two operations the code uses, with each kernel in use: every
// coefficient, every length from nothing to past four blocks, the tail a
// kernel leaves included.
func TestAddMulAndScaleAtEveryLength(t *testing.T) {
	rng := rand.New(rand.NewSource(12))
	with(t, func(name string) {
		for c := 0; c < 256; c++ {
			for n := 0; n <= 140; n++ {
				src := everyByte(rng, n)
				dst := everyByte(rng, n)
				want := make([]byte, n)
				for i := range want {
					want[i] = dst[i] ^ product(byte(c), src[i])
				}
				addMul(dst, src, byte(c))
				if !bytes.Equal(dst, want) {
					t.Fatalf("%s: addMul by %d over %d bytes differs from the field", name, c, n)
				}
				for i := range want {
					want[i] = product(byte(c), src[i])
				}
				scale(src, byte(c))
				if !bytes.Equal(src, want) {
					t.Fatalf("%s: scale by %d over %d bytes differs from the field", name, c, n)
				}
			}
		}
		for n := 0; n <= 140; n++ {
			src := everyByte(rng, n)
			var dst, want [4][]byte
			coeffs := [4]byte{byte(n), byte((n*37 + 1) & 0xff), byte((n*91 + 7) & 0xff), byte(255 - n)}
			if n == 0 || n == 64 {
				coeffs = [4]byte{0, 0, 0, 0}
			}
			for j := range dst {
				dst[j] = everyByte(rng, n)
				want[j] = make([]byte, n)
				for i := range want[j] {
					want[j][i] = dst[j][i] ^ product(coeffs[j], src[i])
				}
			}
			addMul4(dst[0], dst[1], dst[2], dst[3], src, coeffs[0], coeffs[1], coeffs[2], coeffs[3])
			for j := range dst {
				if !bytes.Equal(dst[j], want[j]) {
					t.Fatalf("%s: addMul4 lane %d by %d over %d bytes differs from the field", name, j, coeffs[j], n)
				}
			}
		}
		for n := 0; n <= 140; n++ {
			const ks = 9
			stride := n + 17
			srcSlab := everyByte(rng, ks*stride)
			coeffs := everyByte(rng, 4*ks)
			coeffs[0], coeffs[1], coeffs[2], coeffs[3] = 0, 0, 0, 0 // zero-row check
			var dst, want [4][]byte
			for j := range dst {
				dst[j] = everyByte(rng, n)
				want[j] = bytes.Clone(dst[j])
			}
			addMul4Batch(dst[0], dst[1], dst[2], dst[3], srcSlab, stride, ks, n, coeffs)
			addMul4BatchTable(want[0], want[1], want[2], want[3], srcSlab, stride, ks, n, coeffs)
			for j := range dst {
				if !bytes.Equal(dst[j], want[j]) {
					t.Fatalf("%s: addMul4Batch lane %d over %d bytes differs from table", name, j, n)
				}
			}
		}
	})
}

func TestCoeffStreamsMatchSliceGenerators(t *testing.T) {
	rng := rand.New(rand.NewSource(99))
	for trial := 0; trial < 100; trial++ {
		seed := rng.Uint32()
		n := rng.Intn(600)
		wantX := genCoeffs(seed, n)
		gx := newXorshiftCoeffStream(seed)
		for i := 0; i < n; i++ {
			if got := gx.next(); got != wantX[i] {
				t.Fatalf("xorshift seed %#x idx %d: got %#02x, want %#02x", seed, i, got, wantX[i])
			}
		}
		wantM := genCoeffsMixed(seed, n)
		gm := newMixedCoeffStream(seed)
		for i := 0; i < n; i++ {
			if got := gm.next(); got != wantM[i] {
				t.Fatalf("mixed seed %#x idx %d: got %#02x, want %#02x", seed, i, got, wantM[i])
			}
		}
		s0, s1, s2, s3 := seed, rng.Uint32(), rng.Uint32(), rng.Uint32()
		buf := make([]byte, 4*n)
		fillXorshiftCoeffs4(s0, s1, s2, s3, n, buf)
		wx := [4][]byte{genCoeffs(s0, n), genCoeffs(s1, n), genCoeffs(s2, n), genCoeffs(s3, n)}
		for i := 0; i < n; i++ {
			for j := 0; j < 4; j++ {
				if buf[4*i+j] != wx[j][i] {
					t.Fatalf("fillXorshiftCoeffs4 n=%d i=%d j=%d: got %#02x, want %#02x", n, i, j, buf[4*i+j], wx[j][i])
				}
			}
		}
		fillMixedCoeffs4(s0, s1, s2, s3, n, buf)
		wm := [4][]byte{genCoeffsMixed(s0, n), genCoeffsMixed(s1, n), genCoeffsMixed(s2, n), genCoeffsMixed(s3, n)}
		for i := 0; i < n; i++ {
			for j := 0; j < 4; j++ {
				if buf[4*i+j] != wm[j][i] {
					t.Fatalf("fillMixedCoeffs4 n=%d i=%d j=%d: got %#02x, want %#02x", n, i, j, buf[4*i+j], wm[j][i])
				}
			}
		}
	}
}

// The coefficients of a seed are what the plain loop makes of it, byte for
// byte: both ends derive them, and a change here is a change of the wire.
func TestMixedCoefficientsAreTheLoopsOwn(t *testing.T) {
	loop := func(seed uint32, n int) []byte {
		x := uint64(seed) * 0x9e3779b97f4a7c15
		out := make([]byte, n)
		for i := 0; i < n; i += 8 {
			x += 0x9e3779b97f4a7c15
			z := x
			z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
			z = (z ^ z>>27) * 0x94d049bb133111eb
			z ^= z >> 31
			for j := 0; j < 8 && i+j < n; j++ {
				c := byte(z >> (8 * j))
				if c == 0 {
					c = 1
				}
				out[i+j] = c
			}
		}
		return out
	}
	zeros := 0
	var fillBuf [600]byte
	var quadBuf [4 * 600]byte
	for seed := uint32(0); seed < 20000; seed++ {
		n := int(seed%600) + 1
		want := loop(seed, n)
		if got := genCoeffsMixed(seed, n); !bytes.Equal(got, want) {
			t.Fatalf("genCoeffsMixed seed %d, n=%d mismatch", seed, n)
		}
		fillCoeffsMixed(seed, fillBuf[:n])
		if !bytes.Equal(fillBuf[:n], want) {
			t.Fatalf("fillCoeffsMixed seed %d, n=%d mismatch", seed, n)
		}
		g := newMixedCoeffStream(seed)
		for i := 0; i < n; i++ {
			if c := g.next(); c != want[i] {
				t.Fatalf("mixedCoeffStream seed %d, n=%d idx %d: got %#02x, want %#02x", seed, n, i, c, want[i])
			}
		}
		if seed%4 == 0 {
			w0 := want
			w1 := loop(seed+1, n)
			w2 := loop(seed+2, n)
			w3 := loop(seed+3, n)
			fillMixedCoeffs4(seed, seed+1, seed+2, seed+3, n, quadBuf[:4*n])
			for i := 0; i < n; i++ {
				if quadBuf[4*i] != w0[i] || quadBuf[4*i+1] != w1[i] || quadBuf[4*i+2] != w2[i] || quadBuf[4*i+3] != w3[i] {
					t.Fatalf("fillMixedCoeffs4 seed %d n=%d idx %d mismatch", seed, n, i)
				}
			}
		}
		zeros += bytes.Count(want, []byte{1})
	}
	if zeros == 0 {
		t.Fatal("no coefficient of 1 came up: the replacement of 0 went untried")
	}
}

// Every source added into every destination at once gives what the field does,
// across every kernel (table and SIMD), for every destination grouping (1, 2,
// 4 and combinations), around every step size, with guard bytes before and
// after every buffer.
func TestSumsAddAsTheFieldDoes(t *testing.T) {
	rng := rand.New(rand.NewSource(12))
	const guard = 64
	room := func(n int) (b, all []byte) {
		all = everyByte(rng, guard+wide(n)+guard+63)
		off := guard + int(-uintptr(unsafe.Pointer(&all[guard]))&63)
		return all[off : off+n : off+wide(n)], all
	}
	var lengths []int
	for _, step := range []int{16, 32, 64, 128, 384, 768, 1024, 2048} {
		lengths = append(lengths, step-1, step, step+1)
	}
	lengths = append(lengths, 1, 2, 602, 1454)
	with(t, func(name string) {
		for _, n := range lengths {
			for _, ndst := range []int{1, 2, 3, 4, 5, 7} {
				nsrc := []int{1, 2, 3, 17}[rng.Intn(4)]
				srcs := make([][]byte, nsrc)
				for i := range srcs {
					srcs[i], _ = room(n)
				}
				dsts, alls, coeffs := make([][]byte, ndst), make([][]byte, ndst), make([][]byte, ndst)
				befores := make([][]byte, ndst)
				for j := range dsts {
					dsts[j], alls[j] = room(n)
					befores[j] = bytes.Clone(alls[j])
					coeffs[j] = make([]byte, nsrc)
					rng.Read(coeffs[j])
				}
				addSum(dsts, srcs, coeffs)
				for j := range dsts {
					start := int(uintptr(unsafe.Pointer(&dsts[j][0])) - uintptr(unsafe.Pointer(&alls[j][0])))
					for i, got := range alls[j] {
						want := befores[j][i]
						switch {
						case i >= start && i < start+n:
							for s := range srcs {
								want ^= product(coeffs[j][s], srcs[s][i-start])
							}
						case i >= start+n && i < start+wide(n):
							continue // room the kernel may use
						}
						if got != want {
							t.Fatalf("%s, %d destinations of %d bytes from %d sources: destination %d, byte %d is %#02x, want %#02x",
								name, ndst, n, nsrc, j, i-start, got, want)
						}
					}
				}
			}
		}
	})
}

// Every SIMD kernel with sum adds sources of one length in-place identically
// to laying them out first: across edge lengths around every vector width and
// pass boundary, with nil, empty, and other-length sources interspersed,
// arbitrary unaligned offsets, and guard bytes untouched.
func TestSumsWhereTheSourcesAre(t *testing.T) {
	rng := rand.New(rand.NewSource(14))
	const e = 1500
	edgeLens := []int{
		1, 2, 15, 16, 17, 31, 32, 33, 61, 62, 63, 64, 65,
		125, 126, 127, 128, 129, 190, 382, 383, 384, 385,
		446, 600, 601, 1022, 1023, 1024, 1086, 1454, e - symLenHdr,
	}
	with(t, func(name string) {
		if best == nil || !best.sum {
			return
		}
		for _, l := range edgeLens {
			for _, ndst := range []int{1, 2, 3, 4, 5, 7} {
				have := make([][]byte, 3+rng.Intn(40))
				for i := range have {
					switch rng.Intn(6) {
					case 0: // missing
					case 1:
						have[i] = []byte{}
					case 2:
						n := 1 + rng.Intn(e-symLenHdr)
						have[i] = everyByte(rng, n)
					default:
						b := everyByte(rng, l+130)
						off := rng.Intn(65)
						have[i] = b[off : off+l : off+l]
					}
				}
				n := wide(l + symLenHdr)
				dsts, rows, want := make([][]byte, ndst), make([][]byte, ndst), make([][]byte, ndst)
				for j := range dsts {
					dsts[j] = wideBuf(e)
					rng.Read(dsts[j][:cap(dsts[j])])
					want[j] = bytes.Clone(dsts[j][:cap(dsts[j])])
					rows[j] = make([]byte, len(have))
					rng.Read(rows[j])
					for i, src := range have {
						if len(src) != l {
							continue
						}
						sym := padded([][]byte{src}, l+symLenHdr)[0]
						for x, v := range sym {
							want[j][x] ^= product(rows[j][i], v)
						}
					}
				}
				sumBy(dsts, have, rows, n, l)
				for j := range dsts {
					if got := dsts[j][:cap(dsts[j])]; !bytes.Equal(got, want[j]) {
						x := 0
						for got[x] == want[j][x] {
							x++
						}
						t.Fatalf("%s, sources of %d bytes, %d destinations: destination %d, byte %d is %#02x, want %#02x",
							name, l, ndst, j, x, got[x], want[j][x])
					}
				}
			}
		}
	})
}

// A generation coded with one kernel is the generation coded with any other,
// byte for byte, and decodes with any other.
func TestCodingIsTheSameWithEveryKernel(t *testing.T) {
	rng := rand.New(rand.NewSource(13))
	srcs := make([][]byte, 24)
	for i := range srcs {
		srcs[i] = make([]byte, 1+rng.Intn(1300))
		rng.Read(srcs[i])
	}
	encode := func() [][]byte {
		enc := NewEncoder()
		for _, s := range srcs {
			enc.AddSource(s)
		}
		_, coded := enc.Seal(12)
		return coded
	}
	var first [][]byte
	var firstName string
	with(t, func(name string) {
		coded := encode()
		if first == nil {
			first, firstName = coded, name
			return
		}
		for i := range coded {
			if !bytes.Equal(coded[i], first[i]) {
				t.Fatalf("repair %d coded with %s differs from the one coded with %s", i, name, firstName)
			}
		}
	})
	// Lose twelve sources; decode with each kernel what the table coded.
	with(t, func(name string) {
		enc := NewEncoder()
		for _, s := range srcs {
			enc.AddSource(s)
		}
		metas, _ := enc.Seal(12)
		dec := NewDecoder(4)
		got := make(map[int][]byte)
		for i := 12; i < len(srcs); i++ {
			dec.AddSource(metas[0].Gen, i, srcs[i])
		}
		for i := range metas {
			for _, r := range dec.AddRepair(metas[i], first[i]) {
				got[r.Idx] = r.Payload
			}
		}
		for i := 0; i < 12; i++ {
			if !bytes.Equal(got[i], srcs[i]) {
				t.Fatalf("decoding with %s: source %d not recovered", name, i)
			}
		}
	})
}

func benchSizes(b *testing.B, f func(b *testing.B, n int)) {
	for _, n := range []int{64, 1200} {
		b.Run(fmt.Sprintf("%dB", n), func(b *testing.B) { f(b, n) })
	}
}

// BenchmarkAddMul is a symbol times a coefficient added to another, with
// each kernel and with the table.
func BenchmarkAddMul(b *testing.B) {
	old := best
	defer func() { best = old }()
	choices := []*kernel{nil}
	for i := range kernels {
		if kernels[i].usable {
			choices = append(choices, &kernels[i])
		}
	}
	for _, k := range choices {
		name := "table"
		if k != nil {
			name = k.name
		}
		b.Run(name, func(b *testing.B) {
			benchSizes(b, func(b *testing.B, n int) {
				best = k
				src, dst := make([]byte, n), make([]byte, n)
				rand.New(rand.NewSource(1)).Read(src)
				b.SetBytes(int64(n))
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					addMul(dst, src, byte(i)|1)
				}
			})
		})
	}
}

// BenchmarkSeal is a generation's repairs: k sources of 1200 bytes, r repairs.
func BenchmarkSeal(b *testing.B) {
	old := best
	defer func() { best = old }()
	choices := []*kernel{nil}
	for i := range kernels {
		if kernels[i].usable {
			choices = append(choices, &kernels[i])
		}
	}
	for _, k := range choices {
		name := "table"
		if k != nil {
			name = k.name
		}
		for _, kr := range [][2]int{{16, 1}, {16, 4}, {32, 12}} {
			b.Run(fmt.Sprintf("%s/K%dR%d", name, kr[0], kr[1]), func(b *testing.B) {
				best = k
				srcs := make([][]byte, kr[0])
				rng := rand.New(rand.NewSource(1))
				for i := range srcs {
					srcs[i] = make([]byte, 1200)
					rng.Read(srcs[i])
				}
				b.SetBytes(int64(kr[0] * 1200))
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					enc := NewEncoder()
					for _, s := range srcs {
						enc.AddSource(s)
					}
					enc.Seal(kr[1])
				}
			})
		}
	}
}
