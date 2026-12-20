// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package fec

import (
	"fmt"
	"math/rand"
	"testing"
)

type codecScenario struct {
	name      string
	n         int // full-packet source count (HalfDense uses 2*n)
	m         int // missing full packets (HalfDense uses 2*m)
	r         int // repair full packets (HalfDense uses 2*r)
	halfPktSz int // 618 -> E=620, stride=640
	fullPktSz int // 1238 -> E=1240, stride=1280
}

var wave3Scenarios = []codecScenario{
	{name: "N256_10pct", n: 256, m: 26, r: 28, halfPktSz: 618, fullPktSz: 1238},
	{name: "N256_20pct", n: 256, m: 51, r: 64, halfPktSz: 618, fullPktSz: 1238},
	{name: "N256_40pct", n: 256, m: 102, r: 170, halfPktSz: 618, fullPktSz: 1238},
	{name: "N128_20pct", n: 128, m: 26, r: 32, halfPktSz: 618, fullPktSz: 1238},
	{name: "N128_40pct", n: 128, m: 51, r: 85, halfPktSz: 618, fullPktSz: 1238},
}

func makeBenchPackets(seed int64, count, size int) [][]byte {
	rng := rand.New(rand.NewSource(seed))
	out := make([][]byte, count)
	for i := range out {
		out[i] = make([]byte, size)
		rng.Read(out[i])
	}
	return out
}

// BenchmarkWave3Encode compares full-stripe encode cost (NewBlock + R repairs vs
// NewHybrid12 + R RepairInto) across HalfDense, FullDense, and Hybrid12.
func BenchmarkWave3Encode(b *testing.B) {
	for _, sc := range wave3Scenarios {
		stripeBytes := int64(sc.n * sc.fullPktSz)

		// HalfDense: K=2*N, 618B -> E=620B, 2*R repairs.
		b.Run(fmt.Sprintf("HalfDense/%s", sc.name), func(b *testing.B) {
			srcs := makeBenchPackets(101, 2*sc.n, sc.halfPktSz)
			rHalf := 2 * sc.r
			b.SetBytes(stripeBytes)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				blk := NewBlock(srcs)
				_ = blk.Repairs(0, rHalf)
			}
		})

		// FullDense: K=N, 1238B -> E=1240B, R repairs.
		b.Run(fmt.Sprintf("FullDense/%s", sc.name), func(b *testing.B) {
			srcs := makeBenchPackets(102, sc.n, sc.fullPktSz)
			b.SetBytes(stripeBytes)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				blk := NewBlock(srcs)
				_ = blk.Repairs(0, sc.r)
			}
		})

		// Hybrid12: K=N, 1238B -> E=1240B, R RepairInto calls.
		b.Run(fmt.Sprintf("Hybrid12/%s", sc.name), func(b *testing.B) {
			srcs := makeBenchPackets(103, sc.n, sc.fullPktSz)
			dst := make([]byte, sc.fullPktSz+symLenHdr)
			b.SetBytes(stripeBytes)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				h, err := NewHybrid12(srcs, uint64(i)+1)
				if err != nil {
					b.Fatal(err)
				}
				for r := uint32(0); r < uint32(sc.r); r++ {
					if err := h.RepairInto(dst, r); err != nil {
						b.Fatal(err)
					}
				}
				h.Release()
			}
		})
	}
}

