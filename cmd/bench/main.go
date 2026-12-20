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
	"math"
	"math/rand/v2"
	"net"
	"os"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	netem "github.com/aborkun/netem-udp"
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
	streams        int
	rpc            bool
	rpcBytes       int
	rpcInterval    time.Duration
	asyncRebuild   bool
	rebuildWorkers int
	stripeMax      int
	codec          string
	tailRepair     bool
	sendmmsg       bool
	gso            bool
	streamWinMB    int
	connWinMB      int
	mtu            int
	dur            time.Duration
	warmup         time.Duration
	seed           int64
	cpuProfile     string
	memProfile     string
	stripeStats    bool
	jsonOut        bool
}

type benchResult struct {
	Mode           string  `json:"mode"`
	RateMode       string  `json:"rate_mode"`
	DropFirst      bool    `json:"drop_first"`
	Codec          string  `json:"codec"`
	RateMbps       float64 `json:"rate_mbps"`
	RTTMs          float64 `json:"rtt_ms"`
	LossPct        float64 `json:"loss_pct"`
	QueueMs        float64 `json:"queue_ms"`
	Streams        int     `json:"streams"`
	AsyncRebuild   bool    `json:"async_rebuild"`
	RebuildWorkers int     `json:"rebuild_workers"`
	StripeMax      int     `json:"stripe_max"`
	StreamWinMB    int     `json:"stream_win_mb"`
	ConnWinMB      int     `json:"conn_win_mb"`
	TailRepair     bool    `json:"tail_repair"`
	DurationSec    float64 `json:"duration_sec"`

	GoodputMbps     float64 `json:"goodput_mbps"`
	GoodputMiB      float64 `json:"goodput_mib"`
	WireRatio       float64 `json:"wire_ratio"`
	FwdIPRatio      float64 `json:"fwd_ip_ratio"`
	BidirIPRatio    float64 `json:"bidir_ip_ratio"`
	FwdIPBytes      uint64  `json:"fwd_ip_bytes"`
	RevIPBytes      uint64  `json:"rev_ip_bytes"`
	FwdPackets      uint64  `json:"fwd_packets"`
	RevPackets      uint64  `json:"rev_packets"`
	CPUPct          float64 `json:"cpu_pct"`
	CPUMsPerMiB     float64 `json:"cpu_ms_per_mib"`
	UserCPUMsPerMiB float64 `json:"user_cpu_ms_per_mib,omitempty"`
	SysCPUMsPerMiB  float64 `json:"sys_cpu_ms_per_mib,omitempty"`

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
	RepairsSent        uint64  `json:"repairs_sent"`
	RepairsIn          uint64  `json:"repairs_in"`
	RepairsLate        uint64  `json:"repairs_late"`
	RepairsOver        uint64  `json:"repairs_over"`
	PTOs               uint64  `json:"ptos"`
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
		streams        = flag.Int("streams", 1, "number of concurrent bulk streams (0 = RPC-only)")
		rpc            = flag.Bool("rpc", false, "run concurrent short-flow RPC probes and report P50/P95/P99 latency")
		rpcBytes       = flag.Int("rpc-bytes", 16<<10, "RPC response payload size in bytes")
		rpcInterval    = flag.Duration("rpc-interval", 50*time.Millisecond, "delay between consecutive RPC probes")
		asyncRebuild   = flag.Bool("async-rebuild", false, "enable stream.Config.AsyncRebuild")
		rebuildWorkers = flag.Int("rebuild-workers", 0, "number of concurrent background FEC decode workers (0 = default; >0 implies -async-rebuild)")
		stripeMax      = flag.Int("stripe-max", 0, "override stream.Config.MaxStripe (0 = 256)")
		codec          = flag.String("codec", "auto", "FEC stripe codec: half|full|h12|auto")
		tailRepair     = flag.Bool("tail-repair", true, "enable stream.Config.TailRepair")
		sendmmsg       = flag.Bool("sendmmsg", defaultSendMmsg, "batch UDP socket writes with Linux sendmmsg (udp mode)")
		gso            = flag.Bool("gso", defaultGSO, "coalesce equal-sized UDP packets with Linux UDP_SEGMENT (udp mode)")
		streamWinMB    = flag.Int("stream-win", 0, "per-stream receive window in MiB (0 = auto max(8, 3*BDP))")
		connWinMB      = flag.Int("conn-win", 0, "connection receive window in MiB (0 = 4 * stream-win)")
		windowMB       = flag.Int("window-mb", 0, "alias for -stream-win (MiB; 0 = auto)")
		mtu            = flag.Int("mtu", 1300, "maximum stream packet payload in bytes")
		dur            = flag.Duration("dur", 5*time.Second, "measurement duration per case")
		warmup         = flag.Duration("warmup", 2*time.Second, "warmup duration before measurement")
		seed           = flag.Int64("seed", 42, "deterministic RNG seed")
		cpuProfile     = flag.String("cpuprofile", "", "write CPU profile to file")
		memProfile     = flag.String("memprofile", "", "write heap/alloc profile to file")
		stripeStats    = flag.Bool("stripe-stats", false, "collect per-stripe FEC recovery latency/retry distributions")
		jsonOut        = flag.Bool("json", false, "emit JSON instead of Markdown table")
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
		streams:        *streams,
		rpc:            *rpc,
		rpcBytes:       *rpcBytes,
		rpcInterval:    *rpcInterval,
		asyncRebuild:   async,
		rebuildWorkers: workers,
		stripeMax:      *stripeMax,
		codec:          strings.ToLower(strings.TrimSpace(*codec)),
		tailRepair:     *tailRepair,
		sendmmsg:       *sendmmsg,
		gso:            *gso,
		streamWinMB:    swMB,
		connWinMB:      *connWinMB,
		mtu:            *mtu,
		dur:            *dur,
		warmup:         *warmup,
		seed:           *seed,
		cpuProfile:     *cpuProfile,
		memProfile:     *memProfile,
		stripeStats:    *stripeStats,
		jsonOut:        *jsonOut,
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
	if opts.streams < 0 || (opts.streams == 0 && !opts.rpc) {
		fatalf("need -streams > 0 or -rpc")
	}
	if *matrix {
		opts.rates = []float64{100, 200, 500, 1000}
		opts.losses = []float64{0, 0.10, 0.20, 0.40}
	} else {
		var err error
		if *ratesFlag != "" {
			opts.rates, err = parseFloatList(*ratesFlag)
			if err != nil {
				fatalf("invalid -rates: %v", err)
			}
		} else {
			opts.rates = []float64{*rate}
		}
		if *lossesFlag != "" {
			opts.losses, err = parseFloatList(*lossesFlag)
			if err != nil {
				fatalf("invalid -losses: %v", err)
			}
		} else {
			opts.losses = []float64{*loss}
		}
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
	caseIdx := int64(0)
	for _, r := range opts.rates {
		for _, l := range opts.losses {
			res, err := runCase(opts, r, l, opts.seed+caseIdx*1009)
			if err != nil {
				fatalf("case rate=%.0fM loss=%.2f failed: %v", r, l, err)
			}
			results = append(results, res)
			caseIdx++
		}
	}

	if opts.jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(results); err != nil {
			fatalf("encode json: %v", err)
		}
		return
	}
	printMarkdownTable(results, opts.rpc)
}

