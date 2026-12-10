# Vex — Language and implementation design

**Status:** Draft 0.1 · **Working name:** Vex (`.vx`) · **Project:** Independent, unaffiliated with K18Labs  
**Audience:** Compiler, runtime, standard-library and tooling contributors

> This document specifies intended behavior, not an existing implementation. MUST, SHOULD and MAY describe design requirements. Features marked deferred are not required for the first release. The name, license and package registry ownership are not yet finalized. Examples are specification examples, not tested programs.

## 1. Mission and scope

Vex is a statically typed, native-compiled, garbage-collected general-purpose language for infrastructure, network services, command-line tools and systems-adjacent software. It combines Go's straightforward compilation and concurrency model with non-null references, algebraic data types, exhaustive pattern matching, immutable bindings and typed error propagation. It is not a Go-compatible dialect.

### 1.1 Priorities

1. Code should have locally understandable behavior. Prefer explicit effects and simple composition over implicit conversions and metaprogramming.
2. Memory safety and type safety are guaranteed in safe code, subject to compiler/runtime correctness. Data races must not permit memory corruption.
3. Native executables and predictable deployment are first-class deliverables.
4. Concurrency is structured by default; tasks are cheap, cancellation is explicit and cleanup is reliable.
5. Fast edit-build-test feedback matters as much as optimized execution speed.
6. The standard library and tools must feel like one coherent product.

### 1.2 Non-goals

No class inheritance, function overloading, implicit numeric narrowing, exceptions for ordinary errors, preprocessor, macro system in v1, implicit user-defined conversions, stable cross-version native ABI in v1, hard real-time guarantees, or kernel programming without a runtime. Vex does not promise freedom from deadlocks, resource exhaustion, logic bugs or all side channels. No distributed runtime or bundled web framework is required.

### 1.3 Decisions and status

| Area | Proposed decision | Status |
|---|---|---|
| Name | Vex; CLI `vex`, extension `.vx` | Working name; collision check pending |
| Bootstrap | Go compiler frontend | Proposed |
| Backend | LLVM through textual IR and pinned external tools initially | Proposed |
| Runtime | C11 plus platform-specific assembly where necessary | Proposed |
| Memory | Precise non-moving tracing GC | Proposed |
| Concurrency | Structured tasks; M:N scheduler eventually | Proposed |
| Modules | Package directories; TOML manifest and lockfile | Proposed |
| License | Apache-2.0 suggested, not selected | Open |
| First host and target | Linux x86-64 | Proposed |
| Later targets | Linux arm64, Windows x86-64/arm64, macOS arm64/x86-64 | Deferred |

## 2. Tour of the language

```vex
module main

import "std/io"
import "std/fs"

struct Config {
    host: str
    port: u16
}

fn load(path: str) -> Result<str, fs.Error> {
    let contents = fs.read_text(path)?
    return Ok(contents)
}

fn main() -> Result<void, fs.Error> {
    let contents = load("config.txt")?
    io.println(contents)
    return Ok(())
}
```

A binary contains its runtime and statically linked Vex dependencies. Platform libraries may remain dynamically linked. The entry point is `fn main()` or `fn main() -> Result<void, E>` where E implements Display. Success exits 0; an unhandled returned error is printed to stderr and exits 1; a panic uses a distinct documented nonzero status.

Local binding types may be inferred from an initializer when its type is unambiguous. An explicit type remains useful at API boundaries or when it makes numeric width clear, while intermediate values can stay concise:

```vex
fn fibonacci(n: i32) -> i32 {
    var a: i32 = 0
    var b: i32 = 1
    var i: i32 = 0
    while i < n {
        let next = a + b
        a = b
        b = next
        i += 1
    }
    return a
}
```

Here the function boundary and mutable counters state `i32` explicitly; `next` is inferred as `i32` from `a + b`.

Vex aims for concise local code while keeping behavior visible. Inference is local; function signatures, numeric conversions, imports, error propagation, and mutation stay explicit. Syntax should not hide I/O, allocation, control flow, or other effects behind implicit conversions or broad macros.

## 3. Lexical syntax

Source is UTF-8, with LF or CRLF normalized by the lexer. Invalid UTF-8 is an error. A standalone CR outside literal contents is rejected with `VX-L012`; it acts as a line boundary only for parser recovery and diagnostic positioning. Identifiers initially use ASCII `[A-Za-z_][A-Za-z0-9_]*`; `_` alone is a discard pattern. Unicode identifiers are deferred to avoid normalization and confusable-character policy ambiguity. Names are case-sensitive. Spaces and tabs separate tokens; indentation is not semantic. `//` begins a line comment; `/* ... */` is a nestable block comment. `///` documents the next declaration. Comments do not nest inside strings.

Keywords: `module import as pub fn let var const struct enum interface impl type if else match for in while loop break continue return defer spawn scope select case default unsafe true false mut ref` (reserved even if deferred). `self` is contextual in method declarations. `Ok`, `Err`, `Some`, `None`, `Result`, `Option` are prelude names, not keywords. Reserved identifiers beginning `__` are for implementation use.

Integer literals accept decimal, `0x`, `0b`, `0o`, and underscores only between digits. Optional suffixes use primitive type names, e.g. `42u64`. Floating literals use decimal fractions and optional exponent, e.g. `1.5e-3f64`; hexadecimal floats are deferred. Unsuffixed integer constants have arbitrary precision until context chooses a type (default int); out-of-range constants are compile errors. Unsuffixed floating constants default f64. `-` is an operator, not part of a literal.

Strings use double quotes; escapes include `\\`, `\"`, `\n`, `\r`, `\t`, `\0`, `\u{hex}`; invalid Unicode scalars are rejected. Raw strings use backticks and have no escape processing. Single quotes denote a Unicode scalar (`char`). Byte strings `b"..."` support byte escapes `\xNN` and ASCII literal characters. Interpolation uses explicit `f"{expr}"`, with `{{` and `}}` for literal braces. Earlier sketches used ordinary strings for interpolation; this draft deliberately requires `f` to keep literals unambiguous. The bootstrap compiler supports primitive interpolation and a subset of custom `Display` formatting: concrete and appropriately bounded generic types use a direct call to the declared `display(self: ref T) -> str` method. Missing or incompatible implementations report `VX-T032`. This is an implementation subset, not a ratified formatting contract.

### 3.1 Statement termination

Semicolons are optional at a newline following an identifier, literal, closing delimiter, postfix `?`, `return`, `break`, or `continue`. No semicolon is inserted inside parentheses or brackets, after an operator or other token that requires a continuation, or immediately before `else`. An operator at the start of the next line does not continue the previous expression. Braces do not suppress insertion. A newline after `return` ends the return statement, so keep its expression on the same logical line or put `(` after `return` before wrapping the expression. A block-opening brace must be on the same logical line as its header. Explicit semicolons separate statements on one line. The formatter enforces one canonical layout. The lexer records inserted semicolons with zero-width source spans.

```vex
let total = first +
    second      // continues: the previous token is `+`

if ready {
    work()
}
else {          // no semicolon is inserted before `else`
    wait()
}

return (
    compute()
)
```

The formatter enforces a canonical layout so statement boundaries stay easy to see.

In the bootstrap formatter, width-based wrapping currently covers call/parameter, array, and tuple lists. Generic lists are wrapped when the input already uses multiple lines; automatic wrapping of long single-line generic lists remains an implementation gap. This limitation does not settle the draft's canonical layout for generic lists.

### 3.2 Grammar sketch (EBNF)

