// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package benchio

import (
	"math"
	"runtime"
	"strings"
	"testing"
)

func TestParseUDPSnmpAndDiff(t *testing.T) {
	const sample0 = `Ip: Forwarding DefaultTTL
Ip: 1 64
Udp: InDatagrams NoPorts InErrors OutDatagrams RcvbufErrors SndbufErrors InCsumErrors IgnoredMulti MemErrors
Udp: 1000 5 10 2000 7 3 0 0 1
UdpLite: InDatagrams
UdpLite: 0
`
	const sample1 = `Udp: InDatagrams NoPorts InErrors OutDatagrams RcvbufErrors SndbufErrors InCsumErrors IgnoredMulti MemErrors
Udp: 1500 6 14 2750 11 5 0 0 1
`
	s0, err := ParseUDPSnmp(strings.NewReader(sample0))
	if err != nil {
		t.Fatalf("ParseUDPSnmp(sample0): %v", err)
	}
	if s0.InDatagrams != 1000 || s0.OutDatagrams != 2000 || s0.InErrors != 10 || s0.RcvbufErrors != 7 || s0.SndbufErrors != 3 || s0.MemErrors != 1 {
		t.Fatalf("unexpected s0: %+v", s0)
	}
	s1, err := ParseUDPSnmp(strings.NewReader(sample1))
	if err != nil {
		t.Fatalf("ParseUDPSnmp(sample1): %v", err)
	}
	d := DiffUDPSnmp(s0, s1)
	if d.InDatagrams != 500 || d.OutDatagrams != 750 || d.InErrors != 4 || d.RcvbufErrors != 4 || d.SndbufErrors != 2 || d.MemErrors != 0 {
		t.Fatalf("unexpected diff: %+v", d)
	}
	// Saturating subtraction on wrap/reset.
	rev := DiffUDPSnmp(s1, s0)
	if rev.RcvbufErrors != 0 || rev.SndbufErrors != 0 {
		t.Fatalf("expected saturating zero diff, got %+v", rev)
	}
}

func TestParseCPUStatAndStealPct(t *testing.T) {
	// Fields: user nice system idle iowait irq softirq steal guest guest_nice
	// Total sums first 8 fields (guest/guest_nice are already accounted in user/nice).
	const stat0 = `cpu  100 10 50 800 20 5 5 10 99 0
cpu0 50 5 25 400 10 2 3 5 0 0
`
	const stat1 = `cpu  200 10 100 1550 20 5 5 110 150 0
cpu0 100 5 50 775 10 2 3 55 0 0
`
	c0, err := ParseCPUStat(strings.NewReader(stat0))
	if err != nil {
		t.Fatalf("ParseCPUStat(stat0): %v", err)
	}
	if c0.Total != 1000 || c0.Steal != 10 || c0.Busy != 180 {
		t.Fatalf("unexpected c0: %+v", c0)
	}
	c1, err := ParseCPUStat(strings.NewReader(stat1))
	if err != nil {
		t.Fatalf("ParseCPUStat(stat1): %v", err)
	}
	// Delta total = 2000 - 1000 = 1000; delta steal = 110 - 10 = 100 -> 10.0%.
	pct := StealPct(c0, c1)
	if math.Abs(pct-10.0) > 1e-9 {
		t.Fatalf("StealPct = %.6f, want 10.0", pct)
	}
}

func TestLiveProcMetricsOnLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		if _, ok := ReadUDPSnmp(); ok {
			t.Fatal("expected ReadUDPSnmp ok=false on non-Linux")
		}
		if _, ok := ReadCPUStat(); ok {
			t.Fatal("expected ReadCPUStat ok=false on non-Linux")
		}
		return
	}
	if _, ok := ReadUDPSnmp(); !ok {
		t.Fatal("ReadUDPSnmp failed on Linux")
	}
	c, ok := ReadCPUStat()
	if !ok || c.Total == 0 {
		t.Fatalf("ReadCPUStat failed on Linux: ok=%v stat=%+v", ok, c)
	}
	u, s, err := ProcessCPUTimeSplit()
	if err != nil || u < 0 || s < 0 {
		t.Fatalf("ProcessCPUTimeSplit: u=%v s=%v err=%v", u, s, err)
	}
}

func TestBBRSeed(t *testing.T) {
	if got := BBRSeed(0, true); got != 0 {
		t.Fatalf("BBRSeed(0, true) = %d, want 0", got)
	}
	if got := BBRSeed(0, false); got != 0 {
		t.Fatalf("BBRSeed(0, false) = %d, want 0", got)
	}
	c := BBRSeed(42, true)
	s := BBRSeed(42, false)
	if c == 0 || s == 0 || c == s {
		t.Fatalf("expected distinct non-zero client/server seeds, got client=%d server=%d", c, s)
	}
	// Edge case where XOR produces 0 must clamp to non-zero.
	if edge := BBRSeed(0x517cc1b727220a95, false); edge == 0 {
		t.Fatal("expected non-zero server seed when XOR cancels to 0")
	}
}
