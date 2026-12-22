// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Command bench runs repeatable weak-network benchmarks for the stream engine
// in either in-process simulated link mode (-mode sim) or real OS UDP sockets
// routed through github.com/aborkun/netem-udp (-mode udp).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	netem "github.com/aborkun/netem-udp"
	"github.com/aborkun/stripe-stream-lab/internal/benchio"
	"github.com/aborkun/stripe-stream-lab/stream"
)

type benchOpts struct {
	mode           string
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
	rpc            bool
	rpcBytes       int
	rpcInterval    time.Duration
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
	cpuProfile     string
	memProfile     string
	stripeStats    bool
	jsonOut        bool
	jsonlOut       bool
}

type benchResult struct {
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
	DurationSec    float64  `json:"duration_sec"`

	GoodputMbps     float64  `json:"goodput_mbps"`
	GoodputMiB      float64  `json:"goodput_mib"`
	RevGoodputMbps  *float64 `json:"rev_goodput_mbps,omitempty"`
	RevGoodputMiB   *float64 `json:"rev_goodput_mib,omitempty"`
	WireRatio       float64  `json:"wire_ratio"`
	RevWireRatio    *float64 `json:"rev_wire_ratio,omitempty"`
	FwdIPRatio      float64  `json:"fwd_ip_ratio"`
	BidirIPRatio    float64  `json:"bidir_ip_ratio"`
	FwdIPBytes      uint64   `json:"fwd_ip_bytes"`
	RevIPBytes      uint64   `json:"rev_ip_bytes"`
	FwdPackets      uint64   `json:"fwd_packets"`
	RevPackets      uint64   `json:"rev_packets"`
	CPUPct          float64  `json:"cpu_pct"`
	CPUMsPerMiB     float64  `json:"cpu_ms_per_mib"`
	UserCPUMsPerMiB float64  `json:"user_cpu_ms_per_mib,omitempty"`
	SysCPUMsPerMiB  float64  `json:"sys_cpu_ms_per_mib,omitempty"`

	SendMmsg       bool    `json:"sendmmsg,omitempty"`
	GSO            bool    `json:"gso,omitempty"`
	BatchCalls     int64   `json:"batch_calls,omitempty"`
	BatchSyscalls  int64   `json:"batch_syscalls,omitempty"`
	BatchPkts      int64   `json:"batch_pkts,omitempty"`
	PktsPerSyscall float64 `json:"pkts_per_syscall"`
	GSOBatches     int64   `json:"gso_batches"`
	GSOPkts        int64   `json:"gso_pkts"`
	GSOFallbacks   int64   `json:"gso_fallbacks"`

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

	RPCCount int     `json:"rpc_count,omitempty"`
	RPCP50Ms float64 `json:"rpc_p50_ms,omitempty"`
	RPCP95Ms float64 `json:"rpc_p95_ms,omitempty"`
	RPCP99Ms float64 `json:"rpc_p99_ms,omitempty"`

	RecvClockOWD    bool    `json:"recv_clock_owd,omitempty"`
	UseFwdOWD       bool    `json:"use_fwd_owd,omitempty"`
	FwdQueueP50Ms   float64 `json:"fwd_queue_p50_ms,omitempty"`
	FwdQueueMaxMs   float64 `json:"fwd_queue_max_ms,omitempty"`
	FwdQueueSamples uint64  `json:"fwd_queue_samples,omitempty"`
	FwdQueueInvalid uint64  `json:"fwd_queue_invalid,omitempty"`
	RecvRateMbps    float64 `json:"recv_rate_mbps,omitempty"`
	SendRateMbps    float64 `json:"send_rate_mbps,omitempty"`

	LinkSockDrop     *uint64 `json:"link_sock_drop,omitempty"`
	LinkQueueP50Ms   float64 `json:"link_queue_p50_ms,omitempty"`
	LinkQueueP95Ms   float64 `json:"link_queue_p95_ms,omitempty"`
	LinkQueueMaxMs   float64 `json:"link_queue_max_ms,omitempty"`
	LinkLossBurstMax uint64  `json:"link_loss_burst_max,omitempty"`
}

type linkDirParams struct {
	rateMbps float64
	loss     float64
	delay    time.Duration
	queue    time.Duration
}

