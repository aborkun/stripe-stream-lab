<!-- SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0 -->

# Experiment: `fec-arm64-neon-pmull`

Single-variable FEC kernel experiment targeting ARMv8.0-A `arm64` CPUs without `FEAT_SHA3` (`EOR3`).

- **Baseline SHA**: [`cd4e0bd67906ea1d8189d64017069c6f2850f776`](baseline.sha) (`AFK-in-RL/tsubasa` `v1.313.43` + PR #66)
- **Upstream PR**: [`AFK-in-RL/tsubasa#68`](https://github.com/AFK-in-RL/tsubasa/pull/68) (`OPEN`)
- **Patch**: [`patch.diff`](patch.diff) (SHA-256 `94696dcbf3d29cfbddc5ad2ec14b6b984c25c00cb46d18dc6a07641a4a68b075`, 4 files: `gen_sumarm64.go`, `sum_arm64.s` [`+418/-0`, lines 1..521 byte-for-byte untouched], `kernel_arm64.go`, `fec_test.go`; `+639 / -57` LOC)
- **Cases**: [`cases.json`](cases.json) (4 link-capped / 0-socket-drop cases + 2 high-rate stress cases)
- **Status**: Verified on dual-core ARMv8.0 Cortex-A53 and Qualcomm SM8250 (Cortex-A55 + Cortex-A77 / Prime, `HasSHA3=false`); submitted as `AFK-in-RL/tsubasa#68`

---

## Hypothesis

Base ARMv8.0-A ASIMD includes byte `PMULL`/`PMULL2` (multiplying the low or high 8 bytes of a 16-byte register into 8×16-bit carry-less products, without requiring the 64-bit `PMULL` crypto extension) and byte `PMUL`; only the 16 epilogue `EOR3` instructions in upstream `internal/fec/sum_arm64.s` require `FEAT_SHA3`. On `arm64` processors without SHA-3 (such as Cortex-A53 embedded cores and SBCs), upstream's `neon` kernel leaves `group: 0` and falls back to single-target `mulAddNEON`, re-reading every source once per repair symbol and bypassing `solveWide`.

Adding base ARMv8.0-A multi-source PMULL sum kernels with `group: 4` and chunk-outer `sumPMULL` should substantially cut `internal/fec` CPU usage on lossy links and lift throughput under heavy loss on non-SHA-3 `arm64` cores without changing wire format or touching `HasSHA3` kernels.

---

## ISA & Microarchitecture Design

1. **`HasSHA3` kernels byte-for-byte untouched**: `over<>`, `sum1`, and `sum2` in `internal/fec/sum_arm64.s` (lines 1..521) have zero modified or deleted lines.
2. **Generator-backed ARMv8.0-A pipelined 4-wide PMULL (`sum1NEON`, `sum2NEON`)**:
   - Reproducibly emitted by `go generate internal/fec/kernel_arm64.go` via `gen_sumarm64.go` (`sum1NEON`: 212 instructions, `sum2NEON`: 212 instructions, **0** `EOR3`/SHA-3 opcodes, **0** `R18` uses).
   - Pipelines four independent `VPMULL`/`VPMULL2` products into `V24..V27` before four `VEOR`s to widen the multiply-to-XOR dependency distance (verified on in-order Cortex-A53/A55 and out-of-order Cortex-A77).
   - Adds one `PRFM PLDL1KEEP` prefetch hint per source iteration in `sum2NEON` for the next 64-byte line (as a prefetch hint, its address on the final block can reach past the slice tail while all actual loads stay within bounds).
   - Replaces the 16 epilogue `EOR3` instructions with standard ARMv8.0-A `VEOR`.
3. **Chunk-outer `sumPMULL` + `group: 4` on `neon`**:
   - Sets `group: 4` on the `neon` kernel so `NewBlock` zero-copy, `Together`, `Block.Repairs`, `Rebuild` (`solveWide`), and grouped `along.go:combine` take the multi-source PMULL path.
   - Moves the `<= 32`-source chunk loop outside destination pairs in `sumPMULL` so 4-destination calls reuse each 32-source chunk (~43.7 KiB for 1398 B payloads) with a shorter reuse distance across both destination pairs. For `len(dsts) < 4` or `k <= 32`, `sumPMULL` executes the exact same call sequence as baseline.
4. **Tests & reproducible benchmark**: Adds `TestBlockAndRebuildMatchField` (exact 64/128-byte multiples, overlap boundaries `96`/`192`, unaligned tail `255`, and 32-source chunk splits `k = 5, 32, 33, 65` across every usable kernel) and `BenchmarkBlockRepairs` (`64x1398`, `256x1398`, `blk.Repairs(0, 4)`) to existing `internal/fec/fec_test.go`.

### Caveats & Scope Notes

- **Measured silicon & remaining unmeasured non-SHA-3 cores**: Verified on in-order Cortex-A53 (`0xd03`), in-order Cortex-A55 (`0x805`), and wide out-of-order Cortex-A77 (`0xd0d`, BIG & Prime). Server-class non-SHA-3 `arm64` cores such as Arm Neoverse N1 remain unmeasured; performance on Neoverse N1 should be measured before relying on `sum*NEON` there.
- **`HasSHA3` (`Apple Silicon` / `Neoverse N2`) unmeasured**: `sum1`/`sum2` assembly (lines 1..521) is byte-for-byte untouched and produces identical results, and `sum2` intentionally omits `PRFM` because no Apple Silicon or Neoverse N2 machine was measured. In `sumPMULL`, moving the `<= 32`-source chunk loop outer changes cross-pair call order for 4-destination `k > 32` `sum2` calls (each destination still processes sources in the same order), and `s1`/`s2` dispatch through local function variables (`amxFrom` still calibrates with 3 destinations).
- **Grouped-path temporary allocation on `arm64`**: Enabling `group: 4` on non-SHA-3 `arm64` routes `Block.Repairs` through `sumBy` and activates grouped `along.go:combine`. On unmodified `cd4e0bd`, this exposes a pre-existing `arm64` escape of `gf.go:sumBy`'s `[4][]byte` via `kernel_arm64.go:best.many(...)` (`96 B/op, 1 allocs/op` in `Block.Repairs` and `128 B/op, 3 allocs/op` in uniform-length `along.go:combine`; see [`probes/fec/README.md`](../../probes/fec/README.md)).

---

## Measurements

**Primary test platform (Sections 1–3)**: MediaTek MT7981B, dual-core ARMv8.0 Cortex-A53 (`CPU part: 0xd03`, rev 4, 32 KiB L1d / 256 KiB shared L2, no `FEAT_SHA3`), Linux 5.4 `aarch64`, Go `1.27.5`, `GOMAXPROCS=2`.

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

### 4. Additional Silicon Verification: Qualcomm SM8250 (Cortex-A55 + Cortex-A77, `HasSHA3=false`)

**Test platform**: Qualcomm SM8250 (Snapdragon 870, `aarch64`, Linux/Android userspace, Go `1.27.5`) — 4× in-order Cortex-A55 (`CPU part: 0x805`, CPUs 0–3, `policy0`), 3× out-of-order Cortex-A77 (`CPU part: 0xd0d`, CPUs 4–6, `policy4`), and 1× Cortex-A77 Prime (`CPU part: 0xd0d`, CPU 7, `policy7`); base ARMv8.0-A ASIMD byte `PMULL`/`PMULL2`/`PMUL` present, **no `FEAT_SHA3` (`HasSHA3=false`)**.

#### 4.1 Fixed-Clock 3-Cluster Microarchitecture Sweep (`cd4e0bd` vs `v80_unpipelined` vs `patch.diff`)

On SM8250, unmodified `cd4e0bd` selects `neon, group=0` (`hasSHA3=false, hasPMULL=true`). To isolate the value of 4-wide `VPMULL` pipelining + `sum2NEON` `PRFM` across both in-order and wide out-of-order microarchitectures, `patch.diff` was also compared against an unpipelined ARMv8.0 control (`v80_unpipelined`: upstream paired `sum1`/`sum2` with only `VEOR3 -> 2×VEOR`, `group=4`, chunk-outer `sumPMULL`, no 4-wide pipelining or `PRFM`). All three static `linux/arm64` binaries (`CGO_ENABLED=0 -trimpath -buildvcs=false`) pass `TestBlockAndRebuildMatchField` with **0 SIGILL**.

Each cluster ran a single-process 7-round cyclic sweep after a `600 ms` frequency warmup, recording `scaling_cur_freq` before and after every iteration (`< 1%` jitter across unthrottled fixed-clock samples where `f_pre == f_post`; BIG `710.4 MHz` vs PRIME `2,745.6 MHz` scales linearly `3.89x–3.97x` on a `3.865x` clock ratio):

| Cluster (Verified Fixed Clock) | Benchmark | `cd4e0bd` (`neon`, `group=0`) | `v80_unpipelined` (`group=4`, `2×VEOR`) | `patch.diff` (`group=4`, 4-wide pipelined) | `patch` vs `cd4e0bd` | `patch` vs `v80_unpipelined` |
|---|---|---:|---:|---:|---:|---:|
| **LITTLE A55** (`0x805`, `691.2 MHz`, `P=2`) | `BlockRepairs/64x1398` | `515.3 us` | `339.9 us` (`1.52x`) | **`248.2 us`** | **`2.08x` (-51.8%)** | **`1.37x` (+37.0%)** |
| **LITTLE A55** (`691.2 MHz`) | `BlockRepairs/256x1398` | `2,117.1 us` | `1,433.2 us` (`1.48x`) | **`986.3 us`** | **`2.15x` (-53.4%)** | **`1.45x` (+45.3%)** |
| **LITTLE A55** (`691.2 MHz`) | `Rebuild/64x1398 (20%)` | `2,179.7 us` | `1,274.3 us` (`1.71x`) | **`984.3 us`** | **`2.21x` (-54.8%)** | **`1.29x` (+29.5%)** |
| **LITTLE A55** (`691.2 MHz`) | `Rebuild/256x1398 (20%)` | `35,811.8 us` | `19,754.2 us` (`1.81x`) | **`14,390.4 us`** | **`2.49x` (-59.8%)** | **`1.37x` (+37.3%)** |
| **LITTLE A55** (`691.2 MHz`) | `AlongCombine/64x1398` | `164.7 us` | `97.6 us` (`1.69x`) | **`80.1 us`** | **`2.06x` (-51.4%)** | **`1.22x` (+21.8%)** |
| **BIG A77** (`0xd0d`, `710.4 MHz`, `P=2`) | `BlockRepairs/64x1398` | `122.7 us` | `77.9 us` (`1.57x`) | **`76.0 us`** | **`1.61x` (-38.1%)** | **`1.025x` (+2.5%)** |
| **BIG A77** (`710.4 MHz`) | `BlockRepairs/256x1398` | `490.9 us` | `316.2 us` (`1.55x`) | **`306.1 us`** | **`1.60x` (-37.6%)** | **`1.033x` (+3.3%)** |
| **BIG A77** (`710.4 MHz`) | `Rebuild/64x1398 (20%)` | `462.0 us` | `297.0 us` (`1.56x`) | **`292.4 us`** | **`1.58x` (-36.7%)** | **`1.016x` (+1.6%)** |
| **BIG A77** (`710.4 MHz`) | `Rebuild/256x1398 (20%)` | `7,245.5 us` | `4,514.7 us` (`1.60x`) | **`4,363.1 us`** | **`1.66x` (-39.8%)** | **`1.035x` (+3.5%)** |
| **BIG A77** (`710.4 MHz`) | `AlongCombine/64x1398` | `31.84 us` | **`21.21 us`** (`1.50x`) | `21.73 us` | **`1.47x` (-31.8%)** | `0.976x` (-2.4%) |
| **PRIME A77** (`0xd0d`, `2,745.6 MHz`, `P=1`) | `BlockRepairs/64x1398` | `31.52 us` | `20.03 us` (`1.57x`) | **`19.50 us`** | **`1.62x` (-38.1%)** | **`1.027x` (+2.7%)** |
| **PRIME A77** (`2,745.6 MHz`) | `BlockRepairs/256x1398` | `126.16 us` | `79.24 us` (`1.59x`) | **`77.20 us`** | **`1.63x` (-38.8%)** | **`1.026x` (+2.6%)** |
| **PRIME A77** (`2,745.6 MHz`) | `Rebuild/64x1398 (20%)` | `119.41 us` | `76.88 us` (`1.55x`) | `76.94 us` | **`1.55x` (-35.6%)** | `0.999x` (-0.1%) |
| **PRIME A77** (`2,745.6 MHz`) | `Rebuild/256x1398 (20%)` | `1,846.3 us` | `1,138.4 us` (`1.62x`) | **`1,109.1 us`** | **`1.66x` (-39.9%)** | **`1.026x` (+2.6%)** |
| **PRIME A77** (`2,745.6 MHz`) | `AlongCombine/64x1398` | `8.16 us` | **`5.64 us`** (`1.45x`) | `5.77 us` | **`1.41x` (-29.3%)** | `0.977x` (-2.3%) |

On in-order Cortex-A55, 4-wide `VPMULL` pipelining adds **`+21.8%` to `+45.3%`** (`1.22x–1.45x`) over `v80_unpipelined` on top of the `group=4` gain (`2.06x–2.49x` total vs `cd4e0bd`). On wide out-of-order Cortex-A77 (both BIG and Prime), `patch.diff` achieves **`1.41x–1.66x`** over `cd4e0bd` and still edges out `v80_unpipelined` by **`+1.6%` to `+3.5%`** across multi-destination `sum2NEON` repairs/rebuilds (within `-2.3%..-2.4%` on single-destination `AlongCombine/64x1398`).

#### 4.2 End-to-End `relaybench` + 2 Hz Hardware Battery Power (Paired AB/BA, `16/16` OK)

Static `linux/arm64` `drivers/relaybench` binaries (`cd4e0bd` vs `patch.diff`) were run over local loopback (`bulk_dl`, `12 s` duration, `30 ms/dir` delay, `40%` downlink / `2%` uplink loss, `100 Mbps` and `200 Mbps` caps) while discharging on the battery rail with screen off (`30.9–31.5°C`), sampling hardware battery voltage × current at ~2 Hz (`10 s` pre-idle + `12 s` active window, 2 paired AB/BA rounds `base->patch` / `patch->base`, seeds `42..43`, 8 blocks = `16/16` runs `status="ok"`, `bytes_verified=true`, `0/0` socket drops, `0/0` kernel UDP `RcvbufErrors`). Both `little` (pinned to 4× Cortex-A55 via `taskset f`) and `free` (unpinned EAS scheduler, which kept tunnel traffic predominantly on the LITTLE A55 cluster with `policy4`/`policy7` near idle `710`/`845 MHz`) were measured:

| Cluster & Scenario | 2-Round Goodput (`cd4e0bd -> patch`) | 2-Round User CPU (`ms/MiB`) | 2-Round Total CPU (`ms/MiB`) | 2-Round Unfiltered Total Energy (`mWh/GiB`) | Clean R1 Active Power (`samples[1:14]`) | Clean R1 Active Total `mWh/GiB` (`mJ/MiB`) | Clean R1 Active Net `mWh/GiB` (`mJ/MiB`) |
|---|---:|---:|---:|---:|---:|---:|---:|
| `little` `bulk_dl_100m_40pct` | `30.80 -> 45.23 Mbps` (**`+46.9%`**) | `358.8 -> 239.2` (**`-33.4%`**) | `482.1 -> 344.3` (**`-28.6%`**) | `60.76 -> 49.37` (**`-18.7%`**) | `947.1 -> 992.6 mW` (`+248 -> +294`) | `75.72 -> 52.38` (**`-30.8%`**, `266 -> 184`) | `19.85 -> 15.50` (**`-21.9%`**, `70 -> 55`) |
| `little` `bulk_dl_200m_40pct` | `30.58 -> 61.69 Mbps` (**`+101.7%`**) | `355.7 -> 189.9` (**`-46.6%`**) | `467.4 -> 265.1` (**`-43.3%`**) | `65.09 -> 36.84` (**`-43.4%`**) | `956.0 -> 1137.4 mW` (`+240 -> +421`) | `76.24 -> 42.44` (**`-44.3%`**, `268 -> 149`) | `19.13 -> 15.72` (**`-17.8%`**, `67 -> 55`) |
| `free` `bulk_dl_100m_40pct` | `29.77 -> 40.25 Mbps` (**`+35.2%`**) | `372.3 -> 265.8` (**`-28.6%`**) | `500.8 -> 389.1` (**`-22.3%`**) | `71.70 -> 47.37` (**`-33.9%`**) | `934.4 -> 976.7 mW` (`+237 -> +279`) | `79.91 -> 56.36` (**`-29.5%`**, `281 -> 198`) | `20.26 -> 16.11` (**`-20.5%`**, `71 -> 57`) |
| `free` `bulk_dl_200m_40pct` | `29.98 -> 53.42 Mbps` (**`+78.1%`**) | `364.3 -> 220.0` (**`-39.6%`**) | `479.7 -> 306.2` (**`-36.2%`**) | `70.95 -> 43.19` (**`-39.1%`**) | `971.7 -> 1045.2 mW` (`+274 -> +348`) | `75.23 -> 48.01` (**`-36.2%`**, `265 -> 169`) | `21.24 -> 15.98` (**`-24.8%`**, `75 -> 56`) |

*Power-sampling disclosures (`1 mWh/GiB = 3.515625 mJ/MiB`)*:
1. Each sysfs polling iteration took `~0.74 s`, so the last 4–5 of 20 unfiltered samples (`t = 12.5..16.2 s`) fell after the `12.0 s` transfer completed; slicing strictly to `samples[1:14]` (`t = 2.2..11.8 s`) isolates pure active draw.
2. Three of four Round-2 blocks experienced brief `~300 mW` background Wi-Fi power-save (PSM) dips (`~380 mW` vs `~700 mW` idle baseline) that distorted incremental Net Δ in Round 2 (while `patch.diff` still won **8/8 blocks** on unfiltered Total `mWh/GiB`). Both the unfiltered 2-round AB+BA averages (`-18.7%` to `-43.4%` Total `mWh/GiB`) and the four clean steady-idle Round-1 active-window measurements (`-29.5%` to `-44.3%` Total `mWh/GiB`, `-17.8%` to `-24.8%` Net `mWh/GiB`) agree cleanly: although pushing `1.4x–2.1x` higher goodput raises instantaneous active draw modestly, total and incremental energy per GiB drop substantially across every case.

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
