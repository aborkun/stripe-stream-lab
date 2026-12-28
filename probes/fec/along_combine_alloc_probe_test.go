// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Same-package probe for AFK-in-RL/tsubasa @ cd4e0bd67906ea1d8189d64017069c6f2850f776 (v313.43).
//
// Measures along.go:combine() (and warmed Block.Repairs) heap allocations and
// latency across every usable kernel to isolate two escape-analysis root causes:
//
//  1. All architectures (when best.group > 0): along.go:96 calls lengths(src, len(dst)),
//     heap-allocating a []int (8-32 B/op, 1 alloc/op) instead of stack lengths4().
//  2. arm64 (linux/arm64, darwin/arm64, windows/arm64 when best.group > 0):
//     kernel_arm64.go:112 calls best.many(dsts, srcs, coeffs, at, n) indirectly
//     through a struct function field, forcing escape analysis to heap-allocate
//     gf.go:112 var group [4][]byte (96 B) and along.go:98 [][]byte{coeffs} (24 B)
//     even though sumAMX does not retain them (total 128 B/op, 3 allocs/op in
//     combine(), plus 96 B/op, 1 alloc/op in Block.Repairs).
//
// Stage into a temporary checkout of cd4e0bd/internal/fec/ and run:
//   GOWORK=off go test -v -run TestAlongCombineAllocProbe ./internal/fec
//   GOWORK=off go test -run=^$ -bench=BenchmarkAlongCombineProbe -benchmem -count=5 ./internal/fec
//   GOWORK=off GOOS=linux GOARCH=arm64 go build -gcflags=-m ./internal/fec 2>&1 | grep -E "along\.go|gf\.go:112|kernel_arm64\.go"

package fec

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"runtime"
	"slices"
	"testing"
	"time"
)

func probeEachKernel(t *testing.T, fn func(name string, group int)) {
	t.Helper()
	old := best
	defer func() { best = old }()
	best = nil
	fn("table", 0)
	for i := range kernels {
		if !kernels[i].usable {
			continue
		}
		k := kernels[i]
		best = &k
		fn(k.name, k.group)
	}
}

func probeCombineReference(src [][]byte, coeffs []byte, symLen int) []byte {
	want := make([]byte, symLen)
	hdr := make([]byte, symLen)
	for j, s := range src {
		if len(s) == 0 {
			continue
		}
		clear(hdr)
		binary.BigEndian.PutUint16(hdr, uint16(len(s)))
		copy(hdr[symLenHdr:], s)
		c := coeffs[j]
		for x, v := range hdr {
			want[x] ^= gmul(c, v)
		}
	}
	return want
}

func probeMedianNsPerOp(fn func(), rounds, callsPerRound int) int64 {
	samples := make([]int64, rounds)
	for r := range rounds {
		start := time.Now()
		for range callsPerRound {
			fn()
		}
		samples[r] = time.Since(start).Nanoseconds() / int64(callsPerRound)
	}
	slices.Sort(samples)
	return samples[len(samples)/2]
}

func probeUniformFixture(seed int64, k, l int) (src [][]byte, coeffs []byte, want []byte) {
	rng := rand.New(rand.NewSource(seed))
	src = make([][]byte, k)
	for i := range src {
		src[i] = make([]byte, l)
		rng.Read(src[i])
	}
	buf := make([]byte, (k+7)&^7)
	fillCoeffsMixed(buf, 19)
	coeffs = buf[:k]
	want = probeCombineReference(src, coeffs, symbolSize(src))
	return src, coeffs, want
}

