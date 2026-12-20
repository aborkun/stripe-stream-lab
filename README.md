# stripe-stream-lab

A non-turnkey transport and erasure-coding performance laboratory derived from [`AFK-in-RL/tsubasa`](https://github.com/AFK-in-RL/tsubasa) `v1.0.0-rc.3` (`de0620b`).

> **Scope & License:** This repository contains **only** the `fec/` erasure-coding package (dense GF(256) RLNC + `Hybrid12` pre-coded sparse-XOR/GF(256) codec), the `stream/` reliable stream & BBR congestion-control engine, and the `cmd/bench/` weak-network benchmark harness (using [`aborkun/netem-udp`](https://github.com/aborkun/netem-udp)). It is **not** a turnkey tunnel or proxy — there is no TUN interface, no proxy CLI, and no encryption, obfuscation, or traffic mimicry. Licensed under [`PolyForm-Noncommercial-1.0.0`](LICENSE), matching upstream `AFK-in-RL/tsubasa`.

---

## Zero-Drift Head-to-Head (`stock rc.3` `1681854` vs `HEAD` `de2459c`)

To eliminate cross-commit baseline drift and single-seed variance, every row below compares **unmodified `stock rc.3` (`1681854`)** directly against **`HEAD` (`de2459c`)** on the same machine, in the same session, through the **exact same `cmd/bench` harness** (`simLink`, `netem-udp`, auto BDP windows, `110 ms` base RTT, `1300 B` MTU, `TailRepair=true`, `2 s` warmup / `6 s` measurement, both client and server in one process via `getrusage(RUSAGE_SELF)`). Values are **5-seed medians `[min–max]`** across rotated interleaved seeds `42..46`.

- **`sim -drop-first` rows run purely in-memory (`simLink`) — zero OS UDP sockets and zero `sendmmsg` batching.**
- **Real OS `udp` rows explicitly hold `-sendmmsg=false` on both `rc.3` and `HEAD`, then report `-sendmmsg=true` separately** so FEC/stream gains are never conflated with I/O batching.

### 1. In-Memory `sim -drop-first` (Pure FEC + Stream Gains, Zero I/O Batching)

| Hardware & Config | Link (110 ms RTT) | Stock `rc.3` (`1681854`) Med `[Min–Max]` (CPU/MiB) | **`HEAD` (`auto`)** Med `[Min–Max]` (CPU/MiB) | Zero-Drift Gain (5-Seed Med) |
|---|---|---:|---:|---|
| **Intel Xeon E5-2697 v2** (1 vCPU, Ivy Bridge, AVX1, no AVX2; sync N=256) | `100M / 20%` (`q100`) | 10.48 `[8.47–15.44]` (`476.1`) | **92.81 `[90.70–94.08]` (`22.88`)** | **8.85×** goodput, **20.8×** less CPU/MiB, 0 PTO |
| **Intel Xeon E5-2697 v2** (1 vCPU, Ivy Bridge; sync N=256) | `200M / 20%` (`q100`) | 9.56 `[8.33–15.31]` (`424.5`) | **183.87 `[180.55–190.58]` (`19.92`)** | **19.2×** goodput, **21.3×** less CPU/MiB, 0 PTO |
| **Intel Xeon E5-2697 v2** (1 vCPU, Ivy Bridge; sync N=256) | `500M / 40%` (`q100`) | 92.41 `[42.6–105.5]` (`69.9`, `HEAD half`)* | **426.17 `[387.07–459.68]` (`13.81`)** | **4.61×** vs `half`, **5.06×** less CPU/MiB, 0 PTO |
| **ARMv8 Cortex-A53** (2 cores, NEON; default sync N=256) | `100M / 20%` (`q100`) | 21.88 `[20.88–23.18]` (`431.5`) | **92.93 `[91.09–94.82]` (`65.64`)** | **4.25×** goodput, **6.57×** less CPU/MiB, 0 PTO |
| **ARMv8 Cortex-A53** (2 cores, NEON; default sync N=256) | `100M / 40%` (`q100`) | 13.38 `[12.87–13.96]` (`702.7`) | **91.89 `[90.46–92.44]` (`87.05`)** | **6.87×** goodput, **8.07×** less CPU/MiB, 0 PTO |
| **ARMv8 Cortex-A53** (2 cores, NEON; default sync N=256) | `200M / 40%` (`q100`) | 21.09 `[20.68–23.59]` (`400.4`, `HEAD half`)* | **182.79 `[181.40–184.40]` (`73.80`)** | **8.67×** vs `half`, **5.43×** less CPU/MiB, 0 PTO |
| **AMD EPYC 7K62** (2 vCPU, AVX2; `rc.3` sync vs `HEAD` w2) | `500M / 40%` (`q100`) | 58.35 `[43.76–60.92]` (`162.7`) | **453.98 `[433.36–458.75]` (`6.36`)** | **7.78×** goodput, **25.6×** less CPU/MiB, 0 PTO |
| **AMD EPYC 7K62** (2 vCPU, AVX2; `rc.3` sync vs `HEAD` w2) | `1000M / 20%` (`q250`) | 167.75 `[141.56–173.74]` (`67.7`) | **947.85 `[927.29–986.08]` (`4.26`)** | **5.65×** goodput, **15.9×** less CPU/MiB, 0 PTO |
| **AMD EPYC 7K62** (2 vCPU, AVX2; `rc.3` sync vs `HEAD` w2) | `1000M / 40%` (`q250`) | 59.20 `[58.77–61.77]` (`162.8`) | **942.42 `[919.56–980.35]` (`5.28`)** | **15.9×** goodput, **30.9×** less CPU/MiB, 0 PTO |
| **AMD EPYC 7K62** (2 vCPU, AVX2; `HEAD` w2) | `2000M / 20%` (`q250`) | — | **1,725.94 `[1,078.6–1,913.0]` (`4.42`)** | 4/5 seeds `1.72–1.91G` (0 PTO); seed 43 had 2 PTOs |
| **AMD EPYC 7K62** (2 vCPU, AVX2; `HEAD` w2) | `2000M / 40%` (`q250`) | — | **1,725.78 `[1,558.5–1,787.1]` (`5.76`)** | **0 PTOs across 5/5 seeds**, pure in-memory `sim` |
| **AMD EPYC (Zen 5)** (4 vCPU, `gfni512` + `avx512`; w4, single-seed) | `2000M / 40%` (`q250`) | — | **1,971.05 (`3.79`)** | Wire `1.692` (floor `1.667`), `89.0%` total CPU, 0 PTO |

*\*On `500M / 40%` (Ivy Bridge) and `200M / 40%` (Cortex-A53), the baseline column is `HEAD` running legacy F=2 `-codec half` (which already includes all Wave 1–3 SIMD & stream fixes).*

### 2. Real OS `udp` (`netem-udp`, Rate-Before-Drop — FEC/Stream vs `sendmmsg` Separated)

| Hardware & Link (110 ms RTT, `q100`, 5 seeds) | `rc.3` (`-sendmmsg=false`) | **`HEAD auto` (`-sendmmsg=false`)** | **`HEAD auto` (`-sendmmsg=true`)** | Isolated Attribution |
|---|---:|---:|---:|---|
| **Intel Xeon E5-2697 v2** (1 vCPU, sync) `200M / 20%` (160M cap) | 9.75 `[8.86–14.87]` (`435.2 ms/MiB`) | **131.33 `[108.6–148.9]` (`49.93 ms/MiB`)** | **138.09 `[127.2–148.2]` (`41.83 ms/MiB`)** | FEC+stream: **13.5×** Mbps / **8.72×** less CPU; `sendmmsg`: **+5.1%** Mbps / **-16.2%** CPU |
| **AMD EPYC 7K62** (2 vCPU, w2) `500M / 20%` (400M cap) | 67.25 `[51.73–95.31]` (`152.9 ms/MiB`) | **364.62 `[351.4–368.5]` (`20.74 ms/MiB`)** | **365.29 `[364.0–368.5]` (`18.88 ms/MiB`)** | FEC+stream: **5.42×** Mbps / **7.37×** less CPU; `sendmmsg`: **-9.0%** CPU at ceiling |

*(All 5-seed runs above completed with **0 PTOs**.)*

---

## Architecture & Three Optimization Waves

### Wave 1 (`1681854` → `192aea4`): SIMD Correctness, 4-Way Fused Kernels, & Control-Plane $O(N^2)$ Removal
1. **Zen 2 Legacy SSE → AVX2 Transition Fix (`30f1540`)**: Stock `mulAddAVX2` used legacy non-VEX `MOVQ DX, X2` after dirtying `Y0`/`Y1`, triggering an ~88–93 ns SSE/AVX state-transition stall on AMD Zen 2 on every call (`4.87 → 19.20 GB/s`). Replaced with pure-VEX `VBROADCASTI128` / `VPBROADCASTQ` (`objdump -d` verified: 0 legacy SSE in VEX/EVEX kernels; 0 AVX in SSSE3 kernels). Also hoisted ARM64 NEON destination loads out of the inner loop.
2. **Cross-Arch SIMD & 4-Way Fused Kernels (`6a43e1b`, `6e1ac2f`, `e379958`)**: Added SSSE3 1-way & 4-way for x86-64-v2 CPUs without AVX2, 64 B padded working rows (`rowStride`, zero scalar tails), 4-repair batched `Block.Repair`, single-pass column-by-column LU + L1d-blocked 4-way `Rebuild` (`1,069 → 22` allocs), and `Encoder` buffer reuse.
3. **Stream Control-Plane $O(N^2)$ Elimination (`584b3d8`, `58731ed`, `fb2d8aa`)**: Zero-alloc tail-pruned `binomRowRange` + per-stripe cached `coveredTarget` (`StripeWants` 40% loss: **48.1×**, `684 → 0` allocs), $O(\log N)$ binary min-heap for `Stream.segs` (`KeepSegment` $N=6000$: **7.98×**), opt-in `Config.AsyncRebuild`, and `Config.MaxStripe`.

### Wave 2 (`3667df9` → `3244622`): BLAS Register-Blocked GF(256) GEMM & 1 Gbps High-BDP Unlock
1. **128-Bit Pure VEX (`avx128`) & Register-Blocked GF(256) GEMM (`3667df9`..`f4eb526`)**:
   - Moved the entire `k`-source inner loop inside assembly (`mulAdd4Batch*`), keeping 4 destination accumulators live in SIMD registers across all `k` sources with a single `VZEROUPPER` — hitting **61.7 GB/s** on EPYC 7K62 (`+42%`), **46.1 GB/s** on Core i3-9100T (**93.0%** of Coffee Lake's single Port-5 `VPSHUFB` hardware ceiling!), **14.5–14.9 GB/s** on Ivy Bridge (~68% of Port-5 ceiling), and **150.3 GB/s** on GFNI.
   - Hardware profiling on in-order ARM Cortex-A53 caught that strided 64 B-tile GEMM regressed from L2 stride misses; switching ARM64 to a **2-source × 4-dest sequential NEON kernel** utilizing all 32 vector registers (`V0..V31`) flipped it to a **+45.4%** win over strided (`+12.9%` over Wave 1).
2. **$O(1)$ `inflight`, Zero-Drift Ring Buffers, & `maxStripesNamed = 128` (`8d91fce`..`3244622`)**:
   - Eliminated `updateInflight`'s per-TALLY $O(|\text{unacked}|)$ scan (`11.83% → 0.00%` CPU), added a mathematical lower-bound guard `estMissing := set.k - set.got` before `gather()` (>99% fewer calls), replaced `segOffs` map with a generation-cleared open-addressed table, converted `recvStore` to a power-of-2 bitmask ring, added multi-worker `Config.RebuildWorkers`, and raised `maxStripesNamed` from `32 → 128` to lift the 110 ms RTT report-truncation ceiling from ~353 Mbps to >880 Mbps.

### Wave 3 (`12e5e18` → `7346e64`): Breaking the Dense $O(K \cdot R)$ Wall with `Hybrid12` + Full-Packet `F=1` + Zero-Copy Pooling
After Wave 2 drove dense GF(256) `PSHUFB` to 68%–93% of Port-5 silicon ceiling, `pprof` showed **78%–80% of total CPU** on Ivy Bridge and Cortex-A53 was still dense GF(256) coding. Wave 3 broke past the hardware `PSHUFB` ceiling algorithmically:

1. **Full-Packet `F=1` Coding (`50f7302`, `56649d6`)**:
   - Replaced fixed 32 B STREAM framing overhead with exact uvarint sizing (`streamMaxData`), enforced strict `maxOwn = maxPacket - 44` MTU invariants with single-commit repair generation and byte-bounded TALLY truncation.
   - Switched default stripes from 2 half-symbols/packet (`F=2`, $K=512, E=620\text{ B}$) to **1 full-packet symbol (`F=1`, $K=256, E=1240\text{ B}$)** with exact single-binomial coverage `coveredF`, immediately cutting dense GF(256) work by **2×**, LU by **8×**, and repair packet headers by **2×** while keeping `F=2` (`-codec half`) as baseline and dynamic-MTU fallback.
2. **`Hybrid12` Pre-Coded Sparse-XOR + 12-Column GF(256) Codec (`12e5e18`, `34c4b10`, `68145c6`, `927451b`, `a422be7`)**:
   - Pre-computes **12 local GF(256) parity rows** $Z = P \cdot X$ (never sent on the wire) using L1-tiled 16-row (`20 KiB`) fused `addMul4Batch` passes.
   - Each on-demand repair row computes $Y_r = B_r \cdot X \oplus J_r \cdot Z$ where $B_r$ is sparse binary ($q = 1/8$, 3-word SplitMix64 AND) and $J_r$ is a uniform 12-bit binary mask.
   - Across **320,000 simulated stripes** (N=128/256 × IID & Gilbert-Elliott burst GE8 × 10%/20%/40%/65% loss), rank failure at `m` rows is **`0.41%–0.56%`** (virtually identical to dense GF(256)'s theoretical `0.392%`), `≤ 0.005%` at `m+1`, and **`0/320,000` at `m+2`** — adding **`< 0.002%`** wire overhead vs ideal MDS!
   - `Workspace.Solve12` runs coefficient-only bitset GF(2) elimination (register-specialized 1-word/2-word loops + column-major SWAR `[][2]uint64` `lowerMat`) and verifies exact rank of the tiny `≤12×12` GF(256) core before touching any payload bytes.
   - **256-bit AVX1 `xorManyAVX`** (`VMOVUPS` + `VXORPS`, 0 legacy SSE, 0 AVX2) unlocks full 256-bit width on 13-year-old **Ivy Bridge (`25.9–44.8 GB/s`)** and hits **`92.7–109.3 GB/s`** on Zen 2; **4-source sequential `xorManyNEON`** hits **`3.4–4.5 GB/s`** on Cortex-A53. Size-classed noscan slab pooling cuts `Hybrid12` allocations from `416–558 KB / 35–88 allocs` down to **`64 B / 1 alloc` (Encode)** and **`80 B / 1 alloc` (Decode)**.
3. **Adaptive `FECAuto`, Post-H12 Zero-Copy Pooling, & Adversarial Audit Hardening (`b4ebed2`, `1220f6a`, `7346e64`)**:
   - Default `-codec auto` selects `Hybrid12` when `k >= 64 && wantReps >= 24 && poke == 0` and keeps short/low-loss/PTO stripes on `FullDense` (`F=1`).
   - Two-holder refcounted `SendBatch` wire-buffer pool (`Conn.txBufFree`), zero-copy immutable borrowing in `Stream.keepSegment` and `Conn.onRepair`, and single-threaded `sentPacket` recycling cut 5s `alloc_space` by **73.6%** (`1,528.6 → 403.0 MB`; `sendPacket` `-98.8%`) and `memclrNoHeapPointers` from `4.75% → 0.70%`.
   - Hardening commit `7346e64` resolved dynamic MTU shrink repair spin-loops (in-place `F=1 → F=2` pre-repair downgrade + bounded exponential backoff), `stripeDone` `memberIn` confirmation leaks when an earlier hole holds back `TALLY.next`, `gone()` nil-`Send` panics in `SendBatch`-only mode, unsendable `OPEN` reaping / `Open()` lock ordering / second-datagram `soloHalf`, and `sync.WaitGroup`-synchronized async worker shutdown.

4. **Native 512-Bit `xorManyAVX512`, Zero-Alloc Linux `sendmmsg`, & 2 Gbps High-BDP Deadlock Fix (`dbcf088`, `0829aa9`, `ba47bb9`)**:
   - Added pure-EVEX 512-bit `xorManyAVX512` (`VMOVDQU64` + `VPXORQ`, 8 live `ZMM` accumulators on 512 B tiles, 0 legacy SSE, 1 `VZEROUPPER`), gated on `HasAVX512F && HasAVX512BW && HasAVX512GFNI && HasBMI2` (matching `gfni512` to avoid Skylake-X downclocking). L1d-aware 512 B tiling (`38 × 512 B = 19.5 KiB < 48 KiB L1d`) outperformed 1024 B and 1280 B tiles on real AMD EPYC (Zen 5) silicon, lifting `xorMany 1280B_k38` to **`290.1 GB/s`** (`1.53×`), `1280B_k20` to **`371.2 GB/s`** (`1.86×`), and `Hybrid12` `N256 40%` Enc+Dec to **`141.9 µs` (`0.47 ms/MiB`, `2.53×` faster than 512-bit `gfni512` `FullDense`)**.
   - Replaced per-packet `Write`/`WriteToUDP` loops in `cmd/bench` UDP mode with zero-allocation Linux `unix.SYS_SENDMMSG` batching (64-message chunks, `EINTR`/`EAGAIN`/short-write safe, `-sendmmsg` toggleable): `+11.0%` goodput (`269.3 → 298.8 Mbps`) and `-12.5%` kernel `sys` CPU on 1-vCPU Ivy Bridge `500M/20%` UDP loopback; `+4.2%` goodput and `-2.6%` total CPU on standalone Cortex-A53 LAN TX (`47.4` pkts/syscall).
   - Eliminated a high-BDP receiver deadlock at 2 Gbps / 110 ms RTT (`27.5 MB` BDP, `316 MiB` `ConnWindow`): out-of-span pure repair frames targeting an already-tracked pinned stripe now bypass `maxRecvSpan` rejection via idempotent `c.onRepair` + `c.ackNow = true`, paired with lazy `maxRecvSpan 1<<18 → 1<<20`, `maxStripesNamed 128 → 512`, and `inQueue 4096 → 16384`. This unlocked **1,839–1,971 Mbps across 10%–40% loss with 0 PTOs** (`7.1×–45.9×` vs before) on both EPYC 7K62 (2 vCPU) and Zen 5 (`1,971 Mbps` @ 40% loss on **89.0% total CPU**, `Wire Ratio 1.692` vs `1.667` theoretical floor).

---

## Atomic Commit Stack (`1681854` → `de2459c`)

| Wave | Commit | Area | Summary |
|---|---|---|---|
| Base | `1681854` | baseline | Import stock `AFK-in-RL/tsubasa` `v1.0.0-rc.3` (`de0620b`) `fec/` and `stream/` |
| W1 | `30f1540` | `fec` | Pure-VEX AVX2/GFNI (fixes Zen 2 88 ns SSE→AVX2 stall) & hoisted ARM64 NEON dst load |
| W1 | `6a43e1b` | `fec` | SSSE3 1-way & 4-way fused SIMD kernels across amd64/arm64/purego |
| W1 | `6e1ac2f` | `fec` | 64 B padded working rows, 4-way batched `Block.Repair`, `Encoder` reuse |
| W1 | `e379958` | `fec` | Single-pass column LU & L1d-blocked 4-way `Rebuild` solver |
| W1 | `255f242` | `stream` | Verified `rc.3` BBR Drain, Careful Resume, heavy-loss, and stripe fixes |
| W1 | `584b3d8` | `stream` | Zero-alloc `binomRowRange` + cached `coveredTarget` (`48.1×` faster `StripeWants`) |
| W1 | `58731ed` | `stream` | Replace `Stream.segs` sorted slice with $O(\log N)$ min-heap (`7.98×` at $N=6000$) |
| W1 | `fb2d8aa` | `stream` | Opt-in `Config.AsyncRebuild` and configurable `Config.MaxStripe` |
| W1 | `192aea4` | `bench` | `cmd/bench` harness over `simLink` and real Linux UDP (`netem-udp`) |
| W1 | `fc4d587` | `docs` | Wave 1 architecture notes and multi-hardware results |
| W2 | `3667df9` | `fec` | 128-bit pure-VEX (`avx128`) 1-way and 4-way kernels for AVX1 CPUs |
| W2 | `7c8c52b` | `fec` | BLAS-style register-blocked GF(256) GEMM kernels (`mulAdd4Batch*`) |
| W2 | `f412218` | `fec` | Switch ARM64 `mulAdd4Batch` to 2-source × 4-dest sequential NEON/EOR3 |
| W2 | `f4eb526` | `fec` | Wire `mulAdd4Batch` GEMM into `Block.Repair`, `Rebuild`, and `Encoder` |
| W2 | `8d91fce` | `stream` | $O(1)$ incremental `inflight`, `gather` lower-bound guard, zero-map hot lookups |
| W2 | `3ab6efd` | `stream` | Pool packet/wire buffers, power-of-2 `recvStore` ring, cut `memmove`/`memclr` |
| W2 | `a51f9d2` | `stream` | Multi-worker `Config.RebuildWorkers` pool & high-BDP loop tuning |
| W2 | `326e777` | `bench` | Auto BDP windows (`-stream-win`, `-conn-win`), `-rebuild-workers`, batched `simLink` |
| W2 | `3244622` | `stream` | Raise `maxStripesNamed` `32 → 128` to unlock 1 Gbps high-BDP lossy paths |
| W3 | `12e5e18` | `fec` | Implement `Hybrid12` pre-coded sparse-XOR + GF(256) codec & `Workspace` *(with 4-host bench)* |
| W3 | `34c4b10` | `fec` | 256-bit AVX1 `xorManyAVX`, sequential `xorManyNEON`, & noscan slab pooling *(with 4-host bench)* |
| W3 | `50f7302` | `stream` | Exact uvarint STREAM framing & single-commit repair MTU invariant *(with 2-host bench)* |
| W3 | `56649d6` | `stream` | Full-packet `F=1` dense FEC mode, exact binomial `coveredF`, & `-codec` flag *(with 2-host bench)* |
| W3 | `68145c6` | `fec` | SWAR column-major `lowerMat`, bitmask filtering, & register GF(2) elim in `Solve12` *(with 4-host bench)* |
| W3 | `927451b` | `fec` | L1-tiled fused 12-row GF(256) passes & eliminate 6,192 B `RepairInto` stack zeroing *(with 4-host bench)* |
| W3 | `a422be7` | `fec` | Pool internal `knownSlab` and `coeffsBuf` in dense `Rebuild` (`-70–83%` allocs) *(with 4-host bench)* |
| W3 | `b4ebed2` | `stream` | Wire `fec.Hybrid12` with adaptive `FECAuto` & per-worker `Workspace` *(with 2-host bench)* |
| W3 | `1220f6a` | `stream` | Refcounted `SendBatch` tx buffer pool, zero-copy `keepSegment`/`onRepair`, `pktFree` *(with 2-host bench + pprof)* |
| W3 | `7346e64` | `stream` | Fix dynamic MTU shrink spin-loop, `stripeDone` `memberIn` leak, `SendBatch` `GONE` panic, & clean worker shutdown |
| W3+ | `dbcf088` | `fec` | 512-bit EVEX `xorManyAVX512` (8-ZMM L1d-tiled, `290–371 GB/s` on Zen 5) *(with Zen 5 A/B bench)* |
| W3+ | `0829aa9` | `bench` | Zero-alloc Linux `sendmmsg` UDP batch sender (`+11.0%` Ivy Bridge UDP / `+4.2%` Cortex-A53 TX) *(with 2-host A/B bench)* |
| W3+ | `ba47bb9` | `stream` | Eliminate `maxRecvSpan` rescue-repair deadlock & unlock 2 Gbps 10%–40% loss (`1,839–1,971 Mbps`, 0 PTO) *(with 2-host A/B bench)* |
| W3+ | `de2459c` | `stream`/`bench` | Per-stripe FEC recovery tail-latency/retry metrics (`OnStripeRecovered`, `-stripe-stats`) & sim GE burst loss (`-loss-corr`) |

---

## Wave 3 Microbenchmarks (`fec/` — Full-Stripe Encode + Decode, `GOMAXPROCS=1`)

Measured across all 5 real architectures (`N=256` = `316,928 B` stripe: `HalfDense` = `512 × 620 B`, `FullDense` & `Hybrid12` = `256 × 1240 B`; median of 3 runs, **µs/stripe**):

| CPU (Active Kernels) | Loss | HalfDense (`W2`) | FullDense (`F=1`) | **Hybrid12 (`W3`)** | **H12 ms/MiB** | **Speedup vs Half / Full** | `xorMany` 1280B k=38 |
|---|---|---:|---:|---:|---:|---:|---:|
| **Intel Xeon E5-2697 v2** (1 vCPU, `avx128` + `avx1`) | 10% | 3,157 | 1,687 | **708** | **2.34** | **4.46× / 2.38×** | 25.9 GB/s |
| **Intel Xeon E5-2697 v2** (1 vCPU, `avx128` + `avx1`) | 20% | 8,654 | 3,519 | **880** | **2.91** | **9.83× / 4.00×** | 25.9 GB/s |
| **Intel Xeon E5-2697 v2** (1 vCPU, `avx128` + `avx1`) | 40% | 14,716 | 7,412 | **1,391** | **4.60** | **10.58× / 5.33×** | 25.9 GB/s |
| **ARMv8 Cortex-A53** (`neon` 2×4 + 4-src `veor`) | 10% | 18,672 | 9,105 | **5,088** | **16.8** | **3.67× / 1.79×** | 3.41 GB/s |
| **ARMv8 Cortex-A53** (`neon` 2×4 + 4-src `veor`) | 20% | 38,684 | 17,851 | **6,487** | **21.5** | **5.96× / 2.75×** | 3.41 GB/s |
| **ARMv8 Cortex-A53** (`neon` 2×4 + 4-src `veor`) | 40% | 89,928 | 40,450 | **10,636** | **35.2** | **8.46× / 3.80×** | 3.41 GB/s |
| **Intel Core i3-9100T** (`avx2` + `avx1`) | 20% | 2,077 | 1,064 | **296** | **0.98** | **7.02× / 3.59×** | 89.8 GB/s |
| **Intel Core i3-9100T** (`avx2` + `avx1`) | 40% | 4,775 | 2,362 | **477** | **1.58** | **10.01× / 4.95×** | 89.8 GB/s |
| **AMD EPYC 7K62** (`avx2` + `avx1`) | 20% | 1,678 | 817 | **263** | **0.87** | **6.38× / 3.11×** | 92.7 GB/s |
| **AMD EPYC 7K62** (`avx2` + `avx1`) | 40% | 3,911 | 1,816 | **427** | **1.41** | **9.16× / 4.25×** | 92.7 GB/s |
| **AMD EPYC (Zen 5)** (`gfni512` + `avx512`) | 10% | 178 | 93.0 | **50.9** | **0.17** | **3.49× / 1.83×** | **290.1 GB/s** |
| **AMD EPYC (Zen 5)** (`gfni512` + `avx512`) | 20% | 372 | 169 | **72.0** | **0.24** | **5.16× / 2.35×** | **290.1 GB/s** |
| **AMD EPYC (Zen 5)** (`gfni512` + `avx512`) | 40% | 861 | 362 | **142.8** | **0.47** | **6.02× / 2.53×** | **290.1 GB/s** |

Steady-state heap allocations per stripe:
- Encode (`N=256`, 20%/40%): `416–558 KB / 35–88 allocs` (`HalfDense`) → **`64 B / 1 alloc`** (`Hybrid12`)
- Decode (`N=256`, 20%/40%): `442–548 KB / 22–23 allocs` (`HalfDense`) → **`80 B / 1 alloc`** (`Hybrid12`)

### All-6-Kernel Single-Core Scaling on AMD EPYC (Zen 5, `GOMAXPROCS=1`)

All 6 amd64 kernels (`gfni512`, `gfni`, `avx2`, `avx128`, `ssse3`, `table`) verified bit-exact on real AVX-512 + GFNI silicon (`mulAdd4Batch` GEMM at `K=512, stride=640 B`, 1.31 MB GF(256) MAC/op):

| Kernel | `mulAdd4Batch` GEMM | vs `avx2` | `AddMul` 64 B | `AddMul` 1200 B | `Seal` K32R12 |
|---|---:|---:|---:|---:|---:|
| **`gfni512` (512-bit `VGF2P8AFFINEQB`)** | **3,007 ns (435.8 GB/s)** | **3.96×** | **3.87 ns (16.5 GB/s)** | **9.76 ns (122.9 GB/s)** | **5.80 µs (6.62 GB/s)** |
| `gfni` (256-bit `VGF2P8AFFINEQB`) | 5,538 ns (236.7 GB/s) | 2.15× | 4.33 ns (14.8 GB/s) | 11.88 ns (101.0 GB/s) | 6.74 µs (5.70 GB/s) |
| `avx2` (256-bit `VPSHUFB`) | 11,896 ns (110.2 GB/s) | 1.00× | 4.10 ns (15.6 GB/s) | 16.02 ns (74.9 GB/s) | 9.01 µs (4.26 GB/s) |
| `avx128` (128-bit VEX `VPSHUFB`) | 23,788 ns (55.1 GB/s) | 0.50× | 4.42 ns (14.5 GB/s) | 35.55 ns (33.8 GB/s) | 13.21 µs (2.91 GB/s) |
| `ssse3` (128-bit `PSHUFB`) | 25,281 ns (51.8 GB/s) | 0.47× | 4.67 ns (13.7 GB/s) | 42.83 ns (28.0 GB/s) | 13.83 µs (2.78 GB/s) |
| `table` (scalar fallback) | — | — | 30.34 ns (2.11 GB/s) | 554.6 ns (2.16 GB/s) | 173.2 µs (0.22 GB/s) |

Even against a **435.8 GB/s** 512-bit `gfni512` dense kernel, `Hybrid12` (`gfni512` 12-row precode + `xorManyAVX512` sparse XOR) still beats `FullDense` by **1.83×–2.53×** across `N=256` `10%–40%` loss while cutting heap churn by **3,000×–5,300×** (`144 B / 2 allocs` vs `427–761 KB / 27–66 allocs`).

---

## End-to-End Multi-Hardware Details (`de2459c`, 110 ms RTT, 1300 B MTU)

### 1. `Hybrid12` End-to-End Tail Latency & Retry Distribution (`Intel Core i3-9100T`, 1 vCPU, 75 Runs, 0 PTO)

Measured on `HEAD` (`de2459c`, sync `N=256`, `sim -drop-first -rtt 110ms -queue 100ms -stripe-stats -warmup 2s -dur 6s`), 5 rotated seeds (`42..46`) per scenario/codec (**75 runs total, ~14,080 stripes per codec, 0 PTOs**). Retry rates are pooled across all 5 seeds; latencies are 5-seed medians `[min–max]` of per-run P50 / P95 / P99 (ms).

| Scenario | Codec | Goodput Med `[Min–Max]` | Bidir IP | CPU `ms/MiB` | Pooled Stripes (`H12%`) | Pooled Rank-Retry (`%`) | `stripe_span` P50 / P95 / P99 (ms) | Concurrent 16 KiB `RPC` P50 / P95 / P99 (ms) |
|---|---|---:|---:|---:|---:|---:|---|---|
| `200M / 20% IID` (+RPC) | `half` | 183.6 `[178.5–188.4]` | 1.398 | 12.41 | 2,227 (`0%`) | 4 (`0.18%`) | `147.8 / 218.4 / 356.6` | `266.2 / 334.4 / 358.4` (`n=92`) |
| `200M / 20% IID` (+RPC) | `full` | 186.5 `[180.4–187.1]` | 1.372 | 8.33 | 2,216 (`0%`) | 8 (`0.36%`) | `134.9 / 203.5 / 319.4` | `276.3 / 467.2 / 474.9` (`n=89`) |
| `200M / 20% IID` (+RPC) | **`auto`** | 186.0 `[181.3–187.7]` | **1.365** | **5.53** | 2,208 (`99.9%`) | 7 (`0.32%`) | **`126.1 / 174.8 / 261.1`** | **`187.7 / 282.9 / 304.1`** (`n=117`) |
| `200M / 40% IID` (+RPC) | `half` | 179.3 `[168.4–181.5]` | 1.870 | 22.19 | 2,114 (`0%`) | 13 (`0.61%`) | `137.4 / 204.4 / 253.4` | `268.1 / 609.7 / 609.7` (`n=73`) |
| `200M / 40% IID` (+RPC) | `full` | 180.6 `[169.1–181.8]` | 1.896 | 13.47 | 2,188 (`0%`) | 12 (`0.55%`) | `140.8 / 220.2 / 246.7` | `262.2 / 540.4 / 540.4` (`n=78`) |
| `200M / 40% IID` (+RPC) | **`auto`** | **182.6** `[181.7–184.4]` | 1.873 | **6.72** | 2,216 (`99.1%`) | **4 (`0.18%`)** | `162.3 / 217.3 / 378.8` | **`253.0 / 486.0 / 486.0`** (`n=94`) |
| `200M / 20% GE4` (`-loss-corr 0.75`, +RPC) | `half` | 175.1 `[172.9–186.6]` | 1.425 | 12.92 | 2,095 (`0%`) | 13 (`0.62%`) | `127.1 / 214.1 / 303.1` | `235.0 / 720.8 / 720.8` (`n=87`) |
| `200M / 20% GE4` (`-loss-corr 0.75`, +RPC) | `full` | 178.0 `[164.3–179.0]` | 1.440 | 9.07 | 2,151 (`0%`) | 10 (`0.46%`) | `136.1 / 233.6 / 402.7` | `381.6 / 598.0 / 598.0` (`n=76`) |
| `200M / 20% GE4` (`-loss-corr 0.75`, +RPC) | **`auto`** | 173.4 `[170.2–182.1]` | **1.409** | **6.18** | 2,117 (`92.4%`) | **8 (`0.38%`)** | `131.7 / 238.7 / 359.8` | `323.4 / 623.3 / 623.3` (`n=84`) |
| `200M / 20% GE8` (`-loss-corr 0.875`, +RPC) | `half` | 169.9 `[164.4–172.5]` | 1.451 | 14.01 | 2,067 (`0%`) | 6 (`0.29%`) | `135.1 / 234.7 / 299.4` | `269.3 / 524.9 / 588.5` (`n=83`) |
| `200M / 20% GE8` (`-loss-corr 0.875`, +RPC) | `full` | 171.9 `[166.5–173.8]` | 1.446 | 9.49 | 2,049 (`0%`) | 12 (`0.59%`) | `139.6 / 260.0 / 380.9` | `230.0 / 428.9 / 431.4` (`n=101`) |
| `200M / 20% GE8` (`-loss-corr 0.875`, +RPC) | **`auto`** | 172.6 `[167.8–175.9]` | **1.409** | **6.75** | 2,079 (`76.4%`) | 7 (`0.34%`) | `137.3 / 238.9 / 345.2` | `307.7 / 676.3 / 676.3` (`n=72`) |
| `500M / 40% IID` (bulk-only) | `half` | 385.1 `[381.0–385.6]` | 1.784 | 20.29 | 4,540 (`0%`) | 13 (`0.29%`) | `123.4 / 154.4 / 247.4` | — *(CPU-throttled)* |
| `500M / 40% IID` (bulk-only) | `full` | 446.7 `[435.2–470.8]` | 1.893 | 12.40 | 5,412 (`0%`) | 18 (`0.33%`) | `141.0 / 215.7 / 290.8` | — |
| `500M / 40% IID` (bulk-only) | **`auto`** | **457.0** `[443.3–479.5]` | 1.852 | **5.42** | 5,460 (`99.6%`) | **15 (`0.27%`)** | `147.2 / 199.9 / 343.6` | — |
| **Pooled Total (25 runs / codec)** | `half` / `full` / **`auto`** | — | — | — | 13,043 / 14,016 / **14,080** | `0.38%` / `0.43%` / **`0.29%`** | — | **0 PTOs across all 75 runs** |

- **Rank reliability**: Across 14,080 real end-to-end stripes (`95.0%` Hybrid12, adaptively stepping down to `76.4%` on GE8 burst), `auto` had a **lower** pooled rank-deficient retry rate (`0.29%`, `41 / 14,080`, zero double-retries) than both dense baselines (`0.38%` `half`, `0.43%` `full`), matching the 320,000-stripe Monte Carlo `fec/` test (`0.41%–0.56%` at `m`, `≤0.005%` at `m+1`, `0/320,000` at `m+2`).
- **Trade-offs observed honestly**: While `auto` wins tail span & RPC latency at `200M/20% IID` (`P99 261.1 vs 356.6 ms`, RPC `P99 304.1 vs 358.4 ms`) and RPC latency at `200M/40% IID` (`P99 486.0 vs 609.7 ms`), it shows higher tail `stripe_span` P99 at `40%` IID (`378.8` vs `246.7–253.4 ms` at 200M; `343.6` vs `290.8 ms` at 500M) and higher RPC P99 under `GE8` burst (`676.3` vs `431.4 ms` for `full`) due to FIFO queue-fill interaction at higher pacing efficiency.

### 2. Intel Xeon E5-2697 v2 (1 vCPU, Ivy Bridge, AVX1, no AVX2 — Default Sync N=256)

#### 5-Seed Head-to-Head Codec Progression (`de2459c`, `sim -drop-first -queue 100ms`, rotated seeds `42..46`, 0 PTOs)

| Link | Stock `rc.3` (`1681854`) | `-codec half` (F=2) | `-codec full` (F=1 dense) | **`-codec auto` (Hybrid12)** | `auto` Bidir IP | `half → auto` CPU/MiB |
|---|---:|---:|---:|---:|---:|---:|
| `100M / 20%` | 10.48 (`476.1`) | 77.60 (`61.8`) | 86.88 (`41.1`) | **92.81 (`22.9`)** `[90.7–94.1]` | 1.358 | **-63.0%** (**-95.2%** vs rc.3) |
| `200M / 20%` | 9.56 (`424.5`) | 125.15 (`49.1`) | 163.84 (`30.6`) | **183.87 (`19.9`)** `[180.6–190.6]` | 1.344 | **-59.4%** (**-95.3%** vs rc.3) |
| `500M / 20%` | — | 219.35 (`29.0`) | 359.33 (`20.1`) | **452.84 (`11.7`)** `[406.1–462.8]` | 1.341 | **-59.8%** (**2.06×** Mbps) |
| `500M / 40%` | — | 92.41 (`69.9`)* | 87.76 (`69.8`)* | **426.17 (`13.8`)** `[387.1–459.7]` | 1.808 | **-80.2%** (**4.61×** Mbps) |

*\*At `500M / 40%`, both dense modes (`half` and `full`) saturate 1 Ivy Bridge vCPU and collapse into wide single-core overload variance (`[42.6–105.5]` / `[45.1–205.2]` Mbps), whereas `auto` (`Hybrid12`) stays tightly locked at `426.2 [387.1–459.7]` Mbps (`70.2%` CPU).*

#### 1000 Mbps High-BDP (`-queue 250ms`, `-codec auto`, 1 vCPU sync) & Real OS UDP (`netem-udp`, rate-before-drop)

| Mode & Link | Goodput (Mbps) | Wire Ratio | Bidir IP | CPU (%) | ms CPU/MiB | PTOs |
|---|---:|---:|---:|---:|---:|---:|
| `sim` 1000M / 0% (`-queue 250ms`) | 768.45 | 1.037 | 1.060 | 47.6% | 5.20 | 0 |
| `sim` 1000M / 20% (`-queue 250ms`) | **728.38** | 1.345 | 1.378 | 85.7% | **9.87** | 0 |
| `sim` 1000M / 40% (`-queue 250ms`) | **716.15** | 1.720 | 1.759 | 89.9% | **10.53** | 0 |
| `udp` 200M / 20% (`rc.3`, `-sendmmsg=false`, 5-seed med) | 9.75 `[8.86–14.87]` | 1.291 | 1.330 | 59.1% | 435.24 | 0 |
| `udp` 200M / 20% (`auto`, `-sendmmsg=false`, 5-seed med) | **131.33** `[108.6–148.9]` | 1.349 | 1.383 | 76.4% | **49.93** | 0 |
| `udp` 200M / 20% (`auto`, `-sendmmsg=true`, 5-seed med) | **138.09** `[127.2–148.2]` | 1.351 | 1.388 | **69.1%** | **41.83** | 0 |
| `udp` 500M / 20% (`auto`, `-sendmmsg=true`, 3-seed med) | **298.81** `[269.6–301.3]` | — | — | 91.9% | **26.00** | 0 |

### 3. ARMv8 Cortex-A53 (2 Cores, NEON — 5-Seed Head-to-Head, 0 PTOs)

| Config & Link (`de2459c`, rotated seeds `42..46`) | Stock `rc.3` (`1681854`) | `-codec half` | `-codec full` | **`-codec auto` (Hybrid12)** | CPU/MiB (`auto`) |
|---|---:|---:|---:|---:|---:|
| Default sync N=256 — `sim 100M / 20%` | 21.88 `[20.9–23.2]` | 49.36 | 89.42 | **92.93 `[91.1–94.8]`** (**4.25×** vs rc.3) | **65.64 ms/MiB** (`6.57×` less) |
| Default sync N=256 — `sim 100M / 40%` | 13.38 `[12.9–14.0]` | 21.35 | 52.23 | **91.89 `[90.5–92.4]`** (**6.87×** vs rc.3) | **87.05 ms/MiB** (`8.07×` less) |
| Default sync N=256 — `sim 200M / 40%` | — | 21.09 | 52.73 | **182.79 `[181.4–184.4]`** (**8.67×** vs half) | **73.80 ms/MiB** (`5.43×` less) |
| Tuned N=128, 2 workers — `sim 300M / 40%` *(single-seed)* | — | — | — | **260.26 Mbps** | **56.4 ms/MiB** |
| Default sync N=256 — `udp 100M / 20%` *(80M cap)* | — | — | — | **73.61 Mbps** (**92.0%** cap) | 166.4 ms/MiB |

### 4. AMD EPYC 7K62 (2 vCPU, AVX2 — 5-Seed Head-to-Head) & Intel Core i3-9100T (1 vCPU, AVX2)

| Hardware & Config | Mode & Link | Goodput Med `[Min–Max]` (Mbps) | Wire Ratio | Bidir IP | CPU (%) | ms CPU/MiB | PTO Sum |
|---|---|---:|---:|---:|---:|---:|---:|
| **AMD EPYC 7K62** (`rc.3` sync, 5 seeds) | `sim 500M / 40%` | 58.35 `[43.8–60.9]` | 1.707 | 1.763 | 113.2% | 162.70 | 0 |
| **AMD EPYC 7K62** (`HEAD auto`, w2, 5 seeds) | `sim 500M / 40%` | **453.98 `[433.4–458.8]`** | 1.821 | 1.869 | **34.4%** | **6.36** | 0 |
| **AMD EPYC 7K62** (`rc.3` sync, 5 seeds) | `sim 1000M / 20%` (`q250`) | 167.75 `[141.6–173.7]` | 1.283 | 1.319 | 135.9% | 67.71 | 0 |
| **AMD EPYC 7K62** (`HEAD auto`, w2, 5 seeds) | `sim 1000M / 20%` (`q250`) | **947.85 `[927.3–986.1]`** | 1.302 | 1.339 | **48.1%** | **4.26** | 0 |
| **AMD EPYC 7K62** (`rc.3` sync, 5 seeds) | `sim 1000M / 40%` (`q250`) | 59.20 `[58.8–61.8]` | 1.718 | 1.774 | 116.4% | 162.78 | 0 |
| **AMD EPYC 7K62** (`HEAD auto`, w2, 5 seeds) | `sim 1000M / 40%` (`q250`) | **942.42 `[919.6–980.4]`** | 1.711 | 1.758 | **59.6%** | **5.28** | 0 |
| **AMD EPYC 7K62** (`HEAD auto`, w2, 5 seeds) | `sim 2000M / 20%` (`q250`) | **1,725.94 `[1,078.6–1,913.0]`** | 1.408 | 1.450 | 91.0% | **4.42** | 2* |
| **AMD EPYC 7K62** (`HEAD auto`, w2, 5 seeds) | `sim 2000M / 40%` (`q250`) | **1,725.78 `[1,558.5–1,787.1]`** | 1.862 | 1.913 | 114.6% | **5.76** | 0 |
| **AMD EPYC 7K62** (`rc.3`, `-sendmmsg=false`, 5 seeds) | `udp 500M / 20%` (400M cap) | 67.25 `[51.7–95.3]` | 1.531 | 1.582 | 119.8% | 152.90 | 0 |
| **AMD EPYC 7K62** (`HEAD`, `-sendmmsg=false`, 5 seeds) | `udp 500M / 20%` (400M cap) | **364.62 `[351.4–368.5]`** | 1.368 | 1.412 | 91.1% | **20.74** | 0 |
| **AMD EPYC 7K62** (`HEAD`, `-sendmmsg=true`, 5 seeds) | `udp 500M / 20%` (400M cap) | **365.29 `[364.0–368.5]`** | 1.365 | 1.412 | **82.7%** | **18.88** | 0 |
| **Intel Core i3-9100T** (1 vCPU, sync, 5 seeds) | `sim 500M / 40%` | **456.97 `[443.3–479.5]`** | 1.807 | 1.852 | **29.8%** | **5.42** | 0 |
| **Intel Core i3-9100T** (1 vCPU, w2, `q250`, single-seed) | `sim 1000M / 40%` | **790.46** | 1.640 | 1.680 | **61.2%** | **6.50** | 0 |

*\*On `2000M / 20%`, 4/5 seeds ran at `1,721.8–1,913.0 Mbps` with `0 PTOs`; seed `43` had 2 PTOs (`1,078.6 Mbps`). On `2000M / 40%`, all 5/5 seeds ran with `0 PTOs`.*

### 5. AMD EPYC (Zen 5, 4 vCPU, AVX-512 + GFNI — `gfni512` + `xorManyAVX512`, `ba47bb9`)

| Mode & Link *(single-seed `42`)* | Goodput (Mbps) | Wire Ratio | Bidir IP | CPU (%) | ms CPU/MiB | PTOs |
|---|---:|---:|---:|---:|---:|---:|
| `sim 1000M / 0%` (`w=2`, `-queue 250ms`) | **962.70** | 0.996 | 1.018 | 28.2% | **2.46** | 0 |
| `sim 1000M / 20%` (`w=2`, `-queue 250ms`) | **957.62** | 1.244 | 1.278 | 45.5% | **3.99** | 0 |
| `sim 1000M / 40%` (`w=2`, `-queue 250ms`) | **964.82** | 1.663 | 1.708 | **44.3%** | **3.85** | 0 |
| `sim 2000M / 0%` (`w=2`, `-queue 250ms`) | **1,924.45** | 0.984 | 1.006 | 43.3% | **1.89** | 0 |
| `sim 2000M / 10%` (`w=2`, `-queue 250ms`) | **1,888.42** | 1.126 | 1.161 | 64.2% | **2.85** | 0 |
| `sim 2000M / 20%` (`w=2`, `-queue 250ms`) | **1,888.80** | 1.274 | 1.314 | 67.1% | **2.98** | 0 |
| `sim 2000M / 40%` (`w=2`, `-queue 250ms`) | **1,809.23** | 1.836 | 1.890 | 95.2% | **4.41** | 0 |
| **`sim 2000M / 40%` (`w=4`, `-queue 250ms`)** | **1,971.05** | **1.692** | **1.741** | **89.0%** | **3.79** | **0** |
| `udp 200M / 20%` (160M ceiling, `-sendmmsg=false`) | **148.33** (**92.7%**) | 1.332 | 1.373 | 44.7% | 25.26 | 0 |
| `udp 500M / 20%` (400M ceiling, `-sendmmsg=false`) | **354.20** (**88.6%**) | 1.396 | 1.451 | 81.6% | 19.32 | 0 |

### 6. Linux `sendmmsg` UDP Batching A/B (`0829aa9`, 110 ms RTT, `-codec auto`, 0 PTOs)

| Hardware & Setup | Link | Per-Packet (`-sendmmsg=false`) | **`sendmmsg` (`-sendmmsg=true`)** | `pkts/syscall` | Delta |
|---|---|---:|---:|---:|---|
| **Intel Xeon E5-2697 v2** (1 vCPU, single-proc UDP loopback, `n=3`) | `500M / 20%` | 269.30 Mbps (`28.50 ms/MiB`, sys `15.17`) | **298.81 Mbps (`26.00 ms/MiB`, sys `13.28`)** | 51.2 | **+11.0%** goodput, **-12.5%** sys CPU (3/3 pairs) |
| **ARMv8 Cortex-A53** (2 cores, standalone TX over Wi-Fi LAN, `n=5`) | `200M / 20%` | 118.79 Mbps (`68.32 ms/MiB`, sys `39.46`) | **123.79 Mbps (`66.53 ms/MiB`, sys `40.29`)** | 47.4 | **+4.2%** goodput (4/5 pairs), user `-6.5%`, sys flat |
| **ARMv8 Cortex-A53** (2 cores, standalone TX over Wi-Fi LAN, `n=3`) | `100M / 20%` | 73.60 Mbps (`91.17 ms/MiB`, link-capped) | **74.76 Mbps (`88.80 ms/MiB`, link-capped)** | 14.0 | **-2.6%** total CPU (3/3 pairs), user `-8.9%`, sys flat |

---

## Reproducing Locally

```bash
# Run full FEC & stream test suites with race detector
go test -race -count=1 ./fec ./stream
go test -count=1 -tags=purego ./fec

# FEC microbenchmarks (HalfDense vs FullDense vs Hybrid12 + xorMany)
go test -run=^$ -bench 'Benchmark(Wave3|GEMM4|XorMany)' -benchmem -benchtime=500ms ./fec

# Compare codecs head-to-head with per-stripe tail latency/retry stats & concurrent RPCs
for c in half full auto; do
  go run ./cmd/bench -mode sim -drop-first -codec "$c" -rtt 110ms -queue 100ms \
    -rate 200 -loss 0.20 -loss-corr 0.75 -rpc -stripe-stats -warmup 2s -dur 6s -json
done

# Real OS UDP sockets through netem-udp (toggle -sendmmsg=false/true to isolate I/O batching)
go run ./cmd/bench -mode udp -codec auto -sendmmsg=false -rtt 110ms -queue 100ms -rate 200 -loss 0.20
go run ./cmd/bench -mode udp -codec auto -sendmmsg=true  -rtt 110ms -queue 100ms -rate 200 -loss 0.20

# High-BDP 1 Gbps lossy benchmark with 2 async decode workers
go run ./cmd/bench -mode sim -drop-first -codec auto -rtt 110ms -queue 250ms \
  -rate 1000 -losses 0.10,0.20,0.40 -rebuild-workers 2 -warmup 2s -dur 6s
```
