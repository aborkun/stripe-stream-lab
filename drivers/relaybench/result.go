// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"fmt"
	"math"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/AFK-in-RL/tsubasa/version"
	netem "github.com/aborkun/netem-udp"
)

const (
	schemaVersionV2 = 2
	layerRelayUDP   = "relay-udp"
	backendNetemUDP = "netem-udp"
	cpuScopeSingle  = "single_proc_with_netem"

	defaultSmallDLBytes  int64 = 64 << 10  // 64 KiB
	defaultBulkBytes     int64 = 4 << 20   // 4 MiB
	defaultBurstBytes    int64 = 256 << 10 // 256 KiB (matches stream haste firstBurst)
	defaultShortBytes    int64 = 64 << 10  // 64 KiB
	defaultMaxWire       int   = 1452
	defaultQueueDepthMs        = 80.0
	defaultDgramBytes    int   = 256
	defaultDgramCount    int   = 30
	defaultDgramInterval       = 20 * time.Millisecond
	defaultShortInterval       = 250 * time.Millisecond
	defaultBursts        int   = 3
	defaultBurstPause          = 500 * time.Millisecond
	defaultBulkPlusShort       = 3 * time.Second
)

// Config holds every comparison condition and runtime knob for one relaybench
// invocation.
type Config struct {
	Workload string
	Seed     int64
	Repeat   int
	Arm      string

	Streams      bool
	MaxWire      int
	Paths        int
	PathMode     string
	NoTailRepair bool

	Bytes         int64
	Duration      time.Duration
	Timeout       time.Duration
	ShortBytes    int64
	ShortInterval time.Duration
	Bursts        int
	BurstPause    time.Duration
	DgramCount    int
	DgramBytes    int
	DgramInterval time.Duration
	BgDL          bool

	UpRateMbps   float64
	DownRateMbps float64
	UpDelayMs    float64
	DownDelayMs  float64
	UpJitterMs   float64
	DownJitterMs float64
	UpLossPct    float64
	DownLossPct  float64
	UpLossCorr   float64
	DownLossCorr float64
	RateMode     string
	LossOrder    string
	QueueDepthMs float64
	BurstBytes   int
	PathSkew     string
	Schedule     string

	ProfileEnabled bool
	Verbose        bool
}

// DefaultConfig returns the Phase 1 minimal closed-loop defaults.
func DefaultConfig() Config {
	return Config{
		Workload:      "small_dl",
		Seed:          42,
		Streams:       true,
		MaxWire:       defaultMaxWire,
		Paths:         1,
		PathMode:      "single",
		RateMode:      "shaper",
		LossOrder:     "rate_first",
		QueueDepthMs:  defaultQueueDepthMs,
		ShortBytes:    defaultShortBytes,
		ShortInterval: defaultShortInterval,
		Bursts:        defaultBursts,
		BurstPause:    defaultBurstPause,
		DgramCount:    defaultDgramCount,
		DgramBytes:    defaultDgramBytes,
		DgramInterval: defaultDgramInterval,
	}
}

// PathStatRecord captures per-path packet and byte deltas observed on the
// client's relay session. SentBytes mirrors upstream link.PathStat.Went
// (peer-accounted sent bytes).
type PathStatRecord struct {
	ID        int    `json:"id"`
	SentPkts  uint64 `json:"sent_pkts"`
	RecvPkts  uint64 `json:"recv_pkts"`
	SentBytes uint64 `json:"sent_bytes"`
	RecvBytes uint64 `json:"recv_bytes"`
}

// EmulatorStatRecord captures workload-window ingress packet and byte deltas
// for one netem-udp emulator instance without exposing local addresses or ports.
type EmulatorStatRecord struct {
	Index     int    `json:"index"`
	UpPkts    uint64 `json:"up_pkts"`
	UpBytes   uint64 `json:"up_bytes"`
	DownPkts  uint64 `json:"down_pkts"`
	DownBytes uint64 `json:"down_bytes"`
}

