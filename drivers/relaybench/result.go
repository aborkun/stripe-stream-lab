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

	defaultSmallDLBytes       int64 = 64 << 10  // 64 KiB
	defaultBulkBytes          int64 = 4 << 20   // 4 MiB
	defaultBurstBytes         int64 = 256 << 10 // 256 KiB (matches stream haste firstBurst)
	defaultSmallThenPageBytes int64 = 100 << 10 // 100 KiB page behind small lead packet
	defaultShortBytes         int64 = 64 << 10  // 64 KiB
	defaultLeadBytes          int64 = 60        // 60 B small lead response (e.g., DNS reply / FIN)
	defaultMaxWire            int   = 1452
	defaultQueueDepthMs             = 80.0
	defaultDgramBytes         int   = 256
	defaultDgramCount         int   = 30
	defaultDgramInterval            = 20 * time.Millisecond
	defaultDgramClass               = "non-quic"
	defaultShortInterval            = 250 * time.Millisecond
	defaultBursts             int   = 3
	defaultBurstPause               = 500 * time.Millisecond
	defaultLeadGap                  = 4 * time.Millisecond
	defaultBulkPlusShort            = 3 * time.Second
	defaultHandshakeRuns      int   = 10
	defaultRouteSkew                = "flow"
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

	// Link-layer FEC / Reorder / CC controls (shared defaults with optional
	// per-side overrides for asymmetric v313 UDP split matrices).
	FEC           bool
	FECHARQ       bool
	Reorder       bool
	CC            bool
	ClientFEC     *bool
	ServerFEC     *bool
	ClientReorder *bool
	ServerReorder *bool
	ClientCC      *bool
	ServerCC      *bool

	Bytes         int64
	Duration      time.Duration
	Timeout       time.Duration
	ShortBytes    int64
	ShortInterval time.Duration
	Bursts        int
	BurstPause    time.Duration
	LeadBytes     int64
	LeadGap       time.Duration
	DgramCount    int
	DgramBytes    int
	DgramInterval time.Duration
	DgramClass    string
	DgramLead     time.Duration
	BgDL          bool
	HandshakeRuns int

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
	UpMTU        int
	DownMTU      int
	PathSkew     string
	RouteSkew    string
	Schedule     string

	ProfileEnabled bool
	Verbose        bool
}

// DefaultConfig returns the backward-compatible closed-loop defaults.
func DefaultConfig() Config {
	return Config{
		Workload:      "small_dl",
		Seed:          42,
		Streams:       true,
		MaxWire:       defaultMaxWire,
		Paths:         1,
		PathMode:      "single",
		FECHARQ:       true,
		RateMode:      "shaper",
		LossOrder:     "rate_first",
		QueueDepthMs:  defaultQueueDepthMs,
		RouteSkew:     defaultRouteSkew,
		Bursts:        defaultBursts,
		BurstPause:    defaultBurstPause,
		DgramCount:    defaultDgramCount,
		DgramBytes:    defaultDgramBytes,
		DgramInterval: defaultDgramInterval,
		DgramClass:    defaultDgramClass,
	}
}

func resolveSideBool(override *bool, shared bool) bool {
	if override != nil {
		return *override
	}
	return shared
}

func (c Config) effectiveClientFEC() bool     { return resolveSideBool(c.ClientFEC, c.FEC) }
func (c Config) effectiveServerFEC() bool     { return resolveSideBool(c.ServerFEC, c.FEC) }
func (c Config) effectiveClientReorder() bool { return resolveSideBool(c.ClientReorder, c.Reorder) }
func (c Config) effectiveServerReorder() bool { return resolveSideBool(c.ServerReorder, c.Reorder) }
func (c Config) effectiveClientCC() bool      { return resolveSideBool(c.ClientCC, c.CC) }
func (c Config) effectiveServerCC() bool      { return resolveSideBool(c.ServerCC, c.CC) }

func (c Config) effectiveFECHARQ() bool {
	return c.FECHARQ && (c.effectiveClientFEC() || c.effectiveServerFEC())
}

