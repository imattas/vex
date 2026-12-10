# Decision log

Decisions below record implementation calls made while following the current design draft. A draft preference is not treated as project-owner ratification.

## D-0065 — Positional enum payload literals

- **Status:** Implemented for the documented subset; design remains draft.
- **Context:** Positional payload patterns accepted only binding names and _, while tuple payload subpatterns already supported literals.
- **Decision:** Permit supported literal expressions in positional enum payload patterns, type-check each against its declared field and compare it after matching the variant tag. Exact repeats warn; open domains still require a catch-all; both values of one constrained bool field count as exhaustive. Guarded arms do not add coverage.
- **Limit:** General multi-field finite constructor coverage remains conservative.

## D-0066 — Bounded boolean enum payload coverage

- **Status:** Implemented for finite boolean payload domains; design remains draft.
- **Context:** Checking each bool field independently cannot prove or reject completeness when patterns constrain several fields in combination.
- **Decision:** Reuse finite enum state enumeration for top-level statement and expression matches. Enumerate variants and bool payload combinations up to 1,024 states; only patterns supported by that finite domain contribute. Non-finite payload literals do not cover values.
- **Limit:** Domains above the cap retain conservative coverage behavior; this does not implement general pattern-matrix analysis.

## D-0067 — Local tuple binding patterns

- **Status:** Implemented as a draft subset; design remains unratified.
- **Context:** §3.2 uses `pattern` in `let`/`var` grammar and §9 demonstrates tuple destructuring, but §4.2 does not define refutable patterns or uninitialized destructuring.
- **Decision:** Support nested irrefutable tuple patterns containing names and `_`, require an initializer, apply annotations to the whole tuple and inherit `let`/`var` mutability for each bound name. Reject literals, variants, struct patterns and other refutable forms with `VX-T069`; reject uninitialized tuple `var` with `VX-T028`.
- **Limit:** Refutable local patterns and uninitialized destructuring await explicit control-flow and definite-assignment rules.

## D-0001 — Keep `design.md` as the single design source

- **Status:** Accepted for implementation tracking; language design remains draft.
- **Context:** The checkout provides one design document, named `design.md` in lowercase. Duplicating it as `DESIGN.md` would create competing sources.
- **Decision:** Link implementation records to the existing `design.md`; make `SPEC.md` a status/index until its grammar and semantic rules are ratified.
- **Cost if wrong:** Tooling or contributors expecting uppercase `DESIGN.md` may need a compatibility link later.

## D-0002 — Use Go standard library for the bootstrap compiler

- **Status:** Implemented as the initial module choice.
- **Context:** The design proposes a Go bootstrap and minimal dependencies.
- **Decision:** Use Go and add no external Go modules until a demonstrated requirement exists.
- **Cost if wrong:** A later parser, Unicode, or CLI library choice may require additional dependency review.

## D-0003 — Preserve byte offsets as source span coordinates

- **Status:** Implemented in `compiler/source`.
- **Context:** The design specifies byte offsets and separate LSP UTF-16 mapping.
- **Decision:** Use zero-based half-open byte spans in source and lexer data; defer protocol-specific coordinates to adapters.
- **Cost if wrong:** Any consumer that assumes character indices must explicitly convert.

## D-0004 — Pin the bootstrap build tools

- **Status:** Recorded for reproducible development builds.
- **Context:** The design requires pinned Go modules/tool versions and the current implementation needs Linux LLVM verification.
- **Decision:** Pin the bootstrap compiler to Go 1.27.4 (minimum 1.27.0) and LLVM tools to 21.1.8 in `toolchain.json`; verify the Go Linux archive by SHA-256 in `scripts/bootstrap-linux.sh`.
- **Cost if wrong:** Updating Go or LLVM requires refreshing the pin/checksum and validating supported IR behavior.

## D-0005 — Embed a small C runtime and version its entry ABI

- **Status:** Implemented for process lifecycle and safety traps; runtime ABI v3 is provisional.
- **Context:** Every generated native executable needs a controlled process entry and a place to add runtime services without putting platform details in the parser or semantic analyzer.
- **Decision:** Embed C source/header as text in `compiler/runtime`, compile them with Clang at link time, and have generated `main` call `vexrt_init(3)` before Vex code and `vexrt_shutdown()` before returning. `vexrt_panic(code)` writes a diagnostic to stderr and raises the platform trap. The init function checks the requested ABI version at process startup. The collector uses non-moving mark-and-sweep, static pointer-offset descriptors and explicit LIFO shadow-root records. Tagged descriptors support a `uint32` tag offset and per-variant pointer-offset tables; the collector traces only the selected variant. ABI v3 adds pointer-free dynamic byte allocation and string-format helper contracts.
- **Cost if wrong:** The version check is a startup check rather than link-time object metadata validation; future separate compilation may require a stronger ABI stamp. This original decision recorded the single-threaded root model; ABI v7 later adds registered mutators and coordinated collection (D-0163). Task-local panic results are not implemented. Compiler shadow-root slots are selected from CFG liveness at calls, promoted-local allocations and polling safepoints. Struct, fixed-array, payload-enum and slice-view pointer paths are emitted and recursively traced; tagged tracing is available in the runtime descriptor API but not used for the compiler's disjoint enum layouts.
- **Root API contract:** generated LLVM passes the address of the managed-pointer slot as the second `vexrt_root_push` argument. The runtime stores that address in its frame record; passing the frame field address would make the collector see stack addresses rather than managed handles. A backend IR assertion and the native nested-reference stress fixture guard this contract.

## D-0006 — Represent loop polling as an explicit MIR safepoint

- **Status:** Implemented and verified for supported loop forms; task preemption is not implemented.
- **Context:** The design requires safepoints at loop backedges so future scheduling and stop-the-world GC can make progress even in loops without calls or allocations.
- **Decision:** Lower actual `while`, `loop` and range backedges, plus `continue` edges that return directly to a loop header, to a typed MIR `OpPoll`. Include each poll in exact root-map generation and require a poll on CFG backedges in the MIR verifier. Emit `vexrt_poll`; registered native mutators park there for stop-the-world collection. No scheduler is attached to the safepoint.
- **Cost if wrong:** Native loops pay one extra runtime call per backedge. Task preemption, fairness, and cancellation remain unavailable until a Vex runtime scheduler is added.

## D-0007 — Add active-tag metadata to GC descriptors

- **Status:** Runtime ABI v2 support is implemented and verified in Linux C harnesses. Vex payload enums currently use disjoint storage with flat pointer maps instead of active-tag descriptors.
- **Context:** Vex enums may hold managed references in variant payloads, but tracing every variant's fields would read inactive union storage and could retain unrelated objects.
- **Decision:** A tagged descriptor carries a naturally aligned `uint32` tag offset and one pointer-offset table per tag. The collector reads the active tag at scan time, validates its range, and visits only that variant's pointer fields. Existing non-tagged layouts continue to use the original flat offset table.
- **Cost if wrong:** Enum tag representation is part of the runtime ABI and must stay synchronized with runtime producers. Vex currently uses the descriptor API only in C harnesses; compiler payload enums use flat pointer offsets for disjoint, zero-initialized variant storage.

## D-0008 — Store payload enum variants in disjoint zero-initialized fields

- **Status:** Implemented for constructors, exhaustive statement and expression matches, positional payload name/`_` bindings, whole-value bindings and catch-all arms; guards and general patterns remain open.
- **Context:** The runtime's active-tag descriptor format represents one tag per managed object. Structs and arrays may contain multiple or nested enums, so one tag per object cannot describe those layouts recursively.
- **Decision:** Represent payload enums as `{ i32 tag, variant0, variant1, ... }`, with a distinct aggregate for each variant. Constructors begin with the full aggregate zero-initialized, then set the tag and active fields. The compiler can safely enumerate all inline pointer fields in flat descriptors and shadow roots because inactive variant slots remain null. This representation avoids overlaid union storage and works for nested enum layouts.
- **Cost if wrong:** Enum values use more space than a max-payload union, and future field mutation/copy operations must preserve zero in inactive slots. Tests must keep guarding constructor initialization, field extraction and root-map traversal.

## D-0009 — Represent slices as managed views with explicit write capability

- **Status:** Implemented and verified for named arrays and temporary fixed-array expressions creating read-only views; mutable views require mutable named array bindings. A Linux fixture also returns a view of a temporary string array, performs later managed allocations, and reads the escaped view in normal and GC-stress modes. Indexed mutation, dynamic bounds checks, and GC roots are covered.
- **Context:** The design requires slices to carry a backing object, start and length with no hidden append capacity. It leaves writable-buffer syntax and alias rules open.
- **Decision:** Lower `[]T` and `[]mut T` as `{ backing pointer, start, length }`. Passing an explicit range view of a named `[N]T` local to `[]T` promotes the array backing object; `[]mut T` additionally requires a mutable `var` array local. Writes through a mutable slice update the shared backing object; mutable range expressions are valid indexed-assignment targets. `value[start..end]` creates an exclusive, non-copying view; omitted bounds mean zero and the source length. Sub-slicing adds offsets and validates `0 <= start <= end <= len`. A mutable view may be weakened to `[]T` by an explicit range expression. Mutable slice values may alias; exclusive-borrow checking is not implemented.
- **Cost if wrong:** Fixed arrays converted to slices require managed allocation; promotion avoids copying their contents. Aliased mutable views do not provide Rust-style exclusive access guarantees. A future borrow checker could narrow this capability rule.

## D-0010 — Make semantic generic expansion limits configurable per project

- **Status:** Implemented in the semantic API and project manifest; values are applied by `check`, `build`, `run` compilation and `test` builds.
- **Context:** Generic enum layout expansion and generic function monomorphization need hard bounds to prevent recursive type growth from consuming unbounded compiler resources. The design calls for configurable resource limits.
- **Decision:** Keep conservative defaults (1024 enum instances, 1024 struct instances, 128 nested type instantiations, and 256 generic function specializations per program) and expose overrides through `sema.CheckWithOptions` and `[compiler.limits]` in `vex.toml`. The keys are `generic_enum_instances`, `generic_struct_instances`, `generic_instantiation_depth` and `generic_function_specializations`. Manifest values must be positive and are capped at 16384 instances/specializations and 256 nested instantiations. Non-positive API option values select defaults; API values above the same ceilings are capped, so callers cannot disable the bounds.
- **Cost if wrong:** Limits that are too low can reject large valid programs; limits that are too high can increase compile-time and memory use. Future session configuration may need per-dependency overrides rather than applying the root project limits to the flattened module graph.

## Open decisions

- Final name/domain/extension collision check; license selection; first officially supported host/target; exact LLVM major pin; grammar ambiguities; task escape/cancellation semantics; panic unwind implementation; registry ownership/signing.
- No license file is created until the project owner selects one.



## D-0011 — Support bare `self` for by-value inherent receivers

- **Status:** Implemented as draft-aligned syntax; not a ratified language decision.
- **Context:** The draft explicitly defines bare `self` as a by-value receiver and shows it in inherent method examples. The parser previously required every method receiver to spell its type.
- **Decision:** In an `impl` method only, accept `self` without a colon/type and resolve it to the impl target type. Keep `self: ref T` and `self: ref mut T` explicit and unchanged. Untyped non-receiver parameters remain syntax errors; bare `self` on an ordinary function is rejected by semantic analysis.
- **Cost if wrong:** If the draft changes bare `self` to imply borrowing, this shorthand must be revised; explicit receiver forms remain unambiguous.

## D-0012 — Keep newline semicolon insertion pending draft clarification

- **Status:** Open; current implementation retained.
- **Context:** The grammar sketch states `terminator = ";"`, while §3.1 and the examples explicitly allow newline insertion and assign exact newline behavior.
- **Proposal:** Treat the EBNF as structural shorthand and retain the detailed §3.1 newline insertion rules, including explicit-semicolon compatibility, until the draft owner clarifies or revises the grammar. Do not alter existing behavior based on the conflicting sketch.
- **Cost if wrong:** If semicolons are intended to be mandatory, the lexer, parser, formatter and many examples need a coordinated change.

## D-0013 — Keep `[]mut T` as the current writable slice spelling

- **Status:** Resolved by D-0169.
- **Context:** The slice design section previously called the writable buffer spelling open, while existing type rules and implementation used `[]mut T`.
- **Decision:** See D-0169 for the adopted draft spelling and capability rules.
- **Cost if wrong:** Changing the draft spelling later may require migration or a compatibility period.

Draft-aligned examples for D-0011:

```vex
impl Counter {
    fn current(self) -> i32 { return self.value }
}
```

The bare receiver has the same by-value type as `Counter`. This is rejected outside an impl method:

```vex
fn invalid(self) {}
```

The parser reports untyped ordinary parameters when the colon/type is missing; a parsed bare `self` on a free function receives `VX-T086` from semantic analysis.

## D-0016 — Add `ref` and `ref mut` reference expressions

- **Status:** Implemented for local and managed-field operands; both spellings remain available and have parser, semantic, formatter, MIR and LLVM IR coverage. Positive and negative examples are in `examples/references.vx` and `examples/compile-fail/ref_mut_requires_mutable_binding.vx`. The runtime recognizes interior pointers into managed payloads as roots for the owning allocation.
- **Context:** The draft names `ref` / `ref mut` expressions as explicit reference creation, while its operator table and existing compiler use `&` / `&mut`.
- **Decision:** Accept `ref value` and `ref mut value` as additional explicit forms. Lower them to the same unary reference AST operation as `&value` and `&mut value`, so all existing mutability, initialization, lifetime-promotion and safety checks apply. Formatter preserves the spelling supplied by the programmer.
- **Current scope:** Field operands are accepted when their address path starts at an initialized local or reference and mutable access is authorized by the local/reference capability. Temporary, constant and immutable-owner mutable borrows remain rejected. References retain the existing thin-pointer representation.
- **Diagnostic:** Non-addressable field operands report `VX-T015`; mutable borrowing through an immutable capability reports `VX-T009`. Tests compare both `ref` spellings with `&` spellings and cover the mutable-capability rejection.
- **Safety evidence:** MIR tests confirm the interior pointer appears in the exact call safepoint root map. The runtime resolves a rooted pointer inside a managed payload to its owning allocation; a Linux C harness confirmed the owner survives collection while the interior pointer is rooted and is reclaimed after that root is removed.
- **Runtime fixture status:** A Vex fixture returns, stores and mutates nested field references and is wired into normal and GC-stress Linux smoke runs; both runs pass as part of the native runtime suite.
- **Cost if wrong:** Maintaining two equivalent spellings adds parser and documentation surface; deprecation would require a future compatibility decision.

## D-0014 — Diagnose generic constraints without accepting them

- **Status:** Superseded by D-0053 for function and inherent-method type parameters; generic struct/enum bounds remain unsupported.
- **Context:** The initial bootstrap had no generic constraint model. It consumed `T: Display + Printable` and reported `VX-P016` to avoid parser cascades or falsely accepting unenforced bounds.
- **Historical decision:** Reject bounded function/enum generic parameters until the compiler can validate generic bodies and concrete method sets.
- **Current behavior:** Function and inherent-method interface bounds are retained in the AST and statically checked; generic struct/enum bounds still report `VX-P016`.
- **Cost if wrong:** Keep this record to explain the original diagnostic and its replacement; D-0053 owns the current implementation contract.

Negative example:

```vex
fn render<T: Display + Printable>(value: T) -> str { return "" }
```

At the time of this decision, the parser emitted `VX-P016` rather than a cascade of syntax errors. Function and inherent-method interface bounds now follow D-0053.

## D-0015 — Keep generic interfaces unsupported pending dispatch

- **Status:** Generic interface declarations remain explicitly unsupported with `VX-P017`.
- **Context:** The draft grammar permits generic parameters on interfaces, but generic interface declarations and dynamic interface representation/dispatch are not implemented. Static generic constraints are tracked separately in D-0053.
- **Decision:** Consume generic parameter and optional bound syntax after an interface name, then report `VX-P017`. Do not accept the declaration or claim the type parameter is enforced.
- **Cost if wrong:** When interface constraints and runtime dispatch are implemented, replace this rejection with type-parameter storage and checking.

### Implementation boundary audit (2026-12-09)

Generic struct support is tracked in D-0046. Generic interfaces require interface type-argument substitution and dynamic interface representation/dispatch, which are not implemented. This is an implementation boundary, not a change to the design draft's intended syntax.

Negative examples:

```vex
interface Readable<T> { fn read(self: ref Self) -> T }
```

## D-0017 — Lower byte strings as static read-only byte slices

- **Status:** Implemented through textual LLVM IR; native execution not run in this environment.
- **Context:** The lexer/parser and semantic checker already recognized `b"..."` as `[]byte`, but LLVM treated the literal as an unsupported numeric constant. The runtime collector only marks exact managed payload addresses, so a static global pointer is not mistaken for a managed heap object.
- **Decision:** Decode byte escapes into bytes, place the bytes plus a trailing sentinel in a private LLVM constant, and construct a read-only `{ backing pointer, start = 0, length }` slice view. The trailing sentinel is outside the slice length and does not change the byte contents. Embedded zero bytes remain part of the view.
- **Cost if wrong:** This relies on immutable slice semantics for `[]byte` and static data lifetime. If `[]byte` becomes writable or runtime pointer validation changes, the storage representation must be revisited.

## D-0018 — Accept `byte` as an integer literal suffix

- **Status:** Implemented and verified through LLVM IR emission.
- **Context:** The draft lists `byte` as a primitive alias of `u8` and permits primitive type suffixes on numeric literals. The lexer, semantic suffix parser and LLVM constant parser previously omitted `byte` despite supporting the `byte` type itself.
- **Decision:** Accept `byte` on integer literals, infer the alias type, enforce its unsigned 8-bit range, and emit the corresponding `i8` constant. Preserve the suffix text in formatting.
- **Cost if wrong:** If the draft intends aliases to be excluded from literal suffixes, this one suffix must be removed consistently from all stages.

## D-0019 — Reject integer suffixes on floating literals

- **Status:** Implemented and verified in lexer tests.
- **Context:** Decimal literals containing a fraction or exponent were being accepted with integer suffixes such as `1.5i32`; later semantic analysis silently treated those tokens as unsuffixed `f64` literals.
- **Decision:** Emit one `VX-L007` diagnostic when a floating literal has a non-floating suffix. Floating suffixes (`f32`, `f64`) and decimal integer forms carrying a float suffix (such as `42f32`) remain accepted.
- **Cost if wrong:** If the language intends explicit integer suffixes to convert floating syntax, the literal grammar and its type-conversion semantics need to be specified together.

## D-0020 — Decode character literals with Vex Unicode escapes

- **Status:** Implemented and verified through semantic match checking and LLVM IR emission.
- **Context:** The lexer accepted the draft's braced Unicode escape form in character literals, but semantic literal-pattern normalization and LLVM constant emission used Go's `strconv.Unquote`, which does not implement Vex's `\\u{hex}` spelling. Lexer and decoder boundary tests now cover the maximum scalar, surrogates, out-of-range values and oversized hex input.
- **Decision:** Decode character tokens with the shared Vex string escape decoder, require exactly one Unicode scalar, and use its code point for match keys and LLVM `i32` constants.
- **Cost if wrong:** If character literals gain escape forms different from strings, the shared decoder must be split while retaining the one-scalar validation.

Positive examples:

```vex
'é'
'"'
'\\u{1f600}'
```

Negative examples: empty and multi-scalar character literals, surrogate escapes, and values above the Unicode maximum.

## D-0021 — Reject raw newlines in quoted literal decoders

- **Status:** Implemented and verified with decoder and lexer tests.
- **Context:** The lexer rejected CR/LF inside ordinary quoted strings and byte strings, but their public decoder functions accepted those contents when called directly with token text.
- **Decision:** Make both quoted-literal decoders reject raw CR/LF, matching lexer behavior. Keep multiline content valid for backtick raw strings.
- **Cost if wrong:** If ordinary quoted literals later gain multiline syntax, update the lexer and decoder contract together; do not relax only one layer.

Positive example:

```vex
`first
second`
```

Negative examples: ordinary `"first\nsecond"` where the source contains a literal newline, and `b"first\nsecond"` with a literal newline.

## D-0022 — Reject unparenthesized comparison chains

- **Status:** Implemented and verified with parser and semantic tests.
- **Context:** The draft explicitly rejects comparison chains, but parser precedence alone allowed sequences such as `a < b == true`, which can otherwise type-check as a boolean equality.
- **Decision:** Emit `VX-P018` when consecutive comparison operators are parsed without explicit grouping. Preserve parenthesized comparisons so `(a < b) == true` remains a valid, clear boolean expression.
- **Cost if wrong:** If the language later adopts mathematical chained-comparison semantics, the parser and evaluator must define operand evaluation count and comparison result rules together.

Positive example:

```vex
(a < b) == true
```

Negative examples: `a < b < c`, `a < b == true`, and `a == b != c`.

## D-0023 — Require numeric operands for `as` casts

- **Status:** Implemented and verified in semantic tests and LLVM IR emission, including narrowing, float bounds, signedness changes and unsigned integer-to-float lowering.
- **Context:** The draft defines `as` as an explicit numeric conversion, but semantic analysis reused the general numeric-operator diagnostic for nonnumeric casts, which could report a misleading error.
- **Decision:** Accept `as` only when both source and target are numeric types. Report unknown targets with `VX-T003`, known nonnumeric sources or targets with one targeted `VX-T090`, and do not cascade when the source expression already has an error.
- **Cost if wrong:** If `as` later gains nonnumeric conversion forms, define their safety and runtime behavior separately before widening this rule.

Positive examples: integer narrowing/widening, integer-to-float, float narrowing, and float-to-integer conversions.

Negative examples: `true as i32`, `value as bool`, and `value as Missing`.

## D-0024 — Preserve the trailing comma in singleton tuple types

- **Status:** Implemented and verified through parsing, semantic checking, formatting and LLVM IR emission.
- **Context:** The parser distinguished `(T,)` from grouped `(T)`, but semantic type canonicalization removed the singleton comma. That made a valid one-element tuple unsupported after parsing.
- **Decision:** Keep the trailing comma when formatting a tuple type with exactly one element. Continue treating `(T)` as the grouped type `T` and `()` as the void type/value.
- **Cost if wrong:** If singleton tuples are removed from the language, update parser grammar, semantic normalization, projections, formatter behavior and tests together.

