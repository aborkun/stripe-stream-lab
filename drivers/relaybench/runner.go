// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/relay"
	"github.com/AFK-in-RL/tsubasa/sizing"
	netem "github.com/aborkun/netem-udp"
)

type netemTotals struct {
	upPkts        uint64
	upBytes       uint64
	downPkts      uint64
	downBytes     uint64
	lossDropUp    uint64
	lossDropDown  uint64
	queueDropUp   uint64
	queueDropDown uint64
	sockDropUp    uint64
	sockDropDown  uint64
}

type dirPktBytes struct {
	upPkts    uint64
	upBytes   uint64
	downPkts  uint64
	downBytes uint64
}

type emulatorSnapshot struct {
	totals    netemTotals
	routes    map[int]dirPktBytes
	numRoutes int
}

func snapshotEmulators(ems []*netem.Emulator) ([]emulatorSnapshot, netemTotals) {
	snaps := make([]emulatorSnapshot, len(ems))
	var agg netemTotals
	for i, em := range ems {
		st := em.Stats()
		nt := netemTotals{
			upPkts:        st.Up.RxPkts,
			upBytes:       st.Up.RxBytes,
			downPkts:      st.Down.RxPkts,
			downBytes:     st.Down.RxBytes,
			lossDropUp:    st.Up.LossDrop,
			lossDropDown:  st.Down.LossDrop,
			queueDropUp:   st.Up.QueueDrop,
			queueDropDown: st.Down.QueueDrop,
			sockDropUp:    st.Up.SockDrop,
			sockDropDown:  st.Down.SockDrop,
		}
		routes := make(map[int]dirPktBytes)
		for _, fl := range st.PerFlow {
			cur := routes[fl.Route]
			cur.upPkts += fl.Up.RxPkts
			cur.upBytes += fl.Up.RxBytes
			cur.downPkts += fl.Down.RxPkts
			cur.downBytes += fl.Down.RxBytes
			routes[fl.Route] = cur
		}
		nRoutes := len(em.Addrs())
		if nRoutes < 1 {
			nRoutes = 1
		}
		snaps[i] = emulatorSnapshot{
			totals:    nt,
			routes:    routes,
			numRoutes: nRoutes,
		}
		agg.upPkts += nt.upPkts
		agg.upBytes += nt.upBytes
		agg.downPkts += nt.downPkts
		agg.downBytes += nt.downBytes
		agg.lossDropUp += nt.lossDropUp
		agg.lossDropDown += nt.lossDropDown
		agg.queueDropUp += nt.queueDropUp
		agg.queueDropDown += nt.queueDropDown
		agg.sockDropUp += nt.sockDropUp
		agg.sockDropDown += nt.sockDropDown
	}
	return snaps, agg
}

func subU64(a, b uint64) uint64 {
	if a <= b {
		return 0
	}
	return a - b
}

func diffNetem(post, pre netemTotals) netemTotals {
	return netemTotals{
		upPkts:        subU64(post.upPkts, pre.upPkts),
		upBytes:       subU64(post.upBytes, pre.upBytes),
		downPkts:      subU64(post.downPkts, pre.downPkts),
		downBytes:     subU64(post.downBytes, pre.downBytes),
		lossDropUp:    subU64(post.lossDropUp, pre.lossDropUp),
		lossDropDown:  subU64(post.lossDropDown, pre.lossDropDown),
		queueDropUp:   subU64(post.queueDropUp, pre.queueDropUp),
		queueDropDown: subU64(post.queueDropDown, pre.queueDropDown),
		sockDropUp:    subU64(post.sockDropUp, pre.sockDropUp),
		sockDropDown:  subU64(post.sockDropDown, pre.sockDropDown),
	}
}

func diffEmulators(post, pre []emulatorSnapshot) ([]EmulatorStatRecord, []RouteStatRecord) {
	if len(post) == 0 {
		return []EmulatorStatRecord{}, []RouteStatRecord{}
	}
	emRecs := make([]EmulatorStatRecord, 0, len(post))
	routeRecs := make([]RouteStatRecord, 0, len(post))
	for i, ps := range post {
		var preTot netemTotals
		var preRoutes map[int]dirPktBytes
		if i < len(pre) {
			preTot = pre[i].totals
			preRoutes = pre[i].routes
		}
		d := diffNetem(ps.totals, preTot)
		emRecs = append(emRecs, EmulatorStatRecord{
			Index:     i,
			UpPkts:    d.upPkts,
			UpBytes:   d.upBytes,
			DownPkts:  d.downPkts,
			DownBytes: d.downBytes,
		})

		routeSet := make(map[int]struct{}, ps.numRoutes+len(ps.routes))
		for r := range ps.numRoutes {
			routeSet[r] = struct{}{}
		}
		for r := range ps.routes {
			routeSet[r] = struct{}{}
		}
		routeIDs := make([]int, 0, len(routeSet))
		for r := range routeSet {
			routeIDs = append(routeIDs, r)
		}
		slices.Sort(routeIDs)
		for _, r := range routeIDs {
			p := ps.routes[r]
			b := preRoutes[r]
			routeRecs = append(routeRecs, RouteStatRecord{
				Emulator:  i,
				Route:     r,
				UpPkts:    subU64(p.upPkts, b.upPkts),
				UpBytes:   subU64(p.upBytes, b.upBytes),
				DownPkts:  subU64(p.downPkts, b.downPkts),
				DownBytes: subU64(p.downBytes, b.downBytes),
			})
		}
	}
	return emRecs, routeRecs
}

type pathCounters struct {
	sent      uint64
	recv      uint64
	sentBytes uint64
	recvBytes uint64
}

func snapshotPaths(cli *relay.Client) map[uint8]pathCounters {
	out := make(map[uint8]pathCounters)
	for _, p := range cli.Paths() {
		out[p.ID] = pathCounters{
			sent:      p.Sent,
			recv:      p.Recv,
			sentBytes: p.Went,
			recvBytes: p.Came,
		}
	}
	return out
}

