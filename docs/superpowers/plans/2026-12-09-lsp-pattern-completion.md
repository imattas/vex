# LSP Pattern Binding Completion Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Complete names introduced by the active match pattern in statement and expression match scopes.

**Architecture:** Walk the existing parser AST in `cmd/vex/lsp.go`. Add pattern bindings only when the cursor lies within their arm scope, and filter `_` and unit-variant names. Keep the feature same-buffer and preserve existing completion ordering.

**Tech Stack:** Go standard library; Vex parser AST; existing LSP transcript/unit tests.

**Spec:** `design.md` §§3, 5, 6; `docs/superpowers/specs/2026-12-09-lsp-pattern-completion-design.md`.

## Global Constraints

- Keep compiler package layers one-way.
- Keep source spans zero-based, half-open byte offsets; LSP positions remain UTF-16.
- Add tests for each supported behavior and state only the verified subset in `PROGRESS.md` and `CONFORMANCE.md`.
- Do not add dependencies or change language semantics.

## Review Focus

- A sibling arm's bindings must never appear at the cursor.
- Resolved unit enum variants and `_` must not be offered as locals; without a resolved type after parser recovery, preserve plausible binding candidates instead of globally filtering enum names.
- Pattern bindings must be visible in the arm guard and result expression.
- A binding name that collides with an unrelated enum variant must remain available; parser-recovery fallback must not hide plausible bindings.
- Nested expression traversal must not leak bindings outside their match arm.
- Incomplete tokens and astral characters must preserve current prefix/offset behavior.

---

### Task 1: Statement arm bindings

**Files:** `cmd/vex/lsp.go`, `cmd/vex/lsp_test.go`.

- [x] Test and implement direct/payload binding visibility in the active statement arm; verify sibling isolation and unit-variant filtering.

### Task 2: Expression arm bindings

**Files:** `cmd/vex/lsp.go`, `cmd/vex/lsp_test.go`.

- [x] Add failing completion tests for an expression match guard and value, nested in a normal statement expression.
- [x] Run `go test ./cmd/vex -run TestLSPCompletionIncludesExpressionMatchBindingsInGuardsAndValues -count=1`; both guard and value assertions failed before implementation.
- [x] Implement recursive expression walking for statement expressions and expression-match arms; add bindings only within the matching arm guard/value/block, filtering variants by the resolved scrutinee enum and preserving names when type information is absent.
- [x] Add regressions for collisions with unrelated enum variants and parser-recovery fallback; observe the former fail before narrowing variant filtering.
- [x] Fix the independent review's important finding with a RED→GREEN regression proving a binding is not filtered by another enum's variant; run the full suite.
- [x] Run focused LSP completion tests and the full `go test -count=1 ./...` suite; both passed.
- [x] Update `PROGRESS.md`, `CONFORMANCE.md`, and `DECISIONS.md` with the exact supported scope.