// BenchmarkWave3Decode compares full-stripe decode cost (Rebuild vs Workspace.Solve12)
// across HalfDense, FullDense, and Hybrid12.
func BenchmarkWave3Decode(b *testing.B) {
	for _, sc := range wave3Scenarios {
		stripeBytes := int64(sc.n * sc.fullPktSz)

		// HalfDense: K=2*N, 2*m missing, 2*m+1 repairs.
		b.Run(fmt.Sprintf("HalfDense/%s", sc.name), func(b *testing.B) {
			kHalf, mHalf := 2*sc.n, 2*sc.m
			srcs := makeBenchPackets(201, kHalf, sc.halfPktSz)
			blk := NewBlock(srcs)
			have := append([][]byte(nil), srcs...)
			rng := rand.New(rand.NewSource(301))
			for _, idx := range rng.Perm(kHalf)[:mHalf] {
				have[idx] = nil
			}
			reps := make([]Repair, mHalf+1)
			for r := range reps {
				seed, coded := blk.Repair(r)
				reps[r] = Repair{Seed: seed, Coded: coded}
			}
			if got := Rebuild(have, reps, blk.E()); len(got) != mHalf {
				b.Fatalf("setup half rebuild failed: %d/%d", len(got), mHalf)
			}
			b.SetBytes(stripeBytes)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				got := Rebuild(have, reps, blk.E())
				if len(got) != mHalf {
					b.Fatal("rebuild failed")
				}
			}
		})

		// FullDense: K=N, m missing, m+1 repairs.
		b.Run(fmt.Sprintf("FullDense/%s", sc.name), func(b *testing.B) {
			srcs := makeBenchPackets(202, sc.n, sc.fullPktSz)
			blk := NewBlock(srcs)
			have := append([][]byte(nil), srcs...)
			rng := rand.New(rand.NewSource(302))
			for _, idx := range rng.Perm(sc.n)[:sc.m] {
				have[idx] = nil
			}
			reps := make([]Repair, sc.m+1)
			for r := range reps {
				seed, coded := blk.Repair(r)
				reps[r] = Repair{Seed: seed, Coded: coded}
			}
			if got := Rebuild(have, reps, blk.E()); len(got) != sc.m {
				b.Fatalf("setup full rebuild failed: %d/%d", len(got), sc.m)
			}
			b.SetBytes(stripeBytes)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				got := Rebuild(have, reps, blk.E())
				if len(got) != sc.m {
					b.Fatal("rebuild failed")
				}
			}
		})

		// Hybrid12: K=N, m missing, m repairs (or m+1 if that seed happened to be rank-deficient).
		b.Run(fmt.Sprintf("Hybrid12/%s", sc.name), func(b *testing.B) {
			srcs := makeBenchPackets(203, sc.n, sc.fullPktSz)
			const salt = uint64(0x9e3779b97f4a7c15)
			h, err := NewHybrid12(srcs, salt)
			if err != nil {
				b.Fatal(err)
			}
			defer h.Release()
			e := h.E()
			have := append([][]byte(nil), srcs...)
			rng := rand.New(rand.NewSource(303))
			for _, idx := range rng.Perm(sc.n)[:sc.m] {
				have[idx] = nil
			}
			eqs := make([]Equation, sc.m)
			for r := range eqs {
				d := make([]byte, e)
				_ = h.RepairInto(d, uint32(r))
				eqs[r] = Equation{Row: uint32(r), Data: d}
			}
			var w Workspace
			res, err := w.Solve12(salt, have, eqs, e)
			if err != nil {
				b.Fatal(err)
			}
			if res.Deficit > 0 {
				res.Release()
				d := make([]byte, e)
				_ = h.RepairInto(d, uint32(sc.m))
				eqs = append(eqs, Equation{Row: uint32(sc.m), Data: d})
				res, err = w.Solve12(salt, have, eqs, e)
				if err != nil || res.Deficit > 0 {
					b.Fatalf("setup solve failed: err=%v res=%+v", err, res)
				}
			}
			res.Release()
			b.SetBytes(stripeBytes)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				r, err := w.Solve12(salt, have, eqs, e)
				if err != nil || r.Deficit != 0 {
					b.Fatalf("solve failed: err=%v res=%+v", err, r)
				}
					r.Release()
				}
			})
	}
}

// BenchmarkSolve12LightToHeavy measures Hybrid12 Solve12 across light (m=1, 4)
// and heavy (m=26, 52, 102) loss for N=256 (1201B and 1238B packets).
func BenchmarkSolve12LightToHeavy(b *testing.B) {
	const n = 256
	const salt = uint64(0x9e3779b97f4a7c15)
	for _, pktSz := range []int{1201, 1238} {
		srcs := makeBenchPackets(int64(400+pktSz), n, pktSz)
		h, err := NewHybrid12(srcs, salt)
		if err != nil {
			b.Fatal(err)
		}
		e := h.E()
		for _, m := range []int{1, 4, 26, 52, 102} {
			b.Run(fmt.Sprintf("N256_B%d/m%d", pktSz, m), func(b *testing.B) {
				have := append([][]byte(nil), srcs...)
				rng := rand.New(rand.NewSource(int64(500 + m)))
				for _, idx := range rng.Perm(n)[:m] {
					have[idx] = nil
				}
				eqs := make([]Equation, m)
				for r := range eqs {
					d := make([]byte, e)
					_ = h.RepairInto(d, uint32(r))
					eqs[r] = Equation{Row: uint32(r), Data: d}
				}
				var w Workspace
				res, err := w.Solve12(salt, have, eqs, e)
				if err != nil {
					b.Fatal(err)
				}
				for extra := 0; res.Deficit > 0; extra++ {
					res.Release()
					d := make([]byte, e)
					_ = h.RepairInto(d, uint32(m+extra))
					eqs = append(eqs, Equation{Row: uint32(m + extra), Data: d})
					res, err = w.Solve12(salt, have, eqs, e)
					if err != nil {
						b.Fatal(err)
					}
				}
				res.Release()
				b.SetBytes(int64(n * pktSz))
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					r, err := w.Solve12(salt, have, eqs, e)
					if err != nil || r.Deficit != 0 {
						b.Fatalf("solve failed: err=%v res=%+v", err, r)
					}
					r.Release()
				}
			})
		}
		h.Release()
	}
}
