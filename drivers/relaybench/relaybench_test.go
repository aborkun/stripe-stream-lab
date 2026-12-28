// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AFK-in-RL/tsubasa/relay"
)

var osStat = os.Stat

var requiredV2Keys = []string{
	// Section A: Comparison conditions (v2.2, 56 fields).
	"schema_version", "layer", "backend", "workload", "direction", "transport",
	"max_wire", "paths_requested", "path_mode", "streams_requested", "no_tail_repair",
	"client_fec", "server_fec", "fec_harq",
	"client_reorder", "server_reorder", "client_cc", "server_cc",
	"rate_mode", "loss_order", "up_rate_mbps", "down_rate_mbps",
	"up_delay_ms", "down_delay_ms", "up_jitter_ms", "down_jitter_ms",
	"up_loss_pct", "down_loss_pct", "up_loss_corr", "down_loss_corr",
	"queue_depth_ms", "burst_bytes", "up_mtu", "down_mtu",
	"path_skew", "route_skew", "schedule", "schedule_clock_anchor",
	"target_bytes", "duration_target_s",
	"bg_dl", "bg_target_bytes", "short_bytes", "short_interval_ms",
	"bursts", "burst_pause_ms", "lead_bytes", "lead_gap_ms",
	"dgram_bytes", "dgram_count", "dgram_interval_ms", "dgram_class", "dgram_lead_ms",
	"handshake_runs",
	"gomaxprocs", "profile_enabled",

	// Section B: Identity, provenance, and status.
	"seed", "repeat", "arm", "upstream_sha", "upstream_version",
	"driver_sha", "driver_content_sha", "netem_version", "netem_content_sha",
	"go_version", "patch_sha", "build_tags",
	"status", "fail_stage", "error", "streams_available", "datagrams_available",
	"paths_active", "path_stats", "emulator_stats", "route_stats",

	// Section C: Core & supplementary runtime observations.
	"app_bytes", "bytes_verified", "handshake_ms", "ttfb_ms", "transfer_ms",
	"duration_s", "goodput_mbps",
	"link_up_pkts", "link_up_bytes", "link_down_pkts", "link_down_bytes",
	"wire_overhead_ipv4",
	"loss_drop_up", "loss_drop_down", "queue_drop_up", "queue_drop_down",
	"mtu_drop_up", "mtu_drop_down",
	"sock_drop_up", "sock_drop_down",
	"user_cpu_ms_per_mib", "sys_cpu_ms_per_mib", "cpu_scope",
	"effective_max_wire", "client_min_rtt_ms",
	"gomaxprocs_after_start", "gomaxprocs_drifted", "client_so_rcvbuf_bytes",
	"pq_secured", "fec_delivered", "fec_recovered",

	// Section D: Optional workload metrics (must be null when unused).
	"dl_app_bytes", "ul_app_bytes", "dl_goodput_mbps", "ul_goodput_mbps",
	"short_scheduled", "short_started", "short_total", "short_ok",
	"short_skipped", "short_failed", "short_p50_ms", "short_p99_ms",
	"page_body_ms",
	"dgram_sent", "dgram_recv", "dgram_loss_pct",
	"dgram_p95_ms", "dgram_p99_ms", "dgram_p999_ms",
	"dgram_echo_bytes", "bg_app_bytes", "bg_goodput_mbps", "bg_ttfb_ms", "bg_transfer_ms",
	"hs_p50_ms", "hs_p95_ms", "hs_max_ms", "hs_ok", "pq_secured_ok",
}

func parseSingleJSONLine(t *testing.T, raw string) (Result, map[string]any) {
	t.Helper()
	if !strings.HasSuffix(raw, "\n") {
		t.Fatalf("expected trailing newline in JSON output, got %q", raw)
	}
	trimmed := strings.TrimSuffix(raw, "\n")
	if strings.Contains(trimmed, "\n") {
		t.Fatalf("expected strictly 1 JSON line, got multiple lines:\n%s", raw)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
		t.Fatalf("invalid JSON line: %v\nraw: %s", err, trimmed)
	}
	for _, k := range requiredV2Keys {
		if _, ok := m[k]; !ok {
			t.Errorf("missing required JSON v2 key %q", k)
		}
	}
	var res Result
	if err := json.Unmarshal([]byte(trimmed), &res); err != nil {
		t.Fatalf("unmarshal Result: %v", err)
	}
	return res, m
}

func TestPatternVerifierDetectsCorruption(t *testing.T) {
	const (
		seed     uint64 = 1234567
		streamID uint64 = 9
		totalLen        = 10003
	)
	buf := make([]byte, totalLen)
	fillPattern(buf, seed, streamID, 0)

	// Verify with irregular chunk sizes to exercise unaligned offset handling.
	v := newPatternVerifier(seed, streamID)
	chunkSizes := []int{1, 3, 5, 7, 13, 257, 4099, 5618}
	off := 0
	for _, cs := range chunkSizes {
		end := min(off+cs, len(buf))
		if !v.Verify(buf[off:end]) {
			t.Fatalf("clean stream failed verification at off=%d (badOff=%d)", off, v.BadOffset())
		}
		off = end
	}
	if !v.OK() || v.Bytes() != totalLen {
		t.Fatalf("unexpected clean verifier state: ok=%v bytes=%d", v.OK(), v.Bytes())
	}

	// Flip a single bit at offset 5003 and verify exact detection.
	buf[5003] ^= 0x04
	vBad := newPatternVerifier(seed, streamID)
	if vBad.Verify(buf) {
		t.Fatal("verifier missed single-bit corruption")
	}
	if vBad.OK() || vBad.BadOffset() != 5003 {
		t.Fatalf("got ok=%v badOff=%d, want ok=false badOff=5003", vBad.OK(), vBad.BadOffset())
	}

	// Verify QUIC Fixed Bit (0x40) separation between non-quic and quic magics.
	if (dgramMagicNonQUIC>>24)&0x40 != 0 {
		t.Fatalf("dgramMagicNonQUIC byte 0 (0x%02x) must have QUIC bit 6 (0x40) clear", dgramMagicNonQUIC>>24)
	}
	if (dgramMagicQUIC>>24)&0x40 == 0 {
		t.Fatalf("dgramMagicQUIC byte 0 (0x%02x) must have QUIC bit 6 (0x40) set", dgramMagicQUIC>>24)
	}

	// Datagram round-trip + payload corruption + cross-class magic rejection check.
	const wantNs int64 = 999999
	lookup := func(seq uint64) (int64, bool) {
		if seq == 42 {
			return wantNs, true
		}
		return 0, false
	}
	pkt := make([]byte, 256)
	encodeDatagram(pkt, dgramMagicNonQUIC, seed, 42, wantNs)
	if pkt[0]&0x40 != 0 {
		t.Fatalf("non-quic encoded byte 0 = 0x%02x has bit 6 set", pkt[0])
	}
	seq, ns, ok := verifyDatagram(pkt, dgramMagicNonQUIC, 256, seed, lookup)
	if !ok || seq != 42 || ns != wantNs {
		t.Fatalf("clean non-quic datagram failed: ok=%v seq=%d ns=%d", ok, seq, ns)
	}
	if _, _, ok := verifyDatagram(pkt, dgramMagicQUIC, 256, seed, lookup); ok {
		t.Fatal("verifyDatagram accepted non-quic magic under quic class")
	}
	pkt[100] ^= 0x80
	if _, _, ok := verifyDatagram(pkt, dgramMagicNonQUIC, 256, seed, lookup); ok {
		t.Fatal("verifyDatagram missed payload corruption")
	}
}

func TestDatagramDetectsTimestampFlip(t *testing.T) {
	const (
		seed   uint64 = 98765
		seq    uint64 = 7
		sendNs int64  = 1234567890123
	)
	sentAtNS := map[uint64]int64{seq: sendNs}
	lookup := func(s uint64) (int64, bool) {
		ns, ok := sentAtNS[s]
		return ns, ok
	}

	orig := make([]byte, 128)
	encodeDatagram(orig, dgramMagicNonQUIC, seed, seq, sendNs)

	if gotSeq, gotNs, ok := verifyDatagram(orig, dgramMagicNonQUIC, len(orig), seed, lookup); !ok || gotSeq != seq || gotNs != sendNs {
		t.Fatalf("expected clean datagram to pass: ok=%v seq=%d ns=%d", ok, gotSeq, gotNs)
	}

	// Flip every single bit in the echoed sendMonoNs timestamp [12:20]; every flip must be rejected.
	for byteIdx := 12; byteIdx < 20; byteIdx++ {
		for bit := range 8 {
			corrupted := append([]byte(nil), orig...)
			corrupted[byteIdx] ^= byte(1 << bit)
			if _, _, ok := verifyDatagram(corrupted, dgramMagicNonQUIC, len(corrupted), seed, lookup); ok {
				t.Fatalf("verifyDatagram accepted timestamp bit flip at byte %d bit %d", byteIdx, bit)
			}
		}
	}

	// Missing lookup callback or unknown sequence number must also be rejected.
	if _, _, ok := verifyDatagram(orig, dgramMagicNonQUIC, len(orig), seed, nil); ok {
		t.Fatal("verifyDatagram accepted nil lookupSendNs")
	}
	if _, _, ok := verifyDatagram(orig, dgramMagicNonQUIC, len(orig), seed, func(uint64) (int64, bool) { return 0, false }); ok {
		t.Fatal("verifyDatagram accepted unknown seq")
	}
}

