# Bounded `std/fs.read_file` Design

**Status:** Provisional implementation choice for the bootstrap compiler; `design.md` remains a draft.

## Intent

Add useful file input without silently reading an unbounded file or converting operating-system paths and contents to UTF-8. The first supported slice is a single bounded read operation on the currently supported Linux x86-64 native target.

## Approaches

1. **Add a C runtime intrinsic for one bounded read (chosen).** It can use the existing managed byte slices, `Result` representation, and blocked-safe runtime calls without introducing file-handle lifetime rules.
2. **Add `open`/`read`/`close` handles first.** This matches the eventual Reader/Writer design but requires handle ownership, idempotent close, and error-state semantics before a single file can be read.
3. **Read a stat-reported file size directly.** This avoids a temporary growth buffer, but file size can change during the read and does not work for every readable path.

The chosen operation reads until EOF and grows a temporary buffer only up to the caller's explicit limit. The buffer is copied into managed storage after leaving the blocking-safe runtime state.

## API and behavior

```vex
fs.read_file(path: []byte, max_bytes: u64) -> Result<[]byte, i32>
```

- `path` is passed as its exact byte sequence, so Unix paths need not be UTF-8. An embedded NUL returns `Err(EINVAL)`; an empty path follows the host `open` error behavior. Reject paths of `PATH_MAX` bytes or more with `Err(ENAMETOOLONG)` before allocating the NUL-terminated native path copy. Check slice offset/length and terminator arithmetic before pointer arithmetic.
- The operation opens with read-only, close-on-exec, and nonblocking flags, follows ordinary host symlink rules, and uses `fstat` to accept regular files only. Other file types return `EINVAL`, preventing FIFO/device reads from waiting indefinitely. It reads through short reads and interruptions until EOF, and closes the descriptor on every path.
- `max_bytes` is inclusive and must itself fit the managed-object representation (`<= SIZE_MAX - sizeof(VexObject)`); a larger request returns `EOVERFLOW` before opening the path. At the limit, perform a one-byte stack probe without growing the temporary buffer: EOF means success, another byte means `Err(EFBIG)`. A zero-byte file succeeds with a zero limit, while a nonempty file with that limit returns `EFBIG`.
- Open, read, and close failures return their errno in `Err`. A prior read error or synthetic `EFBIG` takes precedence over a subsequent close error. Close is not retried after `EINTR` because descriptor state is unspecified by POSIX.
- The operation uses the runtime's existing blocked-safe transition around open/read/close. The collector may scan stable shadow roots while the caller blocks; the temporary native buffer is outside the managed heap. The operation blocks until EOF, an error, or the byte limit is exceeded. The limit bounds returned and temporary file data, not elapsed time. Runtime allocator exhaustion keeps the existing fatal OOM behavior.
- No file handles, write APIs, path normalization, UTF-8 conversion, cancellation, or additional target support are included.

## Constraints and verification

Use standard-library C and Go only. Keep the compiler layering one-way, preserve equal debug/release safety, and ensure `check`/`build` only compile source. Verify semantic positive/negative cases, formatter stability, MIR/LLVM call shapes, syscall edge cases (short reads, `EINTR`, exact and exceeded limits, close errors, and descriptor cleanup), and Linux native behavior with binary data, a nonzero-offset path slice, missing/empty/oversized files, and GC stress. Document the function as provisional implementation behavior, not a ratified `design.md` contract.
