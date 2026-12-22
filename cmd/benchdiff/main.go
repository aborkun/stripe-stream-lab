// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Command benchdiff compares two JSONL (or JSON array) benchmark files
// produced by cmd/bench or cmd/splitbench. Rows are paired by (scenario, seed)
// and summarized as a Markdown table with median [min-max] goodput, paired
// median % delta, win count (W/N), PTO sums, WireRatio, and user/sys CPU
// breakdown.
package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strings"
)

type benchRow struct {
	Mode          string   `json:"mode"`
	RateMode      string   `json:"rate_mode"`
	DropFirst     bool     `json:"drop_first"`
	Codec         string   `json:"codec"`
	Seed          int64    `json:"seed"`
	RateMbps      float64  `json:"rate_mbps"`
	RTTMs         float64  `json:"rtt_ms"`
	LossPct       float64  `json:"loss_pct"`
	LossCorr      float64  `json:"loss_corr"`
	QueueMs       float64  `json:"queue_ms"`
	BurstBytes    int      `json:"burst_bytes"`
	Bidir         bool     `json:"bidir"`
	RevRateMbps   float64  `json:"rev_rate_mbps"`
	RevLossPct    *float64 `json:"rev_loss_pct"`
	RevRTTExtraMs float64  `json:"rev_rtt_extra_ms"`
	RevQueueMs    float64  `json:"rev_queue_ms"`
	Streams       int      `json:"streams"`

	GoodputMbps    float64  `json:"goodput_mbps"`
	RevGoodputMbps *float64 `json:"rev_goodput_mbps"`
	WireRatio      float64  `json:"wire_ratio"`
	BidirIPRatio   float64  `json:"bidir_ip_ratio"`
	PTOs           uint64   `json:"ptos"`
	RevPTOs        *uint64  `json:"rev_ptos"`

	CPUMsPerMiB       float64 `json:"cpu_ms_per_mib"`
	UserCPUMsPerMiB   float64 `json:"user_cpu_ms_per_mib"`
	SysCPUMsPerMiB    float64 `json:"sys_cpu_ms_per_mib"`
	TXCPUMsPerMiB     float64 `json:"tx_cpu_ms_per_mib"`
	TXUserCPUMsPerMiB float64 `json:"tx_user_cpu_ms_per_mib"`
	TXSysCPUMsPerMiB  float64 `json:"tx_sys_cpu_ms_per_mib"`
	RXCPUMsPerMiB     float64 `json:"rx_cpu_ms_per_mib"`
	RXUserCPUMsPerMiB float64 `json:"rx_user_cpu_ms_per_mib"`
	RXSysCPUMsPerMiB  float64 `json:"rx_sys_cpu_ms_per_mib"`

	UDPRcvbufErrors uint64  `json:"udp_rcvbuf_errors"`
	UDPSndbufErrors uint64  `json:"udp_sndbuf_errors"`
	LinkSockDrop    uint64  `json:"link_sock_drop"`
	CPUStealPct     float64 `json:"cpu_steal_pct"`
}

type diffOpts struct {
	beforeLabel string
	afterLabel  string
	ignoreCodec bool
	ignoreMode  bool
	jsonOut     bool
}

type scenarioKey struct {
	mode          string
	rateMode      string
	dropFirst     bool
	codec         string
	rateMilli     int64
	rttMilli      int64
	lossMilli     int64
	lossCorrMilli int64
	queueMilli    int64
	burstBytes    int
	streams       int
	bidir         bool
	revRateMilli  int64
	hasRevLoss    bool
	revLossMilli  int64
	revRTTMilli   int64
	revQueueMilli int64
}

type pairKey struct {
	sc   scenarioKey
	seed int64
}

type seedPair struct {
	seed   int64
	before benchRow
	after  benchRow
}

type distStats struct {
	Median float64 `json:"median"`
	Min    float64 `json:"min"`
	Max    float64 `json:"max"`
}

type cpuSplitStats struct {
	User float64 `json:"user_ms_per_mib"`
	Sys  float64 `json:"sys_ms_per_mib"`
}

