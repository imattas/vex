#!/usr/bin/env bash
set -euo pipefail

vex="${1:-}"
filter="${2:-}"
if [[ -z "$vex" || ! -x "$vex" ]]; then
  echo "usage: smoke-linux.sh <executable-vex-path> [filter]" >&2
  exit 2
fi
root="$(cd "$(dirname "$0")/../.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
ran=0

selected() {
  local name="$1"
  [[ -z "$filter" || "$name" == *"$filter"* ]]
}

report_pass() {
  ran=$((ran + 1))
  printf 'PASS %s\n' "$1"
}

run_case() {
  local name="$1" source="$2" expected="$3" stress="${4:-0}" profile="${5:-debug}" binary="$tmp/$1" actual
  selected "$name" || return 0
  "$vex" build "$root/tests/runtime/$source" --profile="$profile" --no-cache --out="$binary" >/dev/null
  if [[ "$stress" == "1" ]]; then
    actual="$(VEX_GC_STRESS=1 "$binary")"
  else
    actual="$("$binary")"
  fi
  if [[ "$actual" != "$expected" ]]; then
    printf '%s: expected output %q, got %q\n' "$name" "$expected" "$actual" >&2
    exit 1
  fi
  report_pass "$name"
}

run_case_stderr() {
  local name="$1" source="$2" expected="$3" stress="${4:-0}" binary="$tmp/$1" actual
  selected "$name" || return 0
  "$vex" build "$root/tests/runtime/$source" --profile=debug --no-cache --out="$binary" >/dev/null
  if [[ "$stress" == "1" ]]; then
    actual="$(VEX_GC_STRESS=1 "$binary" 2>&1 >/dev/null)"
  else
    actual="$("$binary" 2>&1 >/dev/null)"
  fi
  if [[ "$actual" != "$expected" ]]; then
    printf '%s: expected stderr %q, got %q\n' "$name" "$expected" "$actual" >&2
    exit 1
  fi
  report_pass "$name"
}

run_case_with_args() {
  local name="$1" source="$2" expected="$3" stress="$4" binary="$tmp/$1" actual
  shift 4
  selected "$name" || return 0
  "$vex" build "$root/tests/runtime/$source" --profile=debug --no-cache --out="$binary" >/dev/null
  if [[ "$stress" == "1" ]]; then
    actual="$(VEX_GC_STRESS=1 "$binary" "$@")"
  else
    actual="$("$binary" "$@")"
  fi
  if [[ "$actual" != "$expected" ]]; then
    printf '%s: expected output %q, got %q\n' "$name" "$expected" "$actual" >&2
    exit 1
  fi
  report_pass "$name"
}

run_case_with_args_release() {
  local name="$1" source="$2" expected="$3" stress="$4" binary="$tmp/$1" actual
  shift 4
  selected "$name" || return 0
  "$vex" build "$root/tests/runtime/$source" --profile=release --no-cache --out="$binary" >/dev/null
  if [[ "$stress" == "1" ]]; then
    actual="$(VEX_GC_STRESS=1 "$binary" "$@")"
  else
    actual="$("$binary" "$@")"
  fi
  if [[ "$actual" != "$expected" ]]; then
    printf '%s: expected output %q, got %q\n' "$name" "$expected" "$actual" >&2
    exit 1
  fi
  report_pass "$name"
}

run_case_with_env() {
  local name="$1" source="$2" expected="$3" stress="$4" binary="$tmp/$1" actual
  selected "$name" || return 0
  "$vex" build "$root/tests/runtime/$source" --profile=debug --no-cache --out="$binary" >/dev/null
  if [[ "$stress" == "1" ]]; then
    actual="$(env VEX_TEST_ENV=abc VEX_TEST_EMPTY= VEX_GC_STRESS=1 "$binary")"
  else
    actual="$(env VEX_TEST_ENV=abc VEX_TEST_EMPTY= "$binary")"
  fi
  if [[ "$actual" != "$expected" ]]; then
    printf '%s: expected output %q, got %q\n' "$name" "$expected" "$actual" >&2
    exit 1
  fi
  report_pass "$name"
}