```ebnf
file        = moduleDecl terminator { importDecl terminator } { declaration } EOF ;
moduleDecl  = "module" ident ;
importDecl  = "import" string [ "as" ident ] ;
declaration = [ "pub" ] ( function | structure | enumeration | iface | implementation | constant | alias ) ;
function    = "fn" ident [ generics ] "(" [ params ] ")" [ "->" type ] block ;
params      = param { "," param } [ "," ] ;
param       = ident ":" type ;
generics    = "<" genericParam { "," genericParam } ">" ;
genericParam= ident [ ":" type { "+" type } ] ;
structure   = "struct" ident [ generics ] "{" { field separator } "}" ;
field       = [ "pub" ] ident ":" type ;
enumeration = "enum" ident [ generics ] "{" { variant separator } "}" ;
variant     = ident [ "(" type { "," type } ")" | "{" { field separator } "}" ] ;
iface       = "interface" ident [ generics ] "{" { methodSignature terminator } "}" ;
implementation = "impl" type "{" { function } "}" ;
constant    = "const" ident [ ":" type ] "=" expr terminator ;
alias       = "type" ident "=" type terminator ;
block       = "{" { statement } "}" ;
statement   = binding | assignment | returnStmt | deferStmt | loopStmt | ifStmt | matchStmt | expr terminator | block ;
binding     = ( "let" | "var" ) pattern [ ":" type ] [ "=" expr ] terminator ;
returnStmt  = "return" [ expr ] terminator ;
type        = path [ typeArgs ] | "[]" [ "mut" ] type | "[" integer "]" type | "ref" [ "mut" ] type | tupleType | functionType ;
separator   = "," | terminator ;
terminator  = ";" ;
```

This is a structural grammar sketch; expression precedence, contextual disambiguation, method receivers, patterns, and recovery rules below supplement it. A machine-readable normative grammar and parser conformance fixtures are required before 0.1. When callers write generic type arguments, use the explicit `f::<T>(x)` form. Calls without written type arguments use `f(x)` and infer them when uniquely possible. This avoids asking the parser to guess whether `<` begins a type-argument list or a comparison. Generic struct literals with explicit type arguments use `Type::<T> { field: value }`; constructor type-argument inference is not defined in this draft. In condition headers a bare struct literal must be parenthesized to distinguish its braces from the body.

**Draft clarification proposal (not adopted):** The grammar sketch does not specify trailing commas for generic declarations or generic type/call arguments, while the bootstrap parser accepts them in all three forms and the formatter emits them in multiline lists. To preserve current behavior and keep multiline syntax consistent, explicitly permit one optional trailing comma in each generic list form and reject empty elements or repeated commas. Until this draft note is adopted, this remains implementation behavior rather than a normative language rule.

## 4. Type system and value semantics

### 4.1 Built-in types

| Type | Semantics |
|---|---|
| i8/i16/i32/i64/i128 | Two's-complement signed integers |
| u8/u16/u32/u64/u128 | Unsigned integers |
| int/uint | Signed/unsigned pointer-width integers |
| byte | Alias of u8 |
| f32/f64 | IEEE 754 binary floating point |
| bool | true or false; no integer conversion by truthiness |
| char | Unicode scalar value, not a grapheme |
| str | Immutable, validated UTF-8 text |
| void | Unit type; sole value `()` |
| never | Uninhabited type, coercible to any type |
| [N]T | Fixed-size value array, N compile-time nonnegative integer |
| []T | Read-only fixed-length managed slice view |
| []mut T | Mutable fixed-length managed slice view |
| (A,B) | Tuple, structural value type |
| fn(A)->B | Function value, optionally carrying a closure environment |
| ref T / ref mut T | Non-null managed shared/read-write reference |
| Option<T> | Some(T) or None |
| Result<T,E> | Ok(T) or Err(E) |

`List<T>` and `Map<K,V>` are standard-library managed collection types, not magical built-ins. There is no universal null literal. `Option<ref T>` may use a null pointer niche internally, but no safe program can observe null as `ref T`. `void` and `()` denote the same type. A one-element tuple requires a trailing comma. Arrays, tuples, enums and structs are copied by value; references, slices and collection handles copy their handle, not their backing storage. Copying a value containing handles therefore does not deep-copy the graph.

Fixed arrays are not implicitly converted to slice parameters. Form an explicit view at the call site, for example `consume(values[..])` or `consume([first, second][..])`; this makes view creation visible even when the view can escape and requires managed backing storage. A temporary fixed array may create a read-only view whose promoted backing storage remains alive for the view's lifetime; a mutable view still requires a mutable source binding. `[]T` is read-only through that view; `[]mut T` permits writes. A mutable slice may be explicitly weakened to `[]T` with a range expression; no implicit capability conversion occurs. Mutable slices may alias within one task and are not exclusive borrows. Direct array iteration remains supported.

### 4.2 Bindings, scope and initialization

`let` binds an immutable value; `var` allows reassignment and mutation of owned value fields. All `let` bindings require initialization. If an initializer is present and no type annotation is written, the binding's type is inferred from that initializer. A typed `var x: T` may omit its initializer but must be definitely assigned on every path before any read, borrow or capture. Struct literals initialize every field exactly once; missing fields are errors. No implicit zero value exists for arbitrary types. Lexical scope is block-local. Shadowing an outer name is permitted; redeclaration in the same scope is an error. `vex lint` reports unused parameters, `let`/`var`, loop-index, iterable, match-pattern bindings and imports as warnings, configurable as errors. Top-level mutable globals are excluded from v1; package constants are compile-time only. Runtime state is passed explicitly or stored in synchronized library cells.

`let` is shallow immutability: it prevents rebinding and mutation of owned value fields, but does not revoke capabilities already stored in handles. A `ref mut T` can be copied and shared within a task; it is not a Rust-style exclusive borrow. Cross-task transfer has separate safety rules. A `ref T` cannot be upgraded to mutable access in safe code. Mutating a struct value through a method requires an addressable mutable receiver.

The bootstrap compiler accepts irrefutable named struct destructuring in local `let` and `var` bindings when every field is named exactly once and each field binds a name, `_`, or a nested irrefutable tuple or struct pattern. Literal/refutable fields remain `match` patterns and are rejected in local bindings. This implementation note does not settle the full recursive pattern grammar in the design draft.

### 4.3 Numeric semantics

No implicit conversion between distinct runtime numeric types. Literal fitting is contextual. Arithmetic on integers traps on overflow in all build profiles; explicit `std/math` wrapping, checked and saturating operations are provided. Division by zero and signed minimum divided by -1 trap. Shift counts must be nonnegative and smaller than operand width; otherwise trap. Integer division truncates toward zero, remainder has dividend sign. `as` allows explicit numeric conversions: integer-to-integer narrowing and float-to-integer conversion trap if out of range or NaN; integer-to-float may round; float narrowing follows IEEE rounding. `checked_cast::<T>(x)` returns `Option<T>` for conversions that may trap under `as`. Float operations follow IEEE defaults without implicit fast-math transformations. NaN is unordered, unequal to itself; signed zero compares equal. Floating literal underflow rounds to a finite subnormal or signed zero; overflow beyond the finite range is a compile error. Constant evaluation follows the same observable rules once types are fixed.

### 4.4 Operators and evaluation

Precedence from highest to lowest: postfix call/index/field/`?`; unary `! - ~ &` (address-of where valid), `ref`, and `ref mut`; `as`; `* / %`; `+ -`; shifts `<< >>`; bitwise `&`; `^`; `|`; comparisons `== != < <= > >=`; `&&`; `||`. `&`/`&mut` and `ref`/`ref mut` are explicit reference-creation prefix forms with the same operand binding and type-checking rules; the formatter preserves which spelling the programmer wrote. Binary operators associate left except comparison chains, which are rejected. Assignments are statements, not expressions. Logical operators short-circuit; all other operands and call arguments evaluate left-to-right. Assignment evaluates target address once before RHS, then writes. No user-defined operator overloading in v1. Equality exists for primitives and recursively comparable value types; reference equality is identity, not structural graph equality. Lists/maps and functions are not directly comparable. Floating types are not default map keys because NaN breaks equivalence; explicit wrappers may define canonical float keys.

### 4.5 Type inference and checking

Local bidirectional inference uses annotated expected types and expression constraints. A binding with an initializer may omit its type (`let next = a + b`); the initializer is checked once and supplies the binding type. An uninitialized `var` must state its type. Unsuffixed integer literals use an expected type when available and otherwise default to `int`; suffixes such as `42i32` make a literal's type explicit. Functions require explicit parameter and return types (omitted return means void). Generic arguments can be inferred from arguments and expected return type when uniquely determined; ambiguity is an error, not a search for arbitrary defaults. Nominal structs/enums are distinct even with identical fields. Type aliases are transparent. Interfaces are structurally satisfied. No implicit interface-to-concrete downcast; a checked type test may be supplied later. Occurs checks prevent infinite structural types; recursive nominal types require indirection. The compiler must report conflicting types with both relevant spans.