func diffPaths(post, pre map[uint8]pathCounters) ([]PathStatRecord, int) {
	if len(post) == 0 {
		return []PathStatRecord{}, 0
	}
	ids := make([]uint8, 0, len(post))
	for id := range post {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	recs := make([]PathStatRecord, 0, len(ids))
	active := 0
	for _, id := range ids {
		p := post[id]
		b := pre[id]
		rec := PathStatRecord{
			ID:        int(id),
			SentPkts:  subU64(p.sent, b.sent),
			RecvPkts:  subU64(p.recv, b.recv),
			SentBytes: subU64(p.sentBytes, b.sentBytes),
			RecvBytes: subU64(p.recvBytes, b.recvBytes),
		}
		if rec.SentPkts > 0 || rec.RecvPkts > 0 {
			active++
		}
		recs = append(recs, rec)
	}
	return recs, active
}

func msToDuration(ms float64) time.Duration {
	if ms <= 0 {
		return 0
	}
	return time.Duration(ms * float64(time.Millisecond))
}

func deriveEmulatorSeed(base int64, pathIdx int) int64 {
	if pathIdx == 0 {
		return base
	}
	mixed := splitmix64(uint64(base)^0x9e3779b97f4a7c15) ^ splitmix64(uint64(pathIdx)+1)
	return int64(mixed & 0x7fffffffffffffff)
}

func baseNetemConfig(cfg Config, seed int64, steps []netem.PathStep, extraDelay time.Duration) netem.Config {
	rm := netem.RateMode(cfg.RateMode)
	qDepth := msToDuration(cfg.QueueDepthMs)
	return netem.Config{
		// Explicitly populate directional fields only so symmetric defaults
		// never override directional zeroes.
		UpDelay:        msToDuration(cfg.UpDelayMs) + extraDelay,
		DownDelay:      msToDuration(cfg.DownDelayMs) + extraDelay,
		UpJitter:       msToDuration(cfg.UpJitterMs),
		DownJitter:     msToDuration(cfg.DownJitterMs),
		UpLoss:         cfg.UpLossPct / 100.0,
		DownLoss:       cfg.DownLossPct / 100.0,
		UpLossCorr:     cfg.UpLossCorr,
		DownLossCorr:   cfg.DownLossCorr,
		UpMbps:         cfg.UpRateMbps,
		DownMbps:       cfg.DownRateMbps,
		UpQueueDepth:   qDepth,
		DownQueueDepth: qDepth,
		UpRateMode:     rm,
		DownRateMode:   rm,
		UpBurstBytes:   cfg.BurstBytes,
		DownBurstBytes: cfg.BurstBytes,
		DropFirst:      cfg.LossOrder == "drop_first",
		Schedule:       slices.Clone(steps),
		IdleTimeout:    -1, // keep PerFlow counters monotonic across workload window
		Seed:           seed,
	}
}

// loopbackCandidateIP returns a distinct loopback IPv4 address for path index
// idx (0 -> 127.0.0.2, 1 -> 127.0.0.3, ...), keeping 127.0.0.1 reserved for
// the relay server socket so relay's explorer cannot map server port replies
// onto the server's raw address and bypass netem.
func loopbackCandidateIP(pathIdx int) (string, error) {
	octet := 2 + pathIdx
	if pathIdx < 0 || octet > 250 {
		return "", fmt.Errorf("loopback path index %d out of range", pathIdx)
	}
	return fmt.Sprintf("127.0.0.%d", octet), nil
}

func startEmulators(cfg Config, skew []time.Duration, steps []netem.PathStep, serverAddr *net.UDPAddr) (ems []*netem.Emulator, primary *net.UDPAddr, also []netip.AddrPort, err error) {
	targetStr := serverAddr.String()
	serverPort := serverAddr.Port
	cleanup := func() {
		for _, em := range ems {
			_ = em.Close()
		}
	}

	switch cfg.PathMode {
	case "single":
		ncfg := baseNetemConfig(cfg, deriveEmulatorSeed(cfg.Seed, 0), steps, 0)
		ncfg.PathSkew = slices.Clone(skew)
		ncfg.TargetAddr = targetStr
		if cfg.Paths > 1 {
			// Strict isolation for multi-flow single-route runs: bind 127.0.0.2:<srvPort>
			// with zero fallback so relay explorer probes cannot bypass netem onto 127.0.0.1:<srvPort>.
			ip, ierr := loopbackCandidateIP(0)
			if ierr != nil {
				return nil, nil, nil, ierr
			}
			ncfg.ListenAddr = fmt.Sprintf("%s:%d", ip, serverPort)
		} else {
			ncfg.ListenAddr = "127.0.0.1:0"
		}
		em, err := netem.Start(ncfg)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("single netem (%s): %w", ncfg.ListenAddr, err)
		}
		if cfg.Paths > 1 {
			got := em.Addr()
			if got.Port != serverPort || got.IP.String() != "127.0.0.2" {
				_ = em.Close()
				return nil, nil, nil, fmt.Errorf("single multipath netem bound %s, require 127.0.0.2:%d", got.String(), serverPort)
			}
		}
		return []*netem.Emulator{em}, em.Addr(), nil, nil

	case "shared":
		// One netem.Emulator with N Routes sharing a single uplink/downlink bottleneck.
		// Strictly require route 0 on 127.0.0.2:<serverPort> and routes 1..N-1 on
		// distinct 127.0.0.<3+i>:0 with zero fallback to prevent netem bypass or
		// explorer IP deduplication.
		ncfg := baseNetemConfig(cfg, deriveEmulatorSeed(cfg.Seed, 0), steps, 0)
		ncfg.PathSkew = slices.Clone(skew)
		routes := make([]netem.Route, cfg.Paths)
		for i := range cfg.Paths {
			ip, ierr := loopbackCandidateIP(i)
			if ierr != nil {
				return nil, nil, nil, ierr
			}
			port := 0
			if i == 0 {
				port = serverPort
			}
			routes[i] = netem.Route{
				ListenAddr: fmt.Sprintf("%s:%d", ip, port),
				TargetAddr: targetStr,
			}
		}
		ncfg.Routes = routes
		em, err := netem.Start(ncfg)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("shared netem strict bind failed (no fallback): %w", err)
		}
		addrs := em.Addrs()
		if len(addrs) != cfg.Paths {
			_ = em.Close()
			return nil, nil, nil, fmt.Errorf("shared netem returned %d routes, want %d", len(addrs), cfg.Paths)
		}
		if addrs[0].Port != serverPort || addrs[0].IP.String() != "127.0.0.2" {
			_ = em.Close()
			return nil, nil, nil, fmt.Errorf("shared netem route[0] bound %s, require 127.0.0.2:%d", addrs[0].String(), serverPort)
		}
		seenIPs := map[string]bool{"127.0.0.1": true}
		for i, a := range addrs {
			ipStr := a.IP.String()
			if seenIPs[ipStr] {
				_ = em.Close()
				return nil, nil, nil, fmt.Errorf("shared netem route[%d] IP %s is not isolated", i, ipStr)
			}
			seenIPs[ipStr] = true
		}
		primary = addrs[0]
		also = make([]netip.AddrPort, 0, len(addrs)-1)
		for _, a := range addrs[1:] {
			ap := a.AddrPort()
			also = append(also, netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()))
		}
		return []*netem.Emulator{em}, primary, also, nil

	case "disjoint":
		// N independent netem.Emulator instances with derived seeds, each forwarding
		// to the same relay server socket; instance 0 MUST bind 127.0.0.2:<serverPort>
		// and instances 1..N-1 MUST bind distinct 127.0.0.<3+i>:0 with zero fallback.
		ems = make([]*netem.Emulator, 0, cfg.Paths)
		also = make([]netip.AddrPort, 0, cfg.Paths-1)
		for i := range cfg.Paths {
			var extraDelay time.Duration
			if len(skew) > 0 {
				extraDelay = skew[i%len(skew)]
			}
			ip, ierr := loopbackCandidateIP(i)
			if ierr != nil {
				cleanup()
				return nil, nil, nil, ierr
			}
			listenAddr := fmt.Sprintf("%s:0", ip)
			if i == 0 {
				listenAddr = fmt.Sprintf("%s:%d", ip, serverPort)
			}
			ncfg := baseNetemConfig(cfg, deriveEmulatorSeed(cfg.Seed, i), steps, extraDelay)
			ncfg.ListenAddr = listenAddr
			ncfg.TargetAddr = targetStr
			em, err := netem.Start(ncfg)
			if err != nil {
				cleanup()
				return nil, nil, nil, fmt.Errorf("disjoint netem[%d] strict bind %s failed (no fallback): %w", i, listenAddr, err)
			}
			ems = append(ems, em)
			got := em.Addr()
			if i == 0 {
				if got.Port != serverPort || got.IP.String() != "127.0.0.2" {
					cleanup()
					return nil, nil, nil, fmt.Errorf("disjoint netem[0] bound %s, require 127.0.0.2:%d", got.String(), serverPort)
				}
				primary = got
			} else {
				if got.IP.String() != ip {
					cleanup()
					return nil, nil, nil, fmt.Errorf("disjoint netem[%d] bound %s, require IP %s", i, got.String(), ip)
				}
				ap := got.AddrPort()
				also = append(also, netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()))
			}
		}
		return ems, primary, also, nil

	default:
		return nil, nil, nil, fmt.Errorf("unsupported path-mode %q", cfg.PathMode)
	}
}

type stageError struct {
	stage string
	err   error
}

func (e *stageError) Error() string { return e.err.Error() }
func (e *stageError) Unwrap() error { return e.err }

func failAt(stage string, err error) error {
	if err == nil {
		return nil
	}
	return &stageError{stage: stage, err: err}
}

func isNetTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

type closeWriter interface {
	CloseWrite() error
}

type streamExecFunc func(
	ctx context.Context,
	cli *relay.Client,
	targetAddr string,
	seed, streamID uint64,
	targetBytes int64,
	targetDur time.Duration,
) (downloadOutcome, error)