type scenarioSummary struct {
	key                scenarioKey
	Scenario           string        `json:"scenario"`
	Pairs              int           `json:"pairs"`
	Bidir              bool          `json:"bidir,omitempty"`
	HasSplitCPU        bool          `json:"has_split_cpu,omitempty"`
	BeforeGoodput      distStats     `json:"before_goodput_mbps"`
	AfterGoodput       distStats     `json:"after_goodput_mbps"`
	PairedDeltaPct     float64       `json:"paired_median_delta_pct"`
	Wins               int           `json:"wins"`
	BeforeRevMed       float64       `json:"before_rev_goodput_mbps,omitempty"`
	AfterRevMed        float64       `json:"after_rev_goodput_mbps,omitempty"`
	RevDeltaPct        float64       `json:"rev_paired_median_delta_pct,omitempty"`
	RevWins            int           `json:"rev_wins,omitempty"`
	BeforePTOSum       uint64        `json:"before_pto_sum"`
	AfterPTOSum        uint64        `json:"after_pto_sum"`
	BeforeWireMed      float64       `json:"before_wire_ratio"`
	AfterWireMed       float64       `json:"after_wire_ratio"`
	BeforeCPU          cpuSplitStats `json:"before_cpu"`
	AfterCPU           cpuSplitStats `json:"after_cpu"`
	BeforeTXCPU        cpuSplitStats `json:"before_tx_cpu,omitempty"`
	AfterTXCPU         cpuSplitStats `json:"after_tx_cpu,omitempty"`
	BeforeRXCPU        cpuSplitStats `json:"before_rx_cpu,omitempty"`
	AfterRXCPU         cpuSplitStats `json:"after_rx_cpu,omitempty"`
	BeforeUDPRcvErr    uint64        `json:"before_udp_rcvbuf_errors,omitempty"`
	BeforeUDPSndErr    uint64        `json:"before_udp_sndbuf_errors,omitempty"`
	AfterUDPRcvErr     uint64        `json:"after_udp_rcvbuf_errors,omitempty"`
	AfterUDPSndErr     uint64        `json:"after_udp_sndbuf_errors,omitempty"`
	BeforeLinkSockDrop uint64        `json:"before_link_sock_drop,omitempty"`
	AfterLinkSockDrop  uint64        `json:"after_link_sock_drop,omitempty"`
	BeforeMaxSteal     float64       `json:"before_max_steal_pct,omitempty"`
	AfterMaxSteal      float64       `json:"after_max_steal_pct,omitempty"`
}

type diffReport struct {
	BeforeLabel     string            `json:"before_label"`
	AfterLabel      string            `json:"after_label"`
	Scenarios       []scenarioSummary `json:"scenarios"`
	UnmatchedBefore int               `json:"unmatched_before"`
	UnmatchedAfter  int               `json:"unmatched_after"`
	DuplicateBefore int               `json:"duplicate_before"`
	DuplicateAfter  int               `json:"duplicate_after"`
}

func main() {
	var opts diffOpts
	flag.StringVar(&opts.beforeLabel, "before-label", "Before", "column label for the baseline file")
	flag.StringVar(&opts.afterLabel, "after-label", "After", "column label for the candidate file")
	flag.BoolVar(&opts.ignoreCodec, "ignore-codec", false, "ignore codec field when pairing scenarios")
	flag.BoolVar(&opts.ignoreMode, "ignore-mode", false, "ignore transport mode field when pairing scenarios")
	flag.BoolVar(&opts.jsonOut, "json", false, "emit paired diff report as JSON instead of Markdown")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: benchdiff [flags] <before.jsonl> <after.jsonl>\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	if flag.NArg() != 2 {
		flag.Usage()
		os.Exit(2)
	}

	beforeRows, err := readRowsFile(flag.Arg(0))
	if err != nil {
		fatalf("read before %q: %v", flag.Arg(0), err)
	}
	afterRows, err := readRowsFile(flag.Arg(1))
	if err != nil {
		fatalf("read after %q: %v", flag.Arg(1), err)
	}

	rep := compareRows(beforeRows, afterRows, opts)
	if len(rep.Scenarios) == 0 {
		fatalf("no matching (scenario, seed) pairs found (before=%d rows, after=%d rows)", len(beforeRows), len(afterRows))
	}

	if opts.jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fatalf("encode json: %v", err)
		}
		return
	}
	formatMarkdown(os.Stdout, rep)
}

