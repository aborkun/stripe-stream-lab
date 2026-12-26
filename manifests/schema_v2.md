<!-- SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0 -->

# JSONL v2 Output Schema & Pairing Contract

Every `relaybench -json` execution emits **strictly one line** of JSON to `stdout`, even on error or timeout. Multi-line output, missing required keys, seed mismatch, or silent zero-fill of unavailable metrics are contract violations rejected by the runner.

## 1. Record Sections

### A. Comparison Conditions (full normalized effective inputs that define `case_hash`)

| Field | Type | Description |
|---|---|---|
| `schema_version` | `int` | Always `2`. |
| `layer` | `string` | Measurement layer (`"relay-udp"` for single-process `relaybench`, distinct labels for split-process / TUN / sim layers). |
| `backend` | `string` | Impairment backend (`"netem-udp"` for user-space UDP proxy; never mixed with `"sim"` or `"tc-netem"`). |
| `workload` | `string` | One of `small_dl`, `bulk_dl`, `bulk_ul`, `bulk_plus_short`, `repeat_burst`, `datagram`. |
| `direction` | `string` | Dominant application flow direction: `"down"` (server → client), `"up"` (client → server), or `"bidir"`. |
| `transport` | `string` | Wire transport mode (`"udp"` for baseline runs; explicit when testing other modes). |
| `max_wire` | `int` | Requested maximum UDP wire payload in bytes (`relay.Config.MaxWire`). |
| `paths_requested` | `int` | Requested path count (`-paths`). |
| `path_mode` | `string` | Path topology: `"single"` (1 netem route), `"shared"` (1 netem instance, N routes sharing one bottleneck), or `"disjoint"` (N independent netem instances with derived seeds, paths 2..N via `Config.Also`). Multi-path runs (`path_mode != "single"` or `paths_requested > 1`) strictly require primary binding on `127.0.0.2:<srvPort>` and distinct `127.0.0.<3+i>:0` listeners with zero fallback. |
| `streams_requested` | `bool` | Whether server `Config.Streams` was enabled (`false` = negative control). |
| `no_tail_repair` | `bool` | Whether proactive stream tail repair was disabled (`-no-tail-repair`). |
| `rate_mode` | `string` | `"shaper"` (FIFO tail-drop queue) or `"policer"` (queue-less token bucket). |
| `loss_order` | `string` | `"rate_first"` (rate cap before transit loss) or `"drop_first"` (transit loss before rate cap). |
| `up_rate_mbps` | `float64` | Explicit uplink (client → server) wire rate cap in Mbps (`0` = unlimited). |
| `down_rate_mbps` | `float64` | Explicit downlink (server → client) wire rate cap in Mbps (`0` = unlimited). |
| `up_delay_ms` | `float64` | Explicit uplink one-way base delay in ms. |
| `down_delay_ms` | `float64` | Explicit downlink one-way base delay in ms. |
| `up_jitter_ms` | `float64` | Explicit uplink uniform `+/-` jitter in ms. |
| `down_jitter_ms` | `float64` | Explicit downlink uniform `+/-` jitter in ms. |
| `up_loss_pct` | `float64` | Explicit uplink loss percentage in `[0, 100]`. |
| `down_loss_pct` | `float64` | Explicit downlink loss percentage in `[0, 100]`. |
| `up_loss_corr` | `float64` | Explicit uplink Markov loss correlation in `[0, 0.99]`. |
| `down_loss_corr` | `float64` | Explicit downlink Markov loss correlation in `[0, 0.99]`. |
| `queue_depth_ms` | `float64` | Normalized shaper queue / policer burst horizon in ms (default `80.0`). |
| `burst_bytes` | `int` | Explicit policer burst size in bytes (`0` = auto). |
| `path_skew` | `string` | Trimmed per-path extra one-way delay list (`""` if unused). Applied per-flow by `netem-udp` in `single`/`shared` modes and per-emulator instance in `disjoint` mode. |
| `schedule` | `string` | Trimmed timed `netem-udp` step schedule (`""` if unused). Timestamps are measured from emulator start (`netem.Start`), not post-handshake workload start. |
| `target_bytes` | `int64` | Effective target application bytes (`0` for duration-driven runs). |
| `duration_target_s` | `float64` | Effective target transfer duration in seconds (`0` for byte-driven runs). |
| `bg_dl` | `bool` | Effective background download flag for `datagram` workload (`false` on other workloads). |
| `short_bytes` | `int64` | Effective short request size in bytes for `bulk_plus_short` (`0` on other workloads). |
| `short_interval_ms` | `float64` | Effective short request scheduling interval in ms for `bulk_plus_short` (`0` on other workloads). |
| `bursts` | `int` | Effective burst count for `repeat_burst` (`0` on other workloads). |
| `burst_pause_ms` | `float64` | Effective inter-burst idle pause in ms for `repeat_burst` (`0` on other workloads). |
| `dgram_bytes` | `int` | Effective probe datagram size in bytes for `datagram` (`0` on other workloads). |
| `dgram_count` | `int` | Effective datagram count for count-driven `datagram` (`0` when duration-driven or on other workloads). |
| `dgram_interval_ms` | `float64` | Effective datagram send interval in ms for `datagram` (`0` on other workloads). |
| `gomaxprocs` | `int` | Effective `runtime.GOMAXPROCS(0)` for the process. |
| `profile_enabled` | `bool` | `true` if `-cpuprofile` or `-memprofile` was enabled (profiled runs must not be paired against unprofiled runs). |