func TestEffectiveConfigEchoDistinguishesCases(t *testing.T) {
	// Case 1: 150x500 vs 75x1000 datagrams share target_bytes=75000 but must
	// echo distinct dgram_count and dgram_bytes.
	c1 := DefaultConfig()
	c1.Workload = "datagram"
	c1.DgramCount = 150
	c1.DgramBytes = 500
	c1.DgramInterval = 20 * time.Millisecond
	c1.BgDL = false
	if _, _, err := c1.normalizeAndValidate(); err != nil {
		t.Fatalf("normalize c1: %v", err)
	}
	r1 := newBaseResult(c1)

	c2 := c1
	c2.DgramCount = 75
	c2.DgramBytes = 1000
	if _, _, err := c2.normalizeAndValidate(); err != nil {
		t.Fatalf("normalize c2: %v", err)
	}
	r2 := newBaseResult(c2)

	if r1.TargetBytes != 75000 || r2.TargetBytes != 75000 {
		t.Fatalf("expected equal target_bytes 75000, got %d vs %d", r1.TargetBytes, r2.TargetBytes)
	}
	if r1.DgramCount != 150 || r1.DgramBytes != 500 || r2.DgramCount != 75 || r2.DgramBytes != 1000 {
		t.Fatalf("dgram dimensions not echoed accurately: r1=(%d,%d) r2=(%d,%d)",
			r1.DgramCount, r1.DgramBytes, r2.DgramCount, r2.DgramBytes)
	}
	if r1.DgramClass != "non-quic" {
		t.Fatalf("expected default dgram_class=non-quic, got %q", r1.DgramClass)
	}

	// Case 2: toggling bg_dl, dgram_class, dgram_lead, bg_target_bytes must echo accurately.
	c3 := c1
	c3.BgDL = true
	c3.DgramClass = "quic"
	c3.DgramLead = 400 * time.Millisecond
	c3.Bytes = 307200
	if _, _, err := c3.normalizeAndValidate(); err != nil {
		t.Fatalf("normalize c3: %v", err)
	}
	r3 := newBaseResult(c3)
	if r1.BgDL || !r3.BgDL || r3.DgramClass != "quic" || r3.DgramLeadMs != 400 || r3.BgTargetBytes != 307200 {
		t.Fatalf("datagram extended echo mismatch: r3=(bg=%v class=%q lead=%.1f bgTarget=%d)",
			r3.BgDL, r3.DgramClass, r3.DgramLeadMs, r3.BgTargetBytes)
	}

	// Case 3: link/relay/workload parameters (including split client/server FEC/CC/Reorder) echo accurately.
	c4 := DefaultConfig()
	c4.Workload = "repeat_burst"
	c4.Bursts = 4
	c4.BurstPause = 600 * time.Millisecond
	c4.LeadBytes = 60
	c4.LeadGap = 4 * time.Millisecond
	c4.QueueDepthMs = 120
	c4.RateMode = "policer"
	c4.BurstBytes = 32768
	c4.UpJitterMs = 2.5
	c4.DownJitterMs = 3.5
	c4.UpLossCorr = 0.25
	c4.DownLossCorr = 0.4
	c4.PathSkew = "0,15"
	c4.RouteSkew = "fixed"
	c4.UpMTU = 1380
	c4.DownMTU = 1320
	c4.Schedule = "2s:down-loss=0.1"
	c4.NoTailRepair = true
	c4.FEC = true
	c4.ServerFEC = boolPtr(false)
	c4.FECHARQ = false
	c4.ClientReorder = boolPtr(true)
	c4.ServerCC = boolPtr(true)
	if _, _, err := c4.normalizeAndValidate(); err != nil {
		t.Fatalf("normalize c4: %v", err)
	}
	r4 := newBaseResult(c4)
	if r4.Bursts != 4 || r4.BurstPauseMs != 600 || r4.LeadBytes != 60 || r4.LeadGapMs != 4 ||
		r4.QueueDepthMs != 120 || r4.BurstBytes != 32768 ||
		r4.UpJitterMs != 2.5 || r4.DownJitterMs != 3.5 || r4.UpLossCorr != 0.25 || r4.DownLossCorr != 0.4 ||
		r4.PathSkew != "0,15" || r4.RouteSkew != "fixed" || r4.UpMTU != 1380 || r4.DownMTU != 1320 ||
		r4.Schedule != "2s:down-loss=0.1" || !r4.NoTailRepair ||
		!r4.ClientFEC || r4.ServerFEC || r4.FECHARQ ||
		!r4.ClientReorder || r4.ServerReorder || r4.ClientCC || !r4.ServerCC {
		t.Fatalf("effective config echo mismatch: %+v", r4)
	}
	// Non-applicable workload knobs remain zero on repeat_burst.
	if r4.BgDL || r4.BgTargetBytes != 0 || r4.ShortBytes != 0 || r4.ShortIntervalMs != 0 ||
		r4.DgramBytes != 0 || r4.DgramCount != 0 || r4.DgramIntervalMs != 0 || r4.DgramClass != "" ||
		r4.DgramLeadMs != 0 || r4.HandshakeRuns != 0 {
		t.Fatalf("unexpected non-zero unrelated workload fields on repeat_burst: %+v", r4)
	}
	// When both client and server FEC are false, effective fec_harq normalizes to false.
	c5 := DefaultConfig()
	if _, _, err := c5.normalizeAndValidate(); err != nil {
		t.Fatalf("normalize c5: %v", err)
	}
	r5 := newBaseResult(c5)
	if r5.ClientFEC || r5.ServerFEC || r5.FECHARQ {
		t.Fatalf("expected fec_harq normalized false when FEC off, got client=%v server=%v harq=%v",
			r5.ClientFEC, r5.ServerFEC, r5.FECHARQ)
	}
}