func readRowsFile(path string) ([]benchRow, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readRows(f)
}

// readRows parses NDJSON/JSONL objects, pretty-printed concatenated JSON objects,
// or JSON arrays emitted by cmd/bench and cmd/splitbench.
func readRows(r io.Reader) ([]benchRow, error) {
	dec := json.NewDecoder(r)
	var rows []benchRow
	for {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			if errors.Is(err, io.EOF) {
				return rows, nil
			}
			return nil, err
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			continue
		}
		switch trimmed[0] {
		case '[':
			var batch []benchRow
			if err := json.Unmarshal(trimmed, &batch); err != nil {
				return nil, err
			}
			rows = append(rows, batch...)
		case '{':
			var row benchRow
			if err := json.Unmarshal(trimmed, &row); err != nil {
				return nil, err
			}
			rows = append(rows, row)
		default:
			return nil, fmt.Errorf("unexpected JSON token %q", string(trimmed[:1]))
		}
	}
}

func toMilli(v float64) int64 {
	return int64(math.Round(v * 1000))
}

func makeScenarioKey(r benchRow, opts diffOpts) scenarioKey {
	mode := r.Mode
	if opts.ignoreMode {
		mode = ""
	}
	codec := r.Codec
	if opts.ignoreCodec {
		codec = ""
	}
	rateMode := r.RateMode
	if rateMode == "" {
		rateMode = "fifo"
	}
	streams := r.Streams
	if streams == 0 {
		streams = 1
	}
	k := scenarioKey{
		mode:          mode,
		rateMode:      rateMode,
		dropFirst:     r.DropFirst,
		codec:         codec,
		rateMilli:     toMilli(r.RateMbps),
		rttMilli:      toMilli(r.RTTMs),
		lossMilli:     toMilli(r.LossPct),
		lossCorrMilli: toMilli(r.LossCorr),
		queueMilli:    toMilli(r.QueueMs),
		burstBytes:    r.BurstBytes,
		streams:       streams,
		bidir:         r.Bidir,
		revRateMilli:  toMilli(r.RevRateMbps),
		revRTTMilli:   toMilli(r.RevRTTExtraMs),
		revQueueMilli: toMilli(r.RevQueueMs),
	}
	if r.RevLossPct != nil {
		k.hasRevLoss = true
		k.revLossMilli = toMilli(*r.RevLossPct)
	}
	return k
}

func formatScenarioLabel(k scenarioKey, showCodec bool) string {
	var parts []string
	if k.mode != "" {
		parts = append(parts, k.mode)
	}
	if k.rateMode != "" && k.rateMode != "fifo" {
		parts = append(parts, k.rateMode)
	}
	if k.bidir {
		parts = append(parts, "bidir")
	}
	if k.dropFirst {
		parts = append(parts, "drop-first")
	}
	if showCodec && k.codec != "" {
		parts = append(parts, k.codec)
	}

	rateStr := fmtNum(float64(k.rateMilli)/1000) + "M"
	if k.revRateMilli > 0 && k.revRateMilli != k.rateMilli {
		rateStr += "/" + fmtNum(float64(k.revRateMilli)/1000) + "M"
	}
	parts = append(parts, rateStr)

	lossStr := fmtNum(float64(k.lossMilli)/1000) + "%"
	if k.hasRevLoss && k.revLossMilli != k.lossMilli {
		lossStr += "/" + fmtNum(float64(k.revLossMilli)/1000) + "%"
	}
	parts = append(parts, lossStr)

	rttStr := fmtNum(float64(k.rttMilli)/1000) + "ms"
	if k.revRTTMilli != 0 {
		sign := "+"
		if k.revRTTMilli < 0 {
			sign = ""
		}
		rttStr += "(" + sign + fmtNum(float64(k.revRTTMilli)/1000) + "ms rev)"
	}
	parts = append(parts, rttStr)

	if k.lossCorrMilli > 0 {
		parts = append(parts, "corr="+fmtNum(float64(k.lossCorrMilli)/1000))
	}
	if k.burstBytes > 0 {
		parts = append(parts, fmt.Sprintf("burst=%d", k.burstBytes))
	}
	if k.revQueueMilli > 0 && k.revQueueMilli != k.queueMilli {
		parts = append(parts, "rq="+fmtNum(float64(k.revQueueMilli)/1000)+"ms")
	}
	if k.streams > 1 {
		parts = append(parts, fmt.Sprintf("s=%d", k.streams))
	}
	return strings.Join(parts, " ")
}

