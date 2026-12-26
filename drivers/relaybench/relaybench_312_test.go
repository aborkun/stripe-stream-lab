// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !tsubasa310

package main

import (
	"context"
	"net"
	"testing"
	"time"
)

func TestDisjointTwoPaths(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Workload = "bulk_dl"
	cfg.Seed = 501
	cfg.Paths = 2
	cfg.PathMode = "disjoint"
	cfg.Duration = 2500 * time.Millisecond
	cfg.DownRateMbps = 20
	cfg.UpDelayMs = 5
	cfg.DownDelayMs = 5

	res, emStats := runWithNetemStats(context.Background(), cfg)
	if res.Status != "ok" || !res.BytesVerified {
		t.Fatalf("disjoint 2-path failed: status=%q stage=%q err=%q verified=%v",
			res.Status, res.FailStage, res.Error, res.BytesVerified)
	}
	if res.PathsRequested != 2 || res.PathMode != "disjoint" {
		t.Fatalf("unexpected path metadata: requested=%d mode=%q", res.PathsRequested, res.PathMode)
	}
	if res.PathsActive < 2 {
		t.Fatalf("expected >= 2 active paths in Client.Paths() delta, got %d (stats=%+v)", res.PathsActive, res.PathStats)
	}
	if len(emStats) != 2 {
		t.Fatalf("expected 2 independent netem instances, got %d", len(emStats))
	}
	if len(res.EmulatorStats) != 2 {
		t.Fatalf("expected 2 workload-window emulator_stats entries, got %d", len(res.EmulatorStats))
	}
	for i, es := range res.EmulatorStats {
		if es.Index != i || es.UpPkts == 0 || es.DownPkts == 0 {
			t.Fatalf("disjoint emulator_stats[%d] saw zero workload-window traffic (%+v); path_stats=%+v",
				i, es, res.PathStats)
		}
	}
	if len(res.RouteStats) != 2 {
		t.Fatalf("expected 2 route_stats entries in disjoint 2-path mode, got %+v", res.RouteStats)
	}
	for i, rs := range res.RouteStats {
		if rs.Emulator != i || rs.Route != 0 || rs.UpPkts == 0 || rs.DownPkts == 0 {
			t.Fatalf("disjoint route_stats[%d] unexpected: %+v", i, rs)
		}
	}
}

func TestSharedTwoPaths(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Workload = "bulk_dl"
	cfg.Seed = 502
	cfg.Paths = 2
	cfg.PathMode = "shared"
	cfg.Duration = 2200 * time.Millisecond
	cfg.DownRateMbps = 20
	cfg.UpDelayMs = 5
	cfg.DownDelayMs = 5

	res, emStats := runWithNetemStats(context.Background(), cfg)
	if res.Status != "ok" || !res.BytesVerified {
		t.Fatalf("shared 2-path failed: status=%q stage=%q err=%q verified=%v",
			res.Status, res.FailStage, res.Error, res.BytesVerified)
	}
	if len(emStats) != 1 {
		t.Fatalf("expected 1 shared netem instance, got %d", len(emStats))
	}
	if len(res.EmulatorStats) != 1 || res.EmulatorStats[0].UpPkts == 0 || res.EmulatorStats[0].DownPkts == 0 {
		t.Fatalf("expected 1 active shared emulator_stats entry, got %+v", res.EmulatorStats)
	}
	if len(res.RouteStats) != 2 {
		t.Fatalf("expected 2 route_stats entries in shared 2-path mode, got %+v", res.RouteStats)
	}
	if res.RouteStats[0].UpPkts == 0 || res.RouteStats[0].DownPkts == 0 {
		t.Fatalf("shared route[0] saw zero workload-window traffic: %+v", res.RouteStats)
	}
	if res.PathsActive < 2 {
		t.Fatalf("expected >= 2 active paths in shared mode, got %d (stats=%+v)", res.PathsActive, res.PathStats)
	}
}

func TestMultipathBindConflictEndToEnd312(t *testing.T) {
	for _, mode := range []string{"disjoint", "shared"} {
		t.Run(mode, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.Workload = "bulk_dl"
			cfg.Seed = 551
			cfg.Paths = 2
			cfg.PathMode = mode
			cfg.Duration = 500 * time.Millisecond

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
				t.Fatalf("mode=%s: expected setup error on bind conflict, got status=%q stage=%q err=%q verified=%v",
					mode, res.Status, res.FailStage, res.Error, res.BytesVerified)
			}
		})
	}
}