func TestSmallDLByteVerifiedAndSchemaV2(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"-workload", "small_dl",
		"-seed", "42",
		"-repeat", "1",
		"-arm", "baseline",
		"-json",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("runCLI exit=%d stderr=%q stdout=%q", code, stderr.String(), stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr output: %q", stderr.String())
	}

	res, m := parseSingleJSONLine(t, stdout.String())
	if res.Status != "ok" || res.FailStage != "" || res.Error != "" {
		t.Fatalf("unexpected status: status=%q stage=%q err=%q", res.Status, res.FailStage, res.Error)
	}
	if res.SchemaVersion != 2 || res.Layer != "relay-udp" || res.Backend != "netem-udp" {
		t.Fatalf("unexpected header: schema=%d layer=%q backend=%q", res.SchemaVersion, res.Layer, res.Backend)
	}
	if res.Seed != 42 || res.Repeat != 1 || res.Arm != "baseline" {
		t.Fatalf("identity mismatch: seed=%d repeat=%d arm=%q", res.Seed, res.Repeat, res.Arm)
	}
	if res.Workload != "small_dl" || res.Direction != "down" || res.Transport != "udp" {
		t.Fatalf("workload mismatch: %q dir=%q transport=%q", res.Workload, res.Direction, res.Transport)
	}
	if !res.StreamsAvailable || !res.DatagramsAvailable {
		t.Fatalf("expected streams & datagrams available, got streams=%v dgrams=%v", res.StreamsAvailable, res.DatagramsAvailable)
	}
	if res.AppBytes != defaultSmallDLBytes || !res.BytesVerified {
		t.Fatalf("expected %d verified bytes, got %d verified=%v", defaultSmallDLBytes, res.AppBytes, res.BytesVerified)
	}
	if res.PathsActive < 1 || len(res.PathStats) < 1 {
		t.Fatalf("expected >=1 active path, got active=%d stats=%v", res.PathsActive, res.PathStats)
	}
	if len(res.EmulatorStats) != 1 || res.EmulatorStats[0].UpPkts == 0 || res.EmulatorStats[0].DownPkts == 0 {
		t.Fatalf("expected 1 active emulator stat in workload window, got %+v", res.EmulatorStats)
	}
	if len(res.RouteStats) != 1 || res.RouteStats[0].UpPkts == 0 || res.RouteStats[0].DownPkts == 0 {
		t.Fatalf("expected 1 active route stat in workload window, got %+v", res.RouteStats)
	}
	if res.HandshakeMs <= 0 || res.TransferMs <= 0 || res.GoodputMbps <= 0 {
		t.Fatalf("expected positive timings/goodput: hs=%.3f ttfb=%.3f xfer=%.3f gp=%.3f",
			res.HandshakeMs, res.TTFBMs, res.TransferMs, res.GoodputMbps)
	}
	if res.LinkUpPkts == 0 || res.LinkDownPkts == 0 || res.LinkDownBytes < uint64(defaultSmallDLBytes) {
		t.Fatalf("unexpected link counters: up=(%d,%d) down=(%d,%d)",
			res.LinkUpPkts, res.LinkUpBytes, res.LinkDownPkts, res.LinkDownBytes)
	}
	wantOverhead := computeWireOverheadIPv4(res.LinkUpPkts, res.LinkUpBytes, res.LinkDownPkts, res.LinkDownBytes, res.AppBytes)
	if math.Abs(res.WireOverheadIPv4-wantOverhead) > 1e-4 {
		t.Fatalf("wire_overhead_ipv4=%.6f does not match formula %.6f", res.WireOverheadIPv4, wantOverhead)
	}
	if res.CPUScope != "single_proc_with_netem" {
		t.Fatalf("unexpected cpu_scope %q", res.CPUScope)
	}
	if res.GOMAXPROCSAfterStart == nil || *res.GOMAXPROCSAfterStart <= 0 {
		t.Fatalf("expected non-nil gomaxprocs_after_start, got %v", res.GOMAXPROCSAfterStart)
	}
	if res.PQSecured == nil || res.FECDelivered == nil || res.FECRecovered == nil {
		t.Fatalf("expected non-nil pq_secured/fec_delivered/fec_recovered after handshake")
	}
	if runtime.GOOS == "linux" {
		if res.ClientSORcvBufBytes == nil || *res.ClientSORcvBufBytes <= 0 {
			t.Fatalf("expected positive client_so_rcvbuf_bytes on linux, got %v", res.ClientSORcvBufBytes)
		}
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		if res.UserCPUMsPerMiB == nil || res.SysCPUMsPerMiB == nil {
			t.Fatalf("expected non-nil CPU metrics on %s, got user=%v sys=%v", runtime.GOOS, res.UserCPUMsPerMiB, res.SysCPUMsPerMiB)
		}
	}

	// Optional workload metrics MUST serialize as JSON null when unused.
	for _, optKey := range []string{
		"dl_app_bytes", "ul_app_bytes", "dl_goodput_mbps", "ul_goodput_mbps",
		"short_scheduled", "short_started", "short_total", "short_ok",
		"short_skipped", "short_failed", "short_p50_ms", "short_p99_ms",
		"page_body_ms",
		"dgram_sent", "dgram_recv", "dgram_loss_pct",
		"dgram_p95_ms", "dgram_p99_ms", "dgram_p999_ms",
		"dgram_echo_bytes", "bg_app_bytes", "bg_goodput_mbps", "bg_ttfb_ms", "bg_transfer_ms",
		"hs_p50_ms", "hs_p95_ms", "hs_max_ms", "hs_ok", "pq_secured_ok",
	} {
		if m[optKey] != nil {
			t.Errorf("optional field %q = %v, want JSON null", optKey, m[optKey])
		}
	}
}

func TestStreamsFalseNegativeControl(t *testing.T) {
	t.Run("stream_workload_refused", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{
			"-workload", "small_dl",
			"-streams=false",
			"-seed", "77",
			"-json",
		}, &stdout, &stderr)
		if code == 0 {
			t.Fatalf("expected non-zero exit when -streams=false, got 0; stdout=%s", stdout.String())
		}
		res, _ := parseSingleJSONLine(t, stdout.String())
		if res.Status != "error" || res.FailStage != "capability" {
			t.Fatalf("want status=error fail_stage=capability, got status=%q stage=%q err=%q",
				res.Status, res.FailStage, res.Error)
		}
		if res.StreamsRequested {
			t.Fatal("expected streams_requested=false")
		}
		if res.StreamsAvailable {
			t.Fatal("expected streams_available=false when server disabled streams")
		}
		if res.BytesVerified || res.AppBytes != 0 {
			t.Fatalf("expected 0 unverified bytes, got bytes=%d verified=%v", res.AppBytes, res.BytesVerified)
		}
		if res.Seed != 77 {
			t.Fatalf("seed echo mismatch: got %d want 77", res.Seed)
		}
	})

	t.Run("datagram_workload_refused", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{
			"-workload", "datagram",
			"-streams=false",
			"-seed", "78",
			"-json",
		}, &stdout, &stderr)
		if code == 0 {
			t.Fatalf("expected non-zero exit for datagram with -streams=false, got 0")
		}
		res, _ := parseSingleJSONLine(t, stdout.String())
		if res.Status != "error" || res.FailStage != "capability" || res.DatagramsAvailable {
			t.Fatalf("want capability refusal, got status=%q stage=%q dgramAvail=%v err=%q",
				res.Status, res.FailStage, res.DatagramsAvailable, res.Error)
		}
	})

	t.Run("handshake_workload_refused", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{
			"-workload", "handshake",
			"-handshake-runs", "2",
			"-streams=false",
			"-seed", "79",
			"-json",
		}, &stdout, &stderr)
		if code == 0 {
			t.Fatalf("expected non-zero exit for handshake with -streams=false, got 0")
		}
		res, _ := parseSingleJSONLine(t, stdout.String())
		if res.Status != "error" || res.FailStage != "capability" || res.StreamsAvailable {
			t.Fatalf("want capability refusal, got status=%q stage=%q streamsAvail=%v err=%q",
				res.Status, res.FailStage, res.StreamsAvailable, res.Error)
		}
	})
}

func TestBulkDLAndBulkUL(t *testing.T) {
	t.Run("bulk_dl_bytes", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Workload = "bulk_dl"
		cfg.Seed = 101
		cfg.Bytes = 512 << 10
		res := Run(context.Background(), cfg)
		if res.Status != "ok" || !res.BytesVerified || res.AppBytes != 512<<10 {
			t.Fatalf("bulk_dl failed: status=%q stage=%q err=%q bytes=%d verified=%v",
				res.Status, res.FailStage, res.Error, res.AppBytes, res.BytesVerified)
		}
	})

	t.Run("bulk_dl_duration", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Workload = "bulk_dl"
		cfg.Seed = 102
		cfg.Duration = 400 * time.Millisecond
		cfg.DownRateMbps = 40
		res := Run(context.Background(), cfg)
		if res.Status != "ok" || !res.BytesVerified || res.AppBytes <= 0 {
			t.Fatalf("bulk_dl duration failed: status=%q stage=%q err=%q bytes=%d verified=%v",
				res.Status, res.FailStage, res.Error, res.AppBytes, res.BytesVerified)
		}
		if res.TargetBytes != 0 || res.DurationTargetS <= 0 {
			t.Fatalf("expected duration-driven targets, got bytes=%d dur=%.3f", res.TargetBytes, res.DurationTargetS)
		}
	})

	t.Run("bulk_ul_bytes", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Workload = "bulk_ul"
		cfg.Seed = 103
		cfg.Bytes = 512 << 10
		res := Run(context.Background(), cfg)
		if res.Status != "ok" || !res.BytesVerified || res.AppBytes != 512<<10 || res.Direction != "up" {
			t.Fatalf("bulk_ul bytes failed: status=%q stage=%q err=%q dir=%q bytes=%d verified=%v",
				res.Status, res.FailStage, res.Error, res.Direction, res.AppBytes, res.BytesVerified)
		}
	})

	t.Run("bulk_ul_duration", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Workload = "bulk_ul"
		cfg.Seed = 104
		cfg.Duration = 400 * time.Millisecond
		cfg.UpRateMbps = 40
		res := Run(context.Background(), cfg)
		if res.Status != "ok" || !res.BytesVerified || res.AppBytes <= 0 || res.Direction != "up" {
			t.Fatalf("bulk_ul duration failed: status=%q stage=%q err=%q bytes=%d verified=%v",
				res.Status, res.FailStage, res.Error, res.AppBytes, res.BytesVerified)
		}
	})
}

