# Compile-fail examples

These examples intentionally fail `vex check` and are excluded from the normal
positive examples and runtime fixture discovery.

## `integer_range_wrong_type.vx`

Expected diagnostic: `VX-T027`, because range endpoints must have the exact
integer scrutinee type.

## `integer_range_reversed.vx`

Expected diagnostic: `VX-T063`, because the lower endpoint must be less than
the exclusive upper endpoint.

## `string_integer_index.vx`

Expected diagnostic: `VX-T099`, because `str` is validated UTF-8 text and is
not a byte slice with integer indexing.

## `string_slice_unimplemented.vx`

Expected diagnostic: `VX-T100`, because UTF-8 boundary-checked string slicing
is not implemented yet.

## `text_byte_length_wrong_type.vx`

Expected diagnostic: `VX-T025`, because `text.byte_length` accepts only a
UTF-8 `str` and does not convert integers to text.

## `implicit_array_to_slice.vx`

Expected diagnostic: `VX-T027`, because a fixed array must be passed through an
explicit range view such as `values[..]`.

## `mutable_temporary_array_slice.vx`

Expected diagnostic: `VX-T009`, because a mutable slice cannot be created from
a temporary fixed array.

## `named_enum_payload_wrong_literal.vx`

Expected diagnostic: `VX-T025`, because the named enum payload field `enabled`
has type `bool` and cannot be matched against an integer literal.

## `stdlib_module_unimplemented.vx`

Expected diagnostic: `VX-MOD005`, because `std/fmt` is listed in the design draft
but has no compiler implementation yet.

## `fs_read_file_wrong_arity.vx`

Expected diagnostic: `VX-T020`, because `std/fs.read_file` requires both a
byte path and an explicit `u64` size limit.

## `fs_read_file_wrong_type.vx`

Expected diagnostic: `VX-T027`, because `std/fs.read_file` takes a byte-slice
path and a `u64` limit, not a UTF-8 string and signed integer.

## `fs_write_file_wrong_arity.vx`

Expected diagnostic: `VX-T020`, because `std/fs.write_file` requires a byte
path and a byte slice to write.

## `fs_write_file_wrong_type.vx`

Expected diagnostic: `VX-T027`, because `std/fs.write_file` does not implicitly
convert UTF-8 strings to byte slices.

## `fs_remove_file_wrong_arity.vx`

Expected diagnostic: `VX-T020`, because `std/fs.remove_file` takes one byte
path.

## `fs_remove_file_wrong_type.vx`

Expected diagnostic: `VX-T027`, because `std/fs.remove_file` does not implicitly
convert a UTF-8 string to a byte path.

## `mutable_slice_requires_mutable_source.vx`

Expected diagnostic: `VX-T009`, because a `[]mut T` view cannot be created from
an immutable fixed-array binding.

## `enum_payload_bool_incomplete.vx`

Expected diagnostic: `VX-T065`, because `Maybe.Pair(true, true)` is not covered.

## `enum_payload_pattern_expression.vx`

Expected diagnostic: `VX-T069`, because enum payload patterns accept bindings,
discards, and supported literals, but not arithmetic expressions.

## `byte_alias_no_widening.vx`

Expected diagnostic: `VX-T027`, because `byte` aliases `u8` and does not
implicitly widen to `i16`.

## `math_float_operand.vx`

Expected diagnostic: `VX-T021`, because integer wrapping operations reject
floating-point operands.

## `math_mixed_integer_types.vx`

Expected diagnostic: `VX-T027`, because both integer operands to wrapping
arithmetic must have the same type.

## `math_wrong_arity.vx`

Expected diagnostic: `VX-T020`, because wrapping arithmetic takes two operands.

## `never_storage_position.vx`

Expected diagnostic: `VX-T003`, because `never` has no storable values. The
type is supported as a diverging function result, including through indirect
closure calls and generic function specialization.

## `deferred_syntax.vx`

Expected diagnostic: `VX-P017` for reserved `spawn`, `scope`, `select`, and
`unsafe` syntax, which has no parser/runtime support yet.

## `float_overflow.vx`

Expected diagnostic: `VX-T091`, because the f64 literal overflows the finite
IEEE-754 range. Finite underflow rounds according to IEEE semantics.

## `constant_expression_resource_limit.vx`

Expected diagnostic: `VX-T098`, because constant expressions are bounded by
compiler depth and syntax-node budgets before recursive evaluation.

## `loop_control_scope.vx`

Expected diagnostics: `VX-T012` and `VX-T013`, because `break` and `continue`
must target a loop in the current function; closure bodies cannot target a
loop in their enclosing function.

## `refutable_tuple_let_pattern.vx`

Expected diagnostic: `VX-T069`, because local tuple destructuring must be
irrefutable; use `match` when a literal should select only some values.