func runCase(opts benchOpts, rateMbps, loss float64, seed int64) (benchResult, error) {
	stripeMax := opts.stripeMax
	if stripeMax <= 0 || stripeMax > 256 {
		stripeMax = 256
	}
	var (
		cl, sv             *stream.Conn
		clCounts, svCounts *batchCounters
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
		cl, sv, cleanup = setupSimPair(opts, rateMbps, loss, seed, onRec)
	case "udp":
		cl, sv, clCounts, svCounts, cleanup, err = setupUDPPair(opts, rateMbps, loss, seed, onRec)
		if err != nil {
			return benchResult{}, err
		}
	default:
		return benchResult{}, fmt.Errorf("unknown mode %q", opts.mode)
	}
	defer cleanup()

	stop := make(chan struct{})
	var (
		wg        sync.WaitGroup
		recvBytes atomic.Int64
		firstByte atomic.Bool
	)

	// Server accept loop: handles bulk streams and short-flow RPC probes.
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

	// Client bulk writers.
	for i := 0; i < opts.streams; i++ {
		s, err := cl.Open(fmt.Sprintf("bulk:%d", i))
		if err != nil {
			cancelAccept()
			close(stop)
			return benchResult{}, fmt.Errorf("open bulk stream: %w", err)
		}
		wg.Add(1)
		go func(st *stream.Stream) {
			defer wg.Done()
			defer st.Close()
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
		}(s)
	}

	// Wait briefly for first bulk byte (if bulk streams enabled), then warmup.
	if opts.streams > 0 {
		waitUntil := time.Now().Add(max(3*time.Second, 6*opts.rtt))
		for !firstByte.Load() && time.Now().Before(waitUntil) {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if opts.warmup > 0 {
		time.Sleep(opts.warmup)
	}

	// Snapshot start of measurement window.
	measuring.Store(true)
	user0, sys0, _ := processCPUTimeSplit()
	t0 := time.Now()
	rx0 := recvBytes.Load()
	cl0 := cl.Stats()
	sv0 := sv.Stats()
	bc0 := clCounts.snap()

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
	t1 := time.Now()
	user1, sys1, _ := processCPUTimeSplit()
	rx1 := recvBytes.Load()
	cl1 := cl.Stats()
	sv1 := sv.Stats()
	bc1 := clCounts.snap()
	svbc1 := svCounts.snap()

	close(rpcDone)
	close(stop)
	cancelAccept()
	cl.Close()
	sv.Close()
	wg.Wait()

	wall := t1.Sub(t0)
	userDelta := user1 - user0
	sysDelta := sys1 - sys0
	cpuDelta := userDelta + sysDelta
	rxDelta := max(rx1-rx0, int64(0))
	const ipUDPHdr = 28
	fwdBytes := cl1.SentBytes - cl0.SentBytes
	fwdPkts := cl1.SentPackets - cl0.SentPackets
	revBytes := sv1.SentBytes - sv0.SentBytes
	revPkts := sv1.SentPackets - sv0.SentPackets
	fwdIPBytes := fwdBytes + ipUDPHdr*fwdPkts
	revIPBytes := revBytes + ipUDPHdr*revPkts

	goodputMbps := float64(rxDelta*8) / (wall.Seconds() * 1e6)
	goodputMiB := float64(rxDelta) / (1 << 20)
	wireRatio, fwdIPRatio, bidirIPRatio := 0.0, 0.0, 0.0
	if rxDelta > 0 {
		wireRatio = float64(fwdBytes) / float64(rxDelta)
		fwdIPRatio = float64(fwdIPBytes) / float64(rxDelta)
		bidirIPRatio = float64(fwdIPBytes+revIPBytes) / float64(rxDelta)
	}
	cpuPct := (cpuDelta.Seconds() / wall.Seconds()) * 100
	cpuMsPerMiB, userMsPerMiB, sysMsPerMiB := 0.0, 0.0, 0.0
	if goodputMiB > 0 {
		cpuMsPerMiB = (cpuDelta.Seconds() * 1000) / goodputMiB
		userMsPerMiB = (userDelta.Seconds() * 1000) / goodputMiB
		sysMsPerMiB = (sysDelta.Seconds() * 1000) / goodputMiB
	}
	batchCalls := bc1.BatchCalls - bc0.BatchCalls
	batchSyscalls := bc1.BatchSyscalls - bc0.BatchSyscalls
	batchPkts := bc1.BatchPkts - bc0.BatchPkts
	gsoBatches := bc1.GSOBatches - bc0.GSOBatches
	gsoPkts := bc1.GSOPkts - bc0.GSOPkts
	// Report cumulative fallbacks so a warmup-time GSO disable is never hidden.
	gsoFallbacks := bc1.GSOFallbacks + svbc1.GSOFallbacks
	pktsPerSyscall := 0.0
	if batchSyscalls > 0 {
		pktsPerSyscall = float64(batchPkts) / float64(batchSyscalls)
	}

	streamWinMB, connWinMB := resolveWindowsMB(opts, rateMbps)
	res := benchResult{
		Mode:               opts.mode,
		RateMode:           opts.rateMode,
		DropFirst:          opts.dropFirst,
		Codec:              opts.codec,
		RateMbps:           rateMbps,
		RTTMs:              float64(opts.rtt) / float64(time.Millisecond),
		LossPct:            loss * 100,
		QueueMs:            float64(opts.queue) / float64(time.Millisecond),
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
		BatchCalls:         batchCalls,
		BatchSyscalls:      batchSyscalls,
		BatchPkts:          batchPkts,
		PktsPerSyscall:     pktsPerSyscall,
		GSOBatches:         gsoBatches,
		GSOPkts:            gsoPkts,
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
	if opts.stripeStats {
		recMu.Lock()
		spans := slices.Clone(recSpans)
		waits := slices.Clone(recWaits)
		res.StripesH12 = recH12Count
		recMu.Unlock()
		if len(spans) > 0 {
			slices.Sort(spans)
			res.StripeSpanP50Ms = float64(percentile(spans, 0.50)) / float64(time.Millisecond)
			res.StripeSpanP95Ms = float64(percentile(spans, 0.95)) / float64(time.Millisecond)
			res.StripeSpanP99Ms = float64(percentile(spans, 0.99)) / float64(time.Millisecond)
		}
		if len(waits) > 0 {
			slices.Sort(waits)
			res.StripeRepairP50Ms = float64(percentile(waits, 0.50)) / float64(time.Millisecond)
			res.StripeRepairP95Ms = float64(percentile(waits, 0.95)) / float64(time.Millisecond)
			res.StripeRepairP99Ms = float64(percentile(waits, 0.99)) / float64(time.Millisecond)
		}
	}
	if opts.rpc {
		rpcMu.Lock()
		lats := slices.Clone(rpcLats)
		rpcMu.Unlock()
		if len(lats) > 0 {
			slices.Sort(lats)
			res.RPCCount = len(lats)
			res.RPCP50Ms = float64(percentile(lats, 0.50)) / float64(time.Millisecond)
			res.RPCP95Ms = float64(percentile(lats, 0.95)) / float64(time.Millisecond)
			res.RPCP99Ms = float64(percentile(lats, 0.99)) / float64(time.Millisecond)
		}
	}
	return res, nil
}

func resolveWindowsMB(opts benchOpts, rateMbps float64) (streamMB, connMB int) {
	streamMB = opts.streamWinMB
	if streamMB <= 0 {
		bdpBytes := (rateMbps * 1e6 / 8) * opts.rtt.Seconds()
		autoMB := int(math.Ceil(3 * bdpBytes / (1 << 20)))
		streamMB = max(8, autoMB)
	}
	connMB = opts.connWinMB
	if connMB <= 0 {
		connMB = 4 * streamMB
	}
	return streamMB, connMB
}

func makeStreamConfig(client bool, opts benchOpts, rateMbps float64, send func([]byte) error, sendBatch func([][]byte) error, onRec func(stream.StripeRecovery)) stream.Config {
	streamMB, connMB := resolveWindowsMB(opts, rateMbps)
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
		AsyncRebuild:      opts.asyncRebuild,
		RebuildWorkers:    opts.rebuildWorkers,
		MaxStripe:         opts.stripeMax,
		FECMode:           stream.FECMode(opts.codec),
		OnStripeRecovered: onRec,
	}
}

// ---- Mode 1: in-process simulated link ----

type simPkt struct {
	b      []byte
	arrive time.Time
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

func newSimLink(opts benchOpts, rateMbps, loss float64, seed uint64) *simLink {
	rateBytes := rateMbps * 1e6 / 8
	burst := float64(opts.burstBytes)
	if burst <= 0 && rateBytes > 0 {
		q := opts.queue
		if q <= 0 {
			q = 80 * time.Millisecond
		}
		burst = max(rateBytes*q.Seconds(), 4096)
	}
	l := &simLink{
		rateBytes:  rateBytes,
		delay:      opts.rtt / 2,
		loss:       loss,
		lossCorr:   opts.lossCorr,
		queueLimit: opts.queue,
		policer:    opts.rateMode == "policer",
		burstBytes: burst,
		dropFirst:  opts.dropFirst,
		rng:        rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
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

func setupSimPair(opts benchOpts, rateMbps, loss float64, seed int64, onRec func(stream.StripeRecovery)) (*stream.Conn, *stream.Conn, func()) {
	up := newSimLink(opts, rateMbps, loss, uint64(seed))
	down := newSimLink(opts, rateMbps, loss, uint64(seed+1))
	cl := stream.New(makeStreamConfig(true, opts, rateMbps, up.send, up.sendBatch, nil))
	sv := stream.New(makeStreamConfig(false, opts, rateMbps, down.send, down.sendBatch, onRec))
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

func setupUDPPair(opts benchOpts, rateMbps, loss float64, seed int64, onRec func(stream.StripeRecovery)) (*stream.Conn, *stream.Conn, *batchCounters, *batchCounters, func(), error) {
	srvSock, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		return nil, nil, nil, nil, nil, fmt.Errorf("listen server udp: %w", err)
	}
	_ = srvSock.SetReadBuffer(8 << 20)
	_ = srvSock.SetWriteBuffer(8 << 20)

	rm := netem.RateModeShaper
	if opts.rateMode == "policer" {
		rm = netem.RateModePolicer
	}
	emu, err := netem.Start(netem.Config{
		ListenAddr: "127.0.0.1:0",
		TargetAddr: srvSock.LocalAddr().String(),
		UpDelay:    opts.rtt / 2,
		DownDelay:  opts.rtt / 2,
		UpJitter:   opts.jitter,
		DownJitter: opts.jitter,
		UpLoss:     loss,
		DownLoss:   loss,
		LossCorr:   opts.lossCorr,
		UpMbps:     rateMbps,
		DownMbps:   rateMbps,
		QueueDepth: opts.queue,
		RateMode:   rm,
		BurstBytes: opts.burstBytes,
		DropFirst:  opts.dropFirst,
		Seed:       seed,
	})
	if err != nil {
		_ = srvSock.Close()
		return nil, nil, nil, nil, nil, fmt.Errorf("start netem-udp: %w", err)
	}

	cliSock, err := net.DialUDP("udp4", nil, emu.Addr())
	if err != nil {
		_ = emu.Close()
		_ = srvSock.Close()
		return nil, nil, nil, nil, nil, fmt.Errorf("dial client udp: %w", err)
	}
	_ = cliSock.SetReadBuffer(8 << 20)
	_ = cliSock.SetWriteBuffer(8 << 20)

	var (
		peerAddr atomic.Pointer[net.UDPAddr]
		clCounts = &batchCounters{}
		svCounts = &batchCounters{}
	)

	clSend := func(p []byte) error {
		_, err := cliSock.Write(p)
		return err
	}
	clBatch := func(pkts [][]byte) error {
		if len(pkts) == 0 {
			return nil
		}
		clCounts.BatchCalls.Add(1)
		clCounts.BatchPkts.Add(int64(len(pkts)))
		for _, p := range pkts {
			if _, err := cliSock.Write(p); err != nil {
				return err
			}
			clCounts.BatchSyscalls.Add(1)
		}
		return nil
	}
	svSend := func(p []byte) error {
		addr := peerAddr.Load()
		if addr == nil {
			return nil
		}
		_, err := srvSock.WriteToUDP(p, addr)
		return err
	}
	svBatch := func(pkts [][]byte) error {
		addr := peerAddr.Load()
		if addr == nil || len(pkts) == 0 {
			return nil
		}
		svCounts.BatchCalls.Add(1)
		svCounts.BatchPkts.Add(int64(len(pkts)))
		for _, p := range pkts {
			if _, err := srvSock.WriteToUDP(p, addr); err != nil {
				return err
			}
			svCounts.BatchSyscalls.Add(1)
		}
		return nil
	}
	if opts.gso || opts.sendmmsg {
		clMmsg, err := newMMSGSender(cliSock, clCounts)
		if err != nil {
			_ = cliSock.Close()
			_ = emu.Close()
			_ = srvSock.Close()
			return nil, nil, nil, nil, nil, fmt.Errorf("init client sendmmsg: %w", err)
		}
		svMmsg, err := newMMSGSender(srvSock, svCounts)
		if err != nil {
			_ = cliSock.Close()
			_ = emu.Close()
			_ = srvSock.Close()
			return nil, nil, nil, nil, nil, fmt.Errorf("init server sendmmsg: %w", err)
		}
		if opts.gso {
			clGSO, err := newGSOSender(cliSock, clMmsg, clCounts)
			if err != nil {
				_ = cliSock.Close()
				_ = emu.Close()
				_ = srvSock.Close()
				return nil, nil, nil, nil, nil, fmt.Errorf("init client gso: %w", err)
			}
			svGSO, err := newGSOSender(srvSock, svMmsg, svCounts)
			if err != nil {
				_ = cliSock.Close()
				_ = emu.Close()
				_ = srvSock.Close()
				return nil, nil, nil, nil, nil, fmt.Errorf("init server gso: %w", err)
			}
			clBatch = func(pkts [][]byte) error {
				return clGSO.sendBatch(pkts, nil)
			}
			svBatch = func(pkts [][]byte) error {
				addr := peerAddr.Load()
				if addr == nil {
					return nil
				}
				return svGSO.sendBatch(pkts, addr)
			}
		} else {
			clBatch = func(pkts [][]byte) error {
				return clMmsg.sendBatch(pkts, nil)
			}
			svBatch = func(pkts [][]byte) error {
				addr := peerAddr.Load()
				if addr == nil {
					return nil
				}
				return svMmsg.sendBatch(pkts, addr)
			}
		}
	}

	cl := stream.New(makeStreamConfig(true, opts, rateMbps, clSend, clBatch, nil))
	sv := stream.New(makeStreamConfig(false, opts, rateMbps, svSend, svBatch, onRec))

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
	return cl, sv, clCounts, svCounts, cleanup, nil
}

// ---- helpers ----

func parseFloatList(s string) ([]float64, error) {
	var out []float64
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		v, err := strconv.ParseFloat(part, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, fmt.Errorf("invalid float %q", part)
		}
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil, errors.New("empty list")
	}
	return out, nil
}

func percentile(sorted []time.Duration, q float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(q*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func printMarkdownTable(results []benchResult, showRPC bool) {
	if showRPC {
		fmt.Println("| Mode | RateMode | DropFirst | Codec | Rate (Mbps) | RTT (ms) | Loss (%) | Workers | Stripe | Win (MiB) | Goodput (Mbps) | Wire Ratio | Bidir IP | CPU (%) | ms CPU/MiB | Rebuilt | PTOs | RPC n | RPC P50/P95/P99 (ms) |")
		fmt.Println("|------|----------|-----------|-------|------------:|---------:|---------:|--------:|-------:|----------:|---------------:|-----------:|---------:|--------:|-----------:|--------:|-----:|------:|---------------------:|")
	} else {
		fmt.Println("| Mode | RateMode | DropFirst | Codec | Rate (Mbps) | RTT (ms) | Loss (%) | Workers | Stripe | Win (MiB) | Goodput (Mbps) | Wire Ratio | Bidir IP | CPU (%) | ms CPU/MiB | Rebuilt | PTOs |")
		fmt.Println("|------|----------|-----------|-------|------------:|---------:|---------:|--------:|-------:|----------:|---------------:|-----------:|---------:|--------:|-----------:|--------:|-----:|")
	}
	for _, r := range results {
		if showRPC {
			fmt.Printf("| %s | %s | %v | %s | %.0f | %.0f | %.1f | %d | %d | %d/%d | %.2f | %.3f | %.3f | %.1f | %.3f | %d | %d | %d | %.1f / %.1f / %.1f |\n",
				r.Mode, r.RateMode, r.DropFirst, r.Codec, r.RateMbps, r.RTTMs, r.LossPct, r.RebuildWorkers, r.StripeMax, r.StreamWinMB, r.ConnWinMB,
				r.GoodputMbps, r.WireRatio, r.BidirIPRatio, r.CPUPct, r.CPUMsPerMiB, r.Rebuilt, r.PTOs,
				r.RPCCount, r.RPCP50Ms, r.RPCP95Ms, r.RPCP99Ms)
		} else {
			fmt.Printf("| %s | %s | %v | %s | %.0f | %.0f | %.1f | %d | %d | %d/%d | %.2f | %.3f | %.3f | %.1f | %.3f | %d | %d |\n",
				r.Mode, r.RateMode, r.DropFirst, r.Codec, r.RateMbps, r.RTTMs, r.LossPct, r.RebuildWorkers, r.StripeMax, r.StreamWinMB, r.ConnWinMB,
				r.GoodputMbps, r.WireRatio, r.BidirIPRatio, r.CPUPct, r.CPUMsPerMiB, r.Rebuilt, r.PTOs)
		}
	}
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "bench: "+format+"\n", args...)
	os.Exit(1)
}