func TestBidiBulkAndOptionalShort(t *testing.T) {
	t.Run("pure_bidi_bulk", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{
			"-workload", "bidi_bulk",
			"-seed", "151",
			"-duration", "600ms",
			"-down-rate-mbps", "80",
			"-up-rate-mbps", "80",
			"-up-delay-ms", "5",
			"-down-delay-ms", "5",
			"-json",
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("bidi_bulk failed exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
		}
		res, m := parseSingleJSONLine(t, stdout.String())
		if res.Status != "ok" || !res.BytesVerified || res.Direction != "bidir" {
			t.Fatalf("bidi_bulk bad status: status=%q verified=%v dir=%q err=%q",
				res.Status, res.BytesVerified, res.Direction, res.Error)
		}
		if res.DLAppBytes == nil || *res.DLAppBytes <= 0 || res.ULAppBytes == nil || *res.ULAppBytes <= 0 {
			t.Fatalf("expected positive dl/ul app bytes, got dl=%v ul=%v", res.DLAppBytes, res.ULAppBytes)
		}
		if res.DLGoodputMbps == nil || *res.DLGoodputMbps <= 0 || res.ULGoodputMbps == nil || *res.ULGoodputMbps <= 0 {
			t.Fatalf("expected positive dl/ul goodput, got dl=%v ul=%v", res.DLGoodputMbps, res.ULGoodputMbps)
		}
		if res.AppBytes != *res.DLAppBytes+*res.ULAppBytes {
			t.Fatalf("app_bytes=%d != dl(%d)+ul(%d)", res.AppBytes, *res.DLAppBytes, *res.ULAppBytes)
		}
		if res.ShortBytes != 0 || res.ShortIntervalMs != 0 {
			t.Fatalf("expected zero short config on pure bidi_bulk, got bytes=%d interval=%.3f", res.ShortBytes, res.ShortIntervalMs)
		}
		for _, k := range []string{"short_scheduled", "short_started", "short_ok", "short_p50_ms", "short_p99_ms"} {
			if m[k] != nil {
				t.Errorf("field %q should be null on pure bidi_bulk, got %v", k, m[k])
			}
		}
	})

	t.Run("bidi_bulk_with_short", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{
			"-workload", "bidi_bulk",
			"-seed", "152",
			"-duration", "700ms",
			"-down-rate-mbps", "80",
			"-up-rate-mbps", "80",
			"-up-delay-ms", "5",
			"-down-delay-ms", "5",
			"-short-bytes", "8192",
			"-short-interval", "200ms",
			"-json",
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("bidi_bulk+short failed exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
		}
		res, _ := parseSingleJSONLine(t, stdout.String())
		if res.Status != "ok" || !res.BytesVerified {
			t.Fatalf("bidi_bulk+short bad result: status=%q stage=%q err=%q", res.Status, res.FailStage, res.Error)
		}
		if res.ShortBytes != 8192 || res.ShortIntervalMs != 200 {
			t.Fatalf("short config echo mismatch: bytes=%d interval=%.3f", res.ShortBytes, res.ShortIntervalMs)
		}
		if res.ShortOK == nil || *res.ShortOK < 1 || res.ShortFailed == nil || *res.ShortFailed != 0 {
			t.Fatalf("expected >=1 short_ok and 0 short_failed, got ok=%v fail=%v", res.ShortOK, res.ShortFailed)
		}
		if res.ShortP50Ms == nil || res.ShortP99Ms == nil {
			t.Fatalf("expected non-nil short percentiles in bidi_bulk+short")
		}
		if res.DLAppBytes == nil || *res.DLAppBytes <= 0 || res.ULAppBytes == nil || *res.ULAppBytes <= 0 {
			t.Fatalf("expected positive dl/ul bytes in bidi_bulk+short")
		}
	})
}

func TestBulkPlusShort(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"-workload", "bulk_plus_short",
		"-seed", "201",
		"-duration", "1200ms",
		"-down-rate-mbps", "40",
		"-short-bytes", "16384",
		"-short-interval", "150ms",
		"-json",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("bulk_plus_short failed exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	res, m := parseSingleJSONLine(t, stdout.String())
	if res.Status != "ok" || !res.BytesVerified || res.AppBytes <= 0 {
		t.Fatalf("bulk_plus_short bad result: status=%q verified=%v bytes=%d err=%q",
			res.Status, res.BytesVerified, res.AppBytes, res.Error)
	}
	if res.ShortBytes != 16384 || res.ShortIntervalMs != 150 {
		t.Fatalf("short config echo mismatch: bytes=%d interval=%.3f", res.ShortBytes, res.ShortIntervalMs)
	}
	// Fixed half-open window [0, 1200ms - 75ms) at 150ms interval schedules at most 8 requests (0..1050ms).
	if res.ShortScheduled == nil || res.ShortStarted == nil || res.ShortTotal == nil ||
		res.ShortOK == nil || res.ShortSkipped == nil || res.ShortFailed == nil {
		t.Fatalf("expected all short_* counters non-nil: sched=%v start=%v total=%v ok=%v skip=%v fail=%v",
			res.ShortScheduled, res.ShortStarted, res.ShortTotal, res.ShortOK, res.ShortSkipped, res.ShortFailed)
	}
	if *res.ShortScheduled > 8 || *res.ShortScheduled < 2 {
		t.Fatalf("unexpected short_scheduled=%d for [0, 1125ms) @ 150ms", *res.ShortScheduled)
	}
	if *res.ShortTotal != *res.ShortStarted {
		t.Fatalf("short_total=%d != short_started=%d", *res.ShortTotal, *res.ShortStarted)
	}
	if *res.ShortScheduled != *res.ShortStarted+*res.ShortSkipped {
		t.Fatalf("short_scheduled=%d != started(%d) + skipped(%d)", *res.ShortScheduled, *res.ShortStarted, *res.ShortSkipped)
	}
	if *res.ShortFailed != 0 || *res.ShortOK != *res.ShortStarted {
		t.Fatalf("expected 0 failed and ok==started, got ok=%d failed=%d started=%d",
			*res.ShortOK, *res.ShortFailed, *res.ShortStarted)
	}
	if res.ShortP50Ms == nil || res.ShortP99Ms == nil || *res.ShortP99Ms < *res.ShortP50Ms {
		t.Fatalf("invalid short percentiles: p50=%v p99=%v", res.ShortP50Ms, res.ShortP99Ms)
	}
	for _, k := range []string{
		"dl_app_bytes", "ul_app_bytes", "dl_goodput_mbps", "ul_goodput_mbps",
		"page_body_ms",
		"dgram_sent", "dgram_recv", "dgram_loss_pct",
		"dgram_p95_ms", "dgram_p99_ms", "dgram_p999_ms",
		"dgram_echo_bytes", "bg_app_bytes", "bg_goodput_mbps", "bg_ttfb_ms", "bg_transfer_ms",
		"hs_p50_ms", "hs_p95_ms", "hs_max_ms", "hs_ok", "pq_secured_ok",
	} {
		if m[k] != nil {
			t.Errorf("unused field %q should be null in bulk_plus_short, got %v", k, m[k])
		}
	}
}

func TestBulkPlusShortPropagatesShortFailure(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Workload = "bulk_plus_short"
	cfg.Seed = 202
	cfg.Duration = 900 * time.Millisecond
	cfg.DownRateMbps = 40
	cfg.ShortBytes = 8192
	cfg.ShortInterval = 150 * time.Millisecond

	var calls atomic.Int32
	opts := runOptions{
		shortExecOverride: func(next streamExecFunc) streamExecFunc {
			return func(ctx context.Context, cli *relay.Client, targetAddr string, seed, streamID uint64, targetBytes int64, targetDur time.Duration) (downloadOutcome, error) {
				if calls.Add(1) == 2 {
					return downloadOutcome{}, failAt("transfer", errors.New("injected short stream reset"))
				}
				return next(ctx, cli, targetAddr, seed, streamID, targetBytes, targetDur)
			}
		},
	}

	res, _ := runWithOptions(context.Background(), cfg, opts)
	if res.Status != "error" {
		t.Fatalf("partial short failure must not report ok; got status=%q stage=%q err=%q", res.Status, res.FailStage, res.Error)
	}
	if res.FailStage != "transfer" || !strings.Contains(res.Error, "injected short stream reset") {
		t.Fatalf("expected transfer error from failed short stream, got stage=%q err=%q", res.FailStage, res.Error)
	}
	if res.BytesVerified {
		t.Fatal("bytes_verified must be false when a short request fails")
	}
	if res.ShortStarted == nil || res.ShortOK == nil || res.ShortFailed == nil || res.ShortScheduled == nil || res.ShortSkipped == nil {
		t.Fatalf("expected short counters populated on failure")
	}
	if *res.ShortOK < 1 || *res.ShortFailed != 1 {
		t.Fatalf("expected >=1 short_ok and 1 short_failed, got ok=%d failed=%d started=%d",
			*res.ShortOK, *res.ShortFailed, *res.ShortStarted)
	}
	if *res.ShortStarted != *res.ShortOK+*res.ShortFailed {
		t.Fatalf("short_started=%d != ok(%d) + failed(%d)", *res.ShortStarted, *res.ShortOK, *res.ShortFailed)
	}
	if *res.ShortScheduled != *res.ShortStarted+*res.ShortSkipped {
		t.Fatalf("short_scheduled=%d != started(%d) + skipped(%d)", *res.ShortScheduled, *res.ShortStarted, *res.ShortSkipped)
	}
}

func TestRepeatBurstAndSmallThenPage(t *testing.T) {
	t.Run("classic_repeat_burst", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Workload = "repeat_burst"
		cfg.Seed = 301
		cfg.Bytes = 128 << 10
		cfg.Bursts = 3
		cfg.BurstPause = 150 * time.Millisecond
		cfg.UpDelayMs = 5
		cfg.DownDelayMs = 5

		res := Run(context.Background(), cfg)
		wantBytes := int64(3 * (128 << 10))
		if res.Status != "ok" || !res.BytesVerified || res.AppBytes != wantBytes || res.TargetBytes != wantBytes {
			t.Fatalf("repeat_burst failed: status=%q stage=%q err=%q bytes=%d target=%d verified=%v",
				res.Status, res.FailStage, res.Error, res.AppBytes, res.TargetBytes, res.BytesVerified)
		}
		if res.Bursts != 3 || res.BurstPauseMs != 150 || res.LeadBytes != 0 || res.LeadGapMs != 0 {
			t.Fatalf("burst config echo mismatch: bursts=%d pause=%.3f lead=%d gap=%.3f",
				res.Bursts, res.BurstPauseMs, res.LeadBytes, res.LeadGapMs)
		}
		if res.PageBodyMs != nil || res.ShortTotal != nil || res.ShortScheduled != nil || res.DgramSent != nil || res.DgramEchoBytes != nil || res.BgAppBytes != nil {
			t.Fatalf("unused optional fields must remain nil in classic repeat_burst")
		}
	})

	t.Run("small_then_page_defaults", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{
			"-workload", "small_then_page",
			"-seed", "302",
			"-bursts", "3",
			"-burst-pause", "150ms",
			"-up-delay-ms", "15",
			"-down-delay-ms", "15",
			"-up-rate-mbps", "100",
			"-down-rate-mbps", "100",
			"-json",
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("small_then_page failed exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
		}
		res, _ := parseSingleJSONLine(t, stdout.String())
		wantBytes := int64(3 * (defaultSmallThenPageBytes + defaultLeadBytes))
		if res.Status != "ok" || !res.BytesVerified || res.AppBytes != wantBytes || res.TargetBytes != wantBytes {
			t.Fatalf("small_then_page bad result: status=%q stage=%q err=%q bytes=%d target=%d verified=%v",
				res.Status, res.FailStage, res.Error, res.AppBytes, res.TargetBytes, res.BytesVerified)
		}
		if res.LeadBytes != defaultLeadBytes || res.LeadGapMs != 4 {
			t.Fatalf("small_then_page lead config echo mismatch: lead=%d gap=%.3f", res.LeadBytes, res.LeadGapMs)
		}
		if res.PageBodyMs == nil || *res.PageBodyMs < 0 {
			t.Fatalf("expected non-nil page_body_ms >= 0, got %v", res.PageBodyMs)
		}
	})

	t.Run("repeat_burst_with_lead", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{
			"-workload", "repeat_burst",
			"-seed", "303",
			"-bytes", "65536",
			"-bursts", "2",
			"-burst-pause", "100ms",
			"-lead-bytes", "60",
			"-lead-gap", "4ms",
			"-up-delay-ms", "10",
			"-down-delay-ms", "10",
			"-json",
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("repeat_burst+lead failed exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
		}
		res, _ := parseSingleJSONLine(t, stdout.String())
		wantBytes := int64(2 * (65536 + 60))
		if res.Status != "ok" || !res.BytesVerified || res.AppBytes != wantBytes {
			t.Fatalf("repeat_burst+lead bad result: status=%q bytes=%d want=%d err=%q",
				res.Status, res.AppBytes, wantBytes, res.Error)
		}
		if res.LeadBytes != 60 || res.LeadGapMs != 4 || res.PageBodyMs == nil {
			t.Fatalf("repeat_burst+lead missing page_body_ms/lead echo: lead=%d gap=%.3f body=%v",
				res.LeadBytes, res.LeadGapMs, res.PageBodyMs)
		}
	})
}

