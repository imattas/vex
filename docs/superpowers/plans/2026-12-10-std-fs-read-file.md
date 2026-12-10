# `std/fs.read_file` Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use `superpowers:executing-plans` or `superpowers:subagent-driven-development` to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Implement a provisional bounded byte-oriented file read on Linux x86-64, with explicit errno results and end-to-end verification.

**Architecture:** Register `std/fs` as a standard module and resolve `fs.read_file` as a typed semantic intrinsic. Lower it as a verified MIR call to a C runtime helper that performs bounded blocking I/O into temporary native storage and copies completed bytes into the managed heap.

**Tech Stack:** Go bootstrap compiler, typed MIR, LLVM IR, embedded C11 runtime, standard library only.

**Spec:** `design.md` §12; detailed provisional behavior in `docs/superpowers/specs/2026-12-10-std-fs-read-file-design.md`.

## Global Constraints

- Keep `design.md` a draft; label API decisions provisional.
- Keep dependencies in `go.mod` minimal and prefer the standard library.
- Preserve source/diagnostics -> frontend -> resolution/types -> HIR/MIR -> backend/linker layering.
- Source spans remain zero-based, half-open byte offsets.
- Preserve equal debug/release safety semantics.
- Do not execute Vex source in `check` or `build`; only explicit runtime tests may execute it.
- Update `PROGRESS.md`, `CONFORMANCE.md`, and `DECISIONS.md` as verification lands.

## Review Focus

- A file exactly at the inclusive byte limit succeeds, while one byte over returns `EFBIG` without truncation. A requested limit beyond `SIZE_MAX - sizeof(VexObject)` returns `EOVERFLOW` before opening.
- `max_bytes == 0` distinguishes an empty file (`Ok([]byte)`) from a nonempty file (`Err(EFBIG)`).
- Interrupted and short reads continue correctly; read and close failures preserve the defined errno precedence and close descriptors.
- Arbitrary non-NUL path bytes and nonzero-offset path slices work without UTF-8 conversion; embedded NUL returns `EINVAL`.
- Paths at or above Linux `PATH_MAX` return `ENAMETOOLONG` before temporary allocation. Non-regular files are rejected with `EINVAL`; open uses `O_NONBLOCK` so FIFO paths cannot hang.
- Managed result bytes remain valid through GC stress, including while later allocations occur; blocked-safe calls keep managed roots stable during file I/O.

---

### Task 1: Standard module and semantic API

**Files:**
- Modify: `compiler/stdlib/modules.go`, `compiler/stdlib/modules_test.go`
- Modify: `compiler/sema/checker.go`, `compiler/sema/checker_test.go`
- Create: `examples/fs_read_file.vx`, `examples/compile-fail/fs_read_file_wrong_arity.vx`, `examples/compile-fail/fs_read_file_wrong_type.vx`
- Modify: `examples/compile-fail/README.md`

**Interfaces:**
- Produces `stdlib.Filesystem` and default alias `fs` for `std/fs`.
- Produces semantic target `fs.read_file` with exact parameter types `[]u8, u64` and result `Result<[]u8, i32>`.

- [x] Add standard-module metadata and positive/negative API tests. Include a positive example and compile-fail examples for wrong arity and wrong path/limit types.
- [x] Run the focused tests and confirm the new API tests fail because `std/fs` is unsupported.
- [x] Implement alias tracking, argument checking, typed `Result` instantiation, and used-import tracking.
- [x] Run `go test ./compiler/stdlib ./compiler/sema -count=1`; both packages pass.
- [x] Verify `vex fmt --check` accepts the new examples and output is idempotent.

### Task 2: Bounded C runtime operation

**Files:**
- Modify: `compiler/runtime/runtime.h`, `compiler/runtime/runtime_source.txt`, `compiler/runtime/runtime.go`
- Modify: `compiler/runtime/runtime_test.go`

**Interfaces:**
- Produces `int32_t vexrt_fs_read_file(const unsigned char *path_data, size_t path_start, size_t path_len, uint64_t max_bytes, VexString *out)`.
- Increments runtime ABI from 10 to 11.

- [x] Add C-harness tests through private open/read/fstat/close/allocation seams for NUL/empty/overlong paths, `EINTR`, short reads, EOF, zero/exact/over limit, unrepresentable limits, non-regular file rejection, read and close errors, errno precedence, and descriptor cleanup.
- [x] Run the focused runtime tests and confirm they fail because `vexrt_fs_read_file` is undeclared/unimplemented.
- [x] Implement checked `PATH_MAX`-bounded path copying, bounded temporary-buffer growth with a one-byte stack probe at the limit, regular-file validation, blocked-safe transitions, close/error precedence, and managed-result copying.
- [x] Run `go test ./compiler/runtime -count=1`; the package passes.

### Task 3: Verified MIR and LLVM lowering

**Files:**
- Modify: `compiler/mir/verify.go`
- Modify: `compiler/codegen/llvm/llvm.go`, `compiler/codegen/llvm/llvm_test.go`
- Modify: `compiler/runtime/runtime_test.go` ABI-helper fixtures as required.

**Interfaces:**
- Consumes semantic call target `fs.read_file` and emits an `OpCall` with argument types `[]u8, u64` and result `Result<[]u8, i32>`.
- LLVM constructs the result enum from errno and the managed byte view returned by the runtime helper.

- [x] Add MIR verifier and LLVM IR tests for argument layout, runtime call, success payload, and errno variant; run them and confirm failure before lowering exists.
- [x] Implement verifier signature checks and the LLVM intrinsic lowering/declaration.
- [x] Run `go test ./compiler/mir ./compiler/codegen/llvm -count=1`; both packages pass.

### Task 4: Native behavior and status records

**Files:**
- Create: `tests/runtime/fs_read_file.vx`, `tests/runtime/fs_read_file/` fixtures as needed
- Modify: `tests/runtime/smoke-linux.sh`, `tests/runtime/README.md`
- Modify: `design.md`, `PROGRESS.md`, `CONFORMANCE.md`, `DECISIONS.md`, `README.md`

- [x] Add Linux native cases for binary content, nonzero-offset byte-path views, empty/missing/over-limit files, and managed results under normal and GC-stress execution; the smoke harness creates its fixture files explicitly.
- [x] Run the native smoke cases and confirm the positive/negative runtime behaviors match the design document.
- [x] Document the provisional API and its limits; update the conformance row without claiming full filesystem support.
- [x] Run `go test ./... -count=1`, `go vet ./...`, `git diff --check`, and the relevant Linux native smoke command; all pass with WSL's `GOFLAGS=-buildvcs=false` for the full Linux suite.
- [x] Review the complete diff for safety, ABI consistency, documentation accuracy, and accidental Vex execution during `check`/`build`.
