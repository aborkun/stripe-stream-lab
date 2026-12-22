// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Command splitbench runs isolated 3-process (TX, RX, link) benchmarks over
// real OS UDP loopback sockets. Separating sender, receiver, and network
// emulator into distinct OS processes prevents cross-role CPU, GC, and
// scheduler interference and reports independent per-role user/sys ms/MiB,
// monotonic elapsed duration, batch/GSO telemetry, Linux /proc/net/snmp UDP
// buffer error deltas, and Linux /proc/stat CPU steal percentage.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	netem "github.com/aborkun/netem-udp"
	"github.com/aborkun/stripe-stream-lab/internal/benchio"
	"github.com/aborkun/stripe-stream-lab/stream"
)

type splitOpts struct {
	role           string
	target         string
	rateMode       string
	dropFirst      bool
	rates          []float64
	losses         []float64
	lossCorr       float64
	rtt            time.Duration
	jitter         time.Duration
	queue          time.Duration
	burstBytes     int
	bidir          bool
	revRate        float64
	revLoss        float64 // < 0 means inherit forward loss
	revRTTExtra    time.Duration
	revQueue       time.Duration // <= 0 means inherit forward queue
	sockBuf        int
	streams        int
	asyncRebuild   bool
	rebuildWorkers int
	stripeMax      int
	codec          string
	tailRepair     bool
	recvClockOWD   bool
	fwdOWD         bool
	sendmmsg       bool
	gso            bool
	streamWinMB    int
	connWinMB      int
	mtu            int
	dur            time.Duration
	warmup         time.Duration
	seeds          []int64
	txCPU          int
	rxCPU          int
	linkCPU        int
	stripeStats    bool
	jsonOut        bool
	jsonlOut       bool
}

type splitResult struct {
	Mode           string   `json:"mode"`
	RateMode       string   `json:"rate_mode"`
	DropFirst      bool     `json:"drop_first"`
	Codec          string   `json:"codec"`
	Seed           int64    `json:"seed"`
	RateMbps       float64  `json:"rate_mbps"`
	RTTMs          float64  `json:"rtt_ms"`
	LossPct        float64  `json:"loss_pct"`
	LossCorr       float64  `json:"loss_corr,omitempty"`
	QueueMs        float64  `json:"queue_ms"`
	BurstBytes     int      `json:"burst_bytes,omitempty"`
	Bidir          bool     `json:"bidir,omitempty"`
	RevRateMbps    float64  `json:"rev_rate_mbps,omitempty"`
	RevLossPct     *float64 `json:"rev_loss_pct,omitempty"`
	RevRTTExtraMs  float64  `json:"rev_rtt_extra_ms,omitempty"`
	RevQueueMs     float64  `json:"rev_queue_ms,omitempty"`
	Streams        int      `json:"streams"`
	AsyncRebuild   bool     `json:"async_rebuild"`
	RebuildWorkers int      `json:"rebuild_workers"`
	StripeMax      int      `json:"stripe_max"`
	StreamWinMB    int      `json:"stream_win_mb"`
	ConnWinMB      int      `json:"conn_win_mb"`
	TailRepair     bool     `json:"tail_repair"`

	DurationSec     float64 `json:"duration_sec"`
	TXDurationSec   float64 `json:"tx_duration_sec"`
	RXDurationSec   float64 `json:"rx_duration_sec"`
	LinkDurationSec float64 `json:"link_duration_sec"`

	GoodputMbps    float64  `json:"goodput_mbps"`
	GoodputMiB     float64  `json:"goodput_mib"`
	RevGoodputMbps *float64 `json:"rev_goodput_mbps,omitempty"`
	RevGoodputMiB  *float64 `json:"rev_goodput_mib,omitempty"`
	WireRatio      float64  `json:"wire_ratio"`
	RevWireRatio   *float64 `json:"rev_wire_ratio,omitempty"`
	FwdIPRatio     float64  `json:"fwd_ip_ratio"`
	BidirIPRatio   float64  `json:"bidir_ip_ratio"`
	FwdIPBytes     uint64   `json:"fwd_ip_bytes"`
	RevIPBytes     uint64   `json:"rev_ip_bytes"`
	FwdPackets     uint64   `json:"fwd_packets"`
	RevPackets     uint64   `json:"rev_packets"`

	// Combined endpoint (TX + RX, excluding link emulator) CPU metrics.
	CPUPct          float64 `json:"cpu_pct"`
	CPUMsPerMiB     float64 `json:"cpu_ms_per_mib"`
	UserCPUMsPerMiB float64 `json:"user_cpu_ms_per_mib"`
	SysCPUMsPerMiB  float64 `json:"sys_cpu_ms_per_mib"`

	// Independent per-process CPU metrics.
	TXCPUPct          float64 `json:"tx_cpu_pct"`
	TXCPUMsPerMiB     float64 `json:"tx_cpu_ms_per_mib"`
	TXUserCPUMsPerMiB float64 `json:"tx_user_cpu_ms_per_mib"`
	TXSysCPUMsPerMiB  float64 `json:"tx_sys_cpu_ms_per_mib"`

	RXCPUPct          float64 `json:"rx_cpu_pct"`
	RXCPUMsPerMiB     float64 `json:"rx_cpu_ms_per_mib"`
	RXUserCPUMsPerMiB float64 `json:"rx_user_cpu_ms_per_mib"`
	RXSysCPUMsPerMiB  float64 `json:"rx_sys_cpu_ms_per_mib"`

	LinkCPUPct          float64 `json:"link_cpu_pct"`
	LinkCPUMsPerMiB     float64 `json:"link_cpu_ms_per_mib"`
	LinkUserCPUMsPerMiB float64 `json:"link_user_cpu_ms_per_mib"`
	LinkSysCPUMsPerMiB  float64 `json:"link_sys_cpu_ms_per_mib"`

	// Host OS telemetry (Linux /proc/net/snmp & /proc/stat; zero + false on non-Linux).
	SysMetricsAvailable bool    `json:"sys_metrics_available"`
	UDPRcvbufErrors     uint64  `json:"udp_rcvbuf_errors"`
	UDPSndbufErrors     uint64  `json:"udp_sndbuf_errors"`
	UDPInErrors         uint64  `json:"udp_in_errors"`
	CPUStealPct         float64 `json:"cpu_steal_pct"`

	// Link emulator counters.
	LinkUpRxPkts     uint64  `json:"link_up_rx_pkts"`
	LinkUpTxPkts     uint64  `json:"link_up_tx_pkts"`
	LinkUpLossDrop   uint64  `json:"link_up_loss_drop"`
	LinkUpQueueDrop  uint64  `json:"link_up_queue_drop"`
	LinkDownRxPkts   uint64  `json:"link_down_rx_pkts"`
	LinkDownTxPkts   uint64  `json:"link_down_tx_pkts"`
	LinkDownLossDrop uint64  `json:"link_down_loss_drop"`
	LinkDownQueueDrp uint64  `json:"link_down_queue_drop"`
	LinkSockDrop     uint64  `json:"link_sock_drop"`
	LinkQueueP50Ms   float64 `json:"link_queue_p50_ms,omitempty"`
	LinkQueueP95Ms   float64 `json:"link_queue_p95_ms,omitempty"`
	LinkQueueMaxMs   float64 `json:"link_queue_max_ms,omitempty"`
	LinkLossBurstMax uint64  `json:"link_loss_burst_max,omitempty"`

	// Top-level TX batch/GSO counters (matching cmd/bench field names).
	SendMmsg       bool    `json:"sendmmsg"`
	GSO            bool    `json:"gso"`
	BatchCalls     int64   `json:"batch_calls"`
	BatchSyscalls  int64   `json:"batch_syscalls"`
	BatchPkts      int64   `json:"batch_pkts"`
	PktsPerSyscall float64 `json:"pkts_per_syscall"`
	GSOBatches     int64   `json:"gso_batches"`
	GSOPkts        int64   `json:"gso_pkts"`
	GSOFallbacks   int64   `json:"gso_fallbacks"`

	// Receiver-side batch/GSO counters (ACKs + reverse traffic).
	RXBatchCalls     int64   `json:"rx_batch_calls"`
	RXBatchSyscalls  int64   `json:"rx_batch_syscalls"`
	RXBatchPkts      int64   `json:"rx_batch_pkts"`
	RXPktsPerSyscall float64 `json:"rx_pkts_per_syscall"`
	RXGSOBatches     int64   `json:"rx_gso_batches"`
	RXGSOPkts        int64   `json:"rx_gso_pkts"`
	RXGSOFallbacks   int64   `json:"rx_gso_fallbacks"`

	// Stream & FEC counters.
	Rebuilt            uint64  `json:"rebuilt"`
	RevRebuilt         *uint64 `json:"rev_rebuilt,omitempty"`
	RepairsSent        uint64  `json:"repairs_sent"`
	RepairsIn          uint64  `json:"repairs_in"`
	RepairsLate        uint64  `json:"repairs_late"`
	RepairsOver        uint64  `json:"repairs_over"`
	PTOs               uint64  `json:"ptos"`
	RevPTOs            *uint64 `json:"rev_ptos,omitempty"`
	StripesRebuilt     uint64  `json:"stripes_rebuilt,omitempty"`
	StripesH12         uint64  `json:"stripes_h12,omitempty"`
	StripesRankRetried uint64  `json:"stripes_rank_retried,omitempty"`
	RankDeficient      uint64  `json:"rank_deficient,omitempty"`
	StripesExtraRepair uint64  `json:"stripes_extra_repair,omitempty"`
	StripeSpanP50Ms    float64 `json:"stripe_span_p50_ms,omitempty"`
	StripeSpanP95Ms    float64 `json:"stripe_span_p95_ms,omitempty"`
	StripeSpanP99Ms    float64 `json:"stripe_span_p99_ms,omitempty"`
	StripeRepairP50Ms  float64 `json:"stripe_repair_p50_ms,omitempty"`
	StripeRepairP95Ms  float64 `json:"stripe_repair_p95_ms,omitempty"`
	StripeRepairP99Ms  float64 `json:"stripe_repair_p99_ms,omitempty"`

	// Receiver-clock forward OWD telemetry (populated when -recv-clock or -fwd-owd).
	RecvClockOWD    bool    `json:"recv_clock_owd,omitempty"`
	UseFwdOWD       bool    `json:"use_fwd_owd,omitempty"`
	FwdQueueP50Ms   float64 `json:"fwd_queue_p50_ms,omitempty"`
	FwdQueueMaxMs   float64 `json:"fwd_queue_max_ms,omitempty"`
	FwdQueueSamples uint64  `json:"fwd_queue_samples,omitempty"`
	FwdQueueInvalid uint64  `json:"fwd_queue_invalid,omitempty"`
	RecvRateMbps    float64 `json:"recv_rate_mbps,omitempty"`
	SendRateMbps    float64 `json:"send_rate_mbps,omitempty"`
}

