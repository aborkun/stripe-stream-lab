// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"

	"github.com/AFK-in-RL/tsubasa/version"
)

// Build metadata injected via -ldflags "-X main.upstreamSHA=... -X main.driverSHA=... -X main.driverContentSHA=... -X main.netemVersion=... -X main.netemContentSHA=... -X main.patchSHA=... -X main.buildTags=...".
var (
	upstreamSHA      = "dev"
	driverSHA        = "dev"
	driverContentSHA = "dev"
	netemVersion     = "dev"
	netemContentSHA  = "dev"
	patchSHA         = "none"
	buildTags        = ""
)

func effectiveBuildTags() string {
	if buildTags != "" {
		return buildTags
	}
	return defaultBuildTags
}

// optBoolFlag binds an optional boolean override flag (*bool on Config).
// Leaving the flag unset keeps the pointer nil so the shared flag applies.
type optBoolFlag struct {
	dst **bool
}

func (f optBoolFlag) String() string {
	if f.dst == nil || *f.dst == nil {
		return "inherit"
	}
	return strconv.FormatBool(**f.dst)
}

func (f optBoolFlag) Set(s string) error {
	v, err := strconv.ParseBool(s)
	if err != nil {
		return err
	}
	*f.dst = boolPtr(v)
	return nil
}

func (f optBoolFlag) IsBoolFlag() bool { return true }

func writeMemProfile(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create memprofile: %w", err)
	}
	runtime.GC()
	if err := pprof.WriteHeapProfile(f); err != nil {
		_ = f.Close()
		return fmt.Errorf("write memprofile: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close memprofile: %w", err)
	}
	return nil
}

func recordProfileError(res *Result, err error) {
	if err == nil {
		return
	}
	if res.Status == "ok" {
		res.Status = "error"
		res.FailStage = "output"
		res.Error = err.Error()
		return
	}
	if res.Error == "" {
		res.Error = err.Error()
	} else {
		res.Error = res.Error + "; " + err.Error()
	}
}

func main() {
	os.Exit(runCLI(os.Args[1:], os.Stdout, os.Stderr))
}

func argsWantJSON(args []string) bool {
	for _, a := range args {
		if a == "-json" || a == "--json" || a == "-json=true" || a == "--json=true" {
			return true
		}
	}
	return false
}