// runOptions holds internal test-only hooks for deterministic counterexample
// verification (never exposed via CLI flags).
type runOptions struct {
	afterServerListen func(serverAddr *net.UDPAddr) func()
	shortExecOverride func(next streamExecFunc) streamExecFunc
}

// Run executes one isolated relaybench case and always returns a complete
// Result struct (with status "ok" or "error") suitable for single-line JSONL v2.
func Run(ctx context.Context, cfg Config) Result {
	res, _ := runWithOptions(ctx, cfg, runOptions{})
	return res
}

func runWithNetemStats(ctx context.Context, cfg Config) (Result, []netem.Stats) {
	return runWithOptions(ctx, cfg, runOptions{})
}

func runWithOptions(ctx context.Context, cfg Config, opts runOptions) (Result, []netem.Stats) {
	res := newBaseResult(cfg)

	skew, steps, err := cfg.normalizeAndValidate()
	if err != nil {
		res.FailStage = "config"
		res.Error = err.Error()
		return res, nil
	}
	// Re-initialize comparison conditions with normalized effective values.
	res = newBaseResult(cfg)

	// Reject multi-path Also topologies upfront on builds without relay.Config.Also
	// so capability refusal does not depend on host loopback-alias availability.
	if (cfg.PathMode == "shared" || cfg.PathMode == "disjoint") && !supportsAlso() {
		res.FailStage = "capability"
		res.Error = "relay.Config.Also is not supported by this upstream version (requires v312+)"
		return res, nil
	}

	timeout := cfg.effectiveTimeout()
	runCtx, runCancel := context.WithTimeout(ctx, timeout)
	defer runCancel()

	// 1. Start local whitelisted application targets (TCP generator/verifier + UDP echo).
	tcpSrv, err := startLocalTCPServer()
	if err != nil {
		res.FailStage = "setup"
		res.Error = fmt.Sprintf("start local tcp server: %v", err)
		return res, nil
	}
	defer tcpSrv.Close()
	tcpTargetAddr := tcpSrv.Addr()

	udpSrv, err := startLocalUDPEchoServer()
	if err != nil {
		res.FailStage = "setup"
		res.Error = fmt.Sprintf("start local udp echo server: %v", err)
		return res, nil
	}
	defer udpSrv.Close()
	udpTargetAddr := udpSrv.Addr()

	// 2. Bind real loopback UDP sockets for relay.Server, placeholder upstream, and relay.Client.
	srvConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		res.FailStage = "setup"
		res.Error = fmt.Sprintf("listen server udp: %v", err)
		return res, nil
	}
	defer srvConn.Close()
	srvUDPAddr := srvConn.LocalAddr().(*net.UDPAddr)
	if opts.afterServerListen != nil {
		if undo := opts.afterServerListen(srvUDPAddr); undo != nil {
			defer undo()
		}
	}

	placeholderUpstream, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		res.FailStage = "setup"
		res.Error = fmt.Sprintf("listen placeholder upstream udp: %v", err)
		return res, nil
	}
	defer placeholderUpstream.Close()

	localAppConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		res.FailStage = "setup"
		res.Error = fmt.Sprintf("listen client local udp: %v", err)
		return res, nil
	}
	defer localAppConn.Close()

	// 3. Start netem-udp emulator(s) targeting srvConn.
	ems, primaryAddr, alsoAddrs, err := startEmulators(cfg, skew, steps, srvUDPAddr)
	if err != nil {
		res.FailStage = "setup"
		res.Error = fmt.Sprintf("start netem-udp: %v", err)
		return res, nil
	}
	defer func() {
		for _, em := range ems {
			_ = em.Close()
		}
	}()

	// 4. Configure and launch relay.Server (strictly whitelisted Dial).
	// Use a deterministic raw 32-byte key directly instead of Argon2id DerivePSK
	// so startup KDF cost (~1.6s on weak ARM64 CPUs) never pollutes CPU profiles.
	pskSum := sha256.Sum256([]byte(fmt.Sprintf("relaybench-v2-psk-seed-%d", cfg.Seed)))
	psk := pskSum[:crypto.PSKSize]
	var logger *log.Logger
	if cfg.Verbose {
		logger = log.New(os.Stderr, "[relay] ", log.Lmicroseconds)
	} else {
		logger = log.New(io.Discard, "", 0)
	}

	whitelistedDial := func(dctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		switch network {
		case "tcp":
			if addr != tcpTargetAddr {
				return nil, fmt.Errorf("relaybench: dial %s/%s denied (not whitelisted)", network, addr)
			}
			return d.DialContext(dctx, "tcp", tcpTargetAddr)
		case "udp":
			if addr != udpTargetAddr {
				return nil, fmt.Errorf("relaybench: dial %s/%s denied (not whitelisted)", network, addr)
			}
			return d.DialContext(dctx, "udp", udpTargetAddr)
		default:
			return nil, fmt.Errorf("relaybench: dial network %q denied", network)
		}
	}

	srvCfg := relay.Config{
		PSK:          psk,
		MaxWire:      cfg.MaxWire,
		Policy:       sizing.Auto,
		Transport:    "udp",
		Idle:         120 * time.Second,
		Streams:      cfg.Streams,
		NoTailRepair: cfg.NoTailRepair,
		Dial:         whitelistedDial,
		Logger:       logger,
	}
	srv := relay.NewServer(srvConn, placeholderUpstream.LocalAddr().(*net.UDPAddr), srvCfg)
	srvCtx, srvCancel := context.WithCancel(runCtx)
	srvDone := make(chan error, 1)
	go func() {
		srvDone <- srv.Run(srvCtx)
	}()

	var stopSrvOnce sync.Once
	var srvRunErr error
	stopServer := func() error {
		stopSrvOnce.Do(func() {
			srvCancel()
			select {
			case srvRunErr = <-srvDone:
			case <-time.After(5 * time.Second):
				_ = srvConn.Close()
				select {
				case srvRunErr = <-srvDone:
				case <-time.After(2 * time.Second):
					srvRunErr = errors.New("relay server shutdown timed out")
				}
			}
		})
		return srvRunErr
	}
	defer func() { _ = stopServer() }()

	// 5. Configure and start relay.Client (handshake + retries under runCtx).
	cliCfg := relay.Config{
		PSK:          psk,
		MaxWire:      cfg.MaxWire,
		Policy:       sizing.Auto,
		Transport:    "udp",
		Idle:         120 * time.Second,
		Paths:        cfg.Paths,
		NoTailRepair: cfg.NoTailRepair,
		Logger:       logger,
	}
	if err := setClientAlso(&cliCfg, alsoAddrs); err != nil {
		res.FailStage = "capability"
		res.Error = err.Error()
		return res, nil
	}
	cli := relay.NewClient(localAppConn, primaryAddr, cliCfg, 0)
	cliCtx, cliCancel := context.WithCancel(runCtx)
	cliStarted := false

	var stopCliOnce sync.Once
	stopClient := func() {
		stopCliOnce.Do(func() {
			cliCancel()
			if !cliStarted {
				return
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				cli.Wait()
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
			}
		})
	}
	defer stopClient()

	var (
		preEmSnaps           []emulatorSnapshot
		preNetem             netemTotals
		prePaths             map[uint8]pathCounters
		u0, s0               time.Duration
		cpuOK0               bool
		cpuErr0              error
		haveWorkloadBaseline bool

		haveWindowEnd bool
		postEmSnaps   []emulatorSnapshot
		postNetem     netemTotals
		postPaths     map[uint8]pathCounters
		u1, s1        time.Duration
		cpuOK1        bool
		cpuErr1       error
		endClientStat relay.Stats
		perEmStats    []netem.Stats
	)

	snapshotStart := func() {
		preEmSnaps, preNetem = snapshotEmulators(ems)
		prePaths = snapshotPaths(cli)
		u0, s0, cpuOK0, cpuErr0 = processCPUTimeSplit()
		haveWorkloadBaseline = true
	}

	snapshotEnd := func() {
		postEmSnaps, postNetem = snapshotEmulators(ems)
		if cliStarted {
			postPaths = snapshotPaths(cli)
			endClientStat = cli.Stats()
		}
		u1, s1, cpuOK1, cpuErr1 = processCPUTimeSplit()
		haveWindowEnd = true
	}

	finalizeMetrics := func() {
		perEmStats = make([]netem.Stats, len(ems))
		for i, em := range ems {
			perEmStats[i] = em.Stats()
		}
		if !haveWindowEnd {
			snapshotEnd()
		}

		var deltaNetem netemTotals
		if haveWorkloadBaseline {
			deltaNetem = diffNetem(postNetem, preNetem)
			res.EmulatorStats, res.RouteStats = diffEmulators(postEmSnaps, preEmSnaps)
		} else {
			deltaNetem = postNetem
			res.EmulatorStats, res.RouteStats = diffEmulators(postEmSnaps, nil)
		}
		res.LinkUpPkts = deltaNetem.upPkts
		res.LinkUpBytes = deltaNetem.upBytes
		res.LinkDownPkts = deltaNetem.downPkts
		res.LinkDownBytes = deltaNetem.downBytes
		res.LossDropUp = deltaNetem.lossDropUp
		res.LossDropDown = deltaNetem.lossDropDown
		res.QueueDropUp = deltaNetem.queueDropUp
		res.QueueDropDown = deltaNetem.queueDropDown
		res.SockDropUp = deltaNetem.sockDropUp
		res.SockDropDown = deltaNetem.sockDropDown
		res.WireOverheadIPv4 = roundFloat(
			computeWireOverheadIPv4(res.LinkUpPkts, res.LinkUpBytes, res.LinkDownPkts, res.LinkDownBytes, res.AppBytes),
			6,
		)

		if cliStarted {
			res.PathStats, res.PathsActive = diffPaths(postPaths, prePaths)
			if endClientStat.MaxWire > 0 {
				res.EffectiveMaxWire = endClientStat.MaxWire
			} else {
				res.EffectiveMaxWire = cfg.MaxWire
			}
			if endClientStat.MinRTT > 0 {
				res.ClientMinRTTMs = float64Ptr(roundFloat(durationMs(endClientStat.MinRTT), 3))
			}
		} else {
			res.EffectiveMaxWire = cfg.MaxWire
		}

		if haveWorkloadBaseline && res.AppBytes > 0 && cpuOK0 && cpuErr0 == nil && cpuOK1 && cpuErr1 == nil {
			mib := float64(res.AppBytes) / (1024.0 * 1024.0)
			du := max(u1-u0, 0)
			ds := max(s1-s0, 0)
			res.UserCPUMsPerMiB = float64Ptr(roundFloat(durationMs(du)/mib, 4))
			res.SysCPUMsPerMiB = float64Ptr(roundFloat(durationMs(ds)/mib, 4))
		}
		if res.DurationS > 0 && res.AppBytes > 0 {
			res.GoodputMbps = roundFloat(float64(res.AppBytes)*8.0/(res.DurationS*1e6), 4)
		}
	}

	tHS := time.Now()
	if err := cli.Start(cliCtx); err != nil {
		res.HandshakeMs = roundFloat(durationMs(time.Since(tHS)), 3)
		if runCtx.Err() != nil {
			res.FailStage = "timeout"
		} else {
			res.FailStage = "handshake"
		}
		res.Error = fmt.Sprintf("client start: %v", err)
		finalizeMetrics()
		return res, perEmStats
	}
	cliStarted = true
	res.HandshakeMs = roundFloat(durationMs(time.Since(tHS)), 3)

	// 6. Inspect negotiated session capabilities and enforce strict no-downgrade contract.
	res.StreamsAvailable = cli.StreamsAvailable()
	res.DatagramsAvailable = cli.DatagramsAvailable()

	if !cfg.Streams && res.StreamsAvailable {
		res.FailStage = "capability"
		res.Error = "server disabled Streams (-streams=false) but client reports StreamsAvailable() == true"
		finalizeMetrics()
		return res, perEmStats
	}

	if cfg.Workload == "datagram" {
		if !res.DatagramsAvailable {
			flow, oerr := cli.OpenUDP(udpTargetAddr)
			if flow != nil {
				_ = flow.Close()
			}
			if oerr == nil {
				res.FailStage = "capability"
				res.Error = "protocol violation: OpenUDP succeeded while DatagramsAvailable() == false"
			} else {
				res.FailStage = "capability"
				res.Error = fmt.Sprintf("datagrams unavailable (StreamsAvailable=%v DatagramsAvailable=%v): OpenUDP: %v",
					res.StreamsAvailable, res.DatagramsAvailable, oerr)
			}
			finalizeMetrics()
			return res, perEmStats
		}
	} else {
		if !res.StreamsAvailable {
			conn, oerr := cli.OpenStream(tcpTargetAddr)
			if oerr == nil && conn != nil {
				// Negative control must still catch a broken OpenStream that returned
				// a connection despite StreamsAvailable() == false: verify first read fails.
				hdr := encodeTCPRequest(tcpOpDownload, uint64(cfg.Seed), 1, 64)
				_, _ = conn.Write(hdr[:])
				_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
				var probe [1]byte
				_, rerr := conn.Read(probe[:])
				_ = conn.Close()
				if rerr == nil {
					res.FailStage = "capability"
					res.Error = "protocol violation: OpenStream and Read succeeded while StreamsAvailable() == false"
				} else {
					res.FailStage = "capability"
					res.Error = fmt.Sprintf("streams unavailable (StreamsAvailable=false): first read failed: %v", rerr)
				}
			} else {
				res.FailStage = "capability"
				res.Error = fmt.Sprintf("streams unavailable (StreamsAvailable=false): OpenStream: %v", oerr)
			}
			finalizeMetrics()
			return res, perEmStats
		}
	}

	// 7. Snapshot baseline counters right before the workload phase.
	snapshotStart()

	// 8. Execute requested workload.
	var werr error
	switch cfg.Workload {
	case "small_dl":
		targetBytes, _ := cfg.resolvedTargets()
		werr = runDownloadWorkload(runCtx, cli, tcpTargetAddr, uint64(cfg.Seed), 1, targetBytes, 0, &res)
	case "bulk_dl":
		targetBytes, targetDur := cfg.resolvedTargets()
		werr = runDownloadWorkload(runCtx, cli, tcpTargetAddr, uint64(cfg.Seed), 1, targetBytes, targetDur, &res)
	case "bulk_ul":
		targetBytes, targetDur := cfg.resolvedTargets()
		werr = runUploadWorkload(runCtx, cli, tcpTargetAddr, uint64(cfg.Seed), 1, targetBytes, targetDur, &res)
	case "bulk_plus_short":
		shortExec := execDownloadStream
		if opts.shortExecOverride != nil {
			shortExec = opts.shortExecOverride(shortExec)
		}
		werr = runBulkPlusShortWorkload(runCtx, cli, tcpTargetAddr, cfg, &res, shortExec)
	case "repeat_burst":
		werr = runRepeatBurstWorkload(runCtx, cli, tcpTargetAddr, cfg, &res)
	case "datagram":
		werr = runDatagramWorkload(runCtx, cli, tcpTargetAddr, udpTargetAddr, cfg, &res, snapshotStart, snapshotEnd)
	}

	finalizeMetrics()

	// Tear down client and server before finalizing status so unexpected server
	// errors (excluding expected cancellation) are surfaced faithfully.
	stopClient()
	srvErr := stopServer()
	if werr == nil && srvErr != nil && !errors.Is(srvErr, context.Canceled) && !errors.Is(srvErr, context.DeadlineExceeded) {
		werr = failAt("transfer", fmt.Errorf("relay server error: %w", srvErr))
	}
	if werr == nil && runCtx.Err() != nil {
		werr = failAt("timeout", runCtx.Err())
	}

	if werr != nil {
		var se *stageError
		if errors.As(werr, &se) {
			if runCtx.Err() != nil && se.stage != "verify" && se.stage != "capability" {
				res.FailStage = "timeout"
			} else {
				res.FailStage = se.stage
			}
		} else if runCtx.Err() != nil {
			res.FailStage = "timeout"
		} else {
			res.FailStage = "transfer"
		}
		res.Error = werr.Error()
		res.Status = "error"
		res.BytesVerified = false
		return res, perEmStats
	}

	res.Status = "ok"
	res.FailStage = ""
	res.Error = ""
	return res, perEmStats
}