Positive examples: `(i32,)`, `(1,)`, and `()`.

Negative example: returning `(1)` where `(i32,)` is required; parentheses group the scalar and do not create a tuple.

## D-0025 — Resolve repeated `defer` registration inside loops

- **Status:** Implemented through semantic analysis, MIR, LLVM IR and runtime support; end-to-end native Vex behavior remains unverified.
- **Context:** The design draft says a defer in a loop registers once per execution. Static per-site capture slots cannot represent repeated executions.
- **Decision:** Accept loop-contained `defer`. Each execution allocates a typed managed payload, and the runtime stores a C stack entry with an embedded shadow root and a generated callback. Every return and `?` propagation drains the function invocation's entries in LIFO order. `break` and `continue` leave registrations on the function stack.
- **Evidence:** Sema accepts a loop registration. MIR tests cover dynamic push sites, `break`/`continue`, explicit returns, fallthrough, `?` cleanup and captured managed-value roots at payload allocation. LLVM tests check payload allocation, callback thunks and drain calls. Runtime C harness tests cover repeated LIFO entries, nested stacks, transitive payload roots and active-entry shutdown rejection; on Windows these C harnesses are skipped, while strict Clang syntax validation passes. Native Vex execution and GC-stress integration remain unverified.
- **Remaining verification:** Run compiler-generated loop defers on a supported Linux x86-64 toolchain, covering zero/one/repeated iterations, captured values, indirect callees, nested loops, `break`/`continue`, `?` cleanup and managed arguments under GC stress.

## D-0026 — Diagnose bare struct literals in control headers

- **Status:** Implemented and verified in parser and formatter tests.
- **Context:** The draft requires a struct literal in a control header to be parenthesized so its opening brace cannot be mistaken for the following body.
- **Decision:** When the parser sees a type-like expression followed by a named-field or empty struct initializer in a control header, including as the final operand of a binary expression, parse the literal as part of the header, emit one `VX-P019` diagnostic, and recover at the actual body. Parenthesized literals remain valid.
- **Cost if wrong:** The lookahead recognizes named-field and empty initializer shapes at the final unparenthesized operand; if the grammar later adds another control-header form using these token shapes, update the disambiguation and recovery rule together.

Positive example: `if (Flag { value: true }).value { ... }`.

Negative example: `if Flag { value: true }.value { ... }`, which reports `VX-P019`.

The same rule covers `if other == Empty {} { ... }`; the parenthesized form `if other == (Empty {}) { ... }` parses.

Parser tests apply the same positive/negative rule to `if`, `while`, `for` and `match` headers.

## D-0027 — Resolve the explicit type-argument spelling for `checked_cast`

- **Status:** Implemented for the bootstrap compiler; the language design remains a draft.
- **Context:** §3.2 requires explicit generic calls to use `f::<T>(x)` so `<` is not ambiguous with comparison syntax. §4.3 instead writes `checked_cast<T>(x)` for the fallible numeric conversion helper.
- **Decision:** Use the ordinary explicit generic call syntax `checked_cast::<T>(x)`, consistent with §3.2. The §4.3 example has been updated. The parser does not special-case this builtin.
- **Rationale:** One spelling for explicit generic calls avoids introducing `<`/comparison ambiguity for a single helper.
- **Verification:** Parser, sema, MIR, verifier and LLVM tests cover the explicit type argument. Positive/negative examples cover supported calls and diagnostics; Linux native tests cover representability, NaN/infinity rejection for float-to-integer, and truncation toward zero.

## D-0028 — Compare literal match patterns by runtime value

- **Status:** Implemented and verified in semantic and LLVM tests.
- **Context:** §5.2 includes literal patterns and §4.4 defines primitive equality and IEEE float behavior. The checker already recognized string tokens as literal patterns, while its top-level literal-match gate omitted `str`; duplicate detection also needed to follow decoded string values and the target float precision.
- **Decision:** Allow `str` scrutinees with string literal arms. Compare ordinary and raw forms by decoded string value; require a fallback because strings have an open-ended domain; diagnose equivalent duplicate arms with `VX-T064`. Compare floats at the scrutinee precision (`f32` or `f64`), including unsuffixed literals, treat signed zero as equal, and do not mark NaN arms as duplicates. Reject decimal literals outside the finite range of their declared float type with `VX-T091`.
- **Cost if wrong:** If the draft intends string patterns to be limited to enum payloads, revise this rule and retain string equality for payload matching.

Positive example: `match state { "ready" => 1, ``busy`` => 2, _ => 0 }`.

Negative examples: omitting `_` for incomplete string coverage, matching both `"ready"` and ``ready`` as duplicate decoded values, using out-of-range floats such as `1e999f64` or `1e39f32` (diagnosed with `VX-T091`), and matching two values that round to the same `f32` (diagnosed with `VX-T064`).

## D-0029 — Format multiline generic argument lists

- **Status:** Implemented and verified in formatter tests.
- **Context:** The formatter recognized generic angle brackets to preserve spacing, but its multiline-list layout only handled parentheses and brackets. Generic commas inside a surrounding function body could also be mistaken for braced-literal list commas.
- **Decision:** Use the parser-oriented generic angle-bracket classification to lay out multiline generic parameter and explicit type-argument lists. Preserve line breaks, indent the items, add a trailing comma, and exclude generic commas from braced-list state.
- **Scope:** Verified for function type parameters, explicit generic call arguments, generic type arguments, and a multiline inner list sharing `>>` with one unformatted outer list. Generic type arguments accept an optional trailing comma so the formatter can add one to multiline type lists. When multiple multiline generic lists share the same `>>` token, keep them compact because separate trailing commas would require splitting and rewriting the shared token.
- **Positive example:** `combine::<i32,` followed by a newline and `str>(1, "value")` formats with one item per line and a trailing comma.
- **Negative example:** A line break before the comma (`combine::<i32` followed by a newline and `, str>(...)`) receives the lexer’s statement terminator and remains invalid input; the formatter rejects malformed source.
- **Type-list example:** `type Pair = Result<` with one argument per line and a trailing comma formats idempotently; a duplicate comma such as `Result<i32,, str>` remains invalid.
- **Nested closer examples:** `Option<Result<` with `i32,` and `str,` on separate lines formats the inner `Result` list while preserving `>>`. `Pair<i32, Result<` with `str,` and `bool,` on separate lines keeps the two lists sharing `>>` compact.
- **Parser ownership:** `parser.Parse` copies the lexer token slice before splitting nested `>>` closers, so formatting checks cannot observe parser-internal token rewrites.

## D-0030 — Resolve contextual typing for unsuffixed floating literals

- **Status:** Implemented according to the selected draft interpretation; the language design remains a draft.
- **Context:** §4.3 says both “Literal fitting is contextual” and “Unsuffixed floating constants default f64.” It does not state whether an expected `f32` context overrides the default.
- **Decision:** Unsuffixed float literals always have type `f64`, including in an `f32` context. Assigning one to `f32` requires an explicit `f32` suffix or an explicit numeric cast. Explicit `f32`/`f64` suffixes remain authoritative.
- **Rationale:** This follows the stated unsuffixed-float default directly and keeps narrowing visible to the programmer.
- **Verification:** A positive example and semantic cases cover inferred `f64`, arithmetic, and explicit `f32`; the compile-fail example expects `VX-T027` when an unsuffixed literal is assigned to `f32`. Formatter tests preserve the unsuffixed spelling and idempotence.

## D-0031 — Keep header braces on the same line

- **Status:** Implemented and verified in parser and formatter tests.
- **Context:** §3.1 requires a block-opening brace to share the logical line of its header. Newlines after keywords such as `loop` and `else` do not always receive a lexer-inserted semicolon, so parser errors were inconsistent and could accept the split form.
- **Decision:** At function, struct, enum, interface, implementation, control-flow, match-arm and expression-block headers, diagnose a newline or separator before `{` with one `VX-P020`, consume the separator when needed, and parse the body for recovery. The rule uses preserved token trivia as well as inserted-semicolon tokens.
- **Positive examples:** `if ready { work() }` and `struct Item { value: i32 }`.
- **Negative examples:** `if ready` followed by a newline and `{ work() }`, or `struct Item` followed by a newline and `{ value: i32 }`; both report `VX-P020` and recover at the body.

## D-0032 — Require both range loop endpoints

- **Status:** Implemented and verified in parser tests.
- **Context:** §6 defines ranges as `start..end` and `start..=end`; parser accepted a missing end after either operator and represented it as a range with a nil endpoint.
- **Decision:** A range loop with no end expression reports `VX-P021`, then recovers at its body and preserves following statements. This is specific to range loops; iterable loops remain unchanged.
- **Positive examples:** `for i in 0..limit { work(i) }` and `for i in 0..=limit { work(i) }`.
- **Negative examples:** `for i in 0.. {}` and `for i in 0..= {}` report `VX-P021`.

## D-0033 — Allow trailing-value blocks in match expressions

- **Status:** Implemented and verified through parser, semantic, MIR, LLVM IR and formatter tests.
- **Context:** §5.2 permits expression match arms to use blocks whose trailing expression supplies the arm value. The parser previously accepted only ordinary expressions; `BlockExpr` was used only by result-valued `if` expressions.
- **Decision:** Parse a brace-delimited match expression arm as a scoped `BlockExpr`, require its trailing value (`VX-P013` otherwise), type-check it against the match result, and lower it with the existing block-expression lowering path. Formatter must preserve arm delimiters and idempotence.
- **Positive example:** `match state { State.Ready => { let value = 1; value }, State.Done => { 0 } }`.
- **Negative examples:** `match state { State.Ready => { 1; }, State.Done => 0 }` reports `VX-P013` for the first arm; block arms producing incompatible types report one `VX-T027` without a duplicate cascade.
- **Scope:** Standalone block expressions remain unsupported; this adds the draft syntax only in match expression arms.

## D-0034 — Report supported target and LLVM tool paths in `vex env`

- **Status:** Implemented and verified by a focused CLI test.
- **Context:** The CLI design calls for toolchain paths and target settings, while `vex env` reported only the host and `clang` path.
- **Decision:** Report the fixed currently supported target and paths for `clang`, `llvm-config`, `ld.lld`, and `opt`, using `not found` when a tool is not on `PATH`. This command reports discovery only; it does not invoke those tools.

## D-0035 — Synchronize parser recovery at declaration boundaries

- **Status:** Implemented and verified in parser and formatter tests.
- **Context:** Design §11 requires recovery at declaration and delimiter boundaries. Top-level recovery previously stopped only at `fn` or `pub`, so it skipped valid constants, structs, enums, interfaces, implementations and aliases after malformed syntax. Impl method recovery could consume the closing brace and following top-level declarations.
- **Decision:** Top-level recovery stops at every declaration starter. Impl method recovery stops at `fn`, `pub`, the impl's closing brace or EOF, preserving the owning declaration boundary. If a function block reaches a new declaration before `}`, emit one `VX-P022` and unwind nested blocks to that declaration. The formatter continues to reject malformed source rather than rewriting recovered syntax.
- **Negative examples:** A malformed top-level declaration before `const Kept` reports `VX-P001` and retains the constant and later declarations; a malformed impl item reports `VX-P001` and retains the closing brace and following declarations; an unclosed nested function block before `fn after` reports one `VX-P022` and retains `fn after` and later declarations; a missing function body opener reports one `VX-P008` and retains the following function.

## D-0036 — Preserve delimiters after a missing expression

- **Status:** Implemented and verified in parser and formatter tests.
- **Context:** When an expression was missing before `;` or `}`, prefix parsing consumed the delimiter as the unexpected token. This then produced a second statement or missing-block error and could lose the block boundary.
- **Decision:** Treat EOF, semicolon, closing delimiters, comma and match-arm `=>` as expression-recovery boundaries. Emit `VX-P006` without consuming the boundary so the enclosing production can continue parsing.
- **Negative examples:** `let value: i32 = ; return 3` reports one `VX-P006` and retains the return; `let value: i32 = }` reports one `VX-P006`, closes the function and preserves the next declaration. The formatter refuses both malformed forms.

## D-0037 — Make fixed-array to slice argument conversion explicit

- **Status:** Implemented in the compiler subset; the design draft and this decision record the chosen rule, not a ratified language guarantee.
- **Context:** The compiler previously accepted `first(values)` for a slice parameter and silently promoted the array to managed backing storage while constructing a view. The draft favors visible conversions and explicitly requires behavior to remain visible, but did not specify array-to-slice call syntax.
- **Decision:** Require an explicit range/view expression at slice call sites (`first(values[..])` or `first([10i32, 20i32][..])`). Read-only views may use a temporary fixed array, whose value is stored in promoted backing storage. Mutable views require a mutable named source. Direct array iteration remains supported. Calls with a raw array produce `VX-T027` and suggest an explicit view.
- **Evidence:** Semantic tests cover raw-array rejection, explicit named and temporary read-only views, and mutable temporary rejection. MIR tests assert promoted backing storage and successful verification. A Linux runtime fixture calls a function with a temporary view, allocates a managed string, then reads the view in normal and GC-stress runs. Formatter tests preserve temporary view syntax.

## D-0038 — Wrap long expression lists in the formatter

- **Status:** Implemented and verified by formatter/parser tests.
- **Context:** The formatter preserved explicit newlines but left long single-line call, array and tuple lists difficult to read.
- **Decision:** When a comma-delimited call/parameter, array or tuple list ends beyond column 100 in its source line, format it as a multiline list with four-space item indentation and a trailing comma. Keep shorter lists compact and preserve already multiline layout. The formatter's token-spelling, syntax-equivalence and idempotence checks remain rewrite invariants.
- **Positive examples:** Long `combine(first, second, third)`, `[first, second, third]` and `(first, second, third)` lists wrap; tests check these and repeat formatting.
- **Negative example:** `combine(1, 2, 3)` stays compact.
- **Scope:** Width is measured in source bytes, not display columns; comments, tabs and wide Unicode make the threshold approximate.

## D-0039 — Add opt-in unused-local diagnostics through `vex lint`

- **Status:** Implemented and verified for function parameters, local `let`/`var`, range and iterable loop variables, supported match-pattern bindings, `std/io` imports and local module imports.
- **Context:** The design calls for unused local warnings and a `vex lint` command, but the compiler had neither local-use tracking nor the command.
- **Decision:** `vex lint` performs the normal project semantic check with additional `VX-T092` warnings for unused parameters, `let`/`var`, range/iterable loop, and supported match-pattern bindings, plus unused import warnings (`VX-T093`). Reading a binding, borrowing it, using it in an aggregate or field expression, or reading it in a compound assignment counts as use; a plain assignment does not. `_` is exempt. Qualified use of a local import in a value expression or type counts as import use, unless a lexical local shadows the import alias. Import usage is tracked per source file, so a use in one file does not mark a same-named alias in another file as used. `--warnings-as-errors` promotes lint warnings to failure. Ordinary `vex check` remains unchanged.
- **Positive examples:** `fn f(used: i32) -> i32 { return used }`, `let value = 1; return value`, `for item in items { consume(item) }`, a match payload returned by its arm, `let _ = 1`, `import "math" as m` followed by `m.double(1)`, and `import "colors" as c` used in `c.Color.Red` produce no unused-binding/import warning.
- **Negative examples:** An unreferenced `let value = 1`, a `var` that is only assigned, an unused loop variable, an unused match payload, or an unused `import "math" as m` produces a warning at its declaration.
- **Scope:** All imports accepted by the current `std/io` and local-module resolver are covered. Unused-binding/import analysis is opt-in to `lint`.

## D-0040 — Start the Vex language server with versioned buffer diagnostics

- **Status:** Implemented and verified for the supported protocol slice.
- **Context:** The design draft defines `vex lsp` over stdio and calls for incremental, versioned documents, diagnostics, cancellation and editor features. No language server command existed.
- **Decision:** Implement standard `Content-Length` JSON-RPC framing with a 16 MiB body and 8 KiB header bound; advertise incremental text synchronization, whole-document formatting and full semantic tokens. Keep open documents in memory, apply ranged edits using UTF-16 positions, ignore stale versions, and publish frontend diagnostics against the current buffer. Formatting returns a single whole-document edit and never writes the buffer to disk. Semantic-token entries use standard five-integer delta encoding; lexer categories are refined using AST declarations, supported type spans and semantic function values, method calls, enum tags and struct-field selections where available.
- **Verification:** A framed transcript covers initialize, open diagnostics, stale and current changes, formatting, shutdown and exit; regressions cover bounded framing, UTF-16 offsets around astral characters and CRLF, atomic rejection of invalid edit batches, lexical token categories, semantic declarations/references, local and qualified type positions, generic parameters, token lengths and delta encoding.
- **Scope:** Completion, hover, references, rename, general local-reference scope classification, cancellation of concurrent work, complete type syntax coverage, multi-file module-aware buffer checking and workspace notifications are not implemented. This is an initial tool slice, not full design conformance.

## D-0041 — Add same-buffer definition lookup for resolved symbols

- **Status:** Implemented and verified for the supported subset.
- **Context:** The initial language server exposed diagnostics, formatting and semantic tokens but no navigation. The checker already had resolved function, method, field and enum information, while local name references needed explicit target spans.
- **Decision:** Advertise `textDocument/definition` and return UTF-16 LSP locations for the selected current-buffer identifier when its target can be resolved: local bindings, functions/function values, methods, struct fields, enum variants, and local struct/enum/interface/type-alias declarations. Add semantic name-target spans to checker results for local reads, assignment targets, borrows and indirect local calls. Keep lookup strictly within the open buffer and return an empty result for unsupported or unresolved targets.
- **Verification:** LSP tests request definitions for a parameter, direct function call, field access, method, enum variant, local binding and local type. Assertions verify URI and exact UTF-16 declaration range. Targeted CLI/LSP tests and compile-only package checks pass.
- **Scope:** Imported module declarations, workspace file lookup, rename, overload disambiguation beyond checker-selected targets and broader type-resolution cases are not implemented.

## D-0042 — Add same-buffer reference lookup for resolved symbols

- **Status:** Implemented and verified for the supported subset.
- **Context:** The LSP could navigate from a resolved use to a declaration, but could not enumerate uses. The checker already records binding targets and selected function, method, field, enum, and type semantics.
- **Decision:** Advertise `textDocument/references`; resolve the cursor identifier to its same-buffer declaration, then include only tokens whose semantic target resolves to that exact declaration range. Honor `context.includeDeclaration` and encode all locations with UTF-16 positions. Unknown or unsupported targets return an empty array; references do not fall back to spelling-only matches.
- **Verification:** LSP tests assert reference sets for a local binding both with and without its declaration, and for a direct function. The initialize transcript checks that references capability is advertised. Focused LSP tests, compiler package compilation, `go vet ./cmd/vex`, and `git diff --check` pass.
- **Scope:** Workspace/imported-file search, references for symbols the checker cannot resolve, and rename are not implemented.

## D-0043 — Generate project API documentation from parsed declarations

- **Status:** Implemented for the parsed public API subset; marked standalone doctests are implemented separately under D-0111.
- **Context:** The design lists `vex doc` as a toolchain command. The frontend preserves declaration spans and `///` comments, and project loading resolves local module graphs. Semantic checking removes transparent aliases from its working AST, so documentation must read original parsed files after successful validation.
- **Decision:** `vex doc [project]` loads and checks the project and its local path dependencies, reparses the original source files, and writes a deterministic `target/doc/index.md` with public declarations and comments, public struct fields and impl methods, and links to uniquely named public types. It writes atomically and refuses symlinked or non-directory target/doc paths; syntax or semantic errors leave existing docs untouched.
- **Verification:** CLI tests cover root and imported-module declarations, doc comments, public type links, omission of private API and preservation of fenced Markdown examples and prior output after malformed source. The command-specific test and static checks pass.
- **Scope:** Complete symbol links, doc rendering/browser tests and standard library documentation remain incomplete. Doctest execution is limited to the explicit standalone-module form documented in D-0111.

## D-0044 — Implement bounded primitive string interpolation

- **Status:** Implemented through parser, semantic analysis, MIR verification, LLVM IR emission, formatter tests and Clang 21.1.8 C runtime helper execution under WSL; the Go-wrapped harness is skipped on the Windows host; custom `Display` formatting remains unsupported.
- **Context:** The draft defines explicit `f"...{expr}..."` syntax and permits a compiler-known formatting intrinsic before structural `Display`, but does not define primitive output spellings.
- **Decision:** Parse text and expression segments, decode text escapes, and support `str`, `char`, `bool`, integer and float expressions. Use UTF-8 for chars, lowercase `true`/`false`, decimal integers and shortest-round-trip decimal floats. Lower formatting and concatenation to explicit MIR safepoints; root string operands across managed byte allocation. Reject unsupported/custom types with `VX-T032` rather than invoking implicit user conversions. The formatter preserves interpolation token spelling and validates idempotence.
- **Cost if wrong:** Numeric spellings, special floating values and whether `Display` should own primitive formatting remain draft questions. The runtime uses the C locale's decimal formatting behavior; locale-independent formatting and custom `Display` are future work.

## D-0045 — Trace the owner of managed interior references

- **Status:** Implemented in semantic checking and runtime collection; Linux C harness and compile-only compiler tests pass. Full Vex GC-stress execution is wired into CI fixtures but not run in this session.
- **Context:** Field references are interior pointers into heap-promoted local objects. Exact-base-only root recognition would allow a field reference held across a safepoint to outlive and dereference a collected owner.
- **Decision:** Keep references as thin pointers and make the collector map any non-null pointer inside a managed payload to that payload's owning object. Type checking accepts addressable field paths rooted in initialized locals or existing references and enforces mutable capability along nested paths. The exact MIR root map still decides which reference pointer values are live; owner discovery happens only for those typed roots and descriptor pointer fields.
- **Cost if wrong:** Rooting an interior pointer retains the whole owner allocation, which is required for safe dereference. Runtime pointer marking scans the current object list linearly; a future allocation index can improve lookup without changing reference representation.

## D-0046 — Monomorphize unconstrained generic structs