func fmtNum(v float64) string {
	if math.Abs(v-math.Round(v)) < 1e-6 {
		return fmt.Sprintf("%.0f", math.Round(v))
	}
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.2f", v), "0"), ".")
}

func compareScenarioKeys(a, b scenarioKey) int {
	if c := cmp.Compare(a.mode, b.mode); c != 0 {
		return c
	}
	if c := cmp.Compare(a.rateMode, b.rateMode); c != 0 {
		return c
	}
	if a.dropFirst != b.dropFirst {
		if !a.dropFirst {
			return -1
		}
		return 1
	}
	if a.bidir != b.bidir {
		if !a.bidir {
			return -1
		}
		return 1
	}
	if c := cmp.Compare(a.rateMilli, b.rateMilli); c != 0 {
		return c
	}
	if c := cmp.Compare(a.lossMilli, b.lossMilli); c != 0 {
		return c
	}
	if c := cmp.Compare(a.rttMilli, b.rttMilli); c != 0 {
		return c
	}
	if c := cmp.Compare(a.revRTTMilli, b.revRTTMilli); c != 0 {
		return c
	}
	if c := cmp.Compare(a.revRateMilli, b.revRateMilli); c != 0 {
		return c
	}
	if c := cmp.Compare(a.revLossMilli, b.revLossMilli); c != 0 {
		return c
	}
	if c := cmp.Compare(a.burstBytes, b.burstBytes); c != 0 {
		return c
	}
	if c := cmp.Compare(a.streams, b.streams); c != 0 {
		return c
	}
	return cmp.Compare(a.codec, b.codec)
}

func compareRows(beforeRows, afterRows []benchRow, opts diffOpts) diffReport {
	rep := diffReport{
		BeforeLabel: opts.beforeLabel,
		AfterLabel:  opts.afterLabel,
	}

	beforeMap := make(map[pairKey]benchRow, len(beforeRows))
	for _, r := range beforeRows {
		pk := pairKey{sc: makeScenarioKey(r, opts), seed: r.Seed}
		if _, exists := beforeMap[pk]; exists {
			rep.DuplicateBefore++
		}
		beforeMap[pk] = r
	}

	afterMap := make(map[pairKey]benchRow, len(afterRows))
	for _, r := range afterRows {
		pk := pairKey{sc: makeScenarioKey(r, opts), seed: r.Seed}
		if _, exists := afterMap[pk]; exists {
			rep.DuplicateAfter++
		}
		afterMap[pk] = r
	}

	grouped := make(map[scenarioKey][]seedPair)
	for pk, b := range beforeMap {
		a, ok := afterMap[pk]
		if !ok {
			rep.UnmatchedBefore++
			continue
		}
		grouped[pk.sc] = append(grouped[pk.sc], seedPair{
			seed:   pk.seed,
			before: b,
			after:  a,
		})
	}
	for pk := range afterMap {
		if _, ok := beforeMap[pk]; !ok {
			rep.UnmatchedAfter++
		}
	}

	keys := make([]scenarioKey, 0, len(grouped))
	codecs := make(map[string]struct{})
	for k := range grouped {
		keys = append(keys, k)
		if k.codec != "" {
			codecs[k.codec] = struct{}{}
		}
	}
	slices.SortFunc(keys, compareScenarioKeys)
	showCodec := len(codecs) > 1

	rep.Scenarios = make([]scenarioSummary, 0, len(keys))
	for _, k := range keys {
		pairs := grouped[k]
		slices.SortFunc(pairs, func(a, b seedPair) int {
			return cmp.Compare(a.seed, b.seed)
		})
		rep.Scenarios = append(rep.Scenarios, summarizeScenario(k, formatScenarioLabel(k, showCodec), pairs))
	}
	return rep
}

