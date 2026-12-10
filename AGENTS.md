# Engineering notes

- `design.md` is the project design draft and the source of intended language behavior. It is not yet a ratified normative specification.
- Vex is an independent project. Do not add K18Labs references, branding, or dependencies.
- The bootstrap compiler is Go; keep dependencies in `go.mod` minimal and prefer the standard library.
- Keep compiler layers one-way: source/diagnostics -> lexer/parser/AST -> resolution/types -> HIR/MIR -> backend/linker. Frontend packages must not import code generation.
- Source spans are zero-based, half-open byte offsets. Convert to line/column only for display or protocols that require it.
- Every accepted language feature needs positive and negative examples, diagnostics, formatting behavior, and tests before it is marked verified.
- Debug and release builds must preserve the same safety semantics. Never claim support for a backend, platform, runtime feature, or benchmark without evidence.
- Do not run Vex source as part of `check` or `build`; only explicit `run`, `test`, doctest, or `bench --mode=startup-size` commands may execute it. The startup-size benchmark may execute only the embedded minimal no-op fixture, never project source.
- Record implementation status and architectural choices in `PROGRESS.md` and `DECISIONS.md` as work lands.

