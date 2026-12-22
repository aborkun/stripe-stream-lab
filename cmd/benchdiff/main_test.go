// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"bytes"
	"math"
	"strings"
	"testing"
)

func TestReadRowsJSONLAndArray(t *testing.T) {
	input := `
{"mode":"sim","rate_mode":"fifo","codec":"auto","seed":1,"rate_mbps":200,"rtt_ms":100,"loss_pct":20,"goodput_mbps":150.0}
[
  {"mode":"sim","rate_mode":"fifo","codec":"auto","seed":2,"rate_mbps":200,"rtt_ms":100,"loss_pct":20,"goodput_mbps":152.0},
  {"mode":"sim","rate_mode":"fifo","codec":"auto","seed":3,"rate_mbps":200,"rtt_ms":100,"loss_pct":20,"goodput_mbps":154.0}
]
`
	rows, err := readRows(strings.NewReader(input))
	if err != nil {
		t.Fatalf("readRows: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("len(rows) = %d, want 3", len(rows))
	}
	if rows[0].Seed != 1 || rows[1].Seed != 2 || rows[2].Seed != 3 {
		t.Fatalf("unexpected seeds: %+v", rows)
	}
}

func TestCompareRowsSplitAndMarkdown(t *testing.T) {
	beforeJSONL := `
{"mode":"split","rate_mode":"fifo","codec":"auto","seed":1,"rate_mbps":200,"rtt_ms":100,"loss_pct":20,"queue_ms":80,"streams":1,"goodput_mbps":140.0,"wire_ratio":1.300,"ptos":2,"tx_cpu_ms_per_mib":1.50,"tx_user_cpu_ms_per_mib":1.00,"tx_sys_cpu_ms_per_mib":0.50,"rx_cpu_ms_per_mib":1.80,"rx_user_cpu_ms_per_mib":1.40,"rx_sys_cpu_ms_per_mib":0.40}
{"mode":"split","rate_mode":"fifo","codec":"auto","seed":2,"rate_mbps":200,"rtt_ms":100,"loss_pct":20,"queue_ms":80,"streams":1,"goodput_mbps":150.0,"wire_ratio":1.280,"ptos":1,"tx_cpu_ms_per_mib":1.50,"tx_user_cpu_ms_per_mib":1.00,"tx_sys_cpu_ms_per_mib":0.50,"rx_cpu_ms_per_mib":1.80,"rx_user_cpu_ms_per_mib":1.40,"rx_sys_cpu_ms_per_mib":0.40}
{"mode":"split","rate_mode":"fifo","codec":"auto","seed":3,"rate_mbps":200,"rtt_ms":100,"loss_pct":20,"queue_ms":80,"streams":1,"goodput_mbps":160.0,"wire_ratio":1.290,"ptos":0,"tx_cpu_ms_per_mib":1.50,"tx_user_cpu_ms_per_mib":1.00,"tx_sys_cpu_ms_per_mib":0.50,"rx_cpu_ms_per_mib":1.80,"rx_user_cpu_ms_per_mib":1.40,"rx_sys_cpu_ms_per_mib":0.40}
{"mode":"split","rate_mode":"fifo","codec":"auto","seed":99,"rate_mbps":200,"rtt_ms":100,"loss_pct":20,"queue_ms":80,"streams":1,"goodput_mbps":155.0,"wire_ratio":1.280,"ptos":0}
`
	afterJSONL := `
{"mode":"split","rate_mode":"fifo","codec":"auto","seed":1,"rate_mbps":200,"rtt_ms":100,"loss_pct":20,"queue_ms":80,"streams":1,"goodput_mbps":154.0,"wire_ratio":1.260,"ptos":0,"tx_cpu_ms_per_mib":1.10,"tx_user_cpu_ms_per_mib":0.85,"tx_sys_cpu_ms_per_mib":0.25,"rx_cpu_ms_per_mib":1.45,"rx_user_cpu_ms_per_mib":1.10,"rx_sys_cpu_ms_per_mib":0.35}
{"mode":"split","rate_mode":"fifo","codec":"auto","seed":2,"rate_mbps":200,"rtt_ms":100,"loss_pct":20,"queue_ms":80,"streams":1,"goodput_mbps":165.0,"wire_ratio":1.250,"ptos":0,"tx_cpu_ms_per_mib":1.10,"tx_user_cpu_ms_per_mib":0.85,"tx_sys_cpu_ms_per_mib":0.25,"rx_cpu_ms_per_mib":1.45,"rx_user_cpu_ms_per_mib":1.10,"rx_sys_cpu_ms_per_mib":0.35}
{"mode":"split","rate_mode":"fifo","codec":"auto","seed":3,"rate_mbps":200,"rtt_ms":100,"loss_pct":20,"queue_ms":80,"streams":1,"goodput_mbps":158.0,"wire_ratio":1.270,"ptos":1,"tx_cpu_ms_per_mib":1.10,"tx_user_cpu_ms_per_mib":0.85,"tx_sys_cpu_ms_per_mib":0.25,"rx_cpu_ms_per_mib":1.45,"rx_user_cpu_ms_per_mib":1.10,"rx_sys_cpu_ms_per_mib":0.35}
`
	before, err := readRows(strings.NewReader(beforeJSONL))
	if err != nil {
		t.Fatalf("read before: %v", err)
	}
	after, err := readRows(strings.NewReader(afterJSONL))
	if err != nil {
		t.Fatalf("read after: %v", err)
	}

	rep := compareRows(before, after, diffOpts{beforeLabel: "Before", afterLabel: "After"})
	if len(rep.Scenarios) != 1 {
		t.Fatalf("len(Scenarios) = %d, want 1", len(rep.Scenarios))
	}
	if rep.UnmatchedBefore != 1 || rep.UnmatchedAfter != 0 {
		t.Fatalf("unmatched before=%d after=%d, want 1/0", rep.UnmatchedBefore, rep.UnmatchedAfter)
	}
	sc := rep.Scenarios[0]
	if sc.Pairs != 3 || sc.Wins != 2 {
		t.Fatalf("pairs=%d wins=%d, want 3 and 2", sc.Pairs, sc.Wins)
	}
	if sc.BeforeGoodput.Median != 150.0 || sc.BeforeGoodput.Min != 140.0 || sc.BeforeGoodput.Max != 160.0 {
		t.Fatalf("unexpected before goodput dist: %+v", sc.BeforeGoodput)
	}
	if sc.AfterGoodput.Median != 158.0 || sc.AfterGoodput.Min != 154.0 || sc.AfterGoodput.Max != 165.0 {
		t.Fatalf("unexpected after goodput dist: %+v", sc.AfterGoodput)
	}
	// Seed deltas: +10.0%, +10.0%, -1.25% -> sorted [-1.25, +10.0, +10.0] -> median +10.0%.
	if math.Abs(sc.PairedDeltaPct-10.0) > 1e-6 {
		t.Fatalf("PairedDeltaPct = %.6f, want 10.0", sc.PairedDeltaPct)
	}
	if sc.BeforePTOSum != 3 || sc.AfterPTOSum != 1 {
		t.Fatalf("PTO sums before=%d after=%d, want 3 and 1", sc.BeforePTOSum, sc.AfterPTOSum)
	}
	if math.Abs(sc.BeforeWireMed-1.290) > 1e-6 || math.Abs(sc.AfterWireMed-1.260) > 1e-6 {
		t.Fatalf("WireRatio before=%.3f after=%.3f, want 1.290 and 1.260", sc.BeforeWireMed, sc.AfterWireMed)
	}

	var buf bytes.Buffer
	formatMarkdown(&buf, rep)
	md := buf.String()
	for _, want := range []string{
		"| Scenario | N | Before (Mbps) | After (Mbps) | Δ (%) | Wins | PTOs | WireRatio | TX u/s (ms/MiB) | RX u/s (ms/MiB) |",
		"150.0 [140.0-160.0]",
		"158.0 [154.0-165.0]",
		"+10.0%",
		"2/3",
		"3 -> 1",
		"1.290 -> 1.260",
		"1.00/0.50 -> 0.85/0.25",
		"1.40/0.40 -> 1.10/0.35",
		"Pairing notes: unmatched Before=1",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("markdown output missing %q:\n%s", want, md)
		}
	}
}