func summarizeScenario(k scenarioKey, label string, pairs []seedPair) scenarioSummary {
	n := len(pairs)
	bGP := make([]float64, n)
	aGP := make([]float64, n)
	deltas := make([]float64, 0, n)
	bWire := make([]float64, n)
	aWire := make([]float64, n)
	bUser := make([]float64, n)
	bSys := make([]float64, n)
	aUser := make([]float64, n)
	aSys := make([]float64, n)
	bTXU := make([]float64, n)
	bTXS := make([]float64, n)
	aTXU := make([]float64, n)
	aTXS := make([]float64, n)
	bRXU := make([]float64, n)
	bRXS := make([]float64, n)
	aRXU := make([]float64, n)
	aRXS := make([]float64, n)

	var (
		bRevGP, aRevGP, revDeltas []float64
		wins, revWins             int
		bPTOs, aPTOs              uint64
		hasSplitCPU               bool
		bRcvErr, bSndErr          uint64
		aRcvErr, aSndErr          uint64
		bSockDrop, aSockDrop      uint64
		bMaxSteal, aMaxSteal      float64
	)

	for i, p := range pairs {
		bGP[i] = p.before.GoodputMbps
		aGP[i] = p.after.GoodputMbps
		if p.after.GoodputMbps > p.before.GoodputMbps {
			wins++
		}
		if d, ok := pctDelta(p.before.GoodputMbps, p.after.GoodputMbps); ok {
			deltas = append(deltas, d)
		}

		bWire[i] = p.before.WireRatio
		aWire[i] = p.after.WireRatio
		bPTOs += p.before.PTOs
		aPTOs += p.after.PTOs

		bUser[i], bSys[i] = p.before.UserCPUMsPerMiB, p.before.SysCPUMsPerMiB
		aUser[i], aSys[i] = p.after.UserCPUMsPerMiB, p.after.SysCPUMsPerMiB
		bTXU[i], bTXS[i] = p.before.TXUserCPUMsPerMiB, p.before.TXSysCPUMsPerMiB
		aTXU[i], aTXS[i] = p.after.TXUserCPUMsPerMiB, p.after.TXSysCPUMsPerMiB
		bRXU[i], bRXS[i] = p.before.RXUserCPUMsPerMiB, p.before.RXSysCPUMsPerMiB
		aRXU[i], aRXS[i] = p.after.RXUserCPUMsPerMiB, p.after.RXSysCPUMsPerMiB
		if p.before.Mode == "split" || p.after.Mode == "split" ||
			p.before.TXCPUMsPerMiB > 0 || p.after.TXCPUMsPerMiB > 0 ||
			p.before.RXCPUMsPerMiB > 0 || p.after.RXCPUMsPerMiB > 0 {
			hasSplitCPU = true
		}

		if k.bidir && p.before.RevGoodputMbps != nil && p.after.RevGoodputMbps != nil {
			bv, av := *p.before.RevGoodputMbps, *p.after.RevGoodputMbps
			bRevGP = append(bRevGP, bv)
			aRevGP = append(aRevGP, av)
			if av > bv {
				revWins++
			}
			if d, ok := pctDelta(bv, av); ok {
				revDeltas = append(revDeltas, d)
			}
		}

		bRcvErr += p.before.UDPRcvbufErrors
		bSndErr += p.before.UDPSndbufErrors
		aRcvErr += p.after.UDPRcvbufErrors
		aSndErr += p.after.UDPSndbufErrors
		bSockDrop += p.before.LinkSockDrop
		aSockDrop += p.after.LinkSockDrop
		bMaxSteal = max(bMaxSteal, p.before.CPUStealPct)
		aMaxSteal = max(aMaxSteal, p.after.CPUStealPct)
	}

	s := scenarioSummary{
		key:                k,
		Scenario:           label,
		Pairs:              n,
		Bidir:              k.bidir && len(bRevGP) > 0,
		HasSplitCPU:        hasSplitCPU,
		BeforeGoodput:      calcDist(bGP),
		AfterGoodput:       calcDist(aGP),
		PairedDeltaPct:     median(deltas),
		Wins:               wins,
		BeforePTOSum:       bPTOs,
		AfterPTOSum:        aPTOs,
		BeforeWireMed:      median(bWire),
		AfterWireMed:       median(aWire),
		BeforeCPU:          cpuSplitStats{User: median(bUser), Sys: median(bSys)},
		AfterCPU:           cpuSplitStats{User: median(aUser), Sys: median(aSys)},
		BeforeUDPRcvErr:    bRcvErr,
		BeforeUDPSndErr:    bSndErr,
		AfterUDPRcvErr:     aRcvErr,
		AfterUDPSndErr:     aSndErr,
		BeforeLinkSockDrop: bSockDrop,
		AfterLinkSockDrop:  aSockDrop,
		BeforeMaxSteal:     bMaxSteal,
		AfterMaxSteal:      aMaxSteal,
	}
	if s.HasSplitCPU {
		s.BeforeTXCPU = cpuSplitStats{User: median(bTXU), Sys: median(bTXS)}
		s.AfterTXCPU = cpuSplitStats{User: median(aTXU), Sys: median(aTXS)}
		s.BeforeRXCPU = cpuSplitStats{User: median(bRXU), Sys: median(bRXS)}
		s.AfterRXCPU = cpuSplitStats{User: median(aRXU), Sys: median(aRXS)}
	}
	if s.Bidir {
		s.BeforeRevMed = median(bRevGP)
		s.AfterRevMed = median(aRevGP)
		s.RevDeltaPct = median(revDeltas)
		s.RevWins = revWins
	}
	return s
}

