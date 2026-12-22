// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"encoding/json"
	"math"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/aborkun/stripe-stream-lab/internal/benchio"
)

func TestAssembleResultMetrics(t *testing.T) {
	opts := splitOpts{
		rateMode:   "fifo",
		codec:      "auto",
		rtt:        100 * time.Millisecond,
		queue:      80 * time.Millisecond,
		revLoss:    -1,
		streams:    1,
		sendmmsg:   true,
		gso:        true,
		tailRepair: true,
	}
	tx := txReport{
		WallSec:     2.0,
		UserSec:     0.20,
		SysSec:      0.10,
		SentBytes:   25 << 20,
		SentPackets: 20000,
		RepairsSent: 3000,
		PTOs:        0,
		Batch: roleBatchReport{
			BatchCalls:    1000,
			BatchSyscalls: 500,
			BatchPkts:     20000,
			GSOBatches:    450,
			GSOPkts:       19000,
		},
	}
	rx := rxReport{
		WallSec:     2.0,
		UserSec:     0.40,
		SysSec:      0.12,
		RecvBytes:   20 << 20, // 20 MiB over 2.0s
		SentBytes:   1 << 20,
		SentPackets: 2000,
		Rebuilt:     2500,
	}
	link := linkReport{
		WallSec:      2.0,
		UserSec:      0.16,
		SysSec:       0.08,
		UpRxPkts:     20000,
		UpTxPkts:     16000,
		UpLossDrop:   4000,
		UpQueueDrop:  0,
		SockDrop:     2,
		QueueP50Ms:   12.5,
		QueueP95Ms:   42.0,
		QueueMaxMs:   60.0,
		LossBurstMax: 5,
	}
	snmp0 := benchio.UDPSnmp{RcvbufErrors: 10, SndbufErrors: 5, InErrors: 10}
	snmp1 := benchio.UDPSnmp{RcvbufErrors: 13, SndbufErrors: 6, InErrors: 13}
	cpu0 := benchio.CPUStat{Total: 1000, Steal: 20}
	cpu1 := benchio.CPUStat{Total: 2000, Steal: 45}

	res := assembleResult(opts, 200, 0.20, 42, 2*time.Second, tx, rx, link, snmp0, snmp1, true, cpu0, cpu1, true)

	// 20 MiB -> TX user = 200ms / 20 MiB = 10.0 ms/MiB, TX sys = 100ms / 20 = 5.0 ms/MiB.
	if math.Abs(res.TXUserCPUMsPerMiB-10.0) > 1e-6 || math.Abs(res.TXSysCPUMsPerMiB-5.0) > 1e-6 {
		t.Fatalf("TX u/s = %.3f/%.3f, want 10.0/5.0", res.TXUserCPUMsPerMiB, res.TXSysCPUMsPerMiB)
	}
	// RX user = 400ms / 20 = 20.0 ms/MiB, RX sys = 120ms / 20 = 6.0 ms/MiB.
	if math.Abs(res.RXUserCPUMsPerMiB-20.0) > 1e-6 || math.Abs(res.RXSysCPUMsPerMiB-6.0) > 1e-6 {
		t.Fatalf("RX u/s = %.3f/%.3f, want 20.0/6.0", res.RXUserCPUMsPerMiB, res.RXSysCPUMsPerMiB)
	}
	// Combined endpoint CPU excludes link emulator: (10+20)=30 user, (5+6)=11 sys.
	if math.Abs(res.UserCPUMsPerMiB-30.0) > 1e-6 || math.Abs(res.SysCPUMsPerMiB-11.0) > 1e-6 {
		t.Fatalf("Endpoint u/s = %.3f/%.3f, want 30.0/11.0", res.UserCPUMsPerMiB, res.SysCPUMsPerMiB)
	}
	// Link CPU tracked independently: (160+80)/20 = 12.0 ms/MiB.
	if math.Abs(res.LinkCPUMsPerMiB-12.0) > 1e-6 {
		t.Fatalf("Link CPU = %.3f, want 12.0", res.LinkCPUMsPerMiB)
	}
	if res.UDPRcvbufErrors != 3 || res.UDPSndbufErrors != 1 || res.UDPInErrors != 3 {
		t.Fatalf("UDP SNMP deltas = rcv:%d snd:%d in:%d, want 3/1/3", res.UDPRcvbufErrors, res.UDPSndbufErrors, res.UDPInErrors)
	}
	if math.Abs(res.CPUStealPct-2.5) > 1e-6 {
		t.Fatalf("CPUStealPct = %.4f, want 2.5", res.CPUStealPct)
	}
	if res.GSOPkts != 19000 || math.Abs(res.PktsPerSyscall-40.0) > 1e-6 {
		t.Fatalf("GSO=%d PktsPerSyscall=%.2f, want 19000 and 40.0", res.GSOPkts, res.PktsPerSyscall)
	}
	if res.LinkSockDrop != 2 || res.LinkQueueP50Ms != 12.5 || res.LinkQueueP95Ms != 42.0 || res.LinkQueueMaxMs != 60.0 || res.LinkLossBurstMax != 5 {
		t.Fatalf("unexpected v2 link telemetry: sockDrop=%d q=%.1f/%.1f/%.1f burst=%d",
			res.LinkSockDrop, res.LinkQueueP50Ms, res.LinkQueueP95Ms, res.LinkQueueMaxMs, res.LinkLossBurstMax)
	}
}