- **Status:** Implemented for local and imported unconstrained generic struct declarations, public/private visibility, concrete literals, field substitution and concrete MIR/LLVM layouts; generic impl blocks remain unverified.
- **Context:** The draft requires invariant generics, concrete monomorphization and post-substitution layouts. Generic structs had been rejected because their AST, semantic instance cache and backend layouts were missing.
- **Decision:** Parse unconstrained struct parameters and reuse the bounded type-substitution model for generic enums. Cache concrete instances by the canonical displayed base and type arguments, substitute every field before validation, and reject type growth/count/depth overflow. Generic literals use the explicit `Box::<T> { ... }` spelling required to avoid guessing around `<` comparisons. MIR omits templates and emits concrete instances; LLVM generic struct identifiers use a prefix plus hex encoding so punctuation sanitization cannot merge distinct layouts. Extend project `[compiler.limits].generic_struct_instances` alongside the semantic API limit.
- **Scope:** Generic struct bounds, generic interfaces, generic impl targets, and canonical IDs independent of flattened module symbol names are not implemented by this slice. Static function and inherent-method interface constraints are tracked in D-0053. Module tests cover imported public and private structs within the local module graph; cross-package identity remains open. `design.md` remains a draft.
- **Verification:** Parser, formatter, semantic positive/negative, configured-limit, module visibility, MIR verifier, LLVM naming/layout tests and the positive/negative examples pass in focused compiler tests. The runtime fixture passes `vex check`, its emitted LLVM IR compiles to an object with Clang 21.1.8 under WSL, and the Vex executable was not linked or run.

## D-0047 — Add an initial `std/testing.assert(bool)` intrinsic

- **Status:** Implemented for the explicit boolean assertion subset; broader testing APIs remain unimplemented.
- **Context:** Draft §12 lists assertions for `std/testing` but does not define a function signature or failure contract. The bootstrap compiler has no general standard-library package set.
- **Decision:** Treat `std/testing.assert` as an explicit compiler intrinsic taking exactly one `bool` and returning `void`. Support both default `testing` and explicit import aliases. A false condition writes `vex: assertion failed` to stderr and enters the runtime panic path with status 101; it performs no implicit conversion.
- **Verification:** Semantic positive/negative and lint-import tests, MIR call verification, LLVM branch emission, C runtime helper behavior, formatter idempotence, positive/compile-fail examples, and the Linux native smoke suite cover the supported behavior. The full 73-case native suite passes; its assertion-failure fixture verifies status 101 and an allocating deferred cleanup under GC stress.
- **Scope:** This does not implement the test declaration API, richer assertion helpers, benchmarks, or a complete `std/testing` module. The signature and failure contract are an implementation choice against an underspecified draft, not a ratified language guarantee.

## D-0048 — Run active defers during runtime panic

- **Status:** Implemented in the single-threaded root-process runtime; runtime C harness and focused native fixture pass.
- **Context:** Runtime safety panics previously terminated with SIGILL immediately, bypassing registered `defer` callbacks. The design draft expects scope cleanup, but task cancellation and task failure are not implemented.
- **Decision:** Keep each frame's local defer head for normal scope exit and add a separate dynamic active-defer chain for process-wide panic cleanup. Normal cleanup must be the global chain top. Panic cleanup drains the global chain in LIFO order without mutating suspended frames' local heads; currently running callback payloads remain visible to GC. A second panic during cleanup is fatal and reports that remaining callbacks were skipped. After diagnostics and cleanup, flush streams and exit with status 101 using `_Exit` so C `atexit` handlers cannot reenter Vex cleanup. The chain is valid for the current single-threaded runtime; a future concurrent task runtime must make it task-local.
- **Scope:** Root-process panics run active defers. Task cancellation/failure unwinding, OOM, corrupt metadata and other fatal runtime conditions can still bypass cleanup. This is a draft-aligned implementation choice, not a ratified guarantee.
- **Verification:** Linux runtime C harnesses pass, including a forced collection in each active/running panic cleanup callback while captured payloads reference child objects. The native `defer_panic.vx` fixture runs with `VEX_GC_STRESS=1`, asserts status 101 and diagnostic output, and allocates interpolated cleanup strings in inner-before-outer order. The full 73-case Linux native runtime suite passes.

## D-0049 — Add explicit integer operations to std/math

- **Status:** Implemented for wrapping, checked and saturating add/subtract/multiply over supported integer types; broader numeric APIs remain unimplemented.
- **Context:** Design §§4.3 and 12 require checked, wrapping and saturating arithmetic in `std/math`, but the draft does not define names, signatures or the checked-result type.
- **Decision:** Provide same-type two-argument integer calls named `wrapping_add/sub/mul`, `checked_add/sub/mul` and `saturating_add/sub/mul`. Wrapping and saturating calls return the operand type. Checked calls return `Option<T>`, with overflow represented as `None` and success as `Some(value)`. Signed saturation clamps toward the relevant bound; unsigned subtraction underflow clamps to zero and unsigned addition/multiplication overflow clamp to the maximum. Float overloads and implicit conversions are rejected. These are explicit compiler-known calls that lower through typed MIR operations and LLVM checked-arithmetic intrinsics; `std/math` is recognized by the module loader.
- **Scope:** Checked/wrapping/saturating division, conversion helpers beyond the core `checked_cast` builtin, floating-point helpers and user-overloadable numeric traits are not implemented. The std/math API is an implementation choice against an underspecified draft, not a ratified standard-library contract.
- **Verification:** Sema tests cover all nine calls plus mixed-width, floating and wrong-arity diagnostics. MIR tests verify intrinsic operation metadata and reject malformed operations. LLVM tests inspect modular, overflow-aware and saturation lowering. Positive and compile-fail examples pass formatting/checks with the expected diagnostic codes. The native fixture exercises signed and unsigned boundary results in both debug and release, and the full 73-case Linux runtime suite passes.

## D-0050 — Represent function values with code and environment

- **Status:** Implemented for the current closure subset; language design remains draft.
- **Context:** The bootstrap represented `fn(A)->B` as a code pointer, while the draft ABI requires closure calls to pass an environment pointer and captured managed handles must remain visible to the collector. The user selected one representation for named functions and closures.
- **Decision:** Store function values as `{code, environment}`. Named function values and direct calls use a null environment. Closure functions receive a hidden environment pointer; captured values live in typed managed environments with precise descriptors. Captures are immutable snapshots by value. Shared mutation must use an explicitly captured managed `ref mut` handle. Parameter annotations may be inferred from an expected function type; without that context they are required.
- **Cost if wrong:** Function values grow to two pointers and all generated Vex function calls use the hidden environment parameter. The current bootstrap allocates an environment for every closure literal, including noncapturing closures; escape analysis and stack allocation remain future optimizations.

## D-0051 — Define checked numeric conversion behavior

- **Status:** Implemented for numeric source and target types; language design remains a draft.
- **Context:** §4.3 says `checked_cast` returns an `Option` for fallible conversions but does not detail fractional float-to-integer handling or whether conversions that follow IEEE rounding may fail.
- **Decision:** `checked_cast::<T>(x)` returns `None` exactly when the matching `x as T` conversion would trap. Integer narrowing and signedness changes fail when the mathematical value is outside the target range. Float-to-integer rejects NaN, infinities and values outside the target's half-open integer range, then truncates fractional values toward zero. Integer-to-float and float-to-float use the same IEEE rounding as `as` and return `Some`, including when narrowing produces infinity.
- **Safety:** LLVM range-checks float-to-integer inputs and selects a safe zero operand before `fptosi`/`fptoui`, avoiding poison for NaN or out-of-range values.
- **Verification:** Sema, MIR verifier and LLVM tests cover numeric types and malformed MIR. The native fixture covers integer limits, signedness, fractional truncation, NaN, infinity, and integer-to-f32 rounding; compile-fail examples check nonnumeric operands and arity.

## D-0052 — Bound finite tuple exhaustiveness before multiplication

- **Status:** Implemented and regression-tested; language design remains draft.
- **Context:** Tuple pattern coverage enumerates finite boolean and enum domains with a 1,024-assignment limit. Multiplying leaf cardinalities before checking the limit could overflow `int`, bypass the guard, and allocate an exponentially large assignment table.
- **Decision:** Before each multiplication, reject finite enumeration when the next positive factor would exceed `1024 / currentProduct`. In that case, use the existing conservative behavior and require an irrefutable tuple pattern or wildcard for exhaustiveness.
- **Verification:** A semantic regression checks a 40-field tuple of `Option<bool>` values with a wildcard arm; it completes without enumerating the oversized product. The focused sema test and full Go suite pass.
- **Scope:** This bounds compiler work but does not implement general mixed-constructor matrix exhaustiveness; the finite-domain subset remains unchanged.

## D-0053 — Check static generic interface constraints during monomorphization

- **Status:** Implemented for function and inherent-method type parameters; the language design remains a draft.
- **Context:** `design.md` requires generic constraints to be checked statically and generic bodies to be validated against their declared bounds. The compiler already specializes generic functions/methods and lowers concrete methods to direct calls, while runtime interface values and dynamic dispatch are not implemented.
- **Decision:** Retain ordered `T: Interface + Other` bounds for generic functions and inherent methods. Check generic template method calls against the signatures declared by its bounds, and reject calls that rely on methods outside those bounds. At each concrete specialization, require every bound interface's exact receiver, parameter and result signature on the concrete method set; then reuse existing monomorphization and direct method-call lowering. Report `VX-T095` for invalid bounds, unprovided methods or signature mismatches. Runtime interface conversion is not implied.
- **Verification:** Parser AST and formatter tests cover multiple bounds and idempotent formatting. Sema tests cover function/method bounds, missing methods, missing declared bounds, and mismatched receiver/parameter/result signatures. A session test confirms LLVM emits a concrete generic specialization and direct concrete method call. Positive and compile-fail examples pass/fail as documented. The native fixture passes in normal and GC-stress modes as part of the full 80-case Linux smoke suite run on WSL. CLI `check`, formatter checks and full Go checks are recorded in `PROGRESS.md`.
- **Scope:** Generic struct/enum bounds, generic interface declarations, runtime interface values, dynamic dispatch and interface conversions remain unimplemented. Imported interface bound names are rewritten by module flattening as recorded in D-0055. This static subset does not ratify the draft or claim full interface satisfaction at arbitrary assignment sites.

## D-0054 — Diagnose generic calls missing the explicit separator

- **Status:** Implemented in the parser; language design remains a draft.
- **Context:** `design.md` uses `name::<T>(...)` for explicit generic calls to distinguish type arguments from comparison operators. A likely typo `name<T>(...)` was otherwise parsed as a chained comparison and produced a less actionable diagnostic.
- **Decision:** When the parser sees an unparenthesized `Name < ... > (` comparison-chain shape, report `VX-P023` suggesting `::<...>`. Keep the AST/error recovery path intact and do not reinterpret the expression as a generic call. Ordinary comparisons and correctly written generic calls keep their existing behavior.
- **Verification:** Parser tests distinguish the missing-separator diagnostic from comparison-chain errors; formatter tests confirm malformed syntax yields no rewritten output; the positive explicit-call example remains covered by parser and formatter tests. A compile-fail example documents the negative case.
- **Scope:** This diagnostic only recognizes the direct name-call shape; generic values reached through fields or other expressions and the full grammar remain incomplete.

## D-0055 — Rewrite imported interface bounds in module graphs

- **Status:** Implemented for public imported interface names on generic functions and inherent methods; language design remains a draft.
- **Context:** The module flattener already rewrites imported interface declarations and signature types, but left generic bounds such as `T: d.Display` untouched. Semantic analysis then saw the module-qualified spelling as an undeclared interface, and bounded method lookup could not proceed.
- **Decision:** Rewrite every bound using the same source-file import table and visibility checks as ordinary types before flattening. The bound is replaced with the mangled interface symbol used by sema, for both free functions and methods. Private imported interfaces retain the existing `VX-MOD018` error.
- **Verification:** Session compilation covers an imported interface bound used by a generic function and a generic inherent method, checking that LLVM emits concrete specialization and method calls. A negative session test confirms private bounds fail; positive/negative multi-file examples are included.
- **Scope:** Runtime interface values and dynamic dispatch, generic interface declarations, and generic struct/enum bounds remain unsupported.

## D-0056 — Extend std/io.println primitive formatting

- **Status:** Implemented for strings, integers, floats, booleans, and Unicode scalar characters; standard-library design remains a draft.
- **Context:** The compiler intrinsic for `std/io.println` previously accepted only strings and integers, although the runtime already had explicit formatting routines for booleans, characters, and floating-point values for interpolation.
- **Decision:** Accept `bool`, `char`, `f32`, and `f64` directly and route them through those runtime formatters, preserving existing numeric and string behavior. Do not implicitly format arbitrary structs or other user-defined types; those continue to fail with `VX-T021` until a public `Display` API exists.
- **Verification:** Semantic tests accept each primitive family and reject a nominal struct. A session test verifies LLVM calls the runtime formatters, and the native fixture checks exact text for both floating widths, booleans and multi-byte characters in normal and GC-stress modes; both cases passed, and the complete 80-case Linux native smoke suite passed on WSL.
- **Scope:** This does not implement Reader/Writer abstractions, custom `Display`, formatting options, or other `std/io` APIs.

## D-0057 — Support Result<void, E> from main

- **Status:** Implemented for string errors and concrete errors with an explicit `display` method; language design remains a draft.
- **Context:** The design draft calls for an entrypoint that can return an error, while the compiler previously accepted only `void` and `i32`. The compiler has no general runtime interface values or dynamic dispatch, so requiring a general `Display` interface conversion would imply unsupported machinery.
- **Decision:** Accept `Result<void, str>` directly, and accept `Result<void, E>` for a concrete error type with `display(self: ref E) -> str`. Keep `void` and `i32` entrypoints. `Ok(())` exits with status 0; `Err(e)` writes `vex: ` plus the display string and a newline to stderr, then exits 1. Keep formatting explicit and statically dispatched. The generated wrapper uses GC shadow roots for the returned result and, when necessary, a managed receiver copy while `display` runs.
- **Verification:** Semantic tests cover accepted signatures and reject wrong success types, absent display methods, malformed methods, and unsupported entry signatures. Session/MIR/LLVM checks inspect Result lowering, diagnostics, roots and direct display calls. Two negative examples and three native fixtures cover accepted/rejected rules, error text and exit status. All three focused WSL runtime tests pass, including custom display under GC stress; the full Linux x86-64 WSL smoke suite passes 83 cases. Full Go tests and `go vet` pass.
- **Scope:** This does not implement task cancellation/failure cleanup, dynamic interface dispatch, or arbitrary runtime `Display` conversion. `design.md` remains a draft.


## D-0058 — Scope LSP completion to active match pattern bindings

- **Status:** Implemented for parser-supported tuple, enum payload, struct and direct binding patterns in same-buffer match statements and expressions; design remains a draft.
- **Context:** The language server already walks statement scopes for local completion, while the parser represents match bindings on each arm. Omitting them made guards and arm bodies harder to write; scanning nearby tokens would confuse binders with variant names and leak names across arms.
- **Decision:** Derive suggestions from parsed pattern AST nodes and add bindings only when the cursor lies in the corresponding arm's guard, value, or statement body. Filter `_` and the current scrutinee enum's unit/payload variant names. When parser recovery leaves no resolved scrutinee type, do not globally suppress enum names; preserving a possible binding is more useful than hiding it. Preserve the existing current-buffer boundary; imported/workspace symbols are outside this slice.
- **Verification:** LSP completion tests cover direct/payload bindings in statement and expression guards/bodies, tuple and struct field bindings, expression-block locals, unit-variant filtering by resolved scrutinee type, unrelated-variant collisions, parser-recovery fallback, prefix handling, and sibling-arm isolation. Focused and full Go tests pass.
- **Scope:** This does not add type information to completion items, resolve imported names, or implement cross-file/workspace completion.

## D-0059 — Widen boolean values at the runtime formatting ABI

- **Status:** Implemented in LLVM lowering.
- **Context:** Vex `bool` values are LLVM `i1`, while the C runtime's boolean formatting helper takes an `i8`. `std/io.println(bool)` already widened at the call boundary, but interpolation passed the `i1` value directly and produced invalid LLVM IR.
- **Decision:** Emit an explicit `zext i1` to `i8` before calling the runtime formatter from interpolation, matching the existing `println` path. Keep the runtime ABI and Vex boolean representation unchanged.
- **Verification:** LLVM regression coverage requires the widening instruction. The `defer_propagation.vx` fixture interpolates booleans and passes in debug/release and normal/GC-stress modes. The full 87-case Linux x86-64 runtime suite, full Go tests and `go vet` pass.
- **Scope:** This records a backend ABI correction; it does not add implicit boolean-to-integer conversion to Vex source.

## D-0060 — Track opaque leaves in finite tuple coverage

- **Status:** Implemented for existing wildcard, binding and irrefutable struct pattern forms; the broader constructor-matrix design remains a draft.
- **Context:** Tuple exhaustiveness enumerated only finite bool and enum values. As a result, a tuple such as `(bool, i32)` required a whole-tuple fallback even when both bool cases were covered and the integer was ignored. Struct-valued tuple fields caused the same limitation.
- **Decision:** Model a non-finite tuple leaf as one opaque coverage dimension. It can only be covered by a binding/wildcard or a currently irrefutable struct pattern. Literal patterns over opaque leaves do not contribute coverage, so an integer literal match still needs a fallback. Keep the existing 1,024 assignment cap and conservative behavior when a finite enum domain exceeds it.
- **Verification:** Sema and session tests cover statement/expression checking and LLVM compilation for mixed finite and opaque tuple fields; tests also cover missing bool cases and integer literal cases that need fallback. Positive and compile-fail examples exercise accepted and rejected cases. Existing formatter tests cover tuple and nested struct patterns. Windows and WSL Linux pass `go test -count=1 ./...`; `go vet ./...`, targeted `vex fmt --check`, positive `vex check`, and the negative example's expected `VX-T065` diagnostic pass. WSL commands set `ulimit -c 0`.
- **Scope:** This is not a general constructor-matrix algorithm and does not add nested literal patterns for opaque values or change the design draft.

## D-0061 — Analyze open same-module sibling files in the LSP

- **Status:** Implemented for sibling `.vx` files in the document's directory; imported-module navigation remains unfinished.
- **Context:** Same-buffer diagnostics, definition and references could not use declarations or errors from sibling files even though the compiler checks those files as a shared module. Repeated requests also need file-qualified spans because byte offsets are local to each file.
- **Decision:** Build a bounded same-directory source snapshot for diagnostics, definition and references, using open buffer contents in preference to disk. Analyze files through the existing `session.FrontendFiles` path. Carry source file names with references/targets, generate each result's URI and UTF-16 range from its own source file, and fall back to single-buffer analysis on module mismatches or when workspace limits are exceeded. Ignore symlink source entries and bound the scan to 2,048 files and 64 MiB.
- **Verification:** LSP tests cover cross-file function, type, field and method definitions; function references across three sibling files; unsaved sibling buffers for both navigation and diagnostics; disk reanalysis after a dirty buffer closes; and a separate-module sibling that must not resolve. Windows and WSL Linux pass `go test -count=1 ./...` and `go vet ./...`; `gofmt -d` and `git diff --check` are clean. WSL test/vet commands set `ulimit -c 0`.
- **Scope:** This does not search imported module directories or implement cancellation. Workspace features remain directory-scoped.

## D-0062 — Restrict LSP rename to resolution-preserving same-module edits

- **Status:** Implemented for symbols visible in the bounded same-directory module snapshot.
- **Context:** Textual replacement can silently capture local names, collide with declarations, or change which symbol a reference resolves to. Rename must preserve the parser and resolver's current meaning and should work for open and disk-only sibling files.
- **Decision:** Advertise `textDocument/rename` and return a `WorkspaceEdit.changes` mapping for the declaration and all references found in the same-module snapshot. Require the new spelling to lex as one non-keyword identifier; reject `_` and reserved `__` names. Reanalyze the edited snapshot before returning edits, and reject changes with diagnostics or where a renamed reference no longer resolves to the edited declaration. A same-spelling request returns an empty edit. Keep this bounded to same-directory source files and respect current open-buffer contents.
- **Verification:** Tests cover a function rename across the declaration, an open caller and a disk-only sibling; invalid identifiers and keywords; declaration collisions; and a local rename that would capture an inner binding. Windows and WSL Linux pass `go test -count=1 ./...` and `go vet ./...`; `gofmt -d` and `git diff --check` are clean. WSL test/vet commands set `ulimit -c 0`.
- **Scope:** This does not rename across imported modules or implement `workspace/executeCommand`, file operations, or cancellation. Rename errors report that symbol resolution would change; the protocol does not provide a detailed conflict range yet.

## D-0063 — Verify source-order evaluation in native execution

- **Status:** Verified for function arguments, ordinary binary operands, and logical short-circuit operators.
- **Context:** The design requires call arguments and non-logical operands to evaluate left-to-right, while `&&` and `||` must short-circuit. Existing native fixtures checked range endpoints and assignment-target bounds ordering, but did not directly exercise these expression cases.
- **Decision:** Add an explicit Vex runtime fixture whose side effects reveal evaluation order. Keep the semantics visible in source-level function calls and logical expressions; do not introduce implicit sequencing constructs.
- **Verification:** The Linux runtime fixture passed both normally and with `VEX_GC_STRESS=1`, printing argument 1 before argument 2, left operand before right operand, and no output from either skipped logical RHS.
- **Scope:** This does not establish ordering behavior for every expression form or add concurrency memory-order guarantees; broader evaluation-order coverage remains.

## D-0064 — Emit active-tag heap descriptors for payload enums

- **Status:** Implemented for heap-promoted payload enums.
- **Context:** Runtime ABI v3 already validates enum tags and scans the matching per-variant pointer map, but LLVM emitted flat maps for payload enums. Constructors zero inactive variant storage, making the flat maps safe but retaining stale inactive objects and leaving runtime tagged descriptors disconnected from compiler-generated values.
- **Decision:** Emit a tagged `VexDescriptor` for a promoted payload enum. Derive each variant's managed pointer offsets from the exact LLVM aggregate layout, recursively including structs, arrays, strings and references inside payload fields. Emit an explicit tag offset and per-variant pointer table. Keep flat descriptors for ordinary structs, unit-only enums and other managed values. Preserve MIR's flat inline root maps because inactive enum payload storage is zero-initialized; do not conflate heap-object descriptors with stack-root liveness.
- **Verification:** LLVM IR tests cover four distinct variant maps (direct reference, string, a reference nested through a struct, and two pointer leaves in a fixed array), tag offset and count, plus flat descriptors for a struct and unit enum. The existing runtime C harness verifies active variant survival and inactive variant reclamation under allocation stress. The complete 145-case Linux native suite exercises compiler-emitted payload enum descriptors, including GC-stress runs. Windows and WSL Linux pass `go test -count=1 ./...` and `go vet ./...`; `gofmt -d` and `git diff --check` are clean. WSL runs set `ulimit -c 0`.
- **Scope:** Nested enums inside structs still use the enclosing aggregate's flat pointer map, relying on zero-initialized inactive payload slots. Descriptor byte offsets depend on the backend's current LLVM layout and remain for the supported x86-64 target.