func pctDelta(before, after float64) (float64, bool) {
	if before == 0 {
		if after == 0 {
			return 0, true
		}
		return 0, false
	}
	return (after - before) / before * 100, true
}

func calcDist(xs []float64) distStats {
	if len(xs) == 0 {
		return distStats{}
	}
	cp := slices.Clone(xs)
	slices.Sort(cp)
	return distStats{
		Median: medianSorted(cp),
		Min:    cp[0],
		Max:    cp[len(cp)-1],
	}
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	cp := slices.Clone(xs)
	slices.Sort(cp)
	return medianSorted(cp)
}

func medianSorted(sorted []float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}

func formatMarkdown(w io.Writer, rep diffReport) {
	showBidir := false
	showSplitCPU := false
	var bRcv, bSnd, aRcv, aSnd uint64
	var bSockDrop, aSockDrop uint64
	var bSteal, aSteal float64
	for _, s := range rep.Scenarios {
		if s.Bidir {
			showBidir = true
		}
		if s.HasSplitCPU {
			showSplitCPU = true
		}
		bRcv += s.BeforeUDPRcvErr
		bSnd += s.BeforeUDPSndErr
		aRcv += s.AfterUDPRcvErr
		aSnd += s.AfterUDPSndErr
		bSockDrop += s.BeforeLinkSockDrop
		aSockDrop += s.AfterLinkSockDrop
		bSteal = max(bSteal, s.BeforeMaxSteal)
		aSteal = max(aSteal, s.AfterMaxSteal)
	}

	var hdr, sep strings.Builder
	fmt.Fprintf(&hdr, "| Scenario | N | %s (Mbps) | %s (Mbps) | Δ (%%) | Wins |", rep.BeforeLabel, rep.AfterLabel)
	sep.WriteString("|----------|--:|--------------:|-------------:|------:|-----:|")
	if showBidir {
		hdr.WriteString(" Rev (Mbps) Δ% |")
		sep.WriteString("--------------:|")
	}
	hdr.WriteString(" PTOs | WireRatio |")
	sep.WriteString("-----:|----------:|")
	if showSplitCPU {
		hdr.WriteString(" TX u/s (ms/MiB) | RX u/s (ms/MiB) |")
		sep.WriteString("----------------:|----------------:|")
	} else {
		hdr.WriteString(" CPU u/s (ms/MiB) |")
		sep.WriteString("-----------------:|")
	}
	fmt.Fprintln(w, hdr.String())
	fmt.Fprintln(w, sep.String())

	for _, s := range rep.Scenarios {
		var row strings.Builder
		fmt.Fprintf(&row, "| %s | %d | %s | %s | %+.1f%% | %d/%d |",
			s.Scenario,
			s.Pairs,
			fmtDist(s.BeforeGoodput),
			fmtDist(s.AfterGoodput),
			s.PairedDeltaPct,
			s.Wins, s.Pairs,
		)
		if showBidir {
			if s.Bidir {
				fmt.Fprintf(&row, " %.1f -> %.1f (%+.1f%%) |", s.BeforeRevMed, s.AfterRevMed, s.RevDeltaPct)
			} else {
				row.WriteString(" - |")
			}
		}
		fmt.Fprintf(&row, " %d -> %d | %.3f -> %.3f |",
			s.BeforePTOSum, s.AfterPTOSum,
			s.BeforeWireMed, s.AfterWireMed,
		)
		if showSplitCPU {
			if s.HasSplitCPU {
				fmt.Fprintf(&row, " %.2f/%.2f -> %.2f/%.2f | %.2f/%.2f -> %.2f/%.2f |",
					s.BeforeTXCPU.User, s.BeforeTXCPU.Sys,
					s.AfterTXCPU.User, s.AfterTXCPU.Sys,
					s.BeforeRXCPU.User, s.BeforeRXCPU.Sys,
					s.AfterRXCPU.User, s.AfterRXCPU.Sys,
				)
			} else {
				fmt.Fprintf(&row, " - | %.2f/%.2f -> %.2f/%.2f |",
					s.BeforeCPU.User, s.BeforeCPU.Sys,
					s.AfterCPU.User, s.AfterCPU.Sys,
				)
			}
		} else {
			fmt.Fprintf(&row, " %.2f/%.2f -> %.2f/%.2f |",
				s.BeforeCPU.User, s.BeforeCPU.Sys,
				s.AfterCPU.User, s.AfterCPU.Sys,
			)
		}
		fmt.Fprintln(w, row.String())
	}

	if rep.UnmatchedBefore > 0 || rep.UnmatchedAfter > 0 || rep.DuplicateBefore > 0 || rep.DuplicateAfter > 0 {
		fmt.Fprintf(w, "\n_Pairing notes: unmatched %s=%d, %s=%d; duplicate keys %s=%d, %s=%d._\n",
			rep.BeforeLabel, rep.UnmatchedBefore, rep.AfterLabel, rep.UnmatchedAfter,
			rep.BeforeLabel, rep.DuplicateBefore, rep.AfterLabel, rep.DuplicateAfter)
	}
	if bRcv > 0 || bSnd > 0 || aRcv > 0 || aSnd > 0 || bSockDrop > 0 || aSockDrop > 0 || bSteal >= 1.0 || aSteal >= 1.0 {
		var parts []string
		parts = append(parts, fmt.Sprintf("UDP buf errors (rcv/snd) %s=%d/%d, %s=%d/%d",
			rep.BeforeLabel, bRcv, bSnd, rep.AfterLabel, aRcv, aSnd))
		if bSockDrop > 0 || aSockDrop > 0 {
			parts = append(parts, fmt.Sprintf("link_sock_drop %s=%d, %s=%d",
				rep.BeforeLabel, bSockDrop, rep.AfterLabel, aSockDrop))
		}
		parts = append(parts, fmt.Sprintf("max CPU steal %s=%.2f%%, %s=%.2f%%",
			rep.BeforeLabel, bSteal, rep.AfterLabel, aSteal))
		fmt.Fprintf(w, "\n_Host diagnostics: %s._\n", strings.Join(parts, "; "))
	}
}

func fmtDist(d distStats) string {
	return fmt.Sprintf("%.1f [%.1f-%.1f]", d.Median, d.Min, d.Max)
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "benchdiff: "+format+"\n", args...)
	os.Exit(1)
}