func TestDatagramAndDatagramWithBgDL(t *testing.T) {
	t.Run("standalone", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{
			"-workload", "datagram",
			"-seed", "401",
			"-dgram-count", "15",
			"-dgram-bytes", "256",
			"-dgram-interval", "15ms",
			"-up-delay-ms", "5",
			"-down-delay-ms", "5",
			"-json",
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("datagram failed exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
		}
		res, m := parseSingleJSONLine(t, stdout.String())
		if res.Status != "ok" || !res.DatagramsAvailable || !res.BytesVerified {
			t.Fatalf("datagram bad result: status=%q dgramAvail=%v verified=%v err=%q",
				res.Status, res.DatagramsAvailable, res.BytesVerified, res.Error)
		}
		if res.BgDL || res.DgramCount != 15 || res.DgramBytes != 256 || res.DgramIntervalMs != 15 || res.DgramClass != "non-quic" {
			t.Fatalf("datagram config echo mismatch: bg=%v cnt=%d bytes=%d interval=%.3f class=%q",
				res.BgDL, res.DgramCount, res.DgramBytes, res.DgramIntervalMs, res.DgramClass)
		}
		if res.DgramSent == nil || *res.DgramSent != 15 || res.DgramRecv == nil || *res.DgramRecv != 15 {
			t.Fatalf("expected 15/15 datagrams, got sent=%v recv=%v", res.DgramSent, res.DgramRecv)
		}
		wantEcho := int64(15 * 256)
		if res.DgramEchoBytes == nil || *res.DgramEchoBytes != wantEcho || res.AppBytes != wantEcho {
			t.Fatalf("expected dgram_echo_bytes=app_bytes=%d, got echo=%v app=%d", wantEcho, res.DgramEchoBytes, res.AppBytes)
		}
		if res.DgramLossPct == nil || *res.DgramLossPct != 0 {
			t.Fatalf("expected 0%% loss on clean link, got %v", res.DgramLossPct)
		}
		if res.DgramP95Ms == nil || *res.DgramP95Ms < 8.0 || res.DgramP99Ms == nil || res.DgramP999Ms == nil {
			t.Fatalf("expected valid dgram percentiles with 10ms RTT, got p95=%v p99=%v p999=%v",
				res.DgramP95Ms, res.DgramP99Ms, res.DgramP999Ms)
		}
		if *res.DgramP99Ms < *res.DgramP95Ms || *res.DgramP999Ms < *res.DgramP99Ms {
			t.Fatalf("non-monotonic dgram percentiles: p95=%.3f p99=%.3f p999=%.3f",
				*res.DgramP95Ms, *res.DgramP99Ms, *res.DgramP999Ms)
		}
		for _, k := range []string{
			"short_scheduled", "short_started", "short_total", "short_ok",
			"short_skipped", "short_failed", "short_p50_ms", "short_p99_ms",
			"bg_app_bytes", "bg_goodput_mbps", "bg_ttfb_ms", "bg_transfer_ms",
		} {
			if m[k] != nil {
				t.Errorf("field %q should be null in standalone datagram, got %v", k, m[k])
			}
		}
	})

	t.Run("with_bg_dl", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{
			"-workload", "datagram",
			"-bg-dl",
			"-seed", "402",
			"-dgram-count", "12",
			"-dgram-bytes", "256",
			"-dgram-interval", "20ms",
			"-down-rate-mbps", "40",
			"-json",
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("datagram+bg_dl failed exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
		}
		res, _ := parseSingleJSONLine(t, stdout.String())
		if res.Status != "ok" || !res.BytesVerified || !res.BgDL {
			t.Fatalf("datagram+bg_dl failed: status=%q stage=%q err=%q verified=%v bg=%v",
				res.Status, res.FailStage, res.Error, res.BytesVerified, res.BgDL)
		}
		if res.DgramRecv == nil || *res.DgramRecv == 0 {
			t.Fatalf("expected echoed datagrams with bg_dl, got recv=%v", res.DgramRecv)
		}
		wantEcho := int64(*res.DgramRecv) * 256
		if res.DgramEchoBytes == nil || *res.DgramEchoBytes != wantEcho {
			t.Fatalf("expected dgram_echo_bytes=%d, got %v", wantEcho, res.DgramEchoBytes)
		}
		if res.BgAppBytes == nil || *res.BgAppBytes <= 0 {
			t.Fatalf("expected bg_app_bytes > 0, got %v", res.BgAppBytes)
		}
		if res.BgGoodputMbps == nil || *res.BgGoodputMbps <= 0 {
			t.Fatalf("expected bg_goodput_mbps > 0, got %v", res.BgGoodputMbps)
		}
		if res.BgTTFBMs == nil || res.BgTransferMs == nil || *res.BgTransferMs <= 0 {
			t.Fatalf("expected non-nil bg_ttfb_ms and positive bg_transfer_ms, got ttfb=%v xfer=%v",
				res.BgTTFBMs, res.BgTransferMs)
		}
		// With -bg-dl (legacy mode), app_bytes and goodput_mbps MUST track background stream strictly.
		if res.AppBytes != *res.BgAppBytes {
			t.Fatalf("expected app_bytes (%d) == bg_app_bytes (%d), not mixed with dgram_echo_bytes (%d)",
				res.AppBytes, *res.BgAppBytes, *res.DgramEchoBytes)
		}
		if res.GoodputMbps != *res.BgGoodputMbps {
			t.Fatalf("expected goodput_mbps (%.4f) == bg_goodput_mbps (%.4f)", res.GoodputMbps, *res.BgGoodputMbps)
		}
	})

	t.Run("with_dgram_lead_and_finite_bg_page", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{
			"-workload", "datagram",
			"-bg-dl",
			"-dgram-lead", "200ms",
			"-dgram-count", "25",
			"-dgram-bytes", "200",
			"-dgram-interval", "20ms",
			"-bytes", "102400",
			"-up-rate-mbps", "100",
			"-down-rate-mbps", "100",
			"-up-delay-ms", "10",
			"-down-delay-ms", "10",
			"-seed", "403",
			"-json",
		}, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("datagram+lead+page failed exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
		}
		res, _ := parseSingleJSONLine(t, stdout.String())
		if res.Status != "ok" || !res.BytesVerified {
			t.Fatalf("datagram+lead+page failed: status=%q stage=%q err=%q", res.Status, res.FailStage, res.Error)
		}
		if res.DgramLeadMs != 200 || res.BgTargetBytes != 102400 {
			t.Fatalf("lead/page config echo mismatch: lead=%.1f bgTarget=%d", res.DgramLeadMs, res.BgTargetBytes)
		}
		if res.BgAppBytes == nil || *res.BgAppBytes != 102400 {
			t.Fatalf("expected exact 102400 bg_app_bytes, got %v", res.BgAppBytes)
		}
		if res.BgTTFBMs == nil || res.BgTransferMs == nil || *res.BgTransferMs <= 0 {
			t.Fatalf("expected positive bg_ttfb_ms/bg_transfer_ms, got ttfb=%v xfer=%v", res.BgTTFBMs, res.BgTransferMs)
		}
		if res.DgramP99Ms == nil || res.DgramP999Ms == nil {
			t.Fatalf("expected non-nil dgram_p99_ms/dgram_p999_ms")
		}
	})
}