func resolveDirections(opts benchOpts, rateMbps, loss float64) (fwd, rev linkDirParams) {
	fwd = linkDirParams{
		rateMbps: rateMbps,
		loss:     loss,
		delay:    opts.rtt / 2,
		queue:    opts.queue,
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
	rev = linkDirParams{
		rateMbps: revRate,
		loss:     revLoss,
		delay:    opts.rtt/2 + opts.revRTTExtra,
		queue:    revQueue,
	}
	return fwd, rev
}

func main() {
	var (
		mode           = flag.String("mode", "udp", "benchmark transport mode: sim or udp")
		rateMode       = flag.String("rate-mode", "fifo", "rate limiter mode: fifo or policer")
		dropFirst      = flag.Bool("drop-first", false, "apply transit loss before rate cap (default: rate cap before transit loss)")
		rate           = flag.Float64("rate", 100, "link rate in Mbps (ignored if -rates or -matrix is set)")
		ratesFlag      = flag.String("rates", "", "comma-separated list of rates in Mbps (e.g. 100,200,500,1000)")
		loss           = flag.Float64("loss", 0.20, "packet loss probability in [0, 1) (ignored if -losses or -matrix is set)")
		lossesFlag     = flag.String("losses", "", "comma-separated list of loss probabilities (e.g. 0,0.1,0.2,0.4)")
		lossCorr       = flag.Float64("loss-corr", 0, "Gilbert-Elliott burst loss correlation in [0, 0.99]")
		matrix         = flag.Bool("matrix", false, "run full preset grid: 100,200,500,1000 Mbps x 0,0.1,0.2,0.4 loss")
		rtt            = flag.Duration("rtt", 100*time.Millisecond, "round-trip base propagation delay")
		jitter         = flag.Duration("jitter", 0, "one-way uniform +/- jitter (udp mode)")
		queue          = flag.Duration("queue", 80*time.Millisecond, "FIFO queue depth (or policer burst horizon when -burst-bytes=0)")
		burstBytes     = flag.Int("burst-bytes", 0, "policer token-bucket burst size in bytes (0 = rate * queue)")
		bidir          = flag.Bool("bidir", false, "run simultaneous full-rate forward and reverse bulk transfer on the same connection")
		revRate        = flag.Float64("rev-rate", 0, "reverse link rate override in Mbps (0 = inherit forward -rate)")
		revLoss        = flag.Float64("rev-loss", -1, "reverse packet loss override in [0, 1) (< 0 = inherit forward -loss)")
		revRTTExtra    = flag.Duration("rev-rtt-extra", 0, "extra one-way delay added to the reverse direction (e.g. 80ms)")
		revQueue       = flag.Duration("rev-queue", 0, "reverse FIFO queue depth override (0 = inherit -queue)")
		sockBuf        = flag.Int("sock-buf", 16<<20, "UDP socket SO_RCVBUF/SO_SNDBUF request in bytes for netem-udp (0 = 16 MiB, <0 = OS default)")
		streams        = flag.Int("streams", 1, "number of concurrent bulk streams (0 = RPC-only)")
		rpc            = flag.Bool("rpc", false, "run concurrent short-flow RPC probes and report P50/P95/P99 latency")
		rpcBytes       = flag.Int("rpc-bytes", 16<<10, "RPC response payload size in bytes")
		rpcInterval    = flag.Duration("rpc-interval", 50*time.Millisecond, "delay between consecutive RPC probes")
		asyncRebuild   = flag.Bool("async-rebuild", false, "enable stream.Config.AsyncRebuild")
		rebuildWorkers = flag.Int("rebuild-workers", 0, "number of concurrent background FEC decode workers (0 = default; >0 implies -async-rebuild)")
		stripeMax      = flag.Int("stripe-max", 0, "override stream.Config.MaxStripe (0 = 256)")
		codec          = flag.String("codec", "auto", "FEC stripe codec: half|full|h12|auto")
		tailRepair     = flag.Bool("tail-repair", true, "enable stream.Config.TailRepair")
		recvClockOWD   = flag.Bool("recv-clock", false, "emit fTallyClock (0x11) for receiver-clock forward OWD & delivery-rate observation (requires both peers to understand fTallyClock)")
		fwdOWD         = flag.Bool("fwd-owd", false, "feed receiver-clock forward-only OWD queue and delivery rate into BBR (implies -recv-clock; emits fTallyClock 0x11, requires peer support)")
		sendmmsg       = flag.Bool("sendmmsg", benchio.DefaultSendMmsg, "batch UDP socket writes with Linux sendmmsg (udp mode)")
		gso            = flag.Bool("gso", benchio.DefaultGSO, "coalesce equal-sized UDP packets with Linux UDP_SEGMENT (udp mode)")
		streamWinMB    = flag.Int("stream-win", 0, "per-stream receive window in MiB (0 = auto max(8, 3*BDP))")
		connWinMB      = flag.Int("conn-win", 0, "connection receive window in MiB (0 = 4 * stream-win)")
		windowMB       = flag.Int("window-mb", 0, "alias for -stream-win (MiB; 0 = auto)")
		mtu            = flag.Int("mtu", 1300, "maximum stream packet payload in bytes")
		dur            = flag.Duration("dur", 5*time.Second, "measurement duration per case")
		warmup         = flag.Duration("warmup", 2*time.Second, "warmup duration before measurement")
		seed           = flag.Int64("seed", 42, "deterministic RNG seed (ignored if -seeds is set)")
		seedsFlag      = flag.String("seeds", "", "comma-separated list of RNG seeds (e.g. 1,2,3,4,5)")
		cpuProfile     = flag.String("cpuprofile", "", "write CPU profile to file")
		memProfile     = flag.String("memprofile", "", "write heap/alloc profile to file")
		stripeStats    = flag.Bool("stripe-stats", false, "collect per-stripe FEC recovery latency/retry distributions")
		jsonOut        = flag.Bool("json", false, "emit JSON array instead of Markdown table")
		jsonlOut       = flag.Bool("jsonl", false, "emit one compact JSON object per line (JSONL)")
	)
	flag.Parse()

	swMB := *streamWinMB
	if swMB == 0 && *windowMB > 0 {
		swMB = *windowMB
	}
	async := *asyncRebuild || *rebuildWorkers > 0
	workers := *rebuildWorkers
	if async && workers <= 0 {
		workers = 1
	}

	opts := benchOpts{
		mode:           strings.ToLower(strings.TrimSpace(*mode)),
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
		rpc:            *rpc,
		rpcBytes:       *rpcBytes,
		rpcInterval:    *rpcInterval,
		asyncRebuild:   async,
		rebuildWorkers: workers,
		stripeMax:      *stripeMax,
		codec:          strings.ToLower(strings.TrimSpace(*codec)),
		tailRepair:     *tailRepair,
		recvClockOWD:   *recvClockOWD || *fwdOWD,
		fwdOWD:         *fwdOWD,
		sendmmsg:       *sendmmsg,
		gso:            *gso,
		streamWinMB:    swMB,
		connWinMB:      *connWinMB,
		mtu:            *mtu,
		dur:            *dur,
		warmup:         *warmup,
		cpuProfile:     *cpuProfile,
		memProfile:     *memProfile,
		stripeStats:    *stripeStats,
		jsonOut:        *jsonOut,
		jsonlOut:       *jsonlOut,
	}
	if opts.mode != "sim" && opts.mode != "udp" {
		fatalf("unknown -mode %q (want sim or udp)", opts.mode)
	}
	if opts.rateMode != "fifo" && opts.rateMode != "policer" {
		fatalf("unknown -rate-mode %q (want fifo or policer)", opts.rateMode)
	}
	switch opts.codec {
	case "half", "full", "h12", "auto":
	default:
		fatalf("unknown -codec %q (want half, full, h12, or auto)", opts.codec)
	}
	if opts.revRate < 0 {
		fatalf("invalid -rev-rate %v (must be >= 0)", opts.revRate)
	}
	if opts.revLoss >= 1 {
		fatalf("invalid -rev-loss %v (must be < 1)", opts.revLoss)
	}
	if opts.rtt/2+opts.revRTTExtra < 0 {
		fatalf("invalid -rev-rtt-extra %v (reverse one-way delay must be >= 0)", opts.revRTTExtra)
	}
	if opts.revQueue < 0 {
		fatalf("invalid -rev-queue %v (must be >= 0)", opts.revQueue)
	}
	if opts.streams < 0 || (opts.streams == 0 && !opts.rpc) {
		fatalf("need -streams > 0 or -rpc")
	}
	if opts.bidir && opts.streams == 0 {
		fatalf("-bidir requires -streams > 0")
	}
	if *matrix {
		opts.rates = []float64{100, 200, 500, 1000}
		opts.losses = []float64{0, 0.10, 0.20, 0.40}
	} else {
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
	}
	if *seedsFlag != "" {
		var err error
		opts.seeds, err = benchio.ParseInt64List(*seedsFlag)
		if err != nil {
			fatalf("invalid -seeds: %v", err)
		}
	} else {
		opts.seeds = []int64{*seed}
	}

	if opts.cpuProfile != "" {
		f, err := os.Create(opts.cpuProfile)
		if err != nil {
			fatalf("create cpuprofile: %v", err)
		}
		if err := pprof.StartCPUProfile(f); err != nil {
			_ = f.Close()
			fatalf("start cpuprofile: %v", err)
		}
		defer func() {
			pprof.StopCPUProfile()
			_ = f.Close()
		}()
	}
	if opts.memProfile != "" {
		defer func() {
			f, err := os.Create(opts.memProfile)
			if err != nil {
				fmt.Fprintf(os.Stderr, "bench: create memprofile: %v\n", err)
				return
			}
			_ = pprof.WriteHeapProfile(f)
			_ = f.Close()
		}()
	}

	var results []benchResult
	var jsonlEnc *json.Encoder
	if opts.jsonlOut {
		jsonlEnc = json.NewEncoder(os.Stdout)
	}
	for _, r := range opts.rates {
		for _, l := range opts.losses {
			for _, s := range opts.seeds {
				res, err := runCase(opts, r, l, s)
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
		if err := enc.Encode(results); err != nil {
			fatalf("encode json: %v", err)
		}
		return
	}
	printMarkdownTable(results, opts.rpc, opts.bidir)
}

func runCase(opts benchOpts, rateMbps, loss float64, seed int64) (benchResult, error) {
	stripeMax := opts.stripeMax
	if stripeMax <= 0 || stripeMax > 256 {
		stripeMax = 256
	}
	fwd, rev := resolveDirections(opts, rateMbps, loss)
	effectiveRTT := fwd.delay + rev.delay
	winRateMbps := max(fwd.rateMbps, rev.rateMbps)

	var (
		cl, sv             *stream.Conn
		clCounts, svCounts *benchio.BatchCounters
		linkStats          func() netem.Stats
		cleanup            func()
		err                error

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
	switch opts.mode {
	case "sim":
		cl, sv, cleanup = setupSimPair(opts, fwd, rev, winRateMbps, effectiveRTT, seed, onRec)
	case "udp":
		cl, sv, clCounts, svCounts, linkStats, cleanup, err = setupUDPPair(opts, fwd, rev, winRateMbps, effectiveRTT, seed, onRec)
		if err != nil {
			return benchResult{}, err
		}
	default:
		return benchResult{}, fmt.Errorf("unknown mode %q", opts.mode)
	}
	defer cleanup()

	stop := make(chan struct{})
	var (
		wg           sync.WaitGroup
		recvBytes    atomic.Int64
		revRecvBytes atomic.Int64
		firstByte    atomic.Bool
		firstRevByte atomic.Bool
	)

	// Server accept loop: handles bulk streams, bidirectional streams, and short-flow RPC probes.
	rpcPayload := make([]byte, opts.rpcBytes)
	for i := range rpcPayload {
		rpcPayload[i] = byte(i)
	}
	acceptCtx, cancelAccept := context.WithCancel(context.Background())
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
				if st.Addr() == "rpc" {
					var req [1]byte
					if _, err := io.ReadFull(st, req[:]); err != nil {
						return
					}
					_, _ = st.Write(rpcPayload)
					_ = st.CloseWrite()
					return
				}
				if strings.HasPrefix(st.Addr(), "bidir:") {
					var sub sync.WaitGroup
					sub.Add(1)
					go func() {
						defer sub.Done()
						buf := make([]byte, 256<<10)
						for {
							select {
							case <-stop:
								return
							default:
							}
							if _, err := st.Write(buf); err != nil {
								return
							}
						}
					}()
					buf := make([]byte, 128<<10)
					for {
						n, err := st.Read(buf)
						if n > 0 {
							recvBytes.Add(int64(n))
							firstByte.Store(true)
						}
						if err != nil {
							break
						}
					}
					sub.Wait()
					return
				}
				buf := make([]byte, 128<<10)
				for {
					n, err := st.Read(buf)
					if n > 0 {
						recvBytes.Add(int64(n))
						firstByte.Store(true)
					}
					if err != nil {
						return
					}
				}
			}(s)
		}
	}()

	// Client bulk writers (plus readers when -bidir is enabled).
	for i := 0; i < opts.streams; i++ {
		addr := fmt.Sprintf("bulk:%d", i)
		if opts.bidir {
			addr = fmt.Sprintf("bidir:%d", i)
		}
		s, err := cl.Open(addr)
		if err != nil {
			cancelAccept()
			close(stop)
			return benchResult{}, fmt.Errorf("open bulk stream: %w", err)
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
							firstRevByte.Store(true)
						}
						if err != nil {
							return
						}
					}
				}()
			}
			buf := make([]byte, 256<<10)
			for {
				select {
				case <-stop:
					sub.Wait()
					return
				default:
				}
				if _, err := st.Write(buf); err != nil {
					sub.Wait()
					return
				}
			}
		}(s)
	}

	// Wait briefly for first bulk byte (both directions when -bidir), then warmup.
	if opts.streams > 0 {
		waitUntil := time.Now().Add(max(3*time.Second, 6*effectiveRTT))
		for time.Now().Before(waitUntil) {
			if firstByte.Load() && (!opts.bidir || firstRevByte.Load()) {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	if opts.warmup > 0 {
		time.Sleep(opts.warmup)
	}

	// Snapshot start of measurement window (monotonic clock via time.Now / time.Since).
	measuring.Store(true)
	user0, sys0, _ := benchio.ProcessCPUTimeSplit()
	t0 := time.Now()
	rx0 := recvBytes.Load()
	revRx0 := revRecvBytes.Load()
	cl0 := cl.Stats()
	sv0 := sv.Stats()
	bc0 := clCounts.Snap()
	var ns0 netem.Stats
	if linkStats != nil {
		ns0 = linkStats()
	}

	// Optional concurrent short-flow RPC prober during measurement window.
	var (
		rpcMu   sync.Mutex
		rpcLats []time.Duration
		rpcDone = make(chan struct{})
	)
	if opts.rpc {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, opts.rpcBytes)
			for {
				select {
				case <-rpcDone:
					return
				default:
				}
				start := time.Now()
				s, err := cl.Open("rpc")
				if err != nil {
					return
				}
				if _, err := s.Write([]byte{1}); err != nil {
					_ = s.Close()
					return
				}
				_ = s.CloseWrite()
				_, err = io.ReadFull(s, buf)
				_ = s.Close()
				if err != nil {
					return
				}
				lat := time.Since(start)
				rpcMu.Lock()
				rpcLats = append(rpcLats, lat)
				rpcMu.Unlock()
				if opts.rpcInterval > 0 {
					timer := time.NewTimer(opts.rpcInterval)
					select {
					case <-rpcDone:
						timer.Stop()
						return
					case <-timer.C:
					}
				}
			}
		}()
	}

	time.Sleep(opts.dur)

	// Snapshot end of measurement window.
	measuring.Store(false)
	wall := time.Since(t0)
	user1, sys1, _ := benchio.ProcessCPUTimeSplit()
	rx1 := recvBytes.Load()
	revRx1 := revRecvBytes.Load()
	cl1 := cl.Stats()
	sv1 := sv.Stats()
	bc1 := clCounts.Snap()
	svbc1 := svCounts.Snap()
	var ns1 netem.Stats
	if linkStats != nil {
		ns1 = linkStats()
	}

	close(rpcDone)
	close(stop)
	cancelAccept()
	cl.Close()
	sv.Close()
	wg.Wait()

	userDelta := user1 - user0
	sysDelta := sys1 - sys0
	cpuDelta := userDelta + sysDelta
	rxDelta := max(rx1-rx0, int64(0))
	revRxDelta := max(revRx1-revRx0, int64(0))
	const ipUDPHdr = 28
	fwdBytes := cl1.SentBytes - cl0.SentBytes
	fwdPkts := cl1.SentPackets - cl0.SentPackets
	revBytes := sv1.SentBytes - sv0.SentBytes
	revPkts := sv1.SentPackets - sv0.SentPackets
	fwdIPBytes := fwdBytes + ipUDPHdr*fwdPkts
	revIPBytes := revBytes + ipUDPHdr*revPkts

	goodputMbps := float64(rxDelta*8) / (wall.Seconds() * 1e6)
	goodputMiB := float64(rxDelta) / (1 << 20)
	totalGoodputBytes := rxDelta
	if opts.bidir {
		totalGoodputBytes += revRxDelta
	}
	totalGoodputMiB := float64(totalGoodputBytes) / (1 << 20)

	wireRatio, fwdIPRatio, bidirIPRatio := 0.0, 0.0, 0.0
	if rxDelta > 0 {
		wireRatio = float64(fwdBytes) / float64(rxDelta)
		fwdIPRatio = float64(fwdIPBytes) / float64(rxDelta)
	}
	if totalGoodputBytes > 0 {
		bidirIPRatio = float64(fwdIPBytes+revIPBytes) / float64(totalGoodputBytes)
	}
	cpuPct := (cpuDelta.Seconds() / wall.Seconds()) * 100
	cpuMsPerMiB, userMsPerMiB, sysMsPerMiB := 0.0, 0.0, 0.0
	if totalGoodputMiB > 0 {
		cpuMsPerMiB = (cpuDelta.Seconds() * 1000) / totalGoodputMiB
		userMsPerMiB = (userDelta.Seconds() * 1000) / totalGoodputMiB
		sysMsPerMiB = (sysDelta.Seconds() * 1000) / totalGoodputMiB
	}
	bcDiff := benchio.DiffBatch(bc0, bc1)
	gsoFallbacks := bc1.GSOFallbacks + svbc1.GSOFallbacks
	pktsPerSyscall := 0.0
	if bcDiff.BatchSyscalls > 0 {
		pktsPerSyscall = float64(bcDiff.BatchPkts) / float64(bcDiff.BatchSyscalls)
	}

	streamWinMB, connWinMB := benchio.ResolveWindowsMB(opts.streamWinMB, opts.connWinMB, winRateMbps, effectiveRTT)
	res := benchResult{
		Mode:               opts.mode,
		RateMode:           opts.rateMode,
		DropFirst:          opts.dropFirst,
		Codec:              opts.codec,
		Seed:               seed,
		RateMbps:           rateMbps,
		RTTMs:              float64(opts.rtt) / float64(time.Millisecond),
		LossPct:            loss * 100,
		LossCorr:           opts.lossCorr,
		QueueMs:            float64(opts.queue) / float64(time.Millisecond),
		BurstBytes:         opts.burstBytes,
		Bidir:              opts.bidir,
		Streams:            opts.streams,
		AsyncRebuild:       opts.asyncRebuild,
		RebuildWorkers:     opts.rebuildWorkers,
		StripeMax:          stripeMax,
		StreamWinMB:        streamWinMB,
		ConnWinMB:          connWinMB,
		TailRepair:         opts.tailRepair,
		DurationSec:        wall.Seconds(),
		GoodputMbps:        goodputMbps,
		GoodputMiB:         goodputMiB,
		WireRatio:          wireRatio,
		FwdIPRatio:         fwdIPRatio,
		BidirIPRatio:       bidirIPRatio,
		FwdIPBytes:         fwdIPBytes,
		RevIPBytes:         revIPBytes,
		FwdPackets:         fwdPkts,
		RevPackets:         revPkts,
		CPUPct:             cpuPct,
		CPUMsPerMiB:        cpuMsPerMiB,
		UserCPUMsPerMiB:    userMsPerMiB,
		SysCPUMsPerMiB:     sysMsPerMiB,
		SendMmsg:           opts.sendmmsg,
		GSO:                opts.gso,
		BatchCalls:         bcDiff.BatchCalls,
		BatchSyscalls:      bcDiff.BatchSyscalls,
		BatchPkts:          bcDiff.BatchPkts,
		PktsPerSyscall:     pktsPerSyscall,
		GSOBatches:         bcDiff.GSOBatches,
		GSOPkts:            bcDiff.GSOPkts,
		GSOFallbacks:       gsoFallbacks,
		Rebuilt:            sv1.Rebuilt - sv0.Rebuilt,
		RepairsSent:        cl1.Repairs - cl0.Repairs,
		RepairsIn:          sv1.RepairsIn - sv0.RepairsIn,
		RepairsLate:        sv1.RepairsLate - sv0.RepairsLate,
		RepairsOver:        sv1.RepairsOver - sv0.RepairsOver,
		PTOs:               cl1.PTOs - cl0.PTOs,
		StripesRebuilt:     sv1.StripesRebuilt - sv0.StripesRebuilt,
		StripesRankRetried: sv1.StripesRankRetried - sv0.StripesRankRetried,
		RankDeficient:      sv1.RankDeficient - sv0.RankDeficient,
		StripesExtraRepair: sv1.StripesExtraRepair - sv0.StripesExtraRepair,
	}
	if opts.recvClockOWD || opts.fwdOWD {
		res.RecvClockOWD = true
		res.UseFwdOWD = opts.fwdOWD
		res.FwdQueueP50Ms = float64(cl1.FwdQueueP50) / float64(time.Millisecond)
		res.FwdQueueMaxMs = float64(cl1.FwdQueueMax) / float64(time.Millisecond)
		res.FwdQueueSamples = cl1.FwdQueueSamples - cl0.FwdQueueSamples
		res.FwdQueueInvalid = cl1.FwdQueueInvalid - cl0.FwdQueueInvalid
		res.RecvRateMbps = cl1.RecvRate * 8 / 1e6
		res.SendRateMbps = cl1.SendRate * 8 / 1e6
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
	if linkStats != nil {
		subU64 := func(a, b uint64) uint64 {
			if b >= a {
				return b - a
			}
			return 0
		}
		sockDrop := subU64(ns0.Up.SockDrop, ns1.Up.SockDrop) + subU64(ns0.Down.SockDrop, ns1.Down.SockDrop)
		res.LinkSockDrop = &sockDrop
		res.LinkQueueP50Ms = float64(ns1.Up.QueueP50) / float64(time.Millisecond)
		res.LinkQueueP95Ms = float64(ns1.Up.QueueP95) / float64(time.Millisecond)
		res.LinkQueueMaxMs = float64(ns1.Up.QueueMax) / float64(time.Millisecond)
		res.LinkLossBurstMax = ns1.Up.LossBurst.MaxRun
	}
	if opts.bidir {
		revMbps := float64(revRxDelta*8) / (wall.Seconds() * 1e6)
		revMiB := float64(revRxDelta) / (1 << 20)
		revWR := 0.0
		if revRxDelta > 0 {
			revWR = float64(revBytes) / float64(revRxDelta)
		}
		revRebuilt := cl1.Rebuilt - cl0.Rebuilt
		revPTOs := sv1.PTOs - sv0.PTOs
		res.RevGoodputMbps = &revMbps
		res.RevGoodputMiB = &revMiB
		res.RevWireRatio = &revWR
		res.RevRebuilt = &revRebuilt
		res.RevPTOs = &revPTOs
	}
	if opts.stripeStats {
		recMu.Lock()
		spans := slices.Clone(recSpans)
		waits := slices.Clone(recWaits)
		res.StripesH12 = recH12Count
		recMu.Unlock()
		if len(spans) > 0 {
			slices.Sort(spans)
			res.StripeSpanP50Ms = float64(benchio.Percentile(spans, 0.50)) / float64(time.Millisecond)
			res.StripeSpanP95Ms = float64(benchio.Percentile(spans, 0.95)) / float64(time.Millisecond)
			res.StripeSpanP99Ms = float64(benchio.Percentile(spans, 0.99)) / float64(time.Millisecond)
		}
		if len(waits) > 0 {
			slices.Sort(waits)
			res.StripeRepairP50Ms = float64(benchio.Percentile(waits, 0.50)) / float64(time.Millisecond)
			res.StripeRepairP95Ms = float64(benchio.Percentile(waits, 0.95)) / float64(time.Millisecond)
			res.StripeRepairP99Ms = float64(benchio.Percentile(waits, 0.99)) / float64(time.Millisecond)
		}
	}
	if opts.rpc {
		rpcMu.Lock()
		lats := slices.Clone(rpcLats)
		rpcMu.Unlock()
		if len(lats) > 0 {
			slices.Sort(lats)
			res.RPCCount = len(lats)
			res.RPCP50Ms = float64(benchio.Percentile(lats, 0.50)) / float64(time.Millisecond)
			res.RPCP95Ms = float64(benchio.Percentile(lats, 0.95)) / float64(time.Millisecond)
			res.RPCP99Ms = float64(benchio.Percentile(lats, 0.99)) / float64(time.Millisecond)
		}
	}
	return res, nil
}

func makeStreamConfig(client bool, opts benchOpts, winRateMbps float64, effectiveRTT time.Duration, seed int64, send func([]byte) error, sendBatch func([][]byte) error, onRec func(stream.StripeRecovery)) stream.Config {
	streamMB, connMB := benchio.ResolveWindowsMB(opts.streamWinMB, opts.connWinMB, winRateMbps, effectiveRTT)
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

// ---- Mode 1: in-process simulated link ----

type simPkt struct {
	b      []byte
	arrive time.Time
}

type simLinkCfg struct {
	rateMbps   float64
	delay      time.Duration
	loss       float64
	lossCorr   float64
	queue      time.Duration
	rateMode   string
	burstBytes int
	dropFirst  bool
	seed       uint64
}

type simLink struct {
	rateBytes  float64
	delay      time.Duration
	loss       float64
	lossCorr   float64
	queueLimit time.Duration
	policer    bool
	burstBytes float64
	dropFirst  bool

	mu       sync.Mutex
	rng      *rand.Rand
	inBurst  bool
	nextFree time.Time
	tokens   float64
	tokensAt time.Time
	deliver  func([]byte)

	ch   chan simPkt
	done chan struct{}
	wg   sync.WaitGroup
}

func newSimLink(cfg simLinkCfg) *simLink {
	rateBytes := cfg.rateMbps * 1e6 / 8
	burst := float64(cfg.burstBytes)
	if burst <= 0 && rateBytes > 0 {
		q := cfg.queue
		if q <= 0 {
			q = 80 * time.Millisecond
		}
		burst = max(rateBytes*q.Seconds(), 4096)
	}
	l := &simLink{
		rateBytes:  rateBytes,
		delay:      cfg.delay,
		loss:       cfg.loss,
		lossCorr:   cfg.lossCorr,
		queueLimit: cfg.queue,
		policer:    cfg.rateMode == "policer",
		burstBytes: burst,
		dropFirst:  cfg.dropFirst,
		rng:        rand.New(rand.NewPCG(cfg.seed, cfg.seed^0x9e3779b97f4a7c15)),
		ch:         make(chan simPkt, 1<<16),
		done:       make(chan struct{}),
	}
	l.wg.Add(1)
	go l.run()
	return l
}

func (l *simLink) shouldDropLocked() bool {
	if l.loss <= 0 {
		return false
	}
	if l.loss >= 1 {
		return true
	}
	if l.lossCorr <= 0 {
		return l.rng.Float64() < l.loss
	}
	if l.inBurst {
		l.inBurst = l.rng.Float64() < l.lossCorr
	} else {
		pEnter := l.loss * (1 - l.lossCorr) / (1 - l.loss)
		l.inBurst = l.rng.Float64() < pEnter
	}
	return l.inBurst
}

func (l *simLink) run() {
	defer l.wg.Done()
	const coalesce = 250 * time.Microsecond
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	var pending simPkt
	hasPending := false
	for {
		var pkt simPkt
		if hasPending {
			pkt, hasPending = pending, false
		} else {
			select {
			case <-l.done:
				return
			case pkt = <-l.ch:
			}
		}
		if d := time.Until(pkt.arrive); d > coalesce {
			timer.Reset(d)
			select {
			case <-l.done:
				return
			case <-timer.C:
			}
		}
		l.deliver(pkt.b)
		// Drain all already-due packets in one batch without extra timer syscalls.
		now := time.Now().Add(coalesce)
		for {
			select {
			case next := <-l.ch:
				if !next.arrive.After(now) {
					l.deliver(next.b)
					continue
				}
				pending, hasPending = next, true
			default:
			}
			break
		}
	}
}

func (l *simLink) close() {
	close(l.done)
	l.wg.Wait()
}

func (l *simLink) send(p []byte) error {
	l.mu.Lock()
	now := time.Now()
	if l.dropFirst {
		if l.shouldDropLocked() {
			l.mu.Unlock()
			return nil
		}
	}
	wireBytes := len(p) + 28
	start := now
	if l.rateBytes > 0 {
		if l.policer {
			if l.tokensAt.IsZero() {
				l.tokens = l.burstBytes
			} else {
				l.tokens = min(l.burstBytes, l.tokens+now.Sub(l.tokensAt).Seconds()*l.rateBytes)
			}
			l.tokensAt = now
			if l.tokens < float64(wireBytes) {
				l.mu.Unlock()
				return nil
			}
			l.tokens -= float64(wireBytes)
		} else {
			if l.nextFree.After(start) {
				start = l.nextFree
			}
			if l.queueLimit > 0 && start.Sub(now) > l.queueLimit {
				l.mu.Unlock()
				return nil
			}
			start = start.Add(time.Duration(float64(wireBytes) / l.rateBytes * float64(time.Second)))
			l.nextFree = start
		}
	}
	if !l.dropFirst {
		if l.shouldDropLocked() {
			l.mu.Unlock()
			return nil
		}
	}
	arrive := start.Add(l.delay)
	l.mu.Unlock()

	cp := make([]byte, len(p))
	copy(cp, p)
	select {
	case l.ch <- simPkt{b: cp, arrive: arrive}:
	default:
	}
	return nil
}

func (l *simLink) sendBatch(pkts [][]byte) error {
	for _, p := range pkts {
		if err := l.send(p); err != nil {
			return err
		}
	}
	return nil
}

func setupSimPair(opts benchOpts, fwd, rev linkDirParams, winRateMbps float64, effectiveRTT time.Duration, seed int64, onRec func(stream.StripeRecovery)) (*stream.Conn, *stream.Conn, func()) {
	up := newSimLink(simLinkCfg{
		rateMbps:   fwd.rateMbps,
		delay:      fwd.delay,
		loss:       fwd.loss,
		lossCorr:   opts.lossCorr,
		queue:      fwd.queue,
		rateMode:   opts.rateMode,
		burstBytes: opts.burstBytes,
		dropFirst:  opts.dropFirst,
		seed:       uint64(seed),
	})
	down := newSimLink(simLinkCfg{
		rateMbps:   rev.rateMbps,
		delay:      rev.delay,
		loss:       rev.loss,
		lossCorr:   opts.lossCorr,
		queue:      rev.queue,
		rateMode:   opts.rateMode,
		burstBytes: opts.burstBytes,
		dropFirst:  opts.dropFirst,
		seed:       uint64(seed + 1),
	})
	cl := stream.New(makeStreamConfig(true, opts, winRateMbps, effectiveRTT, seed, up.send, up.sendBatch, nil))
	sv := stream.New(makeStreamConfig(false, opts, winRateMbps, effectiveRTT, seed, down.send, down.sendBatch, onRec))
	up.deliver = sv.Receive
	down.deliver = cl.Receive
	return cl, sv, func() {
		cl.Close()
		sv.Close()
		up.close()
		down.close()
	}
}

// ---- Mode 2: real UDP sockets through netem-udp ----

func setupUDPPair(opts benchOpts, fwd, rev linkDirParams, winRateMbps float64, effectiveRTT time.Duration, seed int64, onRec func(stream.StripeRecovery)) (*stream.Conn, *stream.Conn, *benchio.BatchCounters, *benchio.BatchCounters, func() netem.Stats, func(), error) {
	srvSock, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		return nil, nil, nil, nil, nil, nil, fmt.Errorf("listen server udp: %w", err)
	}
	if opts.sockBuf > 0 {
		_ = srvSock.SetReadBuffer(opts.sockBuf)
		_ = srvSock.SetWriteBuffer(opts.sockBuf)
	} else if opts.sockBuf == 0 {
		_ = srvSock.SetReadBuffer(16 << 20)
		_ = srvSock.SetWriteBuffer(16 << 20)
	}

	rm := netem.RateModeShaper
	if opts.rateMode == "policer" {
		rm = netem.RateModePolicer
	}
	emu, err := netem.Start(netem.Config{
		ListenAddr:     "127.0.0.1:0",
		TargetAddr:     srvSock.LocalAddr().String(),
		UpDelay:        fwd.delay,
		DownDelay:      rev.delay,
		UpJitter:       opts.jitter,
		DownJitter:     opts.jitter,
		UpLoss:         fwd.loss,
		DownLoss:       rev.loss,
		LossCorr:       opts.lossCorr,
		UpMbps:         fwd.rateMbps,
		DownMbps:       rev.rateMbps,
		QueueDepth:     fwd.queue,
		UpQueueDepth:   fwd.queue,
		DownQueueDepth: rev.queue,
		RateMode:       rm,
		BurstBytes:     opts.burstBytes,
		DropFirst:      opts.dropFirst,
		SocketBuf:      opts.sockBuf,
		Seed:           seed,
	})
	if err != nil {
		_ = srvSock.Close()
		return nil, nil, nil, nil, nil, nil, fmt.Errorf("start netem-udp: %w", err)
	}

	cliSock, err := net.DialUDP("udp4", nil, emu.Addr())
	if err != nil {
		_ = emu.Close()
		_ = srvSock.Close()
		return nil, nil, nil, nil, nil, nil, fmt.Errorf("dial client udp: %w", err)
	}
	if opts.sockBuf > 0 {
		_ = cliSock.SetReadBuffer(opts.sockBuf)
		_ = cliSock.SetWriteBuffer(opts.sockBuf)
	} else if opts.sockBuf == 0 {
		_ = cliSock.SetReadBuffer(16 << 20)
		_ = cliSock.SetWriteBuffer(16 << 20)
	}

	var (
		peerAddr atomic.Pointer[net.UDPAddr]
		clCounts = &benchio.BatchCounters{}
		svCounts = &benchio.BatchCounters{}
	)

	clSend, clBatch, err := benchio.MakeUDPSender(cliSock, opts.sendmmsg, opts.gso, clCounts, nil)
	if err != nil {
		_ = cliSock.Close()
		_ = emu.Close()
		_ = srvSock.Close()
		return nil, nil, nil, nil, nil, nil, fmt.Errorf("init client sender: %w", err)
	}
	svSend, svBatch, err := benchio.MakeUDPSender(srvSock, opts.sendmmsg, opts.gso, svCounts, peerAddr.Load)
	if err != nil {
		_ = cliSock.Close()
		_ = emu.Close()
		_ = srvSock.Close()
		return nil, nil, nil, nil, nil, nil, fmt.Errorf("init server sender: %w", err)
	}

	cl := stream.New(makeStreamConfig(true, opts, winRateMbps, effectiveRTT, seed, clSend, clBatch, nil))
	sv := stream.New(makeStreamConfig(false, opts, winRateMbps, effectiveRTT, seed, svSend, svBatch, onRec))

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		buf := make([]byte, 65535)
		for {
			n, err := cliSock.Read(buf)
			if err != nil {
				if errors.Is(err, net.ErrClosed) {
					return
				}
				return
			}
			cl.Receive(append([]byte(nil), buf[:n]...))
		}
	}()
	go func() {
		defer wg.Done()
		buf := make([]byte, 65535)
		for {
			n, addr, err := srvSock.ReadFromUDP(buf)
			if err != nil {
				if errors.Is(err, net.ErrClosed) {
					return
				}
				return
			}
			peerAddr.Store(addr)
			sv.Receive(append([]byte(nil), buf[:n]...))
		}
	}()

	cleanup := func() {
		cl.Close()
		sv.Close()
		_ = cliSock.Close()
		_ = srvSock.Close()
		_ = emu.Close()
		wg.Wait()
	}
	return cl, sv, clCounts, svCounts, emu.Stats, cleanup, nil
}