## 5. Declarations, methods and interfaces

```vex
pub struct Server {
    pub host: str
    pub port: u16
}

impl Server {
    pub fn address(self) -> str {
        return f"{self.host}:{self.port}"
    }

    pub fn set_port(self: ref mut Server, port: u16) {
        self.port = port
    }
}

interface Display {
    fn display(self: ref Self) -> str
}
```

A bare `self` is a by-value receiver; `self: ref T` is read-only and `self: ref mut T` is mutable. `Self` in an interface denotes the implementing type. Method names may not collide for a concrete receiver. Only the defining module can add inherent methods to a named type. No extension methods in v1. Struct literals use `Type { field: value, ... }`; every field must be specified exactly once, with no implicit defaults. For example: `let server = Server { host: "127.0.0.1", port: 8080 }`. Methods may auto-borrow addressable receivers for the declared reference receiver, preserving mutability; implicit borrowing of a temporary is restricted to the duration of the call. No implicit dereference beyond field/method access on one managed reference. Explicit `ref` and `ref mut` expressions create managed references; an escaping reference to a local requires heap promotion, not a dangling stack pointer.

These snippets describe target syntax and are not compiler conformance fixtures. In the current bootstrap subset, primitive interpolation and the concrete/bounded-generic static `Display` subset described in §3 are implemented. This does not provide dynamic interface values, formatting options, or the draft `std/fmt` module.

Interfaces specify method names, exact parameter types, return types and receiver capability. Satisfaction is checked at assignment, argument passing or generic constraint instantiation; no explicit implements declaration. Generic constraints are static; interface-typed values use a runtime pair of data reference and method-table pointer (boxing value types where required). Interfaces with generic methods or methods returning naked `Self` are constraint-only in v1. Interface conversions may allocate. A value with no methods satisfies an empty interface, but arbitrary downcasts are deferred. `pub` exports declarations and fields; private fields can be read/written only within their defining module. Exported signatures may not expose inaccessible nominal types. No cyclic imports.

### 5.1 Generics

```vex
fn first<T>(items: []T) -> Option<T> {
    if items.len() == 0 {
        return None
    }
    return Some(items[0])
}

fn render<T: Display>(value: ref T) -> str {
    return value.display()
}
```

Generics are invariant. Generic bodies are checked against declared constraints, then monomorphized for concrete type arguments in the initial backend. A generic body cannot call an undeclared operation merely because current instantiations happen to support it. Instantiations are canonicalized by package identity, declaration ID and normalized type arguments. Recursive instantiation growth is diagnosed with a configurable compiler resource limit. No specialization, variadic type parameters, higher-kinded types or const generics in v1. Generic layouts are computed after substitution; metadata and GC descriptors are emitted per distinct layout.

The constrained `render<T: Display>` pattern is supported for function and inherent-method type parameters through static monomorphization: generic bodies may call methods declared by their bounds, and each concrete specialization is checked against the exact required method signatures. Generic constraints on struct/enum parameters, generic interface declarations, runtime interface values and dynamic dispatch remain unimplemented in the bootstrap compiler; this implementation status does not ratify the draft.

### 5.2 Enums and patterns

```vex
enum Event {
    Connected
    Data([]byte)
    Failure(str)
}

fn describe(event: Event) -> str {
    match event {
        Event.Connected => return "connected",
        Event.Data(bytes) => return f"{bytes.len()} bytes",
        Event.Failure(message) => return message,
    }
}
```

Enums are tagged unions, nominal and closed. Variants may be unit, positional or named-field variants. User-defined enum variant expressions and patterns use the qualified form `Event.Variant`, so the enum is visible at each use. Prelude `Some`, `None`, `Ok` and `Err` may be unqualified when the expected `Option` or `Result` type selects the variant. For generic enums, the expected type or match scrutinee supplies type arguments while the source keeps the `Enum.Variant` qualifier; a generic variant constructor without a concrete expected enum type is rejected with `VX-T097`. Patterns include wildcard, binding, literal, tuple, struct, variant and or-patterns. Or-pattern alternatives bind identical names/types. Guards are evaluated after matching and do not count toward exhaustiveness. Match is a statement or expression; expression arms must have a common type, and block arms return their result using a trailing expression (no semicolon). All matches must be exhaustive; unreachable arms are warnings. Exhaustiveness uses a constructor-matrix algorithm with bounded complexity. Match evaluates the scrutinee once and copies bound value fields unless an explicit reference pattern is supported. Reference patterns are deferred.

**Draft implementation clarification proposal (not adopted):** Integer and character ranges should use inclusive `..=` and exclusive `..` upper bounds, matching range-loop spelling; both endpoints must be compile-time constants representable in the scrutinee type, with the lower endpoint not greater than the upper endpoint. Ranges over open-ended integer domains do not establish exhaustiveness, so an unguarded catch-all remains required. Overlapping ranges may receive an unreachable/overlap warning but do not change coverage. This proposal requires review before it is treated as language semantics. Reference patterns remain separately deferred until the draft specifies whether nested bindings are shared or mutable references and how the matched owner is retained.

## 6. Control flow and functions

`if` conditions are bool. `if` and `match` may be expressions; expression `if` requires `else`. `while condition`, `loop`, and `for item in iterable` are supported. Range literals are `start..end` (exclusive) and `start..=end` (inclusive); range iteration handles maximal integer endpoints without wrapping. For example, `for i in 0..limit` omits `limit`, while `for i in 0..=limit` includes it. `for` over arrays/slices iterates in index order; map iteration order is unspecified. Iterator protocol: `next(self: ref mut Iterator) -> Option<T>`; iterable supplies `iter()`. Loop `break`/`continue` target nearest loop; labels and value-returning breaks are deferred. Return must match declared result; all reachable paths in non-void functions return a value or diverge.

Functions are first-class. Closures use `fn(x: T) -> U { ... }` with expected-type inference permitted for parameters. Captures are by value, including copied handles. Mutable capture by reference requires explicit managed reference creation; there is no implicit sharing of mutable locals. A closure carrying non-transferable state cannot be spawned. No default arguments or named call arguments in v1. Variadic APIs use slices or library helpers. `defer f(args)` evaluates callee and arguments immediately, invokes at lexical function exit in LIFO order; deferred calls are void and cannot return control to the caller. Defers run on normal return, error propagation, cancellation-induced unwinding and recoverable runtime panic unwinding. Fatal runtime failure may skip defers. `defer` inside a loop registers once per execution, not per iteration scope. Compiler may warn about unbounded defer accumulation. Explicit scoped cleanup is provided via helper functions.

## 7. Errors, panics and resource management

```vex
fn parse_port(text: str) -> Result<u16, ParseError> {
    let value = parse.u16(text)?
    if value == 0 { return Err(ParseError.InvalidPort) }
    return Ok(value)
}
```

`Result<T,E>` and `Option<T>` are ordinary prelude enums. `expr?` evaluates its operand once; on Ok or Some it yields the payload, and on Err or None it returns immediately from the enclosing function after defers run. Result propagation requires identical error types unless the programmer explicitly maps errors; no implicit conversion trait. Option propagation requires Option return. The `?` operator may not cross a closure/function boundary. `match`, `map`, `map_err`, `unwrap_or`, and explicit `expect` are supported by library methods. Ignoring a Result is a compiler warning (strict mode error); `let _ = result` is explicit discard. Errors should use enums or structured records with machine-readable codes and context. No mandatory global error interface except Display for entry-point reporting.

Panics indicate broken invariants (bounds, overflow, explicit assertion), not recoverable I/O errors. Panics unwind Vex frames, execute defers, and become a task failure or terminate the root process. No public arbitrary catch/recover mechanism in v1. Panic across FFI is forbidden; exported C callbacks catch at boundary and terminate or use an explicit error bridge. OOM, stack overflow in unsafe code, or corrupt runtime metadata may abort. Stack traces omit secrets by default; no argument values logged automatically. Resource handles require deterministic `close` via defer or explicit close. GC does not guarantee timely finalization; language-level finalizers are excluded in v1.

