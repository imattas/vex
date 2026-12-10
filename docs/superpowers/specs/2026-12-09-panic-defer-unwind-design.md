# Runtime panic cleanup design

**Status:** Bootstrap implementation decision against the current design draft.

## Intent

Make recoverable Vex runtime panics run active `defer` calls in dynamic LIFO
order before the root process exits, as required by `design.md` §7. Assertion
failure is an explicit panic and uses the same cleanup path.

## Approaches considered

1. Emit explicit cleanup edges at each LLVM panic branch. This duplicates
   unwind logic and cannot see defers registered in caller frames.
2. Add a setjmp/longjmp frame unwinder. This changes generated frame/root
   ownership and makes the initial single-threaded slice much broader.
3. Track a runtime-global dynamic chain of active defer entries. This reuses
   the existing per-function lists while making cross-frame LIFO order
   visible to the runtime; it is the selected approach for the current
   single-threaded runtime.

## Behavior and constraints

- Each defer entry has distinct links into its function-local list and the
  runtime's dynamic active list. A normal drain requires the entry to be the
  dynamic top, then removes it from both lists. Panic cleanup walks only the
  dynamic link; it never reads or updates a frame-local head in a suspended
  caller frame.
- Panic cleanup does not pop shadow-root nodes for suspended frames. Those
  frames and their root slots remain live on the C stack while callbacks run;
  callback frames push/pop their roots above them. The collector can therefore
  scan the existing roots until termination without reconciling abandoned
  frame state.
- The collector traces payloads on active and currently-running defer lists.
  Defer payloads no longer occupy the frame-local shadow-root stack, because
  panic cleanup cannot safely pop roots owned by abandoned LLVM frames.
- A panic prints and flushes its diagnostic before callbacks, drains active
  entries in LIFO order, flushes callback output, then uses `_Exit(101)`.
  This avoids C `atexit` handlers re-entering runtime state after panic
  cleanup. Fatal runtime failures continue to use their own statuses and may
  skip cleanup.
- A second panic while a deferred callback is already running during panic
  cleanup is fatal: report it, exit 101, and skip the remaining callbacks.
- This slice terminates only the root process. It does not implement task
  failure propagation or cancellation-induced unwinding; those remain
  required when structured tasks are introduced.
- This runtime-global chain is single-threaded. It must move into task-local
  runtime state before concurrent tasks are introduced.

## Out of scope

This does not add recover/catch, FFI unwinding, cancellation unwinding, or
cleanup after OOM/runtime metadata corruption.