// RouteStatRecord captures workload-window ingress packet and byte deltas
// aggregated per (emulator, route) across netem-udp flows without exposing
// local addresses or ports.
type RouteStatRecord struct {
	Emulator  int    `json:"emulator"`
	Route     int    `json:"route"`
	UpPkts    uint64 `json:"up_pkts"`
	UpBytes   uint64 `json:"up_bytes"`
	DownPkts  uint64 `json:"down_pkts"`
	DownBytes uint64 `json:"down_bytes"`
}

// Result is the strict single-line JSONL v2 output emitted by relaybench.
// Optional workload metrics and platform-dependent CPU metrics use pointer
// types without omitempty so unused or unavailable values always serialize as
// JSON null, never 0.
type Result struct {
	// Comparison conditions (full normalized effective config for case_hash).
	SchemaVersion    int     `json:"schema_version"`
	Layer            string  `json:"layer"`
	Backend          string  `json:"backend"`
	Workload         string  `json:"workload"`
	Direction        string  `json:"direction"`
	Transport        string  `json:"transport"`
	MaxWire          int     `json:"max_wire"`
	PathsRequested   int     `json:"paths_requested"`
	PathMode         string  `json:"path_mode"`
	StreamsRequested bool    `json:"streams_requested"`
	NoTailRepair     bool    `json:"no_tail_repair"`
	RateMode         string  `json:"rate_mode"`
	LossOrder        string  `json:"loss_order"`
	UpRateMbps       float64 `json:"up_rate_mbps"`
	DownRateMbps     float64 `json:"down_rate_mbps"`
	UpDelayMs        float64 `json:"up_delay_ms"`
	DownDelayMs      float64 `json:"down_delay_ms"`
	UpJitterMs       float64 `json:"up_jitter_ms"`
	DownJitterMs     float64 `json:"down_jitter_ms"`
	UpLossPct        float64 `json:"up_loss_pct"`
	DownLossPct      float64 `json:"down_loss_pct"`
	UpLossCorr       float64 `json:"up_loss_corr"`
	DownLossCorr     float64 `json:"down_loss_corr"`
	QueueDepthMs     float64 `json:"queue_depth_ms"`
	BurstBytes       int     `json:"burst_bytes"`
	PathSkew         string  `json:"path_skew"`
	Schedule         string  `json:"schedule"`
	TargetBytes      int64   `json:"target_bytes"`
	DurationTargetS  float64 `json:"duration_target_s"`
	BgDL             bool    `json:"bg_dl"`
	ShortBytes       int64   `json:"short_bytes"`
	ShortIntervalMs  float64 `json:"short_interval_ms"`
	Bursts           int     `json:"bursts"`
	BurstPauseMs     float64 `json:"burst_pause_ms"`
	DgramBytes       int     `json:"dgram_bytes"`
	DgramCount       int     `json:"dgram_count"`
	DgramIntervalMs  float64 `json:"dgram_interval_ms"`
	GOMAXPROCS       int     `json:"gomaxprocs"`
	ProfileEnabled   bool    `json:"profile_enabled"`

	// Identity, provenance, and status.
	Seed               int64                `json:"seed"`
	Repeat             int                  `json:"repeat"`
	Arm                string               `json:"arm"`
	UpstreamSHA        string               `json:"upstream_sha"`
	UpstreamVersion    string               `json:"upstream_version"`
	DriverSHA          string               `json:"driver_sha"`
	DriverContentSHA   string               `json:"driver_content_sha"`
	NetemVersion       string               `json:"netem_version"`
	NetemContentSHA    string               `json:"netem_content_sha"`
	GoVersion          string               `json:"go_version"`
	PatchSHA           string               `json:"patch_sha"`
	BuildTags          string               `json:"build_tags"`
	Status             string               `json:"status"`
	FailStage          string               `json:"fail_stage"`
	Error              string               `json:"error"`
	StreamsAvailable   bool                 `json:"streams_available"`
	DatagramsAvailable bool                 `json:"datagrams_available"`
	PathsActive        int                  `json:"paths_active"`
	PathStats          []PathStatRecord     `json:"path_stats"`
	EmulatorStats      []EmulatorStatRecord `json:"emulator_stats"`
	RouteStats         []RouteStatRecord    `json:"route_stats"`

	// Core observations.
	AppBytes         int64    `json:"app_bytes"`
	BytesVerified    bool     `json:"bytes_verified"`
	HandshakeMs      float64  `json:"handshake_ms"`
	TTFBMs           float64  `json:"ttfb_ms"`
	TransferMs       float64  `json:"transfer_ms"`
	DurationS        float64  `json:"duration_s"`
	GoodputMbps      float64  `json:"goodput_mbps"`
	LinkUpPkts       uint64   `json:"link_up_pkts"`
	LinkUpBytes      uint64   `json:"link_up_bytes"`
	LinkDownPkts     uint64   `json:"link_down_pkts"`
	LinkDownBytes    uint64   `json:"link_down_bytes"`
	WireOverheadIPv4 float64  `json:"wire_overhead_ipv4"`
	LossDropUp       uint64   `json:"loss_drop_up"`
	LossDropDown     uint64   `json:"loss_drop_down"`
	QueueDropUp      uint64   `json:"queue_drop_up"`
	QueueDropDown    uint64   `json:"queue_drop_down"`
	SockDropUp       uint64   `json:"sock_drop_up"`
	SockDropDown     uint64   `json:"sock_drop_down"`
	UserCPUMsPerMiB  *float64 `json:"user_cpu_ms_per_mib"`
	SysCPUMsPerMiB   *float64 `json:"sys_cpu_ms_per_mib"`
	CPUScope         string   `json:"cpu_scope"`

	// Supplementary runtime observations from relay.Client.Stats().
	EffectiveMaxWire int      `json:"effective_max_wire"`
	ClientMinRTTMs   *float64 `json:"client_min_rtt_ms"`

	// Optional workload-specific metrics (must be JSON null when unused).
	ShortScheduled *int     `json:"short_scheduled"`
	ShortStarted   *int     `json:"short_started"`
	ShortTotal     *int     `json:"short_total"`
	ShortOK        *int     `json:"short_ok"`
	ShortSkipped   *int     `json:"short_skipped"`
	ShortFailed    *int     `json:"short_failed"`
	ShortP50Ms     *float64 `json:"short_p50_ms"`
	ShortP99Ms     *float64 `json:"short_p99_ms"`
	DgramSent      *int     `json:"dgram_sent"`
	DgramRecv      *int     `json:"dgram_recv"`
	DgramLossPct   *float64 `json:"dgram_loss_pct"`
	DgramP95Ms     *float64 `json:"dgram_p95_ms"`
	DgramEchoBytes *int64   `json:"dgram_echo_bytes"`
	BgAppBytes     *int64   `json:"bg_app_bytes"`
	BgGoodputMbps  *float64 `json:"bg_goodput_mbps"`
}