## 8. Memory model, GC and unsafe boundary

### 8.1 Storage and layout

Value locals may live in registers or stack slots; escaping allocations go to managed heap. Managed object layout: header with descriptor ID/pointer, mark state and size-class information, followed by aligned payload; large objects may have separate allocation metadata. Exact header layout is implementation-private. Descriptors enumerate pointer-bearing fields and active enum payload layout. Arrays repeat element descriptor; strings hold pointer plus byte length; slices hold backing-object reference, start and length. Empty strings/slices may reference immortal empty backing objects. Bounds checks precede access; optimizer removes only proven-redundant checks. Slicing validates `0 <= start <= end <= len`. Strings expose bytes and scalar iteration; substring boundaries must be UTF-8 boundaries. No direct integer indexing of str by character position. Slices have no hidden append capacity; List handles growth.

### 8.2 GC stages

Initial GC is precise, stop-the-world, non-moving mark-and-sweep. Allocation uses aligned size classes, per-thread caches when parallel execution arrives, and separate large allocation path. Root sources: stack shadow frames, global runtime roots, task stacks, channel buffers, active FFI handles, and compiler-emitted reference slots. Compiler inserts root registration for references live across allocation or safepoint calls; interior references retain the owning object explicitly. Collector validates descriptor bounds in debug builds. Mark uses an explicit worklist (no unbounded recursive traversal), sweep frees unreachable blocks, and allocation failure retries collection once before fatal OOM. Trigger threshold scales with live bytes and configured heap target. STW handshake requests all mutators reach safepoints; blocked native threads must be registered as safe or pin handles.

Later GC may add concurrent marking, write barriers, pacing and span scavenging. Such changes must preserve safe-language observable semantics. A moving GC is not planned for v1. No claim of Go-equivalent latency until measured. GC stress mode collects at every allocation and checks roots. Weak references, finalizers, compacting GC and user-controlled collector internals are deferred. Optional arenas are initially restricted to pointer-free data with scoped handles; arbitrary managed-object arenas and escape checking are deferred to avoid lifetime unsoundness. Safe arena APIs cannot expose references after reset.

### 8.3 Concurrency and memory safety

Vex chooses checked isolation rather than permitting unrestricted Go-style shared mutable races. `Send` and `Share` are compiler-derived marker capabilities, not user-implementable ordinary interfaces. Primitive immutable data and value aggregates of Send fields are Send. Immutable transitively shareable data is Share. Ordinary mutable references, mutable slices and List/Map handles are neither by default. Read-only references are Share only when created from frozen transitively immutable storage; a read-only view of mutable storage is not Share. Channel send transfers only Send values; mutable graph transfer is deferred rather than pretending copied references have unique ownership. Synchronized containers and atomics expose Send/Share under runtime-controlled rules. Closure captures must satisfy Send; task return types and channel elements must satisfy Send. Safe code cannot fabricate these markers. A mutex offers a scoped callback with guarded access; compiler/runtime must prevent guarded references escaping (initially support only value-copy operations and specialized containers until a sound scoped-reference system exists). This is stricter than Go and is a major design choice.

Atomics initially support bool and native-width integer values with sequentially consistent operations. Mutex unlock synchronizes with subsequent successful lock; channel send synchronizes with matching receive; task completion synchronizes with successful join; spawn publishes its captures before child begins. Ordinary task-local access has no concurrent aliases. Unsafe code that violates synchronization or provenance has undefined behavior. A formal happens-before and GC interaction specification is a prerequisite for stable v1.

### 8.4 Unsafe and FFI

`unsafe { ... }` permits narrowly enumerated operations: raw pointer dereference, pointer arithmetic, unchecked casts, foreign calls and raw allocation APIs. Raw pointers use library `Ptr<T>` types and are not managed roots. Safe wrappers own validation. C interop uses explicit `extern "C"` declarations (reserved grammar extension), C-compatible scalar and annotated `repr(C)` records; no direct managed string/slice/interface ABI. Pass pinned or copied buffers and explicit lengths. Foreign code cannot retain managed pointers without registered handles. Callback registration roots closures until deregistration; callbacks from foreign threads register with runtime. No unwinding across C. Platform calling convention, alignment and ownership contracts must be tested. Unsafe is not an optimization flag and cannot disable checks globally. Safe code remains safe only if unsafe dependencies honor contracts.

## 9. Structured concurrency

```vex
fn main() -> Result<void, task.Error> {
    scope {
        let (tx, rx) = channel<str>(128)
        let worker = spawn fn() {
            for message in rx { io.println(message) }
        }()
        tx.send("hello")?
        tx.close()
        worker.join()?
    }
    return Ok(())
}
```

`scope` is a lexical task group. A function has an implicit root scope. `spawn` evaluates arguments/captures in parent, then registers child before scheduling; returns task handle scoped to group. Handles cannot outlive group or be stored in heap objects. `join` yields Result<T, task.Error>, distinguishing cancelled and panicked child. A handle may be joined once (runtime checked initially). Scope exit waits for every child; abnormal exit requests cancellation first. Unobserved child panic cancels siblings and propagates a group panic after cleanup; observed child failures are ordinary task errors. Normal scope exit waits without automatic cancellation. Avoid returning while a child waits forever on a resource that only the exiting parent can close: structured concurrency is not deadlock prevention. Detached tasks are deferred; long-lived services use explicit root scopes. Cancellation is cooperative, checked at blocking operations and explicit checkpoints; no arbitrary forced thread termination. Deadline propagation uses monotonic clocks. Cancellation of a blocked channel operation removes its waiter atomically with respect to matching.

### 9.1 Channels and select

`channel<T: Send>(capacity)` returns separate Sender and Receiver handles. Capacity zero is rendezvous; positive capacity is bounded FIFO. Sender handles may be cloned explicitly; last sender drop does not imply close because GC is nondeterministic. Explicit close is idempotent, closes send side globally; buffered values remain receivable, then receive returns None. Sending on closed channel returns Closed error. Receive returns `Result<Option<T>, task.Error>`; channel iteration handles normal closure, but cancellation unwinds the task as a cancellation signal rather than silently swallowing error. Multiple senders/receivers are supported; FIFO applies to queued values, not deterministic producer ordering. `try_send`/`try_recv` never block. No unbounded channel in core. Select supports send, receive, timer, cancellation and default; evaluate operands once in source order; choose one ready case using randomized selection without fairness guarantee; commit exactly one operation. If none ready and default exists, execute default; otherwise park atomically. Select registration locks channels in stable ID order and uses one shared winner token to prevent double commits. Exact syntax and lowering are deferred until channel primitives are stable.

### 9.2 Scheduler and I/O

Milestone one may implement tasks with OS threads, clearly labeled a prototype. Production uses M:N scheduling: tasks (G), worker OS threads (M), and execution permits/local queues (P). Workers run local queue, steal from peers, consult global injection queue and poll I/O completions. Task states: created, runnable, running, parked, cancelled-requested (flag), completed. Atomic transitions prevent double scheduling. Initial stackful tasks use guarded fixed-reservation stacks with demand-committed pages where supported; segmented or movable stacks deferred. Root scanning uses shadow stack per task. Safepoints at calls, allocation and loop backedges allow cooperative preemption; long foreign calls run on blocking pool and do not monopolize execution permits. Timers use monotonic deadline heap initially. Linux epoll, BSD/macOS kqueue and Windows IOCP adapters provide network readiness/completion abstractions. Blocking filesystem calls use bounded pool. Backpressure and cancellation are library defaults. Scheduler tests must stress lost wakeups, close/send races, cancellation and GC rendezvous. No guarantee of task ordering or scheduling fairness.

## 10. Packages, modules and builds

