<!-- SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0 -->

# Experiment: `fec-arm64-neon-pmull`

Single-variable FEC kernel experiment targeting ARMv8.0-A `arm64` CPUs without `FEAT_SHA3` (`EOR3`).

- **Baseline SHA**: [`cd4e0bd67906ea1d8189d64017069c6f2850f776`](baseline.sha) (`AFK-in-RL/tsubasa` `v1.313.43` + PR #66)
- **Patch**: [`patch.diff`](patch.diff) (SHA-256 `58960ff62329631551f562df720feafda2faeb0ff9a07a159d698352be1976ac`, 4 files: `gen_sumarm64.go`, `sum_arm64.s`, `kernel_arm64.go`, `fec_test.go`, `+617 / -57` LOC)
- **Cases**: [`cases.json`](cases.json) (4 zero-drop calibrated cases + 2 CPU-ceiling cases)
- **Status**: Verified on real dual-core ARMv8.0 Cortex-A53 silicon

---

## Hypothesis

8-bit `PMULL`/`PMULL2` (`.8B -> .8H`) and `PMUL` (`.16B`) are mandatory in base ARMv8.0-A ASIMD; only the 16 epilogue `EOR3` instructions in upstream `internal/fec/sum_arm64.s` require `FEAT_SHA3`. On `arm64` CPUs without SHA-3 (such as Cortex-A53/A55/A72/A76 embedded cores and SBCs), upstream's `neon` kernel leaves `group: 0` and falls back to single-destination `mulAddNEON`, re-reading every source packet once per repair symbol and missing `solveWide`.

Adding base ARMv8.0-A multi-source PMULL sum kernels with `group: 4` and cache-hot 32-source chunking should cut `internal/fec` CPU usage by ~40% on lossy links and substantially raise CPU-bound high-loss goodput on in-order ARMv8.0 cores without changing wire format or touching `HasSHA3` kernels.

---

## ISA & Microarchitecture Design

1. **`HasSHA3` kernels byte-for-byte untouched**: `over<>`, `sum1`, and `sum2` in `internal/fec/sum_arm64.s` (lines 1..521) have zero modified or deleted lines.
2. **Generator-backed ARMv8.0-A pipelined 4-wide PMULL (`sum1NEON`, `sum2NEON`)**:
   - Reproducibly emitted by `go generate internal/fec/kernel_arm64.go` via `gen_sumarm64.go` (`sum1NEON`: 212 instructions, `sum2NEON`: 212 instructions, **0** `EOR3`/SHA-3 opcodes, **0** `R18` uses).
   - Pipelines four independent `VPMULL`/`VPMULL2` products into `V24..V27` before four `VEOR`s into accumulators, avoiding back-to-back `PMULL -> EOR` RAW stalls on in-order cores (Cortex-A53).
   - Adds one `PRFM PLDL1KEEP, [X12, X24]` prefetch per source iteration in `sum2NEON` for the next 64-byte source line (matching `sum1`'s line prefetch strategy).
   - Replaces the 16 epilogue `EOR3` instructions with standard ARMv8.0-A `VEOR`.
3. **Chunk-outer `sumPMULL` + `group: 4` on `neon`**:
   - Enables `group: 4` on the `neon` kernel so both `Block.Repairs` and `Rebuild` (`solveWide`) plus `along.go:combine` take the multi-source PMULL path.
   - Moves the `<= 32`-source chunk loop outside the `pairs := len(dsts) / 2` loop in `sumPMULL` so 4-destination calls reuse each `<= 32`-source chunk (~45 KiB for 1398 B packets) while L1d/L2-hot instead of streaming `k * n` bytes twice. For `len(dsts) < 4` or `k <= 32`, `sumPMULL` issues the exact same call sequence as baseline.
4. **Targeted boundary test**: Adds `TestBlockAndRebuildMatchField` to existing `internal/fec/fec_test.go` covering exact 64/128-byte multiples, overlap thresholds (`96`, `192`), unaligned tails (`255`), and 32-source chunk boundaries (`k = 5, 32, 33, 65`) across every usable kernel.

### Honest Caveats

- **Neoverse N1**: As noted in `kernel_arm64.go`, the Arm Neoverse N1 TRM documents half-rate 8-bit `PMULL2`. This experiment has not been measured on Neoverse N1 hardware; performance on N1 should be verified before enabling unconditionally there.
- **`HasSHA3` `sum2` prefetch**: Upstream `sum1`/`sum2` are intentionally left untouched because no Apple Silicon or Neoverse N2 machine was used to validate changes to the `HasSHA3` path.

---

## Measurements (Dual-Core ARMv8.0 Cortex-A53)

**Test platform**: MediaTek MT7981B, dual-core ARMv8.0 Cortex-A53 (`CPU part: 0xd03`, rev 4, 32 KiB L1d / 256 KiB shared L2, no `FEAT_SHA3`), Linux 5.4.224 `aarch64`, `rmem_max = 212992`, Go `1.27.5`, `GOMAXPROCS=2`, `0.00%` CPU steal.

### 1. Microbenchmarks (`internal/fec`, 5-round medians vs `cd4e0bd`)

| Benchmark | `cd4e0bd` (`neon`, `group=0`) | `patch.diff` (`sum*NEON`, `group=4`) | Speedup |
|---|---:|---:|---:|
| `RawSum k64_n1398 / R4` | 1104.4 MB/s | 2586.0 MB/s | **2.34x** |
| `RawSum k256_n1398 / R4` | 941.7 MB/s | 2481.4 MB/s | **2.64x** |
| `RawSum k512_n600 / R4` | 811.1 MB/s | 2323.8 MB/s | **2.86x** |
| `Block.Repairs 64x1398 / R4` | 266.2 us/op | 141.1 us/op | **1.89x** |
| `Block.Repairs 256x1398 / R4` | 1144.2 us/op | 593.5 us/op | **1.93x** |
| `Rebuild k64_m12_n1398` | 1103.8 us/op | 511.8 us/op | **2.16x** |
| `Rebuild k256_m4_n1398` | 1753.9 us/op | 686.3 us/op | **2.56x** |
| `Along Sent k32_dense` (`sum1NEON`) | 42.5 us/op | 27.1 us/op | **1.57x** |
| `Along Came k32_loss1` (`sum1NEON`) | 35.2 us/op | 20.7 us/op | **1.70x** |

### 2. End-to-End `relaybench` 5-Seed Paired A/B (`cases.json`, seeds `42..46`)

Static `linux/arm64` binaries (`CGO_ENABLED=0 -trimpath -buildvcs=false`), paired interleaved order (even seeds `base -> candidate`, odd seeds `candidate -> base`, 1 s cooldown). All `60/60` runs `status="ok"`, `bytes_verified=true`, `0/0` `udp_rcvbuf_errors`, `0.00%` CPU steal.

| Matrix | Case | Base GP med (Mbps) | Cand GP med (Mbps) | Paired GP Δ% (Wins) | Base UserCPU (ms/MiB) | Cand UserCPU (ms/MiB) | UserCPU Δ% (Wins) | TotalCPU Δ% (Wins) | SockDrop (B/C) |
|---|---|---:|---:|---:|---:|---:|---:|---:|---|
| 0-drop | `small_dl_clean` | 11.07 | 10.91 | -1.1% (2/5) | 238.2 | 220.2 | -7.6% (3/5) | -1.2% (4/5) | **0 / 0** |
| 0-drop | `bulk_dl_30m_0pct` | 27.12 | **27.32** | +1.0% (5/5) | 196.3 | 193.5 | -1.5% (3/5) | -1.0% (4/5) | **0 / 0** |
| 0-drop | `bulk_dl_40m_20pct` | 27.68 | 27.51 | -0.1% (2/5) | 290.8 | **250.9** | **-14.1%** (5/5) | **-7.2%** (5/5) | **0 / 0** |
| 0-drop | `bulk_dl_40m_40pct` | 19.60 | 19.56 | -0.9% (2/5) | 393.7 | **332.3** | **-14.4%** (5/5) | **-8.2%** (5/5) | **0 / 0** |
| Ceiling | `bulk_dl_60m_40pct` | 25.60 | **29.08** | **+12.7%** (5/5) | 401.2 | **309.6** | **-22.4%** (5/5) | **-15.3%** (5/5) | **374 / 0** |
| Ceiling | `bulk_dl_80m_40pct` | 25.18 | **34.73** | **+41.4%** (5/5) | 413.3 | **297.4** | **-28.0%** (5/5) | **-24.0%** (5/5) | 679 / 1167* |

*\*At `60 Mbps / 40%` loss, baseline saturates the dual-core Cortex-A53 at ~25.6 Mbps and drops 374 socket packets across 4/5 seeds; the patch reaches 29.08 Mbps with **0/0 socket drops across all 5 seeds**. At `80 Mbps / 40%` loss, baseline remains pinned at the ~25.2 Mbps CPU wall while the patch climbs to 34.73 Mbps (+41.4%) before hitting the 208 KiB loopback `rmem_max` burst limit.*

### 3. Clean Zero-Drop CPU Profile (`bulk_dl_40m_40pct`, seed `42`, `0/0` drops)

| Profile Symbol / Scope | `cd4e0bd` | `patch.diff` | Change |
|---|---:|---:|---:|
| Total `internal/fec` (`(*Conn).run` focus) | 2.20 s (29.06%) | **1.22 s (17.11%)** | **-44.5% (1.80x)** |
| Core GF(256) compute (`addMul` vs `sumRuns+addMul`) | 2.02 s (26.68%) | **1.19 s (16.69%)** | **-41.1%** |
| Encode (`Block.Repairs` cum) | 1.24 s (16.38%) | **0.70 s (9.82%)** | **-43.5% (1.77x)** |
| Decode (`fec.Rebuild` cum) | 0.94 s (12.42%) | **0.52 s (7.29%)** | **-44.7% (1.81x)** |
| Solve (`solveEach` -> `solveWide` cum) | 0.86 s (11.36%) | **0.38 s (5.33%)** | **-55.8% (2.26x)** |
| `fec.mulAddNEON` flat | 1.86 s (24.57%) | **0.04 s (0.56%)** | **-97.8%** |

---

## How to Reproduce

```bash
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT

BASE_SHA="$(cat experiments/fec-arm64-neon-pmull/baseline.sha)"
PATCH_SHA="$(sha256sum experiments/fec-arm64-neon-pmull/patch.diff | awk '{print $1}')"

mkdir -p "$STAGE/tsubasa" "$STAGE/driver"
git -C "$TSUBASA_REPO" archive "$BASE_SHA" | tar -x -C "$STAGE/tsubasa"
git -C "$STAGE/tsubasa" init -q && git -C "$STAGE/tsubasa" apply "$PWD/experiments/fec-arm64-neon-pmull/patch.diff"

# 1. Verify generator idempotency & unit tests:
(cd "$STAGE/tsubasa" && GOWORK=off go generate internal/fec/kernel_arm64.go && GOWORK=off go test -race -count=1 ./internal/fec/...)

# 2. Cross-compile candidate relaybench for linux/arm64 (build baseline analogously without git apply):
cp -r drivers/relaybench/. "$STAGE/driver/"
(
  cd "$STAGE/driver"
  GOWORK=off go mod edit -replace github.com/AFK-in-RL/tsubasa=../tsubasa
  GOWORK=off GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -mod=mod -trimpath -buildvcs=false \
    -ldflags "-s -w -X main.upstreamSHA=$BASE_SHA -X main.patchSHA=$PATCH_SHA" \
    -o /tmp/relaybench-fec-pmull-arm64 .
)
```

---

## Retirement Rule

Retire this experiment directory once upstream `AFK-in-RL/tsubasa` merges equivalent or faster non-SHA3 ARMv8.0-A multi-target FEC kernels (or restructures `internal/fec` kernel dispatch so the Cortex-A53 delta disappears), while keeping the zero-drop + CPU-ceiling scenarios covered by `manifests/v313_weak_cpu.json`.