func TestSplitbenchThreeProcessUDP(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not in PATH")
	}
	bin := filepath.Join(t.TempDir(), "splitbench")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build splitbench failed: %v\n%s", err, string(out))
	}

	cmd := exec.Command(
		bin,
		"-rate", "100",
		"-loss", "0.10",
		"-rtt", "40ms",
		"-queue", "60ms",
		"-seed", "42",
		"-warmup", "400ms",
		"-dur", "800ms",
		"-gso=true",
		"-fwd-owd=true",
		"-json",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("splitbench failed: %v\n%s", err, string(out))
	}

	var res splitResult
	if err := json.Unmarshal(out, &res); err != nil {
		t.Fatalf("unmarshal splitbench json: %v\nraw:\n%s", err, string(out))
	}
	if !res.RecvClockOWD || !res.UseFwdOWD || res.FwdQueueSamples == 0 || res.RecvRateMbps <= 0 {
		t.Fatalf("expected splitbench fwd-owd telemetry: recvClock=%v useFwd=%v samples=%d recvRate=%.2f",
			res.RecvClockOWD, res.UseFwdOWD, res.FwdQueueSamples, res.RecvRateMbps)
	}
	if res.Mode != "split" {
		t.Fatalf("mode = %q, want split", res.Mode)
	}
	if res.Seed != 42 {
		t.Fatalf("seed = %d, want 42", res.Seed)
	}
	if res.GoodputMbps <= 0 {
		t.Fatalf("expected positive goodput_mbps, got %.2f", res.GoodputMbps)
	}
	if res.TXDurationSec <= 0 || res.RXDurationSec <= 0 || res.LinkDurationSec <= 0 {
		t.Fatalf("expected positive monotonic role durations, got tx=%.3f rx=%.3f link=%.3f",
			res.TXDurationSec, res.RXDurationSec, res.LinkDurationSec)
	}
	if res.TXUserCPUMsPerMiB+res.TXSysCPUMsPerMiB <= 0 {
		t.Fatalf("expected positive TX CPU ms/MiB, got u=%.3f s=%.3f", res.TXUserCPUMsPerMiB, res.TXSysCPUMsPerMiB)
	}
	if res.RXUserCPUMsPerMiB+res.RXSysCPUMsPerMiB <= 0 {
		t.Fatalf("expected positive RX CPU ms/MiB, got u=%.3f s=%.3f", res.RXUserCPUMsPerMiB, res.RXSysCPUMsPerMiB)
	}
	if runtime.GOOS == "linux" {
		if !res.SysMetricsAvailable {
			t.Fatal("expected sys_metrics_available=true on Linux")
		}
		if (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64") && res.GSOPkts <= 0 {
			t.Fatalf("expected gso_pkts > 0 on Linux loopback with -gso=true, got %d (fallbacks=%d)", res.GSOPkts, res.GSOFallbacks)
		}
	}
}