A package is a versioned distribution; a module is a directory of source files with matching `module name` declarations. Module path is package name plus relative directory; import strings are canonical case-sensitive paths, even on case-insensitive filesystems. `std/` is reserved. Imports are file-local aliases; default alias is final path segment. Import cycles are rejected with full dependency trace. Files in a directory share declarations; deterministic build order by normalized relative path. There is no executable module initialization hook in v1; constants evaluated at compile time, runtime initialization explicit. Internal modules under `internal/` are importable only by their parent subtree. Visibility is module-level. Package identity includes registry/source, package name and exact version; distinct versions have distinct type identity. Initial resolver selects one version per package name per source and reports conflicts instead of silently duplicating versions.

```toml
[package]
name = "example"
version = "0.1.0"
edition = "2026"

[dependencies]
# example-lib = "^1.2.0"

[build]
optimization = 2
```

`vex.toml` is the manifest, `vex.lock` records exact version, source, checksum and resolved dependency edges. SemVer requirements are deterministic; highest compatible non-yanked version selected by backtracking resolver. Offline and locked modes reject missing artifacts or resolution changes. Local path dependencies and explicitly supplied local source archives are supported; `vex add --archive <file.tar.gz> --sha256 <hex>` validates and installs an archive under `.vex/packages/<digest>`. Published packages cannot reference local absolute paths. Registry support is deferred; network resolution/fetching is not implemented. No arbitrary build scripts or postinstall execution. Source archives reject traversal, symlinks escaping root, duplicate paths and excessive expansion. SHA-256 content integrity is required; signatures and transparency logging are later enhancements. Lockfiles are committed for applications. Compiler cache keys include source contents, target, compiler/runtime version, flags, dependency hashes and relevant environment allowlist. Builds emit reproducibility metadata; absolute paths remapped, timestamps excluded unless explicitly requested. Cross builds require target runtime, linker and sysroot; no claim of universal one-command cross compilation until these exist.

The bootstrap's `internal/sourcearchive` helper chooses gzip-compressed tar and verifies SHA-256 over the complete compressed artifact before extraction. It limits compressed bytes, expanded regular-file bytes, and member count; rejects unsafe or duplicate normalized paths, hard links and special files; allows only relative symlinks that resolve inside the extraction root and are not used as parent directories; and installs a fully validated staging tree only when the destination is absent. `vex add --archive <file.tar.gz> --sha256 <hex>` uses it for an explicitly supplied local archive whose root contains `vex.toml` and `src/`; the expanded package is installed under `.vex/packages/<archive-sha256>`, and `vex.lock` records both source-tree and compressed archive checksums. Callers must serialize concurrent installs to the same destination. Registry acquisition and network fetching remain deferred.

## 11. Compiler architecture

```text
source -> lexer -> CST/AST -> module graph -> name resolution
       -> type checking -> HIR -> typed MIR (CFG) -> validation
       -> monomorphization -> layout -> optimizations -> GC root lowering
       -> LLVM IR -> object -> linker + runtime -> executable
```

Go implementation uses packages with narrow interfaces, no global compiler state. `Session` owns target, source manager, diagnostics, interners, query cache and configuration. Source offsets are byte offsets; line maps translate to UTF-16 for LSP. Stable IDs are assigned per module and declaration, not pointer addresses. Lexer is iterative, parser recursive descent with Pratt expressions and depth limits. Lossless token stream retains comments/trivia for formatter and IDE; AST is semantic syntax tree. Recovery synchronizes at declarations, delimiters and statement boundaries; error nodes prevent diagnostic cascades. Name resolution builds module symbol tables before checking function bodies. Separate type and value namespaces are avoided initially: a declaration name occupies one namespace. Generic substitution, constant evaluation and exhaustiveness are isolated passes. Constant evaluation has fuel and memory budgets, no I/O, no arbitrary compile-time execution. HIR desugars surface forms into explicit operations while retaining source spans. MIR uses typed basic blocks, SSA temporaries and addressable local slots, explicit calls, checks, branches and terminators. MIR verifier checks dominance, types, initialized slots, branch arity, valid terminators, safepoints and root maps. Error edges and defer cleanup are explicit. No backend should accept invalid MIR.

### 11.1 MIR example

```text
fn add(a:i32, b:i32) -> i32
bb0:
  v0, overflow = checked_add a, b
  br overflow, bb_panic, bb_return
bb_return:
  ret v0
bb_panic:
  call runtime.panic_overflow(span=...)
  unreachable
```

MIR optimizations: constant folding, dead code elimination, CFG simplification, bounds-check elimination, redundant allocation removal where provable, inlining with budget, escape analysis and scalar replacement. Effects, panic behavior, left-to-right order and cancellation safepoints must be preserved. Release does not silently remove safety checks. Root lowering occurs after transformations that alter reference liveness, and verifier checks safepoint coverage again. For initial LLVM backend use shadow-stack roots rather than relying on an undocumented stack-map ABI. LLVM IR uses checked arithmetic intrinsics and explicit overflow branches; do not emit `nsw`/`nuw` without proof. Avoid poison-producing shifts and divisions by guarding inputs. LLVM target triple and data layout come from target configuration. Text IR output supports `--emit=llvm-ir`; external `llc` or clang generates object files; compiler invokes tools without shell interpolation. Pin supported LLVM major version in toolchain manifest, validate version at startup. Native backend is a future project, not required for self-hosting.

### 11.2 ABI, linking and debugging

Internal ABI v0 uses target-native scalar calling convention with explicit aggregate return pointer for larger values as determined by backend layout rules; closure call passes environment pointer; interface call passes data pointer plus arguments. Internal symbol names include package, module, declaration and generic type hash. Name mangling is versioned and deterministic. Runtime ABI version embedded in objects, mismatch rejected at link time. Separate compilation emits object, public type metadata, generic HIR needed by dependents and import hashes. Debug info via DWARF initially; Windows PDB support deferred. Linker errors map back to source when possible. Unwind model must be compatible with runtime's defer strategy; bootstrap can use explicit cleanup for Result, with panic support gated until actual unwinding works. ELF first, Mach-O and PE later. Runtime startup initializes GC, scheduler, args, environment and invokes main; shutdown joins root tasks, flushes standard streams and exits. Do not claim fully static linking where platform libraries prevent it.

### 11.3 Diagnostics

```text
error[VX-T104]: expected u16, found str
 --> src/main.vx:7:17
  7 | let port: u16 = "8080"
    |                 ^^^^^^ this expression has type str
 help: parse the string using a fallible numeric parser
```

Stable error codes grouped by lexer/parser/type/module/borrow-transfer/backend/tooling. Diagnostics carry primary span, secondary labels, notes and optional machine-applicable edits. JSON output includes code, severity, file, byte range and line/column. No unsafe automatic fixes. Limit diagnostics per file and total, sort deterministically. CLI exit status: 0 success, 1 user error, 2 invocation/config error, 3 internal compiler error. Internal errors include compiler version and minimized contextual information; no automatic uploads.

## 12. Standard library

The standard library is versioned with the language toolchain. Public APIs return typed errors for expected failure. Avoid implicit global mutable configuration. All blocking network APIs support deadline and cancellation. Examples below describe API shape, not yet implemented signatures in a published SDK.

| Module | Responsibilities | Release |
|---|---|---|
| std/io | Reader, Writer, buffering, stdio, copying | 0.1 |
| std/fmt | Display formatting and interpolation | 0.1 |
| std/math | Checked/wrapping arithmetic, numeric conversion | 0.1 |
| std/collections | List, Map, Set, iterators | 0.2 |
| std/bytes, std/text | Byte buffers, UTF-8, split, search | 0.2 |
| std/fs, std/path | Files, directories, atomic replace, paths | 0.2 |
| std/os, std/process | Args, environment, subprocesses | 0.2 |
| std/time | Wall and monotonic time, durations | 0.2 |
| std/task, std/sync | Task groups, channels, mutexes, atomics | 0.3 |
| std/net | TCP, UDP, DNS, IP addresses | 0.4 |
| std/net/http | HTTP client/server, routing, body streaming | 0.4 |
| std/crypto | OS randomness, hashes, vetted TLS integration | 0.4 |
| std/encoding/json | JSON parser, typed decoding, encoding | 0.4 |
| std/testing | Assertions, test runner, benchmarks | 0.1 |
| std/log | Structured logging with redaction hooks | 0.4 |
| std/compress | Bounded gzip/deflate integration | Later |