type downloadOutcome struct {
	bytes    int64
	verified bool
	ttfb     time.Duration
	dur      time.Duration
}

func execDownloadStream(
	ctx context.Context,
	cli *relay.Client,
	targetAddr string,
	seed, streamID uint64,
	targetBytes int64,
	targetDur time.Duration,
) (downloadOutcome, error) {
	var out downloadOutcome
	conn, err := cli.OpenStream(targetAddr)
	if err != nil {
		return out, failAt("open", fmt.Errorf("OpenStream: %w", err))
	}
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer func() {
		stopClose()
		_ = conn.Close()
	}()

	var reqBytes uint64
	if targetDur == 0 {
		reqBytes = uint64(targetBytes)
	}
	hdr := encodeTCPRequest(tcpOpDownload, seed, streamID, reqBytes)
	tOpen := time.Now()
	if _, err := conn.Write(hdr[:]); err != nil {
		if ctx.Err() != nil {
			return out, failAt("timeout", ctx.Err())
		}
		return out, failAt("transfer", fmt.Errorf("write request: %w", err))
	}

	var durDeadline time.Time
	earlyCtxDeadline := false
	if targetDur > 0 {
		durDeadline = tOpen.Add(targetDur)
		if ctxDL, ok := ctx.Deadline(); ok && ctxDL.Before(durDeadline) {
			earlyCtxDeadline = true
			_ = conn.SetReadDeadline(ctxDL)
		} else {
			_ = conn.SetReadDeadline(durDeadline)
		}
	} else if ctxDL, ok := ctx.Deadline(); ok {
		_ = conn.SetReadDeadline(ctxDL)
	}

	v := newPatternVerifier(seed, streamID)
	buf := make([]byte, 32<<10)
	gotFirst := false
	for {
		n, rerr := conn.Read(buf)
		if n > 0 {
			if !gotFirst {
				gotFirst = true
				out.ttfb = time.Since(tOpen)
			}
			v.Verify(buf[:n])
			out.bytes += int64(n)
		}
		if rerr != nil {
			if ctx.Err() != nil {
				out.dur = time.Since(tOpen)
				return out, failAt("timeout", ctx.Err())
			}
			if targetDur > 0 && isNetTimeout(rerr) {
				if !earlyCtxDeadline && !time.Now().Before(durDeadline) {
					break
				}
				out.dur = time.Since(tOpen)
				return out, failAt("timeout", fmt.Errorf("stream %d hit early deadline before target duration %v (elapsed %v)",
					streamID, targetDur, out.dur))
			}
			if targetDur == 0 && errors.Is(rerr, io.EOF) {
				break
			}
			out.dur = time.Since(tOpen)
			return out, failAt("transfer", fmt.Errorf("read stream %d after %d bytes: %w", streamID, out.bytes, rerr))
		}
		if ctx.Err() != nil {
			out.dur = time.Since(tOpen)
			return out, failAt("timeout", ctx.Err())
		}
		if targetDur > 0 && !time.Now().Before(durDeadline) {
			break
		}
	}
	out.dur = time.Since(tOpen)

	if ctx.Err() != nil {
		return out, failAt("timeout", ctx.Err())
	}
	if !v.OK() {
		return out, failAt("verify", fmt.Errorf("byte corruption on stream %d at offset %d", streamID, v.BadOffset()))
	}
	if targetDur > 0 {
		if time.Now().Before(durDeadline) {
			return out, failAt("timeout", fmt.Errorf("duration download stream %d ended early: elapsed %v < target %v",
				streamID, out.dur, targetDur))
		}
		if out.bytes == 0 {
			return out, failAt("transfer", fmt.Errorf("zero bytes received on duration download stream %d", streamID))
		}
	} else if out.bytes != targetBytes {
		return out, failAt("verify", fmt.Errorf("short download on stream %d: got %d bytes, want %d", streamID, out.bytes, targetBytes))
	}
	out.verified = true
	return out, nil
}

