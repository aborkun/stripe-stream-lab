<!-- SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0 -->

# Probe: `probes/stream/haste_small_lead_probe_test.go`

- **Pinned upstream SHA**: `cd4e0bd67906ea1d8189d64017069c6f2850f776` (`AFK-in-RL/tsubasa` `v1.313.43`)
- **Target package**: `internal/stream` (`package stream`, reusing surviving `pair`, `way`, `simLink`, `fresh`, and `over` helpers from `conn_test.go` / `way_test.go`)

## Question Investigated

In `v313.42` (`d2890dc`), upstream changed `internal/stream/conn.go:2119`'s `haste` idle check from:

```go
rested := c.pv.InFlight == 0 || len(c.unacked) == 1 && c.pv.InFlight < c.pv.First/2
```

to:

```go
rested := c.pv.InFlight == 0 || c.listed-len(b) < c.pv.MSS && c.pv.InFlight < c.pv.First/2
```

Does a small unacked lead (`< MSS` in flight — including multiple tiny packets with `len(unacked) >= 2`) reliably trigger a fresh `haste` burst for an immediately following 100 KiB page once `stripeQuiet` (`2 ms`) closes the lead's burst, while a lead `>= MSS` in flight (still `< First/2`) suppresses `haste`?

## What the Probe Verifies

Using a clean 100 Mbps / 160 ms RTT `pair()` connection (`cc.New()` default `MSS = 1200 B`, `First/2 = 19200 B`) and a race-free `simLink.watch` callback executed synchronously on `Conn.run()`'s goroutine:

1. **`small_lead_60B_triggers_haste`**: 60 B lead stream (`listed < MSS`) + `15 ms` gap (`> stripeQuiet = 2 ms`, `<< 160 ms` RTT) -> lead `haste.over == true`, then the 100 KiB page triggers a fresh `haste` burst (`haste.on && !haste.over`, `haste.at >= pageStart`, `haste.pace > c.pv.Pacing`).
2. **`two_small_leads_below_mss_triggers_haste`**: two distinct 60 B lead packets (`unacked >= 2`, total `listed < MSS`) -> specifically confirms `d2890dc`'s byte-based `< MSS` rule triggers `haste` where pre-`v313.42`'s `len(unacked) == 1` suppressed it.
3. **`large_lead_ge_mss_suppresses_haste`**: 2000 B lead (`listed >= MSS` while `inFlight < First/2`) -> confirms `rested == false` suppresses `haste` for the 100 KiB page (`hasteTriggered == false`).

This internal attribution complements the end-to-end `small_then_page` scenarios in `manifests/v313_screen_vps.json`, `manifests/v313_final_vps.json`, `manifests/v313_weak_cpu.json`, and `manifests/v313_cc_matrix.json`.

## How to Run

```bash
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT
git -C "$TSUBASA_REPO" archive cd4e0bd67906ea1d8189d64017069c6f2850f776 | tar -x -C "$STAGE"
cp probes/stream/haste_small_lead_probe_test.go "$STAGE/internal/stream/"

(cd "$STAGE" && GOWORK=off go test -v -race -count=1 -run TestHasteSmallLeadProbe ./internal/stream)
```

## Exit / Retirement Criteria

Retire this probe once upstream changes the `haste` trigger semantics past `cd4e0bd` or once `small_then_page` end-to-end coverage in `manifests/v313_*.json` supersedes internal state-machine checks.