func TestDatagramClassNonQUICvsQUIC(t *testing.T) {
	// Baseline: both non-quic and quic classes echo cleanly at 500B on v310/v312/v313.
	for _, class := range []string{"non-quic", "quic"} {
		t.Run("small_"+class, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runCLI([]string{
				"-workload", "datagram",
				"-dgram-class", class,
				"-dgram-count", "6",
				"-dgram-bytes", "500",
				"-dgram-interval", "15ms",
				"-up-delay-ms", "5",
				"-down-delay-ms", "5",
				"-seed", "409",
				"-json",
			}, &stdout, &stderr)
			if code != 0 {
				t.Fatalf("%s 500B failed exit=%d stdout=%s stderr=%s", class, code, stdout.String(), stderr.String())
			}
			res, _ := parseSingleJSONLine(t, stdout.String())
			if res.Status != "ok" || !res.BytesVerified || res.DgramClass != class || res.DgramRecv == nil || *res.DgramRecv != 6 {
				t.Fatalf("%s 500B bad result: status=%q class=%q recv=%v err=%q",
					class, res.Status, res.DgramClass, res.DgramRecv, res.Error)
			}
		})
	}

	// Oversized boundary with max-wire=1280 and dgram-bytes=1240:
	// - On v313 (CapDatagramPacket + tooLong): 1240 + 28 = 1268 > link.Whole (~1252).
	//   non-quic (0x12, bit 6 clear) fragments via link.Encode and echoes 8/8 cleanly!
	//   quic (0x52, bit 6 set) triggers relay/streams.go:tooLong() and drops 0/8!
	// - On v310/v312 (stream datagrams, MaxDatagram = MaxPacket - 64 ~ 1188):
	//   SendDatagram returns ErrDatagramTooLarge (fail_stage="datagram") for both.
	t.Run("non_quic_1240_at_1280_wire", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{
			"-workload", "datagram",
			"-dgram-class", "non-quic",
			"-max-wire", "1280",
			"-dgram-count", "8",
			"-dgram-bytes", "1240",
			"-dgram-interval", "15ms",
			"-up-delay-ms", "5",
			"-down-delay-ms", "5",
			"-seed", "410",
			"-json",
		}, &stdout, &stderr)
		res, _ := parseSingleJSONLine(t, stdout.String())
		if strings.Contains(res.UpstreamVersion, " 313") {
			if code != 0 || res.Status != "ok" || !res.BytesVerified || res.DgramClass != "non-quic" {
				t.Fatalf("v313 non-quic 1240B must succeed: exit=%d status=%q verified=%v err=%q",
					code, res.Status, res.BytesVerified, res.Error)
			}
			if res.DgramRecv == nil || *res.DgramRecv != 8 {
				t.Fatalf("v313 non-quic 1240B expected 8/8 echoed, got recv=%v loss=%v",
					res.DgramRecv, res.DgramLossPct)
			}
		} else {
			// Pre-v313 stream datagrams reject > MaxDatagram with fail_stage="datagram".
			if code == 0 || res.Status != "error" || res.FailStage != "datagram" {
				t.Fatalf("pre-v313 expected ErrDatagramTooLarge at datagram stage, got exit=%d status=%q stage=%q err=%q",
					code, res.Status, res.FailStage, res.Error)
			}
		}
	})

	t.Run("quic_1240_at_1280_wire", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{
			"-workload", "datagram",
			"-dgram-class", "quic",
			"-max-wire", "1280",
			"-dgram-count", "8",
			"-dgram-bytes", "1240",
			"-dgram-interval", "15ms",
			"-up-delay-ms", "5",
			"-down-delay-ms", "5",
			"-seed", "411",
			"-json",
		}, &stdout, &stderr)
		res, _ := parseSingleJSONLine(t, stdout.String())
		if strings.Contains(res.UpstreamVersion, " 313") {
			if code != 0 || res.Status != "ok" || res.DgramClass != "quic" || res.DgramSent == nil || *res.DgramSent != 8 {
				t.Fatalf("v313 quic 1240B unexpected result: exit=%d status=%q class=%q sent=%v recv=%v err=%q",
					code, res.Status, res.DgramClass, res.DgramSent, res.DgramRecv, res.Error)
			}
			if res.DgramRecv == nil || *res.DgramRecv != 0 {
				t.Fatalf("expected v313 tooLong() to drop 1240B quic datagrams at max-wire=1280, got recv=%d", *res.DgramRecv)
			}
			if res.DgramLossPct == nil || *res.DgramLossPct != 100 {
				t.Fatalf("expected dgram_loss_pct=100 for tooLong() dropped quic datagrams, got %v", res.DgramLossPct)
			}
		} else {
			if code == 0 || res.Status != "error" || res.FailStage != "datagram" {
				t.Fatalf("pre-v313 expected ErrDatagramTooLarge at datagram stage, got exit=%d status=%q stage=%q err=%q",
					code, res.Status, res.FailStage, res.Error)
			}
		}
	})
}