func runDownloadWorkload(
	ctx context.Context,
	cli *relay.Client,
	targetAddr string,
	seed, streamID uint64,
	targetBytes int64,
	targetDur time.Duration,
	res *Result,
) error {
	out, err := execDownloadStream(ctx, cli, targetAddr, seed, streamID, targetBytes, targetDur)
	res.AppBytes = out.bytes
	res.BytesVerified = out.verified
	res.TTFBMs = roundFloat(durationMs(out.ttfb), 3)
	res.TransferMs = roundFloat(durationMs(out.dur), 3)
	res.DurationS = roundFloat(out.dur.Seconds(), 6)
	return err
}

func runUploadWorkload(
	ctx context.Context,
	cli *relay.Client,
	targetAddr string,
	seed, streamID uint64,
	targetBytes int64,
	targetDur time.Duration,
	res *Result,
) error {
	conn, err := cli.OpenStream(targetAddr)
	if err != nil {
		return failAt("open", fmt.Errorf("OpenStream: %w", err))
	}
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	readerStarted := false
	readerDone := make(chan struct{})
	defer func() {
		stopClose()
		_ = conn.Close()
		if readerStarted {
			select {
			case <-readerDone:
			case <-time.After(2 * time.Second):
			}
		}
	}()
	if ctxDL, ok := ctx.Deadline(); ok {
		_ = conn.SetReadDeadline(ctxDL)
	}

	var reqBytes uint64
	if targetDur == 0 {
		reqBytes = uint64(targetBytes)
	}
	hdr := encodeTCPRequest(tcpOpUpload, seed, streamID, reqBytes)
	tOpen := time.Now()
	if _, err := conn.Write(hdr[:]); err != nil {
		if ctx.Err() != nil {
			return failAt("timeout", ctx.Err())
		}
		return failAt("transfer", fmt.Errorf("write upload header: %w", err))
	}

	type receiptRes struct {
		ttfb    time.Duration
		receipt uploadReceipt
		err     error
	}
	receiptCh := make(chan receiptRes, 1)
	readerStarted = true
	go func() {
		defer close(readerDone)
		var r receiptRes
		var ready [1]byte
		if _, err := io.ReadFull(conn, ready[:]); err != nil {
			r.err = fmt.Errorf("read upload ready ack: %w", err)
			receiptCh <- r
			return
		}
		r.ttfb = time.Since(tOpen)
		if ready[0] != tcpUploadReadyByte {
			r.err = fmt.Errorf("unexpected upload ready byte 0x%02x", ready[0])
			receiptCh <- r
			return
		}
		var raw [tcpUploadReceiptLen]byte
		if _, err := io.ReadFull(conn, raw[:]); err != nil {
			r.err = fmt.Errorf("read upload receipt: %w", err)
			receiptCh <- r
			return
		}
		r.receipt = decodeUploadReceipt(raw)
		receiptCh <- r
	}()

	buf := make([]byte, 32<<10)
	var written uint64
	var durDeadline time.Time
	if targetDur > 0 {
		durDeadline = tOpen.Add(targetDur)
	}
	for {
		if ctx.Err() != nil {
			return failAt("timeout", ctx.Err())
		}
		n := len(buf)
		if targetDur == 0 {
			rem := uint64(targetBytes) - written
			if rem == 0 {
				break
			}
			if rem < uint64(n) {
				n = int(rem)
			}
		} else if !time.Now().Before(durDeadline) && written > 0 {
			break
		}
		fillPattern(buf[:n], seed, streamID, written)
		wn, werr := conn.Write(buf[:n])
		written += uint64(wn)
		if werr != nil {
			if ctx.Err() != nil {
				return failAt("timeout", ctx.Err())
			}
			return failAt("transfer", fmt.Errorf("write upload payload after %d bytes: %w", written, werr))
		}
		if targetDur > 0 && !time.Now().Before(durDeadline) {
			break
		}
	}

	if ctx.Err() != nil {
		return failAt("timeout", ctx.Err())
	}
	if targetDur > 0 && time.Now().Before(durDeadline) {
		return failAt("timeout", fmt.Errorf("duration upload ended early: elapsed %v < target %v",
			time.Since(tOpen), targetDur))
	}

	if cw, ok := conn.(closeWriter); ok {
		if err := cw.CloseWrite(); err != nil {
			if ctx.Err() != nil {
				return failAt("timeout", ctx.Err())
			}
			return failAt("transfer", fmt.Errorf("CloseWrite: %w", err))
		}
	} else {
		return failAt("transfer", errors.New("stream does not support CloseWrite for upload verification"))
	}

	var rr receiptRes
	select {
	case rr = <-receiptCh:
	case <-ctx.Done():
		return failAt("timeout", ctx.Err())
	}
	dur := time.Since(tOpen)
	res.TTFBMs = roundFloat(durationMs(rr.ttfb), 3)
	res.TransferMs = roundFloat(durationMs(dur), 3)
	res.DurationS = roundFloat(dur.Seconds(), 6)

	if ctx.Err() != nil {
		return failAt("timeout", ctx.Err())
	}
	if rr.err != nil {
		return failAt("transfer", rr.err)
	}
	res.AppBytes = int64(rr.receipt.Received)
	if !rr.receipt.OK {
		return failAt("verify", fmt.Errorf("server reported upload corruption at offset %d (received %d)",
			rr.receipt.FirstBadOff, rr.receipt.Received))
	}
	if rr.receipt.Received != written {
		return failAt("verify", fmt.Errorf("upload byte mismatch: client wrote %d, server verified %d",
			written, rr.receipt.Received))
	}
	if targetDur == 0 && int64(rr.receipt.Received) != targetBytes {
		return failAt("verify", fmt.Errorf("upload byte count %d != target %d", rr.receipt.Received, targetBytes))
	}
	if rr.receipt.Received == 0 {
		return failAt("transfer", errors.New("zero bytes uploaded"))
	}
	res.BytesVerified = true
	return nil
}