func runCLI(args []string, stdout, stderr io.Writer) int {
	cfg := DefaultConfig()
	fs := flag.NewFlagSet("relaybench", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	var (
		jsonOut     bool
		showVersion bool
		cpuProfile  string
		memProfile  string
	)

	fs.StringVar(&cfg.Workload, "workload", cfg.Workload, "workload: small_dl|bulk_dl|bulk_ul|bidi_bulk|bulk_plus_short|repeat_burst|small_then_page|datagram|handshake")
	fs.Int64Var(&cfg.Seed, "seed", cfg.Seed, "deterministic seed echoed verbatim in output JSON")
	fs.IntVar(&cfg.Repeat, "repeat", cfg.Repeat, "repeat index echoed in output JSON")
	fs.StringVar(&cfg.Arm, "arm", cfg.Arm, "arm label echoed in output JSON")
	fs.BoolVar(&jsonOut, "json", false, "emit strictly one line of JSONL v2 to stdout")
	fs.BoolVar(&showVersion, "version", false, "print driver and upstream version and exit")

	fs.BoolVar(&cfg.Streams, "streams", cfg.Streams, "enable server Config.Streams (set false for negative control)")
	fs.IntVar(&cfg.MaxWire, "max-wire", cfg.MaxWire, "max UDP wire payload bytes")
	fs.IntVar(&cfg.Paths, "paths", cfg.Paths, "number of paths requested")
	fs.StringVar(&cfg.PathMode, "path-mode", cfg.PathMode, "path topology: single|shared|disjoint")
	fs.BoolVar(&cfg.NoTailRepair, "no-tail-repair", false, "disable proactive stream tail repair")

	fs.BoolVar(&cfg.FEC, "fec", cfg.FEC, "enable relay Config.FEC.Enabled on both client and server")
	fs.BoolVar(&cfg.FECHARQ, "fec-harq", cfg.FECHARQ, "enable relay Config.FEC.HARQ when FEC is enabled (legacy gen-16 peer fallback)")
	fs.BoolVar(&cfg.Reorder, "reorder", cfg.Reorder, "enable relay Config.Reorder on both client and server")
	fs.BoolVar(&cfg.CC, "cc", cfg.CC, "enable relay Config.CC datagram pacing on both client and server")
	fs.Var(optBoolFlag{&cfg.ClientFEC}, "client-fec", "override client Config.FEC.Enabled (default inherits -fec)")
	fs.Var(optBoolFlag{&cfg.ServerFEC}, "server-fec", "override server Config.FEC.Enabled (default inherits -fec)")
	fs.Var(optBoolFlag{&cfg.ClientReorder}, "client-reorder", "override client Config.Reorder (default inherits -reorder)")
	fs.Var(optBoolFlag{&cfg.ServerReorder}, "server-reorder", "override server Config.Reorder (default inherits -reorder)")
	fs.Var(optBoolFlag{&cfg.ClientCC}, "client-cc", "override client Config.CC (default inherits -cc)")
	fs.Var(optBoolFlag{&cfg.ServerCC}, "server-cc", "override server Config.CC (default inherits -cc)")

	fs.Int64Var(&cfg.Bytes, "bytes", 0, "target application bytes (0 uses workload default; finite bg page size for datagram -bg-dl)")
	fs.DurationVar(&cfg.Duration, "duration", 0, "target transfer duration (overrides -bytes for duration-driven workloads)")
	fs.DurationVar(&cfg.Timeout, "timeout", 0, "hard per-case deadline (0 auto-computes)")
	fs.Int64Var(&cfg.ShortBytes, "short-bytes", cfg.ShortBytes, "short request size in bytes (bulk_plus_short default 65536; >0 enables short probes on bidi_bulk)")
	fs.DurationVar(&cfg.ShortInterval, "short-interval", cfg.ShortInterval, "short request interval (bulk_plus_short default 250ms)")
	fs.IntVar(&cfg.Bursts, "bursts", cfg.Bursts, "number of bursts for repeat_burst/small_then_page")
	fs.DurationVar(&cfg.BurstPause, "burst-pause", cfg.BurstPause, "idle pause between bursts for repeat_burst/small_then_page")
	fs.Int64Var(&cfg.LeadBytes, "lead-bytes", cfg.LeadBytes, "small lead stream size in bytes before each page (small_then_page default 60)")
	fs.DurationVar(&cfg.LeadGap, "lead-gap", cfg.LeadGap, "gap between lead stream request and page request (small_then_page default 4ms)")
	fs.IntVar(&cfg.DgramCount, "dgram-count", cfg.DgramCount, "number of datagrams to send for datagram workload")
	fs.IntVar(&cfg.DgramBytes, "dgram-bytes", cfg.DgramBytes, "size in bytes of each probe datagram")
	fs.DurationVar(&cfg.DgramInterval, "dgram-interval", cfg.DgramInterval, "interval between datagram sends")
	fs.StringVar(&cfg.DgramClass, "dgram-class", cfg.DgramClass, "datagram first-byte class: non-quic (bit 6 clear, 0x12) | quic (bit 6 set, 0x52)")
	fs.DurationVar(&cfg.DgramLead, "dgram-lead", cfg.DgramLead, "lead duration to send datagrams before starting -bg-dl stream")
	fs.BoolVar(&cfg.BgDL, "bg-dl", false, "overlay a concurrent background download during datagram workload")
	fs.IntVar(&cfg.HandshakeRuns, "handshake-runs", cfg.HandshakeRuns, "number of sequential handshakes for handshake workload (default 10)")

	fs.Float64Var(&cfg.UpRateMbps, "up-rate-mbps", 0, "uplink wire rate cap in Mbps (0 = unlimited)")
	fs.Float64Var(&cfg.DownRateMbps, "down-rate-mbps", 0, "downlink wire rate cap in Mbps (0 = unlimited)")
	fs.Float64Var(&cfg.UpDelayMs, "up-delay-ms", 0, "uplink one-way base delay in ms")
	fs.Float64Var(&cfg.DownDelayMs, "down-delay-ms", 0, "downlink one-way base delay in ms")
	fs.Float64Var(&cfg.UpJitterMs, "up-jitter-ms", 0, "uplink uniform +/- jitter in ms")
	fs.Float64Var(&cfg.DownJitterMs, "down-jitter-ms", 0, "downlink uniform +/- jitter in ms")
	fs.Float64Var(&cfg.UpLossPct, "up-loss-pct", 0, "uplink loss percentage [0..100]")
	fs.Float64Var(&cfg.DownLossPct, "down-loss-pct", 0, "downlink loss percentage [0..100]")
	fs.Float64Var(&cfg.UpLossCorr, "up-loss-corr", 0, "uplink Markov loss correlation [0..0.99]")
	fs.Float64Var(&cfg.DownLossCorr, "down-loss-corr", 0, "downlink Markov loss correlation [0..0.99]")
	fs.StringVar(&cfg.RateMode, "rate-mode", cfg.RateMode, "netem rate mode: shaper|policer")
	fs.StringVar(&cfg.LossOrder, "loss-order", cfg.LossOrder, "netem loss order: rate_first|drop_first")
	fs.Float64Var(&cfg.QueueDepthMs, "queue-depth-ms", cfg.QueueDepthMs, "netem shaper queue/policer burst horizon in ms")
	fs.IntVar(&cfg.BurstBytes, "burst-bytes", 0, "netem policer burst size in bytes (0 = auto)")
	fs.IntVar(&cfg.UpMTU, "up-mtu", 0, "uplink blackhole max UDP payload bytes in netem-udp (0 = unlimited)")
	fs.IntVar(&cfg.DownMTU, "down-mtu", 0, "downlink blackhole max UDP payload bytes in netem-udp (0 = unlimited)")
	fs.StringVar(&cfg.PathSkew, "path-skew", "", "comma-separated per-path extra one-way delay in ms")
	fs.StringVar(&cfg.RouteSkew, "route-skew", cfg.RouteSkew, "path-skew mapping mode: flow|fixed")
	fs.StringVar(&cfg.Schedule, "schedule", "", "timed netem path step schedule")

	fs.StringVar(&cpuProfile, "cpuprofile", "", "write CPU profile to file")
	fs.StringVar(&memProfile, "memprofile", "", "write heap profile to file")
	fs.BoolVar(&cfg.Verbose, "verbose", false, "log relay internal messages to stderr")

	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			fs.SetOutput(stderr)
			fs.Usage()
			return 0
		}
		if argsWantJSON(args) {
			res := newBaseResult(cfg)
			res.FailStage = "config"
			res.Error = err.Error()
			writeOutput(stdout, true, res)
			return 2
		}
		fmt.Fprintf(stderr, "relaybench: %v\n", err)
		return 2
	}
	if fs.NArg() > 0 {
		msg := fmt.Sprintf("unexpected positional arguments: %s", strings.Join(fs.Args(), " "))
		if jsonOut {
			res := newBaseResult(cfg)
			res.FailStage = "config"
			res.Error = msg
			writeOutput(stdout, true, res)
			return 2
		}
		fmt.Fprintf(stderr, "relaybench: %s\n", msg)
		return 2
	}

	if showVersion {
		fmt.Fprintf(stdout, "%s | upstream_sha=%s driver_sha=%s driver_content_sha=%s netem_version=%s netem_content_sha=%s patch_sha=%s build_tags=%s\n",
			version.String("relaybench"), upstreamSHA, driverSHA, driverContentSHA, netemVersion, netemContentSHA, patchSHA, effectiveBuildTags())
		return 0
	}

	cfg.ProfileEnabled = cpuProfile != "" || memProfile != ""

	var cpuFile *os.File
	if cpuProfile != "" {
		f, err := os.Create(cpuProfile)
		if err != nil {
			res := newBaseResult(cfg)
			res.FailStage = "setup"
			res.Error = fmt.Sprintf("create cpuprofile: %v", err)
			writeOutput(stdout, jsonOut, res)
			return 1
		}
		if err := pprof.StartCPUProfile(f); err != nil {
			_ = f.Close()
			res := newBaseResult(cfg)
			res.FailStage = "setup"
			res.Error = fmt.Sprintf("start cpuprofile: %v", err)
			writeOutput(stdout, jsonOut, res)
			return 1
		}
		cpuFile = f
	}

	res := Run(context.Background(), cfg)

	if cpuFile != nil {
		pprof.StopCPUProfile()
		if err := cpuFile.Close(); err != nil {
			recordProfileError(&res, fmt.Errorf("close cpuprofile: %w", err))
		}
	}
	if memProfile != "" {
		if err := writeMemProfile(memProfile); err != nil {
			recordProfileError(&res, err)
		}
	}

	writeOutput(stdout, jsonOut, res)
	if res.Status != "ok" {
		return 1
	}
	return 0
}