run_case_binary_io() {
  local name="$1" source="$2" stress="$3" binary="$tmp/$1" input="$tmp/$1.input" expected="$tmp/$1.expected" output="$tmp/$1.output"
  selected "$name" || return 0
  "$vex" build "$root/tests/runtime/$source" --profile=debug --no-cache --out="$binary" >/dev/null
  printf '\377\000A\200' > "$input"
  cp "$input" "$expected"
  if [[ "$stress" == "1" ]]; then
    VEX_GC_STRESS=1 "$binary" < "$input" > "$output"
  else
    "$binary" < "$input" > "$output"
  fi
  if ! cmp -s "$expected" "$output"; then
    printf '%s: byte output differs from input\n' "$name" >&2
    od -An -tx1 "$output" >&2
    exit 1
  fi
  report_pass "$name"
}

run_case_stdin() {
  local name="$1" source="$2" input="$3" expected="$4" binary="$tmp/$1" actual
  selected "$name" || return 0
  "$vex" build "$root/tests/runtime/$source" --profile=debug --no-cache --out="$binary" >/dev/null
  actual="$(printf '%s' "$input" | "$binary")"
  if [[ "$actual" != "$expected" ]]; then
    printf '%s: expected output %q, got %q\n' "$name" "$expected" "$actual" >&2
    exit 1
  fi
  report_pass "$name"
}

run_panic() {
	local name="$1" source="$2" profile="${3:-debug}" binary="$tmp/$1"
  selected "$name" || return 0
	"$vex" build "$root/tests/runtime/$source" --profile="$profile" --no-cache --out="$binary" >/dev/null
  bash "$root/tests/runtime/expect-panic.sh" "$binary" >/dev/null
  report_pass "$name"
}

run_panic_with_cleanup() {
  local name="$1" source="$2" binary="$tmp/$1" output status
  selected "$name" || return 0
  "$vex" build "$root/tests/runtime/$source" --no-cache --out="$binary" >/dev/null
  set +e
  output="$(VEX_GC_STRESS=1 "$binary" 2>&1)"
  status=$?
  set -e
  local expected=$'vex: runtime safety check 1 failed\ncleanup: inner cleanup\ncleanup: outer cleanup'
  if [[ "$status" != 101 || "$output" != "$expected" ]]; then
    printf '%s: expected status 101 and LIFO cleanup output, got status=%s output=%q\n' "$name" "$status" "$output" >&2
    exit 1
  fi
  report_pass "$name"
}

run_exit() {
  local name="$1" source="$2" status="$3" binary="$tmp/$1"
  selected "$name" || return 0
  "$vex" build "$root/tests/runtime/$source" --no-cache --out="$binary" >/dev/null
  bash "$root/tests/runtime/expect-exit.sh" "$status" "$binary" >/dev/null
  report_pass "$name"
}

run_entry_error() {
  local name="$1" source="$2" expected="$3" stress="${4:-0}" binary="$tmp/$1" output status
  selected "$name" || return 0
  "$vex" build "$root/tests/runtime/$source" --no-cache --out="$binary" >/dev/null
  set +e
  if [[ "$stress" == "1" ]]; then
    output="$(VEX_GC_STRESS=1 "$binary" 2>&1)"
  else
    output="$("$binary" 2>&1)"
  fi
  status=$?
  set -e
  if [[ "$status" != 1 || "$output" != "$expected" ]]; then
    printf '%s: expected status 1 and output %q, got status=%s output=%q\n' "$name" "$expected" "$status" "$output" >&2
    exit 1
  fi
  report_pass "$name"
}

run_assert_failure() {
  local name="$1" source="$2" binary="$tmp/$1" output status
  selected "$name" || return 0
  "$vex" build "$root/tests/runtime/$source" --no-cache --out="$binary" >/dev/null
  set +e
  output="$(VEX_GC_STRESS=1 "$binary" 2>&1)"
  status=$?
  set -e
  local expected=$'vex: assertion failed\ncleanup: assertion'
  if [[ "$status" != 101 || "$output" != "$expected" ]]; then
    printf '%s: expected status 101 and assertion diagnostic, got status=%s output=%q\n' "$name" "$status" "$output" >&2
    exit 1
  fi
  report_pass "$name"
}

run_silent_panic() {
  local name="$1" source="$2" binary="$tmp/$1" output status
  selected "$name" || return 0
  "$vex" build "$root/tests/runtime/$source" --no-cache --out="$binary" >/dev/null
  set +e
  output="$("$binary" 2>/dev/null)"
  status=$?
  set -e
  if [[ "$status" != 101 || -n "$output" ]]; then
    printf '%s: expected silent bounds panic (status 101), got status=%s output=%q\n' "$name" "$status" "$output" >&2
    exit 1
  fi
  report_pass "$name"
}