Reader API: `read(self: ref mut Self, into: []mut byte) -> Result<int, io.Error>` uses an explicit writable buffer capability. Return zero for EOF when buffer is nonempty, short reads permitted. Writer may report short writes; `write_all` loops until complete or error and detects zero progress. No unbounded read-all for untrusted input without explicit limit. Files expose `open`, `read`, `write`, `flush`, `close`; close idempotent, subsequent operations report Closed. Atomic replacement writes a temporary file in destination directory, flushes as requested, renames, and distinguishes atomic visibility from crash durability. Paths are OS-specific values, not necessarily UTF-8 on Unix. Subprocess APIs take argument arrays; no shell by default. Environment changes are child-specific; global mutation deferred.

The bootstrap compiler also implements provisional `std/text.byte_length(value: str) -> u64`, which returns the UTF-8 byte length carried by the string value. It does not count Unicode scalar values, allocate, or convert implicitly.

The bootstrap compiler currently implements a narrower explicit subset: `io.read_some(buffer: []mut byte) -> Result<u64, i32>` reads once from stdin, retries interrupted calls, permits short reads, and uses zero for EOF; `io.write_all(str) -> Result<void, i32>` and `io.write_all_stderr(str) -> Result<void, i32>` write text fully to stdout or stderr; `io.write_all_bytes(bytes: []byte) -> Result<void, i32>` writes a byte slice unchanged to stdout, including NUL and non-UTF-8 bytes. The provisional `fs.read_file(path: []byte, max_bytes: u64) -> Result<[]byte, i32>` reads a raw-byte path into memory with an explicit inclusive size limit, returning `EFBIG` if the file exceeds the limit. The provisional `fs.write_file(path: []byte, data: []byte) -> Result<void, i32>` creates or truncates a regular file and writes the data bytes fully; it does not promise atomic replacement or durability. `fs.remove_file(path: []byte) -> Result<void, i32>` removes one directory entry using the platform `unlink` operation: it removes a symlink itself without following it, does not recurse, and reports an OS error for directories. An interrupted operation returns `EINTR` instead of retrying because removal is not safely repeatable. Paths remain explicit byte slices; embedded NUL and paths at or above `PATH_MAX` are rejected. Full writes retry interruptions, handle short writes, report zero progress as `EIO`, and return OS errno values through typed results. A mutable source must be passed through an explicit read-only slice expression when writing bytes. General Reader/Writer objects and other filesystem operations remain unimplemented. These filesystem operations are provisional and currently implemented only for Linux x86-64.

The current `std/time` implementation exposes `monotonic_ns() -> i64` and `wall_time_ns() -> i64`. Both return signed nanoseconds. Monotonic values have an unspecified origin and are for measuring elapsed time; wall-clock values use the Unix epoch. A clock failure or a timestamp outside the signed nanosecond range is a fatal runtime invariant. The bootstrap compiler also implements `sleep_ns(duration: u64) -> Result<void, i32>`: the input is an explicit nanosecond count, interrupted sleeps resume for the remaining interval, and other OS failures return their errno value. It also provides the nominal `time.Duration` scalar, `duration_ns(u64) -> time.Duration`, `duration_as_ns(time.Duration) -> u64`, checked `duration_add` and `duration_sub` returning `Option<time.Duration>`, and `sleep(time.Duration) -> Result<void, i32>`. The constructor and accessor make the nanosecond unit explicit; checked arithmetic reports overflow or underflow as `None`. These signatures and the scalar representation are implementation choices for the draft, not ratified public API. Calendar conversion and timezone handling remain planned work.

The bootstrap compiler implements a narrow Linux x86-64 `std/os` API. `os.argument_count() -> u64` counts the process arguments including `argv[0]`; `os.argument(index: u64) -> Option<[]byte>` returns an immutable byte-slice view for an in-range index. Out-of-range indices return `None`; an empty argument is `Some` with length zero. The view borrows process-owned argv bytes for the process lifetime without allocation or UTF-8 conversion. `os.environment(name: []byte) -> Option<[]byte>` looks up a byte-string name and returns the value as an immutable byte slice without assuming UTF-8. An empty, NUL-containing, or `=`-containing name and an absent variable return `None`; a present variable with an empty value returns `Some` with length zero. Environment values are copied into managed storage at lookup, so later changes do not alter returned slices; host-side environment mutation must not race a lookup. These are provisional API choices for this draft. Subprocesses and other targets remain unsupported.

Collections: List provides amortized constant-time append and O(1) indexing, Map uses randomized hashing and bounded load factor. Iteration during mutation is checked via generation counters or forbidden by API. Map requires equality and stable hash consistency; user-supplied hash implementations cannot access raw internals. `get` returns Option by value; mutation uses set/update methods, avoiding invalid interior references after resize. Sorting is stable by default, accepts explicit comparator; invalid comparators may produce unspecified ordering but not memory corruption.

HTTP APIs use request/response records, bounded header counts and byte lengths, body size limits, cancellation, timeouts, TLS verification by default. No implicit retry of non-idempotent requests. JSON parsing rejects invalid UTF-8 and invalid numeric syntax, limits nesting, and documents duplicate-key handling (reject by default in strict decoder). Typed serialization initially uses explicit codecs, not reflection or macros. No custom cryptographic primitives for production use: bind vetted platform or mature libraries through audited wrappers. Randomness for security comes from OS CSPRNG; deterministic seeded RNG is separate. Secrets use redacted Display and explicit exposure; GC prevents a general guarantee of zeroization of copied managed values.

## 13. CLI and developer experience

| Command | Contract |
|---|---|
| vex init [name] | Create manifest and src/main.vx; refuse overwrite |
| vex build [path] | Compile and link; artifact in target/<triple>/<profile>/ |
| vex run [path] -- [args] | Build then execute, forwarding program exit status |
| vex check | Lex, parse, resolve and type-check without linking |
| vex test [filter] | Discover tests, build isolated test binary, run and report |
| vex bench | Warmup, repeated measurement, report distribution and environment |
| vex fmt [paths] | Canonical formatting; --check does not modify files |
| vex lint | Run semantic checks and report unused parameters, local bindings and imports; warnings can be errors |
| vex doc [--doctest] | Generate module/API docs from parsed declarations; explicitly run marked doctests when requested |
| vex add/remove/update | Modify local path or explicitly supplied local archive dependencies transactionally; registry deferred |
| vex clean | Remove generated target/cache files only |
| vex lsp | Language server over stdio using standard LSP framing |
| vex version | Compiler/runtime version, host triple, supported targets |
| vex env | Toolchain paths, target settings and relevant environment |

Build flags: `--target`, `--profile=debug|release`, `--emit=ast|hir|mir|llvm-ir|obj`, `--out`, `--locked`, `--offline`, `--diagnostic-format=text|json`, `--warnings-as-errors`. Debug and release have identical language safety semantics; optimization levels change performance only. `--gc-stress` and `--sanitize` are debug runtime options as available. Flags are validated before compilation. No automatic network access in check/build unless dependency fetching was explicitly enabled. Build outputs use atomic temp-to-final rename. Cache corruption triggers rebuild, not silent acceptance.

Formatter preserves comments and literal contents, uses four spaces, consistent braces and trailing commas in multiline lists. Call, array and tuple lists whose source line exceeds 100 bytes are laid out across lines; shorter lists remain compact unless the source already uses multiline layout. Formatting is idempotent and syntax-preserving. Syntax errors prevent destructive rewrite. LSP shares frontend libraries with compiler, supports incremental text sync, completion, hover, definition, references, rename, diagnostics, semantic tokens and formatting, with cancellation and versioned documents. Initial LSP may recheck a module rather than incremental queries. Editor extensions are thin clients. Documentation generator links resolved symbols and renders fenced examples. A fence labeled `vx doctest` is an executable example consisting of a complete Vex module with `fn main`; `vex doc` never executes examples by default, while explicit `vex doc --doctest` builds and runs only marked fences in temporary working directories with a finite execution timeout. Failed doctests fail documentation generation without replacing existing output. Doctest execution is not a sandbox and runs with the invoking user's process permissions; it is currently supported on Linux x86-64.