func writeOutput(w io.Writer, jsonOut bool, res Result) {
	if jsonOut {
		b, err := json.Marshal(res)
		if err != nil {
			// Fallback: always emit strictly one valid JSON line.
			fmt.Fprintf(w, "{\"schema_version\":2,\"status\":\"error\",\"fail_stage\":\"output\",\"error\":%q}\n", err.Error())
			return
		}
		_, _ = w.Write(append(b, '\n'))
		return
	}
	driftNote := ""
	if res.GOMAXPROCSDrifted && res.GOMAXPROCSAfterStart != nil {
		driftNote = fmt.Sprintf(" WARN:gomaxprocs_drift=%d->%d", res.GOMAXPROCS, *res.GOMAXPROCSAfterStart)
	}
	fmt.Fprintf(w, "status=%s workload=%s seed=%d app_bytes=%d verified=%v handshake_ms=%.2f ttfb_ms=%.2f transfer_ms=%.2f goodput_mbps=%.2f overhead=%.3f paths_active=%d/%d%s fail_stage=%q err=%q\n",
		res.Status, res.Workload, res.Seed, res.AppBytes, res.BytesVerified,
		res.HandshakeMs, res.TTFBMs, res.TransferMs, res.GoodputMbps,
		res.WireOverheadIPv4, res.PathsActive, res.PathsRequested, driftNote, res.FailStage, res.Error)
}
