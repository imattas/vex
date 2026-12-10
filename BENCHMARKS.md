# Vex benchmark plan

This document records the performance targets and measurement methods from `design.md` §17. Targets are not measured results. Actual observations below are labeled with their environment and limitations; no design target is claimed met from the current WSL2 measurements.

## Targets and methods

| Metric | Initial target (verbatim) | Measurement method | Actual result |
|---|---|---|---|
| Small hello build | `< 2 seconds cold, < 300 ms warm check` | Measure wall time, including compiler subprocesses. Report cold build and warm check separately. | WSL2 `examples/sum.vx` check median 62.641 ms, p95 134.325 ms; fresh-output build median 207.275 ms, p95 280.210 ms. Neither is the specified warm-check/cold-build protocol. |
| Frontend throughput | `>= 100k source lines/sec` | Measure parse + check over both a synthetic corpus and a real corpus. Record corpus identity and source line count. | Not measured |
| Minimal process startup | `< 20 ms` | Repeated process launch on the same host; report the sample distribution. | WSL2 embedded-fixture launch median 0.684 ms, p95 0.770 ms, 30 samples; not the prescribed workstation baseline. |
| Minimal executable | `< 5 MiB stripped on Linux` | Measure stripped executable size; include the linked Vex runtime and report dynamic dependencies. | Embedded minimal fixture: 18,800 stripped bytes; glibc dependency. WSL2 observation, not a workstation baseline. |
| Integer loop execution | `Within 2x optimized C on selected kernels` | Compare selected kernels against equivalent optimized C with equivalent semantics, including checks. | Not measured |
| HTTP throughput | `>= 70% of equivalent Go service by 0.4` | Compare equivalent services using the same concurrency, payload, timeouts and CPU budget. | Not measured |
| Task scaling | `>= 10k idle tasks after M:N milestone` | Measure RSS and scheduler latency, not just virtual memory. Only measure after the M:N milestone. | Not measured |
| Channel throughput | `>= 1M small messages/sec on benchmark host` | Measure SPSC and contended cases separately. | Not measured |
| GC pause | `Measure baseline; p99 < 10 ms for 64 MiB live heap stretch goal` | Use an allocation-heavy mixed workload; report baseline and pause distribution for a 64 MiB live heap. | Not measured |
| Reproducibility | `Identical binary hash across clean builds in pinned environment` | Compare hashes from clean builds in a pinned environment, with path remapping and timestamp control. | Not measured |

## Shared measurement protocol

- Use a documented contemporary x86-64 Linux workstation for the baseline. Keep hardware, OS image, toolchain versions, workload and input consistent within each comparison.
- Benchmark compilation and runtime separately. For a cold build, start from a clean output directory and an empty Vex build cache; record whether the OS page cache was also cleared. For a warm check, run the same unchanged input once to populate caches, then measure checks without editing files or clearing caches. Do not label a run cold if only the Vex output directory was cleaned while compiler or OS caches remained warm.
- State the timing boundary. Build timing starts immediately before launching `vex build` and ends when the process exits after linking. Warm check timing covers one `vex check` process, including startup and file loading. Process startup timing launches the same minimal executable directly and ends after process exit; report whether child process creation is included. Runtime kernel timing covers only the program execution interval after process startup, using an internal timer or an explicitly documented external boundary.
- Run at least 30 timed samples after any documented warmup, unless the metric's method requires a different count. Preserve every raw sample; report count, median and p95. Randomize comparison order where practical, and run comparisons on the same host under the same CPU governor and background-load conditions.
- Identify exact input sources. Synthetic frontend corpora must record generator version/seed, file count, source line count and byte size. Real corpora must record repository/revision and included file list. HTTP and channel tests must specify payload sizes, request/message mix, concurrency, duration, timeouts and CPU limits. GC tests must specify heap size, live-set construction and allocation rate.
- For RSS, record the collection tool, sampling interval and whether children are included; use peak resident set size, not virtual size. For binary size, record the strip command, artifact path and dynamic dependencies. For reproducibility, use two clean builds in separate checkout paths, record path-remapping flags and compare SHA-256 hashes.
- Use Go and a comparable C implementation as context where appropriate; choose equivalent workloads and avoid selectively chosen marketing baselines.
- Profile CPU, heap, allocation rate, scheduler queues and GC phase durations when relevant. Runtime metrics are opt-in and must not collect application payloads.
- Prioritize correctness over target numbers. Treat regressions as a reason for review, not an automatic reason to weaken safety.

## Recorded measurement

