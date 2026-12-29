<!-- SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0 -->

# Experiment: `fec-along-one`

Single-variable FEC dispatch experiment gating `along.go:combine` on a static `kernel.one` capability bit so kernels without a genuine 1-destination grouped sum skip multi-pass length classification and rescanning.

- **Baseline SHA**: [`cd4e0bd67906ea1d8189d64017069c6f2850f776`](baseline.sha) (`AFK-in-RL/tsubasa` `v1.313.43` + PR #66)
- **Upstream PR**: [`AFK-in-RL/tsubasa#71`](https://github.com/AFK-in-RL/tsubasa/pull/71) (`OPEN`)
- **Patch**: [`patch.diff`](patch.diff) (SHA-256 `2866045b40adda77552deb6d182e82bf2f4200e1ab01a693aae86352e7fe6dbd`, 6 files: `kernel.go`, `along.go`, `kernel_amd64.go`, `kernel_arm64.go`, `amx_arm64.go`, `fec_test.go`; `+82 / -6` LOC, `+8 / -6` non-test)
- **Cases**: [`cases.json`](cases.json) (3 datagram FEC `relaybench` cases exercising `CapAlong`)
- **Status**: Verified on two native Linux `avx2` CPUs (`AMD EPYC 7K62`, `Intel Core i3-9100T`); submitted as `AFK-in-RL/tsubasa#71`

---

## Hypothesis & Design

`along.go:combine` always produces a single destination (`len(dsts) == 1`). On `cd4e0bd`, `along.go:94` enters the grouped `lengths` + `sumBy` path whenever `best != nil && best.group > 0`.

On `amd64` `avx2` and 256-bit `gfni` (as well as `ssse3` under [`experiments/fec-amd64-ssse3/`](../fec-amd64-ssse3/README.md)), `sumRuns` dispatches to `sumRuns256`, whose guard immediately falls back to per-source `addMul` whenever `len(dsts) == 1`. Entering the grouped path therefore pays for:
- `lengths()` (`8–32 B/op, 1 allocs/op` heap allocation on stock `cd4e0bd`, or `lengths4` with `AFK-in-RL/tsubasa#67`), plus
- up to four length-filtered full scans over `src` inside `sumRuns256` (and a fifth fallback scan in `combine` when more than four distinct source lengths appear) — executing the exact same per-source `addMul` work with extra scans and non-sequential traversal.

Meanwhile, `amd64` `gfni512` (`sumInGFNI512`) and `arm64` `amx` / `neon-pmull` (`sum1`) genuinely accelerate single-destination grouped sums and should stay on the grouped `sumBy` path.

### Minimal Change (`+8 / -6` non-test LOC)

1. **Static `one bool` capability bit (`internal/fec/kernel.go`)**: mirrors existing `lone bool` (`one says sumRuns pays for a single destination as well.`).
   - `one: true` on `amd64` `gfni512`, `arm64` `amx`, and `arm64` `neon-pmull`.
   - `one: false` (zero value) on `amd64` `gfni`, `avx2`, `ssse3`, and `arm64` non-SHA-3 `neon`.
2. **Dispatch guard (`internal/fec/along.go:94`)**: change `if best != nil && best.group > 0` to `if best != nil && best.one`. Every other `.group` caller (`block.go`, `gf.go`, `fec.go`) is multi-destination or layout-related and stays unchanged.
3. **Tests & reproducible benchmark (`internal/fec/fec_test.go`)**:
   - Adds `TestCombineMatchesField` testing `uniform`, `2len`, `5len`, `empty`, and `withEmpty` inputs on non-zero `dst` across every usable kernel, plus a `testing.AllocsPerRun == 0` assertion whenever `best == nil || !best.one`.
   - Adds `BenchmarkAlongCombineMixed` (`uniform`, `2len`, `5len`, `k=32`, non-zero `dst`).

---

## Dual-CPU Measurements (Native Linux `avx2`)

Measured with `GOMAXPROCS=1`, 10 cyclic-interleaved paired rounds (`-bench='^BenchmarkAlongCombineMixed$' -benchmem -benchtime=60ms`) on two native Linux `avx2` processors (median and `[min–max]`):

### 1. `AMD EPYC 7K62 48-Core Processor` (Linux 6.1, `avx2`, Go `1.27.5`, `0.09%` steal)

| Case (`k=32`, non-zero `dst`) | `cd4e0bd` | `patch.diff` (`one`) | Delta vs `cd4e0bd` (Wins) | Delta vs `#67` (Wins) | Allocs (`before -> after`) |
|---|---:|---:|---:|---:|---|
| `BenchmarkAlongCombineMixed/uniform` (`1200 B`) | `1,692.5 [1,675–1,722] ns/op` | `1,716.0 [1,688–1,749] ns/op` | `+1.4%` (`3/10`) | `-0.3%` (`6/10`) | `8 B/1 alloc -> 0 B/0 allocs` |
| `BenchmarkAlongCombineMixed/2len` (`1200, 64 B`) | `1,147.0 [1,139–1,170] ns/op` | **`989.3 [977–1,016] ns/op`** | **`-13.7%`** (`10/10`) | **`-8.4%`** (`10/10`) | `16 B/1 alloc -> 0 B/0 allocs` |
| `BenchmarkAlongCombineMixed/5len` (`1200..64 B`) | `1,302.5 [1,298–1,330] ns/op` | **`926.5 [912–979] ns/op`** | **`-28.9%`** (`10/10`) | **`-25.2%`** (`10/10`) | `32 B/1 alloc -> 0 B/0 allocs` |
| `Sent.Repair` `5len` (`k=32` / `k=128`)* | `2,004.0` / `3,806.5 ns/op` | **`1,582.5` / `2,843.0 ns/op`** | **`-21.0%` / `-25.3%`** (`10/10`) | **`-18.0%` / `-24.5%`** (`10/10`) | `2 -> 1` allocs (`-32 B`) |

### 2. `Intel(R) Core(TM) i3-9100T CPU @ 3.10GHz` (Linux 6.14, `avx2`, Go `1.27.5`, `0.0000%` steal)

| Case (`k=32`, non-zero `dst`) | `cd4e0bd` | `patch.diff` (`one`) | Delta vs `cd4e0bd` (Wins) | Delta vs `#67` (Wins) | Allocs (`before -> after`) |
|---|---:|---:|---:|---:|---|
| `BenchmarkAlongCombineMixed/uniform` (`1200 B`) | `1,674.0 [1,655–1,782] ns/op` | **`1,634.5 [1,603–1,693] ns/op`** | `-2.4%` (`7/10`) | `-0.1%` (`5/10`) | `8 B/1 alloc -> 0 B/0 allocs` |
| `BenchmarkAlongCombineMixed/2len` (`1200, 64 B`) | `1,127.0 [1,110–1,167] ns/op` | **`995.9 [984–1,026] ns/op`** | **`-11.6%`** (`10/10`) | **`-7.5%`** (`10/10`) | `16 B/1 alloc -> 0 B/0 allocs` |
| `BenchmarkAlongCombineMixed/5len` (`1200..64 B`) | `1,309.5 [1,293–1,354] ns/op` | **`933.2 [918–1,041] ns/op`** | **`-28.7%`** (`10/10`) | **`-27.4%`** (`10/10`) | `32 B/1 alloc -> 0 B/0 allocs` |
| `Sent.Repair` `5len` (`k=32` / `k=128`)* | `2,219.5` / `4,309.0 ns/op` | **`1,833.0` / `3,349.5 ns/op`** | **`-17.4%` / `-22.3%`** (`10/10`) | **`-15.9%` / `-22.3%`** (`10/10`) | `2 -> 1` allocs (`-32 B`) |

*\*Extended 10-round paired `Along` harness (also measured `combine_k32_short32` at `-10.3%` on EPYC 7K62 and `-11.0%` on i3-9100T, `10/10` on both, and `combine_k32_u1200` at `-3.9%` / `-3.0%`). Full `8/8` `-race` packages passed on `AMD EPYC 7K62` and `8/8` `bindcheck` packages (`0` non-loopback binds) passed on `Intel Core i3-9100T`.*

---

## Honest Caveats & Interactions

1. **Synergy with [`experiments/fec-arm64-neon-pmull/`](../fec-arm64-neon-pmull/README.md) (`AFK-in-RL/tsubasa#68`)**: `fec-arm64-neon-pmull` adds `sum1NEON` (a genuine 1-destination PMULL kernel) to non-SHA-3 `arm64` `neon`. When both patches are combined, `neon` should also set `one: true` (a 1-token update) so it stays on the grouped `sum1NEON` path.
2. **Complementary with `AFK-in-RL/tsubasa#67` (`along.go:combine` zero allocs)**: `#67` remains required to eliminate temporary `lengths` allocations in `combine` for `one: true` kernels (`gfni512`, `arm64` `amx`, `arm64` `neon-pmull`, and `#68` `neon`), as well as the `arm64` `sumBy` indirect-call escape (see [`probes/fec/README.md`](../../probes/fec/README.md)).
3. **Interaction with [`experiments/fec-amd64-ssse3/`](../fec-amd64-ssse3/README.md) (`AFK-in-RL/tsubasa#75`)**: `ssse3` shares `sumRuns256` and leaves `one: false`. Combining the two has zero production-code conflicts and removes the `+9.1%..+19.9%` mixed-length `Along` `combine` rescan overhead on non-AVX2 `amd64`.
4. **Omitted drifting `Came` benchmark**: Earlier harness runs constructed `Came` benchmark inputs from timed `Sent` calls whose repair seed advanced with `b.N`, introducing subset sampling drift at `k=128`; those drifting `Came` figures are intentionally omitted from the tables above (the isolated `combine` and fixed-input `Sent.Repair` measurements are unaffected).
5. **Uniform single-length payloads**: On `BenchmarkAlongCombineMixed/uniform` (`1200 B`), the gain is zero-alloc elimination (`8 B/op, 1 allocs/op -> 0 B/op, 0 allocs/op`) rather than a large latency drop (`-2.4%` on `i3-9100T`, `+1.4%` noise on `EPYC 7K62`; `-3.0%` to `-3.9%` in `combine_k32_u1200`).

---

## How to Reproduce

```bash
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT

BASE_SHA="$(cat experiments/fec-along-one/baseline.sha)"
PATCH_SHA="$(sha256sum experiments/fec-along-one/patch.diff | awk '{print $1}')"

mkdir -p "$STAGE/tsubasa" "$STAGE/driver"
git -C "$TSUBASA_REPO" archive "$BASE_SHA" | tar -x -C "$STAGE/tsubasa"
git -C "$STAGE/tsubasa" init -q && git -C "$STAGE/tsubasa" apply "$PWD/experiments/fec-along-one/patch.diff"

# 1. Verify tests, escape analysis, and reproducible mixed-length combine benchmark:
(
  cd "$STAGE/tsubasa"
  GOWORK=off go test -race -count=1 ./internal/fec/...
  GOWORK=off go test -tags purego -count=1 ./internal/fec/...
  GOMAXPROCS=1 GOWORK=off go test -run '^$' -bench '^BenchmarkAlongCombineMixed$' -benchmem -benchtime=60ms -count=10 ./internal/fec
)

# 2. Build candidate relaybench (build baseline analogously without git apply):
cp -r drivers/relaybench/. "$STAGE/driver/"
(
  cd "$STAGE/driver"
  GOWORK=off go mod edit -replace github.com/AFK-in-RL/tsubasa=../tsubasa
  GOWORK=off CGO_ENABLED=0 go build -mod=mod -trimpath -buildvcs=false \
    -ldflags "-s -w -X main.upstreamSHA=$BASE_SHA -X main.patchSHA=$PATCH_SHA" \
    -o /tmp/relaybench-fec-along-one .
)
```

---

## Retirement Rule

Retire this experiment directory once upstream `AFK-in-RL/tsubasa` merges [`#71`](https://github.com/AFK-in-RL/tsubasa/pull/71) (or otherwise stops routing 1-destination `along.go:combine` through `sumRuns256` kernels that fall back to per-source `addMul`), while keeping the datagram FEC cases in `manifests/`.