## 14. Repository and contributor architecture

```text
vex/
  cmd/vex/                 CLI entrypoint
  compiler/
    source/ lexer/ parser/ ast/ diagnostics/
    resolve/ types/ consteval/ patterns/
    hir/ mir/ mono/ layout/ optimize/ gcroots/
    codegen/llvm/ linker/ target/ session/
  runtime/
    include/ core/ alloc/ gc/ panic/ task/ channels/
    platform/linux/ platform/windows/ platform/darwin/
  std/                     Vex modules and small audited native shims
  tools/formatter/ lsp/ package/ doc/
  spec/                    grammar, semantics, memory model, ABI
  tests/                   conformance, compile-fail, integration, runtime
  benchmarks/              compile, execution, scheduler, GC
  examples/                runnable programs for supported features
  scripts/                 explicit developer build and release utilities
  DESIGN.md
  SPEC.md                  normative specification once ratified
  CONTRIBUTING.md
  SECURITY.md
  LICENSE                  to be selected
  go.mod
```

Compiler frontend does not import codegen; MIR does not import parser; runtime does not depend on compiler implementation. Shared target ABI definitions generated from a versioned schema, checked into release artifacts. Runtime headers expose only required C entrypoints. Tests can inject fake filesystem and toolchain runner. Go dependencies kept minimal; vendoring or verified module sums required. Changes to semantics require design proposal, conformance tests and release note. Use review labels for language, runtime, security, tooling. No organizational branding or K18Labs dependency.

## 15. Testing and verification

- Lexer/parser: golden token and AST tests, malformed UTF-8, nested comments, precedence, semicolon insertion, depth limits; fuzz arbitrary bytes with deterministic corpus.
- Type system: compile-pass and compile-fail fixtures, generic constraints, recursive types, definite assignment, exhaustiveness, non-nullability, error propagation, privacy and cross-task marker checks.
- MIR: verifier negative fixtures, SSA dominance, invalid branch targets, root liveness, cleanup edges; interpreter as reference semantics for differential tests (interpreter not shipping execution backend).
- Backend: compare reference interpreter and LLVM output on generated well-typed programs, debug/release equivalence, integer boundaries, IEEE edge cases, ABI and FFI round trips.
- GC: cyclic graphs, nested enums, interior references, closure roots, channel buffers, suspended tasks, foreign handles, allocation failure, collect-on-every-allocation, sanitizer runs.
- Scheduler: randomized scheduling seeds, deterministic fake clock, cancellation at each park point, channel close races, select single winner, starvation observation, bounded stress tests, shutdown and GC interactions.
- Tooling: format idempotence and AST equivalence, package resolver fixtures, archive validation, reproducible builds, cache invalidation, LSP transcript replay.
- Standard library: property tests, platform-specific integration, loopback networking, malformed inputs, partial I/O and resource exhaustion, cancellation and timeouts.

CI: Linux x86-64 debug/release on every change; sanitizer runtime build; nightly bounded fuzz and stress suite; later target matrix. No flaky tests silently retried into green: record seed and environment. Release gate requires all normative conformance tests passing, no known critical memory-safety bug, documented unsupported features, reproducible release checksums and manual review of unsafe changes. Coverage targets are directional, not a substitute for semantic tests: >=85% statement coverage for frontend core, plus explicit branch tests for safety checks. External dependencies tracked for security updates.

## 16. Security and threat model

Assets: source code confidentiality, build integrity, compiler correctness, dependency provenance, runtime memory safety, user program secrets and isolation boundaries. Adversaries: malformed source/dependency author, malicious network input, untrusted package registry, compromised build dependency, unsafe FFI component. Trusted computing base includes compiler, LLVM, linker, runtime, OS, native libraries and explicitly trusted build tools. Safe Vex is not a sandbox: ordinary programs may access OS resources under process permissions.

| Threat | Design mitigation | Residual risk |
|---|---|---|
| Malformed source crashes compiler | Fuzzing, bounded recursion, checked parsing | Compiler DoS may remain |
| Type confusion or stale managed reference | Typed MIR verification, precise roots, nonmoving heap | Compiler/runtime bug |
| Arithmetic/buffer overflow | Checked arithmetic and bounds checks | Incorrect optimizer proof |
| Data race on managed state | Send/Share checks, synchronized APIs | Unsafe code or runtime bug |
| Dependency substitution | Lockfile hashes, canonical identities, verified archives | Trusted package may be malicious |
| Build-time arbitrary execution | No implicit build scripts, direct subprocess argv | Toolchain compromise |
| Resource exhaustion | Compiler budgets, bounded network APIs, cancellation | Application-level unbounded work |
| Secret disclosure in diagnostics | Redaction, no automatic telemetry | Explicit user logging |
| FFI lifetime errors | Handle registration, pinning, unsafe contracts | Foreign library defects |

Compiler must not execute source programs during check/build, apart from restricted deterministic constant evaluation. Running tests/examples is explicitly execution. No default telemetry. Security policy documents private reporting channel, supported releases and coordinated handling; actual contact to be established by project owner. Security updates include regression tests and release notes appropriate to disclosure timing. Publish SBOM, checksums and signed artifacts once signing infrastructure exists. Never advertise formally verified memory safety without such verification.

## 17. Performance and benchmark methodology

These are engineering targets, not measurements. Baseline hardware: documented contemporary x86-64 Linux workstation, fixed compiler/runtime versions, same workload and input for comparison. Record CPU, RAM, OS, flags, commit, sample count, median and p95; include peak RSS. Use Go and a comparable C implementation as context, not selectively chosen marketing baselines.

| Metric | Initial target | Measurement |
|---|---|---|
| Small hello build | < 2 seconds cold, < 300 ms warm check | Wall time including compiler subprocesses |
| Frontend throughput | >= 100k source lines/sec | Parse + check synthetic and real corpus |
| Minimal process startup | < 20 ms | Repeated process launch on same host |
| Minimal executable | < 5 MiB stripped on Linux | Include linked Vex runtime; report dynamic deps |
| Integer loop execution | Within 2x optimized C on selected kernels | Equivalent semantics including checks |
| HTTP throughput | >= 70% of equivalent Go service by 0.4 | Same concurrency, payload, timeouts and CPU budget |
| Task scaling | >= 10k idle tasks after M:N milestone | RSS and scheduler latency, not just virtual memory |
| Channel throughput | >= 1M small messages/sec on benchmark host | SPSC and contended separately |
| GC pause | Measure baseline; p99 < 10 ms for 64 MiB live heap stretch goal | Allocation-heavy mixed workload |
| Reproducibility | Identical binary hash across clean builds in pinned environment | Path remapping and timestamp control |

Prioritize correctness over target numbers. Stop-the-world GC may miss pause goals; use measurements to decide whether concurrent marking is justified. Benchmark compilation and runtime separately. Record warm/cold cache states. No promise of outperforming Go universally. Regression alerts trigger review rather than automatically sacrificing safety. Profile CPU, heap, allocation rate, scheduler queues and GC phase durations. Runtime metrics are opt-in and avoid collecting application payloads.

## 18. Implementation roadmap and acceptance criteria

### M0 — Ratify specification
Define lexical grammar, type rules, value/reference semantics, integer behavior, function/struct syntax, error propagation, platform target and license. Write executable-style examples and compile-fail fixtures before implementing feature breadth. Exit: review of all unresolved decisions affecting MVP and a versioned grammar.

### M1 — Frontend and first executable (0.1 alpha)
Implement source manager, lexer, parser, name resolution, primitive types, bindings, arithmetic, control flow, functions, strings (initially static), typed MIR and verifier. Generate LLVM IR, link minimal runtime and compile hello world, Fibonacci, arithmetic and basic CLI programs. Implement fmt/check/build/run and diagnostic codes. Exit: native Linux x86-64 executables with correct checked arithmetic, no interpreter dependency, passing compiler tests. No GC or concurrency claims yet.

