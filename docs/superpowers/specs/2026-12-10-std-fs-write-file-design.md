# Provisional `std/fs.write_file` Design

**Status:** Provisional bootstrap API; `design.md` remains a draft.

## Intent

Add a byte-preserving whole-file write operation that complements bounded `fs.read_file` without hiding whether an existing file is replaced.

## API

```vex
fs.write_file(path: []byte, data: []byte) -> Result<void, i32>
```

The call creates a missing file or truncates and replaces the contents of an existing regular file. It does not append, create parent directories, promise atomic replacement, or provide crash durability. Existing symlink behavior follows the host `open` operation.

Paths and data are raw byte slices; neither is converted to UTF-8. Embedded NUL in a path returns `EINVAL`; paths at or above Linux `PATH_MAX` return `ENAMETOOLONG`. The implementation uses `O_WRONLY | O_CREAT | O_CLOEXEC | O_NONBLOCK` with mode `0666` subject to the process umask, then uses `fstat` to accept regular files only. It truncates the already-opened descriptor with `ftruncate(fd, 0)` only after validation; this binds truncation and subsequent writes to the same object even if the path is renamed. Existing symlinks are followed as by the host `open` call. Non-regular files return `EINVAL` without truncation; ordinary open errors such as a FIFO without a reader may be returned by the host.

After successful truncation, write until the entire input slice is written. Retry `EINTR` for `ftruncate` and `write`, accept short writes, and map zero write progress to `EIO`. Use chunks no larger than `SSIZE_MAX`. Close every successfully opened descriptor exactly once; a truncation or write error takes precedence over a later close error. Do not retry `close` after `EINTR`. Open/metadata/truncate/write/close occur inside the runtime's blocked-safe state after copying the path; Vex-managed input storage stays stable because the runtime does not move objects. Return errno through `Err`; no implicit string conversion or append behavior is provided.

## Limits

This convenience function is Linux x86-64 only and may leave an empty or partially written file if truncation or writing fails after opening. It does not provide atomic visibility or durability. Callers that need those guarantees need a future explicit atomic-replacement API. File handles and general Reader/Writer abstractions remain separate.
