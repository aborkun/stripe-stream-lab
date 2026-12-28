<!-- SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0 -->

# Experiment: `fec-arm64-neon-pmull`

Single-variable FEC kernel experiment targeting ARMv8.0-A `arm64` CPUs without `FEAT_SHA3` (`EOR3`).

- **Baseline SHA**: [`cd4e0bd67906ea1d8189d64017069c6f2850f776`](baseline.sha) (`AFK-in-RL/tsubasa` `v1.313.43` + PR #66)
- **Patch**: [`patch.diff`](patch.diff) (SHA-256 `94696dcbf3d29cfbddc5ad2ec14b6b984c25c00cb46d18dc6a07641a4a68b075`, 4 files: `gen_sumarm64.go`, `sum_arm64.s` [`+418/-0`, lines 1..521 byte-for-byte untouched], `kernel_arm64.go`, `fec_test.go`; `+639 / -57` LOC)
- **Cases**: [`cases.json`](cases.json) (4 link-capped / 0-socket-drop cases + 2 high-rate stress cases)
- **Status**: Verified on dual-core ARMv8.0 Cortex-A53 silicon

---

## Hypothesis

Base ARMv8.0-A ASIMD includes byte `PMULL`/`PMULL2` (multiplying the low or high 8 bytes of a 16-byte register into 8×16-bit carry-less products, without requiring the 64-bit `PMULL` crypto extension) and byte `PMUL`; only the 16 epilogue `EOR3` instructions in upstream `internal/fec/sum_arm64.s` require `FEAT_SHA3`. On `arm64` processors without SHA-3 (such as Cortex-A53 embedded cores and SBCs), upstream's `neon` kernel leaves `group: 0` and falls back to single-target `mulAddNEON`, re-reading every source once per repair symbol and bypassing `solveWide`.

Adding base ARMv8.0-A multi-source PMULL sum kernels with `group: 4` and chunk-outer `sumPMULL` should substantially cut `internal/fec` CPU usage on lossy links and lift throughput under heavy loss on non-SHA-3 `arm64` cores without changing wire format or touching `HasSHA3` kernels.

---

## ISA & Microarchitecture Design

1. **`HasSHA3` kernels byte-for-byte untouched**: `over<>`, `sum1`, and `sum2` in `internal/fec/sum_arm64.s` (lines 1..521) have zero modified or deleted lines.
2. **Generator-backed ARMv8.0-A pipelined 4-wide PMULL (`sum1NEON`, `sum2NEON`)**:
   - Reproducibly emitted by `go generate internal/fec/kernel_arm64.go` via `gen_sumarm64.go` (`sum1NEON`: 212 instructions, `sum2NEON`: 212 instructions, **0** `EOR3`/SHA-3 opcodes, **0** `R18` uses).
   - Pipelines four independent `VPMULL`/`VPMULL2` products into `V24..V27` before four `VEOR`s to widen the multiply-to-XOR dependency distance (measured on Cortex-A53).
   - Adds one `PRFM PLDL1KEEP` prefetch hint per source iteration in `sum2NEON` for the next 64-byte line (as a prefetch hint, its address on the final block can reach past the slice tail while all actual loads stay within bounds).
   - Replaces the 16 epilogue `EOR3` instructions with standard ARMv8.0-A `VEOR`.
3. **Chunk-outer `sumPMULL` + `group: 4` on `neon`**:
   - Sets `group: 4` on the `neon` kernel so `NewBlock` zero-copy, `Together`, `Block.Repairs`, `Rebuild` (`solveWide`), and grouped `along.go:combine` take the multi-source PMULL path.
   - Moves the `<= 32`-source chunk loop outside destination pairs in `sumPMULL` so 4-destination calls reuse each 32-source chunk (~43.7 KiB for 1398 B payloads) with a shorter reuse distance across both destination pairs. For `len(dsts) < 4` or `k <= 32`, `sumPMULL` executes the exact same call sequence as baseline.
4. **Tests & reproducible benchmark**: Adds `TestBlockAndRebuildMatchField` (exact 64/128-byte multiples, overlap boundaries `96`/`192`, unaligned tail `255`, and 32-source chunk splits `k = 5, 32, 33, 65` across every usable kernel) and `BenchmarkBlockRepairs` (`64x1398`, `256x1398`, `blk.Repairs(0, 4)`) to existing `internal/fec/fec_test.go`.

### Caveats & Scope Notes

- **Only measured on Cortex-A53**: Other non-SHA-3 `arm64` cores — including Arm Neoverse N1 — have not been measured; performance on N1 should be measured before relying on `sum*NEON` there.
- **`HasSHA3` (`Apple Silicon` / `Neoverse N2`) unmeasured**: `sum1`/`sum2` assembly (lines 1..521) is byte-for-byte untouched and produces identical results, and `sum2` intentionally omits `PRFM` because no Apple Silicon or Neoverse N2 machine was measured. In `sumPMULL`, moving the `<= 32`-source chunk loop outer changes cross-pair call order for 4-destination `k > 32` `sum2` calls (each destination still processes sources in the same order), and `s1`/`s2` dispatch through local function variables (`amxFrom` still calibrates with 3 destinations).
- **Grouped-path temporary allocation on `arm64`**: Enabling `group: 4` on non-SHA-3 `arm64` routes `Block.Repairs` through `sumBy` and activates grouped `along.go:combine`. On unmodified `cd4e0bd`, this exposes a pre-existing `arm64` escape of `gf.go:sumBy`'s `[4][]byte` via `kernel_arm64.go:best.many(...)` (`96 B/op, 1 allocs/op` in `Block.Repairs` and `128 B/op, 3 allocs/op` in uniform-length `along.go:combine`; see [`probes/fec/README.md`](../../probes/fec/README.md)).

---

## Measurements (Dual-Core ARMv8.0 Cortex-A53)

**Test platform**: MediaTek MT7981B, dual-core ARMv8.0 Cortex-A53 (`CPU part: 0xd03`, rev 4, 32 KiB L1d / 256 KiB shared L2, no `FEAT_SHA3`), Linux 5.4 `aarch64`, Go `1.27.5`, `GOMAXPROCS=2`.

### 1. Reproducible Microbenchmark (`BenchmarkBlockRepairs`)

`go test -run '^$' -bench '^BenchmarkBlockRepairs$' -benchmem -count=5 ./internal/fec` (5-round medians, unmodified `cd4e0bd` + `BenchmarkBlockRepairs` vs `patch.diff`):

| Benchmark | `cd4e0bd` (`neon`, `group=0`) | `patch.diff` (`sum2NEON`, `group=4`) | Speedup |
|---|---:|---:|---:|
| `BenchmarkBlockRepairs/64x1398` | `265.5 us/op [265.1–268.0]` (`0 B/op, 0 allocs/op`) | `143.3 us/op [140.0–146.0]` (`96 B/op, 1 allocs/op`*) | **1.85x** (-46.0%) |
| `BenchmarkBlockRepairs/256x1398` | `1121.3 us/op [1116.5–1138.4]` (`0 B/op, 0 allocs/op`) | `599.6 us/op [587.6–607.7]` (`96 B/op, 1 allocs/op`*) | **1.87x** (-46.5%) |

*\*See Caveats above (`gf.go:sumBy` `[4][]byte` escape via `kernel_arm64.go:best.many(...)` on `arm64`; tracked separately in [`probes/fec/along_combine_alloc_probe_test.go`](../../probes/fec/along_combine_alloc_probe_test.go)).*

### 2. End-to-End `relaybench` 5-Seed Paired A/B (`cases.json`, seeds `42..46`)

Single-process loopback UDP relay tunnel with both endpoints and a rate/loss shaper (`30 ms/dir` delay on bulk cases, `80 ms` queue, rate-limit before loss, `2%` uplink loss on lossy cases, `6 s` bulk download, static `linux/arm64` `CGO_ENABLED=0 -trimpath -buildvcs=false`, `GOMAXPROCS=2`, 5 paired interleaved seeds `42..46`). Goodput and User CPU columns are 5-seed medians; `%` deltas are the median of per-seed `(candidate/base - 1)`; socket drops (simulator receive-side drop count) are summed across the 5 seeds. All `60/60` runs completed `status="ok"` with `bytes_verified=true`.

| Case | Goodput (`cd4e0bd` -> patch) | Paired GP Δ% (Wins) | User CPU / MiB (`cd4e0bd` -> patch) | User CPU Δ% (Wins) | Total CPU Δ% (Wins) | Socket drops (sum) |
|---|---:|---:|---:|---:|---:|---:|
| `small_dl_clean` | 11.07 -> 10.91 Mbps | -1.1% (2/5) | 238.2 -> 220.2 ms/MiB | -7.6% (3/5) | -1.2% (4/5) | 0 -> 0 |
| `bulk_dl_30m_0pct` | 27.12 -> 27.32 Mbps | +1.0% (5/5) | 196.3 -> 193.5 ms/MiB | -1.5% (3/5) | -1.0% (4/5) | 0 -> 0 |
| `bulk_dl_40m_20pct` | 27.68 -> 27.51 Mbps (link-capped) | -0.1% (2/5) | 290.8 -> 250.9 ms/MiB | **-14.1%** (5/5) | **-7.2%** (5/5) | 0 -> 0 |
| `bulk_dl_40m_40pct` | 19.60 -> 19.56 Mbps (link-capped) | -0.9% (2/5) | 393.7 -> 332.3 ms/MiB | **-14.4%** (5/5) | **-8.2%** (5/5) | 0 -> 0 |
| `bulk_dl_60m_40pct` (stress) | 25.60 -> **29.08 Mbps** | **+12.7%** (5/5) | 401.2 -> 309.6 ms/MiB | **-22.4%** (5/5) | **-15.3%** (5/5) | **374 -> 0** |
| `bulk_dl_80m_40pct` (stress) | 25.18 -> **34.73 Mbps** | **+41.4%** (5/5) | 413.3 -> 297.4 ms/MiB | **-28.0%** (5/5) | **-24.0%** (5/5) | 679 -> 1167* |

*\*Note: `40 Mbps` scenarios have `0 -> 0` socket drops (configured injected loss and shaper queue drops still occur). At `80 Mbps / 40%` stress, queue drops also rose `0 -> 778` alongside socket drops `679 -> 1167` as throughput climbed from ~25 to ~35 Mbps.*

### 3. CPU Profile (`bulk_dl_40m_40pct`, seed `42`, `0/0` socket drops)

| Profile Symbol / Scope | `cd4e0bd` | `patch.diff` | Change |
|---|---:|---:|---:|
| Deduplicated `internal/fec` samples | 2.20 / 7.57 s (29.1%) | **1.22 / 7.13 s (17.1%)** | **-44.5%** |
| Encode (`Block.Repairs` cum) | 1.24 s | **0.70 s** | **-43.5%** |
| Decode (`fec.Rebuild` cum) | 0.94 s | **0.52 s** | **-44.7%** |
| Solve (`solveEach` -> `solveWide`, within `Rebuild`) | 0.86 s | **0.38 s** | **-55.8%** |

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

# 1. Verify generator idempotency, unit tests, and reproducible microbenchmark:
(cd "$STAGE/tsubasa" && GOWORK=off go generate internal/fec/kernel_arm64.go && GOWORK=off go test -race -count=1 ./internal/fec/...)
(cd "$STAGE/tsubasa" && GOWORK=off go test -run '^$' -bench '^BenchmarkBlockRepairs$' -benchmem -count=5 ./internal/fec)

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

Retire this experiment directory once upstream `AFK-in-RL/tsubasa` merges equivalent or faster non-SHA-3 ARMv8.0-A multi-target FEC kernels (or restructures `internal/fec` kernel dispatch so the Cortex-A53 delta disappears), while keeping the link-capped + stress scenarios covered by `manifests/v313_weak_cpu.json`.