func workloadDirection(workload string) string {
	switch workload {
	case "bulk_ul":
		return "up"
	case "datagram":
		return "bidir"
	default:
		return "down"
	}
}

// resolvedTargets computes the effective (targetBytes, targetDuration) pair
// for a normalized config so comparison conditions always reflect actual work.
func (c Config) resolvedTargets() (int64, time.Duration) {
	switch c.Workload {
	case "small_dl":
		b := c.Bytes
		if b <= 0 {
			b = defaultSmallDLBytes
		}
		return b, 0
	case "bulk_dl", "bulk_ul":
		if c.Duration > 0 {
			return 0, c.Duration
		}
		b := c.Bytes
		if b <= 0 {
			b = defaultBulkBytes
		}
		return b, 0
	case "bulk_plus_short":
		if c.Duration > 0 {
			return 0, c.Duration
		}
		if c.Bytes > 0 {
			return c.Bytes, 0
		}
		return 0, defaultBulkPlusShort
	case "repeat_burst":
		perBurst := c.Bytes
		if perBurst <= 0 {
			perBurst = defaultBurstBytes
		}
		bursts := c.Bursts
		if bursts <= 0 {
			bursts = defaultBursts
		}
		return perBurst * int64(bursts), 0
	case "datagram":
		if c.Duration > 0 {
			return 0, c.Duration
		}
		cnt := c.DgramCount
		if cnt <= 0 {
			cnt = defaultDgramCount
		}
		sz := c.DgramBytes
		if sz <= 0 {
			sz = defaultDgramBytes
		}
		return int64(cnt) * int64(sz), 0
	default:
		return c.Bytes, c.Duration
	}
}