// ---- IPC messages between coordinator and child processes ----

type childEvent struct {
	Event  string          `json:"event"` // "ready", "first_byte", "result"
	Addr   string          `json:"addr,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
}

type roleBatchReport struct {
	BatchCalls    int64 `json:"batch_calls"`
	BatchSyscalls int64 `json:"batch_syscalls"`
	BatchPkts     int64 `json:"batch_pkts"`
	GSOBatches    int64 `json:"gso_batches"`
	GSOPkts       int64 `json:"gso_pkts"`
	GSOFallbacks  int64 `json:"gso_fallbacks"`
}

type txReport struct {
	WallSec         float64         `json:"wall_sec"`
	UserSec         float64         `json:"user_sec"`
	SysSec          float64         `json:"sys_sec"`
	SentBytes       uint64          `json:"sent_bytes"`
	SentPackets     uint64          `json:"sent_packets"`
	RepairsSent     uint64          `json:"repairs_sent"`
	PTOs            uint64          `json:"ptos"`
	RevRecvBytes    int64           `json:"rev_recv_bytes"`
	RevRebuilt      uint64          `json:"rev_rebuilt"`
	FwdQueueP50Ms   float64         `json:"fwd_queue_p50_ms,omitempty"`
	FwdQueueMaxMs   float64         `json:"fwd_queue_max_ms,omitempty"`
	FwdQueueSamples uint64          `json:"fwd_queue_samples,omitempty"`
	FwdQueueInvalid uint64          `json:"fwd_queue_invalid,omitempty"`
	RecvRateMbps    float64         `json:"recv_rate_mbps,omitempty"`
	SendRateMbps    float64         `json:"send_rate_mbps,omitempty"`
	Batch           roleBatchReport `json:"batch"`
}

type rxReport struct {
	WallSec            float64         `json:"wall_sec"`
	UserSec            float64         `json:"user_sec"`
	SysSec             float64         `json:"sys_sec"`
	RecvBytes          int64           `json:"recv_bytes"`
	SentBytes          uint64          `json:"sent_bytes"`
	SentPackets        uint64          `json:"sent_packets"`
	Rebuilt            uint64          `json:"rebuilt"`
	RepairsIn          uint64          `json:"repairs_in"`
	RepairsLate        uint64          `json:"repairs_late"`
	RepairsOver        uint64          `json:"repairs_over"`
	RevPTOs            uint64          `json:"rev_ptos"`
	StripesRebuilt     uint64          `json:"stripes_rebuilt"`
	StripesH12         uint64          `json:"stripes_h12"`
	StripesRankRetried uint64          `json:"stripes_rank_retried"`
	RankDeficient      uint64          `json:"rank_deficient"`
	StripesExtraRepair uint64          `json:"stripes_extra_repair"`
	StripeSpanP50Ms    float64         `json:"stripe_span_p50_ms"`
	StripeSpanP95Ms    float64         `json:"stripe_span_p95_ms"`
	StripeSpanP99Ms    float64         `json:"stripe_span_p99_ms"`
	StripeRepairP50Ms  float64         `json:"stripe_repair_p50_ms"`
	StripeRepairP95Ms  float64         `json:"stripe_repair_p95_ms"`
	StripeRepairP99Ms  float64         `json:"stripe_repair_p99_ms"`
	Batch              roleBatchReport `json:"batch"`
}

type linkReport struct {
	WallSec       float64 `json:"wall_sec"`
	UserSec       float64 `json:"user_sec"`
	SysSec        float64 `json:"sys_sec"`
	UpRxPkts      uint64  `json:"up_rx_pkts"`
	UpTxPkts      uint64  `json:"up_tx_pkts"`
	UpLossDrop    uint64  `json:"up_loss_drop"`
	UpQueueDrop   uint64  `json:"up_queue_drop"`
	DownRxPkts    uint64  `json:"down_rx_pkts"`
	DownTxPkts    uint64  `json:"down_tx_pkts"`
	DownLossDrop  uint64  `json:"down_loss_drop"`
	DownQueueDrop uint64  `json:"down_queue_drop"`
	SockDrop      uint64  `json:"sock_drop"`
	QueueP50Ms    float64 `json:"queue_p50_ms"`
	QueueP95Ms    float64 `json:"queue_p95_ms"`
	QueueMaxMs    float64 `json:"queue_max_ms"`
	LossBurstMax  uint64  `json:"loss_burst_max"`
}

func main() {
	var (
		role           = flag.String("role", "", "internal child role: rx, link, or tx (empty runs coordinator)")
		target         = flag.String("target", "", "internal child target UDP host:port")
		rateMode       = flag.String("rate-mode", "fifo", "rate limiter mode: fifo or policer")
		dropFirst      = flag.Bool("drop-first", false, "apply transit loss before rate cap (default: rate cap before transit loss)")
		rate           = flag.Float64("rate", 100, "link rate in Mbps (ignored if -rates is set)")
		ratesFlag      = flag.String("rates", "", "comma-separated list of rates in Mbps")
		loss           = flag.Float64("loss", 0.20, "packet loss probability in [0, 1) (ignored if -losses is set)")
		lossesFlag     = flag.String("losses", "", "comma-separated list of loss probabilities")
		lossCorr       = flag.Float64("loss-corr", 0, "Gilbert-Elliott burst loss correlation in [0, 0.99]")
		rtt            = flag.Duration("rtt", 100*time.Millisecond, "round-trip base propagation delay")
		jitter         = flag.Duration("jitter", 0, "one-way uniform +/- jitter")
		queue          = flag.Duration("queue", 80*time.Millisecond, "FIFO queue depth (or policer burst horizon when -burst-bytes=0)")
		burstBytes     = flag.Int("burst-bytes", 0, "policer token-bucket burst size in bytes (0 = rate * queue)")
		bidir          = flag.Bool("bidir", false, "run simultaneous full-rate forward and reverse bulk transfer")
		revRate        = flag.Float64("rev-rate", 0, "reverse link rate override in Mbps (0 = inherit forward -rate)")
		revLoss        = flag.Float64("rev-loss", -1, "reverse packet loss override in [0, 1) (< 0 = inherit forward -loss)")
		revRTTExtra    = flag.Duration("rev-rtt-extra", 0, "extra one-way delay added to the reverse direction")
		revQueue       = flag.Duration("rev-queue", 0, "reverse FIFO queue depth override (0 = inherit -queue)")
		sockBuf        = flag.Int("sock-buf", 16<<20, "UDP socket SO_RCVBUF/SO_SNDBUF request in bytes for netem-udp (0 = 16 MiB, <0 = OS default)")
		streams        = flag.Int("streams", 1, "number of concurrent bulk streams")
		asyncRebuild   = flag.Bool("async-rebuild", false, "enable stream.Config.AsyncRebuild")
		rebuildWorkers = flag.Int("rebuild-workers", 0, "number of concurrent background FEC decode workers (>0 implies -async-rebuild)")
		stripeMax      = flag.Int("stripe-max", 0, "override stream.Config.MaxStripe (0 = 256)")
		codec          = flag.String("codec", "auto", "FEC stripe codec: half|full|h12|auto")
		tailRepair     = flag.Bool("tail-repair", true, "enable stream.Config.TailRepair")
		recvClockOWD   = flag.Bool("recv-clock", false, "emit fTallyClock (0x11) for receiver-clock forward OWD & delivery-rate observation (requires both peers to understand fTallyClock)")
		fwdOWD         = flag.Bool("fwd-owd", false, "feed receiver-clock forward-only OWD queue and delivery rate into BBR (implies -recv-clock; emits fTallyClock 0x11, requires peer support)")
		sendmmsg       = flag.Bool("sendmmsg", benchio.DefaultSendMmsg, "batch UDP socket writes with Linux sendmmsg")
		gso            = flag.Bool("gso", benchio.DefaultGSO, "coalesce equal-sized UDP packets with Linux UDP_SEGMENT")
		streamWinMB    = flag.Int("stream-win", 0, "per-stream receive window in MiB (0 = auto max(8, 3*BDP))")
		connWinMB      = flag.Int("conn-win", 0, "connection receive window in MiB (0 = 4 * stream-win)")
		mtu            = flag.Int("mtu", 1300, "maximum stream packet payload in bytes")
		dur            = flag.Duration("dur", 5*time.Second, "measurement duration per case")
		warmup         = flag.Duration("warmup", 2*time.Second, "warmup duration before measurement")
		seed           = flag.Int64("seed", 42, "deterministic RNG seed (ignored if -seeds is set)")
		seedsFlag      = flag.String("seeds", "", "comma-separated list of RNG seeds")
		txCPU          = flag.Int("tx-cpu", -1, "optional logical CPU core to pin TX process (-1 = unpinned, Linux)")
		rxCPU          = flag.Int("rx-cpu", -1, "optional logical CPU core to pin RX process (-1 = unpinned, Linux)")
		linkCPU        = flag.Int("link-cpu", -1, "optional logical CPU core to pin link process (-1 = unpinned, Linux)")
		stripeStats    = flag.Bool("stripe-stats", false, "collect per-stripe FEC recovery latency distributions on RX")
		jsonOut        = flag.Bool("json", false, "emit JSON instead of Markdown table")
		jsonlOut       = flag.Bool("jsonl", false, "emit one compact JSON object per line (JSONL)")
	)
	flag.Parse()

	async := *asyncRebuild || *rebuildWorkers > 0
	workers := *rebuildWorkers
	if async && workers <= 0 {
		workers = 1
	}

	opts := splitOpts{
		role:           strings.ToLower(strings.TrimSpace(*role)),
		target:         strings.TrimSpace(*target),
		rateMode:       strings.ToLower(strings.TrimSpace(*rateMode)),
		dropFirst:      *dropFirst,
		lossCorr:       *lossCorr,
		rtt:            *rtt,
		jitter:         *jitter,
		queue:          *queue,
		burstBytes:     *burstBytes,
		bidir:          *bidir,
		revRate:        *revRate,
		revLoss:        *revLoss,
		revRTTExtra:    *revRTTExtra,
		revQueue:       *revQueue,
		sockBuf:        *sockBuf,
		streams:        *streams,
		asyncRebuild:   async,
		rebuildWorkers: workers,
		stripeMax:      *stripeMax,
		codec:          strings.ToLower(strings.TrimSpace(*codec)),
		tailRepair:     *tailRepair,
		recvClockOWD:   *recvClockOWD || *fwdOWD,
		fwdOWD:         *fwdOWD,
		sendmmsg:       *sendmmsg,
		gso:            *gso,
		streamWinMB:    *streamWinMB,
		connWinMB:      *connWinMB,
		mtu:            *mtu,
		dur:            *dur,
		warmup:         *warmup,
		txCPU:          *txCPU,
		rxCPU:          *rxCPU,
		linkCPU:        *linkCPU,
		stripeStats:    *stripeStats,
		jsonOut:        *jsonOut,
		jsonlOut:       *jsonlOut,
	}

	if opts.rateMode != "fifo" && opts.rateMode != "policer" {
		fatalf("unknown -rate-mode %q (want fifo or policer)", opts.rateMode)
	}
	switch opts.codec {
	case "half", "full", "h12", "auto":
	default:
		fatalf("unknown -codec %q (want half, full, h12, or auto)", opts.codec)
	}
	if opts.streams <= 0 {
		fatalf("-streams must be > 0")
	}
	if opts.revRate < 0 {
		fatalf("invalid -rev-rate %v", opts.revRate)
	}
	if opts.revLoss >= 1 {
		fatalf("invalid -rev-loss %v", opts.revLoss)
	}
	if opts.rtt/2+opts.revRTTExtra < 0 {
		fatalf("invalid -rev-rtt-extra %v", opts.revRTTExtra)
	}
	if opts.revQueue < 0 {
		fatalf("invalid -rev-queue %v", opts.revQueue)
	}

	var err error
	if *ratesFlag != "" {
		opts.rates, err = benchio.ParseFloatList(*ratesFlag)
		if err != nil {
			fatalf("invalid -rates: %v", err)
		}
	} else {
		opts.rates = []float64{*rate}
	}
	if *lossesFlag != "" {
		opts.losses, err = benchio.ParseFloatList(*lossesFlag)
		if err != nil {
			fatalf("invalid -losses: %v", err)
		}
	} else {
		opts.losses = []float64{*loss}
	}
	if *seedsFlag != "" {
		opts.seeds, err = benchio.ParseInt64List(*seedsFlag)
		if err != nil {
			fatalf("invalid -seeds: %v", err)
		}
	} else {
		opts.seeds = []int64{*seed}
	}

	switch opts.role {
	case "":
		runCoordinator(opts)
	case "rx":
		if err := runRXChild(opts, opts.rates[0], opts.losses[0], opts.seeds[0]); err != nil {
			fatalf("rx: %v", err)
		}
	case "link":
		if err := runLinkChild(opts, opts.rates[0], opts.losses[0], opts.seeds[0]); err != nil {
			fatalf("link: %v", err)
		}
	case "tx":
		if err := runTXChild(opts, opts.rates[0], opts.losses[0], opts.seeds[0]); err != nil {
			fatalf("tx: %v", err)
		}
	default:
		fatalf("unknown -role %q", opts.role)
	}
}

// ---- Coordinator ----

func runCoordinator(opts splitOpts) {
	exe, err := os.Executable()
	if err != nil {
		fatalf("resolve executable: %v", err)
	}

	var results []splitResult
	var jsonlEnc *json.Encoder
	if opts.jsonlOut {
		jsonlEnc = json.NewEncoder(os.Stdout)
	}
	for _, r := range opts.rates {
		for _, l := range opts.losses {
			for _, s := range opts.seeds {
				res, err := runSplitCase(exe, opts, r, l, s)
				if err != nil {
					fatalf("case rate=%.0fM loss=%.2f seed=%d failed: %v", r, l, s, err)
				}
				if jsonlEnc != nil {
					if err := jsonlEnc.Encode(res); err != nil {
						fatalf("encode jsonl: %v", err)
					}
				}
				results = append(results, res)
			}
		}
	}

	if opts.jsonlOut {
		return
	}
	if opts.jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if len(results) == 1 {
			if err := enc.Encode(results[0]); err != nil {
				fatalf("encode json: %v", err)
			}
		} else {
			if err := enc.Encode(results); err != nil {
				fatalf("encode json: %v", err)
			}
		}
		return
	}
	printSplitMarkdownTable(results, opts.bidir)
}

type childProc struct {
	name     string
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	events   chan childEvent
	waitDone chan error

	stderrMu sync.Mutex
	stderr   bytes.Buffer
}

func startChild(exe, name string, args []string) (*childProc, error) {
	cmd := exec.Command(exe, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("%s stdin pipe: %w", name, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("%s stdout pipe: %w", name, err)
	}
	cp := &childProc{
		name:     name,
		cmd:      cmd,
		stdin:    stdin,
		events:   make(chan childEvent, 16),
		waitDone: make(chan error, 1),
	}
	cmd.Stderr = &lockedBuffer{mu: &cp.stderrMu, buf: &cp.stderr}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("start %s: %w", name, err)
	}

	var readWG sync.WaitGroup
	readWG.Add(1)
	go func() {
		defer readWG.Done()
		defer close(cp.events)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			line := bytes.TrimSpace(sc.Bytes())
			if len(line) == 0 {
				continue
			}
			var ev childEvent
			if err := json.Unmarshal(line, &ev); err != nil {
				cp.stderrMu.Lock()
				fmt.Fprintf(&cp.stderr, "[decode %s stdout error: %v: %s]\n", name, err, string(line))
				cp.stderrMu.Unlock()
				continue
			}
			cp.events <- ev
		}
	}()

	go func() {
		readWG.Wait()
		cp.waitDone <- cmd.Wait()
	}()
	return cp, nil
}

type lockedBuffer struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (lb *lockedBuffer) Write(p []byte) (int, error) {
	lb.mu.Lock()
	defer lb.mu.Unlock()
	return lb.buf.Write(p)
}

func (c *childProc) stderrString() string {
	c.stderrMu.Lock()
	defer c.stderrMu.Unlock()
	return strings.TrimSpace(c.stderr.String())
}

func (c *childProc) sendCmd(cmd string) error {
	_, err := io.WriteString(c.stdin, cmd+"\n")
	return err
}

func (c *childProc) waitEvent(want string, timeout time.Duration) (childEvent, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case ev, ok := <-c.events:
			if !ok {
				err := <-c.waitDone
				return childEvent{}, fmt.Errorf("%s exited before %q (err=%v, stderr=%q)", c.name, want, err, c.stderrString())
			}
			if ev.Event == want {
				return ev, nil
			}
		case <-timer.C:
			return childEvent{}, fmt.Errorf("timeout waiting for %s %q (stderr=%q)", c.name, want, c.stderrString())
		}
	}
}

func (c *childProc) closeAndWait() {
	if c == nil {
		return
	}
	_ = c.stdin.Close()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case <-c.waitDone:
	case <-timer.C:
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
		<-c.waitDone
	}
}

func buildChildArgs(opts splitOpts, role, target string, rateMbps, loss float64, seed int64) []string {
	args := []string{
		"-role", role,
		"-rate-mode", opts.rateMode,
		"-rate", strconv.FormatFloat(rateMbps, 'f', -1, 64),
		"-loss", strconv.FormatFloat(loss, 'f', -1, 64),
		"-loss-corr", strconv.FormatFloat(opts.lossCorr, 'f', -1, 64),
		"-rtt", opts.rtt.String(),
		"-jitter", opts.jitter.String(),
		"-queue", opts.queue.String(),
		"-burst-bytes", strconv.Itoa(opts.burstBytes),
		"-rev-rate", strconv.FormatFloat(opts.revRate, 'f', -1, 64),
		"-rev-loss", strconv.FormatFloat(opts.revLoss, 'f', -1, 64),
		"-rev-rtt-extra", opts.revRTTExtra.String(),
		"-rev-queue", opts.revQueue.String(),
		"-sock-buf", strconv.Itoa(opts.sockBuf),
		"-streams", strconv.Itoa(opts.streams),
		"-rebuild-workers", strconv.Itoa(opts.rebuildWorkers),
		"-stripe-max", strconv.Itoa(opts.stripeMax),
		"-codec", opts.codec,
		"-stream-win", strconv.Itoa(opts.streamWinMB),
		"-conn-win", strconv.Itoa(opts.connWinMB),
		"-mtu", strconv.Itoa(opts.mtu),
		"-seed", strconv.FormatInt(seed, 10),
		"-tx-cpu", strconv.Itoa(opts.txCPU),
		"-rx-cpu", strconv.Itoa(opts.rxCPU),
		"-link-cpu", strconv.Itoa(opts.linkCPU),
		fmt.Sprintf("-drop-first=%v", opts.dropFirst),
		fmt.Sprintf("-bidir=%v", opts.bidir),
		fmt.Sprintf("-async-rebuild=%v", opts.asyncRebuild),
		fmt.Sprintf("-tail-repair=%v", opts.tailRepair),
		fmt.Sprintf("-recv-clock=%v", opts.recvClockOWD || opts.fwdOWD),
		fmt.Sprintf("-fwd-owd=%v", opts.fwdOWD),
		fmt.Sprintf("-sendmmsg=%v", opts.sendmmsg),
		fmt.Sprintf("-gso=%v", opts.gso),
		fmt.Sprintf("-stripe-stats=%v", opts.stripeStats),
	}
	if target != "" {
		args = append(args, "-target", target)
	}
	return args
}

func runSplitCase(exe string, opts splitOpts, rateMbps, loss float64, seed int64) (splitResult, error) {
	rxProc, err := startChild(exe, "rx", buildChildArgs(opts, "rx", "", rateMbps, loss, seed))
	if err != nil {
		return splitResult{}, err
	}
	defer rxProc.closeAndWait()

	rxReady, err := rxProc.waitEvent("ready", 10*time.Second)
	if err != nil {
		return splitResult{}, err
	}

	linkProc, err := startChild(exe, "link", buildChildArgs(opts, "link", rxReady.Addr, rateMbps, loss, seed))
	if err != nil {
		return splitResult{}, err
	}
	defer linkProc.closeAndWait()

	linkReady, err := linkProc.waitEvent("ready", 10*time.Second)
	if err != nil {
		return splitResult{}, err
	}

	txProc, err := startChild(exe, "tx", buildChildArgs(opts, "tx", linkReady.Addr, rateMbps, loss, seed))
	if err != nil {
		return splitResult{}, err
	}
	defer txProc.closeAndWait()

	if _, err := txProc.waitEvent("ready", 10*time.Second); err != nil {
		return splitResult{}, err
	}

	effectiveRTT := opts.rtt + opts.revRTTExtra
	firstTimeout := max(5*time.Second, 8*effectiveRTT)
	// Best-effort wait for first delivered bulk byte before warmup begins.
	_, _ = rxProc.waitEvent("first_byte", firstTimeout)
	if opts.warmup > 0 {
		time.Sleep(opts.warmup)
	}

	// Measurement window start (monotonic clock + host SNMP/CPU snapshots).
	snmp0, snmpOK := benchio.ReadUDPSnmp()
	cpu0, cpuOK := benchio.ReadCPUStat()
	t0 := time.Now()
	if err := rxProc.sendCmd("START"); err != nil {
		return splitResult{}, fmt.Errorf("send START to rx: %w", err)
	}
	if err := linkProc.sendCmd("START"); err != nil {
		return splitResult{}, fmt.Errorf("send START to link: %w", err)
	}
	if err := txProc.sendCmd("START"); err != nil {
		return splitResult{}, fmt.Errorf("send START to tx: %w", err)
	}

	time.Sleep(opts.dur)

	// Measurement window end.
	if err := txProc.sendCmd("STOP"); err != nil {
		return splitResult{}, fmt.Errorf("send STOP to tx: %w", err)
	}
	if err := rxProc.sendCmd("STOP"); err != nil {
		return splitResult{}, fmt.Errorf("send STOP to rx: %w", err)
	}
	if err := linkProc.sendCmd("STOP"); err != nil {
		return splitResult{}, fmt.Errorf("send STOP to link: %w", err)
	}
	wall := time.Since(t0)
	snmp1, snmp1OK := benchio.ReadUDPSnmp()
	cpu1, cpu1OK := benchio.ReadCPUStat()

	txEv, err := txProc.waitEvent("result", 10*time.Second)
	if err != nil {
		return splitResult{}, err
	}
	rxEv, err := rxProc.waitEvent("result", 10*time.Second)
	if err != nil {
		return splitResult{}, err
	}
	linkEv, err := linkProc.waitEvent("result", 10*time.Second)
	if err != nil {
		return splitResult{}, err
	}

	var txRep txReport
	var rxRep rxReport
	var linkRep linkReport
	if err := json.Unmarshal(txEv.Result, &txRep); err != nil {
		return splitResult{}, fmt.Errorf("unmarshal tx result: %w", err)
	}
	if err := json.Unmarshal(rxEv.Result, &rxRep); err != nil {
		return splitResult{}, fmt.Errorf("unmarshal rx result: %w", err)
	}
	if err := json.Unmarshal(linkEv.Result, &linkRep); err != nil {
		return splitResult{}, fmt.Errorf("unmarshal link result: %w", err)
	}

	return assembleResult(opts, rateMbps, loss, seed, wall, txRep, rxRep, linkRep, snmp0, snmp1, snmpOK && snmp1OK, cpu0, cpu1, cpuOK && cpu1OK), nil
}

func assembleResult(
	opts splitOpts,
	rateMbps, loss float64,
	seed int64,
	coordWall time.Duration,
	txRep txReport,
	rxRep rxReport,
	linkRep linkReport,
	snmp0, snmp1 benchio.UDPSnmp, snmpOK bool,
	cpu0, cpu1 benchio.CPUStat, cpuOK bool,
) splitResult {
	stripeMax := opts.stripeMax
	if stripeMax <= 0 || stripeMax > 256 {
		stripeMax = 256
	}
	revRate := opts.revRate
	if revRate <= 0 {
		revRate = rateMbps
	}
	effectiveRTT := opts.rtt + opts.revRTTExtra
	streamWinMB, connWinMB := benchio.ResolveWindowsMB(opts.streamWinMB, opts.connWinMB, max(rateMbps, revRate), effectiveRTT)

	rxWall := rxRep.WallSec
	if rxWall <= 0 {
		rxWall = coordWall.Seconds()
	}
	txWall := txRep.WallSec
	if txWall <= 0 {
		txWall = coordWall.Seconds()
	}
	linkWall := linkRep.WallSec
	if linkWall <= 0 {
		linkWall = coordWall.Seconds()
	}

	rxBytes := max(rxRep.RecvBytes, int64(0))
	revRxBytes := max(txRep.RevRecvBytes, int64(0))
	goodputMbps := float64(rxBytes*8) / (rxWall * 1e6)
	goodputMiB := float64(rxBytes) / (1 << 20)

	totalGoodputBytes := rxBytes
	if opts.bidir {
		totalGoodputBytes += revRxBytes
	}
	totalGoodputMiB := float64(totalGoodputBytes) / (1 << 20)

	const ipUDPHdr = 28
	fwdIPBytes := txRep.SentBytes + ipUDPHdr*txRep.SentPackets
	revIPBytes := rxRep.SentBytes + ipUDPHdr*rxRep.SentPackets

	wireRatio, fwdIPRatio, bidirIPRatio := 0.0, 0.0, 0.0
	if rxBytes > 0 {
		wireRatio = float64(txRep.SentBytes) / float64(rxBytes)
		fwdIPRatio = float64(fwdIPBytes) / float64(rxBytes)
	}
	if totalGoodputBytes > 0 {
		bidirIPRatio = float64(fwdIPBytes+revIPBytes) / float64(totalGoodputBytes)
	}

	txCPU := txRep.UserSec + txRep.SysSec
	rxCPU := rxRep.UserSec + rxRep.SysSec
	linkCPU := linkRep.UserSec + linkRep.SysSec

	txCPUPct := (txCPU / txWall) * 100
	rxCPUPct := (rxCPU / rxWall) * 100
	linkCPUPct := (linkCPU / linkWall) * 100
	endpointCPUPct := txCPUPct + rxCPUPct

	msPerMiB := func(sec float64) float64 {
		if totalGoodputMiB <= 0 {
			return 0
		}
		return (sec * 1000) / totalGoodputMiB
	}
	txUserMsMiB := msPerMiB(txRep.UserSec)
	txSysMsMiB := msPerMiB(txRep.SysSec)
	rxUserMsMiB := msPerMiB(rxRep.UserSec)
	rxSysMsMiB := msPerMiB(rxRep.SysSec)
	linkUserMsMiB := msPerMiB(linkRep.UserSec)
	linkSysMsMiB := msPerMiB(linkRep.SysSec)

	txPktsPerSyscall := 0.0
	if txRep.Batch.BatchSyscalls > 0 {
		txPktsPerSyscall = float64(txRep.Batch.BatchPkts) / float64(txRep.Batch.BatchSyscalls)
	}
	rxPktsPerSyscall := 0.0
	if rxRep.Batch.BatchSyscalls > 0 {
		rxPktsPerSyscall = float64(rxRep.Batch.BatchPkts) / float64(rxRep.Batch.BatchSyscalls)
	}

	var udpDiff benchio.UDPSnmp
	if snmpOK {
		udpDiff = benchio.DiffUDPSnmp(snmp0, snmp1)
	}
	stealPct := 0.0
	if cpuOK {
		stealPct = benchio.StealPct(cpu0, cpu1)
	}

	res := splitResult{
		Mode:                "split",
		RateMode:            opts.rateMode,
		DropFirst:           opts.dropFirst,
		Codec:               opts.codec,
		Seed:                seed,
		RateMbps:            rateMbps,
		RTTMs:               float64(opts.rtt) / float64(time.Millisecond),
		LossPct:             loss * 100,
		LossCorr:            opts.lossCorr,
		QueueMs:             float64(opts.queue) / float64(time.Millisecond),
		BurstBytes:          opts.burstBytes,
		Bidir:               opts.bidir,
		Streams:             opts.streams,
		AsyncRebuild:        opts.asyncRebuild,
		RebuildWorkers:      opts.rebuildWorkers,
		StripeMax:           stripeMax,
		StreamWinMB:         streamWinMB,
		ConnWinMB:           connWinMB,
		TailRepair:          opts.tailRepair,
		DurationSec:         coordWall.Seconds(),
		TXDurationSec:       txWall,
		RXDurationSec:       rxWall,
		LinkDurationSec:     linkWall,
		GoodputMbps:         goodputMbps,
		GoodputMiB:          goodputMiB,
		WireRatio:           wireRatio,
		FwdIPRatio:          fwdIPRatio,
		BidirIPRatio:        bidirIPRatio,
		FwdIPBytes:          fwdIPBytes,
		RevIPBytes:          revIPBytes,
		FwdPackets:          txRep.SentPackets,
		RevPackets:          rxRep.SentPackets,
		CPUPct:              endpointCPUPct,
		CPUMsPerMiB:         txUserMsMiB + txSysMsMiB + rxUserMsMiB + rxSysMsMiB,
		UserCPUMsPerMiB:     txUserMsMiB + rxUserMsMiB,
		SysCPUMsPerMiB:      txSysMsMiB + rxSysMsMiB,
		TXCPUPct:            txCPUPct,
		TXCPUMsPerMiB:       txUserMsMiB + txSysMsMiB,
		TXUserCPUMsPerMiB:   txUserMsMiB,
		TXSysCPUMsPerMiB:    txSysMsMiB,
		RXCPUPct:            rxCPUPct,
		RXCPUMsPerMiB:       rxUserMsMiB + rxSysMsMiB,
		RXUserCPUMsPerMiB:   rxUserMsMiB,
		RXSysCPUMsPerMiB:    rxSysMsMiB,
		LinkCPUPct:          linkCPUPct,
		LinkCPUMsPerMiB:     linkUserMsMiB + linkSysMsMiB,
		LinkUserCPUMsPerMiB: linkUserMsMiB,
		LinkSysCPUMsPerMiB:  linkSysMsMiB,
		SysMetricsAvailable: snmpOK || cpuOK,
		UDPRcvbufErrors:     udpDiff.RcvbufErrors,
		UDPSndbufErrors:     udpDiff.SndbufErrors,
		UDPInErrors:         udpDiff.InErrors,
		CPUStealPct:         stealPct,
		LinkUpRxPkts:        linkRep.UpRxPkts,
		LinkUpTxPkts:        linkRep.UpTxPkts,
		LinkUpLossDrop:      linkRep.UpLossDrop,
		LinkUpQueueDrop:     linkRep.UpQueueDrop,
		LinkDownRxPkts:      linkRep.DownRxPkts,
		LinkDownTxPkts:      linkRep.DownTxPkts,
		LinkDownLossDrop:    linkRep.DownLossDrop,
		LinkDownQueueDrp:    linkRep.DownQueueDrop,
		LinkSockDrop:        linkRep.SockDrop,
		LinkQueueP50Ms:      linkRep.QueueP50Ms,
		LinkQueueP95Ms:      linkRep.QueueP95Ms,
		LinkQueueMaxMs:      linkRep.QueueMaxMs,
		LinkLossBurstMax:    linkRep.LossBurstMax,
		SendMmsg:            opts.sendmmsg,
		GSO:                 opts.gso,
		BatchCalls:          txRep.Batch.BatchCalls,
		BatchSyscalls:       txRep.Batch.BatchSyscalls,
		BatchPkts:           txRep.Batch.BatchPkts,
		PktsPerSyscall:      txPktsPerSyscall,
		GSOBatches:          txRep.Batch.GSOBatches,
		GSOPkts:             txRep.Batch.GSOPkts,
		GSOFallbacks:        txRep.Batch.GSOFallbacks,
		RXBatchCalls:        rxRep.Batch.BatchCalls,
		RXBatchSyscalls:     rxRep.Batch.BatchSyscalls,
		RXBatchPkts:         rxRep.Batch.BatchPkts,
		RXPktsPerSyscall:    rxPktsPerSyscall,
		RXGSOBatches:        rxRep.Batch.GSOBatches,
		RXGSOPkts:           rxRep.Batch.GSOPkts,
		RXGSOFallbacks:      rxRep.Batch.GSOFallbacks,
		Rebuilt:             rxRep.Rebuilt,
		RepairsSent:         txRep.RepairsSent,
		RepairsIn:           rxRep.RepairsIn,
		RepairsLate:         rxRep.RepairsLate,
		RepairsOver:         rxRep.RepairsOver,
		PTOs:                txRep.PTOs,
		StripesRebuilt:      rxRep.StripesRebuilt,
		StripesH12:          rxRep.StripesH12,
		StripesRankRetried:  rxRep.StripesRankRetried,
		RankDeficient:       rxRep.RankDeficient,
		StripesExtraRepair:  rxRep.StripesExtraRepair,
		StripeSpanP50Ms:     rxRep.StripeSpanP50Ms,
		StripeSpanP95Ms:     rxRep.StripeSpanP95Ms,
		StripeSpanP99Ms:     rxRep.StripeSpanP99Ms,
		StripeRepairP50Ms:   rxRep.StripeRepairP50Ms,
		StripeRepairP95Ms:   rxRep.StripeRepairP95Ms,
		StripeRepairP99Ms:   rxRep.StripeRepairP99Ms,
	}
	if opts.recvClockOWD || opts.fwdOWD {
		res.RecvClockOWD = true
		res.UseFwdOWD = opts.fwdOWD
		res.FwdQueueP50Ms = txRep.FwdQueueP50Ms
		res.FwdQueueMaxMs = txRep.FwdQueueMaxMs
		res.FwdQueueSamples = txRep.FwdQueueSamples
		res.FwdQueueInvalid = txRep.FwdQueueInvalid
		res.RecvRateMbps = txRep.RecvRateMbps
		res.SendRateMbps = txRep.SendRateMbps
	}
	if opts.revRate > 0 {
		res.RevRateMbps = opts.revRate
	}
	if opts.revLoss >= 0 {
		rl := opts.revLoss * 100
		res.RevLossPct = &rl
	}
	if opts.revRTTExtra != 0 {
		res.RevRTTExtraMs = float64(opts.revRTTExtra) / float64(time.Millisecond)
	}
	if opts.revQueue > 0 {
		res.RevQueueMs = float64(opts.revQueue) / float64(time.Millisecond)
	}
	if opts.bidir {
		revMbps := float64(revRxBytes*8) / (txWall * 1e6)
		revMiB := float64(revRxBytes) / (1 << 20)
		revWR := 0.0
		if revRxBytes > 0 {
			revWR = float64(rxRep.SentBytes) / float64(revRxBytes)
		}
		revReb := txRep.RevRebuilt
		revPTOs := rxRep.RevPTOs
		res.RevGoodputMbps = &revMbps
		res.RevGoodputMiB = &revMiB
		res.RevWireRatio = &revWR
		res.RevRebuilt = &revReb
		res.RevPTOs = &revPTOs
	}
	return res
}

// ---- Child process: RX ----

func emitEvent(mu *sync.Mutex, ev childEvent) error {
	b, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	_, err = os.Stdout.Write(append(b, '\n'))
	return err
}

func makeChildStreamConfig(client bool, opts splitOpts, rateMbps float64, seed int64, send func([]byte) error, sendBatch func([][]byte) error, onRec func(stream.StripeRecovery)) stream.Config {
	revRate := opts.revRate
	if revRate <= 0 {
		revRate = rateMbps
	}
	effectiveRTT := opts.rtt + opts.revRTTExtra
	streamMB, connMB := benchio.ResolveWindowsMB(opts.streamWinMB, opts.connWinMB, max(rateMbps, revRate), effectiveRTT)
	sw := uint64(streamMB) << 20
	cw := uint64(connMB) << 20
	return stream.Config{
		Client:            client,
		Send:              send,
		SendBatch:         sendBatch,
		MaxPacket:         func() int { return opts.mtu },
		StreamWindow:      sw,
		ConnWindow:        cw,
		SendBuffer:        int(sw),
		TailRepair:        opts.tailRepair,
		RecvClockOWD:      opts.recvClockOWD || opts.fwdOWD,
		UseFwdOWD:         opts.fwdOWD,
		AsyncRebuild:      opts.asyncRebuild,
		RebuildWorkers:    opts.rebuildWorkers,
		MaxStripe:         opts.stripeMax,
		FECMode:           stream.FECMode(opts.codec),
		OnStripeRecovered: onRec,
		RandSeed:          benchio.BBRSeed(seed, client),
	}
}

func runRXChild(opts splitOpts, rateMbps, _ float64, seed int64) error {
	if opts.rxCPU >= 0 {
		if err := benchio.PinCPU(opts.rxCPU); err != nil && !errors.Is(err, benchio.ErrAffinityUnsupported) {
			return fmt.Errorf("pin rx cpu %d: %w", opts.rxCPU, err)
		}
	}

	srvSock, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		return fmt.Errorf("listen udp: %w", err)
	}
	if opts.sockBuf > 0 {
		_ = srvSock.SetReadBuffer(opts.sockBuf)
		_ = srvSock.SetWriteBuffer(opts.sockBuf)
	} else if opts.sockBuf == 0 {
		_ = srvSock.SetReadBuffer(16 << 20)
		_ = srvSock.SetWriteBuffer(16 << 20)
	}

	var (
		peerAddr atomic.Pointer[net.UDPAddr]
		counts   = &benchio.BatchCounters{}
		stdoutMu sync.Mutex

		measuring   atomic.Bool
		recMu       sync.Mutex
		recSpans    []time.Duration
		recWaits    []time.Duration
		recH12Count uint64
		onRec       func(stream.StripeRecovery)
	)
	if opts.stripeStats {
		onRec = func(ev stream.StripeRecovery) {
			if !measuring.Load() {
				return
			}
			recMu.Lock()
			recSpans = append(recSpans, ev.SpanLatency)
			recWaits = append(recWaits, ev.RepairWait)
			if ev.Profile == stream.FECH12 {
				recH12Count++
			}
			recMu.Unlock()
		}
	}

	svSend, svBatch, err := benchio.MakeUDPSender(srvSock, opts.sendmmsg, opts.gso, counts, peerAddr.Load)
	if err != nil {
		_ = srvSock.Close()
		return err
	}
	sv := stream.New(makeChildStreamConfig(false, opts, rateMbps, seed, svSend, svBatch, onRec))

	stop := make(chan struct{})
	acceptCtx, cancelAccept := context.WithCancel(context.Background())
	var (
		wg            sync.WaitGroup
		recvBytes     atomic.Int64
		firstByteOnce sync.Once
	)

	wg.Add(1)
	go func() {
		defer wg.Done()
		buf := make([]byte, 65535)
		for {
			n, addr, err := srvSock.ReadFromUDP(buf)
			if err != nil {
				return
			}
			peerAddr.Store(addr)
			sv.Receive(append([]byte(nil), buf[:n]...))
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			s, err := sv.Accept(acceptCtx)
			if err != nil {
				return
			}
			wg.Add(1)
			go func(st *stream.Stream) {
				defer wg.Done()
				defer st.Close()
				var sub sync.WaitGroup
				if strings.HasPrefix(st.Addr(), "bidir:") {
					sub.Add(1)
					go func() {
						defer sub.Done()
						wbuf := make([]byte, 256<<10)
						for {
							select {
							case <-stop:
								return
							default:
							}
							if _, err := st.Write(wbuf); err != nil {
								return
							}
						}
					}()
				}
				rbuf := make([]byte, 128<<10)
				for {
					n, err := st.Read(rbuf)
					if n > 0 {
						recvBytes.Add(int64(n))
						firstByteOnce.Do(func() {
							_ = emitEvent(&stdoutMu, childEvent{Event: "first_byte"})
						})
					}
					if err != nil {
						break
					}
				}
				sub.Wait()
			}(s)
		}
	}()

	if err := emitEvent(&stdoutMu, childEvent{Event: "ready", Addr: srvSock.LocalAddr().String()}); err != nil {
		cancelAccept()
		close(stop)
		sv.Close()
		_ = srvSock.Close()
		wg.Wait()
		return err
	}

	var (
		started bool
		t0      time.Time
		u0, s0  time.Duration
		rx0     int64
		st0     stream.Stats
		bc0     benchio.BatchStats
	)

	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		cmd := strings.TrimSpace(sc.Text())
		switch cmd {
		case "START":
			measuring.Store(true)
			u0, s0, _ = benchio.ProcessCPUTimeSplit()
			t0 = time.Now()
			rx0 = recvBytes.Load()
			st0 = sv.Stats()
			bc0 = counts.Snap()
			started = true
		case "STOP":
			measuring.Store(false)
			wall := time.Duration(0)
			if started {
				wall = time.Since(t0)
			}
			u1, s1, _ := benchio.ProcessCPUTimeSplit()
			rx1 := recvBytes.Load()
			st1 := sv.Stats()
			bc1 := counts.Snap()
			bcDiff := benchio.DiffBatch(bc0, bc1)

			rep := rxReport{
				WallSec:            wall.Seconds(),
				UserSec:            (u1 - u0).Seconds(),
				SysSec:             (s1 - s0).Seconds(),
				RecvBytes:          max(rx1-rx0, int64(0)),
				SentBytes:          st1.SentBytes - st0.SentBytes,
				SentPackets:        st1.SentPackets - st0.SentPackets,
				Rebuilt:            st1.Rebuilt - st0.Rebuilt,
				RepairsIn:          st1.RepairsIn - st0.RepairsIn,
				RepairsLate:        st1.RepairsLate - st0.RepairsLate,
				RepairsOver:        st1.RepairsOver - st0.RepairsOver,
				RevPTOs:            st1.PTOs - st0.PTOs,
				StripesRebuilt:     st1.StripesRebuilt - st0.StripesRebuilt,
				StripesRankRetried: st1.StripesRankRetried - st0.StripesRankRetried,
				RankDeficient:      st1.RankDeficient - st0.RankDeficient,
				StripesExtraRepair: st1.StripesExtraRepair - st0.StripesExtraRepair,
				Batch: roleBatchReport{
					BatchCalls:    bcDiff.BatchCalls,
					BatchSyscalls: bcDiff.BatchSyscalls,
					BatchPkts:     bcDiff.BatchPkts,
					GSOBatches:    bcDiff.GSOBatches,
					GSOPkts:       bcDiff.GSOPkts,
					GSOFallbacks:  bcDiff.GSOFallbacks,
				},
			}
			if opts.stripeStats {
				recMu.Lock()
				spans := slices.Clone(recSpans)
				waits := slices.Clone(recWaits)
				rep.StripesH12 = recH12Count
				recMu.Unlock()
				if len(spans) > 0 {
					slices.Sort(spans)
					rep.StripeSpanP50Ms = float64(benchio.Percentile(spans, 0.50)) / float64(time.Millisecond)
					rep.StripeSpanP95Ms = float64(benchio.Percentile(spans, 0.95)) / float64(time.Millisecond)
					rep.StripeSpanP99Ms = float64(benchio.Percentile(spans, 0.99)) / float64(time.Millisecond)
				}
				if len(waits) > 0 {
					slices.Sort(waits)
					rep.StripeRepairP50Ms = float64(benchio.Percentile(waits, 0.50)) / float64(time.Millisecond)
					rep.StripeRepairP95Ms = float64(benchio.Percentile(waits, 0.95)) / float64(time.Millisecond)
					rep.StripeRepairP99Ms = float64(benchio.Percentile(waits, 0.99)) / float64(time.Millisecond)
				}
			}
			raw, _ := json.Marshal(rep)
			_ = emitEvent(&stdoutMu, childEvent{Event: "result", Result: raw})
			goto done
		}
	}

done:
	close(stop)
	cancelAccept()
	sv.Close()
	_ = srvSock.Close()
	wg.Wait()
	return nil
}

// ---- Child process: Link emulator ----

func runLinkChild(opts splitOpts, rateMbps, loss float64, seed int64) error {
	if opts.linkCPU >= 0 {
		if err := benchio.PinCPU(opts.linkCPU); err != nil && !errors.Is(err, benchio.ErrAffinityUnsupported) {
			return fmt.Errorf("pin link cpu %d: %w", opts.linkCPU, err)
		}
	}
	if opts.target == "" {
		return errors.New("missing -target for link role")
	}

	rm := netem.RateModeShaper
	if opts.rateMode == "policer" {
		rm = netem.RateModePolicer
	}
	revRate := opts.revRate
	if revRate <= 0 {
		revRate = rateMbps
	}
	revLoss := opts.revLoss
	if revLoss < 0 {
		revLoss = loss
	}
	revQueue := opts.revQueue
	if revQueue <= 0 {
		revQueue = opts.queue
	}

	emu, err := netem.Start(netem.Config{
		ListenAddr:     "127.0.0.1:0",
		TargetAddr:     opts.target,
		UpDelay:        opts.rtt / 2,
		DownDelay:      opts.rtt/2 + opts.revRTTExtra,
		UpJitter:       opts.jitter,
		DownJitter:     opts.jitter,
		UpLoss:         loss,
		DownLoss:       revLoss,
		LossCorr:       opts.lossCorr,
		UpMbps:         rateMbps,
		DownMbps:       revRate,
		QueueDepth:     opts.queue,
		UpQueueDepth:   opts.queue,
		DownQueueDepth: revQueue,
		RateMode:       rm,
		BurstBytes:     opts.burstBytes,
		DropFirst:      opts.dropFirst,
		SocketBuf:      opts.sockBuf,
		Seed:           seed,
	})
	if err != nil {
		return fmt.Errorf("start netem-udp: %w", err)
	}
	defer emu.Close()

	var stdoutMu sync.Mutex
	if err := emitEvent(&stdoutMu, childEvent{Event: "ready", Addr: emu.Addr().String()}); err != nil {
		return err
	}

	var (
		started bool
		t0      time.Time
		u0, s0  time.Duration
		ns0     netem.Stats
	)

	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		switch strings.TrimSpace(sc.Text()) {
		case "START":
			u0, s0, _ = benchio.ProcessCPUTimeSplit()
			t0 = time.Now()
			ns0 = emu.Stats()
			started = true
		case "STOP":
			wall := time.Duration(0)
			if started {
				wall = time.Since(t0)
			}
			u1, s1, _ := benchio.ProcessCPUTimeSplit()
			ns1 := emu.Stats()
			subU64 := func(a, b uint64) uint64 {
				if b >= a {
					return b - a
				}
				return 0
			}
			rep := linkReport{
				WallSec:       wall.Seconds(),
				UserSec:       (u1 - u0).Seconds(),
				SysSec:        (s1 - s0).Seconds(),
				UpRxPkts:      subU64(ns0.Up.RxPkts, ns1.Up.RxPkts),
				UpTxPkts:      subU64(ns0.Up.TxPkts, ns1.Up.TxPkts),
				UpLossDrop:    subU64(ns0.Up.LossDrop, ns1.Up.LossDrop),
				UpQueueDrop:   subU64(ns0.Up.QueueDrop, ns1.Up.QueueDrop),
				DownRxPkts:    subU64(ns0.Down.RxPkts, ns1.Down.RxPkts),
				DownTxPkts:    subU64(ns0.Down.TxPkts, ns1.Down.TxPkts),
				DownLossDrop:  subU64(ns0.Down.LossDrop, ns1.Down.LossDrop),
				DownQueueDrop: subU64(ns0.Down.QueueDrop, ns1.Down.QueueDrop),
				SockDrop:      subU64(ns0.Up.SockDrop, ns1.Up.SockDrop) + subU64(ns0.Down.SockDrop, ns1.Down.SockDrop),
				QueueP50Ms:    float64(ns1.Up.QueueP50) / float64(time.Millisecond),
				QueueP95Ms:    float64(ns1.Up.QueueP95) / float64(time.Millisecond),
				QueueMaxMs:    float64(ns1.Up.QueueMax) / float64(time.Millisecond),
				LossBurstMax:  ns1.Up.LossBurst.MaxRun,
			}
			raw, _ := json.Marshal(rep)
			_ = emitEvent(&stdoutMu, childEvent{Event: "result", Result: raw})
			return nil
		}
	}
	return nil
}

// ---- Child process: TX ----

func runTXChild(opts splitOpts, rateMbps, _ float64, seed int64) error {
	if opts.txCPU >= 0 {
		if err := benchio.PinCPU(opts.txCPU); err != nil && !errors.Is(err, benchio.ErrAffinityUnsupported) {
			return fmt.Errorf("pin tx cpu %d: %w", opts.txCPU, err)
		}
	}
	if opts.target == "" {
		return errors.New("missing -target for tx role")
	}

	raddr, err := net.ResolveUDPAddr("udp4", opts.target)
	if err != nil {
		return fmt.Errorf("resolve target %q: %w", opts.target, err)
	}
	cliSock, err := net.DialUDP("udp4", nil, raddr)
	if err != nil {
		return fmt.Errorf("dial udp %s: %w", raddr, err)
	}
	if opts.sockBuf > 0 {
		_ = cliSock.SetReadBuffer(opts.sockBuf)
		_ = cliSock.SetWriteBuffer(opts.sockBuf)
	} else if opts.sockBuf == 0 {
		_ = cliSock.SetReadBuffer(16 << 20)
		_ = cliSock.SetWriteBuffer(16 << 20)
	}

	counts := &benchio.BatchCounters{}
	clSend, clBatch, err := benchio.MakeUDPSender(cliSock, opts.sendmmsg, opts.gso, counts, nil)
	if err != nil {
		_ = cliSock.Close()
		return err
	}
	cl := stream.New(makeChildStreamConfig(true, opts, rateMbps, seed, clSend, clBatch, nil))

	stop := make(chan struct{})
	var (
		wg           sync.WaitGroup
		revRecvBytes atomic.Int64
		stdoutMu     sync.Mutex
	)

	wg.Add(1)
	go func() {
		defer wg.Done()
		buf := make([]byte, 65535)
		for {
			n, err := cliSock.Read(buf)
			if err != nil {
				return
			}
			cl.Receive(append([]byte(nil), buf[:n]...))
		}
	}()

	for i := 0; i < opts.streams; i++ {
		addr := fmt.Sprintf("bulk:%d", i)
		if opts.bidir {
			addr = fmt.Sprintf("bidir:%d", i)
		}
		s, err := cl.Open(addr)
		if err != nil {
			close(stop)
			cl.Close()
			_ = cliSock.Close()
			wg.Wait()
			return fmt.Errorf("open stream %s: %w", addr, err)
		}
		wg.Add(1)
		go func(st *stream.Stream) {
			defer wg.Done()
			defer st.Close()
			var sub sync.WaitGroup
			if opts.bidir {
				sub.Add(1)
				go func() {
					defer sub.Done()
					rbuf := make([]byte, 128<<10)
					for {
						n, err := st.Read(rbuf)
						if n > 0 {
							revRecvBytes.Add(int64(n))
						}
						if err != nil {
							return
						}
					}
				}()
			}
			wbuf := make([]byte, 256<<10)
			for {
				select {
				case <-stop:
					sub.Wait()
					return
				default:
				}
				if _, err := st.Write(wbuf); err != nil {
					sub.Wait()
					return
				}
			}
		}(s)
	}

	if err := emitEvent(&stdoutMu, childEvent{Event: "ready"}); err != nil {
		close(stop)
		cl.Close()
		_ = cliSock.Close()
		wg.Wait()
		return err
	}

	var (
		started bool
		t0      time.Time
		u0, s0  time.Duration
		revRx0  int64
		st0     stream.Stats
		bc0     benchio.BatchStats
	)

	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		switch strings.TrimSpace(sc.Text()) {
		case "START":
			u0, s0, _ = benchio.ProcessCPUTimeSplit()
			t0 = time.Now()
			revRx0 = revRecvBytes.Load()
			st0 = cl.Stats()
			bc0 = counts.Snap()
			started = true
		case "STOP":
			wall := time.Duration(0)
			if started {
				wall = time.Since(t0)
			}
			u1, s1, _ := benchio.ProcessCPUTimeSplit()
			revRx1 := revRecvBytes.Load()
			st1 := cl.Stats()
			bc1 := counts.Snap()
			bcDiff := benchio.DiffBatch(bc0, bc1)

			rep := txReport{
				WallSec:      wall.Seconds(),
				UserSec:      (u1 - u0).Seconds(),
				SysSec:       (s1 - s0).Seconds(),
				SentBytes:    st1.SentBytes - st0.SentBytes,
				SentPackets:  st1.SentPackets - st0.SentPackets,
				RepairsSent:  st1.Repairs - st0.Repairs,
				PTOs:         st1.PTOs - st0.PTOs,
				RevRecvBytes: max(revRx1-revRx0, int64(0)),
				RevRebuilt:   st1.Rebuilt - st0.Rebuilt,
				Batch: roleBatchReport{
					BatchCalls:    bcDiff.BatchCalls,
					BatchSyscalls: bcDiff.BatchSyscalls,
					BatchPkts:     bcDiff.BatchPkts,
					GSOBatches:    bcDiff.GSOBatches,
					GSOPkts:       bcDiff.GSOPkts,
					GSOFallbacks:  bcDiff.GSOFallbacks,
				},
			}
			if opts.recvClockOWD || opts.fwdOWD {
				rep.FwdQueueP50Ms = float64(st1.FwdQueueP50) / float64(time.Millisecond)
				rep.FwdQueueMaxMs = float64(st1.FwdQueueMax) / float64(time.Millisecond)
				rep.FwdQueueSamples = st1.FwdQueueSamples - st0.FwdQueueSamples
				rep.FwdQueueInvalid = st1.FwdQueueInvalid - st0.FwdQueueInvalid
				rep.RecvRateMbps = st1.RecvRate * 8 / 1e6
				rep.SendRateMbps = st1.SendRate * 8 / 1e6
			}
			raw, _ := json.Marshal(rep)
			_ = emitEvent(&stdoutMu, childEvent{Event: "result", Result: raw})
			goto done
		}
	}

done:
	close(stop)
	cl.Close()
	_ = cliSock.Close()
	wg.Wait()
	return nil
}

// ---- Output ----

func printSplitMarkdownTable(results []splitResult, showBidir bool) {
	var hdr, sep strings.Builder
	hdr.WriteString("| RateMode | Codec | Rate | RTT | Loss | Seed | Goodput (Mbps) |")
	sep.WriteString("|----------|-------|-----:|----:|-----:|-----:|---------------:|")
	if showBidir {
		hdr.WriteString(" Rev (Mbps) |")
		sep.WriteString("-----------:|")
	}
	hdr.WriteString(" Wire | TX u/s (ms/MiB) | RX u/s (ms/MiB) | Link (ms/MiB) | GSO pkts | PTOs | UDP Rcv/Snd Err | Steal% |")
	sep.WriteString("-----:|----------------:|----------------:|--------------:|---------:|-----:|----------------:|-------:|")
	fmt.Println(hdr.String())
	fmt.Println(sep.String())
	for _, r := range results {
		var row strings.Builder
		fmt.Fprintf(&row, "| %s | %s | %.0fM | %.0fms | %.1f%% | %d | %.2f |",
			r.RateMode, r.Codec, r.RateMbps, r.RTTMs, r.LossPct, r.Seed, r.GoodputMbps)
		if showBidir {
			rev := 0.0
			if r.RevGoodputMbps != nil {
				rev = *r.RevGoodputMbps
			}
			fmt.Fprintf(&row, " %.2f |", rev)
		}
		fmt.Fprintf(&row, " %.3f | %.2f / %.2f | %.2f / %.2f | %.2f | %d | %d | %d / %d | %.2f%% |",
			r.WireRatio,
			r.TXUserCPUMsPerMiB, r.TXSysCPUMsPerMiB,
			r.RXUserCPUMsPerMiB, r.RXSysCPUMsPerMiB,
			r.LinkCPUMsPerMiB,
			r.GSOPkts, r.PTOs,
			r.UDPRcvbufErrors, r.UDPSndbufErrors,
			r.CPUStealPct)
		fmt.Println(row.String())
	}
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "splitbench: "+format+"\n", args...)
	os.Exit(1)
}