func TestAlongCombineAllocProbe(t *testing.T) {
	const k, l = 32, 1200 // matches along.go:newest = 32
	src, coeffs, want := probeUniformFixture(31, k, l)
	dst := wideBuf(len(want))

	// Mix >4 distinct lengths so both sumBy (first 4) and addSymbol fallback run.
	rng := rand.New(rand.NewSource(37))
	mixLens := []int{0, 64, 128, 255, 600, 1200}
	mixSrc := make([][]byte, len(mixLens))
	for i, ml := range mixLens {
		mixSrc[i] = make([]byte, ml)
		rng.Read(mixSrc[i])
	}
	mixCoeffs := coeffs[:len(mixSrc)]
	mixWant := probeCombineReference(mixSrc, mixCoeffs, symbolSize(mixSrc))
	mixDst := wideBuf(len(mixWant))

	probeEachKernel(t, func(name string, group int) {
		clear(dst)
		combine(dst, src, coeffs)
		if !bytes.Equal(dst, want) {
			t.Fatalf("%s: uniform combine mismatch", name)
		}
		clear(mixDst)
		combine(mixDst, mixSrc, mixCoeffs)
		if !bytes.Equal(mixDst, mixWant) {
			t.Fatalf("%s: mixed combine mismatch", name)
		}

		uniformAllocs := testing.AllocsPerRun(50, func() { combine(dst, src, coeffs) })
		mixedAllocs := testing.AllocsPerRun(50, func() { combine(mixDst, mixSrc, mixCoeffs) })
		uniformNs := probeMedianNsPerOp(func() { combine(dst, src, coeffs) }, 5, 100)

		blk := NewBlock(src)
		_ = blk.Repairs(0, 4) // warm reusable buffers (b.reps, b.rows, b.buf, scratchPool)
		blockAllocs := testing.AllocsPerRun(20, func() { _ = blk.Repairs(0, 4) })

		t.Logf("arch=%s kernel=%-10s group=%d combine_uniform_allocs=%.1f combine_uniform_ns=%d combine_mixed_allocs=%.1f block_repairs4_allocs=%.1f",
			runtime.GOARCH, name, group, uniformAllocs, uniformNs, mixedAllocs, blockAllocs)
	})

	// Sanity-check combine() in live Sent.Repair -> Came.Repair single-loss recovery.
	var s Sent
	var c Came
	base := time.Unix(1000, 0)
	const dropIdx = 17
	var last uint64
	for i, p := range src {
		now := base.Add(time.Duration(i) * time.Millisecond)
		n := s.Add(p, now)
		last = n
		if i != dropIdx {
			c.Source(uint32(n), p, now)
		}
	}
	made, coded := s.Repair(last, k, 0.2, 4)
	if len(coded) == 0 {
		t.Fatal("Sent.Repair returned empty repair")
	}
	found := c.Repair(uint16(last), made, coded, base.Add(40*time.Millisecond))
	if len(found) != 1 || !bytes.Equal(found[0], src[dropIdx]) {
		t.Fatalf("Came.Repair recovered %d packets (match=%v), want 1 exact match for idx=%d",
			len(found), len(found) == 1 && bytes.Equal(found[0], src[dropIdx]), dropIdx)
	}
}

func BenchmarkAlongCombineProbe(b *testing.B) {
	const k, l = 32, 1200
	src, coeffs, want := probeUniformFixture(31, k, l)
	dst := wideBuf(len(want))

	b.Run("uniform_k32_l1200", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			combine(dst, src, coeffs)
		}
	})

	rng := rand.New(rand.NewSource(37))
	mixLens := []int{0, 64, 128, 255, 600, 1200}
	mixSrc := make([][]byte, len(mixLens))
	for i, ml := range mixLens {
		mixSrc[i] = make([]byte, ml)
		rng.Read(mixSrc[i])
	}
	mixCoeffs := coeffs[:len(mixSrc)]
	mixDst := wideBuf(symbolSize(mixSrc))

	b.Run("mixed_6lens", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			combine(mixDst, mixSrc, mixCoeffs)
		}
	})

	blk := NewBlock(src)
	_ = blk.Repairs(0, 4)
	b.Run("block_repairs4_k32_l1200", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_ = blk.Repairs(0, 4)
		}
	})
}