- **Verification update:** Tuple destructuring parsing, semantic checks, MIR aggregate projections, formatting, and Linux normal/GC-stress execution are verified for the documented subset. Windows and WSL Linux repository tests/vet pass; native Linux runtime suite passes 94 cases.

## D-0068 — SemVer requirements for local path dependencies

- **Status:** Implemented for exact and caret requirements; draft remains unratified.
- **Context:** The manifest draft demonstrates `^1.2.0`, while the bootstrap resolver currently accepts only path dependencies and ignores version requirements.
- **Decision:** Permit optional version beside path; validate exact SemVer identity or caret compatibility and check it against the selected local package before resolution succeeds. `vex add --version` emits the same form. Exact requirements include build metadata in package identity. Caret bounds follow SemVer zero-major rules; prereleases are eligible only for the same core version when the lower bound names a prerelease.
- **Limit:** No registry fetching, candidate search, backtracking, offline artifact cache, or operators beyond exact and caret ranges are implemented.

## D-0069 — Gate concurrency APIs on runtime mutator safety

- **Status:** Implementation sequencing decision; design remains draft.
- **Context:** The runtime heap, root stack, defer chains, collector and lifecycle state are global and unsynchronized. Generated Vex code can run between runtime calls, so a lock around allocator functions alone cannot prevent collection from reclaiming values used by another thread.
- **Decision:** Do not expose task/channel/atomic APIs until the runtime has per-mutator root registration and a stop-the-world safepoint protocol that safely coordinates GC. Treat Go race-detector results as compiler-host evidence only, not C runtime concurrency evidence.
- **Next evidence:** Multi-threaded C harnesses must verify registration, roots across collection, thread exit and shutdown; then compiler-generated task cases need cancellation and channel race stress before concurrency features are marked verified.

## D-0070 — Use bounded constructor specialization for match coverage

- **Status:** Implemented as a draft-aligned subset.
- **Context:** Finite tuple-product enumeration imposed a hard state cap and could miss exhaustive patterns over larger tuples. A syntax-only tuple catch-all check also treated tuple-bound enum variants as irrefutable.
- **Decision:** Normalize supported patterns to constructors and wildcards, then specialize the pattern matrix over tuple, bool, enum, and supported struct constructors. Guarded arms participate in reachability checks but never add coverage. Bound total search work; when the limit is exceeded, conservatively keep the candidate useful and require fallback coverage.
- **Limit:** Literal domains that are not finite remain opaque; full draft pattern semantics and all constructor forms are not claimed. The analysis is a compiler implementation choice and does not ratify `design.md`.

## D-0071 — Reject standalone CR line endings

- **Status:** Implemented for source trivia and comments; literal contents retain their own literal rules.
- **Context:** The design draft named LF and CRLF but did not state what a standalone CR meant. The lexer had treated it as whitespace, which could merge statements and report later parse errors at misleading line positions.
- **Decision:** Diagnose each standalone CR outside literal contents with `VX-L012`. Treat it as a line boundary for parser recovery and source coordinates, while preserving valid LF and CRLF behavior. Apply the same rule in nested comments, including comments inside interpolation expressions.
- **Verification:** Lexer tests assert the exact byte span and inserted semicolon behavior; source-coordinate, parser-recovery, block-comment, interpolation-comment, and formatter-no-rewrite tests and `examples/compile-fail/bare_carriage_return.vx` cover the boundary.

## D-0072 — Canonicalize the `byte` alias to `u8`

- **Status:** Implemented for semantic type identity; source spelling remains visible to the formatter.
- **Context:** The design draft declares `byte` an alias of `u8`, but semantic compatibility only recognized matching spellings, despite their shared `i8` backend representation.
- **Decision:** Resolve the built-in type name `byte` and the `byte` integer-literal suffix to canonical `u8` before type checking and generic instantiation. Preserve original token spellings in formatting. Keep ordinary no-implicit-conversion rules, so `byte`/`u8` do not widen to another integer type.
- **Verification:** Sema covers parameter, return, assignment, function type, and nested generic compatibility plus rejected widening. Formatter spelling and native execution have fixtures.

## D-0073 — Implement `never` bottom-flow incrementally

- **Status:** Partially implemented; draft coercion semantics remain unsupported.
- **Context:** `design.md` defines `never` as uninhabited and coercible to any type. The current compiler previously rejected the name entirely. A bare type-name acceptance would allow missing-value uses in MIR and invalid LLVM aggregate layouts.
- **Decision:** Accept `never` as a function result only when sema proves the body diverges. Treat it as bottom during expression typing: contextual value requirements may accept it without manufacturing a value, while storage/parameter positions remain rejected with `VX-T003`. Lower evaluated diverging expressions to no-value calls and `unreachable`; LLVM spells such functions as `void` + `noreturn`. Preserve short-circuit completion paths for `&&` and `||`. This is incremental implementation work and does not amend or ratify the draft.
- **Limit:** Broader generic/closure coercion, runtime behavior, and complete conformance have not been verified. Keep the feature IN PROGRESS and do not imply draft ratification.
- **Verification:** Focused sema/MIR/LLVM regression tests cover calls, arguments/callees, indirect closure calls, generic specializations, constructors, aggregates, branches, matches, loop inputs and short-circuiting. Clang parses emitted IR to an object without executing Vex source. `examples/never_divergence/main.vx` and `examples/never_function_values.vx` cover representative paths; the negative storage fixture remains checked separately.

## D-0074 — Emit typed MIR as versioned JSON

- **Status:** Implemented in the CLI for `--emit=mir`.
- **Context:** `design.md` lists `ast`, `hir`, `mir`, `llvm-ir`, and `obj` build emissions. Typed MIR already exists, but the CLI only exposed LLVM IR, and the draft does not define a textual MIR grammar.
- **Decision:** Define the current inspection output as an indented JSON envelope with `format: "vex-mir"`, `formatVersion: 1`, and a typed MIR module. Encode operation and terminator enum names symbolically. Lower through sema/MIR without invoking code generation or linking. Treat the schema as versioned tooling output, not as a stable source API.
- **Limit:** `hir` emission remains unsupported. The compiler has no HIR stage, so do not synthesize a misleading HIR output. AST and object emission are tracked in separate decisions.
- **Verification:** CLI tests invoke `build --emit=mir` on the Windows host and assert envelope version, function content, and symbolic operation/terminator names. The usual parser/type/MIR diagnostics remain the failure path.

## D-0075 — Emit the parsed root AST as versioned JSON

- **Status:** Implemented in the CLI for `--emit=ast`.
- **Context:** `design.md` lists AST emission as a build output. The parser AST is available, but the compiler has no HIR stage. AST inspection should not require type-correct input.
- **Decision:** Emit the selected root module's parsed AST in an indented `vex-ast` JSON envelope, version 1. Module graph loading and parsing still report malformed/import errors; semantic analysis and all later stages are skipped. This output is for tooling inspection and is not a stable public AST API.
- **Limit:** The JSON includes the root module's syntax tree, not a separately resolved/typed graph view. HIR emission remains unsupported.
- **Verification:** A CLI regression passes syntactically valid source with a return-type mismatch and asserts the AST envelope plus syntax nodes are emitted.

## D-0076 — Emit target-specific object files without linking

- **Status:** Implemented for x86-64 Linux objects.
- **Context:** `design.md` specifies object output from LLVM IR via clang/llc. Existing linker infrastructure compiled LLVM plus runtime C directly to executables and had no compile-only artifact path.
- **Decision:** Add an atomic clang `-c` path that emits only the Vex module object, passing `--target=x86_64-unknown-linux-gnu` explicitly so host clang defaults cannot silently produce a different object format. Honor the selected optimization level. Do not bundle the runtime or link an executable in `--emit=obj` mode.
- **Limit:** Only the configured x86-64 Linux ELF target is claimed; additional target configuration and runtime object packaging remain future work.
- **Verification:** Fake-runner tests assert compile-only arguments and preserve existing output on failure. A CLI test compiles Vex IR on this Windows host and verifies the output ELF magic; `llvm-readobj` confirms `elf64-x86-64`, relocatable type and `EM_X86_64`. No Vex source is executed.

## D-0077 — Keep parser dependencies out of MIR

- **Status:** Implemented for the current typed MIR pipeline.
- **Context:** The design requires MIR not to import parser code, but `compiler/mir/lower.go` contained the entire AST walker, so MIR imported parser and sema directly.
- **Decision:** Move AST/sema-result lowering to `compiler/lower`; keep MIR types, verification, root-map analysis and loop-poll checks in `compiler/mir`. Update session/backend callers and place lowering tests with the lowering package. Enforce forbidden frontend/backend imports with a package-boundary test.
- **Limit:** The initial lowerer consumed parser AST plus semantic results directly; the later partial HIR migration is tracked in D-0078. This refactor alone did not complete the design pipeline.
- **Verification:** Lowering, session and LLVM tests pass after the move; `compiler/mir` import-boundary test passes and checks parser, sema, codegen and linker package paths.

## D-0078 — Introduce typed HIR incrementally

- **Status:** In progress; the expression subset below is implemented and tested.
- **Context:** The design draft requires semantic analysis to feed HIR before typed MIR. Moving the full current lowerer at once would combine many independent expression and control-flow semantics.
- **Decision:** Add parser-independent typed HIR expression nodes that retain byte spans and resolved function/enum-name metadata. Convert and lower literals, names, non-borrow unary expressions, non-short-circuit binary expressions, casts, arrays and tuples through HIR. Keep the existing AST lowering fallback for forms without an HIR representation, including borrow and short-circuit expressions.
- **Limit:** This is not a complete HIR pipeline; statement/control-flow forms and most expressions still consume AST plus semantic results. HIR CLI emission remains unsupported until the representation and output schema are complete.
- **Verification:** A conversion test checks typed binary children and source spans; negative conversion coverage confirms borrow and short-circuit forms remain on the fallback. Existing lowerer tests cover the routed expression behavior.

## D-0079 — Carry resolved field and index operations in HIR

- **Status:** Implemented for field reads and index reads.
- **Context:** Field lowering needs sema-resolved indices and may need an explicit reference dereference; enum-variant field syntax also resolves to a tag. Indexing needs both operands typed before MIR construction. Keeping these operations on the AST path continued to make lowerer behavior depend directly on parser-keyed semantic maps.
- **Decision:** Add parser-independent HIR field and index nodes. Field nodes carry resolved field indices, dereference decisions and enum tags; index nodes carry typed object and index expressions. Lower these nodes to existing MIR operations. Unsupported or unresolved shapes retain the AST fallback.
- **Limit:** At the time of this decision, field writes, address-taking, index writes, slices, calls and propagation remained outside HIR. Later decisions moved selected assignment and expression forms into HIR; unsupported index targets still use AST lowering.
- **Verification:** Conversion tests check transfer of field index/dereference metadata and operand types; focused existing MIR tests cover array indexing, reference fields and struct-field lowering. Full Go tests, vet and whitespace checks are run for this change.

## D-0080 — Carry resolved ordinary calls in HIR

- **Status:** Implemented for ordinary direct calls, indirect function-value calls and resolved method calls.
- **Context:** Calls depend on semantic targets and, for methods, a receiver expression that must be evaluated before arguments. Method receiver owners may need a keep-alive operation after the call. Enum constructors, math intrinsics and checked casts have distinct MIR lowering rules.
- **Decision:** Add a parser-independent HIR call node carrying typed callee and arguments, resolved direct target, and optional resolved method receiver. Lower direct calls, indirect calls and methods through that node while preserving receiver/argument order and owner keep-alive behavior. Keep enum constructors and recognized intrinsics on the AST path until their distinct forms are represented.
- **Limit:** Calls with unsupported/untyped child expressions and special constructors/intrinsics initially fell back to AST lowering. Enum constructors later moved to HIR in D-0125, and math/checked-cast intrinsics in D-0136. Control-flow constructs and several expression families remain outside HIR.
- **Verification:** Conversion tests check specialized direct targets and method receiver retention. Focused lowerer tests cover direct/indirect/method behavior; repository-wide verification is run after the accompanying HIR short-circuit extension.

## D-0081 — Represent short-circuit operators in HIR

- **Status:** Implemented for `&&` and `||`.
- **Context:** These operators cannot lower as ordinary eager binary instructions. The design requires HIR to make surface behavior explicit while preserving evaluation order.
- **Decision:** Keep the logical operator and typed children in `hir.BinaryExpr`. Factor the CFG construction into a lowerer helper shared by HIR and legacy AST fallback, retaining conditional branches and a result slot so the right operand executes only when required.
- **Limit:** This does not represent borrow/address-taking expressions or the remaining AST-only forms.
- **Verification:** HIR conversion tests assert operator and child types; existing lowerer short-circuit tests verify the explicit CFG and evaluation behavior.

## D-0082 — Represent slice ranges in HIR

- **Status:** Implemented for typed slice expressions with optional start/end bounds.
- **Context:** Slice lowering must preserve the view type, exclusive-end range, omitted bounds and managed backing-array promotion. Direct parser-node access made this operation another AST-only branch.
- **Decision:** Add a typed HIR slice node with an object and optional bounds. Lower fixed-array sources only when they are named locals, promote their backing local, default an omitted start to zero, preserve omitted end as the MIR length sentinel, and emit `OpSliceRange` so existing MIR/backend range checks remain in force.
- **Limit:** Slice writes and mutable/read-only compatibility remain represented by existing MIR operations and semantic checks; borrow-based or otherwise unsupported child expressions still use AST fallback.
- **Verification:** HIR conversion tests cover optional bounds and view typing; focused lowerer tests cover array promotion, range lowering and mutable-slice stores.

## D-0083 — Carry checked propagation edges in HIR

- **Status:** Implemented for postfix `?` on matching `Option` and `Result` types.
- **Context:** Sema already validates matching propagation types and records success/failure tags, field indices and result payload type. MIR lowering previously re-read this map and enum payload layouts using the parser node.
- **Decision:** Add a parser-independent propagation HIR node containing the checked source/target types, tags, field indices, success payload type, source failure payload type and whether the target failure variant has a payload. Lower its failure branch to the existing explicit enum extraction/construction, defer cleanup and early return; continue with payload extraction on success.
- **Limit:** General `?` conversion/conversion traits and mismatched error types remain unsupported; only the semantically accepted matching Option/Result subset is represented.
- **Verification:** Conversion tests assert transfer of edge and payload metadata. Existing lowerer tests verify Option/Result propagation, void payloads and defer execution on failure; full suite, vet and whitespace checks are run for this change.

## D-0084 — Resolve named aggregate order in HIR

- **Status:** Implemented for named struct literals and named enum payload literals.
- **Context:** MIR aggregate operands are positional even though source initializers are named. The AST lowerer previously searched sema declarations by field name while constructing MIR operands.
- **Decision:** Convert named initializers to HIR aggregate elements in declaration order, carrying an aggregate kind and enum tag where applicable. Lower the ordered values to `OpStruct`, `OpEnumConstruct`, or `OpEnumConst` while preserving MIR's explicit operand sentinels.
- **Limit:** Call-form enum constructors and unsupported/diverging field expressions remain on AST lowering. The rest of the expression and statement IR migration is incomplete.
- **Verification:** A conversion test verifies declared struct order despite reordered source fields. Existing lowerer tests verify named enum payload arity and struct construction; full suite, vet and whitespace checks are run for this change.

## D-0085 — Represent unit and interpolated strings in HIR

- **Status:** Implemented for unit expressions and typed interpolation segments.
- **Context:** Interpolation combines decoded text segments with typed expressions; formatting and concatenation must preserve segment order and mark managed allocation safepoints. Unit is a valid expression in selected void contexts and has no runtime value.
- **Decision:** Add parser-independent HIR nodes for unit and interpolated strings. Preserve segment text, expression nodes, source spans and the string result type. Lower expression segments through HIR, format non-string values as before, and keep concatenation safepoints explicit; unit lowers to the existing no-value sentinel.
- **Limit:** Closures and statement-bearing block/control-flow expressions require statement HIR and remain on the AST path.
- **Verification:** Conversion tests assert segment order and expression types; existing interpolation tests cover format operations, safepoints and concatenation. Full Go tests, vet and whitespace checks are run for this change.

## D-0086 — Lower statement-free if expressions from HIR

- **Status:** Implemented for if expressions whose two value blocks contain no statements.
- **Context:** Result-valued if expressions already lower to explicit conditional branches and a typed result slot, but the lowerer took parser `IfExpr` and `BlockExpr` nodes directly.
- **Decision:** Add a typed HIR if node with a boolean condition and typed then/else values. Share the existing MIR join construction between HIR and AST inputs. Keep statement-bearing result blocks on AST lowering until HIR has statement and scope nodes.
- **Limit:** Only statement-free branches with fully representable child expressions enter HIR. The full block/control-flow HIR remains incomplete.
- **Verification:** Conversion tests check condition/result types; existing if lowering and MIR verifier tests cover join paths and both-return branches. Full Go tests, vet and whitespace checks are run for this change.

## D-0087 — Lower simple match expressions from HIR

- **Status:** Implemented for unguarded literal, unit-enum-variant and catch-all arms.
- **Context:** Match expressions carry result values and become explicit MIR branch chains and joins. Reusing parser patterns directly in HIR would retain frontend dependencies and hide resolution.
- **Decision:** Add parser-independent match nodes with typed scrutinee/results and normalized literal, resolved unit-enum-tag and catch-all pattern kinds. Lower them into explicit comparison branches, per-arm bindings for catch-all names, a result slot and a join. The exhausted fallback is unreachable because sema validates match coverage.
- **Limit:** Guards, or-patterns, payload/nested patterns and statement-bearing arms continue through the AST path.
- **Verification:** Conversion tests check typed literal arms. Existing lowerer tests cover bool and enum match branches, result joins and payload-match fallback; full suite, vet and whitespace checks are run for this change.

## D-0088 — Introduce a typed HIR statement subset

- **Status:** Implemented for bindings, local assignments, expression statements, returns, nested blocks, break/continue and representable if-statements.
- **Context:** Closures and statement-bearing expression arms require statements and lexical scopes to exist in HIR. Directly embedding parser statement nodes would violate the intended parser-to-HIR boundary.
- **Decision:** Add parser-independent statement nodes and convert only statements whose expressions and children have complete HIR representations. Lower them with scope save/restore, local slot creation, existing defer cleanup on return, and explicit conditional CFGs. Unsupported statements retain the AST lowering fallback.
- **Limit:** Aggregate patterns and unsupported statement children remain outside HIR. Closure creation and capture environment construction still use semantic result metadata.
- **Verification:** Conversion tests assert local and return types; repository lowering regressions exercise statements across functions and closures. Full Go tests, vet, and whitespace checks pass.

## D-0089 — Carry loop targets and defer sites in HIR

- **Status:** Implemented for while, infinite loop, range, foreach, break/continue and prepared defer statements.
- **Context:** Loop lowering must preserve poll safepoints and exact break/continue destinations. Defer lowering depends on precomputed payload layouts and distinct registration sites.
- **Decision:** Add typed HIR loop nodes and lower them with the existing explicit CFG, scoped local slots and poll placement. Represent defer calls with a parser-independent call node and resolve their prepared payload metadata by the source span identity; retain AST preanalysis to allocate ABI/layout metadata.
- **Limit:** HIR defer support covers the existing named direct/function-value form; unsupported calls and blocks fall back. Advanced match patterns and aggregate bindings remain AST-driven.
- **Verification:** Existing range/foreach/poll, nested-loop, defer capture/LIFO and loop-defer tests pass through the HIR path; full suite, vet and whitespace checks are run.

## D-0090 — Lower simple guarded match statements from HIR

- **Status:** Implemented for literal, unit-enum and catch-all patterns with optional guards.
- **Context:** Statement matches need ordered pattern tests, bindings, guard fallthrough and arm scopes. The expression HIR pattern representation already carries resolved literals/tags without parser nodes.
- **Decision:** Add HIR statement-match nodes with typed scrutinee, normalized simple patterns, optional typed guards and statement blocks. Lower to explicit comparison/guard branches, catch-all binding slots, scoped arm bodies and the semantic all-return terminator. Unsupported patterns retain AST lowering.
- **Limit:** Payload, tuple, struct, or-pattern and nested pattern bindings are not represented in this HIR subset.
- **Verification:** Conversion tests cover guarded literal patterns; existing match/guard lowerer tests cover branch ordering and fallback forms. Full suite, vet and whitespace checks are run.

## D-0091 — Carry closure signatures and captures in HIR

- **Status:** Implemented for closures whose bodies convert to the supported HIR statement subset and contain no defer registration.
- **Context:** Closure lowering reads semantic parameter/capture maps keyed by parser nodes and walks parser statements, although the runtime representation is a code/environment pair.
- **Decision:** Add a parser-independent closure node carrying the resolved function type, parameter types, by-value capture names/types/spans and HIR body. Construct the same typed environment layout and `{code, environment}` pair from this node. Keep unsupported or defer-containing bodies on the AST fallback.
- **Limit:** HIR construction still consumes sema metadata; closure bodies using unsupported statements remain on AST lowering.
- **Verification:** Conversion tests assert signature and capture layout; existing closure lowering tests verify generated closure functions, indirect calls and capture environment construction. Full suite, vet and whitespace checks are run.

## D-0092 — Represent local borrows in HIR