## `propagation_cannot_escape_closure.vx`

Expected diagnostic: `VX-T018`, because `?` uses the closure's own return type
and cannot propagate a `Result` error into the enclosing function's `Option`.

## `bare_carriage_return.vx`

Expected diagnostic: `VX-L012`, because source lines may use LF or CRLF; a
standalone CR is invalid even though the lexer uses it as a recovery boundary.

## `interpolation_custom_display.vx`

Expected diagnostic: `VX-T032`, because custom interpolation requires a declared
`Display` interface and `Point` does not provide a statically resolved `display`
method.

## `display_interpolation_wrong_signature.vx`

Expected diagnostic: `VX-T032`, because `Point.display` returns `i32` instead of
the required `str` result.

## `field_reference_shared_mutability.vx`

Expected diagnostic: `VX-T009`, because a mutable interior reference cannot be
created through a read-only owner reference.

## `generic_struct_wrong_arity.vx`

Expected diagnostic: `VX-T003`, because `Box` takes one type argument.

## `ref_mut_requires_mutable_binding.vx`

Expected diagnostic: `VX-T009`, because `ref mut` cannot add mutable access to
an immutable local binding.

## `nested_or_struct_field_bindings.vx`

Expected diagnostic: `VX-T075`, because alternatives nested in a named struct
field must bind the same names with the same types.

## `nested_or_struct_expansion_limit.vx`

Expected diagnostic: `VX-P024`, because nested alternatives in named struct
fields would expand to more than 256 match arms.

## `testing_assert_requires_bool.vx`

Expected diagnostic: `VX-T027`, because `testing.assert` takes one `bool` and
does not convert strings or other values implicitly.

## `closure_parameter_type_required.vx`

Expected diagnostic: `VX-T094`, because an omitted closure parameter type needs
an expected function type.

## `closure_expected_type_mismatch.vx`

Expected diagnostic: `VX-T027`, because the explicit `i32` closure parameter
does not match the expected `bool` parameter.

## `closure_value_capture_is_immutable.vx`

Expected diagnostic: `VX-T009`, because captures are immutable value snapshots;
shared mutation requires explicitly capturing a `ref mut` handle.

## `unsuffixed_float_defaults_f64.vx`

Expected diagnostic: `VX-T027`, because an unsuffixed float defaults to `f64`
and an `f32` destination does not change its type.

## `checked_cast_non_numeric.vx`

Expected diagnostic: `VX-T090`, because `checked_cast` only accepts numeric
source and target types.

## `checked_cast_wrong_arity.vx`

Expected diagnostic: `VX-T020`, because `checked_cast` takes one value.

## `generic_display_missing_method.vx`

Expected diagnostic: `VX-T095`, because `Cat` does not provide the `display`
method required by the generic `Display` constraint.

## `generic_display_bad_signature.vx`

Expected diagnostic: `VX-T095`, because `Cat.display` returns `i32` while the
interface requires `str`.

## `generic_method_without_bound.vx`

Expected diagnostic: `VX-T095`, because a generic body cannot rely on a
concrete type's method unless an interface bound declares that method.

## `generic_call_missing_turbofish.vx`

Expected diagnostic: `VX-P023`, because explicit generic function calls use
`identity::<i32>(42)` so `<` is not confused with comparison syntax.

## `generic_parameter_duplicate_comma.vx`

Expected diagnostic: `VX-P008`, because a generic parameter list may have one
trailing comma but cannot contain an empty parameter between repeated commas.

## `generic_struct_missing_field_in_generic_function.vx`

Expected diagnostic: `VX-T056`, because a generic struct literal must initialize
every field after substituting the enclosing function's type parameters.

## `unqualified_custom_enum_variant.vx`

Expected diagnostic: `VX-T079`, because user-defined enum constructors and
patterns, including generic enum variants, must name their enum. Prelude
`Option` and `Result` variants remain context-resolved.

## `generic_enum_variant_without_context.vx`

Expected diagnostic: `VX-T097`, because a generic enum constructor needs a
concrete expected enum type to select its type arguments.

## `generic_interface_import_private/`

Expected diagnostic: `VX-MOD018`, because a generic bound cannot name a
private interface from an imported module.

## `io_println_custom_type.vx`

Expected diagnostic: `VX-T021`, because `std/io.println` has built-in formatting
for primitive values and does not implicitly format user-defined types.

## `main_result_missing_display.vx`

Expected diagnostic: `VX-T096`, because the error type returned from `main`
must provide `display(self: ref E) -> str`.

## `main_result_wrong_success_type.vx`

Expected diagnostic: `VX-T096`, because the entry result must be
`Result<void, E>` so successful completion carries no payload.

