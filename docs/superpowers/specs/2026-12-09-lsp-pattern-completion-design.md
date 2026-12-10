# LSP Pattern Binding Completion Design

**Intent:** Make names introduced by the current match pattern available in LSP completion wherever Vex scope makes them visible. This helps users write guards, expression arms, and statement-arm bodies without adding names from sibling arms.

**Why:** `design.md` supports statement and expression matches with binding patterns. The current LSP completes parameters and lexical locals but omits pattern bindings.

**Goals:** Suggest bindings from the active arm only; support the pattern AST forms already accepted by the parser; filter unit variants and `_` when the scrutinee type is resolved; include arm guards and values; preserve existing prefix filtering and sorting.

**Non-goals:** Add pattern syntax, resolve imported/workspace names, infer binding types, or change parser/sema behavior.

**Constraints:** Stay in `cmd/vex`; use existing AST and UTF-16 offset handling; no dependencies; incomplete source must still receive useful completion whenever parser recovery yields a program.

**Approaches:** (1) Collect names from tokens around the cursor, which is fragile for nested patterns and confuses variants with bindings. (2) Walk the parser AST with an explicit unit-variant set and only collect a match arm's bindings when the cursor lies in that arm's guard/value/body. This follows the current AST and is the selected approach. (3) Extend semantic results with LSP-specific binding scope metadata, which would create an unnecessary frontend-to-tooling dependency.

**Implementation call:** Recursively inspect tuple, enum-constructor, struct, and direct binding patterns. Use source spans to confine suggestions to the active arm. Filter variants using the arm scrutinee's resolved enum type; if parsing fails before type information is available, retain plausible binding names rather than suppressing every variant name in the file. Tests will cover statement arms, expression guards and values, nested expression placement, unit variants, and sibling-arm isolation.