func (c Config) effectiveTimeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	_, dur := c.resolvedTargets()
	base := 30 * time.Second
	if dur > 0 {
		if want := 3*dur + 20*time.Second; want > base {
			base = want
		}
	}
	if c.Workload == "repeat_burst" {
		pauseTotal := time.Duration(max(c.Bursts-1, 0)) * c.BurstPause
		if want := pauseTotal + 30*time.Second; want > base {
			base = want
		}
	}
	return base
}

func (c *Config) normalizeAndValidate() (skew []time.Duration, steps []netem.PathStep, err error) {
	c.Workload = strings.ToLower(strings.TrimSpace(c.Workload))
	switch c.Workload {
	case "small_dl", "bulk_dl", "bulk_ul", "bulk_plus_short", "repeat_burst", "datagram":
	default:
		return nil, nil, fmt.Errorf("unknown workload %q", c.Workload)
	}
	c.PathMode = strings.ToLower(strings.TrimSpace(c.PathMode))
	switch c.PathMode {
	case "", "single":
		c.PathMode = "single"
	case "shared", "disjoint":
	default:
		return nil, nil, fmt.Errorf("unknown path-mode %q (want single, shared, or disjoint)", c.PathMode)
	}
	if c.Paths < 1 || c.Paths > 16 {
		return nil, nil, fmt.Errorf("paths %d out of range [1, 16]", c.Paths)
	}
	if (c.PathMode == "shared" || c.PathMode == "disjoint") && c.Paths < 2 {
		return nil, nil, fmt.Errorf("path-mode %q requires -paths >= 2, got %d", c.PathMode, c.Paths)
	}
	if c.MaxWire <= 0 {
		c.MaxWire = defaultMaxWire
	}
	if c.MaxWire < 256 || c.MaxWire > 65507 {
		return nil, nil, fmt.Errorf("max-wire %d out of range [256, 65507]", c.MaxWire)
	}
	c.RateMode = strings.ToLower(strings.TrimSpace(c.RateMode))
	switch c.RateMode {
	case "", "shaper":
		c.RateMode = "shaper"
	case "policer":
	default:
		return nil, nil, fmt.Errorf("unknown rate-mode %q (want shaper or policer)", c.RateMode)
	}
	c.LossOrder = strings.ToLower(strings.TrimSpace(c.LossOrder))
	switch c.LossOrder {
	case "", "rate_first":
		c.LossOrder = "rate_first"
	case "drop_first":
	default:
		return nil, nil, fmt.Errorf("unknown loss-order %q (want rate_first or drop_first)", c.LossOrder)
	}
	for _, f := range []struct {
		name string
		val  float64
	}{
		{"up-rate-mbps", c.UpRateMbps},
		{"down-rate-mbps", c.DownRateMbps},
		{"up-delay-ms", c.UpDelayMs},
		{"down-delay-ms", c.DownDelayMs},
		{"up-jitter-ms", c.UpJitterMs},
		{"down-jitter-ms", c.DownJitterMs},
	} {
		if math.IsNaN(f.val) || math.IsInf(f.val, 0) || f.val < 0 {
			return nil, nil, fmt.Errorf("%s must be finite and >= 0, got %v", f.name, f.val)
		}
	}
	for _, f := range []struct {
		name string
		val  float64
	}{
		{"up-loss-pct", c.UpLossPct},
		{"down-loss-pct", c.DownLossPct},
	} {
		if math.IsNaN(f.val) || math.IsInf(f.val, 0) || f.val < 0 || f.val > 100 {
			return nil, nil, fmt.Errorf("%s must be in [0, 100], got %v", f.name, f.val)
		}
	}
	for _, f := range []struct {
		name string
		val  float64
	}{
		{"up-loss-corr", c.UpLossCorr},
		{"down-loss-corr", c.DownLossCorr},
	} {
		if math.IsNaN(f.val) || math.IsInf(f.val, 0) || f.val < 0 || f.val > 0.99 {
			return nil, nil, fmt.Errorf("%s must be in [0, 0.99], got %v", f.name, f.val)
		}
	}
	if math.IsNaN(c.QueueDepthMs) || math.IsInf(c.QueueDepthMs, 0) || c.QueueDepthMs < 0 {
		return nil, nil, fmt.Errorf("queue-depth-ms must be finite and >= 0, got %v", c.QueueDepthMs)
	}
	if c.QueueDepthMs == 0 {
		c.QueueDepthMs = defaultQueueDepthMs
	}
	if c.BurstBytes < 0 {
		return nil, nil, fmt.Errorf("burst-bytes must be >= 0, got %d", c.BurstBytes)
	}
	if c.Bytes < 0 {
		return nil, nil, fmt.Errorf("bytes must be >= 0, got %d", c.Bytes)
	}
	if c.Duration < 0 {
		return nil, nil, fmt.Errorf("duration must be >= 0, got %v", c.Duration)
	}
	if c.Timeout < 0 {
		return nil, nil, fmt.Errorf("timeout must be >= 0, got %v", c.Timeout)
	}
	if c.ShortBytes <= 0 {
		c.ShortBytes = defaultShortBytes
	}
	if c.ShortInterval <= 0 {
		c.ShortInterval = defaultShortInterval
	}
	if c.Bursts <= 0 {
		c.Bursts = defaultBursts
	}
	if c.BurstPause < 0 {
		return nil, nil, fmt.Errorf("burst-pause must be >= 0, got %v", c.BurstPause)
	}
	if c.DgramCount <= 0 {
		c.DgramCount = defaultDgramCount
	}
	if c.DgramBytes <= 0 {
		c.DgramBytes = defaultDgramBytes
	}
	if c.DgramBytes < dgramHeaderSize {
		return nil, nil, fmt.Errorf("dgram-bytes %d must be >= %d", c.DgramBytes, dgramHeaderSize)
	}
	if c.DgramInterval <= 0 {
		c.DgramInterval = defaultDgramInterval
	}
	c.PathSkew = strings.TrimSpace(c.PathSkew)
	if c.PathSkew != "" {
		skew, err = netem.ParseSkewList(c.PathSkew)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid path-skew: %w", err)
		}
	}
	c.Schedule = strings.TrimSpace(c.Schedule)
	if c.Schedule != "" {
		steps, err = netem.ParseSteps(c.Schedule)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid schedule: %w", err)
		}
	}
	return skew, steps, nil
}