func runBulkPlusShortWorkload(
	ctx context.Context,
	cli *relay.Client,
	targetAddr string,
	cfg Config,
	res *Result,
	shortExec streamExecFunc,
) error {
	targetBytes, targetDur := cfg.resolvedTargets()
	seed := uint64(cfg.Seed)

	tStart := time.Now()
	bulkDone := make(chan struct{})
	var bulkOut downloadOutcome
	var bulkErr error
	go func() {
		defer close(bulkDone)
		bulkOut, bulkErr = execDownloadStream(ctx, cli, targetAddr, seed, 1, targetBytes, targetDur)
	}()

	var (
		mu             sync.Mutex
		shortScheduled int
		shortStarted   int
		shortOK        int
		shortSkipped   int
		shortFailed    int
		shortBytes     int64
		shortLats      []float64
		firstShortErr  error
		sem            = make(chan struct{}, 4)
		shortWG        sync.WaitGroup
		shortStream    atomic.Uint64
	)
	shortStream.Store(100)

	scheduleOneShort := func() {
		mu.Lock()
		shortScheduled++
		mu.Unlock()

		select {
		case sem <- struct{}{}:
		default:
			mu.Lock()
			shortSkipped++
			mu.Unlock()
			return
		}

		sid := shortStream.Add(1)
		mu.Lock()
		shortStarted++
		mu.Unlock()

		shortWG.Add(1)
		go func(id uint64) {
			defer shortWG.Done()
			defer func() { <-sem }()
			so, serr := shortExec(ctx, cli, targetAddr, seed, id, cfg.ShortBytes, 0)
			mu.Lock()
			defer mu.Unlock()
			if serr == nil && so.verified {
				shortOK++
				shortBytes += so.bytes
				shortLats = append(shortLats, durationMs(so.dur))
			} else {
				shortFailed++
				if serr == nil {
					serr = failAt("verify", fmt.Errorf("short stream %d completed without byte verification", id))
				}
				if firstShortErr == nil {
					firstShortErr = serr
				}
			}
		}(sid)
	}

	if targetDur > 0 {
		// Schedule short requests on a fixed half-open window [tStart, tEnd - margin)
		// so requests never launch right on the bulk transfer end boundary.
		margin := min(cfg.ShortInterval/2, targetDur/2)
		if margin <= 0 {
			margin = 1
		}
		schedEnd := tStart.Add(targetDur - margin)
		for k := 0; ; k++ {
			schedAt := tStart.Add(time.Duration(k) * cfg.ShortInterval)
			if !schedAt.Before(schedEnd) {
				break
			}
			if wait := time.Until(schedAt); wait > 0 {
				timer := time.NewTimer(wait)
				stopped := false
				select {
				case <-bulkDone:
					stopped = true
				case <-ctx.Done():
					stopped = true
				case <-timer.C:
				}
				timer.Stop()
				if stopped {
					break
				}
			}
			if ctx.Err() != nil || !time.Now().Before(schedEnd) {
				break
			}
			select {
			case <-bulkDone:
				goto doneScheduling
			default:
			}
			scheduleOneShort()
		}
	} else {
		// Byte-driven bulk_plus_short: launch promptly at tStart, then every ShortInterval
		// until the bulk transfer finishes.
		for k := 0; ; k++ {
			if k > 0 {
				schedAt := tStart.Add(time.Duration(k) * cfg.ShortInterval)
				if wait := time.Until(schedAt); wait > 0 {
					timer := time.NewTimer(wait)
					stopped := false
					select {
					case <-bulkDone:
						stopped = true
					case <-ctx.Done():
						stopped = true
					case <-timer.C:
					}
					timer.Stop()
					if stopped {
						break
					}
				}
			}
			if ctx.Err() != nil {
				break
			}
			select {
			case <-bulkDone:
				goto doneScheduling
			default:
			}
			scheduleOneShort()
		}
	}

doneScheduling:
	<-bulkDone
	shortWG.Wait()
	dur := time.Since(tStart)

	res.AppBytes = bulkOut.bytes + shortBytes
	res.TTFBMs = roundFloat(durationMs(bulkOut.ttfb), 3)
	res.TransferMs = roundFloat(durationMs(dur), 3)
	res.DurationS = roundFloat(dur.Seconds(), 6)
	res.ShortScheduled = intPtr(shortScheduled)
	res.ShortStarted = intPtr(shortStarted)
	res.ShortTotal = intPtr(shortStarted)
	res.ShortOK = intPtr(shortOK)
	res.ShortSkipped = intPtr(shortSkipped)
	res.ShortFailed = intPtr(shortFailed)
	res.ShortP50Ms = percentileMs(shortLats, 0.50)
	res.ShortP99Ms = percentileMs(shortLats, 0.99)

	if bulkErr != nil {
		return bulkErr
	}
	if firstShortErr != nil {
		return firstShortErr
	}
	if shortFailed > 0 {
		return failAt("transfer", fmt.Errorf("%d/%d concurrent short requests failed", shortFailed, shortStarted))
	}
	if shortStarted > 0 && shortOK != shortStarted {
		return failAt("transfer", fmt.Errorf("only %d/%d concurrent short requests succeeded", shortOK, shortStarted))
	}
	if shortScheduled > 0 && shortStarted == 0 {
		return failAt("transfer", fmt.Errorf("0/%d scheduled short requests started", shortScheduled))
	}
	if ctx.Err() != nil {
		return failAt("timeout", ctx.Err())
	}
	res.BytesVerified = bulkOut.verified
	return nil
}