run_case float_casts float_casts.vx $'42\n255\n42'
run_case float_arithmetic float_arithmetic.vx ""
run_case float_comparisons float_comparisons.vx $'NaN unequal\nordered comparisons false'
run_case float_comparisons_release float_comparisons.vx $'NaN unequal\nordered comparisons false' 0 release
run_case integer_casts integer_casts.vx "42"
run_case byte_alias byte_alias.vx $'255\n0'
run_case constant constant.vx $'42\n43\nconstant'
run_case loop loop.vx "5"
run_case range_loop range_loop.vx $'lower\nupper\n0\n8\n8\n127\n-3\n3'
run_case integer_range_patterns integer_range_patterns.vx $'3\n1\n1\n2\n2\n3'
run_case integer_range_patterns_release integer_range_patterns.vx $'3\n1\n1\n2\n2\n3' 0 release
run_case evaluation_order evaluation_order.vx $'argument 1\nargument 2\n42\nleft operand\nright operand\n42\nand skipped\nor skipped'
run_case evaluation_order_gc_stress evaluation_order.vx $'argument 1\nargument 2\n42\nleft operand\nright operand\n42\nand skipped\nor skipped' 1
run_case for_in for_in.vx $'5\nonce\n11\n1\n2\n3\n4\n4'
run_case for_in_gc_stress for_in.vx $'5\nonce\n11\n1\n2\n3\n4\n4' 1
run_case arrays arrays.vx $'4\n9\n10\n23\n3'
run_case structs structs.vx $'42\n2\n50\n47\n30\n42'
run_case struct_equality struct_equality/main.vx $'equal\ndifferent\ndifferent\ndifferent\nholder equal\nevent equal\nevent different'
run_case enums enums.vx $'2\n3'
run_case math math.vx $'-128\noverflow\n42\n127\n127\n-128\n-112\n127\n255\noverflow\noverflow\n12\n4\n0\n255'
run_case math_release math.vx $'-128\noverflow\n42\n127\n127\n-128\n-112\n127\n255\noverflow\noverflow\n12\n4\n0\n255' 0 release
run_case math_wide math_wide.vx $'signed overflow checked\nwide arithmetic saturated'
run_case math_wide_release math_wide.vx $'signed overflow checked\nwide arithmetic saturated' 0 release
run_case println_primitives println_primitives.vx $'text\n42\ntrue\nfalse\né\n🙂\n1.25\n-2.5'
run_case println_primitives_gc_stress println_primitives.vx $'text\n42\ntrue\nfalse\né\n🙂\n1.25\n-2.5' 1
run_case_stderr io_write_all_stderr io_write_all_stderr.vx $'error stream'
run_case_stderr io_write_all_stderr_gc_stress io_write_all_stderr.vx $'error stream' 1
run_case_binary_io io_write_all_bytes io_write_all_bytes.vx 0
run_case_binary_io io_write_all_bytes_gc_stress io_write_all_bytes.vx 1
run_case_with_args os_arguments os_arguments.vx $'3\n97\n97\n98\n97\nout of range' 0 alpha beta
run_case_with_args os_arguments_gc_stress os_arguments.vx $'3\n97\n97\n98\n97\nout of range' 1 alpha beta
run_case_with_env os_environment os_environment.vx $'97\n99\nempty present\nnot set\ninvalid name\nNUL name' 0
run_case_with_env os_environment_gc_stress os_environment.vx $'97\n99\nempty present\nnot set\ninvalid name\nNUL name' 1
run_case checked_cast checked_cast.vx $'-128\n127\nsigned overflow rejected\nunsigned to signed rejected\nnegative unsigned rejected\n255\nnegative float rejected\n-1\nNaN rejected\ninfinity rejected\n-128\n127\nfloat upper bound rejected\ninteger to f32 rounded'
run_case closures closures.vx $'10\ncaptured 41:42\n42\n2\n3\n3'
run_case closures_gc_stress closures.vx $'10\ncaptured 41:42\n42\n2\n3\n3' 1
run_case generic_propagation generic_propagation.vx $'15\n13\n12\nunit\n9\n7\nnone\n42\nunavailable\ncomplete\nfailed'
run_case generic_propagation_gc_stress generic_propagation.vx $'15\n13\n12\nunit\n9\n7\nnone\n42\nunavailable\ncomplete\nfailed' 1
run_case defer_propagation defer_propagation.vx $'cleanup: second true\ncleanup: first true\n5\ncleanup: second false\ncleanup: first false\nunavailable'
run_case defer_propagation_gc_stress defer_propagation.vx $'cleanup: second true\ncleanup: first true\n5\ncleanup: second false\ncleanup: first false\nunavailable' 1
run_case defer_propagation_release defer_propagation.vx $'cleanup: second true\ncleanup: first true\n5\ncleanup: second false\ncleanup: first false\nunavailable' 0 release
run_case defer_propagation_release_gc_stress defer_propagation.vx $'cleanup: second true\ncleanup: first true\n5\ncleanup: second false\ncleanup: first false\nunavailable' 1 release
run_case generic_structs generic_structs/main.vx 'held=42'
run_case generic_structs_gc_stress generic_structs/main.vx 'held=42' 1
run_case generic_interface_bound generic_interface_bound.vx 'Miso'
run_case generic_interface_bound_gc_stress generic_interface_bound.vx 'Miso' 1
run_assert_failure testing_assert_failure testing_assert_failure.vx
run_panic_with_cleanup defer_panic defer_panic.vx
run_case named_enum_fields named_enum_fields/main.vx $'named\n7\n41\nnamed'
run_case named_enum_fields_gc_stress named_enum_fields/main.vx $'named\n7\n41\nnamed' 1
run_case payload_enums payload_enums/main.vx $'payload\n42\n3\n4'
run_case payload_enums_gc_stress payload_enums/main.vx $'payload\n42\n3\n4' 1
run_case payload_patterns payload_patterns.vx $'7\n11\n0\n1\n2\n5'
run_case payload_patterns_gc_stress payload_patterns.vx $'7\n11\n0\n1\n2\n5' 1
run_case tuple_bindings tuple_bindings.vx $'30\n10'
run_case tuple_bindings_gc_stress tuple_bindings.vx $'30\n10' 1
run_case expression_matches expression_matches/main.vx $'payload\n42'
run_case expression_matches_gc_stress expression_matches/main.vx $'payload\n42' 1
run_case match_guards match_guards/main.vx $'7\n0\n-1\n9\n8\n-8\n0\n-1\n-2'
run_case match_guards_gc_stress match_guards/main.vx $'7\n0\n-1\n9\n8\n-8\n0\n-1\n-2' 1
run_case match_guard_hir match_guard_hir.vx $'42\n7\n0'
run_case match_guard_hir_gc_stress match_guard_hir.vx $'42\n7\n0' 1
run_case literal_matches literal_matches/main.vx $'statement true\nstatement false\nenabled\ndisabled\nnegative one\nanswer\nother\n15\n24'
run_case or_patterns or_patterns/main.vx $'1\n1\n2\n3\n3\n4\n17\n23\n0\n0\n17\n23\n0\nstatement guard\nfallback\nexpression guard\n9'
run_case or_patterns_gc_stress or_patterns/main.vx $'1\n1\n2\n3\n3\n4\n17\n23\n0\n0\n17\n23\n0\nstatement guard\nfallback\nexpression guard\n9' 1
run_case tuple_constructor_matrix tuple_constructor_matrix.vx $'2\n3\n4'
run_case tuple_constructor_matrix_gc_stress tuple_constructor_matrix.vx $'2\n3\n4' 1
run_case nested_tuple_patterns nested_tuple_patterns.vx $'3\n5\n1'
run_case nested_tuple_patterns_gc_stress nested_tuple_patterns.vx $'3\n5\n1' 1
run_case nested_enum_patterns nested_enum_patterns.vx $'3\n42'
run_case nested_enum_patterns_gc_stress nested_enum_patterns.vx $'3\n42' 1
run_case nested_or_bindings nested_or_bindings.vx $'42\n7'
run_case nested_or_bindings_gc_stress nested_or_bindings.vx $'42\n7' 1
run_case nested_or_struct_fields nested_or_struct_fields.vx '42'
run_case nested_or_struct_fields_gc_stress nested_or_struct_fields.vx '42' 1
run_case struct_field_literal_patterns struct_field_literal_patterns.vx $'42\n0\n7'
run_case struct_field_literal_patterns_gc_stress struct_field_literal_patterns.vx $'42\n0\n7' 1
run_case nested_enum_struct_gc nested_enum_struct_gc.vx $'first-42\nsecond-43'
run_case nested_enum_struct_gc_stress nested_enum_struct_gc.vx $'first-42\nsecond-43' 1
run_case if_expressions if_expressions/main.vx $'42\n41\nnegative\nzero\npositive\n6\n8\n42'
run_case if_expressions_gc_stress if_expressions/main.vx $'42\n41\nnegative\nzero\npositive\n6\n8\n42' 1
run_case imported_enums imported_enums/main.vx $'2\n7'
run_case references references/main.vx $'42\n42\n42\n31\n42\n42\n42'
run_case references_gc_stress references/main.vx $'42\n42\n42\n31\n42\n42\n42' 1
run_case reference_mutation reference_mutation.vx $'42\n43'
run_case reference_mutation_gc_stress reference_mutation.vx $'42\n43' 1
run_case shared_mutable_aliases shared_mutable_aliases.vx $'5'
run_case shared_mutable_aliases_gc_stress shared_mutable_aliases.vx $'5' 1
run_case field_references field_references/main.vx $'42\n7'
run_case field_references_gc_stress field_references/main.vx $'42\n7' 1
run_case slices slices.vx '20'
run_case slices_gc_stress slices_gc.vx '42' 1
run_case slice_ranges slice_ranges.vx $'20\n30\n20\n30\n40'
run_case slices_mut slices_mut.vx $'8\n25\n40\n42\n8'
run_case slices_mut_gc_stress slices_mut.vx $'8\n25\n40\n42\n8' 1
run_panic slice_store_oob slice_store_oob.vx
run_panic slice_store_oob_release slice_store_oob.vx release
run_panic slice_store_negative slice_store_negative.vx
run_panic slices_oob slices_oob.vx
run_panic slices_negative slices_negative.vx
run_panic slice_range_oob slice_range_oob.vx
run_panic slice_range_oob_release slice_range_oob.vx release
run_panic slice_range_reversed slice_range_reversed.vx
run_panic slice_range_negative slice_range_negative.vx
run_case bitwise bitwise.vx $'8\n14\n6\n-1\n8\n-4\n64\n6'
run_case type_aliases type_aliases.vx "42"
run_case integer128_print integer128_print.vx $'-170141183460469231731687303715884105728\n170141183460469231731687303715884105727\n340282366920938463463374607431768211455'
run_case_stdin io_read_some io_read_some.vx 'xy' $'2\n120\n121'
run_case_stdin io_read_some_eof io_read_some.vx '' '0'
run_case crypto_random_bytes crypto_random_bytes.vx 'random ok'
run_case crypto_random_bytes_gc_stress crypto_random_bytes.vx 'random ok' 1