func newBaseResult(cfg Config) Result {
	targetBytes, targetDur := cfg.resolvedTargets()
	res := Result{
		SchemaVersion:    schemaVersionV2,
		Layer:            layerRelayUDP,
		Backend:          backendNetemUDP,
		Workload:         cfg.Workload,
		Direction:        workloadDirection(cfg.Workload),
		Transport:        "udp",
		MaxWire:          cfg.MaxWire,
		PathsRequested:   cfg.Paths,
		PathMode:         cfg.PathMode,
		StreamsRequested: cfg.Streams,
		NoTailRepair:     cfg.NoTailRepair,
		RateMode:         cfg.RateMode,
		LossOrder:        cfg.LossOrder,
		UpRateMbps:       cfg.UpRateMbps,
		DownRateMbps:     cfg.DownRateMbps,
		UpDelayMs:        cfg.UpDelayMs,
		DownDelayMs:      cfg.DownDelayMs,
		UpJitterMs:       cfg.UpJitterMs,
		DownJitterMs:     cfg.DownJitterMs,
		UpLossPct:        cfg.UpLossPct,
		DownLossPct:      cfg.DownLossPct,
		UpLossCorr:       cfg.UpLossCorr,
		DownLossCorr:     cfg.DownLossCorr,
		QueueDepthMs:     cfg.QueueDepthMs,
		BurstBytes:       cfg.BurstBytes,
		PathSkew:         strings.TrimSpace(cfg.PathSkew),
		Schedule:         strings.TrimSpace(cfg.Schedule),
		TargetBytes:      targetBytes,
		DurationTargetS:  roundFloat(targetDur.Seconds(), 6),
		GOMAXPROCS:       runtime.GOMAXPROCS(0),
		ProfileEnabled:   cfg.ProfileEnabled,
		Seed:             cfg.Seed,
		Repeat:           cfg.Repeat,
		Arm:              cfg.Arm,
		UpstreamSHA:      upstreamSHA,
		UpstreamVersion:  version.String("relaybench"),
		DriverSHA:        driverSHA,
		DriverContentSHA: driverContentSHA,
		NetemVersion:     netemVersion,
		NetemContentSHA:  netemContentSHA,
		GoVersion:        runtime.Version(),
		PatchSHA:         patchSHA,
		BuildTags:        effectiveBuildTags(),
		Status:           "error",
		PathStats:        []PathStatRecord{},
		EmulatorStats:    []EmulatorStatRecord{},
		RouteStats:       []RouteStatRecord{},
		CPUScope:         cpuScopeSingle,
	}
	switch cfg.Workload {
	case "bulk_plus_short":
		res.ShortBytes = cfg.ShortBytes
		res.ShortIntervalMs = roundFloat(durationMs(cfg.ShortInterval), 3)
	case "repeat_burst":
		res.Bursts = cfg.Bursts
		res.BurstPauseMs = roundFloat(durationMs(cfg.BurstPause), 3)
	case "datagram":
		res.BgDL = cfg.BgDL
		res.DgramBytes = cfg.DgramBytes
		res.DgramIntervalMs = roundFloat(durationMs(cfg.DgramInterval), 3)
		if cfg.Duration == 0 {
			res.DgramCount = cfg.DgramCount
		}
	}
	return res
}

func roundFloat(v float64, decimals int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	scale := math.Pow10(decimals)
	return math.Round(v*scale) / scale
}

func durationMs(d time.Duration) float64 {
	if d < 0 {
		return 0
	}
	return float64(d) / float64(time.Millisecond)
}

func intPtr(v int) *int             { return &v }
func int64Ptr(v int64) *int64       { return &v }
func float64Ptr(v float64) *float64 { return &v }

// percentileMs returns the q-th quantile (q in [0, 1]) using nearest-rank on a
// sorted copy of samples. Returns nil when samples is empty.
func percentileMs(samples []float64, q float64) *float64 {
	if len(samples) == 0 {
		return nil
	}
	cp := slices.Clone(samples)
	slices.Sort(cp)
	idx := int(math.Ceil(q*float64(len(cp)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return float64Ptr(roundFloat(cp[idx], 3))
}

func computeWireOverheadIPv4(upPkts, upBytes, downPkts, downBytes uint64, appBytes int64) float64 {
	if appBytes <= 0 {
		return 0
	}
	wireUp := float64(upBytes) + 28.0*float64(upPkts)
	wireDown := float64(downBytes) + 28.0*float64(downPkts)
	return (wireUp + wireDown) / float64(appBytes)
}