func runRepeatBurstWorkload(
	ctx context.Context,
	cli *relay.Client,
	targetAddr string,
	cfg Config,
	res *Result,
) error {
	perBurst := cfg.Bytes
	if perBurst <= 0 {
		perBurst = defaultBurstBytes
	}
	seed := uint64(cfg.Seed)

	var (
		totalBytes int64
		activeDur  time.Duration
		firstTTFB  time.Duration
	)
	for i := range cfg.Bursts {
		if i > 0 && cfg.BurstPause > 0 {
			timer := time.NewTimer(cfg.BurstPause)
			select {
			case <-ctx.Done():
				timer.Stop()
				res.AppBytes = totalBytes
				res.TransferMs = roundFloat(durationMs(activeDur), 3)
				res.DurationS = roundFloat(activeDur.Seconds(), 6)
				return failAt("timeout", ctx.Err())
			case <-timer.C:
			}
		}
		out, err := execDownloadStream(ctx, cli, targetAddr, seed, uint64(i+1), perBurst, 0)
		totalBytes += out.bytes
		activeDur += out.dur
		if i == 0 {
			firstTTFB = out.ttfb
		}
		if err != nil {
			res.AppBytes = totalBytes
			res.TTFBMs = roundFloat(durationMs(firstTTFB), 3)
			res.TransferMs = roundFloat(durationMs(activeDur), 3)
			res.DurationS = roundFloat(activeDur.Seconds(), 6)
			return err
		}
	}

	res.AppBytes = totalBytes
	res.BytesVerified = true
	res.TTFBMs = roundFloat(durationMs(firstTTFB), 3)
	res.TransferMs = roundFloat(durationMs(activeDur), 3)
	res.DurationS = roundFloat(activeDur.Seconds(), 6)
	return nil
}

func runDatagramWorkload(
	ctx context.Context,
	cli *relay.Client,
	tcpTargetAddr string,
	udpTargetAddr string,
	cfg Config,
	res *Result,
	onWindowStart func(),
	onWindowEnd func(),
) error {
	flow, err := cli.OpenUDP(udpTargetAddr)
	if err != nil {
		return failAt("open", fmt.Errorf("OpenUDP: %w", err))
	}
	stopClose := context.AfterFunc(ctx, func() { _ = flow.Close() })
	defer func() {
		stopClose()
		_ = flow.Close()
	}()

	seed := uint64(cfg.Seed)

	// Optional concurrent background bulk download.
	var (
		bgWG      sync.WaitGroup
		bgBytes   atomic.Int64
		bgCancel  context.CancelFunc
		bgConnMu  sync.Mutex
		bgConn    net.Conn
		bgErrMu   sync.Mutex
		bgErr     error
		bgVerify  = true
		bgReadyCh = make(chan struct{})
	)
	stopBg := func() {
		if !cfg.BgDL {
			return
		}
		if bgCancel != nil {
			bgCancel()
		}
		bgConnMu.Lock()
		if bgConn != nil {
			_ = bgConn.Close()
		}
		bgConnMu.Unlock()
		bgWG.Wait()
	}

	if cfg.BgDL {
		var bgCtx context.Context
		bgCtx, bgCancel = context.WithCancel(ctx)
		defer bgCancel()
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			conn, oerr := cli.OpenStream(tcpTargetAddr)
			if oerr != nil {
				if bgCtx.Err() == nil {
					bgErrMu.Lock()
					bgErr = failAt("open", fmt.Errorf("bg OpenStream: %w", oerr))
					bgVerify = false
					bgErrMu.Unlock()
				}
				close(bgReadyCh)
				return
			}
			bgConnMu.Lock()
			bgConn = conn
			bgConnMu.Unlock()
			stopBG := context.AfterFunc(bgCtx, func() { _ = conn.Close() })
			defer func() {
				stopBG()
				_ = conn.Close()
			}()
			hdr := encodeTCPRequest(tcpOpDownload, seed, 2, 0)
			if _, werr := conn.Write(hdr[:]); werr != nil {
				if bgCtx.Err() == nil {
					bgErrMu.Lock()
					bgErr = failAt("transfer", fmt.Errorf("bg write header: %w", werr))
					bgVerify = false
					bgErrMu.Unlock()
				}
				close(bgReadyCh)
				return
			}
			v := newPatternVerifier(seed, 2)
			buf := make([]byte, 32<<10)
			signaled := false
			for {
				n, rerr := conn.Read(buf)
				if n > 0 {
					v.Verify(buf[:n])
					bgBytes.Add(int64(n))
					if !signaled {
						signaled = true
						close(bgReadyCh)
					}
				}
				if rerr != nil {
					if bgCtx.Err() != nil {
						break
					}
					bgErrMu.Lock()
					bgErr = failAt("transfer", fmt.Errorf("bg read: %w", rerr))
					bgVerify = false
					bgErrMu.Unlock()
					break
				}
			}
			if !signaled {
				close(bgReadyCh)
			}
			if !v.OK() {
				bgErrMu.Lock()
				bgErr = failAt("verify", fmt.Errorf("bg download corruption at offset %d", v.BadOffset()))
				bgVerify = false
				bgErrMu.Unlock()
			}
		}()

		readyWait := time.NewTimer(500 * time.Millisecond)
		select {
		case <-bgReadyCh:
		case <-readyWait.C:
		case <-ctx.Done():
			readyWait.Stop()
			stopBg()
			return failAt("timeout", ctx.Err())
		}
		readyWait.Stop()

		bgErrMu.Lock()
		earlyBGErr := bgErr
		bgErrMu.Unlock()
		if earlyBGErr != nil {
			stopBg()
			return earlyBGErr
		}
	}

	var (
		mu          sync.Mutex
		sentAt      = make(map[uint64]time.Time)
		sentAtNS    = make(map[uint64]int64)
		seen        = make(map[uint64]bool)
		rttsMs      []float64
		recvCount   int
		firstTTFB   time.Duration
		gotFirst    bool
		corruptErr  error
		rxErr       error
		frozen      bool
		sentCount   int
		sendDone    atomic.Bool
		closing     atomic.Bool
		targetTotal atomic.Int64
	)

	// Capture a single synchronized start boundary across datagrams, background
	// download, netem counters, client paths, and process CPU time.
	tStart := time.Now()
	var bgBytesStart int64
	if cfg.BgDL {
		bgBytesStart = bgBytes.Load()
	}
	if onWindowStart != nil {
		onWindowStart()
	}

	lookupSendNs := func(seq uint64) (int64, bool) {
		mu.Lock()
		ns, ok := sentAtNS[seq]
		mu.Unlock()
		return ns, ok
	}

	rxDone := make(chan struct{})
	allGot := make(chan struct{}, 1)
	go func() {
		defer close(rxDone)
		for {
			pkt, rerr := flow.ReadDatagram()
			if rerr != nil {
				if !closing.Load() {
					mu.Lock()
					if rxErr == nil {
						if ctx.Err() != nil {
							rxErr = failAt("timeout", ctx.Err())
						} else {
							rxErr = failAt("datagram", fmt.Errorf("unexpected ReadDatagram error before close: %w", rerr))
						}
					}
					mu.Unlock()
				}
				return
			}
			now := time.Now()
			seq, echoNs, ok := verifyDatagram(pkt, cfg.DgramBytes, seed, lookupSendNs)
			mu.Lock()
			if frozen {
				// Ignore queued datagrams drained after the measurement cutoff.
				mu.Unlock()
				continue
			}
			if !ok {
				if corruptErr == nil {
					if wantNs, known := sentAtNS[seq]; !known {
						corruptErr = failAt("verify", fmt.Errorf("unexpected or corrupt datagram (len=%d seq=%d)", len(pkt), seq))
					} else if echoNs != wantNs {
						corruptErr = failAt("verify", fmt.Errorf("datagram timestamp mismatch on seq %d: got %d ns, want %d ns", seq, echoNs, wantNs))
					} else {
						corruptErr = failAt("verify", fmt.Errorf("corrupt datagram payload (len=%d seq=%d)", len(pkt), seq))
					}
				}
				mu.Unlock()
				continue
			}
			st := sentAt[seq]
			if !seen[seq] {
				seen[seq] = true
				recvCount++
				if !gotFirst {
					gotFirst = true
					firstTTFB = now.Sub(tStart)
				}
				rttsMs = append(rttsMs, durationMs(now.Sub(st)))
				if sendDone.Load() && int64(recvCount) >= targetTotal.Load() {
					select {
					case allGot <- struct{}{}:
					default:
					}
				}
			}
			mu.Unlock()
		}
	}()

	_, targetDur := cfg.resolvedTargets()
	sendBuf := make([]byte, cfg.DgramBytes)
	var sendErr error
	if targetDur > 0 {
		sendDeadline := tStart.Add(targetDur)
		for seq := uint64(0); ; seq++ {
			if ctx.Err() != nil {
				sendErr = failAt("timeout", ctx.Err())
				break
			}
			now := time.Now()
			if seq > 0 && !now.Before(sendDeadline) {
				break
			}
			sendNs := now.Sub(tStart).Nanoseconds()
			encodeDatagram(sendBuf, seed, seq, sendNs)
			mu.Lock()
			sentAt[seq] = now
			sentAtNS[seq] = sendNs
			sentCount++
			mu.Unlock()
			if err := flow.SendDatagram(sendBuf); err != nil {
				if ctx.Err() != nil {
					sendErr = failAt("timeout", ctx.Err())
				} else {
					sendErr = failAt("datagram", fmt.Errorf("SendDatagram seq %d: %w", seq, err))
				}
				break
			}
			wait := cfg.DgramInterval
			if rem := time.Until(sendDeadline); rem <= 0 {
				break
			} else if rem < wait {
				wait = rem
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				sendErr = failAt("timeout", ctx.Err())
			case <-rxDone:
				timer.Stop()
			case <-timer.C:
			}
			if sendErr != nil {
				break
			}
			select {
			case <-rxDone:
				goto sendLoopDone
			default:
			}
		}
	} else {
		for seq := uint64(0); seq < uint64(cfg.DgramCount); seq++ {
			if ctx.Err() != nil {
				sendErr = failAt("timeout", ctx.Err())
				break
			}
			now := time.Now()
			sendNs := now.Sub(tStart).Nanoseconds()
			encodeDatagram(sendBuf, seed, seq, sendNs)
			mu.Lock()
			sentAt[seq] = now
			sentAtNS[seq] = sendNs
			sentCount++
			mu.Unlock()
			if err := flow.SendDatagram(sendBuf); err != nil {
				if ctx.Err() != nil {
					sendErr = failAt("timeout", ctx.Err())
				} else {
					sendErr = failAt("datagram", fmt.Errorf("SendDatagram seq %d: %w", seq, err))
				}
				break
			}
			if int(seq+1) < cfg.DgramCount {
				timer := time.NewTimer(cfg.DgramInterval)
				select {
				case <-ctx.Done():
					timer.Stop()
					sendErr = failAt("timeout", ctx.Err())
				case <-rxDone:
					timer.Stop()
				case <-timer.C:
				}
				if sendErr != nil {
					break
				}
				select {
				case <-rxDone:
					goto sendLoopDone
				default:
				}
			}
		}
	}

