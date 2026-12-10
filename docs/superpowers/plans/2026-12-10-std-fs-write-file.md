# `std/fs.write_file` Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans or superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Implement and verify provisional byte-oriented create-or-truncate file writes on Linux x86-64.

**Architecture:** Register a typed `fs.write_file` intrinsic, verify its MIR signature, lower it to an errno result through LLVM, and implement full regular-file writes in the embedded C runtime. The runtime copies the path before entering blocked-safe state and writes the immutable managed data slice without conversion.

**Tech Stack:** Go bootstrap compiler, typed MIR, LLVM IR, embedded C11 runtime; standard library only.

**Spec:** `docs/superpowers/specs/2026-12-10-std-fs-write-file-design.md`.

## Global Constraints

- Keep `design.md` a draft and mark the API provisional.
- Keep compiler layering one-way and dependencies minimal.
- Keep spans zero-based, half-open byte offsets.
- Preserve debug/release safety semantics.
- `check` and `build` must compile only; only explicit `run` or tests may execute Vex source.
- Update `PROGRESS.md`, `CONFORMANCE.md`, and `DECISIONS.md` as work lands.

## Review Focus

- Binary contents, including NUL and non-UTF-8 bytes, are written unchanged.
- Short writes and `EINTR` complete successfully; zero progress returns `EIO`.
- Write errors beat close errors, and every opened descriptor is closed exactly once.
- Invalid paths and non-regular files return clear errno without unbounded blocking or truncating a special file.
- Managed data remains valid through the blocked-safe syscall interval and later GC.

---

### Task 1: Module registration, semantics, and examples

**Files:** `compiler/stdlib/modules.go`, `compiler/sema/checker.go`, their tests, and positive/negative `examples/` fixtures.

**Interface:** `fs.write_file([]byte, []byte) -> Result<void, i32>`; unsupported `std/fs` operations continue to diagnose.

- [x] Write positive and negative semantic tests for arity and argument types; observed `VX-T024` before adding the operation.
- [x] Add semantic dispatch, byte-slice type checks, and typed `Result<void, i32>` behavior using existing module alias/use tracking.
- [x] Add formatted positive and compile-fail examples; verified `VX-T020` and `VX-T027` diagnostics.
- [x] Run focused standard-library, sema, and formatter tests.

### Task 2: Runtime ABI and syscall contract

**Files:** `compiler/runtime/runtime.h`, `runtime.go`, `runtime_source.txt`, `runtime_test.go`.

**Interface:** `int32_t vexrt_fs_write_file(path_data, path_start, path_len, data, data_start, data_len)`.

- [x] Add a syscall-seam C harness for path validation, exact flags/mode, regular-file check before ftruncate, EINTR/short writes, zero progress, truncate/write/stat errors, close-error precedence, and one close.
- [x] Run the harness and observe failure because the helper is not implemented.
- [x] Implement checked byte-path copying, nonblocking open, regular-file validation, descriptor-based ftruncate, blocked-safe full-write loop, and one-shot close handling.
- [x] Bump runtime ABI to 12; focused runtime tests pass on Windows and Linux x86-64.

### Task 3: MIR/LLVM and native end-to-end coverage

**Files:** MIR verifier and tests, LLVM lowering and tests, runtime fixtures and Linux smoke harness.

**Interface:** `fs.write_file` is a safepointing MIR call returning `Result<void, i32>`.

- [x] Add MIR verifier and LLVM IR tests for the exact argument/result shape and typed error/success packaging.
- [x] Implement exact argument/result validation and map runtime errno to `Err`, success to `Ok`.
- [x] Add native round-trip cases for binary output, create, replacement/truncation, symlink following, missing parent, and GC stress; debug and release cases pass.
- [x] Update design implementation notes, progress, conformance, decisions, and runtime README.
- [x] Run Windows and Linux full Go suites, vet, formatter checks for changed Vex files, and filtered Linux runtime cases; all pass.
