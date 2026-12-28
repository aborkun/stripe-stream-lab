<!-- SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0 -->

# Same-Package Mechanism Probes (`probes/`)

`drivers/relaybench` tests unmodified upstream through its public `relay` API boundary. Because Go forbids external modules from importing `internal/*` packages, fine-grained diagnostics into internal timers, stripe state, reordering, or per-path accounting belong here as temporary same-package `*_test.go` probes.

## Directory Layout

```text
probes/
└── <pkg>/                   # Mirrors upstream package path, e.g. probes/stream/ or probes/fec/
    ├── README.md            # Specific question investigated, pinned upstream SHA, exit criteria
    └── <probe>_test.go      # Standalone *_test.go copied into a staged upstream checkout
```

## How to Run a Probe

Never edit the read-only upstream mirror directly. Copy the pinned upstream commit into a temporary staging directory, drop the probe file into the matching package directory, and run with `GOWORK=off`:

```bash
# Example (staged temporary checkout; point STAGE at a fresh temporary directory)
STAGE="$(mktemp -d)"
cp probes/stream/example_probe_test.go "$STAGE/internal/stream/"
(cd "$STAGE" && GOWORK=off go test -v -run TestExampleProbe ./internal/stream)
```

## Upstream `v313.42+` Test Surface Note (`d2890dc`)

In `v313.42` (`d2890dc`), upstream `AFK-in-RL/tsubasa` pruned most internal unit-test files from the public repository:

- **`internal/stream/` (`conn_test.go`, `way_test.go`) SURVIVED**: native helpers such as `pair()`, `simLink`, `way`, and `fresh()` remain available for `probes/stream/` probes.
- **`internal/cc/`, `link/`, and `sizing/` `*_test.go` files WERE DELETED**: `cc_test.go`, `chance_test.go`, `ack_test.go`, `fields_test.go`, `link_test.go`, and `sizing_test.go` no longer exist in `v313.42+`. Any probe targeting `internal/cc/`, `link/`, or `sizing/` on `v313.42+` **MUST be 100% self-contained** (define its own minimal clock/harness helpers rather than assuming upstream `pair` or `msec` test helpers exist).
- **`internal/fec/`**: only `fec_test.go` survives.
- **Upstream `CONTRIBUTING.md` short-test rule**: when promoting findings from `probes/` into an upstream PR against `AFK-in-RL/tsubasa`, keep tests short, targeted, and inside an existing `*_test.go` file (ask the maintainer first if no appropriate test file exists; keep long diagnostics and parameter sweeps here in `probes/`).

## Design Rules

1. **Public driver first**: Only write a probe when `drivers/relaybench` reveals a reproducible end-to-end difference that cannot be attributed from JSONL v2 metrics, `path_stats`, or `pprof`.
2. **Match surviving upstream helpers; stay self-contained where pruned**: Inside `internal/stream/`, prefer calling upstream's surviving `pair` / `way` helpers so packet lifetime copies, capability flags, and path accounting stay faithful. Inside `internal/cc/`, `link/`, and `sizing/` (where `v313.42` deleted `*_test.go`), make probes 100% self-contained.
3. **Never confuse probe metrics with end-to-end results**: Same-package probes bypass real sockets, outer encryption, kernel batching (GSO/GRO), and real multi-path UDP routing. Use probes only for root-cause attribution, never as a replacement for `relaybench` or deployment-layer verification.
4. **No cross-version drift**: Pin the exact upstream SHA in the probe's `README.md`. Probes are not required to compile across arbitrary upstream refactors.

## Retirement Conditions

Retire (archive or remove) a probe once:
- The underlying mechanism question is answered and captured in an end-to-end regression case under `drivers/relaybench` or `manifests/`.
- Upstream internal APIs drift past the pinned SHA and no active investigation depends on the probe.
- The anomaly is fixed or invalidated by new upstream releases.