The three harness runs were collected on 2026-12-10 under WSL2 on an AMD Ryzen 7 7800X3D host with 8 logical CPUs and 31.1 GiB reported memory, Linux kernel `6.18.58.1-microsoft-standard-WSL2`, Go 1.27.4 and LLVM 21.1.8. Each used 3 warmups and 30 timed samples. Startup-size built the harness's embedded two-line minimal no-op fixture, stripped it, then timed direct launches through exit: median **683,878 ns (0.684 ms)**, p95 **769,565 ns (0.770 ms)**, peak child RSS **5,476,352 bytes**, stripped size **18,800 bytes**, and glibc dependency. The `check` run used `examples/sum.vx` (SHA-256 `9598a1d659d82015250f3cc4ce2927fff97aa40a0459963e90f2be903bfa7bbd`) and measured process-inclusive CLI time: median **62.641 ms**, p95 **134.325 ms**, peak child RSS **11,653,120 bytes**. The `build` run used the same source and measured `vex build --no-cache` to fresh outputs: median **207.275 ms**, p95 **280.210 ms**, peak child RSS **103,280,640 bytes**. OS caches were uncontrolled. These are WSL2 observations, not a baseline Linux workstation result or evidence that design targets are met. Check/build compile the source but do not execute it; startup-size executes only the embedded no-op fixture.

Raw samples and environment metadata: [startup-size](benchmark-results/startup-size-wsl-2026-12-10.json), [check](benchmark-results/check-sum-wsl-2026-12-10.json), and [build](benchmark-results/build-sum-wsl-2026-12-10.json). These artifacts do not record a Vex revision identifier because this checkout has no usable commit metadata.

## Supported harness

The benchmark runner is available as `vex bench` and as a standalone Go harness. In a project directory, the CLI defaults to checking `src/main.vx`; outside a project it defaults to `examples/sum.vx`. For example:

```sh
vex bench --mode check --samples 30 --warmup 3
```

The command writes one JSON record under `benchmark-results/` by default. Pass `--output path.json` to choose another location. The JSON contains each elapsed sample, sample count, median, nearest-rank p95, peak child RSS where the host provides it, source hash/size/line count, CLI arguments, host and toolchain metadata, and the repository commit/dirty state when Git is available. The source identity path is root-relative when the source is inside `--root`; outside sources use `external/<basename>`, with the SHA-256 distinguishing contents without recording a host-specific absolute path. The recorded command replaces the executable with `vex`, source with its normalized identity, and temporary output paths with placeholders; rerun using the documented mode and flags rather than treating those placeholders as literal arguments. Record and retain this JSON with the benchmark review. The standalone form remains available with `go run ./scripts/bench --vex ./bin/vex --mode check --source examples/sum.vx --samples 30 --warmup 3`.

Currently supported modes:

- `check`: times a new CLI process running `vex check` on a source file. It includes CLI startup and source loading, so it is a process-inclusive check measurement, not a frontend-only throughput result.
- `build`: times a new CLI process running `vex build --no-cache` to a fresh output location on each run. It includes compile and link without reusing Vex's native artifact cache; OS caches are uncontrolled.
- `startup-size`: Linux x86-64 only. Builds the CLI's embedded minimal no-op fixture once in release mode, strips it, reports its size and dynamic dependencies, then times direct process launches through exit. This mode never builds or runs project source. Build time is excluded from startup samples, and the embedded fixture works when invoked from an installed CLI or an ordinary project directory.

Each mode runs three untimed warmups and then 30 timed samples by default; set `--warmup` and `--samples` to change those counts. These modes do not control OS page cache, so they do not establish the design's cold-build or warm-check targets. The harness does not yet measure frontend-only throughput, HTTP, integer kernels, task scaling, channel throughput, GC pauses, or reproducibility. Keep those targets at **Not measured** until their workloads and methods are implemented. Harness output is evidence for review, not a claim that a target is met.

## Result record

Create one record for each metric, workload and configuration. Use `Not measured` for every result field until measurements are actually collected; do not infer values from targets.

| Field | Value |
|---|---|
| Metric and workload | Not measured |
| Actual result / units | Not measured |
| Target | Copy the exact target from the table above |
| Hardware (CPU/model, cores, RAM) | Not measured |
| OS and version / kernel | Not measured |
| Compiler, runtime, LLVM, linker and benchmark tool versions | Not measured |
| Vex commit | Not measured |
| Build and runtime flags | Not measured |
| Cache state (warm/cold) | Not measured |
| Input, corpus or service configuration | Not measured |
| Sample count | Not measured |
| Median | Not measured |
| p95 | Not measured |
| Peak RSS | Not measured |
| Other metric-specific data (e.g. binary size, dynamic dependencies, hash) | Not measured |
| Comparison implementation and version, if applicable | Not measured |
| Raw samples / artifact location | Not measured |
| Date and notes | Not measured |