func TestDatagramWithFEC(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"-workload", "datagram",
		"-fec",
		"-reorder",
		"-seed", "420",
		"-dgram-count", "25",
		"-dgram-bytes", "400",
		"-dgram-interval", "20ms",
		"-up-delay-ms", "10",
		"-down-delay-ms", "10",
		"-up-loss-pct", "10",
		"-down-loss-pct", "10",
		"-json",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("datagram -fec failed exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	res, _ := parseSingleJSONLine(t, stdout.String())
	if res.Status != "ok" || !res.BytesVerified {
		t.Fatalf("datagram -fec bad result: status=%q stage=%q err=%q", res.Status, res.FailStage, res.Error)
	}
	if !res.ClientFEC || !res.ServerFEC || !res.FECHARQ || !res.ClientReorder || !res.ServerReorder {
		t.Fatalf("expected FEC+HARQ+Reorder echoed true, got cfec=%v sfec=%v harq=%v creord=%v sreord=%v",
			res.ClientFEC, res.ServerFEC, res.FECHARQ, res.ClientReorder, res.ServerReorder)
	}
	if res.FECDelivered == nil || res.FECRecovered == nil {
		t.Fatalf("expected non-nil fec_delivered/fec_recovered with -fec")
	}
	if res.DgramRecv == nil || *res.DgramRecv < 15 {
		t.Fatalf("expected FEC-protected datagrams to recover majority under 10%%/10%% loss, got recv=%v/25", res.DgramRecv)
	}
}

func TestHandshakeWorkload(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"-workload", "handshake",
		"-handshake-runs", "4",
		"-up-delay-ms", "10",
		"-down-delay-ms", "10",
		"-seed", "430",
		"-json",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("handshake workload failed exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	res, m := parseSingleJSONLine(t, stdout.String())
	if res.Status != "ok" || !res.BytesVerified || res.Direction != "bidir" {
		t.Fatalf("handshake bad result: status=%q verified=%v dir=%q err=%q",
			res.Status, res.BytesVerified, res.Direction, res.Error)
	}
	if res.HandshakeRuns != 4 {
		t.Fatalf("expected handshake_runs=4, got %d", res.HandshakeRuns)
	}
	if res.HSOK == nil || *res.HSOK != 4 || res.PQSecuredOK == nil {
		t.Fatalf("expected hs_ok=4 and non-nil pq_secured_ok, got ok=%v pq=%v", res.HSOK, res.PQSecuredOK)
	}
	if res.HSP50Ms == nil || res.HSP95Ms == nil || res.HSMaxMs == nil {
		t.Fatalf("expected non-nil hs percentiles, got p50=%v p95=%v max=%v", res.HSP50Ms, res.HSP95Ms, res.HSMaxMs)
	}
	if *res.HSP50Ms <= 0 || *res.HSP95Ms < *res.HSP50Ms || *res.HSMaxMs < *res.HSP95Ms {
		t.Fatalf("invalid hs percentiles: p50=%.3f p95=%.3f max=%.3f", *res.HSP50Ms, *res.HSP95Ms, *res.HSMaxMs)
	}
	if strings.Contains(res.UpstreamVersion, " 313") && *res.PQSecuredOK != 4 {
		t.Fatalf("expected v313 1-RTT PQ to report pq_secured_ok=4/4, got %d", *res.PQSecuredOK)
	}
	if res.LinkUpPkts == 0 || res.LinkDownPkts == 0 {
		t.Fatalf("expected non-zero handshake link counters, got up=%d down=%d", res.LinkUpPkts, res.LinkDownPkts)
	}
	for _, k := range []string{"dl_app_bytes", "ul_app_bytes", "short_ok", "dgram_sent", "page_body_ms"} {
		if m[k] != nil {
			t.Errorf("field %q should be null on handshake workload, got %v", k, m[k])
		}
	}
}

func TestGOMAXPROCSAfterStartAndDriftDetection(t *testing.T) {
	// Verify normal run records gomaxprocs_after_start cleanly without false drift.
	t.Run("normal_no_drift", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Workload = "small_dl"
		cfg.Seed = 440
		cfg.Bytes = 16 << 10
		res := Run(context.Background(), cfg)
		if res.Status != "ok" {
			t.Fatalf("small_dl failed: %q", res.Error)
		}
		if res.GOMAXPROCSAfterStart == nil {
			t.Fatal("expected non-nil gomaxprocs_after_start")
		}
		if *res.GOMAXPROCSAfterStart != res.GOMAXPROCS && !res.GOMAXPROCSDrifted {
			t.Fatalf("drift mismatch: before=%d after=%d drifted=%v",
				res.GOMAXPROCS, *res.GOMAXPROCSAfterStart, res.GOMAXPROCSDrifted)
		}
		if *res.GOMAXPROCSAfterStart == res.GOMAXPROCS && res.GOMAXPROCSDrifted {
			t.Fatalf("unexpected drift flag when before==after==%d", res.GOMAXPROCS)
		}
	})

	// Simulate relay readInTime() mutating GOMAXPROCS 1 -> 2 inside cli.Start()
	// and verify Result captures before=1, after=2, gomaxprocs_drifted=true cleanly.
	t.Run("simulated_1_to_2_drift", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(1)
		defer runtime.GOMAXPROCS(prev)

		cfg := DefaultConfig()
		cfg.Workload = "small_dl"
		cfg.Seed = 441
		cfg.Bytes = 16 << 10

		opts := runOptions{
			afterClientStart: func() {
				runtime.GOMAXPROCS(2)
			},
		}
		res, _ := runWithOptions(context.Background(), cfg, opts)
		if res.Status != "ok" {
			t.Fatalf("small_dl failed: status=%q stage=%q err=%q", res.Status, res.FailStage, res.Error)
		}
		if res.GOMAXPROCS != 1 {
			t.Fatalf("expected gomaxprocs=1 before start, got %d", res.GOMAXPROCS)
		}
		if res.GOMAXPROCSAfterStart == nil || *res.GOMAXPROCSAfterStart != 2 {
			t.Fatalf("expected gomaxprocs_after_start=2, got %v", res.GOMAXPROCSAfterStart)
		}
		if !res.GOMAXPROCSDrifted {
			t.Fatal("expected gomaxprocs_drifted=true when GOMAXPROCS changed 1->2")
		}
		var human bytes.Buffer
		writeOutput(&human, false, res)
		if !strings.Contains(human.String(), "WARN:gomaxprocs_drift=1->2") {
			t.Fatalf("expected human output to warn about GOMAXPROCS drift, got %q", human.String())
		}
	})
}

func TestSplitClientServerFlagsCLI(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"-workload", "datagram",
		"-fec",
		"-server-fec=false",
		"-fec-harq=false",
		"-client-reorder",
		"-server-cc",
		"-dgram-count", "8",
		"-dgram-bytes", "256",
		"-dgram-interval", "15ms",
		"-seed", "445",
		"-json",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("split flags CLI failed exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	res, _ := parseSingleJSONLine(t, stdout.String())
	if res.Status != "ok" || !res.BytesVerified {
		t.Fatalf("split flags bad result: status=%q stage=%q err=%q", res.Status, res.FailStage, res.Error)
	}
	if !res.ClientFEC || res.ServerFEC || res.FECHARQ ||
		!res.ClientReorder || res.ServerReorder ||
		res.ClientCC || !res.ServerCC {
		t.Fatalf("split flags echo mismatch: cfec=%v sfec=%v harq=%v creord=%v sreord=%v ccc=%v scc=%v",
			res.ClientFEC, res.ServerFEC, res.FECHARQ,
			res.ClientReorder, res.ServerReorder,
			res.ClientCC, res.ServerCC)
	}
}

func TestNetemV313HooksBehavior(t *testing.T) {
	t.Run("mtu_hook", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Workload = "bulk_dl"
		cfg.Seed = 450
		cfg.Bytes = 128 << 10
		cfg.MaxWire = 1452
		cfg.DownMTU = 1320
		cfg.UpDelayMs = 5
		cfg.DownDelayMs = 5

		res := Run(context.Background(), cfg)
		if !netemSupportsMaxBytes() {
			if res.Status != "error" || res.FailStage != "capability" {
				t.Fatalf("expected capability refusal on netem without UpMaxBytes/DownMaxBytes, got status=%q stage=%q err=%q",
					res.Status, res.FailStage, res.Error)
			}
			return
		}
		if res.Status != "ok" || !res.BytesVerified {
			t.Fatalf("bulk_dl with down-mtu=1320 failed: status=%q stage=%q err=%q", res.Status, res.FailStage, res.Error)
		}
		if res.DownMTU != 1320 {
			t.Fatalf("expected down_mtu=1320 echoed, got %d", res.DownMTU)
		}
		if res.MTUDropDown == 0 {
			t.Fatalf("expected mtu_drop_down > 0 when max-wire=1452 exceeds down-mtu=1320, got 0")
		}
	})

	t.Run("fixed_route_skew_hook", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Workload = "small_dl"
		cfg.Seed = 451
		cfg.Bytes = 32 << 10
		cfg.PathSkew = "0,10"
		cfg.RouteSkew = "fixed"

		res := Run(context.Background(), cfg)
		if !netemSupportsFixedRouteSkew() {
			if res.Status != "error" || res.FailStage != "capability" {
				t.Fatalf("expected capability refusal on netem without FixedRouteSkew, got status=%q stage=%q err=%q",
					res.Status, res.FailStage, res.Error)
			}
			return
		}
		if res.Status != "ok" || !res.BytesVerified || res.RouteSkew != "fixed" {
			t.Fatalf("small_dl with route-skew=fixed failed: status=%q skew=%q err=%q", res.Status, res.RouteSkew, res.Error)
		}
	})

	t.Run("schedule_clock_anchor", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Workload = "small_dl"
		cfg.Seed = 452
		cfg.Bytes = 32 << 10
		if netemSupportsMaxBytes() {
			cfg.Schedule = "5s:down-mtu=1320"
		} else {
			cfg.Schedule = "5s:down-loss=0.05"
		}
		res := Run(context.Background(), cfg)
		if res.Status != "ok" || !res.BytesVerified {
			t.Fatalf("scheduled small_dl failed: status=%q stage=%q err=%q", res.Status, res.FailStage, res.Error)
		}
		wantAnchor := "emulator_start"
		if netemSupportsResetScheduleClock() {
			wantAnchor = "post_handshake"
		}
		if res.ScheduleClockAnchor != wantAnchor {
			t.Fatalf("schedule_clock_anchor=%q, want %q", res.ScheduleClockAnchor, wantAnchor)
		}
	})
}