- **Status:** Implemented for local binding borrows spelled `&`, `&mut`, `ref` and `ref mut`.
- **Context:** The parser normalizes `ref` forms to an ampersand unary node. Local borrows promote a binding and emit an address instruction; interior borrows retain an owner, and temporary receiver borrows allocate a promoted spill.
- **Decision:** Add a parser-independent HIR borrow node carrying the resolved local name, result type, mutability and span. Lower it directly to a promoted local address. Subsequent decisions add explicit HIR nodes for field and temporary borrows.
- **Limit:** HIR conversion still consumes semantic metadata; this does not broaden sema acceptance or change borrow diagnostics.
- **Verification:** Conversion and MIR tests cover local, field and temporary receiver borrow forms, type/capability preservation, owner retention and MIR verification. Repository checks pass.

## D-0093 — Represent addressable field borrows in HIR

- **Status:** Implemented for semantically resolved addressable field paths.
- **Context:** An interior reference uses resolved field offsets and must preserve its managed owner across safepoints. The existing MIR operation `OpFieldAddress` and owner-root behavior already encode these semantics.
- **Decision:** Add a distinct HIR interior-borrow node carrying the typed field path and mutability. Lower names, nested fields and explicit dereferences to promoted-local addresses and `OpFieldAddress`, and associate the resulting reference with its owner as before.
- **Limit:** This does not extend semantic addressability or borrowing rules; HIR accepts only operands fully represented by existing resolved HIR field/name/dereference nodes.
- **Verification:** Conversion tests cover resolved field metadata; existing MIR regressions cover owner retention at call safepoints, mutable field references and nested field updates. Full Go checks pass.

## D-0094 — Represent temporary method receiver borrows in HIR

- **Status:** Implemented for semantically approved, non-escaping temporary method receivers.
- **Context:** Method-call resolution may synthesize a borrow around a temporary value. Lowering must evaluate it once, spill it into a promoted local and pass its address for the duration of the call.
- **Decision:** Add a parser-independent HIR temporary-borrow node carrying the typed operand, mutability and result type. Lower it by evaluating the operand once, storing it into a promoted receiver local, and taking that local's address.
- **Limit:** Sema continues to reject temporary receivers whose references may escape through a result or mutable-reference argument. No lifetime rule changes.
- **Verification:** Conversion tests check temporary operands and mutable capability. Existing method receiver regression covers shared and mutable temporaries and direct calls; focused and full Go checks pass.

## D-0095 — Enforce single-thread runtime ownership

- **Status:** Superseded by D-0163. Unregistered runtime callers remain rejected; explicitly attached mutators are supported by the cooperative collector.
- **Context:** The embedded collector, shadow roots, defer chains, heap list and lifecycle were process-global. A foreign thread could previously enter runtime APIs and corrupt those structures.
- **Decision:** Use a C11 thread-local owner marker and an atomic lifecycle claim. Set ownership only after successful ABI validation and runtime initialization. Every runtime API checks thread ownership before touching shared runtime state; lifecycle entrypoints have equivalent guards. Foreign-thread access fails with status 70. No concurrent runtime semantics are introduced.
- **Limit:** This does not provide per-thread root/defer chains, synchronization for the heap/collector, safepoint rendezvous, Send/Share checking, or task/channel APIs. Those remain required before concurrent Vex execution.
- **Verification:** Added Linux-only pthread harnesses for foreign-thread allocation, collection, root push/pop, defer registration, heap counters, polling, shutdown and nonallocating formatting, plus competing initialization. The focused harness tests compile and execute only on Linux x86-64; this Windows run confirms they skip on the unsupported host, so their behavior remains for Linux CI.

## D-0096 — Pin the LLVM toolchain used by Linux CI

- **Status:** Implemented in the workflow; hosted-runner verification is pending.
- **Context:** Linux CI installed an unversioned `clang` package, while the developer bootstrap and `toolchain.json` require LLVM 21.1.8 including `clang`, `llvm-config` and `ld.lld`.
- **Decision:** Install LLVM 21.1.8 in Linux CI through the exact-version installer action pinned to its v2.0.9 commit. Add a shared checker that reads the required version from `toolchain.json` and verifies the required executables; invoke it from CI and the developer bootstrap.
- **Limit:** CI still depends on the installer action's published Linux binary for 21.1.8, and this workflow has not run on a hosted Linux runner during this session.
- **Verification:** Reviewed the action's documented exact-version input and its published Linux x64 21.1.8 asset. The checker is shared by workflow and bootstrap; hosted CI must confirm installation and runtime-suite compatibility.

## D-0097 — Keep `?` within its function boundary

- **Status:** Implemented and regression-tested for the currently supported matching `Option`/`Result` propagation subset.
- **Decision:** A `?` expression returns through its immediately enclosing function, including when that function is a closure. It cannot propagate through the closure into the enclosing function. `Result` propagation requires identical error types; conversions and mapping remain explicit but unsupported pending a clear draft syntax.
- **Verification:** Added `examples/propagation_closures.vx` and `examples/compile-fail/propagation_cannot_escape_closure.vx`, with a targeted `VX-T018` semantic regression. Existing defer propagation tests cover cleanup on early error returns. Full native runtime execution remains platform-gated.

## D-0098 — Centralize supported standard-library module metadata

- **Status:** Implemented for the three compiler-provided intrinsic modules.
- **Context:** The module resolver and semantic checker independently hard-coded standard-library paths, while default aliases and intrinsic categories were repeated in semantic analysis.
- **Decision:** Keep a small `compiler/stdlib` registry for supported module paths, aliases and intrinsic categories. It describes compiler support only and does not imply that the draft's planned source modules exist.
- **Limit:** `std/fmt` and other draft-listed modules remain unsupported; `examples/compile-fail/stdlib_module_unimplemented.vx` must continue to fail with `VX-MOD005` at module resolution until an implementation exists.
- **Verification:** Registry tests check supported paths/aliases and unsupported paths. Sema tests check rejection; the compile-fail CLI harness checks the negative example. Full Go tests and vet are required before recording completion.

## D-0099 — Validate explicit CLI target selection

- **Status:** Implemented for the single currently supported target.
- **Context:** The draft requires a `--target` build flag and early flag validation, while the compiler and linker only support Linux x86-64.
- **Decision:** Accept the exact `x86_64-unknown-linux-gnu` triple in joined or separate option form, use it in the default output path, and reject all other triples before loading source. A backend-neutral target package supplies that identity to LLVM IR emission and clang invocations, preventing the CLI and emitted artifacts from drifting. This makes target selection explicit without implying cross-compilation.
- **Verification:** CLI tests cover both accepted forms, output directory selection, and early rejection of an unsupported target; LLVM and linker tests assert the emitted triple and clang target argument. Host-native linking remains separately restricted to Linux x86-64.

## D-0100 — Define the initial `--sanitize` mode as AddressSanitizer

- **Status:** Implemented in CLI parsing and clang invocation; a Linux CI smoke step is configured, with hosted-run validation pending.
- **Context:** The draft lists `--sanitize` as a debug runtime option but does not name a sanitizer or define supported combinations.
- **Decision:** Give the no-value `--sanitize` flag one explicit meaning: AddressSanitizer instrumentation for debug linked builds and object emission. Reject release, AST, MIR and LLVM IR combinations. Keep sanitized output paths and cache entries distinct, and require the Linux x86-64 host/runtime supported by this toolchain.
- **Limit:** This does not claim ASan support for other platforms or sanitizers. Linux CI must compile and run an instrumented fixture before runtime sanitizer coverage is verified.
- **Verification:** CLI tests cover accepted state and rejected combinations; linker tests assert `-fsanitize=address` for LLVM and embedded C runtime compilation; cache tests prove sanitized and regular artifacts cannot alias. A Linux-only negative test requires an ASan report for an intentionally out-of-bounds LLVM stack write, and CI runs a positive sanitized Vex fixture. Hosted CI has not yet run.

## D-0101 — Keep `--gc-stress` scoped to program execution

- **Status:** Implemented for debug `vex run`.
- **Context:** The runtime already supports `VEX_GC_STRESS=1`, but the CLI required users to manage the variable manually. A standalone build cannot choose a process environment for future executions without encoding a separate runtime configuration into the artifact.
- **Decision:** Expose `--gc-stress` on `vex run` only. Set `VEX_GC_STRESS=1` in the launched child's environment, overriding prior values while leaving the compiler process environment unchanged. Reject the option for standalone `build` and for release profile runs.
- **Verification:** CLI parser tests cover the supported run option and rejected build/release/value cases; environment tests prove only one override is passed to the child. Linux CI runs `tests/runtime/closures.vx` with the parent environment set to invalid GC stress; this fixture captures an allocated managed string, so success requires the CLI to override the child value and the runtime to retain the closure environment under collection. Hosted-run evidence remains pending.

## D-0102 — Carry local tuple binding patterns as typed HIR

- **Status:** Implemented for nested irrefutable name/discard tuple patterns.
- **Context:** Local tuple destructuring was already accepted by sema and lowered from the parser AST, while closure bodies and other supported statements used HIR. This made HIR conversion fall back for a pattern the compiler already understood.
- **Decision:** Represent only the accepted local binding subset—names, `_`, and recursively nested tuples—in a typed HIR pattern. Preserve each pattern node's source span and resolved type; lower tuple nodes with indexed field extraction and bind name leaves with the declaration's mutability. Discard-only subtrees emit no extraction. Refutable and aggregate match patterns remain outside this HIR node.
- **Verification:** A source-driven HIR conversion test checks nested names, discard, mutability and resolved types; a closure lowering regression checks MIR field extraction and local bindings. The Linux closure fixture covers the same pattern in normal and GC-stress execution, pending hosted/runtime execution evidence.

## D-0103 — Preserve statement-bearing value blocks in typed HIR

- **Status:** Implemented when all arm statements have HIR nodes; unsupported arms retain AST lowering.
- **Context:** The compiler already accepted and lowered value-producing `if` expressions whose branches contain statements and a trailing value, but typed HIR accepted only statement-free branches.
- **Decision:** Represent each branch as a typed HIR block expression containing its scoped statements and trailing value. Reuse the existing HIR statement subset and lexical-scope handling. Keep AST fallback when branch contents cannot be represented, including defer-bearing closure cases whose cleanup sites are prepared by AST lowering.
- **Verification:** Source-driven tests check converted branch statements and types, closure MIR contains both branch locals and the conditional, and a defer-containing nested closure confirms AST fallback retains `OpDeferPush`. The existing `tests/runtime/if_expressions` fixture covers binding, assignment, nested conditions and reference results under normal and GC-stress Linux runs; this Windows session does not execute that fixture.

## D-0104 — Carry supported match guards in typed HIR

- **Status:** Implemented for literal, unit-enum-tag and catch-all expression patterns with representable arm values.
- **Context:** Match expressions with guards and block-valued arms were already accepted and lowered from AST, while HIR rejected every guarded expression arm.
- **Decision:** Preserve the guard expression as a typed HIR child, evaluate it only after the pattern matches and its binding is in scope, and branch a false guard to the next pattern test. A guarded catch-all is not exhaustive for lowering and must retain a fallthrough edge. Payload, nested and or-pattern expression forms remain on AST until their binding and comparison data have HIR representations.
- **Verification:** Source-driven tests confirm guard and block-arm types and require a separate guard conditional in MIR. The Linux smoke fixture exercises a true guard, false-guard fallthrough and block-valued result in normal and GC-stress runs; native execution remains pending on Linux CI.

## D-0105 — Carry positional enum payload bindings in HIR match expressions

- **Status:** Implemented for positional name/discard payload patterns in expression matches.
- **Context:** Guarded enum payload expression matches were already accepted and correctly lowered from AST, but HIR fell back for every payload variant. This prevented HIR guards from binding and using a payload name.
- **Decision:** Preserve each positional payload name or `_` discard and its declared field type in the HIR pattern. Extract named payloads after the tag test and before guard evaluation so the name is in scope for both the guard and arm result. Keep literal payload comparisons, named/aggregate payload patterns, nested patterns and or-patterns on AST lowering until HIR carries the required compare/binding semantics.
- **Verification:** A source-driven regression checks the HIR names, discard, field type, guard, and MIR `OpEnumPayload` extraction. Existing `tests/runtime/match_guards/main.vx` exercises named/discard payload bindings including a managed reference under normal and GC-stress Linux runs; native execution remains pending on Linux CI.

## D-0106 — Qualify user-defined enum variants

- **Status:** Implemented for the supported enum constructor and pattern forms.
- **Context:** §5.2 says enum variant expressions and patterns use the qualified form `Event.Variant`, while the language tour uses unqualified `Ok(contents)` and the prelude names `Ok`, `Err`, `Some`, and `None` are described as ordinary identifiers. The current checker also accepts unqualified names for user-defined enum constructors and match patterns.
- **Decision:** Require `Enum.Variant` for user-defined enum constructors and match patterns. Preserve unqualified `Some`/`None`/`Ok`/`Err` when the expected prelude `Option` or `Result` type selects the variant. For generic enums, use the expected type or match scrutinee to select concrete arguments while keeping the enum qualifier visible in source.
- **Limit:** This is a draft clarification, not a ratified language specification. Generic qualification resolves against the expected result type or match scrutinee; context-free generic constructors are rejected with `VX-T097` because their type arguments cannot be determined.
- **Verification:** Added positive qualified custom variants, including generic construction and matching, retained contextual prelude cases, and negative custom unqualified constructor/pattern cases with one `VX-T079` diagnostic, plus a context-free generic constructor case with `VX-T097`. Updated semantic, lowering, module, and runtime source fixtures. Runtime fixtures are type-checked and formatter-checked here; native execution remains a Linux CI check.

## D-0107 — Preserve spacing for binary bitwise ampersand

- **Status:** Implemented in formatter token layout.
- **Context:** Unary address-of and binary bitwise `&` share a lexer token. The formatter previously emitted binary expressions such as `value &3` without a space after the operator, including when nested under unary `~`.
- **Decision:** Classify `&` as prefix when the preceding token cannot end an expression; otherwise treat it as binary for spacing. Keep prefix `&value` compact and place spaces around binary `left & right`. The formatter continues to preserve the programmer's choice between `&` and `ref` reference syntax.
- **Verification:** A formatter regression covers standalone `~value`, `~(value & 3)`, and binary `&` after postfix `?`, with idempotence. Existing parser and semantic tests cover address-of/bitwise disambiguation; reference and bitwise examples pass formatter checks.

## D-0108 — Distinguish prefix and binary operator spacing

- **Status:** Implemented in formatter token layout for the supported prefix operators.
- **Context:** The same token kinds represent prefix dereference/multiplication (`*`) and negation/subtraction (`-`). The formatter treated them uniformly, producing `left *right` and `- value` even though the parser distinguished their roles.
- **Decision:** Identify prefix operator tokens from whether the preceding token can end an expression. Keep the operator adjacent to its operand for prefix forms, and retain spaces around binary multiplication/subtraction. Ensure a prefix operator following an infix operator is still separated from it.
- **Verification:** Formatter tests assert `left * right`, `*value`, `-value`, `left - right`, `!value`, `left && !right`, and prefix operands after infix operators, plus idempotence. Parser and semantic behavior is unchanged.

## D-0109 — Define the initial `std/time` clock API

- **Status:** Implemented as a clock-read subset; typed durations and other time APIs remain planned.
- **Decision:** Expose `time.monotonic_ns() -> i64` for elapsed-time measurement with an unspecified origin and `time.wall_time_ns() -> i64` for Unix-epoch wall time. Callers see the unit in the function name; the compiler performs no unit conversion. Generic calendar, timezone, sleep and duration APIs are outside this first slice.
- **Failure behavior:** The POSIX clock calls are expected to exist on the supported Linux target. If a call fails or its nanoseconds cannot fit in signed i64, the runtime emits a fatal diagnostic and exits with status 70. Such a failure indicates a broken host/runtime invariant rather than a recoverable user input error.
- **ABI:** Adding the runtime clock entry points advances the embedded compiler/runtime ABI from version 3 to 4.
- **Verification:** Added stdlib registration, semantic signature and error tests, formatter idempotence coverage, LLVM/MIR intrinsic verification, a positive example and a compile-fail wrong-arity fixture. The clock C harness checks monotonic non-regression and compares wall-clock seconds with `time(NULL)`; it compiled and passed under WSL Ubuntu x86-64 with clang. The Go runtime test itself is skipped on the Windows host and remains covered by Linux CI.

## D-0110 — Run the AddressSanitizer pass on generated LLVM IR

- **Status:** Implemented for the Linux x86-64 debug sanitizer path.
- **Context:** Passing `-fsanitize=address` to clang instruments the embedded C runtime but does not instrument arbitrary textual LLVM IR supplied as an input. The negative LLVM fixture returned success on the pinned toolchain, so the prior claim that generated Vex functions were instrumented was unsupported.
- **Decision:** For sanitizer builds, add the LLVM `sanitize_address` function attribute to generated function definitions and run `opt -passes=asan` before clang links the instrumented IR and C runtime. Sanitized cache identity includes the opt path, version and executable hash. Require the pinned opt binary in the Linux toolchain check.
- **Verification:** The linker integration now detects an intentional stack-buffer-overflow in textual LLVM IR; Linux linker, runtime and project smoke tests pass with the pinned LLVM 21.1.8 toolchain in WSL.

## D-0111 — Require explicit opt-in for documentation example execution

- **Status:** Implemented for marked standalone Vex modules on Linux x86-64.
- **Context:** The design requires doctests to execute only when explicitly requested and prohibits execution during ordinary documentation generation or viewing. It does not define a fence marker or executable example shape.
- **Decision:** Preserve normal fenced `vx` examples as rendered documentation. Treat only fences labeled `vx doctest` as executable, and require each such fence to contain a complete Vex module with `fn main`. `vex doc --doctest` explicitly builds and runs those modules one at a time in temporary working directories; plain `vex doc` never executes them. Bound the discovered test count to 128 and total source to 1 MiB; stop a running example after 30 seconds. Failed examples prevent documentation replacement. The command is available only on the supported Linux x86-64 native execution host.
- **Security and limitations:** Doctests are not sandboxed and execute with the invoking user's process permissions; `--doctest` must therefore be used only for reviewed documentation. Temporary directories isolate relative file outputs and build artifacts but do not restrict absolute paths or network access.
- **Verification:** Parser tests cover marker recognition, preserved source indentation and unterminated fences. CLI tests verify ordinary generation does not execute, explicit success runs and reports the program, compile failure and nonzero exit fail generation without writing documentation, and unsupported hosts reject execution. The Linux CLI integration tests pass in WSL with pinned Go/LLVM.

## D-0112 — Bind nested enum payload patterns recursively

- **Status:** Implemented for recursively supported tuple and enum patterns; the design draft remains nonnormative.
- **Context:** Exhaustiveness analysis already specialized bounded nested constructor matrices, but tuple pattern binding rejected enum constructors below the first payload level. This made otherwise exhaustively covered mixed tuple/Option matches fail semantic analysis.
- **Decision:** Bind each positional enum payload pattern recursively against the declared payload field type. This lets context resolve unit variants such as `None` and nested constructors such as `Some(Some(true))`, while retaining existing duplicate-name, type and exhaustiveness checks.
- **Verification:** Semantic positive/negative regressions, a positive example, a missing-leaf compile-fail example and normal/GC-stress native statement/expression fixtures cover the supported subset. Full-suite verification is recorded in `PROGRESS.md`.

## D-0113 — Apply nested enum matching at match roots

- **Status:** Implemented for recursively nested positional enum constructors in the currently supported match forms.
- **Context:** Recursive payload binding and lowering first covered enum patterns nested in tuple patterns. The same constructor tree at the root of a match still failed binding, failed to extract nested names, and could have its non-exhaustive matrix result masked by legacy outer-variant accounting.
- **Decision:** Resolve nested payload patterns against each enum field's instantiated type, recursively lower tag and literal tests and payload extraction, and let matrix exhaustiveness report a missing nested leaf when legacy per-variant counts cannot describe it.
- **Verification:** Semantic/lowering regressions and a negative example cover exhaustiveness and `VX-T065`; native normal and GC-stress fixtures cover nested constructor dispatch and a nested payload binding. Broader draft patterns remain incomplete.

## D-0114 — Restrict nested or-patterns to binding-free literals initially

- **Status:** Superseded by D-0115.
- **Context:** The parser and coverage matrix accept nested `|`, but recursive binders and lowering had no branch-aware way to assign names from whichever nested alternative matched.
- **Decision:** This was an initial bounded implementation. Parser-level nested pattern expansion made branch-specific lowering feasible, so binding-free-only acceptance is no longer the intended restriction.
- **Verification:** Its binding-free subset remains covered; the nested-binding limitation was removed by D-0115.

## D-0115 — Expand nested or-patterns into grouped match arms

- **Status:** Implemented for tuple and positional enum payload pattern trees up to the bounded expansion limit.
- **Context:** Nested alternatives need branch-specific tests and binding extraction, while the existing checker and lowerer already handle top-level alternatives as separate arms grouped by shared body/value.
- **Decision:** Distribute nested `|` alternatives through tuple elements and positional constructor arguments into equivalent alternative patterns. Keep them as one grouped arm set so existing scope/signature checks require equal bound names and types and lowering extracts bindings on the selected branch. Cap expansion at 256 alternatives and report `VX-P024` before semantic analysis when the cap is exceeded. Nested or-patterns inside named aggregate fields remain deferred.
- **Verification:** Parser tests exercise the overflow diagnostic; sema tests cover nested constructors with identical payload bindings, the compile-fail fixture rejects mismatched bindings with `VX-T075`, and native normal/GC-stress fixtures cover nested enum and tuple bindings.

## D-0116 — Match named struct fields with supported literals

- **Status:** Implemented for named struct fields with supported literal patterns, names, `_`, and nested struct patterns.
- **Context:** Struct patterns already bound names and nested structs, but rejected literal leaves, preventing finite fields such as `bool` from participating in exhaustive matches.
- **Decision:** Typecheck literal field patterns against the declared field type. Treat a pattern as irrefutable only when all field patterns are names, `_`, or recursively irrefutable struct patterns; lower refutable literal leaves as explicit field extraction and equality tests. Keep coverage analysis responsible for proving finite-field exhaustiveness.
- **Verification:** Semantic tests cover exhaustive and incomplete statement/expression matches and invalid literal types. A compile-fail example expects `VX-T065`; formatter output and native normal/GC-stress statement/expression fixtures cover the accepted form.