fs_binary="$tmp/fs_read_file"$'\377'".bin"
fs_over="$tmp/fs_read_file_over.bin"
fs_missing="$tmp/fs_read_file_missing.bin"
fs_empty="$tmp/fs_read_file_empty.bin"
fs_zero_nonempty="$tmp/fs_read_file_zero_nonempty.bin"
printf '\377\000A\200' > "$fs_binary"
printf '\377\000A\200x' > "$fs_over"
: > "$fs_empty"
printf '\000' > "$fs_zero_nonempty"
run_case_with_args fs_read_file fs_read_file.vx $'read 65\n255\n0\n65\n128' 0 "x$fs_binary"
run_case_with_args fs_read_file_gc_stress fs_read_file.vx $'read 65\n255\n0\n65\n128' 1 "x$fs_binary"
run_case_with_args fs_read_file_over_limit fs_read_file.vx '27' 0 "x$fs_over"
run_case_with_args fs_read_file_missing fs_read_file.vx '2' 0 "x$fs_missing"
run_case_with_args fs_read_file_empty_zero_limit fs_read_file_zero_limit.vx 'empty file' 0 "x$fs_empty"
run_case_with_args fs_read_file_nonempty_zero_limit fs_read_file_zero_limit.vx '27' 0 "x$fs_zero_nonempty"
run_case_with_args_release fs_read_file_release fs_read_file.vx $'read 65\n255\n0\n65\n128' 0 "x$fs_binary"
run_case_with_args_release fs_read_file_release_gc_stress fs_read_file.vx $'read 65\n255\n0\n65\n128' 1 "x$fs_binary"
run_case_with_args_release fs_read_file_over_limit_release fs_read_file.vx '27' 0 "x$fs_over"