// ---- helpers ----

func printMarkdownTable(results []benchResult, showRPC, showBidir bool) {
	var hdr, sep strings.Builder
	hdr.WriteString("| Mode | RateMode | DropFirst | Codec | Rate (Mbps) | RTT (ms) | Loss (%) | Workers | Stripe | Win (MiB) | Goodput (Mbps) |")
	sep.WriteString("|------|----------|-----------|-------|------------:|---------:|---------:|--------:|-------:|----------:|---------------:|")
	if showBidir {
		hdr.WriteString(" Rev (Mbps) |")
		sep.WriteString("-----------:|")
	}
	hdr.WriteString(" Wire Ratio | Bidir IP | CPU (%) | ms CPU/MiB | Rebuilt | PTOs |")
	sep.WriteString("-----------:|---------:|--------:|-----------:|--------:|-----:|")
	if showRPC {
		hdr.WriteString(" RPC n | RPC P50/P95/P99 (ms) |")
		sep.WriteString("------:|---------------------:|")
	}
	fmt.Println(hdr.String())
	fmt.Println(sep.String())
	for _, r := range results {
		var row strings.Builder
		fmt.Fprintf(&row, "| %s | %s | %v | %s | %.0f | %.0f | %.1f | %d | %d | %d/%d | %.2f |",
			r.Mode, r.RateMode, r.DropFirst, r.Codec, r.RateMbps, r.RTTMs, r.LossPct, r.RebuildWorkers, r.StripeMax, r.StreamWinMB, r.ConnWinMB,
			r.GoodputMbps)
		if showBidir {
			revMbps := 0.0
			if r.RevGoodputMbps != nil {
				revMbps = *r.RevGoodputMbps
			}
			fmt.Fprintf(&row, " %.2f |", revMbps)
		}
		fmt.Fprintf(&row, " %.3f | %.3f | %.1f | %.3f | %d | %d |",
			r.WireRatio, r.BidirIPRatio, r.CPUPct, r.CPUMsPerMiB, r.Rebuilt, r.PTOs)
		if showRPC {
			fmt.Fprintf(&row, " %d | %.1f / %.1f / %.1f |", r.RPCCount, r.RPCP50Ms, r.RPCP95Ms, r.RPCP99Ms)
		}
		fmt.Println(row.String())
	}
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "bench: "+format+"\n", args...)
	os.Exit(1)
}
