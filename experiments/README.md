<!-- SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0 -->

# Single-Variable Experiments (`experiments/`)

This repository is a thin experimental harness over pinned upstream `tsubasa` commits. Do not fork or re-implement the full upstream transport stack inside this tree; instead, isolate every candidate optimization or hypothesis as a self-contained single-variable experiment under `experiments/<name>/`.

## Directory Layout

```text
experiments/
└── <experiment-name>/
    ├── README.md        # Hypothesis, baseline SHA, metric target, retirement rule
    ├── baseline.sha     # Exact pinned upstream commit SHA the patch applies to
    ├── patch.diff       # Minimal unified diff against baseline.sha (single variable only)
    └── cases.json       # Minimal scenario set that reproduces the gap and guards regressions
```

## Rules for Adding an Experiment

1. **One variable per directory**: Each `patch.diff` must test a single well-defined mechanism (e.g., an FEC decoder kernel or one congestion/scheduler change). Never bundle unrelated changes in one patch.
2. **Evidence before patching**: Before creating an experiment, collect paired A/B data on unmodified upstream binaries via `drivers/relaybench` showing a reproducible bottleneck (after ruling out emulator/socket overflow and CPU saturation).
3. **Exact provenance**: Record the full 40-char `baseline.sha` and pass `patch_sha` (e.g., `sha256sum patch.diff`) into `relaybench` via `-ldflags` during builds. Never apply `patch.diff` directly onto the shared upstream mirror — always stage a fresh temporary archive checkout.
4. **License & attribution**: Upstream-derived patches stay under `PolyForm-Noncommercial-1.0.0` and preserve the repository `NOTICE`. Keep all files free of private hostnames, IPs, or personal identifiers.
5. **No frame-number collisions**: Never reuse legacy lab wire frame types against current upstream wire protocols without an explicit isolated protocol experiment.

## Retirement Conditions

An experiment directory MUST be retired (marked archived or removed, while keeping its regression cases in the test suite) as soon as **any** of the following holds:

1. **Upstream subsumed**: Upstream `tsubasa` merges equivalent or superior functionality and the delta against the new pinned SHA disappears.
2. **Gain vanishes**: Multi-seed paired benchmarks across target workloads show no statistically meaningful gain (or regression in overhead/tail latency/CPU) under realistic conditions.
3. **Non-reproducible**: The claimed improvement cannot be reproduced across independent seeds or target hardware after controlling for socket drops and CPU steal.
4. **Incompatible rebase**: Upstream architecture shifts make the hypothesis obsolete rather than merely requiring a mechanical rebase.