### B. Identity, Provenance & Status

| Field | Type | Description |
|---|---|---|
| `seed` | `int64` | Deterministic seed echoed verbatim from `-seed N`. Fixes `netem-udp` PRNG and payload patterns (not upstream explorer probe timers). Must match the runner's requested seed. |
| `repeat` | `int` | Repeat index (`-repeat`), allowing multiple independent attempts per `(case_hash, seed)`. |
| `arm` | `string` | Experimental arm label (`-arm`), separating the independent variable (e.g., upstream SHA or single-variable patch). |
| `upstream_sha` | `string` | Pinned upstream commit SHA injected via `-ldflags` (`"dev"` if unset). |
| `upstream_version` | `string` | Output of `version.String("relaybench")` including wire protocol, toolchain, platform, and active FEC kernel. |
| `driver_sha` | `string` | Driver commit SHA injected via `-ldflags`. |
| `driver_content_sha` | `string` | Content digest of staged `drivers/relaybench` inputs injected via `-ldflags` (`"dev"` if unset). |
| `netem_version` | `string` | Pinned `netem-udp` version/SHA injected via `-ldflags`. |
| `netem_content_sha` | `string` | Content digest of staged `netem-udp` inputs injected via `-ldflags` (`"dev"` if unset). |
| `go_version` | `string` | `runtime.Version()` used to build the binary. |
| `patch_sha` | `string` | Patch digest injected via `-ldflags` (`"none"` for unmodified upstream). |
| `build_tags` | `string` | Active Go build tags (`""` on default v312+ builds, `"tsubasa310"` on `-tags tsubasa310`, or overridden via `-ldflags`). |
| `status` | `string` | `"ok"` on full verified completion, `"error"` otherwise. |
| `fail_stage` | `string` | Empty on `"ok"`; otherwise one of `config`, `setup`, `handshake`, `capability`, `open`, `transfer`, `verify`, `datagram`, `timeout`, `output`. |
| `error` | `string` | Empty on `"ok"`; diagnostic error message on `"error"`. |
| `streams_available` | `bool` | Runtime value of `Client.StreamsAvailable()` after handshake. |
| `datagrams_available` | `bool` | Runtime value of `Client.DatagramsAvailable()` after handshake. |
| `paths_active` | `int` | Count of entries in `path_stats` with `sent_pkts > 0 \|\| recv_pkts > 0`. |
| `path_stats` | `array` | Per-path workload-window deltas from `Client.Paths()`: `[{id, sent_pkts, recv_pkts, sent_bytes, recv_bytes}]` (always `[]`, never `null`). Note: `sent_bytes` mirrors upstream `link.PathStat.Went` (peer-accounted sent bytes, not raw local socket egress), and dynamic flow IDs do not necessarily map 1:1 to physical `netem` listeners. |
| `emulator_stats` | `array` | Per-emulator workload-window ingress deltas: `[{index, up_pkts, up_bytes, down_pkts, down_bytes}]` (always `[]`, never `null`; never contains IP addresses or ports). |
| `route_stats` | `array` | Per-`(emulator, route)` workload-window ingress deltas aggregated over `netem.Stats.PerFlow`: `[{emulator, route, up_pkts, up_bytes, down_pkts, down_bytes}]` (always `[]`, never `null`; never contains IP addresses or ports). |