## D-0117 — Permit repeated GC descriptor pointer offsets

- **Status:** Implemented.
- **Context:** Runtime descriptor validation compared each pointer offset with every preceding offset, making validation quadratic. Repeated offsets cannot cause an invalid read; they only cause the same root slot to be scanned more than once, and the collector's mark bit makes repeated visits idempotent.
- **Decision:** Validate every offset's bounds and alignment in one linear pass, and permit duplicates. Compiler-generated layouts continue to emit unique offsets; the runtime accepts equivalent externally supplied descriptors without quadratic work.
- **Verification:** A Linux C runtime harness builds a descriptor with a repeated child pointer offset, proves the child remains reachable during collection, and verifies both objects are reclaimed after the root is removed.

## D-0118 — Separate type nesting from aggregate parser recursion

- **Status:** Implemented.
- **Context:** The parser used one depth counter both for total recursive calls and for the stricter nested-type limit. This made a simple local type annotation fail inside otherwise permitted deeply nested blocks.
- **Decision:** Keep the aggregate recursion guard for stack safety, count recursive type grammar separately for the 256-level type limit, and cap each expression-tail binary/postfix chain at 512 nodes so iterative parsing cannot create an unbounded left-associated semantic walk.
- **Verification:** Parser stress tests exercise deep types, expressions, blocks, embedded interpolation expressions, and left-associated operator/field chains. The nesting budget is carried into embedded interpolation parsers so nested strings cannot reset it. A positive regression confirms a shallow type annotation still parses inside 300 nested blocks, and a maximum-length arithmetic chain passes sema; over-limit nesting reports the targeted parser diagnostic.

## D-0119 — Apply the source byte ceiling to direct frontend calls

- **Status:** Implemented.
- **Context:** Project loading already limited a complete module graph to 64 MiB, but direct frontend calls used by the LSP parsed an unbounded document buffer.
- **Decision:** Enforce the same byte ceiling before lexing in the shared direct frontend path. Return `VX-MOD010` and skip lexing/parsing when the source is larger than the limit; project graph loading retains its aggregate file/byte checks.
- **Verification:** A session test confirms a source exactly at the configured limit is accepted and an over-limit source returns only `VX-MOD010` without an AST or typed result.





## D-0120 — Make CLI test execution time limits explicit

- **Status:** Implemented.
- **Context:** `vex test` executes compiled Vex tests and the repository smoke harness. A hung test could otherwise hold the CLI indefinitely, while silently imposing a default deadline would limit programs without giving callers control.
- **Decision:** Add optional `--timeout <duration>` and `--timeout=<duration>` forms, accepting positive Go durations up to 24 hours. Project test executables receive an individual deadline; the repository smoke suite receives a deadline for the whole harness. No deadline is imposed unless the caller requests one.
- **Verification:** Argument tests cover accepted forms, duplicate/missing/invalid durations and the 24-hour bound; Go durations are normalized to GNU timeout syntax for the repository harness. A Linux subprocess test confirms an explicitly timed test process is terminated and reported as timed out.

## D-0121 — Expand nested or-patterns through named struct fields

- **Status:** Implemented for named struct patterns; named enum-payload field patterns remain unsupported.
- **Context:** D-0115 bounded distribution to tuple elements and positional constructor arguments, although the draft's named struct patterns also allow nested patterns and or-pattern alternatives.
- **Decision:** Distribute alternatives recursively through named struct-pattern field values and preserve the existing grouped-arm binding checks. Apply the same 256-alternative parser limit and `VX-P024` diagnostic to products created through named fields. Keep enum-payload field binding rules unchanged.
- **Verification:** Parser expansion tests cover products and the limit; semantic tests cover equivalent nested struct bindings and `VX-T075` for mismatched names; formatter round-trip, positive/compile-fail examples, and Linux normal/GC-stress fixtures cover the accepted form.

## D-0122 — Bound imported-module LSP navigation to on-disk project graphs

- **Status:** Baseline implementation; superseded for dirty buffers, imported rename and graph diagnostics by D-0171 and D-0173.
- **Context:** Same-directory LSP analysis could not navigate from an importing module into a nested imported module, despite the compiler's project loader already resolving that graph. Reusing that loader must not silently discard same-directory sibling files or override unsaved editor buffers.
- **Decision:** Initially, try bounded project loading for candidate source and project entry paths only when the requested file is included, the project loads without diagnostics, no loaded open buffer differs from disk, and all `.vx` siblings in loaded module directories are represented. Otherwise retain same-directory analysis. Resolve declaration ranges from source names where semantic symbols have been mangled. D-0171 later added overlays and imported rename; D-0173 later extended diagnostics to every source in a loaded graph.
- **Verification:** LSP tests navigate from an importer to an imported function and return references at the imported declaration and calls in both modules. Existing same-directory open-buffer, sibling and module-boundary tests remain. The focused `go test ./cmd/vex -count=1` passes.
- **Limit:** This baseline alone did not include unsaved imported buffers, cross-import rename, or imported diagnostics. Incomplete graphs still use same-directory fallback; project files beyond loader limits remain outside cross-import analysis.

## D-0123 — Pattern forms inside named enum-payload fields

- **Status:** Implemented for typed literals, bindings, `_`, nested named structs, tuples and enum constructors, plus parser-expanded alternatives; design remains draft.
- **Context:** The parser expands nested or-patterns inside named enum-payload field values, and the formatter preserves them. Semantic analysis previously accepted only a binding or `_`, although the design draft lists literals, variants, structs and or-patterns generally.
- **Decision:** Permit the recursively represented subset of match patterns inside named enum-payload fields: typed literals, bindings/discards, nested structs, tuples, and unit/positional/named enum variants with recursively supported children. Reuse exact field/type checks and grouped alternatives with identical binding names/types. Coverage remains conservative; refutable nested field patterns require a fallback unless existing finite-state analysis proves completeness. Unit variants cannot be written with call or named-payload syntax. This extends the semantic subset without ratifying the draft's full recursive pattern inventory.
- **Verification:** Sema tests accept nested tuple/enum constructors, reject a bool where an `i32` payload is required (`VX-T027`), retain `VX-T065` for incomplete nested enum coverage, and reject unit-variant calls (`VX-T069`). HIR conversion tests inspect recursive named-variant, tuple and payload binding nodes; MIR tests assert tag/payload extraction and field comparisons. Formatter tests verify idempotence; `examples/named_enum_recursive_patterns.vx`, `examples/compile-fail/named_enum_payload_wrong_literal.vx` and `examples/compile-fail/named_enum_nested_pattern_wrong_type.vx` cover accepted and rejected forms.
- **Limit:** Unsupported child forms still receive `VX-T069`; the accepted subset is an implementation decision, not spec ratification.
## D-0124 — Reject symlinks in default build output directories

- **Status:** Verified for preexisting symlinked output components. Full Go suite passes.
- **Context:** A project can contain a symlink in `target/<target>/<profile>`. Since the native linker creates a temporary artifact under the output parent and renames it to the final path, a default build could write or replace an executable outside the checkout. Both fresh-link and cache-hit paths were affected.
- **Decision:** Before compiling a native project build that uses the default output, create and validate each output directory component beneath the canonical project root. Reuse the existing component check that rejects symlinks, non-directories, and paths that resolve outside the expected parent. Since both linker paths share the preflight, neither can install through a preexisting symlink.
- **Limit:** This path-based preflight does not provide race-free protection against a concurrent same-user directory swap. Explicit `--out` remains caller-directed and is outside this check.
- **Verification:** `go test ./cmd/vex ./compiler/linker` and `go test ./...` passed. The regression test presents a symlinked default profile directory and verifies no file appears in the external destination.

## D-0125 — Represent enum constructor calls in HIR

- **Status:** Implemented for qualified and semantic-tagged constructor calls.
- **Context:** Enum constructor calls already had defined semantic and MIR behavior, but HIR conversion rejected them and silently retained their parser AST form. This widened the AST fallback despite HIR already representing payload aggregates.
- **Decision:** Convert constructor calls with resolved enum tag/layout and matching payload arity into typed HIR enum aggregates. Unit variants lower to enum constants; payload variants retain arguments in declared order. For ordinary calls with a semantic direct target, the HIR call carries that target without requiring a redundant callee-value node. Ill-typed or unresolved shapes remain outside HIR; math operations and checked casts use their dedicated typed HIR nodes from D-0136.
- **Verification:** Positive tests check qualified payload and unit constructor HIR shapes, MIR construction instructions, and the `std/testing.assert` direct-target HIR/MIR path. A negative case confirms a missing-payload call is not accepted into HIR. `go test ./compiler/lower -count=1` passes.
- **Limit:** This advances only the HIR expression subset; other unrepresented forms still use AST lowering.

## D-0126 — Preserve grouped or-pattern semantics in HIR

- **Status:** Implemented for match statement and expression alternatives whose individual patterns are represented in HIR.
- **Context:** The parser expands a source or-pattern into ordered alternatives sharing one guard and result. HIR previously rejected every grouped arm, so supported literal and enum-binding alternatives fell back to AST lowering.
- **Decision:** Carry a group identity across alternatives that share the parsed result expression or statement body. HIR lowering tests alternatives in order; a failed pattern proceeds to the next alternative, while a false guard transfers to one shared failure block after the group. Successful alternatives retain their typed payload bindings and arm value or statement body.
- **Verification:** Positive guarded literal-or-pattern cases for both match expressions and statements verify shared group identity and MIR guard-failure targets. Existing payload binding-or-pattern lowering and equivalent-binding checks pass. `go test ./compiler/lower -count=1` passes.
- **Limit:** HIR only accepts pattern forms it represents: the added named struct, tuple and nested tuple/enum subsets have dedicated conversions, while other aggregate shapes and literal-payload comparisons outside those subsets continue through AST lowering.

## D-0127 — Represent named struct match patterns in HIR

- **Status:** Implemented for complete named struct patterns containing bindings, `_`, supported literals, and recursively nested named struct patterns.
- **Context:** Semantic analysis and the AST lowerer already support named struct patterns, but HIR conversion rejected them. Both match expressions and statements consequently fell back even when their fields used supported forms.
- **Decision:** Carry the resolved struct type and declaration-order field indices in parser-independent HIR pattern nodes. Represent field bindings, discards, literal comparisons, and recursively nested struct patterns. MIR lowering checks refutable fields before entering an arm and extracts/binds fields only on the matched path. Incomplete or unsupported shapes remain outside this HIR subset.
- **Verification:** Positive regressions cover nested literal/binding patterns in match expressions, refutable plus irrefutable patterns in statements, and nested struct-field or-pattern alternatives sharing one guarded HIR group and MIR guard-failure target in both match forms. They check MIR field extraction and literal comparisons. A negative regression confirms incomplete struct shapes rejected by semantic analysis are not accepted into HIR. `go test ./...`, `go vet ./...`, and `git diff --check` pass.
- **Limit:** Recursive tuple and enum constructor forms outside the represented pattern tree, plus other unrepresented forms, retain AST lowering. D-0123 records the implemented named enum-payload subset.

## D-0128 — Represent nested tuple match patterns in HIR

- **Status:** Implemented for nested tuples containing bindings, `_`, supported literals, named struct patterns, and unit/positional/named enum variant patterns with supported recursive payload children in match expressions and statements.
- **Context:** Sema and AST lowering already handled tuple patterns, while HIR conversion rejected them. This retained AST lowering for a common subset of tuple pattern matching.
- **Decision:** Carry each tuple field's resolved type and positional index in a recursive HIR pattern tree. Represent resolved enum tags and typed payload fields for nested enum variants, in addition to bindings, discards, literals, tuples and named structs. Generate explicit field/tag/payload extraction, equality checks for refutable literal leaves, and arm-local bindings after a match succeeds. Preserve the existing HIR or-pattern grouping and guard-failure control flow.
- **Verification:** Positive regressions cover nested expression-match tuples and statement-match tuples with bool literals, bindings and `_`, a named struct pattern nested in a tuple, recursively nested unit/payload enum variants with literal payload checks and bindings, and parser-expanded nested enum/tuple or-pattern alternatives sharing one HIR group. Tests assert HIR pattern shape and MIR field, tag, payload extraction and equality operations. A negative regression confirms wrong-arity tuple patterns rejected by sema are not accepted into HIR. Focused and full Go tests, vet, and whitespace checks pass.
- **Limit:** Other unsupported child patterns remain on the AST path. This HIR subset does not alter language semantics or ratify the design draft.

## D-0129 — Represent recursive root enum patterns in HIR

- **Status:** Implemented for unit and positional enum variants with recursive supported payload patterns, plus named payload fields containing literals, bindings/discards, structs, tuples and enum variants.
- **Context:** HIR match conversion represented only unit variants and direct positional payload bindings. Sema and AST lowering already supported nested enum constructors and payload literals, so otherwise representable root match arms fell back to AST lowering.
- **Decision:** Reuse the typed recursive pattern tree for root enum variants and named payload fields. Carry resolved tags and typed payload field indices; lower tag tests before payload comparisons and bindings. The named-field subset follows the recursive forms recorded in D-0123.
- **Verification:** Positive regressions cover recursive root enum patterns and nested named payload tuple/enum forms in expression matches. They verify HIR shape and MIR tag/payload extraction; wrong nested payload types and incomplete coverage have negative sema tests.
- **Limit:** Other unrepresented pattern forms continue through AST lowering.

## D-0130 — Prepare closure defer sites from typed HIR

- **Status:** Implemented for representable closure bodies containing direct and indirect calls to `defer`.
- **Context:** Closure conversion retained the AST path for any defer statement because MIR defer-site preparation only consumed parser nodes. Typed HIR already preserves the call target, function-value type, arguments, and source span needed to prepare those sites.
- **Decision:** Prepare defer metadata by walking the closure's typed HIR statements before lowering its body. Resolve direct call signatures from semantic function metadata and indirect signatures from the HIR callee type. Keep nested closure bodies responsible for their own defer sites. At the time of this decision, expression-arm fallbacks remained in place; parser support still excludes direct defer statements in value-producing expression blocks.
- **Verification:** Positive regressions cover a direct deferred call with a captured argument inside a nested conditional and cleanup on early return/fallthrough, plus an indirect local function-value call. The nested-closure expression-arm regression confirms the outer if expression and nested defer closure both lower through HIR. Direct defer statements in expression arms remain parser-rejected.
- **Limit:** This moves representable closure bodies through HIR without changing language semantics; it does not expand the accepted defer-call syntax or resolve other HIR gaps.

## D-0131 — Statically dispatch Display during interpolation

- **Status:** Implemented for concrete types and generic function/method parameters whose bounds imply `Display`; design remains draft.
- **Context:** The draft defines a `Display` interface method, but the compiler has no runtime interface values or dynamic dispatch. Interpolation previously rejected all custom types even when an exact method implementation or generic bound was available.
- **Decision:** Accept a declared `Display` interface only when it has the exact `display(self: ref Self) -> str` contract. For concrete interpolated values, check conformance and emit a direct call to the resolved method. For generic parameters, require a `Display` bound and resolve the method statically for each specialization. Evaluate each interpolation expression once, store it in a promoted temporary, and borrow that temporary only for the call. Keep primitive formatting unchanged; custom `io.println` values and the unimplemented `std/fmt` module are outside this slice.
- **Verification:** Sema tests cover valid concrete and bounded-generic implementations and missing/mismatched methods. Lowering and LLVM tests assert direct method targets and temporary receiver roots across allocation/calls; formatter tests preserve syntax. Added one positive example and compile-fail cases for absent and invalid Display implementations. Focused and full Go tests, `go vet`, and whitespace checks pass.
- **Limit:** This is a draft-aligned implementation subset, not a ratified formatting contract. No dynamic interface conversion/dispatch, formatting options, or custom `println` formatting is implemented.

## D-0132 — Preserve Display targets in interpolated-string HIR

- **Status:** Implemented for concrete types and bounded generic parameters that satisfy D-0131.
- **Context:** Custom Display interpolation used the AST lowering fallback because HIR string segments carried only the expression and text. This left an already-supported formatting operation outside the typed expression pipeline.
- **Decision:** Store the semantically resolved Display method symbol on each typed HIR string segment. HIR lowering evaluates the segment once, stores it in a promoted temporary, creates an explicit reference, and emits the direct method call before normal string concatenation. Primitive and string segment behavior remains as implemented.
- **Verification:** Source-driven HIR tests assert the concrete Display target. Lowering regressions exercise concrete and generic interpolation through the HIR route, assert the direct-call target and promoted receiver, and verify an effectful formatting expression is evaluated once. The LLVM regression asks Clang to parse the generated IR and emit an object. Full Go tests, vet, formatting, and whitespace checks pass.
- **Limit:** This only moves the implemented Display interpolation subset through HIR; unsupported expression forms still use the AST fallback.

## D-0133 — Keep foreign-thread rejection coverage complete

- **Status:** Superseded by D-0163; the matrix now covers rejection of unregistered threads while registered mutators may call the runtime.
- **Context:** Before mutator registration, heap, root, defer, lifecycle and GC state could only be accessed by the initializing thread.
- **Decision:** Retain status-70 rejection for unregistered threads. Exercise all exported operations from such a thread; test registered operation and collection separately.
- **Verification:** `compiler/runtime/runtime_test.go` covers lifecycle, clocks, I/O, allocation/collection, roots, defers, formatting, concatenation and counters. D-0163 adds registered-thread root/collection and blocking-call cases.

## D-0134 — Add explicit nanosecond sleep to the time subset

- **Status:** Implemented in the bootstrap compiler as a draft API choice.
- **Context:** The design lists durations in `std/time` but leaves their type, sleep signature and failure behavior open. A blocking operation must expose its unit and report expected operating-system failure to the caller.
- **Decision:** Add `time.sleep_ns(duration: u64) -> Result<void, i32>`. The nonnegative nanosecond unit is explicit, `EINTR` resumes the remaining interval, and other `nanosleep` errors are returned as `Err(errno)`. This does not add scheduler integration or a named Duration type.
- **Verification:** Semantic positive/negative cases cover the signature and unit type; formatter and LLVM tests preserve the call and typed Result representation. The Linux C harness checks a zero duration and interruption-resume timing. The compiler/runtime ABI advances to v5. Runtime harness execution is Linux-only and has not run on this Windows host.
- **Limit:** This is an implementation decision for the draft, not a ratified API. Calendar/timezone operations and typed durations remain unimplemented.

## D-0135 — Extend named enum payload patterns recursively

- **Status:** Implemented for nested tuple and enum-constructor children in addition to the previously supported named struct/literal subset.
- **Context:** D-0123 first allowed only literals and nested structs in named enum fields. The draft pattern inventory is recursive, and the recursive HIR pattern representation already supports tuple and enum nodes.
- **Decision:** Reuse typed tuple and enum pattern checking for named payload field children, preserving qualified variant checks, shared binding collision checks, exact arity/types and conservative fallback requirements. Unit variants use `Enum.Variant`, not `Enum.Variant()` or a named-payload pattern. Do not claim exhaustive nested constructor-matrix analysis beyond the supported finite subset.
- **Verification:** Sema accepts a named enum field containing a tuple with a nested payload enum binding, proves a complete bool/enum constructor matrix exhaustive, rejects wrong payload types with `VX-T027`, rejects malformed unit-variant calls with `VX-T069`, and reports the missing nested case for incomplete coverage (`VX-T065`). HIR shape and MIR tag/payload/tuple extraction are asserted. Formatter, focused package tests, compile-fail fixtures, vet and whitespace checks are run for the completed patch.
- **Limit:** Additional nested pattern forms remain subject to sema/lowering support and conservative exhaustiveness; `design.md` remains a draft.

## D-0136 — Route typed math and checked casts through HIR

- **Status:** Implemented for the existing semantically resolved operation subset.
- **Context:** `std.math` calls and `checked_cast::<T>` already had dedicated MIR operations and backend verification, but HIR conversion rejected them and left their lowering dependent on parser calls plus sema lookup maps.
- **Decision:** Represent math operations and checked casts with dedicated parser-independent HIR expression nodes carrying result type, source span, typed operands, and the resolved operation name or cast target. Lower these nodes to the existing `OpMath` and `OpCheckedCast` MIR operations.
- **Verification:** HIR conversion regression tests assert resolved operation/target, operand types and source spans. Existing lowerer tests verify math and checked-cast MIR shape and reject malformed operation metadata.
- **Limit:** This only moves already-supported operations through the HIR subset; it does not expand their semantic or backend support. HIR remains partial and `design.md` remains a draft.

## D-0137 — Lower local value field assignments through HIR

- **Status:** Implemented for nested field writes rooted in local value bindings.
- **Context:** HIR represented field reads and assignments to local names, but nested field writes forced the containing block back to AST lowering even when all field indices and types were already resolved.
- **Decision:** Carry the typed assignment target as an HIR expression. For a local value field path, lowering takes an explicit mutable field address, reads the old field before evaluating a compound assignment RHS, then stores through the reference and keeps the owner alive. Retain the AST path for assignments crossing reference-valued fields and index writes because those use separate owner writeback and bounds semantics.
- **Verification:** At this stage, a lowerer regression confirmed nested value-rooted compound assignment used field-address/dereference-store MIR, verified the MIR, and asserted field-address, old-value read, RHS call, combine and store order. D-0139 later moved the reference-crossing assignment coverage through the same HIR route.
- **Limit:** This initially advanced only local value-rooted field assignments; D-0139 extends the same typed field-address path through reference roots and reference-valued fields. Index targets were addressed separately in D-0138.

## D-0139 — Lower reference-rooted field assignments through HIR

- **Status:** Implemented for local-name-rooted field paths through `ref` and `ref mut` values.
- **Context:** The HIR field-address helper already represented mutable field capabilities and retained a managed owner, but field assignment conversion excluded reference roots and reference-valued intermediate fields. Those writes therefore used AST lowering and specialized aggregate writeback paths.
- **Decision:** Permit resolved local-name-rooted field paths through HIR regardless of whether path components are values or references. Lowering computes the mutable field address once before the RHS, uses a dereference store, and retains the owning reference through the write. Keep root-expression forms outside the local-name path on the AST route.
- **Verification:** Existing nested-reference assignment cases now lower to field-address and dereference-store MIR for direct mutable-reference roots, nested mutable references, and reference fields stored in local structs. MIR verification passes. The `write_after_call` regression asserts target address before RHS and store afterward.
- **Limit:** This does not expand which references or fields sema permits to mutate; it moves the existing validated local-name-rooted assignment subset through HIR.

