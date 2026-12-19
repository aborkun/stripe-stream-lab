// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package fec

import (
	"fmt"
	"math/rand"
	"testing"
)

func BenchmarkGEMM4(b *testing.B) {
	b.Run("K512/640B", func(b *testing.B) {
		const k, stride = 512, 640
		rng := rand.New(rand.NewSource(42))
		syms := make([]byte, k*stride)
		rng.Read(syms)
		coeffs := make([]byte, 4*k)
		for i := range coeffs {
			coeffs[i] = byte(rng.Intn(255) + 1)
		}
		d0, d1, d2, d3 := make([]byte, stride), make([]byte, stride), make([]byte, stride), make([]byte, stride)
		b.SetBytes(int64(4 * k * stride))
		b.ReportAllocs()
		b.ResetTimer()
		for it := 0; it < b.N; it++ {
			addMul4Batch(d0, d1, d2, d3, syms, stride, k, stride, coeffs)
		}
	})
}

func BenchmarkGEMM4ByKernel(b *testing.B) {
	old := best
	defer func() { best = old }()
	const k, stride = 512, 640
	rng := rand.New(rand.NewSource(42))
	syms := make([]byte, k*stride)
	rng.Read(syms)
	coeffs := make([]byte, 4*k)
	for i := range coeffs {
		coeffs[i] = byte(rng.Intn(255) + 1)
	}
	d0, d1, d2, d3 := make([]byte, stride), make([]byte, stride), make([]byte, stride), make([]byte, stride)
	for i := range kernels {
		if !kernels[i].usable {
			continue
		}
		kr := &kernels[i]
		b.Run(kr.name+"/K512/640B", func(b *testing.B) {
			best = kr
			b.SetBytes(int64(4 * k * stride))
			b.ReportAllocs()
			b.ResetTimer()
			for it := 0; it < b.N; it++ {
				addMul4Batch(d0, d1, d2, d3, syms, stride, k, stride, coeffs)
			}
		})
	}
}

func BenchmarkMatrixAddMul620B(b *testing.B) {
	src, dst := make([]byte, 620), make([]byte, 620)
	rand.New(rand.NewSource(1)).Read(src)
	b.SetBytes(620)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		addMul(dst, src, byte(i)|1)
	}
}

func BenchmarkMatrixAddMul4_640B(b *testing.B) {
	src := make([]byte, 640)
	d0, d1, d2, d3 := make([]byte, 640), make([]byte, 640), make([]byte, 640), make([]byte, 640)
	rand.New(rand.NewSource(2)).Read(src)
	b.SetBytes(4 * 640)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c := byte(i) | 1
		addMul4(d0, d1, d2, d3, src, c, c^0x55, c^0xaa, c^0x33)
	}
}

func BenchmarkMatrixBlockRepair(b *testing.B) {
	rng := rand.New(rand.NewSource(3))
	const k = 512
	srcs := make([][]byte, k)
	for i := range srcs {
		srcs[i] = make([]byte, 618) // E = 620B
		rng.Read(srcs[i])
	}
	for _, rCount := range []int{135, 340} {
		b.Run(fmt.Sprintf("K512/R%d", rCount), func(b *testing.B) {
			blk := NewBlock(srcs)
			b.SetBytes(int64(rCount * blk.E()))
			b.ReportAllocs()
			base := 0
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				for r := 0; r < rCount; r++ {
					_, _ = blk.Repair(base + r)
				}
				base += rCount
			}
		})
	}
}

func BenchmarkMatrixRebuild(b *testing.B) {
	const k = 512
	for _, m := range []int{52, 104, 205} {
		b.Run(fmt.Sprintf("K512/m%d", m), func(b *testing.B) {
			rng := rand.New(rand.NewSource(int64(100 + m)))
			srcs := make([][]byte, k)
			for i := range srcs {
				srcs[i] = make([]byte, 618) // E = 620B
				rng.Read(srcs[i])
			}
			blk := NewBlock(srcs)
			have := append([][]byte(nil), srcs...)
			perm := rng.Perm(k)
			for _, idx := range perm[:m] {
				have[idx] = nil
			}
			reps := make([]Repair, m+2)
			for r := range reps {
				seed, coded := blk.Repair(r)
				reps[r] = Repair{Seed: seed, Coded: coded}
			}
			if got := Rebuild(have, reps, blk.E()); len(got) != m {
				b.Fatalf("setup rebuild failed: got %d, want %d", len(got), m)
			}
			b.SetBytes(int64(m * blk.E()))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				got := Rebuild(have, reps, blk.E())
				if len(got) != m {
					b.Fatalf("rebuild failed")
				}
			}
		})
	}
}

func BenchmarkMatrixSealReuse(b *testing.B) {
	b.Run("K32R12", func(b *testing.B) {
		rng := rand.New(rand.NewSource(4))
		srcs := make([][]byte, 32)
		for i := range srcs {
			srcs[i] = make([]byte, 1200)
			rng.Read(srcs[i])
		}
		enc := NewEncoder()
		for _, s := range srcs {
			enc.AddSource(s)
		}
		enc.Seal(12)
		b.SetBytes(int64(32 * 1200))
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			for _, s := range srcs {
				enc.AddSource(s)
			}
			enc.Seal(12)
		}
	})
}
