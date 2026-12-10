# Runtime panic cleanup implementation plan

> **For agentic workers:** Execute inline, task by task. Keep the implementation ledger in this file.

**Goal:** Run registered defers in dynamic LIFO order on a Vex runtime panic and give panics one nonzero process status.

**Architecture:** Add a runtime-global active defer chain alongside function-local chains. Track running callbacks separately so GC can trace their payloads without manipulating shadow-root nodes belonging to live or abandoned frames. Panic cleanup drains the active chain, then exits 101; panic during that cleanup is fatal and may skip the rest.

**Tech Stack:** Go tests, embedded C11 runtime, LLVM textual IR, Bash Linux runtime fixtures.

**Spec:** `docs/superpowers/specs/2026-12-09-panic-defer-unwind-design.md`; draft requirements in `design.md` §§2, 7, 8.2, 11.2.

## Global Constraints

- `design.md` is a draft, not a ratified spec.
- Keep debug and release safety behavior identical.
- Preserve exact LIFO cleanup and GC payload reachability.
- The runtime is currently single-threaded; do not imply task-safe global state.
- Do not execute Vex source through `check` or `build`; native execution belongs only to explicit runtime tests.

## Review Focus

- Nested caller/callee defer stacks unwind globally in reverse registration order.
- GC during a deferred callback retains active and currently-running payloads.
- Normal cleanup unlinks entries once and does not rerun them on later panic.
- A panic raised by a deferred callback does not recurse indefinitely or rerun it.
- Assertion failure follows the same cleanup and exit-status contract as safety panics.

## Tasks

### Task 1: Runtime active defer chain

**Files:** `compiler/runtime/runtime_source.txt`, `compiler/runtime/runtime.h`, `compiler/runtime/runtime_test.go`.

- [x] Add a failing C-harness test where two local defer stacks panic and callbacks record global LIFO order; expect status 101.
- [x] Add a failing C-harness test for panic from within a cleanup callback; expect status 101, a secondary-panic diagnostic, and no invocation of the remaining callback.
- [x] Implement local/global entry links, active/running chains, GC marking for both chains, normal unlinking, and panic draining.
- [x] Run runtime tests, including Linux C-harness execution under WSL.

### Task 2: Unify generated panic and assertion behavior

**Files:** `compiler/runtime/runtime_source.txt`, `compiler/runtime/runtime_test.go`, `compiler/codegen/llvm/llvm_test.go`, `compiler/codegen/llvm/llvm.go` only if the ABI declaration or emitted call needs adjustment.

- [x] Update the assertion runtime test to require status 101 after invoking its cleanup-aware panic path.
- [x] Add or update the LLVM test to pin the panic/assert helper calls and `noreturn` control flow.
- [x] Verify debug and release continue routing safety checks through the same `vexrt_panic` implementation.
- [x] Run the runtime and LLVM test packages.

### Task 3: Native regression fixture and records

**Files:** `tests/runtime/defer_panic.vx`, `tests/runtime/smoke-linux.sh`, `tests/runtime/expect-panic.sh`, `tests/runtime/README.md`, `PROGRESS.md`, `DECISIONS.md`, `CONFORMANCE.md`.

- [x] Add a nested-function Vex fixture whose runtime bounds panic prints both cleanup records in LIFO order before status 101; run it with GC stress while each callback allocates.
- [x] Change the native panic helper to check status and diagnostic instead of SIGILL; update silent safety-trap checks to status 101.
- [x] Update docs, including the `std/testing.assert` failure contract and the runtime smoke-suite count.
- [x] Run focused tests, `go vet ./...`, formatting/shell syntax checks, and the explicit Linux runtime test suite.

## Ledger

- Plan started after inspecting `vexrt_panic`, per-function defer lists, GC roots, and the native trap helper. The runtime audit found direct SIGILL termination bypasses active defers; the selected chain design accounts for frame-owned root-stack ordering.
- Implemented a separate runtime-global dynamic defer chain while preserving frame-local heads for normal cleanup. Panic cleanup drains callbacks LIFO, preserves suspended-frame shadow roots, and treats a second panic as fatal; panic exits after flushing with status 101. Updated the native panic helper, fixture and project notes.
- Added forced-GC runtime coverage while active and running defer payloads retain child objects. The native fixture allocates interpolated cleanup messages under `VEX_GC_STRESS=1`.
- Corrected two runtime fixture calls to pass explicit array range views, then ran the full 71-case Linux runtime suite successfully. Windows `go test -count=1 ./...`, `go vet ./...`, and Bash syntax checks pass; the Linux C runtime test binary also passes under WSL.
