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

## Design Rules

1. **Public driver first**: Only write a probe when `drivers/relaybench` reveals a reproducible end-to-end difference that cannot be attributed from JSONL v2 metrics, `path_stats`, or `pprof`.
2. **Use upstream's own test harness**: Prefer calling upstream's native same-package helpers (such as `pair` or `way`) rather than inventing synthetic link shims that omit packet lifetime copies, capability flags, or path accounting.
3. **Never confuse probe metrics with end-to-end results**: Same-package probes bypass real sockets, outer encryption, kernel batching (GSO/GRO), and real multi-path UDP routing. Use probes only for root-cause attribution, never as a replacement for `relaybench` or deployment-layer verification.
4. **No cross-version drift**: Pin the exact upstream SHA in the probe's `README.md`. Probes are not required to compile across arbitrary upstream refactors.

## Retirement Conditions

Retire (archive or remove) a probe once:
- The underlying mechanism question is answered and captured in an end-to-end regression case under `drivers/relaybench` or `manifests/`.
- Upstream internal APIs drift past the pinned SHA and no active investigation depends on the probe.
- The anomaly is fixed or invalidated by new upstream releases.