fs_write_expected="$tmp/fs_write_expected.bin"
fs_write_replace="$tmp/fs_write_replace.bin"
fs_write_create="$tmp/fs_write_created.bin"
fs_write_symlink_target="$tmp/fs_write_symlink_target.bin"
fs_write_symlink="$tmp/fs_write_symlink.bin"
printf '\377\000A\200' > "$fs_write_expected"
printf 'old, longer contents' > "$fs_write_replace"
run_case_with_args fs_write_file_replace fs_write_file.vx 'write ok' 0 "x$fs_write_replace"
cmp "$fs_write_expected" "$fs_write_replace"
run_case_with_args fs_write_file_gc_stress fs_write_file.vx 'write ok' 1 "x$fs_write_replace"
cmp "$fs_write_expected" "$fs_write_replace"
run_case_with_args_release fs_write_file_release fs_write_file.vx 'write ok' 0 "x$fs_write_replace"
cmp "$fs_write_expected" "$fs_write_replace"
rm -f "$fs_write_create"
run_case_with_args fs_write_file_create fs_write_file.vx 'write ok' 0 "x$fs_write_create"
cmp "$fs_write_expected" "$fs_write_create"
run_case_with_args fs_write_file_missing_parent fs_write_file.vx '2' 0 "x$tmp/fs_write_missing_parent/file.bin"
printf 'symlink target before write' > "$fs_write_symlink_target"
ln -s "$fs_write_symlink_target" "$fs_write_symlink"
run_case_with_args fs_write_file_symlink fs_write_file.vx 'write ok' 0 "x$fs_write_symlink"
cmp "$fs_write_expected" "$fs_write_symlink_target"