## D-0138 — Lower local array and mutable-slice index writes through HIR

- **Status:** Implemented for local fixed arrays and mutable slice views.
- **Context:** Indexed writes already had typed `OpIndexStore`/`OpSliceStore` MIR and LLVM support, but HIR conversion rejected all index assignment targets. That kept bounds checking, target evaluation, and value evaluation tied to parser AST lowering.
- **Decision:** Carry typed index expressions as assignment targets in HIR for fixed arrays stored in local bindings and mutable slices. Evaluate the slice base and index once, perform the bounds-checking index operation before the RHS, then emit the existing typed array or slice store. Compound writes use the checked element as the old value before evaluating the RHS. Keep unsupported index targets on AST lowering.
- **Verification:** Lowerer tests verify MIR for local-array and mutable-slice writes, including index-call, bounds-check, RHS-call and store ordering. Sema tests cover mutable-slice acceptance and read-only-slice rejection; `examples/indexed_assignments.vx` and its read-only compile-fail fixture demonstrate the behavior. Focused lowerer, MIR, sema, formatter and LLVM tests pass.
- **Limit:** This does not add a new indexing syntax or expand semantic mutability rules. Nested and otherwise unsupported index targets remain subject to the existing AST lowering subset.

## D-0140 — Remove defer as an HIR fallback trigger

- **Status:** Implemented for defer statements in representable HIR blocks and nested closure bodies; design remains draft.
- **Context:** A broad fallback scan treated any defer found recursively in an expression as a reason to reject HIR conversion. This incorrectly included nested closures, whose defer sites belong to their own closure function. HIR already represents defer statements, and closure defer preparation now walks nested HIR expressions while stopping at nested closure boundaries.
- **Decision:** Do not reject an otherwise representable HIR block merely because its tree contains a defer. Prepare direct and indirect defer sites while walking the current closure's HIR tree, including expressions nested in conditions, calls, match arms and expression blocks. A nested closure owns its defer-site preparation. Keep the parser's current expression-block statement grammar unchanged; direct defer statements inside value-producing expression blocks remain unsupported.
- **Verification:** Lowerer regressions verify a defer inside a closure nested in an if-expression arm reaches its own MIR function through HIR, and existing direct/indirect closure-defer cases continue to verify. Focused lowerer tests pass.
- **Limit:** This changes HIR routing for already accepted defer statements only. It does not broaden parser acceptance or provide expression-block formatting for defer statements.
## D-0141 — Pin reference-expression precedence

- **Status:** Verified parser behavior for the supported `ref` and `ref mut` expression forms.
- **Context:** The design assigns explicit reference creation unary precedence and requires `ref` spellings to share operand binding with `&` forms. Existing tests covered spelling and missing operands but did not lock the interaction with postfix field selection and lower-precedence arithmetic.
- **Decision:** Preserve the current Pratt-parser behavior: postfix field selection belongs to the reference operand, while addition/multiplication remain outside it. Do not change the AST representation or normalize away the programmer's `ref` spelling during formatting.
- **Verification:** Parser AST regression checks `ref box.value + amount` and `ref mut box.value * amount`; formatter tests preserve all four reference spellings and are idempotent. Parser, formatter and semantic package tests, vet and whitespace checks pass.
- **Limit:** This adds precedence regression coverage only; it does not expand the set of addressable operands or mutate the design draft.
## D-0142 — Support irrefutable local struct destructuring

- **Status:** Implemented for complete named structs with name/discard leaves and nested tuple/struct patterns; design remains draft.
- **Context:** The binding grammar accepts a `pattern`, and named struct patterns were supported in `match`, but the parser only selected name or tuple nodes after `let`/`var`. Local named struct destructuring therefore could not reach semantic analysis or lowering.
- **Decision:** Parse the binding pattern as an expression-shaped pattern node. Accept only a complete named struct pattern whose fields bind names, `_`, or nested irrefutable tuple/struct patterns. Reject literal/refutable children with `VX-T069` and direct programmers to `match`. For `var`, extracted names inherit mutable capability; `let` names remain immutable. Keep each field index and type in HIR and load only fields that produce bindings.
- **Verification:** Parser and sema positive/negative tests cover nested patterns and refutable rejection. Lowerer verifies HIR shape, MIR validity, field extraction and `var` mutability. Formatter tests round-trip the spelling; positive and compile-fail examples document the behavior. The formatter now keeps a struct pattern's closing brace adjacent to its binding `=` so newline semicolon insertion does not change the parse.
- **Limit:** This does not add refutable local patterns, positional struct patterns, or new match forms; tuple/struct interaction is supported only for irrefutable local destructuring and existing match forms.

## D-0143 — Require one MIR call target form

- **Status:** Implemented as a MIR verifier invariant.
- **Context:** LLVM emits calls from either a direct symbol or an indirect `{code, environment}` function value. MIR verification checked that at least one was present, but accepted both at once; the direct-call verifier path then ignored the indirect value.
- **Decision:** A call instruction must have exactly one target form: nonempty `Callee` with `Left == -1` for a direct call, or empty `Callee` with `Left >= 0` for an indirect call. Keep call-signature and root-map checks unchanged.
- **Verification:** Negative MIR cases reject missing and conflicting targets; a positive MIR case verifies valid direct and indirect calls. `go test ./compiler/mir` passes.
- **Limit:** This validates the call target form only; it does not prove LLVM's indirect function pointers are safe against arbitrary unsafe/native corruption.

## D-0144 — Validate intrinsic print argument types in MIR

- **Status:** Implemented as a MIR verifier invariant.
- **Context:** Semantic analysis and LLVM support `io.println` only for `str`, integer/float primitives, `bool`, and `char`, but MIR verification checked only the call result and argument count. Hand-constructed or corrupted MIR could therefore pass verification with an unsupported nominal value.
- **Decision:** Require the MIR argument type to be one of the currently supported primitive print types. Require direct calls to use the exact `-1` sentinel for the unused indirect-target operand.
- **Verification:** A negative MIR test rejects printing a nominal struct; positive call-form tests cover direct and indirect dispatch. Full Go tests and vet pass.
- **Limit:** Custom `Display` values remain unsupported by `io.println`; this invariant follows the implemented API and does not expand it.

## D-0145 — Diagnose reserved deferred syntax explicitly

- **Status:** Implemented for parser diagnostics and recovery only.
- **Context:** The lexer reserves `spawn`, `scope`, `select`, and `unsafe`, but the parser treated them as generic missing expressions. Their design semantics depend on concurrency, memory-safety and FFI work that is not implemented.
- **Decision:** Emit `VX-P017` when these reserved forms are encountered and consume their balanced construct through its statement boundary, preserving following source for additional diagnostics. Do not construct AST nodes that imply the feature is accepted.
- **Verification:** Parser tests cover all four keywords and verify following bindings survive recovery. `examples/compile-fail/deferred_syntax.vx` checks CLI rejection.
- **Limit:** No tasking, select, or unsafe semantics are added; the design draft's reserved-keyword status remains unchanged.

## D-0146 — Preserve finite floating underflow

- **Status:** Implemented for decimal `f32`/`f64` literal parsing; design remains draft.
- **Context:** `strconv.ParseFloat` reports `ErrRange` for both overflow and underflow. The checker and LLVM constant emitter treated every range error as invalid, rejecting literals that round to a finite subnormal or zero under IEEE-754 behavior.
- **Decision:** Share float-literal parsing in the lexer package. Accept a range result when it is finite, preserving IEEE underflow rounding; reject infinity/overflow with `VX-T091`. Use the same parser in semantic checks, pattern evaluation and LLVM constants.
- **Verification:** Lexer tests cover finite underflow, overflow and malformed text; sema tests accept f32/f64 underflow and retain overflow rejection; LLVM emits finite zero constants; formatter preserves spelling/idempotence. Positive and compile-fail examples document the boundary.
- **Limit:** Hexadecimal floats remain deferred. This change covers decimal literals and does not add runtime floating arithmetic behavior.

## D-0147 — Keep loop control within the current function

- **Status:** Verified for the supported loop and closure subset.
- **Context:** `break` and `continue` require a loop target, and closures form a function boundary that cannot target a loop in the enclosing function. The checker already resets loop state for closure bodies, but this behavior lacked dedicated regression fixtures.
- **Decision:** Preserve the current checker rule: only loops in the current function establish valid targets. Nested loops use their nearest active loop; entering a closure clears enclosing loop targets.
- **Verification:** Sema tests cover nested positive controls, both controls outside loops, and both controls inside closures nested in loops. Positive/compile-fail examples and formatter idempotence tests cover syntax; CLI compile-fail example checks diagnostic routing.
- **Limit:** Labeled loops and break values are not part of the implemented syntax.

## D-0148 — Preserve module identity for inherent methods

- **Status:** Implemented in local module loading.
- **Context:** `addParsedFile` assigned the loaded module identity to top-level functions, structs and enums, but not `ImplDecl` or its methods. Semantic analysis then treated an implementation method as belonging to a different module, incorrectly rejecting access to the same module's private fields and methods.
- **Decision:** Assign the loaded module path to each implementation block and every method it contains when merging parsed files into a module.
- **Verification:** The positive `display_interpolation.vx` example now passes `check` with its private field and method unchanged. The positive-example CLI regression checks it alongside all other standalone and package-entry examples.
- **Limit:** This does not change public visibility rules or add cross-module extension implementations.

## D-0149 — Verify compile-fail example diagnostic codes

- **Status:** Implemented in CLI example checks.
- **Context:** The compile-fail test only required any compiler error, so examples could fail for the wrong reason or drift away from the code documented in their README. It also skipped local-import package fixtures.
- **Decision:** Parse documented `VX-*` codes from each compile-fail README section and require the corresponding standalone or package-root example to produce exactly that diagnostic-code set. Isolate single-file fixtures in temporary directories; check local-import packages from their source tree.
- **Verification:** The test exposed missing documentation for nine fixtures and an unqualified enum pattern that prevented `tuple_constructor_matrix_incomplete.vx` from reaching its intended `VX-T065`; expectations and source are corrected. All compile-fail examples pass the stricter check.
- **Limit:** The check compares codes, not diagnostic wording, spans or ordering; those remain covered by focused compiler tests.

## D-0150 — Track reachable loop exits for definite assignment

- **Status:** Implemented for current statement loops.
- **Context:** The checker continued mutating initialization state after `break` and `continue`; it also discarded the state of `break` exits from unconditional `loop`, making definite-assignment results unsound.
- **Decision:** Represent statement flow as fallthrough, return, break or continue. Blocks continue semantic checking after termination to retain unreachable diagnostics, but restore initialization state after each unreachable statement. Each active loop intersects initialization snapshots from its reachable breaks. An unconditional `loop` falls through only if it has a break, using the intersection of those exit states. Conditional and iterator loops remain conservative because they may execute zero times. Invalid break/continue retain fallthrough after emitting their existing diagnostic.
- **Verification:** Sema tests cover an unreachable write after break/continue/return, an uninitialized read after a loop break, and all reachable break exits assigning the value. The compile-fail example requires `VX-T005` and `VX-T014`.
- **Limit:** This is definite-assignment flow tracking, not a complete CFG. Complex branch return/break/continue joins and iterator nonemptiness are conservative; no reachability optimization is implied.

## D-0151 — Bound retained LSP documents

- **Status:** Implemented as language-server resource limits.
- **Context:** The LSP transport bounded each incoming message, but clients could retain source buffers across many open documents, including arbitrarily many empty documents.
- **Decision:** Limit retained document text to 64 MiB total and open document count to 4,096. Reject an over-limit new open with `VX-LSP001` without retaining it. Check edits before committing and preserve the current buffer/version on rejection. Permit replacement of an existing URI at the count ceiling, subject to the byte budget; closing removes the retained document and releases its count slot.
- **Verification:** LSP transcript tests cover byte and document-count rejection, transactional change behavior, replacement at capacity, and reopening after close. Focused `cmd/vex` tests pass.
- **Limit:** These caps bound retained document source and map cardinality; they do not cap other server work or per-message decoding below the transport's existing 16 MiB limit.

## D-0152 — Add an explicit nominal nanosecond duration

- **Status:** Implemented for the initial `std/time` duration subset.
- **Context:** The design draft names durations but does not specify representation, operation names or error behavior. Existing APIs expose raw nanosecond integers, which can be mixed with unrelated integer values.
- **Decision:** Add the distinct nominal `time.Duration` scalar backed by nonnegative `u64` nanoseconds. `duration_ns(u64)` constructs it; `duration_as_ns(Duration)` exposes the unit explicitly; `duration_add` and `duration_sub` return `Option<Duration>` on overflow/underflow; `sleep(Duration)` returns `Result<void, i32>`. Keep `sleep_ns(u64)` for compatibility. No implicit integer conversion or ordinary arithmetic operators are added. The type is visible only in files that import `std/time`; its canonical spelling is `time.Duration`, and the imported alias form (for example `clock.Duration`) resolves to the same nominal type.
- **Verification:** Semantic positive/negative cases, formatter idempotence, MIR verifier rejection of unchecked duration multiplication, LLVM IR generation for conversions, checked arithmetic and typed sleep, and positive/compile-fail examples pass. The runtime C sleep helper remains shared with `sleep_ns`; its existing Linux harness covers OS behavior.
- **Limit:** `Duration` currently counts nanoseconds only. Calendar/timezone APIs and a ratified public signature are absent; this is a draft implementation choice.

## D-0153 — Add explicit stdout write-all operation

- **Status:** Implemented for stdout strings in the bootstrap runtime.
- **Context:** `std/io` only exposed `println`, which always appends a newline and reports no write errors. The draft requires `write_all` to handle short writes and detect zero progress.
- **Decision:** Add `io.write_all(str) -> Result<void, i32>` as an explicit stdout operation. The runtime retries `EINTR`, loops until all bytes are written, returns errno for other errors, and maps zero progress or an invalid errno-less failure to `EIO`. It blocks `SIGPIPE` on the calling thread while writing to stdout, consumes a signal generated by this operation, then restores the previous mask so closed pipes return `EPIPE` instead of terminating the process. Native executable links use `-pthread` for older Linux libc versions.
- **Verification:** Sema, MIR, LLVM and syscall-seam runtime tests cover signature, result encoding, partial writes, interruption, zero progress, errno-less failure, closed-pipe `EPIPE`, and signal-mask restoration. Linker argv tests cover `-pthread`. `examples/io_write_all.vx` is positive; the compile-fail example documents wrong argument type.

## D-0154 — Add explicit stdin read-some operation

- **Status:** Implemented; draft API choice, pending broader reader design.
- **Context:** The design draft describes readers and writable buffers but leaves the mutable-slice spelling open. The compiler already has explicit mutable byte slices, while no input operation was available.
- **Decision:** Add `io.read_some(buffer: []mut byte) -> Result<u64, i32>` as one explicit stdin read attempt. Retry `EINTR`; allow short reads; return zero for EOF and zero capacity; report errno and map errno-less failures to `EIO`. Reject immutable or non-byte slices with `VX-T021`.
- **Verification:** Semantic, MIR, LLVM, formatter, and syscall-seam C tests cover the accepted shape and runtime outcomes. Linux native Vex smoke cases verify supplied input bytes and immediate EOF. `examples/io_read_some.vx` is positive and `examples/compile_fail/io_read_some_requires_mutable_slice.vx` is negative. The operation does not add reader objects, file input, buffering, or stream selection.

## D-0155 — Verify managed allocation failure behavior

- **Status:** Verified runtime behavior; no ABI or policy change.
- **Context:** The runtime already collects and retries once after managed allocation failure, then exits with a fatal OOM diagnostic. Allocation header-size arithmetic is also guarded against overflow, but these design-critical branches lacked deterministic tests.
- **Decision:** Preserve the existing policy from design draft §8: retry once after collection, then terminate with status 71 if allocation still fails; reject sizes that overflow the object-header addition before calling the allocator.
- **Verification:** Linux C harness tests inject one `calloc` failure and verify collection plus successful retry, inject two failures and verify the OOM status/message, and pass `SIZE_MAX` to verify overflow rejection.

## D-0156 — Define the bootstrap source archive format and validation

- **Status:** Implemented and integrated by `vex add --archive` for explicitly supplied local packages.
- **Context:** The design requires integrity-checked source archives with traversal, link, duplicate-name, and expansion protections, but left the wire format unspecified and marked archive validation NOT STARTED.
- **Decision:** Use gzip-compressed tar for the bootstrap utility. SHA-256 covers the entire compressed artifact. Defaults cap compressed input at 256 MiB, regular-file expansion at 512 MiB, and members at 100,000. Accept regular files, directories, and relative symlinks that resolve within the extraction root; reject hard links, devices, FIFOs, unsafe/non-portable paths, duplicate normalized or case-insensitive alias paths, symlink-parent entries (including case-insensitive aliases), case-insensitive symlink target aliases, and nonzero data after tar end markers. Extract into a sibling staging directory and rename only after complete validation when the destination remains absent; callers serialize concurrent installs to the same destination. No build scripts execute.
- **Verification:** Cross-platform Go tests cover safe extraction, path and link attacks, duplicate normalization and case-insensitive aliases, size/member limits, checksum mismatch, gzip trailer corruption, hidden trailing data, and preservation of existing destinations. Symlink graph regressions cover safe chains, cycles, chained `..` escapes, case-insensitive link aliases, and an outside sentinel. After the case-fold hardening, the full Windows Go suite and vet passed, Linux archive tests passed, and a bounded Linux x86-64 fuzz rerun completed 74,646 inputs in 10 seconds without a crash or sibling-path write. An earlier bounded Windows fuzz run completed 8,663 inputs in 10 seconds.
- **Limit:** Registry acquisition and network fetching remain deferred; package archives must be supplied explicitly.

## D-0157 — Require immutable GC descriptor metadata

- **Status:** Runtime API contract clarified; no ABI change.
- **Context:** The collector dereferences descriptor and pointer-map tables during later collections, while allocation validates their bounds only once.
- **Decision:** Require descriptor metadata and all referenced pointer maps to remain immutable and alive until every allocated object using them is collected. Static lifetime through runtime shutdown is the simplest safe policy for compiler-emitted descriptors.
- **Verification:** The C API header now states the lifetime/immutability contract; compiler-emitted descriptors are static constants. Existing descriptor validation, tagged collection, and allocation tests exercise the runtime under that contract.

## D-0158 — Add explicitly checked local archive dependencies

- **Status:** Implemented for user-supplied gzip-compressed tar archives; no registry access.
- **Context:** Safe archive validation was available but disconnected from package management. The draft requires verified source archives while registry fetching remains deferred.
- **Decision:** Extend `vex add` with `--archive <file.tar.gz> --sha256 <64-hex-digest>`. Require the archive root to contain a valid `vex.toml` and `src/`; check the requested package name and optional SemVer requirement before installation. Store extracted content under `.vex/packages/<archive-digest>`, record an internal digest marker, and add the compressed archive checksum to the lock entry alongside the existing source-tree checksum. Keep archive operations local and never execute build scripts. Existing cache reuse requires matching marker, identity, version constraint, and source checksum. `vex remove` drops the manifest and lock reference but preserves the content-addressed cache.
- **Verification:** CLI tests cover parsing, successful add, lock archive checksum, package graph resolution, reuse after removal, checksum mismatch, name/version mismatch, and failure preservation. The archive helper’s Windows/Linux safety suite and bounded fuzz campaign also pass.
- **Limit:** This does not add network or registry resolution; the archive’s compressed file must be supplied explicitly.

## D-0159 — Propose consistent trailing commas in generic lists

- **Status:** Proposed draft clarification; current parser behavior is unchanged.
- **Context:** The grammar sketch explicitly permits a trailing comma in ordinary parameter lists but does not state the rule for generic declaration parameters, type arguments, or explicit turbofish call arguments. The bootstrap parser currently accepts one trailing comma in all three forms, and multiline formatting emits it.
- **Proposal:** Clarify the draft to permit one optional trailing comma in each generic list form while rejecting empty elements and repeated commas. This preserves implemented behavior and gives multiline formatting one consistent rule.
- **Verification:** Parser and formatter tests cover positive trailing-comma cases and duplicate-comma rejection for generic declarations, type arguments, and call arguments. The positive and compile-fail CLI examples are `examples/generic_trailing_commas.vx` and `examples/compile-fail/generic_parameter_duplicate_comma.vx`.
- **Limit:** This proposal is recorded in `design.md` as not adopted. No parser or formatter semantics were changed by this record.

## D-0160 — Check generic struct literals with substituted fields

- **Status:** Implemented for explicit generic struct construction in generic function bodies.
- **Context:** `Pair::<T, U> { ... }` parsed and type-resolved inside a generic function, but semantic checking looked only for a concrete `Pair<T, U>` entry in the struct layout table and reported `VX-T052`. The draft's explicit generic struct literal form supports this type-parameter use.
- **Decision:** When a generic struct literal has abstract type arguments valid in the current generic function, create a temporary checker view of its declaration with field types substituted. Do not register this abstract view as a concrete layout. Concrete specialization still goes through the bounded, cached generic struct instantiation path, preserving MIR and LLVM layout ownership.
- **Verification:** Positive and negative semantic tests cover construction and missing-field diagnostics. `examples/generic_trailing_commas.vx` constructs `Pair<T, U>` inside a generic function, and `examples/compile-fail/generic_struct_missing_field_in_generic_function.vx` verifies the missing-field diagnostic. The positive example checks its concrete specialization, passes MIR verification, and runs on Linux x86-64 in normal and GC-stress modes.

## D-0161 — Encapsulate owner mutator roots and defer state

- **Status:** Superseded by D-0163. This record describes the preparatory single-owner stage.
- **Context:** Shadow roots, active/running defer chains, and panic-unwinding state were separate file-scope globals. A later per-mutator registry needs these fields to have an explicit owner, but moving them does not make the process-global heap or collector thread-safe.
- **Decision:** Group those fields in a private thread-local `VexMutator` record. At this stage the record belonged only to the initializing thread; D-0163 extends the ownership model to registered native mutators.
- **Verification:** The runtime C harness suite covered root LIFO behavior, defer cleanup, GC reachability, lifecycle, foreign-thread rejection, and one-time atomic initialization.

