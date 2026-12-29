<!-- SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0 -->
<!-- Required Notice: Copyright 2026 AFK-in-RL (https://github.com/AFK-in-RL) -->

# stripe-stream-lab (v2 Thin Lab)

A thin, reproducible test harness and single-variable experiment workbench built on top of [`AFK-in-RL/tsubasa`](https://github.com/AFK-in-RL/tsubasa) and [`aborkun/netem-udp`](https://github.com/aborkun/netem-udp).

> **Upstream attribution & licence:** This repository is a noncommercial research workbench derived from and testing `AFK-in-RL/tsubasa` under `PolyForm-Noncommercial-1.0.0` (see [`LICENSE`](LICENSE) and [`NOTICE`](NOTICE)). `aborkun/netem-udp` is developed and licensed separately under MIT.
>
> **Historical v1 archive:** The earlier standalone `v1.0.0-rc.3`-derived fork (Waves 1–6: `Hybrid12` sparse FEC, SIMD kernels, `cmd/bench`, `cmd/splitbench`, `cmd/benchdiff`) is preserved verbatim at git tag **`v1-rc3-archive`**.

## Why Thin Lab (v2)

Rather than maintaining a long-lived copy of upstream's transport stack, v2 separates three layers:

1. **Upstream transport (pinned by exact SHA):** Official `AFK-in-RL/tsubasa` supplies the full `relay` / `link` / `internal/cc` / `internal/stream` / `internal/fec` / `internal/vaes` implementation. Switching upstream versions is a single commit SHA change — no source-level regex patching.
2. **Public-API driver (`drivers/relaybench/`):** A standalone nested Go module (`go.mod` isolated from any parent workspace) that drives real UDP sessions through `netem-udp` using only upstream's stable public `relay` API (`NewServer`, `NewClient`, `Start`, `OpenStream`, `OpenUDP`, `StreamsAvailable`, `DatagramsAvailable`, `Paths`, `Stats`), without root privileges.
3. **Composable overlays (`experiments/`, `probes/`, `manifests/`):** Targeted single-variable patches against a pinned upstream SHA, on-demand same-package probes when deep internal attribution is needed, and versioned scenario manifests + canonical JSONL v2 schema.

## Layout

```text
stripe-stream-lab/
├── LICENSE                    # PolyForm-Noncommercial-1.0.0
├── NOTICE                     # Required upstream notice
├── README.md
├── drivers/
│   └── relaybench/            # Standalone Go module (public relay API + netem-udp)
├── manifests/
│   ├── README.md
│   ├── schema_v2.md           # Canonical JSONL v2 (v2.2) & case_hash contract
│   ├── v312_regression.json   # Historical v312 single-path & multipath scenarios
│   ├── v312_weak_cpu.json     # Historical v312 subset for low-power ARM64 / 1C hosts
│   ├── v313_screen_vps.json   # Tier 1 fast pre-screen v313 VPS scenarios
│   ├── v313_final_vps.json    # Tier 2 final signoff v313 VPS scenarios
│   ├── v313_weak_cpu.json     # v313 subset for low-power ARM64 / 1C hosts
│   └── v313_cc_matrix.json    # Dedicated v313 CC / bidi / beside / MTU / haste matrix
├── experiments/
│   ├── README.md                              # Single-variable patch & retirement contract
│   ├── fec-arm64-neon-pmull/                  # ARMv8.0-A pipelined 4-wide PMULL FEC kernel (cd4e0bd, PR #68)
│   ├── fec-amd64-ssse3/                       # Grouped pure-SSSE3 sum kernels for non-AVX2 amd64 (cd4e0bd)
│   ├── fec-along-one/                         # Skip grouped 1-dst along.go:combine on sumRuns256 kernels (cd4e0bd)
│   └── cc-startup-bounded-spill/              # Retired 2x2 Startup ablation (non-Pareto on 16-seed AVX2 audit)
└── probes/
    ├── README.md                              # Temporary same-package probe guide (v313.42+ test surface)
    ├── fec/
    │   ├── README.md                          # along.go:combine & arm64 sumBy escape analysis guide
    │   └── along_combine_alloc_probe_test.go  # Allocation & latency probe on cd4e0bd
    └── stream/
        ├── README.md                          # v313.42+ small-lead haste trigger guide
        └── haste_small_lead_probe_test.go     # < MSS vs >= MSS haste trigger probe on cd4e0bd
```

## Active Experiments & Probes

| Kind | Path | Pinned Upstream SHA | Status / Focus |
|---|---|---|---|
| Experiment | [`experiments/fec-arm64-neon-pmull/`](experiments/fec-arm64-neon-pmull/README.md) | `cd4e0bd` (`v1.313.43`) | **Verified (Cortex-A53 + SM8250 A55/A77, PR `#68`)** — ARMv8.0-A pipelined 4-wide PMULL (`sum1NEON`/`sum2NEON`) + `sum2NEON` `PRFM` + chunk-outer `sumPMULL` (A53 `1.85x`/`1.87x`, `-44.5%` FEC CPU, `+41.4%` 80M/40%; SM8250 A55 `2.06x–2.49x` & OoO A77 `1.41x–1.66x`, 2 Hz battery power E2E `+35%..+102%` goodput & `-18.7%..-43.4%` total / `-17.8%..-24.8%` clean-window net `mWh/GiB`) |
| Experiment | [`experiments/fec-amd64-ssse3/`](experiments/fec-amd64-ssse3/README.md) | `cd4e0bd` (`v1.313.43`) | **Verified (Xeon E5-2697 v2, PR `#75`)** — Grouped pure-SSSE3 `sum4SSSE3`/`sum2SSSE3` (`0` VEX/EVEX) + `n < best.block` (`BenchmarkBlockRepairs` 3.33x / 2.77x / 1.55x / 1.89x, 6-rung ablation, `-38.8%` `100M/40%` FEC pprof CPU, `+14.26%` `200M/40%` goodput) |
| Experiment | [`experiments/fec-along-one/`](experiments/fec-along-one/README.md) | `cd4e0bd` (`v1.313.43`) | **Verified (EPYC 7K62 + Core i3-9100T, PR `#71`)** — Static `kernel.one` guard skipping grouped 1-dst `along.go:combine` on `sumRuns256` kernels (`2len` `-11.6%..-13.7%`, `5len` `-28.7%..-28.9%`, `10/10` wins, `0` allocs/op) |
| Experiment | [`experiments/cc-startup-bounded-spill/`](experiments/cc-startup-bounded-spill/README.md) | `cd4e0bd` (`v1.313.43`) | **Retired (non-Pareto after 768-run 16-seed audit)** — 408-run 2×2 Startup ablation falsified `cwnd_gate`; 768-run 16-seed audit across 3 Linux hosts retired `spill_only` (wins shallow `< 1×RTT` queues `47/48`, but incurs unrecovered `-0.74..-0.87 MB` `q160` Drain deficit on AVX2 `1/16` & `0/16` at 15 s, `-1.4%` schedule-anchored `evening_jump_20pct`, and `2.29%–16.45%` correlated-loss FP with `topOpen=false` lock-out) |
| Probe (`internal/fec`) | [`probes/fec/along_combine_alloc_probe_test.go`](probes/fec/README.md) | `cd4e0bd` (`v1.313.43`) | Measures `along.go:combine()` & warmed `Block.Repairs` allocations/latency, isolating `lengths()` (`8 B/op`) and `arm64` indirect `best.many(...)` (`120 B/op`) escapes |
| Probe (`internal/stream`) | [`probes/stream/haste_small_lead_probe_test.go`](probes/stream/README.md) | `cd4e0bd` (`v1.313.43`) | Verifies `v313.42+` (`d2890dc`) small-lead (`< MSS` in flight, including multiple small packets) `haste` burst trigger vs `>= MSS` suppression |

## Building `drivers/relaybench` Against Any Pinned Upstream SHA

`drivers/relaybench` is a nested Go module with zero hardcoded local `replace` directives. To build cleanly against any pinned `AFK-in-RL/tsubasa` SHA (and pinned `aborkun/netem-udp` checkout) without leaking host paths into Go build info, stage all three trees side-by-side and use **relative** `replace` directives with `GOWORK=off`:

```bash
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT

mkdir -p "$STAGE/tsubasa" "$STAGE/netem-udp" "$STAGE/driver"
git -C "$TSUBASA_REPO" archive "$UPSTREAM_SHA" | tar -x -C "$STAGE/tsubasa"
git -C "$NETEM_REPO"   archive HEAD            | tar -x -C "$STAGE/netem-udp"
cp -r drivers/relaybench/. "$STAGE/driver/"

cd "$STAGE/driver"
GOWORK=off go mod edit \
  -replace github.com/AFK-in-RL/tsubasa=../tsubasa \
  -replace github.com/aborkun/netem-udp=../netem-udp

# For v312.25+ (has relay.Config.Also):
GOWORK=off CGO_ENABLED=0 go build -mod=mod -trimpath -buildvcs=false \
  -ldflags "-s -w -X main.upstreamSHA=$UPSTREAM_SHA" \
  -o /tmp/relaybench .
GOWORK=off CGO_ENABLED=1 go test -mod=mod -race -count=1 ./...

# For v310.30 / v310.34 (no relay.Config.Also): add -tags tsubasa310
GOWORK=off CGO_ENABLED=0 go build -mod=mod -trimpath -buildvcs=false -tags tsubasa310 \
  -ldflags "-s -w -X main.upstreamSHA=$UPSTREAM_SHA -X main.buildTags=tsubasa310" \
  -o /tmp/relaybench-v310 .
GOWORK=off CGO_ENABLED=1 go test -mod=mod -tags tsubasa310 -race -count=1 ./...
```

Notes:
- Requires Go `1.27.5+` (matching upstream `v1.313.43`).
- `drivers/relaybench/go.mod` pins upstream `v1.313.43` (`cd4e0bd`) with a committed `go.sum` and zero local `replace` directives so plain `go test -race ./...` passes cleanly; staged builds against older or patched upstream SHAs (`v310.34`, `v312.25`, etc.) pass `-mod=mod` with relative `replace` directives.
- Always inspect `go version -m /tmp/relaybench` before redistributing any binary to verify zero local paths are embedded, and include `LICENSE`, `NOTICE`, and `netem-udp`'s MIT licence with distributed artifacts.

## Quick Verification & Negative Controls

1. **Positive smoke (64 KiB byte-verified download, strictly 1 JSON line):**
   ```bash
   /tmp/relaybench -workload small_dl -bytes 65536 -seed 42 -json
   ```
   Verify exit code `0`, `status == "ok"`, `bytes_verified == true`, `streams_available == true`, and echoed `seed == 42`.

2. **Negative control 1 — server `Streams` disabled (must refuse, never downgrade silently):**
   ```bash
   /tmp/relaybench -workload small_dl -bytes 65536 -streams=false -seed 42 -json
   ```
   Exits non-zero (`1`) with strictly 1 JSON line: `status == "error"`, `fail_stage == "capability"`, `streams_available == false`, `bytes_verified == false`.

3. **Negative control 2 — `v310` multipath refusal (`-tags tsubasa310` build):**
   ```bash
   /tmp/relaybench-v310 -workload bulk_dl -duration 2s -paths 2 -path-mode disjoint -seed 42 -json
   ```
   Exits non-zero (`1`) with `status == "error"`, `fail_stage == "capability"`.

4. **Negative control 3 — strict harness ingestion checks (seed mismatch & multi-line output):**
   See [`manifests/schema_v2.md`](manifests/schema_v2.md) for the exact single-line, duplicate-key, finite-number, seed-echo, `bytes_verified`, and canonical `case_hash` rejection rules enforced by orchestrators.
