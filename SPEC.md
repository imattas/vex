# Specification status

Vex does not yet have a ratified normative language specification. [`design.md`](design.md) is the project design draft and the source of intended behavior; open questions in that draft remain open until resolved. This file records implementation scope and does not turn draft behavior into a guarantee.

## Current implementation

The Go bootstrap compiler lexes, parses, resolves, checks, lowers and emits LLVM IR for a growing language subset. It can link Linux x86-64 native executables. Implemented areas include functions and closures, primitive and aggregate types, generic functions and static interface bounds, arrays and slices, structs and enums, references, match patterns, `Option`/`Result`, error propagation, `defer`, and a precise non-moving mark-and-sweep collector. Each row in the [conformance matrix](CONFORMANCE.md) gives the exact verified subset and evidence; no item marked in progress implies full draft support.

The runtime is single-thread-affine. Task scheduling, channels, synchronization, and cross-task memory transfer are not implemented. The standard library contains compiler/runtime implementations for selected `std/io`, `std/math`, `std/time`, and `std/testing` operations; the broader modules and APIs listed in the draft are not available. Package tooling supports local path dependencies and manually supplied SHA-256-verified gzip-compressed tar archives with checksummed lockfiles; registry resolution and network fetching are not implemented.

The CLI includes project initialization, check/build/run/test, formatting, linting, documentation, benchmarking, dependency editing, cleaning, and an LSP server. Native code generation supports only Linux x86-64; Windows currently supports bootstrap compiler development and Go tests. Consult [`PROGRESS.md`](PROGRESS.md) for current implementation status and [`ROADMAP.md`](ROADMAP.md) for incomplete milestones.

## Language details verified today

Positive and negative examples live under [`examples`](examples), including [`examples/compile-fail`](examples/compile-fail/README.md). Runtime behavior is exercised by [`tests/runtime`](tests/runtime/README.md). The conformance matrix records parser, type checker, formatter, MIR, backend and runtime evidence separately. Where those layers differ, the implementation does not claim end-to-end support.

Some syntax questions remain unresolved. The current compiler implements a recursive subset of named enum-payload field patterns: typed literals, bindings, `_`, nested named structs, tuples, and qualified enum variants. Sema applies bounded constructor coverage and requires a fallback when the matrix cannot be proven exhaustive. This subset is recorded in [D-0123](DECISIONS.md#d-0123--pattern-forms-inside-named-enum-payload-fields) and [D-0135](DECISIONS.md#d-0135--extend-named-enum-payload-patterns); it does not settle the full draft pattern space or ratify the syntax.

Before a 0.1 language release, the project still needs a reviewed machine-readable grammar, ratified normative semantics, a compatibility policy, a license decision, and a complete conformance audit. This document is an implementation status guide, not that specification.