### M2 — Managed values and error model (0.2)
Implement structs, tuples, arrays, slices, enums, match, Option/Result, generics subset, closures, managed heap and precise shadow-root GC. Add defer and explicit cleanup lowering; gate panic unwinding until supported. Implement collections, filesystem, time and local module build graph. Exit: program manipulating recursive heap graphs survives GC stress and differential tests; CLI utility with multiple modules and typed errors works. Benchmark GC and build speed.

### M3 — Concurrency (0.3)
Define Send/Share rules before exposing shared mutation. Add task group, OS-thread prototype, channels, join, cancellation, synchronization; then M:N scheduler, timer and I/O polling. Add select and stress tests. Exit: no known lost wakeups or memory-safety failures under stress; scoped child cleanup and cancellation tested; 10k idle tasks demonstrated only after M:N. Document scheduler limitations.

### M4 — Infrastructure release (0.4)
Networking, HTTP, encoding, TLS integration, structured logging, package metadata/lockfile, formatter completion, LSP basics, Linux arm64. Build a sample HTTP service with concurrent requests, config parsing, graceful shutdown and tests. Exit: documented end-to-end service build, load benchmark and dependency integrity checks. Public registry remains optional.

### M5 — Portability and stabilization (0.5–0.9)
Windows/macOS runtime backends, debugger support, target linking, incremental builds, package resolver and registry if governance exists, API review, formal memory model, optimization improvements. Exit: target conformance matrix, compatibility policy, security review and reproducible releases. No unsupported platform advertised as stable.

### M6 — Stable 1.0 and eventual self-hosting
Freeze language edition and standard-library compatibility contracts after real usage. Publish normative spec and migration policy. Self-hosting follows only once Vex can implement compiler algorithms, filesystem and subprocess interfaces reliably. Port frontend first, retain LLVM backend, compare stage-1 and stage-2 compiler output, then verify independent bootstrap path. Self-hosting is not a prerequisite for first useful release. Preserve Go bootstrap compiler and build instructions for trust and recovery.

## 19. First vertical slice: concrete engineering checklist

1. Initialize Go module and CLI with version/check/build/run stubs; define package dependency boundaries.
2. Implement byte-span source manager and diagnostics renderer.
3. Tokenize identifiers, literals, operators, comments and inserted semicolons; golden tests.
4. Parse module/import/function declarations, local bindings, arithmetic, calls, if/while/return.
5. Build module symbols and lexical scopes; resolve identifiers and function calls.
6. Type-check bool, i32, int, str (static literal subset), void; check definite return and initialization.
7. Lower to MIR with explicit checked arithmetic, branch, call and return; verifier and text dump.
8. Emit LLVM IR for primitive operations and static strings; use runtime print and panic stubs.
9. Invoke pinned LLVM and linker, emit ELF, run via CLI with exit status forwarding.
10. Add golden compile-fail, end-to-end programs and debug/release differential tests; document exact supported subset.

MVP example (no heap allocation required):

```vex
module main
import "std/io"

fn sum(n: i32) -> i32 {
    var total: i32 = 0
    var i: i32 = 0
    while i < n {
        total += i
        i += 1
    }
    return total
}

fn main() {
    io.println(sum(10))
}
```

Expected output: `45` followed by newline. A separate test verifies that overflowing i32 addition traps in both debug and release. Printing in the MVP may use a compiler-known formatting intrinsic before structural Display and generic formatting exist.

## 20. Compatibility, governance and open design decisions

Before 1.0, minor releases may break syntax with migration notes. After 1.0, SemVer applies to toolchain and std APIs, editions gate incompatible grammar/semantic changes. Package manifests declare edition and minimum toolchain. Deprecations include alternatives and planned removal edition. Compiler can support multiple editions in one dependency graph if semantic boundary is well-defined. Internal runtime ABI may change; packages rebuild from source. Public C ABI exists only for explicitly exported, versioned interfaces.

Open questions requiring explicit proposals:

| Question | Current leaning |
|---|---|
| Final name, domain, extension, license | Vex/.vx and Apache-2.0 suggestion; verify conflicts first |
| Generic `<...>` parsing ambiguity | Require `::<...>` when writing explicit call type arguments; infer when unique; test comparison ambiguity |
| Mutable slice syntax and guarded access | Add explicit capability syntax before mutable I/O API stabilization |
| Scoped task handles and closures | Conservative no-escape analysis; formalize before M3 |
| Panic unwinding implementation | Platform-specific unwind integration; no fake support |
| Cancellation semantics in iterator/defer | Define uncatchable cancellation signal and cleanup rules |
| Error conversion | Explicit mapping initially, reassess ergonomics |
| GC tuning | Choose defaults from measurements, not guesses |
| Arena support | Pointer-free only initially; defer general arenas |
| Dynamic interface downcast | Deferred; evaluate need and reflection implications |
| Package registry ownership and signing | Establish governance before launch |
| Full native backend | Not needed until LLVM limitations justify cost |

Decision process: proposal records motivation, alternatives, grammar/API changes, type and runtime implications, security impact, compatibility and conformance tests. Changes become accepted only after review. Document rejected alternatives to prevent repeated redesign. Maintain `SPEC.md` as normative source and `DESIGN.md` as architectural rationale; this draft combines them provisionally.

## Appendix A — Illustrative full application shape

```vex
module main
import "std/io"
import "std/net/http"

fn main() -> Result<void, http.Error> {
    let server = http.Server.new()
    server.get("/health", fn(req: http.Request) -> http.Response {
        return http.text("ok")
    })
    return server.listen(":8080")
}
```

The HTTP example is a target for 0.4, not the MVP. Server configuration, handler transfer rules, error signatures and graceful shutdown API must be finalized before implementation. It is deliberately not a claim that the sample currently compiles.

## Appendix B — Definition of done for each language feature

Every accepted feature needs: normative grammar and semantics; positive and negative type examples; AST/HIR/MIR representation; backend/runtime lowering; safety and concurrency impact; diagnostics; formatter behavior; documentation; unit and end-to-end tests; compatibility analysis. Features involving managed references additionally need GC stress tests and root-liveness verification. Features involving concurrency need cancellation and race stress tests. A parsed keyword is not a completed language feature.

## Appendix C — Reference material for implementers

These are established documentation entry points, not sources verified during creation of this draft: Go language specification (https://go.dev/ref/spec), LLVM language reference (https://llvm.org/docs/LangRef.html), Rust reference (https://doc.rust-lang.org/reference/), Unicode standard (https://www.unicode.org/standard/standard.html), and Language Server Protocol (https://microsoft.github.io/language-server-protocol/). Pin versions when implementation begins. Vex semantics are defined by its own accepted specification, not by importing another language's behavior wholesale.

---
End of design draft. All performance figures are targets, all examples are illustrative, and all proposed decisions remain subject to project-owner approval.





The bootstrap compiler now implements `std/io.read_some(buffer: []mut byte) -> Result<u64, i32>`
as one explicit stdin read, retrying interruptions and allowing short reads, and
`std/io.write_all(str) -> Result<void, i32>`
for stdout and `std/io.write_all_stderr(str) -> Result<void, i32>` for stderr.
Both retry interrupted writes, loop through partial writes, return an OS error
code, and map zero progress or an errno-less failed call to `EIO`. They block
`SIGPIPE` on the calling thread during the write and consume only a signal
generated by that call, restoring the prior mask so a closed pipe returns
`EPIPE`. These explicit effectful calls do not provide general writers, file handles, buffering, or flush APIs.

The bootstrap compiler also implements a narrow draft slice of `std/crypto`:
`crypto.random_bytes(buffer: []mut byte) -> Result<void, i32>`. It fills the
caller-provided mutable byte slice using Linux `getrandom`, retrying
interruptions and short reads. A zero-capacity slice succeeds without a system
call; other system failures return their errno, with zero progress or a failure
without errno reported as `EIO`. This is a blocking Linux x86-64 implementation
in the current native backend, not a portable randomness abstraction. Hashes
and vetted TLS integration remain unimplemented.