func (c Config) effectiveScheduleAnchor() string {
	if strings.TrimSpace(c.Schedule) == "" {
		return ""
	}
	if c.Workload != "handshake" && netemSupportsResetScheduleClock() {
		return "post_handshake"
	}
	return "emulator_start"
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
// Optional workload metrics and platform-dependent runtime metrics use pointer
// types without omitempty so unused or unavailable values always serialize as
// JSON null, never 0.
type Result struct {
	// Section A: Comparison conditions (full normalized effective config for case_hash v2.2).
	SchemaVersion       int     `json:"schema_version"`
	Layer               string  `json:"layer"`
	Backend             string  `json:"backend"`
	Workload            string  `json:"workload"`
	Direction           string  `json:"direction"`
	Transport           string  `json:"transport"`
	MaxWire             int     `json:"max_wire"`
	PathsRequested      int     `json:"paths_requested"`
	PathMode            string  `json:"path_mode"`
	StreamsRequested    bool    `json:"streams_requested"`
	NoTailRepair        bool    `json:"no_tail_repair"`
	ClientFEC           bool    `json:"client_fec"`
	ServerFEC           bool    `json:"server_fec"`
	FECHARQ             bool    `json:"fec_harq"`
	ClientReorder       bool    `json:"client_reorder"`
	ServerReorder       bool    `json:"server_reorder"`
	ClientCC            bool    `json:"client_cc"`
	ServerCC            bool    `json:"server_cc"`
	RateMode            string  `json:"rate_mode"`
	LossOrder           string  `json:"loss_order"`
	UpRateMbps          float64 `json:"up_rate_mbps"`
	DownRateMbps        float64 `json:"down_rate_mbps"`
	UpDelayMs           float64 `json:"up_delay_ms"`
	DownDelayMs         float64 `json:"down_delay_ms"`
	UpJitterMs          float64 `json:"up_jitter_ms"`
	DownJitterMs        float64 `json:"down_jitter_ms"`
	UpLossPct           float64 `json:"up_loss_pct"`
	DownLossPct         float64 `json:"down_loss_pct"`
	UpLossCorr          float64 `json:"up_loss_corr"`
	DownLossCorr        float64 `json:"down_loss_corr"`
	QueueDepthMs        float64 `json:"queue_depth_ms"`
	BurstBytes          int     `json:"burst_bytes"`
	UpMTU               int     `json:"up_mtu"`
	DownMTU             int     `json:"down_mtu"`
	PathSkew            string  `json:"path_skew"`
	RouteSkew           string  `json:"route_skew"`
	Schedule            string  `json:"schedule"`
	ScheduleClockAnchor string  `json:"schedule_clock_anchor"`
	TargetBytes         int64   `json:"target_bytes"`
	DurationTargetS     float64 `json:"duration_target_s"`
	BgDL                bool    `json:"bg_dl"`
	BgTargetBytes       int64   `json:"bg_target_bytes"`
	ShortBytes          int64   `json:"short_bytes"`
	ShortIntervalMs     float64 `json:"short_interval_ms"`
	Bursts              int     `json:"bursts"`
	BurstPauseMs        float64 `json:"burst_pause_ms"`
	LeadBytes           int64   `json:"lead_bytes"`
	LeadGapMs           float64 `json:"lead_gap_ms"`
	DgramBytes          int     `json:"dgram_bytes"`
	DgramCount          int     `json:"dgram_count"`
	DgramIntervalMs     float64 `json:"dgram_interval_ms"`
	DgramClass          string  `json:"dgram_class"`
	DgramLeadMs         float64 `json:"dgram_lead_ms"`
	HandshakeRuns       int     `json:"handshake_runs"`
	GOMAXPROCS          int     `json:"gomaxprocs"`
	ProfileEnabled      bool    `json:"profile_enabled"`

	// Section B: Identity, provenance, and status (outside case_hash).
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

	// Section C: Core and supplementary runtime observations (outside case_hash).
	AppBytes             int64    `json:"app_bytes"`
	BytesVerified        bool     `json:"bytes_verified"`
	HandshakeMs          float64  `json:"handshake_ms"`
	TTFBMs               float64  `json:"ttfb_ms"`
	TransferMs           float64  `json:"transfer_ms"`
	DurationS            float64  `json:"duration_s"`
	GoodputMbps          float64  `json:"goodput_mbps"`
	LinkUpPkts           uint64   `json:"link_up_pkts"`
	LinkUpBytes          uint64   `json:"link_up_bytes"`
	LinkDownPkts         uint64   `json:"link_down_pkts"`
	LinkDownBytes        uint64   `json:"link_down_bytes"`
	WireOverheadIPv4     float64  `json:"wire_overhead_ipv4"`
	LossDropUp           uint64   `json:"loss_drop_up"`
	LossDropDown         uint64   `json:"loss_drop_down"`
	QueueDropUp          uint64   `json:"queue_drop_up"`
	QueueDropDown        uint64   `json:"queue_drop_down"`
	MTUDropUp            uint64   `json:"mtu_drop_up"`
	MTUDropDown          uint64   `json:"mtu_drop_down"`
	SockDropUp           uint64   `json:"sock_drop_up"`
	SockDropDown         uint64   `json:"sock_drop_down"`
	UserCPUMsPerMiB      *float64 `json:"user_cpu_ms_per_mib"`
	SysCPUMsPerMiB       *float64 `json:"sys_cpu_ms_per_mib"`
	CPUScope             string   `json:"cpu_scope"`
	EffectiveMaxWire     int      `json:"effective_max_wire"`
	ClientMinRTTMs       *float64 `json:"client_min_rtt_ms"`
	GOMAXPROCSAfterStart *int     `json:"gomaxprocs_after_start"`
	GOMAXPROCSDrifted    bool     `json:"gomaxprocs_drifted"`
	ClientSORcvBufBytes  *int     `json:"client_so_rcvbuf_bytes"`
	PQSecured            *bool    `json:"pq_secured"`
	FECDelivered         *uint64  `json:"fec_delivered"`
	FECRecovered         *uint64  `json:"fec_recovered"`

	// Section D: Optional workload-specific metrics (must be JSON null when unused).
	DLAppBytes     *int64   `json:"dl_app_bytes"`
	ULAppBytes     *int64   `json:"ul_app_bytes"`
	DLGoodputMbps  *float64 `json:"dl_goodput_mbps"`
	ULGoodputMbps  *float64 `json:"ul_goodput_mbps"`
	ShortScheduled *int     `json:"short_scheduled"`
	ShortStarted   *int     `json:"short_started"`
	ShortTotal     *int     `json:"short_total"`
	ShortOK        *int     `json:"short_ok"`
	ShortSkipped   *int     `json:"short_skipped"`
	ShortFailed    *int     `json:"short_failed"`
	ShortP50Ms     *float64 `json:"short_p50_ms"`
	ShortP99Ms     *float64 `json:"short_p99_ms"`
	PageBodyMs     *float64 `json:"page_body_ms"`
	DgramSent      *int     `json:"dgram_sent"`
	DgramRecv      *int     `json:"dgram_recv"`
	DgramLossPct   *float64 `json:"dgram_loss_pct"`
	DgramP95Ms     *float64 `json:"dgram_p95_ms"`
	DgramP99Ms     *float64 `json:"dgram_p99_ms"`
	DgramP999Ms    *float64 `json:"dgram_p999_ms"`
	DgramEchoBytes *int64   `json:"dgram_echo_bytes"`
	BgAppBytes     *int64   `json:"bg_app_bytes"`
	BgGoodputMbps  *float64 `json:"bg_goodput_mbps"`
	BgTTFBMs       *float64 `json:"bg_ttfb_ms"`
	BgTransferMs   *float64 `json:"bg_transfer_ms"`
	HSP50Ms        *float64 `json:"hs_p50_ms"`
	HSP95Ms        *float64 `json:"hs_p95_ms"`
	HSMaxMs        *float64 `json:"hs_max_ms"`
	HSOK           *int     `json:"hs_ok"`
	PQSecuredOK    *int     `json:"pq_secured_ok"`
}

func workloadDirection(workload string) string {
	switch workload {
	case "bulk_ul":
		return "up"
	case "datagram", "bidi_bulk", "handshake":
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
	case "bidi_bulk":
		if c.Duration > 0 {
			return 0, c.Duration
		}
		if c.Bytes > 0 {
			// Both download and upload streams each transfer c.Bytes.
			return 2 * c.Bytes, 0
		}
		return 0, defaultBulkPlusShort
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
		lead := max(c.LeadBytes, 0)
		return (perBurst + lead) * int64(bursts), 0
	case "small_then_page":
		perBurst := c.Bytes
		if perBurst <= 0 {
			perBurst = defaultSmallThenPageBytes
		}
		bursts := c.Bursts
		if bursts <= 0 {
			bursts = defaultBursts
		}
		lead := c.LeadBytes
		if lead <= 0 {
			lead = defaultLeadBytes
		}
		return (perBurst + lead) * int64(bursts), 0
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
	case "handshake":
		return 0, 0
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
	if c.Workload == "repeat_burst" || c.Workload == "small_then_page" {
		pauseTotal := time.Duration(max(c.Bursts-1, 0)) * c.BurstPause
		if want := pauseTotal + 30*time.Second; want > base {
			base = want
		}
	}
	if c.Workload == "datagram" && c.DgramLead > 0 {
		if want := c.DgramLead + 30*time.Second; want > base {
			base = want
		}
	}
	if c.Workload == "handshake" {
		runs := c.HandshakeRuns
		if runs <= 0 {
			runs = defaultHandshakeRuns
		}
		if want := time.Duration(runs)*5*time.Second + 15*time.Second; want > base {
			base = want
		}
	}
	return base
}

func (c *Config) normalizeAndValidate() (skew []time.Duration, steps []netem.PathStep, err error) {
	c.Workload = strings.ToLower(strings.TrimSpace(c.Workload))
	switch c.Workload {
	case "small_dl", "bulk_dl", "bulk_ul", "bidi_bulk", "bulk_plus_short", "repeat_burst", "small_then_page", "datagram", "handshake":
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
	c.RouteSkew = strings.ToLower(strings.TrimSpace(c.RouteSkew))
	switch c.RouteSkew {
	case "", "flow":
		c.RouteSkew = "flow"
	case "fixed":
	default:
		return nil, nil, fmt.Errorf("unknown route-skew %q (want flow or fixed)", c.RouteSkew)
	}
	c.DgramClass = strings.ToLower(strings.TrimSpace(c.DgramClass))
	switch c.DgramClass {
	case "", "non-quic":
		c.DgramClass = "non-quic"
	case "quic":
	default:
		return nil, nil, fmt.Errorf("unknown dgram-class %q (want non-quic or quic)", c.DgramClass)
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
	for _, m := range []struct {
		name string
		val  int
	}{
		{"up-mtu", c.UpMTU},
		{"down-mtu", c.DownMTU},
	} {
		if m.val < 0 || (m.val > 0 && (m.val < 64 || m.val > 65507)) {
			return nil, nil, fmt.Errorf("%s must be 0 or in [64, 65507], got %d", m.name, m.val)
		}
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
	if c.ShortBytes < 0 {
		return nil, nil, fmt.Errorf("short-bytes must be >= 0, got %d", c.ShortBytes)
	}
	if c.ShortInterval < 0 {
		return nil, nil, fmt.Errorf("short-interval must be >= 0, got %v", c.ShortInterval)
	}
	switch c.Workload {
	case "bulk_plus_short":
		if c.ShortBytes == 0 {
			c.ShortBytes = defaultShortBytes
		}
		if c.ShortInterval == 0 {
			c.ShortInterval = defaultShortInterval
		}
	case "bidi_bulk":
		if c.ShortBytes > 0 || c.ShortInterval > 0 {
			if c.ShortBytes == 0 {
				c.ShortBytes = defaultShortBytes
			}
			if c.ShortInterval == 0 {
				c.ShortInterval = defaultShortInterval
			}
		}
	}
	if c.Bursts <= 0 {
		c.Bursts = defaultBursts
	}
	if c.BurstPause < 0 {
		return nil, nil, fmt.Errorf("burst-pause must be >= 0, got %v", c.BurstPause)
	}
	if c.LeadBytes < 0 {
		return nil, nil, fmt.Errorf("lead-bytes must be >= 0, got %d", c.LeadBytes)
	}
	if c.LeadGap < 0 {
		return nil, nil, fmt.Errorf("lead-gap must be >= 0, got %v", c.LeadGap)
	}
	if c.Workload == "small_then_page" {
		if c.Bytes == 0 {
			c.Bytes = defaultSmallThenPageBytes
		}
		if c.LeadBytes == 0 {
			c.LeadBytes = defaultLeadBytes
		}
		if c.LeadGap == 0 {
			c.LeadGap = defaultLeadGap
		}
	} else if c.Workload == "repeat_burst" && c.LeadGap > 0 && c.LeadBytes == 0 {
		return nil, nil, fmt.Errorf("lead-gap %v requires -lead-bytes > 0 on repeat_burst", c.LeadGap)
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
	if c.DgramLead < 0 {
		return nil, nil, fmt.Errorf("dgram-lead must be >= 0, got %v", c.DgramLead)
	}
	if c.Workload == "datagram" && c.DgramLead > 0 && !c.BgDL {
		return nil, nil, fmt.Errorf("dgram-lead %v requires -bg-dl on datagram workload", c.DgramLead)
	}
	if c.HandshakeRuns < 0 {
		return nil, nil, fmt.Errorf("handshake-runs must be >= 0, got %d", c.HandshakeRuns)
	}
	if c.Workload == "handshake" && c.HandshakeRuns == 0 {
		c.HandshakeRuns = defaultHandshakeRuns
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
		SchemaVersion:       schemaVersionV2,
		Layer:               layerRelayUDP,
		Backend:             backendNetemUDP,
		Workload:            cfg.Workload,
		Direction:           workloadDirection(cfg.Workload),
		Transport:           "udp",
		MaxWire:             cfg.MaxWire,
		PathsRequested:      cfg.Paths,
		PathMode:            cfg.PathMode,
		StreamsRequested:    cfg.Streams,
		NoTailRepair:        cfg.NoTailRepair,
		ClientFEC:           cfg.effectiveClientFEC(),
		ServerFEC:           cfg.effectiveServerFEC(),
		FECHARQ:             cfg.effectiveFECHARQ(),
		ClientReorder:       cfg.effectiveClientReorder(),
		ServerReorder:       cfg.effectiveServerReorder(),
		ClientCC:            cfg.effectiveClientCC(),
		ServerCC:            cfg.effectiveServerCC(),
		RateMode:            cfg.RateMode,
		LossOrder:           cfg.LossOrder,
		UpRateMbps:          cfg.UpRateMbps,
		DownRateMbps:        cfg.DownRateMbps,
		UpDelayMs:           cfg.UpDelayMs,
		DownDelayMs:         cfg.DownDelayMs,
		UpJitterMs:          cfg.UpJitterMs,
		DownJitterMs:        cfg.DownJitterMs,
		UpLossPct:           cfg.UpLossPct,
		DownLossPct:         cfg.DownLossPct,
		UpLossCorr:          cfg.UpLossCorr,
		DownLossCorr:        cfg.DownLossCorr,
		QueueDepthMs:        cfg.QueueDepthMs,
		BurstBytes:          cfg.BurstBytes,
		UpMTU:               cfg.UpMTU,
		DownMTU:             cfg.DownMTU,
		PathSkew:            strings.TrimSpace(cfg.PathSkew),
		RouteSkew:           cfg.RouteSkew,
		Schedule:            strings.TrimSpace(cfg.Schedule),
		ScheduleClockAnchor: cfg.effectiveScheduleAnchor(),
		TargetBytes:         targetBytes,
		DurationTargetS:     roundFloat(targetDur.Seconds(), 6),
		GOMAXPROCS:          runtime.GOMAXPROCS(0),
		ProfileEnabled:      cfg.ProfileEnabled,
		Seed:                cfg.Seed,
		Repeat:              cfg.Repeat,
		Arm:                 cfg.Arm,
		UpstreamSHA:         upstreamSHA,
		UpstreamVersion:     version.String("relaybench"),
		DriverSHA:           driverSHA,
		DriverContentSHA:    driverContentSHA,
		NetemVersion:        netemVersion,
		NetemContentSHA:     netemContentSHA,
		GoVersion:           runtime.Version(),
		PatchSHA:            patchSHA,
		BuildTags:           effectiveBuildTags(),
		Status:              "error",
		PathStats:           []PathStatRecord{},
		EmulatorStats:       []EmulatorStatRecord{},
		RouteStats:          []RouteStatRecord{},
		CPUScope:            cpuScopeSingle,
	}
	switch cfg.Workload {
	case "bulk_plus_short":
		res.ShortBytes = cfg.ShortBytes
		res.ShortIntervalMs = roundFloat(durationMs(cfg.ShortInterval), 3)
	case "bidi_bulk":
		if cfg.ShortBytes > 0 {
			res.ShortBytes = cfg.ShortBytes
			res.ShortIntervalMs = roundFloat(durationMs(cfg.ShortInterval), 3)
		}
	case "repeat_burst", "small_then_page":
		res.Bursts = cfg.Bursts
		res.BurstPauseMs = roundFloat(durationMs(cfg.BurstPause), 3)
		if cfg.LeadBytes > 0 {
			res.LeadBytes = cfg.LeadBytes
			res.LeadGapMs = roundFloat(durationMs(cfg.LeadGap), 3)
		}
	case "datagram":
		res.BgDL = cfg.BgDL
		res.DgramBytes = cfg.DgramBytes
		res.DgramIntervalMs = roundFloat(durationMs(cfg.DgramInterval), 3)
		res.DgramClass = cfg.DgramClass
		if cfg.BgDL {
			res.DgramLeadMs = roundFloat(durationMs(cfg.DgramLead), 3)
			if cfg.Bytes > 0 {
				res.BgTargetBytes = cfg.Bytes
			}
		}
		if cfg.Duration == 0 {
			res.DgramCount = cfg.DgramCount
		}
	case "handshake":
		res.HandshakeRuns = cfg.HandshakeRuns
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

func boolPtr(v bool) *bool          { return &v }
func intPtr(v int) *int             { return &v }
func int64Ptr(v int64) *int64       { return &v }
func uint64Ptr(v uint64) *uint64    { return &v }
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