func TestMultipathBindConflictFailsNoBypass(t *testing.T) {
	srvConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen server udp: %v", err)
	}
	defer srvConn.Close()
	srvAddr := srvConn.LocalAddr().(*net.UDPAddr)

	// Occupy 127.0.0.2:<srvPort> so the strict multipath primary listener cannot bind.
	// If the host lacks 127.0.0.2 altogether, startEmulators must still fail with zero fallback.
	blocker, blockErr := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 2), Port: srvAddr.Port})
	if blockErr == nil {
		defer blocker.Close()
	}

	for _, mode := range []string{"disjoint", "shared", "single"} {
		t.Run("startEmulators_"+mode, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.Workload = "bulk_dl"
			cfg.Paths = 2
			cfg.PathMode = mode
			if _, _, err := cfg.normalizeAndValidate(); err != nil {
				t.Fatalf("normalize: %v", err)
			}
			ems, primary, also, err := startEmulators(cfg, nil, nil, srvAddr)
			if err == nil {
				for _, em := range ems {
					_ = em.Close()
				}
				t.Fatalf("mode=%s: expected strict bind failure when 127.0.0.2:%d is occupied, but succeeded (primary=%v also=%v)",
					mode, srvAddr.Port, primary, also)
			}
			if len(ems) != 0 {
				t.Fatalf("mode=%s: expected zero emulators on failure, got %d", mode, len(ems))
			}
		})
	}

	// End-to-end Run check for single + paths=2 (valid on v310, v312, and v313):
	// bind conflict on 127.0.0.2:<srvPort> must fail at fail_stage="setup" without bypassing netem.
	t.Run("e2e_single_paths2_setup_error", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Workload = "small_dl"
		cfg.Seed = 550
		cfg.Paths = 2
		cfg.PathMode = "single"

		opts := runOptions{
			afterServerListen: func(serverAddr *net.UDPAddr) func() {
				b, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 2), Port: serverAddr.Port})
				if err != nil {
					return nil
				}
				return func() { _ = b.Close() }
			},
		}
		res, _ := runWithOptions(context.Background(), cfg, opts)
		if res.Status != "error" || res.FailStage != "setup" || res.BytesVerified {
			t.Fatalf("expected setup error on multipath bind conflict, got status=%q stage=%q err=%q verified=%v",
				res.Status, res.FailStage, res.Error, res.BytesVerified)
		}
	})
}

func TestEarlyDeadlineDoesNotPassAsCompleted(t *testing.T) {
	t.Run("bulk_dl_early_timeout", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Workload = "bulk_dl"
		cfg.Seed = 610
		cfg.Duration = 3 * time.Second
		cfg.Timeout = 350 * time.Millisecond
		cfg.DownRateMbps = 20
		cfg.UpDelayMs = 5
		cfg.DownDelayMs = 5

		res := Run(context.Background(), cfg)
		if res.Status != "error" || res.FailStage != "timeout" || res.BytesVerified {
			t.Fatalf("early deadline must not pass as completed: status=%q stage=%q err=%q verified=%v dur=%.3fs",
				res.Status, res.FailStage, res.Error, res.BytesVerified, res.DurationS)
		}
	})

	t.Run("bulk_dl_parent_cancel", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Workload = "bulk_dl"
		cfg.Seed = 611
		cfg.Duration = 3 * time.Second
		cfg.DownRateMbps = 20
		cfg.UpDelayMs = 5
		cfg.DownDelayMs = 5

		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(300*time.Millisecond, cancel)
		defer cancel()

		res := Run(ctx, cfg)
		if res.Status != "error" || res.FailStage != "timeout" || res.BytesVerified {
			t.Fatalf("early parent cancel must not pass as completed: status=%q stage=%q err=%q verified=%v",
				res.Status, res.FailStage, res.Error, res.BytesVerified)
		}
	})

	t.Run("bulk_ul_early_timeout", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Workload = "bulk_ul"
		cfg.Seed = 612
		cfg.Duration = 3 * time.Second
		cfg.Timeout = 350 * time.Millisecond
		cfg.UpRateMbps = 20
		cfg.UpDelayMs = 5
		cfg.DownDelayMs = 5

		res := Run(context.Background(), cfg)
		if res.Status != "error" || res.FailStage != "timeout" || res.BytesVerified {
			t.Fatalf("early bulk_ul timeout must not pass as completed: status=%q stage=%q err=%q verified=%v",
				res.Status, res.FailStage, res.Error, res.BytesVerified)
		}
	})

	t.Run("datagram_early_timeout", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Workload = "datagram"
		cfg.Seed = 613
		cfg.Duration = 3 * time.Second
		cfg.Timeout = 350 * time.Millisecond
		cfg.DgramInterval = 20 * time.Millisecond
		cfg.UpDelayMs = 5
		cfg.DownDelayMs = 5

		res := Run(context.Background(), cfg)
		if res.Status != "error" || res.FailStage != "timeout" || res.BytesVerified {
			t.Fatalf("early datagram timeout must not pass as completed: status=%q stage=%q err=%q verified=%v",
				res.Status, res.FailStage, res.Error, res.BytesVerified)
		}
	})
}

func TestConfigErrorsEmitSingleLineJSON(t *testing.T) {
	cases := [][]string{
		{"-workload", "bogus", "-seed", "99", "-json"},
		{"-path-mode", "disjoint", "-paths", "1", "-seed", "99", "-json"},
		{"-queue-depth-ms", "-5", "-seed", "99", "-json"},
		{"-dgram-class", "bogus", "-seed", "99", "-json"},
		{"-route-skew", "bogus", "-seed", "99", "-json"},
		{"-up-mtu", "32", "-seed", "99", "-json"},
		{"-workload", "datagram", "-dgram-lead", "100ms", "-seed", "99", "-json"},
		{"-workload", "repeat_burst", "-lead-gap", "4ms", "-seed", "99", "-json"},
		{"-no-such-flag", "-json"},
	}
	for _, args := range cases {
		var stdout, stderr bytes.Buffer
		code := runCLI(args, &stdout, &stderr)
		if code == 0 {
			t.Fatalf("args %v: expected non-zero exit", args)
		}
		res, _ := parseSingleJSONLine(t, stdout.String())
		if res.Status != "error" || res.FailStage != "config" || res.Error == "" {
			t.Fatalf("args %v: want status=error fail_stage=config, got status=%q stage=%q err=%q",
				args, res.Status, res.FailStage, res.Error)
		}
	}
}

func TestTimeoutCancelsBlockedRun(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"-workload", "small_dl",
		"-seed", "601",
		"-down-loss-pct", "100",
		"-timeout", "600ms",
		"-json",
	}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected non-zero exit on 100%% blackout timeout, got 0; stdout=%s", stdout.String())
	}
	res, _ := parseSingleJSONLine(t, stdout.String())
	if res.Status != "error" || res.FailStage != "timeout" {
		t.Fatalf("want status=error fail_stage=timeout, got status=%q stage=%q err=%q",
			res.Status, res.FailStage, res.Error)
	}
	if res.Seed != 601 || res.BytesVerified {
		t.Fatalf("unexpected seed=%d verified=%v", res.Seed, res.BytesVerified)
	}
}

func TestProfileFlagsWriteProfiles(t *testing.T) {
	dir := t.TempDir()
	cpuPath := filepath.Join(dir, "cpu.pprof")
	memPath := filepath.Join(dir, "mem.pprof")

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{
		"-workload", "small_dl",
		"-seed", "602",
		"-cpuprofile", cpuPath,
		"-memprofile", memPath,
		"-json",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("profiled small_dl failed exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	res, _ := parseSingleJSONLine(t, stdout.String())
	if res.Status != "ok" || !res.ProfileEnabled || !res.BytesVerified {
		t.Fatalf("unexpected profiled result: status=%q profile=%v verified=%v",
			res.Status, res.ProfileEnabled, res.BytesVerified)
	}
	for _, p := range []string{cpuPath, memPath} {
		fi, err := osStat(p)
		if err != nil || fi.Size() == 0 {
			t.Fatalf("expected non-empty profile %s, err=%v", p, err)
		}
	}
}

func TestProfileWriteFailureReportsError(t *testing.T) {
	missingDir := filepath.Join(t.TempDir(), "does-not-exist", "nested")

	t.Run("unwritable_cpuprofile", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{
			"-workload", "small_dl",
			"-seed", "603",
			"-cpuprofile", filepath.Join(missingDir, "cpu.pprof"),
			"-json",
		}, &stdout, &stderr)
		if code == 0 {
			t.Fatalf("expected non-zero exit on unwritable cpuprofile; stdout=%s", stdout.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("unexpected stderr on -json error: %q", stderr.String())
		}
		res, _ := parseSingleJSONLine(t, stdout.String())
		if res.Status != "error" || res.FailStage != "setup" || !strings.Contains(res.Error, "cpuprofile") {
			t.Fatalf("want status=error stage=setup cpuprofile error, got status=%q stage=%q err=%q",
				res.Status, res.FailStage, res.Error)
		}
	})

	t.Run("unwritable_memprofile", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runCLI([]string{
			"-workload", "small_dl",
			"-seed", "604",
			"-memprofile", filepath.Join(missingDir, "mem.pprof"),
			"-json",
		}, &stdout, &stderr)
		if code == 0 {
			t.Fatalf("expected non-zero exit on unwritable memprofile; stdout=%s", stdout.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("unexpected stderr on -json error: %q", stderr.String())
		}
		res, _ := parseSingleJSONLine(t, stdout.String())
		if res.Status != "error" || res.FailStage != "output" || !strings.Contains(res.Error, "memprofile") {
			t.Fatalf("want status=error stage=output memprofile error, got status=%q stage=%q err=%q",
				res.Status, res.FailStage, res.Error)
		}
	})
}
