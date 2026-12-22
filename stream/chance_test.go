// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package stream

import (
	"math"
	"testing"
)

func TestMoreThanIsFishersExactTest(t *testing.T) {
	for _, c := range []struct {
		n1, k1, n2, k2 int
		want           float64
	}{
		{123, 63, 32, 11, 0.0660226}, // top lost half vs sample of 32 losing a third
		{272, 145, 34, 10, 0.00680607},
		{3355, 3047, 37, 2, 1.61478e-33}, // limiter overrun (> binomTableMax) vs clean drain
		{3355, 3047, 37, 16, 8.72211e-13},
		{100, 50, 100, 50, 0.556208},
		{40, 1, 40, 0, 0.5},
		{10, 10, 10, 0, 5.41254e-06},
		{10, 0, 10, 5, 1},
		{10, 5, 0, 0, 1}, // empty second lot cannot refute same rate
		{0, 0, 10, 5, 1},
	} {
		got := moreThan(c.n1, c.k1, c.n2, c.k2)
		if math.Abs(got-c.want) > 1e-5*max(c.want, 1e-30) {
			t.Errorf("moreThan(%d, %d, %d, %d) = %.6g, want %.6g", c.n1, c.k1, c.n2, c.k2, got, c.want)
		}
	}
}

func TestTooManyAndTooFewMatchBinomRow(t *testing.T) {
	for _, n := range []int{1, 2, 7, 64, 333, 2500} {
		for _, q := range []float64{1.0 / 512, 0.01, 0.05, 0.2, 0.5, 0.6, 0.9, 1 - 1.0/512} {
			row := binomRow(n, q)
			above := make([]float64, n+2)
			for k := n; k >= 0; k-- {
				above[k] = above[k+1] + row[k]
			}
			below := 0.0
			for k := 0; k <= n; k++ {
				below += row[k]
				for _, tc := range []struct {
					name string
					got  bool
					sum  float64
				}{
					{"tooMany", tooMany(n, k, q), above[k]},
					{"tooFew", tooFew(n, k, q), below},
				} {
					if math.Abs(tc.sum-lossAlarm) < 1e-9*lossAlarm {
						continue
					}
					if tc.got != (tc.sum < lossAlarm) {
						t.Fatalf("%s(%d, %d, %g) = %v; exact tail is %.3g", tc.name, n, k, q, tc.got, tc.sum)
					}
				}
			}
		}
	}
}

func TestChanceAllocatesNothing(t *testing.T) {
	if a := testing.AllocsPerRun(100, func() {
		_ = tooMany(64, 9, 0.05)
		_ = tooFew(64, 0, 0.2)
		_ = moreThan(123, 63, 32, 11)
		_ = moreThan(3355, 3047, 37, 2)
	}); a != 0 {
		t.Fatalf("%.0f allocations per run, want 0", a)
	}
}

func BenchmarkTooMany(b *testing.B) {
	b.ReportAllocs()
	var sink bool
	for i := 0; i < b.N; i++ {
		k := i % 16
		sink = tooFew(64, k, 0.05) || tooMany(64, k, 0.05)
	}
	if sink && b.N == -1 {
		b.Fatal("unreachable")
	}
}

func BenchmarkMoreThan(b *testing.B) {
	b.ReportAllocs()
	var sink float64
	for i := 0; i < b.N; i++ {
		if i&1 == 0 {
			sink += moreThan(123, 63, 32, 11)
		} else {
			sink += moreThan(3355, 3047, 37, 2)
		}
	}
	if sink < 0 {
		b.Fatal("unreachable")
	}
}
