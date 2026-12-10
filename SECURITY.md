# Security Policy

**Status:** Draft for the Vex design. Vex is a proposed language and toolchain; this document does not claim that an implementation, release process, or security program is currently operational.

## Reporting a vulnerability

Please do not include sensitive vulnerability details in a public issue or discussion. The project owner has not yet established a private reporting contact or channel. Before accepting security reports or publishing releases, the project owner should add a monitored private contact here and define how reports are acknowledged and coordinated.

No contact address or reporting channel is currently designated. This document does not promise response or fix timelines. If you have a concern, avoid sharing exploit details publicly until the project owner publishes a private reporting route.

## Security boundaries

Vex is not designed to be a sandbox. A Vex program runs with the operating-system permissions of its process. Running untrusted Vex programs, tests, examples, build tools, or generated executables requires an external isolation boundary chosen by the operator.

The design intends memory and type safety for safe Vex code, conditional on the correctness of the compiler and runtime. This is a design goal, not a formal verification claim or a guarantee about an existing implementation. Unsafe code and foreign-function interfaces (FFI) cross explicit trust boundaries; their contracts, foreign libraries, and native code can undermine Vex-level safety. The design also does not promise protection from deadlocks, resource exhaustion, logic errors, or every side channel.

The proposed trusted computing base includes the compiler, LLVM, linker, runtime, operating system, native libraries, and explicitly trusted build tools. A flaw or compromise in these components can affect build integrity, executable behavior, or memory safety.

## Dependencies and build safety

The lockfile records SHA-256 checksums for local path dependencies and source archive hashes for manually supplied archives. `vex add --archive` uses the bounded gzip-compressed tar extractor before installing under `.vex/packages`; registry acquisition is not implemented. A verified dependency may still be malicious. Registry governance and broader dependency integrity remain incomplete; this policy does not assert that any dependency has been audited.

The proposed build flow has no implicit build scripts, uses direct argument-vector subprocess invocation, and avoids automatic network access during `check` and `build` unless dependency fetching is explicitly enabled. Compiler checks and builds are not intended to execute source programs, except for restricted deterministic constant evaluation. Tests and examples execute code when explicitly run. These are planned behaviors, not verified properties of a shipped toolchain.

The design calls for minimal Go dependencies and vendoring or verified module sums. It also proposes pinned external LLVM tools, reproducible release checks, checksums, and signed artifacts once signing infrastructure exists. Contributors and operators should treat toolchain binaries, native dependencies, package archives, and build scripts as trusted inputs and obtain them through verified sources when available.

## Supported features and release status

This project is a design draft. There are no supported Vex releases or stable platforms identified by this policy. Linux x86-64 is a proposed first host and target; other targets are deferred or proposed. A platform should not be treated as stable until the project owner publishes supported release details and the implementation meets them.

The MVP roadmap does not yet include garbage collection or concurrency, and later features are conditional on implementation and validation. Do not rely on proposed features or examples as evidence of security properties. In particular, safe-code memory-safety goals, race-safety rules, precise garbage collection, package verification, sanitizers, fuzzing, and reproducible builds must not be represented as completed until the corresponding implementation and evidence are available.

## Handling and disclosure

The design calls for security updates to include regression tests and release notes appropriate to disclosure timing. A coordinated disclosure process, supported-version policy, security contact, and release cadence remain to be established by the project owner. Do not assume a response timeline or supported-release window until one is published.