fs_remove_file="$tmp/fs_remove_file.bin"
fs_remove_symlink_target="$tmp/fs_remove_symlink_target.bin"
fs_remove_symlink="$tmp/fs_remove_symlink.bin"
printf 'remove target remains' > "$fs_remove_symlink_target"
printf 'remove me' > "$fs_remove_file"
run_case_with_args fs_remove_file_success fs_remove_file.vx 'removed' 0 "x$fs_remove_file"
[[ ! -e "$fs_remove_file" ]]
printf 'remove me' > "$fs_remove_file"
run_case_with_args fs_remove_file_gc_stress fs_remove_file.vx 'removed' 1 "x$fs_remove_file"
[[ ! -e "$fs_remove_file" ]]
ln -s "$fs_remove_symlink_target" "$fs_remove_symlink"
run_case_with_args fs_remove_file_symlink fs_remove_file.vx 'removed' 0 "x$fs_remove_symlink"
[[ ! -e "$fs_remove_symlink" ]]
[[ -f "$fs_remove_symlink_target" ]]
[[ "$(cat "$fs_remove_symlink_target")" == 'remove target remains' ]]
mkdir "$tmp/fs_remove_directory"
run_case_with_args fs_remove_file_directory fs_remove_file.vx '21' 0 "x$tmp/fs_remove_directory"
run_case_with_args fs_remove_file_missing fs_remove_file.vx '2' 0 "x$tmp/fs_remove_missing"

run_panic i32_overflow_debug i32_overflow.vx debug
run_panic i32_overflow_release i32_overflow.vx release
for fixture in array_oob array_negative_index array_store_oob shift_negative shift_out_of_range float_cast_overflow float_cast_nan float_cast_negative_unsigned integer_cast_overflow integer_cast_negative_unsigned integer_cast_unsigned_signed; do
  run_panic "$fixture" "$fixture.vx"
done
run_silent_panic array_store_order array_store_order.vx
run_silent_panic slice_store_order slice_store_order.vx
run_exit main_exit main_exit.vx 7
run_case main_result_ok main_result_ok.vx ""
run_entry_error main_result_string_error main_result_string_error.vx 'vex: disk unavailable'
run_entry_error main_result_custom_error main_result_custom_error.vx 'vex: operation failed: disk unavailable' 1

if [[ "$ran" == "0" ]]; then
  printf 'no runtime tests matched filter %q\n' "$filter" >&2
  exit 1
fi
printf 'passed %d runtime tests\n' "$ran"