## D-0162 — Add bounded OS randomness to std/crypto

- **Status:** Implemented for the Linux x86-64 native backend; the design remains a draft.
- **Context:** The draft lists OS randomness under `std/crypto`, while the bootstrap compiler had no explicit randomness API. Randomness should remain visible as an effectful operation and should not introduce implicit initialization or hidden buffer conversion.
- **Decision:** Expose `crypto.random_bytes(buffer: []mut byte) -> Result<void, i32>`. Fill only the caller-provided mutable byte slice with blocking Linux `getrandom`; retry interruptions and short reads. A zero-length slice succeeds without a syscall. Return OS errno values, using `EIO` if a failed syscall provides no errno or if it makes zero progress. Unsupported crypto operations remain diagnosed, and non-Linux backend support is not claimed.
- **Verification:** Semantic and MIR checks constrain the input to one mutable byte slice. LLVM lowering forms a typed `Result<void, i32>` from the runtime status. Positive and compile-fail examples cover the mutable-slice rule; runtime C harnesses cover EINTR, short reads, zero capacity, errno failures, zero progress, null input, and a native OS-generator call. Foreign-thread rejection also includes this exported runtime function. A Vex executable fixture passes in normal and GC-stress modes.
- **Limit:** Hashes, TLS integration, a portable source abstraction, and non-Linux backends remain unimplemented.
- **Limit:** This is not a general Writer interface and does not add files, buffering, flush, or platform-independent error types. The i32 error value is the OS errno by implementation choice.

## D-0163 — Register native mutators and stop the world for GC

- **Status:** Implemented for explicitly attached native C mutators on the Linux x86-64 runtime; Vex tasking remains unavailable.
- **Context:** The runtime previously rejected every non-owner thread and collection scanned only the initializing thread's roots. Enabling any multi-threaded Vex execution before coordinating roots and heap access would make collection unsafe.
- **Decision:** Keep the initializing thread registered for the process lifetime. Add explicit `vexrt_mutator_attach`/`vexrt_mutator_detach` lifecycle calls for additional native threads, with per-thread shadow roots and defer chains in TLS. `vexrt_poll` parks a mutator while another thread collects; the collector waits until every other registered mutator is parked or marked blocked-safe, then traces every mutator's roots/defer payloads. Serialize heap allocation, collection and counters. Read/write, error-reporting, sleep and OS-randomness calls mark their mutator blocked-safe while roots remain stable. Shutdown rejects attached worker mutators. Native code must detach before thread exit and must not cancel attached threads; no cancellation cleanup handlers are installed. Do not expose Vex task/channel APIs or claim Send/Share safety yet.
- **Verification:** Linux pthread harnesses check rooted-object retention across polls, blocking sleep and a pipe-blocked stdin read; competing allocation/collection from two workers plus the owner; worker detach/join; and shutdown rejection while attached. The concurrent allocation/collection harness passes Clang ThreadSanitizer in the current WSL environment, and the foreign-thread regression still rejects unregistered calls. Runtime ABI advances to 7.
- **Limit:** This is a cooperative runtime primitive, not a scheduler. Safepoint progress requires generated/compiler code to reach `vexrt_poll`; cancellation, fairness, Send/Share checking, task failure propagation, hosted C ThreadSanitizer evidence and non-Linux runtimes remain outstanding.

## D-0164 — Add explicit stderr writes to std/io

- **Status:** Implemented for the Linux x86-64 bootstrap backend; the design remains a draft.
- **Context:** The implemented stdio subset could read stdin and write stdout but had no supported explicit way to send diagnostics or other error-stream text to stderr. The draft lists stdio responsibilities without ratifying an exact function name or error representation.
- **Decision:** Add `io.write_all_stderr(str) -> Result<void, i32>`. Keep the destination in the function name and reuse the checked full-write runtime path, including EINTR/short-write retries, zero-progress `EIO`, errno results, SIGPIPE masking, and blocked-safe mutator handling. The function is a compiler intrinsic; no hidden stream selection or conversion is introduced.
- **Verification:** Semantic and MIR positive/negative tests, LLVM call-shape coverage, formatter idempotence, a positive and compile-fail example, Linux descriptor capture, and a syscall seam checking stderr selection plus EINTR/partial-write behavior pass. Runtime/compiler ABI is 8. Other target backends and a general Writer API remain unsupported.
## D-0165 — Expose process arguments as immutable byte views

- **Status:** Implemented and verified for Linux x86-64; the design remains a draft.
- **Context:** The draft assigns arguments to `std/os` but does not settle function names or types. Unix process arguments are arbitrary byte strings and need not be UTF-8; converting them to Vex `str` would be lossy or reject valid process input.
- **Decision:** Add `os.argument_count() -> u64` and `os.argument(index: u64) -> Option<[]byte>`. Count includes `argv[0]`. An in-range argument, including an empty one, yields `Some`; out-of-range yields `None`. The returned read-only slice references the original process-owned argv bytes for their process lifetime, with no allocation, mutation, decoding, or copying. The generated Linux `main(argc, argv)` passes its vector to the runtime after initialization. Other targets, environment access, and subprocesses remain unsupported.

## D-0166 — Expose environment lookup as copied byte slices

- **Status:** Implemented as a provisional draft API for Linux x86-64.
- **Context:** Environment values are OS byte strings and need not be UTF-8. Returning a direct `getenv` pointer would expose storage whose contents or lifetime can change after lookup.
- **Decision:** Add `os.environment(name: []byte) -> Option<[]byte>`. The runtime copies present values into managed immutable storage. A missing, empty, NUL-containing, or `=`-containing name returns `None`; an empty value returns `Some` with a zero-length slice. Host-side environment mutation must not race lookup. No implicit string conversion is performed.
- **Consequences:** Environment access is implemented only for the Linux x86-64 bootstrap. Mutating environment APIs, subprocesses and other targets remain unsupported. This choice is provisional and does not ratify `design.md`.

## D-0167 — Add explicit raw-byte stdout writes

- **Status:** Implemented as a provisional draft API for Linux x86-64.
- **Context:** `io.read_some` and OS byte APIs expose arbitrary bytes, while `io.write_all(str)` is limited to validated UTF-8 text. Implicit conversion would lose the distinction between text and raw bytes.
- **Decision:** Add `io.write_all_bytes(bytes: []byte) -> Result<void, i32>`. It writes the exact slice contents to stdout using the existing full-write behavior. NUL and non-UTF-8 bytes are preserved. A mutable source is accepted only through an explicit read-only range expression; a mutable slice variable is not implicitly weakened.
- **Consequences:** The operation shares the existing errno, short-write, EINTR, zero-progress and SIGPIPE behavior. It does not add buffering, stream selection, or a general Writer abstraction. This choice is provisional and does not ratify `design.md`.
- **Verification:** Standard-module registry, semantic diagnostics, unused-import tracking, formatter idempotence, MIR and LLVM checks, compile-pass/fail examples, C runtime cases for arbitrary bytes/empty/out-of-range values, and native Vex tests with actual arguments in normal and GC-stress modes pass. Runtime/compiler ABI advances to 9.

## D-0168 — Add bounded raw-byte file reads

- **Status:** Implemented and verified for the Linux x86-64 bootstrap backend; provisional API only.
- **Context:** The draft lists filesystem operations but does not settle names, path representation, or resource limits. Paths and file contents may contain arbitrary bytes on supported Unix systems, while an unbounded whole-file read would hide memory consumption.
- **Decision:** Add `fs.read_file(path: []byte, max_bytes: u64) -> Result<[]byte, i32>`. Keep paths and results byte-oriented. Reject embedded NUL with `EINVAL`, overlong paths with `ENAMETOOLONG`, unrepresentable requested limits with `EOVERFLOW`, non-regular files with `EINVAL`, and files larger than the caller's inclusive limit with `EFBIG`; use a one-byte probe at the limit to distinguish exact fit from overflow, including when the limit is zero. Open with `O_NONBLOCK` and verify file type before reading so a FIFO cannot block indefinitely. Retry interrupted reads and accept short reads. Close every opened descriptor; report read/size errors before close errors, and do not retry `close` after `EINTR`. Run blocking syscalls in the runtime's blocked-safe state.
- **Verification:** Standard module, semantic positive/negative diagnostics, formatter, MIR verifier, LLVM result lowering, C syscall-seam, and native binary tests cover raw byte paths/data, nonzero path offsets, EINTR/short reads, exact and exceeded limits, zero limit, empty/missing files, errno precedence, close behavior, and GC stress in debug and release. Runtime/compiler ABI advances to 11.
- **Limit:** This does not provide streaming reads, directory/path operations, metadata, atomic replacement, or non-Linux support. The API and errno choices are provisional and do not ratify `design.md`.

## D-0169 — Adopt explicit mutable slice type syntax

- **Status:** Adopted in the design draft; compiler behavior already supported the spelling.
- **Context:** The parser and standard-library APIs used `[]mut T`, but the EBNF and Reader prose left writable-buffer syntax open. The formatter emitted `[] mut T`, creating a second visual spelling for the same type.
- **Decision:** Make `[]mut T` the canonical writable slice type spelling and `[]T` the read-only slice type. A mutable slice requires a mutable source; weakening it to read-only requires an explicit range expression. Mutable slices may alias within one task and do not imply exclusive borrowing. Do not add another mutable-slice spelling.
- **Verification:** Parser positive/negative tests cover the type form; formatter tests require `[]mut T` and idempotence; semantic examples show mutable writes from `var` storage and reject mutable views from `let` storage. Existing native slice fixtures continue to verify mutation and alias behavior.

## D-0170 — Add provisional create-or-truncate file writes

- **Status:** Implemented and verified for the Linux x86-64 bootstrap backend; provisional convenience API.
- **Context:** The filesystem draft includes file writes but does not define a convenience signature or creation/truncation behavior. The existing byte APIs and `fs.read_file` use raw byte paths/data and typed errno results.
- **Decision:** Add `fs.write_file(path: []byte, data: []byte) -> Result<void, i32>`. Create a missing file or truncate an existing regular file, then write all bytes. Do not append, create parent directories, or promise atomic replacement/durability. Open with `O_WRONLY | O_CREAT | O_CLOEXEC | O_NONBLOCK` and mode `0666` under the process umask. Validate with `fstat` before truncating the opened descriptor; this avoids truncating a special file and keeps truncation bound to the opened object if the path changes. Retry open/stat/truncate/write interruptions and short writes, report zero write progress as `EIO`, let truncate/write errors take precedence over close errors, and close each descriptor once without retrying `close` after `EINTR`.
- **Verification:** Semantic/negative diagnostics, formatter, MIR verifier, LLVM lowering, C syscall-seam tests, binary native output comparisons, create/replacement behavior, missing-parent errno, and debug/release/GC-stress fixture coverage pass. Runtime/compiler ABI advances to 12.
- **Limit:** This API can leave an empty or partially written file on failure, is Linux x86-64 only, and does not replace file handles or an atomic-replacement API.

## D-0171 — Analyze imported LSP projects with open-buffer overlays

- **Status:** Implemented for the current bounded local-project loader.
- **Context:** Imported-module navigation and diagnostics fell back to isolated or on-disk analysis whenever any imported source had unsaved edits, so editor results could disagree with the visible buffers.
- **Decision:** Allow project loading to accept filesystem-path-keyed byte overlays. For source files in the loaded module graph, an overlay replaces disk contents and is subject to the same file-count and total-byte limits. LSP analysis supplies all currently open file buffers as overlays; unopened files remain disk-backed. Symlink checks, module graph resolution, and bounded loading remain in the existing loader.

### D-0175: Provisional explicit filesystem entry removal

- **Context:** The design draft lists filesystem operations without settled names or cross-platform contracts. The bootstrap already has explicit byte-path read/write calls and typed errno results.
- **Decision:** Add `std/fs.remove_file(path: []byte) -> Result<void, i32>` for the Linux x86-64 bootstrap. Use one `unlink` operation: remove the named entry, do not follow symlinks, do not recurse, and let directory removal fail through the OS error. Reject embedded NUL and paths at or above `PATH_MAX`; return errno as the error payload, using `EIO` if the syscall fails without errno. Return `EINTR` from an interrupted syscall without retrying this non-idempotent operation. Keep this API provisional rather than treating it as a ratified design promise.
- **Consequences:** The runtime ABI advances to 13. This operation cannot remove directories or directory trees and does not offer a cross-platform contract yet.
- **Verification:** Sema positive and negative tests, formatter idempotence, MIR call-shape checks, LLVM lowering checks, Linux C syscall-seam tests, positive and compile-fail examples, and native Linux removal/symlink/directory/missing-path smoke cases cover the subset.
- **Consequences:** Imported-project diagnostics, definition, references and rename can use one consistent unsaved local import graph. Rename validation reloads the same graph with the proposed edits. Diagnostics are published for every source in the loaded graph, including unopened files; arbitrary files outside the reachable graph are not included. Failed/incomplete project loads retain the existing same-directory fallback.
- **Verification:** Session overlay tests, imported-module LSP diagnostics for dirty and unopened files, cross-module rename with a dirty buffer, existing imported definition/reference tests, and full Go tests/vet.

## D-0172 — Dispatch cancellable LSP requests on bounded workers

- **Status:** Implemented as a provisional LSP protocol subset.
- **Context:** The stdio server handled each request inline, so it could not read `$/cancelRequest` until the target request had already completed.
- **Decision:** Dispatch document requests on a bounded worker pool, snapshot open documents at request receipt, serialize protocol writes, and keep notifications/cancellation processing on the input loop. Track request IDs and return JSON-RPC `-32800` (`RequestCancelled`) for canceled requests. Limit in-flight requests and active workers. On shutdown/exit, stop and join workers.
- **Consequences:** Cancellation is observed while a request is queued or after its current compiler/frontend operation returns. Lexer/parser/type-check operations are not yet context-interruptible; canceled results are discarded, but CPU work in a synchronous frontend pass can continue to its boundary. This is not cancellation support for Vex tasks or standard-library I/O.
- **Verification:** Protocol transcript regression cancels a confirmed in-flight request; request response IDs remain correct with out-of-order workers; targeted race-detector and full Go tests/vet cover concurrent dispatch and writes.

## D-0173 — Publish diagnostics for every file in the loaded LSP graph

- **Status:** Implemented for bounded same-module and imported local-project analyses.
- **Context:** Diagnostics were computed for project graph sources but sent only for open documents, leaving errors in unopened imported or sibling files invisible.
- **Decision:** Publish one `textDocument/publishDiagnostics` notification per analyzed source file. Include the document version only when that URI has an open buffer. On close, refresh the closed file from disk when a remaining open document can load it in the same bounded graph; otherwise clear the URI. Keep project file/byte limits and same-directory fallback.
- **Consequences:** Opening or changing a document may publish diagnostics for unopened files in its loaded module graph. This does not scan unrelated workspace directories or packages outside that graph.
- **Verification:** LSP tests cover an unopened imported file receiving a disk-based diagnostic without a version, dirty open-buffer overlays, sibling diagnostics, and disk-backed diagnostics refreshed after close.

## D-0176 — Keep explicit array-view diagnostics syntax-neutral

- **Status:** Implemented in the draft compiler subset.
- **Context:** The `VX-T027` diagnostic for a raw fixed-array argument suggested only the named-local spelling `values[..]`, even though explicit read-only views now also accept temporary arrays.
- **Decision:** State that an explicit range view is required and retain a named-array example without implying that every valid source must be a named local. Do not render the rejected expression from semantic analysis; sema must not depend on the formatter layer.
- **Verification:** Named and temporary raw-array calls retain `VX-T027`; the compile-fail example documents `values[..]`, while temporary read-only views and temporary mutable-view rejection have separate positive/negative coverage.

## D-0177 — Guard integer division before LLVM division instructions

- **Status:** Implemented in the Linux x86-64 bootstrap backend; native regression execution is wired into smoke tests, while this host's WSL runtime is currently unavailable.
- **Context:** LLVM `sdiv`, `udiv`, `srem`, and `urem` can produce poison or undefined results for zero divisors; signed minimum divided or remaindered by `-1` is also invalid.
- **Decision:** Emit an explicit runtime safety guard for zero divisors for all integer types and for signed minimum/`-1` pairs before emitting division or remainder instructions. Preserve the same checks in debug and release.
- **Verification:** Positive signed/unsigned quotient and remainder fixture; zero-divisor and signed-overflow panic fixtures in debug/release smoke cases. Backend tests compile through sema/MIR/LLVM and check `sdiv`, `srem`, `udiv`, and `urem` are preceded by zero guards, with signed operations also guarded against minimum/`-1`. A clang `-O2 -S -emit-llvm` regression confirms optimized Linux-target IR retains those checks. Windows `vex check` accepts all fixture sources; Linux panic execution is pending because WSL cannot currently launch `/bin/sh`.

## D-0178 — Bound project test output capture

- **Status:** Implemented for project `vex test` execution.
- **Context:** `CombinedOutput` retained all bytes emitted by each test process, so a noisy or runaway test could exhaust compiler memory before its optional timeout.
- **Decision:** Retain at most 1 MiB of combined stdout/stderr per executable while continuing to drain the process pipes. Report truncation and fail the test even if its exit status is zero; this avoids deadlocking the child and avoids silently treating lost output as success.
- **Verification:** Unit tests cover bounded storage, continued writes, a real child process emitting above the cap, and combined stdout/stderr output at the boundary. Full Go tests, vet, and diff checks pass.

## D-0179 — Terminate project test process groups on timeout

- **Status:** Implemented for Linux project test execution.
- **Context:** `exec.CommandContext` terminates the test executable on deadline, but a test can start child processes that outlive that executable and continue consuming resources or modifying files after `vex test` reports the timeout.
- **Decision:** Start Linux project test binaries in a new process group. When the context expires, send `SIGKILL` to the process group so the test and its descendants stop together. Avoid signaling after the direct process is already reaped, and treat an absent process group as already terminated. Other host platforms keep direct-child termination; native project tests are currently Linux x86-64 only.
- **Verification:** A Linux shell test starts a delayed marker-writing child and then blocks. After the parent times out, the test waits beyond the child delay and confirms the marker was never written. Existing direct timeout and bounded-output regressions remain covered.

## D-0180 — Bound compile-time integer constant evaluation

- **Status:** Implemented for the current integer constant subset.
- **Context:** Constant dependency resolution, syntax validation, reference substitution and arithmetic evaluation recursively walk the expression tree. Arbitrarily large source trees or `big.Int` values could consume excessive compiler stack, time and memory.
- **Decision:** Preflight constant ASTs with a maximum depth of 256 and 100,000 syntax nodes before recursive semantic walks. Check integer literal digit counts before `big.Int` parsing and bound intermediate arithmetic results to 1,048,576 bits. Report `VX-T098` when a limit is exceeded. Keep these compiler-resource limits separate from the language's supported integer widths.
- **Verification:** Positive constant-folding coverage and negative depth/large-integer CLI fixtures; a synthetic broad AST checks node-budget enforcement. Full Go tests, vet and diff checks pass.

## D-0181 — Keep benchmark source and command identity checkout-independent

- **Status:** Implemented for benchmark result records.
- **Context:** Absolute source/executable/temp-output paths made benchmark artifacts vary across checkout roots and exposed local usernames/directories, even when source contents and measurements were otherwise equivalent.
- **Decision:** Store a normalized path relative to the declared benchmark root for in-root sources. For explicitly selected outside sources, store `external/<basename>` and rely on the content SHA-256 to distinguish contents. In the recorded command, replace the executable with `vex`, source with that identity, and generated output paths with descriptive placeholders. Continue executing the original argument vector unchanged.
- **Consequences:** Outside-source records with the same basename have the same displayed path but remain content-distinguishable by hash. The recorded command is descriptive and must be reconstructed with documented options; it is not copied verbatim to a shell.
- **Verification:** Unit tests cover in-root/outside source identities, command sanitization, and preservation of the executed arguments; benchmark CLI integration, full Go tests, vet and diff checks pass.

## D-0182 — Define provisional UTF-8 byte length for strings

- **Status:** Implemented for one `std/text` operation; the design draft remains non-ratified.
- **Context:** The draft groups UTF-8 support under `std/text` but leaves the individual operations and whether a length means bytes or Unicode scalar values unspecified. Vex strings already carry an explicit byte length.
- **Decision:** Add `std/text.byte_length(value: str) -> u64`. Return the UTF-8 byte length stored with the string, without allocation, scalar decoding, or implicit conversion. Reject other argument types and wrong arity with normal semantic diagnostics.
- **Consequences:** This operation provides byte length only. Scalar counting, splitting, searching and mutable text buffers remain unimplemented.
- **Verification:** Alias-aware semantic positive/negative cases, formatter preservation, MIR purity and type checks, LLVM lowering, positive/compile-fail examples and native fixtures for ASCII and multibyte UTF-8 exercise the implemented behavior. Full runtime verification depends on the Linux execution environment.

## D-0183 — Keep integer range patterns conservative until implemented

- **Status:** Integer-only implementation landed; character/nested portions remain proposed and incomplete, and the draft is not ratified.
- **Context:** `design.md` lists pattern forms without spelling out range-pattern delimiters or how open-ended integer domains participate in exhaustiveness. The parser routes match patterns through the general expression parser, which has no range operator; the sema coverage engine has a bounded constructor matrix but integer domains are not finite constructors.
- **Decision:** Use a dedicated `RangePattern` node with lower/upper expressions, inclusive/exclusive form and source span. The implemented subset supports exact-type compile-time integer endpoints only, rejects reversed, empty or unrepresentable bounds, and requires a catch-all for integer matches regardless of ranges. Overlap warnings are independent of exhaustiveness. Character ranges and broader nested range patterns remain future work until endpoint ordering and coverage are tested.
- **Consequences:** This documents a proposed resolution; it does not enable range syntax or change compiler behavior. Reference patterns remain a separate question because current match payload bindings copy values; adding aliasing requires an explicit mutability and owner-retention rule.
- **Verification:** Parser, sema, formatter, MIR verifier and LLVM predicate tests cover integer ranges. A Vex positive example and compile-fail endpoint examples are added. Linux native debug/release runtime execution is pending because native builds are restricted to Linux x86-64 and this host is Windows.