func TestCompareRowsBidirAndIgnoreCodec(t *testing.T) {
	beforeJSONL := `{"mode":"sim","rate_mode":"fifo","codec":"full","seed":7,"rate_mbps":200,"rtt_ms":100,"loss_pct":20,"bidir":true,"rev_rtt_extra_ms":80,"goodput_mbps":140,"rev_goodput_mbps":130,"wire_ratio":1.28,"user_cpu_ms_per_mib":2.1,"sys_cpu_ms_per_mib":0.2}`
	afterJSONL := `{"mode":"sim","rate_mode":"fifo","codec":"auto","seed":7,"rate_mbps":200,"rtt_ms":100,"loss_pct":20,"bidir":true,"rev_rtt_extra_ms":80,"goodput_mbps":154,"rev_goodput_mbps":143,"wire_ratio":1.27,"user_cpu_ms_per_mib":1.8,"sys_cpu_ms_per_mib":0.2}`

	before, _ := readRows(strings.NewReader(beforeJSONL))
	after, _ := readRows(strings.NewReader(afterJSONL))

	// Strict codec: no pair.
	strict := compareRows(before, after, diffOpts{beforeLabel: "Full", afterLabel: "Auto"})
	if len(strict.Scenarios) != 0 {
		t.Fatalf("expected 0 pairs when codec differs without -ignore-codec, got %d", len(strict.Scenarios))
	}

	// With -ignore-codec: pairs cleanly and formats bidir column.
	rep := compareRows(before, after, diffOpts{beforeLabel: "Full", afterLabel: "Auto", ignoreCodec: true})
	if len(rep.Scenarios) != 1 || !rep.Scenarios[0].Bidir {
		t.Fatalf("expected 1 bidir scenario, got %+v", rep.Scenarios)
	}
	var buf bytes.Buffer
	formatMarkdown(&buf, rep)
	md := buf.String()
	for _, want := range []string{"Rev (Mbps) Δ%", "130.0 -> 143.0 (+10.0%)", "+80ms rev"} {
		if !strings.Contains(md, want) {
			t.Fatalf("bidir markdown missing %q:\n%s", want, md)
		}
	}
}

func TestLinkSockDropDiagnosticsFootnote(t *testing.T) {
	beforeJSONL := `{"mode":"split","rate_mode":"fifo","codec":"auto","seed":1,"rate_mbps":200,"rtt_ms":100,"loss_pct":20,"goodput_mbps":140,"wire_ratio":1.30,"link_sock_drop":7}`
	afterJSONL := `{"mode":"split","rate_mode":"fifo","codec":"auto","seed":1,"rate_mbps":200,"rtt_ms":100,"loss_pct":20,"goodput_mbps":150,"wire_ratio":1.28,"link_sock_drop":0}`

	before, err := readRows(strings.NewReader(beforeJSONL))
	if err != nil {
		t.Fatalf("read before: %v", err)
	}
	after, err := readRows(strings.NewReader(afterJSONL))
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	rep := compareRows(before, after, diffOpts{beforeLabel: "Before", afterLabel: "After"})
	var buf bytes.Buffer
	formatMarkdown(&buf, rep)
	md := buf.String()
	if !strings.Contains(md, "link_sock_drop Before=7, After=0") {
		t.Fatalf("expected link_sock_drop in diagnostics footnote, got:\n%s", md)
	}
}