sendLoopDone:
	targetTotal.Store(int64(sentCount))
	sendDone.Store(true)

	// Drain trailing echoed datagrams up to a bounded grace window.
	estRTT := msToDuration(cfg.UpDelayMs + cfg.DownDelayMs)
	drainWait := max(250*time.Millisecond, 4*estRTT+200*time.Millisecond)
	if drainWait > 2*time.Second {
		drainWait = 2 * time.Second
	}
	mu.Lock()
	alreadyAll := recvCount >= sentCount && sentCount > 0
	mu.Unlock()
	var drainErr error
	if !alreadyAll && sendErr == nil {
		drainTimer := time.NewTimer(drainWait)
		select {
		case <-allGot:
		case <-drainTimer.C:
		case <-rxDone:
		case <-ctx.Done():
			drainErr = failAt("timeout", ctx.Err())
		}
		drainTimer.Stop()
	}

	// Freeze samples and snapshot the exact end boundary BEFORE closing flow/bgConn
	// so late queued datagrams and post-cutoff background bytes are excluded.
	mu.Lock()
	frozen = true
	tEnd := time.Now()
	finalSent := sentCount
	finalRecv := recvCount
	finalRTTs := slices.Clone(rttsMs)
	finalTTFB := firstTTFB
	finalCorrupt := corruptErr
	var bgBytesEnd int64
	if cfg.BgDL {
		bgBytesEnd = bgBytes.Load()
	}
	mu.Unlock()
	if onWindowEnd != nil {
		onWindowEnd()
	}

	closing.Store(true)
	_ = flow.Close()
	<-rxDone
	stopBg()

	mu.Lock()
	finalRxErr := rxErr
	mu.Unlock()

	dur := tEnd.Sub(tStart)
	dgramEchoBytes := int64(finalRecv) * int64(cfg.DgramBytes)

	res.DgramSent = intPtr(finalSent)
	res.DgramRecv = intPtr(finalRecv)
	res.DgramEchoBytes = int64Ptr(dgramEchoBytes)
	if finalSent > 0 {
		lossPct := 100.0 * float64(finalSent-finalRecv) / float64(finalSent)
		res.DgramLossPct = float64Ptr(roundFloat(lossPct, 3))
	}
	res.DgramP95Ms = percentileMs(finalRTTs, 0.95)
	res.TTFBMs = roundFloat(durationMs(finalTTFB), 3)
	res.TransferMs = roundFloat(durationMs(dur), 3)
	res.DurationS = roundFloat(dur.Seconds(), 6)

	if cfg.BgDL {
		bgDelta := max(bgBytesEnd-bgBytesStart, 0)
		res.BgAppBytes = int64Ptr(bgDelta)
		bgMbps := 0.0
		if res.DurationS > 0 && bgDelta > 0 {
			bgMbps = roundFloat(float64(bgDelta)*8.0/(res.DurationS*1e6), 4)
		}
		res.BgGoodputMbps = float64Ptr(bgMbps)
		// With -bg-dl, app_bytes and goodput_mbps strictly reflect the background
		// stream (dgram_echo_bytes is reported separately and never mixed in).
		res.AppBytes = bgDelta
	} else {
		// Pure datagram mode tracks verified echoed bytes.
		res.AppBytes = dgramEchoBytes
	}

	if sendErr != nil {
		return sendErr
	}
	if drainErr != nil {
		return drainErr
	}
	if finalCorrupt != nil {
		return finalCorrupt
	}
	if finalRxErr != nil {
		return finalRxErr
	}
	if ctx.Err() != nil {
		return failAt("timeout", ctx.Err())
	}
	if targetDur > 0 && dur < targetDur {
		return failAt("timeout", fmt.Errorf("duration datagram ended early: elapsed %v < target %v", dur, targetDur))
	}

	bgOK := true
	if cfg.BgDL {
		bgErrMu.Lock()
		berr := bgErr
		bgOK = bgVerify
		bgErrMu.Unlock()
		if berr != nil {
			return berr
		}
		if !bgOK {
			return failAt("verify", errors.New("background bulk download failed verification"))
		}
		if res.BgAppBytes == nil || *res.BgAppBytes <= 0 {
			return failAt("transfer", errors.New("background download delivered 0 bytes during datagram window"))
		}
	}
	if finalSent > 0 && finalRecv == 0 && cfg.UpLossPct < 100 && cfg.DownLossPct < 100 {
		return failAt("datagram", fmt.Errorf("0/%d echoed datagrams received", finalSent))
	}
	res.BytesVerified = finalCorrupt == nil && bgOK && (finalRecv > 0 || (cfg.UpLossPct >= 100 || cfg.DownLossPct >= 100))
	return nil
}
