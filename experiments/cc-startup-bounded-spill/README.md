<!-- SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0 -->

# Experiment: `cc-startup-bounded-spill`

Single-variable congestion-control experiment testing bounded-buffer Startup exit (`spilled()` in `internal/cc/rate.go`) isolated via a 408-run 2×2 factorial ablation on `cd4e0bd`.

- **Status**: **Lab experiment / held from upstream PR**
- **Baseline SHA**: [`cd4e0bd67906ea1d8189d64017069c6f2850f776`](baseline.sha) (`AFK-in-RL/tsubasa` `v1.313.43` + PR #66)
- **Patch**: [`patch.diff`](patch.diff) (`spill_only` arm only; SHA-256 `69eb4070e58d7c4131ab048ec0fc27a324e91dcb057daf773df0307f2b70f836`, `+22 / -1` = `+21` net LOC in `internal/cc/rate.go`)
- **Cases**: [`cases.json`](cases.json) (11 scenarios: 9 primary 5–6 s cases + 2 15 s steady-state checks)

---

## Hypothesis & 2×2 Ablation Design

On paths with a bounded FIFO buffer shorter than half a round trip (e.g., `40 ms` or `80 ms` queue on a `100 ms` RTT link), upstream `checkOverfull()` requires `grew > t/2` across a Startup round. Once the buffer fills and begins dropping tail packets, queuing delay is clamped at the buffer horizon (`< t/2`), so Startup stays past capacity for extra rounds until plateau counters expire, generating avoidable tail drops and FEC repair amplification.

Two candidate mechanisms were tested in a full 2×2 factorial ablation (4 arms × 11 scenarios across two distinct hardware profiles, **408 isolated runs total**):

1. **`spill_only` (retained in [`patch.diff`](patch.diff), `+21` net LOC)**: Extends `checkOverfull()` to also exit Startup when `b.qRound > b.aQueue() && grew > 0 && b.fullBwRounds > 0 && b.spilled()`, where `spilled()` checks via `moreThan(n1, k1, n2, k2) < LossAlarm` that the just-ended round lost markedly more packets than the previous round.
2. **`cwnd_gate_only` (FALSIFIED & REJECTED — NOT in `patch.diff`)**: Gates Startup's `(trip - minRTT)` self-queue cwnd expansion in `out()` when `qGrew > aQueue()`.
3. **`both` (FALSIFIED & REJECTED)**: Both mechanisms combined.
4. **`base`**: Unmodified `cd4e0bd`.

---

## Key Finding 1: Falsification of `cwnd_gate` (`cwnd_gate_only` & `both`)

Direct trigger instrumentation (`TRIG_ORIG`, `TRIG_SPILL`, `TRIG_GATE`) on `cd4e0bd` proved that `cwnd_gate` fires **falsely** in two high-risk regimes and fails to solve the bounded-buffer overshoot on its own:

1. **False triggers on zero-loss policers (`policer_100m_0pct`)**: On a `1 vCPU Xeon E5-2697 v2` (SSSE3), single-core scheduling jitter under bursty policer drops produced `qGrew = 16.6–16.8 ms > aQueue = 15.1 ms`, firing `TRIG_GATE` (`10` times on seed 42, `2` times on seed 43; `TRIG_SPILL = 0`) and stripping Startup's window right at the policer knee. Result on `policer_100m_0pct`: **`both` regressed `-7.91%` (1/5 wins)**, queue/policer drops jumped `+26.8%`, and `WireOH` worsened `1.381 -> 1.493`.
2. **Severe tail collapse on evening delay jumps (`evening_jump_20pct`)**: When the `+165 ms` scheduled delay step pushed `qGrew` to `48.1 ms > aQueue`, `TRIG_GATE` fired and stripped Startup's cross-traffic queue cushion. On `1 vCPU Xeon E5-2697 v2`, `cwnd_gate_only` collapsed on seed 43 to **`40.81 Mbps`** (vs `83.26 Mbps` baseline), and instrumented runs reproduced a `60.34 Mbps` collapse on seed 42.
3. **Interactive regression under `both`**: On Host B (fast x86_64 GFNI loopback), `both` regressed `bulk_plus_short` **`-3.92%` (2/5)** while `spill_only` gained **`+0.79%` (4/5)** and reduced Short P99 latency from `260.9 ms` to `163.3 ms`.
4. **Weak bounded-buffer fix alone**: Without `spilled()`, `cwnd_gate_only` barely touched the primary 1 vCPU bounded-buffer drops (`sym_100m_50_50`: `+1.61%`, `qdrop -5.4%`; `q40_100m`: `+2.65%`, `qdrop +7.3%`).

`cwnd_gate` is therefore retired and excluded from `patch.diff`.

---

## Key Finding 2: `spill_only` Measurements Across Both Hosts (408 Runs)

**Methodology**: All 4 arms were built against `cd4e0bd` (`CGO_ENABLED=0`, `GOWORK=off`, Go `1.27.5`), run in rotated interleaved per-seed order (`seeds 42..46` for the 9 primary cases, `seeds 42..44` for the 2 15 s steady-state cases), with `GOMAXPROCS=1` explicitly verified via `GODEBUG=schedtrace=500` on both hosts (`net.core.rmem_max >= 2 MiB`, ensuring `14fe23b` `readInTime()` never bumped `GOMAXPROCS` from 1 to 2).

- **Host A (clean primary signal)**: `1 vCPU Intel Xeon E5-2697 v2 @ 2.70 GHz` (SSSE3, Linux 6.1, `rmem_max = 16 MiB`, `GOMAXPROCS=1`) — **204/204 OK**, `0` kernel UDP `RcvbufErrors`, `0` `SndbufErrors`, `0` emulator `sock_drop`.
- **Host B (secondary fast-CPU loopback)**: `x86_64` host with `GFNI` (Linux loopback, `rmem_max = 4 MiB`, `GOMAXPROCS=1`) — **204/204 OK**, `0` emulator `sock_drop`; 4/180 runs in the 6 s matrix (none in `spill_only`) saw kernel `udp_rcvbuf_errors > 0`, and host-wide `/proc/net/snmp` showed background loopback `SndbufErrors`.

### Host A — `1 vCPU Xeon E5-2697 v2` (SSSE3, 204/204 Clean Runs)

| Scenario | `base` GP med [min–max] | `spill_only` GP med [min–max] | `spill_only` Paired Δ% (Wins) | `spill_only` `qdrop` Δ% | `cwnd_gate_only` Δ% (Wins) | `both` Δ% (Wins) |
|---|---:|---:|---:|---:|---:|---:|
| `sym_100m_50_50` (6 s) | 77.08 [74.48–81.72] | **83.11** [80.34–83.61] | **+7.86% (5/5)** | **-58.6%** | +1.61% (3/5) | +7.78% (4/5) |
| `q40_100m` (6 s) | 75.43 [71.49–78.01] | **80.80** [76.79–82.43] | **+6.43% (4/5)** | **-46.6%** | +2.65% (4/5) | +8.21% (5/5) |
| `q160_100m` (6 s) | 82.23 [81.82–83.81] | **84.65** [84.36–84.98] | **+2.59% (5/5)** | **-83.7%** | +1.28% (4/5) | +2.35% (5/5) |
| `rtt40_100m` (6 s) | 90.23 [87.72–91.56] | 89.61 [75.46–90.28] | +0.06% (3/5) | **+102.3%** | +1.71% (5/5) | +0.73% (4/5) |
| `bulk_dl_200m_20pct` (6 s) | 123.89 [118.58–125.92] | 125.13 [122.15–126.04] | +1.01% (3/5) | -36.1% | +0.77% (5/5) | +0.74% (5/5) |
| `policer_100m_0pct` (6 s) | 68.47 [64.69–81.30] | 75.75 [66.41–79.65] | -1.43% (2/5)* | +11.1%* | -1.31% (2/5) | **-7.91% (1/5)** |
| `policer_100m_20pct` (6 s) | 67.20 [58.90–67.38] | 65.97 [64.22–66.42] | -1.99% (1/5)* | +14.4%* | -0.88% (2/5) | -1.71% (1/5) |
| `bulk_plus_short` (5 s) | 86.93 [85.78–87.77] | 86.23 [80.66–88.16] | -0.22% (2/5) | -60.7% | +0.62% (3/5) | +0.76% (3/5) |
| `evening_jump_20pct` (6 s) | 85.67 [79.56–88.20] | 83.44 [81.33–86.63] | +1.12% (3/5) | 0 -> 0 | +1.60% (3/5, min **40.81**) | +2.41% (4/5) |
| `sym_100m_15s` (15 s) | 87.78 [86.23–88.60] | **89.98** [89.79–89.99] | **+2.29% (3/3)** | **-59.1%** | +1.34% (2/3) | +2.75% (3/3) |
| `q160_100m_15s` (15 s) | 89.71 [89.70–89.85] | **90.48** [89.72–90.68] | **+0.87% (2/3)** | **-84.5%** | +0.60% (2/3) | +0.89% (2/3) |

### Host B — Fast `x86_64` (`GFNI`, Secondary Loopback Host, 204 Runs)

| Scenario | `base` GP med [min–max] | `spill_only` GP med [min–max] | `spill_only` Paired Δ% (Wins) | `spill_only` `qdrop` Δ% | `cwnd_gate_only` Δ% (Wins) | `both` Δ% (Wins) |
|---|---:|---:|---:|---:|---:|---:|
| `sym_100m_50_50` (6 s) | 86.02 [75.04–86.78] | **86.23** [80.95–87.15] | **+0.44% (4/5)** | -41.7% | -0.53% (2/5) | -0.74% (1/5) |
| `q40_100m` (6 s) | 83.35 [71.09–85.06] | **86.10** [73.90–86.44] | **+3.30% (5/5)** | -27.8% | +1.59% (3/5) | +0.81% (3/5) |
| `q160_100m` (6 s) | **86.70** [78.77–86.92] | 85.01 [80.53–85.95] | **-1.10% (1/5)** | -54.3% | -0.96% (2/5) | **-1.97% (0/5)** |
| `rtt40_100m` (6 s) | 92.32 [91.71–92.84] | **92.47** [92.17–92.79] | **+0.45% (4/5)** | -68.3% | +0.27% (3/5) | +0.34% (3/5) |
| `bulk_dl_200m_20pct` (6 s) | 130.55 [113.92–137.53] | 133.72 [123.69–136.76] | +0.22% (3/5) | -7.8% | -0.43% (2/5) | -0.06% (2/5) |
| `policer_100m_0pct` (6 s) | 87.65 [85.29–90.24] | 87.03 [72.96–90.51] | -3.55% (1/5)* | +8.6%* | -1.26% (1/5) | -0.67% (2/5) |
| `policer_100m_20pct` (6 s) | 69.09 [66.07–70.20] | 68.34 [63.72–70.00] | +0.23% (3/5)* | +17.0%* | -1.24% (2/5) | -1.27% (2/5) |
| `bulk_plus_short` (5 s) | 87.70 [84.73–88.14] | **88.76** [60.10–89.36] | **+0.79% (4/5)** (P99 `163.3 ms`) | -65.4% | +0.73% (3/5) | **-3.92% (2/5)** |
| `evening_jump_20pct` (6 s) | 94.97 [78.10–98.56] | 89.89 [79.74–95.27] | **-3.52% (1/5)** | -65.5% | -2.73% (2/5) | -1.03% (2/5) |
| `sym_100m_15s` (15 s) | 90.68 [86.40–91.77] | 90.28 [90.04–91.80] | +0.04% (2/3) | -37.7% | +0.52% (2/3) | +0.29% (2/3) |
| `q160_100m_15s` (15 s) | 88.85 [86.85–91.05] | **91.15** [91.11–91.22] | **+2.54% (3/3)** | -62.1% | +2.66% (3/3) | +0.16% (2/3) |

*\*Instrumentation confirmed `TRIG_SPILL = 0` on every `policer_100m_0pct` and `policer_100m_20pct` run on both hosts (`qRound` stays below `aQueue`). Swings on policers reflect baseline `rate.go` PRNG and bimodal policer-knee variance on a 5-seed sample, not a differing code path.*

### Correlated Burst-Loss Audit (`down-loss-corr = 0.70`, 3 Seeds on Host B)

- `bulk_200m_20pct_corr70`: `base = 131.70 [112.80–132.98] Mbps` vs `spill_only = 130.79 [128.73–133.54] Mbps` (`qdrop 1,326 -> 955`), **`0` false `TRIG_SPILL`** across all 3 seeds (whereas `TRIG_GATE` fired 84–152 times/seed).
- `evening_jump_corr70`: `base = 89.86 [89.49–92.81] Mbps` (`qdrop 1,894`) vs `spill_only = 92.93 [87.39–93.73] Mbps` (`+3.4%`, `qdrop 149`); `TRIG_SPILL` fired only when the sender genuinely reached `160–163 Mbps` and spilled the 160 ms buffer.

---

## Honest Edges & Why This Experiment Is Held From Upstream PR

`spill_only` is **not** proposed as an upstream PR yet because three concrete edges remain open:

1. **6 s deep-queue fast-CPU transient (`q160_100m` `-1.10%`, 1/5 on Host B)**: Exiting Startup one round earlier enters `Drain` with a smaller flight and leaves a brief ~50 ms pipe underfill (`qdrop -54.3%`, `WireOH 1.125 -> 1.092`). The deficit reverses completely over 15 s (`+2.54%`, 3/3 on Host B) and does not occur on 6 s Host A (`+2.59%`, 5/5), but a short-lived deep-buffer regression on fast CPUs is real.
2. **Low-RTT deep-ratio outlier (`rtt40_100m` on Host A)**: With `RTT = 40 ms` and `q = 80 ms = 2×RTT`, `spill_only` was flat (`+0.06%` median, 3/5) with one low seed (`75.46 Mbps`) and median `qdrop` rising `308 -> 623` (`+102.3%`, even though Host B dropped `qdrop` `-68.3%`).
3. **Schedule-phase sensitivity on `evening_jump_20pct` (Host B `-3.52%`, 1/5 vs Host A `+1.12%`, 3/5)**: The 408-run sweep ran on an earlier `relaybench` build before post-handshake `ResetScheduleClock()` existed, so `600ms:down-delay=220ms` drifted relative to `handshake_ms` (`115–132 ms`).
4. **Unverified `v313` interactions & rounding detail**: Before reconsidering upstream submission, `spill_only` needs (a) 10–16 seed re-verification using `drivers/relaybench` v2.1 (`ResetScheduleClock()`), (b) co-existence testing under `bidi_bulk` and unpaced `datagram` (`beside.go`), and (c) evaluation of `bytes/mss` packet-count rounding in `spilled()` under mixed small + large packet workloads.

---

## How to Reproduce

```bash
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT

BASE_SHA="$(cat experiments/cc-startup-bounded-spill/baseline.sha)"
PATCH_SHA="$(sha256sum experiments/cc-startup-bounded-spill/patch.diff | awk '{print $1}')"

mkdir -p "$STAGE/tsubasa" "$STAGE/driver"
git -C "$TSUBASA_REPO" archive "$BASE_SHA" | tar -x -C "$STAGE/tsubasa"
git -C "$STAGE/tsubasa" init -q && git -C "$STAGE/tsubasa" apply "$PWD/experiments/cc-startup-bounded-spill/patch.diff"

(cd "$STAGE/tsubasa" && GOWORK=off go test -race -count=1 ./internal/cc/... ./internal/stream/...)

cp -r drivers/relaybench/. "$STAGE/driver/"
(
  cd "$STAGE/driver"
  GOWORK=off go mod edit -replace github.com/AFK-in-RL/tsubasa=../tsubasa
  GOWORK=off CGO_ENABLED=0 go build -mod=mod -trimpath -buildvcs=false \
    -ldflags "-s -w -X main.upstreamSHA=$BASE_SHA -X main.patchSHA=$PATCH_SHA" \
    -o /tmp/relaybench-cc-spill .
)
```

---

## Retirement Rule

Retire this experiment directory if (a) upstream `AFK-in-RL/tsubasa` changes Startup exit semantics so bounded-buffer overshoot on `sym_100m_50_50` / `q40_100m` disappears, or (b) 10–16 seed `ResetScheduleClock()`-anchored re-runs confirm the `q160_100m` / `rtt40_100m` / `evening_jump_20pct` trade-offs cannot be resolved cleanly without complexity disproportionate to the gain.