### C. Observations

| Field | Type | Description |
|---|---|---|
| `app_bytes` | `int64` | Verified application payload bytes for the primary measurement stream. In `datagram` with `bg_dl=true`, equals `bg_app_bytes` strictly (never mixed with `dgram_echo_bytes`); in pure `datagram` (`bg_dl=false`), equals `dgram_echo_bytes`; in `bulk_plus_short`, equals bulk + verified short stream bytes; in `bulk_ul`, equals server-verified receipt bytes. |
| `bytes_verified` | `bool` | `true` only when every delivered byte (and echoed datagram magic, sequence, `[12:20]` send timestamp, and payload) passed deterministic verification and completion bounds. |
| `handshake_ms` | `float64` | Elapsed time for `Client.Start(ctx)` in ms (includes handshake retries; starts after deterministic 32-byte raw PSK derivation, which skips Argon2id KDF for loopback transport benchmarking). |
| `ttfb_ms` | `float64` | First-byte latency in ms (always excludes handshake; stream timings begin after `OpenStream` returns): `small_dl`/`bulk_dl`/`bulk_plus_short` measure from request header write to first received payload byte; `bulk_ul` measures from upload header write to the 1-byte server ready ACK triggered by the first payload chunk; `repeat_burst` reports the first burst's TTFB; `datagram` measures from window start `tStart` to the first verified echo. |
| `transfer_ms` | `float64` | Active transfer phase duration in ms (`bulk_ul` includes waiting for the server's final verification receipt; `repeat_burst` sums active burst durations and excludes deliberate `burst_pause_ms` idle pauses; `datagram` spans `[tStart, tEnd]` cutoff). |
| `duration_s` | `float64` | `transfer_ms / 1000`. |
| `goodput_mbps` | `float64` | `app_bytes * 8 / (duration_s * 1e6)` (`0` when `duration_s == 0`). In `datagram` with `bg_dl=true`, strictly matches `bg_goodput_mbps`; in pure `datagram`, reflects echoed datagram rate. |
| `link_up_pkts` | `uint64` | Workload-window delta of emulator ingress packets (`Up.RxPkts`) summed across all netem instances (cumulative from startup if run failed before workload baseline). |
| `link_up_bytes` | `uint64` | Workload-window delta of emulator ingress UDP payload bytes (`Up.RxBytes`). |
| `link_down_pkts` | `uint64` | Workload-window delta of emulator downlink ingress packets (`Down.RxPkts`). |
| `link_down_bytes` | `uint64` | Workload-window delta of emulator downlink ingress UDP payload bytes (`Down.RxBytes`). |
| `wire_overhead_ipv4` | `float64` | Bidirectional IPv4+UDP ingress model ratio: `((link_up_bytes + 28*link_up_pkts) + (link_down_bytes + 28*link_down_pkts)) / app_bytes` (`0` if `app_bytes == 0`). Reflects pre-shaping emulator ingress (including window-edge in-flight traffic and `repeat_burst` idle pauses); pre-ingress socket drops are excluded here and tracked separately in `sock_drop_*`. Not an exact NIC wire byte counter. |
| `loss_drop_up` / `loss_drop_down` | `uint64` | Markov/i.i.d. loss drops by direction (kept distinct from queue and socket drops). |
| `queue_drop_up` / `queue_drop_down` | `uint64` | Shaper queue, policer token, or internal pipe drops by direction. |
| `sock_drop_up` / `sock_drop_down` | `uint64` | Emulator socket-level drop counters by direction. |
| `user_cpu_ms_per_mib` | `float64 \| null` | Process user CPU time (ms) per MiB of verified `app_bytes` across the workload window (`null` if unsupported on platform or `app_bytes == 0` / run failed before baseline; includes `repeat_burst` pauses). |
| `sys_cpu_ms_per_mib` | `float64 \| null` | Process system CPU time (ms) per MiB of verified `app_bytes` across the workload window (`null` if unavailable). |
| `cpu_scope` | `string` | `"single_proc_with_netem"` (single process includes client, server, and netem; never compare directly against split-process per-role CPU). |
| `effective_max_wire` | `int` | Supplementary: runtime `Client.Stats().MaxWire` observed at end of run. |
| `client_min_rtt_ms` | `float64 \| null` | Supplementary: runtime `Client.Stats().MinRTT` in ms (`null` if no RTT sample observed). |

### D. Optional Workload Metrics (MUST be `null` when unused — NEVER `0`)

| Field | Type | Active Workload & Semantics |
|---|---|---|
| `short_scheduled` | `int \| null` | `bulk_plus_short`: total short requests scheduled in the fixed half-open window `[tStart, tEnd - margin)`. Invariant: `short_scheduled == short_started + short_skipped`. |
| `short_started` | `int \| null` | `bulk_plus_short`: scheduled short requests that acquired a concurrency slot and started. Invariant: `short_started == short_ok + short_failed`. |
| `short_total` | `int \| null` | `bulk_plus_short`: compatibility alias equal to `short_started`. |
| `short_ok` | `int \| null` | `bulk_plus_short`: started short requests that completed and passed full byte verification. |
| `short_skipped` | `int \| null` | `bulk_plus_short`: scheduled short requests skipped because all concurrency slots were busy. |
| `short_failed` | `int \| null` | `bulk_plus_short`: started short requests that failed (any non-zero value marks the run `status="error"`). |
| `short_p50_ms` | `float64 \| null` | `bulk_plus_short` (when `short_ok > 0`): nearest-rank 50th percentile completed short-request duration (including EOF wait). |
| `short_p99_ms` | `float64 \| null` | `bulk_plus_short` (when `short_ok > 0`): nearest-rank 99th percentile completed short-request duration (equals maximum completed duration when `short_ok <= 100`). |
| `dgram_sent` | `int \| null` | `datagram`: probe datagrams sent during the probe window. |
| `dgram_recv` | `int \| null` | `datagram`: unique verified echoed datagrams received before the bounded drain cutoff (excludes post-cutoff queued packets). |
| `dgram_loss_pct` | `float64 \| null` | `datagram` (when `dgram_sent > 0`): `100 * (dgram_sent - dgram_recv) / dgram_sent`; reflects combined bidirectional wire loss, local queue drops, and echoes arriving after the bounded drain cutoff. |
| `dgram_p95_ms` | `float64 \| null` | `datagram` (when `dgram_recv > 0`): nearest-rank 95th percentile round-trip echo latency in ms. |
| `dgram_echo_bytes` | `int64 \| null` | `datagram`: `dgram_recv * dgram_bytes` verified echoed payload bytes. |
| `bg_app_bytes` | `int64 \| null` | `datagram` with `bg_dl=true` only (`null` when `bg_dl=false`): verified background download bytes delivered strictly inside `[tStart, tEnd]` (must be `> 0` for `status="ok"`). |
| `bg_goodput_mbps` | `float64 \| null` | `datagram` with `bg_dl=true` only (`null` when `bg_dl=false`): `bg_app_bytes * 8 / (duration_s * 1e6)`. |

## 2. Pairing Key & `case_hash` Computation

Paired A/B analysis groups rows strictly by the 4-tuple:

```text
(host, case_hash, seed, repeat)
```

where:
- `host` is attached by the outer orchestrator (not emitted by `relaybench` itself).
- `arm` (along with `upstream_sha`, `patch_sha`, `upstream_version`, `build_tags`) holds the **controlled experimental variable** and is excluded from `case_hash`.
- `case_hash` is the first 12 lowercase hex characters of the SHA-256 digest over a canonical sorted-key JSON object (UTF-8, `separators=(",",":")`, no extra whitespace, whole-number floats normalized to ints) containing `"_case_hash_schema": "v2.1"` together with **all 39** normalized **Comparison Conditions** emitted directly by the driver:

```json
[
  "schema_version", "layer", "backend", "workload", "direction", "transport",
  "max_wire", "paths_requested", "path_mode", "streams_requested", "no_tail_repair",
  "rate_mode", "loss_order", "up_rate_mbps", "down_rate_mbps",
  "up_delay_ms", "down_delay_ms", "up_jitter_ms", "down_jitter_ms",
  "up_loss_pct", "down_loss_pct", "up_loss_corr", "down_loss_corr",
  "queue_depth_ms", "burst_bytes", "path_skew", "schedule",
  "target_bytes", "duration_target_s",
  "bg_dl", "short_bytes", "short_interval_ms",
  "bursts", "burst_pause_ms",
  "dgram_bytes", "dgram_count", "dgram_interval_ms",
  "gomaxprocs", "profile_enabled"
]
```

*(Historical 22-field v2.0 records — which contain all 22 base fields and none of the 17 extended fields — omit `"_case_hash_schema"` so they remain isolated in their own namespace. Records missing any required comparison condition are rejected from pairing rather than backfilled or hashed partially.)*

Default comparisons only pair rows with identical `layer`, `backend`, `gomaxprocs`, and `profile_enabled`. Cross-layer runs are retained side-by-side for attribution only. Re-ingested JSONL records MUST recompute `case_hash` from the echoed comparison fields and reject mismatches rather than trusting a stored hash blindly.

## 3. Ingestion & Failure Rejection Rules

A runner or aggregator ingesting JSONL v2 records MUST enforce:

1. **Strict single-line framing**: stdout must contain exactly one JSON object with unique keys and finite numeric values (no multi-line objects, no JSON arrays, no `NaN`/`Infinity`, no interleaved log text). Reject empty output or multi-line stdout.
2. **Verbatim integer `seed` echo**: `record["seed"]` must be an exact `int64` equal to the runner's requested `-seed N` (never parse via float or overwrite the driver's reported seed).
3. **No duplicate key overwrite**: two rows sharing `(host, case_hash, seed, repeat, arm)` in the same run file are a hard rejection error, not a silent last-write-wins overwrite.
4. **No silent zero-fill**: missing required keys are rejected; `null` optional or unavailable fields (`short_*`, `dgram_*`, `bg_*`, `user_cpu_ms_per_mib`, `sys_cpu_ms_per_mib`, `client_min_rtt_ms`) remain `null` and are excluded from quantiles rather than coerced to `0`.
5. **Preserve failed rows**: rows with non-zero exit code, `status != "ok"`, or `bytes_verified == false` MUST be kept in raw JSONL with their `fail_stage` and `error` intact, counted in failure/unpaired totals, and excluded from paired throughput/latency medians.
6. **Negative-control integrity**: when `streams_requested == false`, any row reporting `status == "ok"` or `streams_available == true` is a hard protocol-regression failure.
7. **Capability honesty**: `streams_available == true` does not prove multi-path aggregation or a specific wire generation; multi-path claims require verifying `paths_active >= 2` together with workload-window `emulator_stats`, `route_stats`, and `path_stats` deltas.