## `std_time_wrong_arity.vx`

Expected diagnostic: `VX-T020`, because `time.monotonic_ns()` and
`time.wall_time_ns()` take no arguments.

## `nested_tuple_pattern_non_exhaustive.vx`

Expected diagnostic: `VX-T065`, because mixed nested tuple/enum constructor
patterns must cover every value, including the omitted `true, Some(Some(true))`
case.

## `tuple_constructor_matrix_incomplete.vx`

Expected diagnostic: `VX-T065`, because the `Shade.Night` cases are not covered.

## `tuple_opaque_literal_non_exhaustive.vx`

Expected diagnostic: `VX-T065`, because literal matches over opaque integer
values require a fallback pattern.

## `nested_enum_pattern_non_exhaustive.vx`

Expected diagnostic: `VX-T065`, because top-level nested enum patterns must
cover every payload constructor, including `Some(Some(true))`.

## `nested_or_pattern_binding.vx`

Expected diagnostic: `VX-T075`, because the nested alternatives bind different
names (`payload` is introduced only by the second alternative).

## `nested_or_pattern_expansion_limit.vx`

Expected diagnostic: `VX-P024`, because nine binary alternatives would expand
to 512 match arms, exceeding the parser's limit of 256.

## `struct_field_literal_pattern_non_exhaustive.vx`

Expected diagnostic: `VX-T065`, because the struct match only covers
`enabled: true` and omits records whose field is false.

## `time_sleep_wrong_unit.vx`

Expected diagnostic: `VX-T027`, because `time.sleep_ns` requires an explicit
`u64` nanosecond count and does not convert signed integers implicitly.

## `named_enum_nested_pattern_wrong_type.vx`

Expected diagnostic: `VX-T027`, because the `Count` variant stores an `i32` and
the nested pattern supplies a boolean.

## `named_enum_nested_pattern_non_exhaustive.vx`

Expected diagnostic: `VX-T065`, because the nested tuple and enum pattern omits
other `bool` and `Status` values.

## `unary_bitwise_not_bool.vx`

Expected diagnostic: `VX-T048`, because bitwise complement requires an integer
operand.

## `readonly_slice_assignment.vx`

Expected diagnostic: `VX-T017`, because indexed assignment requires a mutable
array or mutable slice, while `items` is a read-only slice.

## `refutable_struct_binding.vx`

Expected diagnostic: `VX-T069`, because local destructuring must be irrefutable;
use `match` when a field literal should select only some values.

## `loop_break_uninitialized.vx`

Expected diagnostics: `VX-T005` and `VX-T014`, because the assignment after
`break` is unreachable and the loop can exit before `x` is initialized.

## `time_sleep_duration_wrong_type.vx`

Expected diagnostic: `VX-T027`, because `time.sleep` accepts the nominal
`time.Duration` value and does not implicitly convert a `u64` count.

## `time_duration_constructor_wrong_unit.vx`

Expected diagnostic: `VX-T027`, because `duration_ns` requires an explicit
`u64` nanosecond count and does not convert signed integers implicitly.

## `time_duration_accessor_wrong_type.vx`

Expected diagnostic: `VX-T027`, because `duration_as_ns` accepts only the
nominal `time.Duration` type.

## `time_duration_add_wrong_type.vx`

Expected diagnostic: `VX-T027`, because checked duration addition accepts two
nominal `time.Duration` values.

## `time_duration_sub_wrong_type.vx`

Expected diagnostic: `VX-T027`, because checked duration subtraction accepts
two nominal `time.Duration` values.

## `time_duration_missing_import.vx`

Expected diagnostic: `VX-T003`, because `time.Duration` is available only to a
source file that imports `std/time`.
## `io_write_all_wrong_type.vx`

Expected diagnostic: `VX-T021`, because `io.write_all` requires exactly one
`str` argument.

## `io_write_all_stderr_wrong_type.vx`

Expected diagnostic: `VX-T021`, because `io.write_all_stderr` requires exactly
one `str` argument.

## `io_write_all_bytes_wrong_type.vx`

Expected diagnostic: `VX-T021`, because `io.write_all_bytes` requires an
explicit `[]byte` argument and does not convert text implicitly.

## `os_argument_index_wrong_type.vx`

Expected diagnostic: `VX-T027`, because `os.argument` requires an explicit
`u64` index and does not convert an `i32` value.

## `os_environment_name_wrong_type.vx`

Expected diagnostic: `VX-T027`, because `os.environment` requires an explicit
`[]byte` name and does not implicitly convert a string.

## `crypto_random_bytes_requires_mutable.vx`

Expected diagnostic: `VX-T021`, because `crypto.random_bytes` requires an
explicit mutable byte slice and does not accept read-only storage.
