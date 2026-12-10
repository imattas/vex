package llvm

import (
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"vex/compiler/lexer"
	"vex/compiler/linker"
	"vex/compiler/lower"
	"vex/compiler/mir"
	"vex/compiler/parser"
	"vex/compiler/sema"
	"vex/compiler/source"
)

func TestEmitCheckedArithmeticAndCFG(t *testing.T) {
	m := &mir.Module{Functions: []mir.Function{{
		Name: "main", Result: "i32",
		Blocks: []mir.Block{
			{ID: 0, Instructions: []mir.Instruction{
				{Dest: 0, Op: mir.OpConst, Type: "i32", Text: "2"},
				{Dest: 1, Op: mir.OpConst, Type: "i32", Text: "3"},
				{Dest: 2, Op: mir.OpBinary, Type: "i32", Left: 0, Right: 1, Text: "+"},
				{Dest: 3, Op: mir.OpConst, Type: "i32", Text: "5"},
				{Dest: 4, Op: mir.OpBinary, Type: "bool", Left: 2, Right: 3, Text: "=="},
			}, Terminator: mir.Terminator{Op: mir.TermCondBranch, Value: 4, Then: 1, Else: 2}},
			{ID: 1, Instructions: []mir.Instruction{{Dest: 5, Op: mir.OpConst, Type: "i32", Text: "0"}}, Terminator: mir.Terminator{Op: mir.TermReturn, Value: 5}},
			{ID: 2, Instructions: []mir.Instruction{{Dest: 6, Op: mir.OpConst, Type: "i32", Text: "1"}}, Terminator: mir.Terminator{Op: mir.TermReturn, Value: 6}},
		},
	}}}
	ir, ds := Emit(m)
	if len(ds) != 0 {
		t.Fatalf("Emit diagnostics: %+v", ds)
	}
	s := string(ir)
	for _, want := range []string{"target triple = \"x86_64-unknown-linux-gnu\"", "@llvm.sadd.with.overflow.i32", "call void @vexrt_panic(i32 1)", "call void @vexrt_init(i32 13)", "call void @vexrt_os_set_arguments(i32 %argc, ptr %argv)", "define i32 @main(i32 %argc, ptr %argv)"} {
		if !strings.Contains(s, want) {
			t.Errorf("IR missing %q:\n%s", want, s)
		}
	}
}

func TestEmitIntegerDivisionGuardsBeforeLLVMOperations(t *testing.T) {
	src := []byte(`module integer_division_guards
fn signed_divide(a: i8, b: i8) -> i8 { return a / b }
fn signed_remainder(a: i8, b: i8) -> i8 { return a % b }
fn unsigned_divide(a: u32, b: u32) -> u32 { return a / b }
fn unsigned_remainder(a: u32, b: u32) -> u32 { return a % b }
fn wide_divide(a: i128, b: i128) -> i128 { return a / b }
`)
	tokens, lexDiagnostics := lexer.Lex(source.New("integer-division-guards.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semaDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, typed)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("lowering diagnostics: %+v", lowerDiagnostics)
	}
	ir, emitDiagnostics := Emit(module)
	if len(emitDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", emitDiagnostics)
	}
	text := string(ir)
	for _, operation := range []string{"sdiv i8", "srem i8", "udiv i32", "urem i32", "sdiv i128"} {
		index := strings.Index(text, operation)
		if index < 0 {
			t.Errorf("IR missing %q:\n%s", operation, text)
			continue
		}
		functionStart := strings.LastIndex(text[:index], "define ")
		if functionStart < 0 {
			t.Fatalf("cannot locate function for %q", operation)
		}
		functionEnd := strings.Index(text[index:], "}\n")
		if functionEnd < 0 {
			t.Fatalf("cannot locate end of function for %q", operation)
		}
		function := text[functionStart : index+functionEnd]
		if !strings.Contains(function, "icmp eq ") || !strings.Contains(function, "@vexrt_panic(i32 1)") {
			t.Errorf("%q has no explicit divisor safety guard:\n%s", operation, function)
		}
		operationIndex := strings.Index(function, operation)
		zeroGuard := strings.Index(function, "icmp eq ")
		trap := strings.Index(function, "@vexrt_panic(i32 1)")
		if zeroGuard < 0 || trap < zeroGuard || operationIndex < trap || !strings.Contains(function[:operationIndex], "unreachable") {
			t.Errorf("%q operation is not preceded by divisor guards and terminating trap blocks:\n%s", operation, function)
		}
		if strings.HasPrefix(operation, "sdiv") || strings.HasPrefix(operation, "srem") {
			if !strings.Contains(function, " -128") && !strings.Contains(function, "-170141183460469231731687303715884105728") {
				t.Errorf("%q has no signed minimum overflow guard:\n%s", operation, function)
			}
		}
	}
}

func TestEmitTextByteLengthLoadsUtf8ByteCount(t *testing.T) {
	src := []byte(`module text_byte_length
import "std/text"
fn main() -> i32 { return 0 }
fn size(value: str) -> u64 { return text.byte_length(value) }
`)
	tokens, lexDiagnostics := lexer.Lex(source.New("text-byte-length.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, typed)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("lower diagnostics: %+v", lowerDiagnostics)
	}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "extractvalue { ptr, i64 } %") {
		t.Fatalf("LLVM IR did not extract the UTF-8 byte length from str:\n%s", ir)
	}
}

func TestEmitIEEEFloatComparisonPredicates(t *testing.T) {
	src := []byte(`module float_comparison_predicates
fn main() -> i32 { return 0 }
fn equal(a: f64, b: f64) -> bool { return a == b }
fn unequal(a: f64, b: f64) -> bool { return a != b }
fn less(a: f64, b: f64) -> bool { return a < b }
fn less_equal(a: f64, b: f64) -> bool { return a <= b }
fn greater(a: f64, b: f64) -> bool { return a > b }
fn greater_equal(a: f64, b: f64) -> bool { return a >= b }
`)
	tokens, lexDiagnostics := lexer.Lex(source.New("float-comparison-predicates.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semaDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, typed)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("lowering diagnostics: %+v", lowerDiagnostics)
	}
	ir, emitDiagnostics := Emit(module)
	if len(emitDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", emitDiagnostics)
	}
	text := string(ir)
	for _, predicate := range []string{"fcmp oeq double", "xor i1 %v4, true", "fcmp olt double", "fcmp ole double", "fcmp ogt double", "fcmp oge double"} {
		if !strings.Contains(text, predicate) {
			t.Errorf("LLVM IR missing IEEE predicate %q:\n%s", predicate, text)
		}
	}
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang is unavailable; optimized float predicate validation skipped")
	}
	dir := t.TempDir()
	inputPath := filepath.Join(dir, "float-comparisons.ll")
	outputPath := filepath.Join(dir, "float-comparisons-o2.ll")
	if err := os.WriteFile(inputPath, ir, 0600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(clang, "--target=x86_64-unknown-linux-gnu", "-x", "ir", "-S", "-emit-llvm", "-O2", inputPath, "-o", outputPath)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("clang optimized float IR: %v\n%s", err, output)
	}
	optimized, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	optimizedText := strings.ReplaceAll(string(optimized), "\r\n", "\n")
	for _, predicate := range []string{"fcmp oeq double", "fcmp une double", "fcmp olt double", "fcmp ole double", "fcmp ogt double", "fcmp oge double"} {
		if !strings.Contains(optimizedText, predicate) {
			t.Errorf("optimized LLVM IR missing IEEE predicate %q:\n%s", predicate, optimizedText)
		}
	}
}

func TestOptimizedLLVMRetainsIntegerDivisionSafetyGuards(t *testing.T) {
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang is unavailable; optimized LLVM validation skipped")
	}
	src := []byte(`module optimized_division_guards
fn signed_divide(a: i8, b: i8) -> i8 { return a / b }
fn signed_remainder(a: i8, b: i8) -> i8 { return a % b }
fn unsigned_divide(a: u32, b: u32) -> u32 { return a / b }
fn unsigned_remainder(a: u32, b: u32) -> u32 { return a % b }
fn wide_divide(a: i128, b: i128) -> i128 { return a / b }
`)
	tokens, lexDiagnostics := lexer.Lex(source.New("optimized-division-guards.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semaDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, typed)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("lowering diagnostics: %+v", lowerDiagnostics)
	}
	ir, emitDiagnostics := Emit(module)
	if len(emitDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", emitDiagnostics)
	}
	dir := t.TempDir()
	inputPath := filepath.Join(dir, "division.ll")
	outputPath := filepath.Join(dir, "division-o2.ll")
	if err := os.WriteFile(inputPath, ir, 0600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(clang, "--target=x86_64-unknown-linux-gnu", "-x", "ir", "-S", "-emit-llvm", "-O2", inputPath, "-o", outputPath)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("clang optimized IR: %v\n%s", err, output)
	}
	optimized, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(optimized), "\r\n", "\n")
	for _, operation := range []string{"sdiv i8", "srem i8", "udiv i32", "urem i32", "sdiv i128"} {
		index := strings.Index(text, operation)
		if index < 0 {
			t.Errorf("optimized IR missing %q:\n%s", operation, text)
			continue
		}
		functionStart := strings.LastIndex(text[:index], "define ")
		functionEnd := strings.Index(text[index:], "}\n")
		if functionStart < 0 || functionEnd < 0 {
			t.Errorf("cannot identify optimized function for %q", operation)
			continue
		}
		function := text[functionStart : index+functionEnd]
		if !strings.Contains(function, "icmp eq ") || !strings.Contains(function, "@vexrt_panic(i32 1)") || !strings.Contains(function, "unreachable") {
			t.Errorf("optimized %q lost its safety guard/trap path:\n%s", operation, function)
		}
		if strings.HasPrefix(operation, "sdiv") || strings.HasPrefix(operation, "srem") {
			if !strings.Contains(function, " -128") && !strings.Contains(function, "-170141183460469231731687303715884105728") {
				t.Errorf("optimized %q lost signed minimum overflow guard:\n%s", operation, function)
			}
		}
	}
}

func TestEmitFiniteFloatUnderflowAsRoundedConstants(t *testing.T) {
	file := source.New("float-underflow.vx", []byte("module float_underflow\nfn tiny64() -> f64 { return 1e-999 }\nfn tiny32() -> f32 { return 1e-999f32 }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, emitDiagnostics := Emit(module)
	if len(emitDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", emitDiagnostics)
	}
	if !strings.Contains(string(ir), "double 0.0") || !strings.Contains(string(ir), "float 0.0") {
		t.Fatalf("underflowing float constants were not rounded to finite zero:\n%s", ir)
	}
}

func TestEmitUnaryBitwiseComplement(t *testing.T) {
	file := source.New("bitwise-not.vx", []byte("module bitwise_not\nfn invert(value: i32) -> i32 { return ~value }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semaDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, typed)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("lowering diagnostics: %+v", lowerDiagnostics)
	}
	ir, emitDiagnostics := Emit(module)
	if len(emitDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", emitDiagnostics)
	}
	if !strings.Contains(string(ir), "xor i32") || !strings.Contains(string(ir), ", -1") {
		t.Fatalf("LLVM IR did not emit integer complement as xor with all-one bits:\n%s", ir)
	}
}

func TestEmitNeverFunctionAndCallAsNoreturn(t *testing.T) {
	file := source.New("never.vx", []byte(`module test
fn stop() -> never { loop {} }
fn invoke<T>(function: fn() -> T) -> T { return function() }
fn run() { stop() }
fn divergingReturn() -> i32 { return stop() }
fn divergingInitializer() -> i32 { let value: i32 = stop() }
fn take(value: i32) -> i32 { return value }
fn divergingArgument() -> i32 { return take(stop()) }
fn divergingBinary() -> i32 { return stop() + 1 }
fn choose(flag: bool) -> i32 { return if flag { stop() } else { 3 } }
fn chooseMatch(flag: bool) -> i32 { return match flag { true => stop(), false => 4 } }
fn divergingArray() -> [2]i32 { return [stop(), 5] }
struct Box { value: i32 }
enum Choice { Empty, Data(i32) }
fn divergingStruct() -> Box { return Box { value: stop() } }
fn divergingEnum() -> Choice { return Choice.Data(stop()) }
fn divergingCallCallee() -> i32 { return stop()() }
fn divergingCondition() -> i32 { if stop() { return 1 } else { return 2 } }
fn divergingMatchScrutinee() -> i32 { return match stop() { true => 1, false => 2 } }
fn divergingLoopCondition() -> i32 { while stop() {} }
fn divergingRangeBound() -> i32 { for item in 0..stop() {} }
fn divergingIterable() -> i32 { for item in stop() {} }
fn closureNever() -> i32 {
    let terminate: fn() -> never = fn() -> never { loop {} }
    return terminate()
}
fn genericNever() -> i32 { return invoke::<never>(fn() -> never { loop {} }) }
`))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", diagnostics)
	}
	text := string(ir)
	for _, want := range []string{"define void @vex.stop(ptr %closure.env) noreturn", "call void @vex.stop(ptr null)", "unreachable"} {
		if !strings.Contains(text, want) {
			t.Errorf("LLVM IR missing %q:\n%s", want, text)
		}
	}
	if count := strings.Count(text, " noreturn"); count < 5 {
		t.Fatalf("expected noreturn annotations for named, closure and generic-specialized functions; found %d:\n%s", count, text)
	}
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang is unavailable; LLVM parser validation skipped")
	}
	dir := t.TempDir()
	inputPath := filepath.Join(dir, "never.ll")
	objectPath := filepath.Join(dir, "never.o")
	if err := os.WriteFile(inputPath, ir, 0600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(clang, "-x", "ir", "-c", inputPath, "-o", objectPath)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("clang rejected emitted never LLVM IR: %v\n%s", err, output)
	}
}

func TestEmitPrimitiveStringInterpolationCalls(t *testing.T) {
	src := []byte("module test\nfn main() -> i32 { let value = f\"n={42}, ok={true}\"; return 0 }\n")
	tokens, lexDiagnostics := lexer.Lex(source.New("test.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	parsed, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(parsed)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(parsed, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("lower diagnostics: %+v", lowerDiagnostics)
	}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("emit diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"@vexrt_string_format_i128(i128", "@vexrt_string_format_bool(i8", "@vexrt_string_concat(ptr"} {
		if !strings.Contains(string(ir), want) {
			t.Errorf("IR missing %q:\n%s", want, ir)
		}
	}
	if !strings.Contains(string(ir), "zext i1 ") {
		t.Errorf("boolean interpolation must widen i1 to the runtime ABI's i8:\n%s", ir)
	}
}

func TestEmitCustomDisplayInterpolationUsesDirectCallAndRootsReceiver(t *testing.T) {
	src := []byte(`module display
interface Display { fn display(self: ref Self) -> str }
struct Point { x: i32 }
impl Point { fn display(self: ref Point) -> str { return "point" } }
fn render(point: Point) -> str { return f"value={point}" }
`)
	tokens, lexDiagnostics := lexer.Lex(source.New("display.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	parsed, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(parsed)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(parsed, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("lower diagnostics: %+v", lowerDiagnostics)
	}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("emit diagnostics: %+v", diagnostics)
	}
	text := string(ir)
	for _, want := range []string{
		"define { ptr, i64 } @vex.__vex_method_5_Point_7_display(ptr %closure.env, ptr %arg0)",
		"call { ptr, i64 } @vex.__vex_method_5_Point_7_display(ptr null, ptr ",
		"call void @vexrt_root_push(ptr ",
		"call void @vexrt_root_pop(ptr ",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("custom Display LLVM IR missing %q:\n%s", want, text)
		}
	}
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang is unavailable; LLVM parser validation skipped")
	}
	dir := t.TempDir()
	inputPath := filepath.Join(dir, "display.ll")
	objectPath := filepath.Join(dir, "display.o")
	if err := os.WriteFile(inputPath, ir, 0600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(clang, "-x", "ir", "-c", inputPath, "-o", objectPath)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("clang rejected custom Display LLVM IR: %v\n%s", err, output)
	}
}

func TestEmitStdTestingAssertBranchAndFailureCall(t *testing.T) {
	src := []byte("module test\nimport \"std/testing\" as check\nfn main() { check.assert(1 < 2) }\n")
	tokens, lexDiagnostics := lexer.Lex(source.New("assert.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	parsed, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(parsed)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(parsed, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", diagnostics)
	}
	text := string(ir)
	for _, want := range []string{"declare void @vexrt_assert_fail() noreturn", "br i1", "call void @vexrt_assert_fail()", "unreachable"} {
		if !strings.Contains(text, want) {
			t.Errorf("assertion IR missing %q:\n%s", want, text)
		}
	}
}

func TestEmitStdTimeCallsToRuntimeClocks(t *testing.T) {
	src := []byte("module main\nimport \"std/time\"\nfn monotonic() -> i64 { return time.monotonic_ns() }\nfn wall() -> i64 { return time.wall_time_ns() }\n")
	tokens, lexDiagnostics := lexer.Lex(source.New("time.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	parsed, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(parsed)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(parsed, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, llvmDiagnostics := Emit(module)
	if len(llvmDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", llvmDiagnostics)
	}
	text := string(ir)
	for _, want := range []string{
		"declare i64 @vexrt_time_monotonic_ns()",
		"declare i64 @vexrt_time_wall_ns()",
		"call i64 @vexrt_time_monotonic_ns()",
		"call i64 @vexrt_time_wall_ns()",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("std.time LLVM IR missing %q:\n%s", want, text)
		}
	}
}

func TestEmitStdTimeSleepAsTypedResult(t *testing.T) {
	src := []byte("module main\nimport \"std/time\"\nfn sleep_once() -> Result<void, i32> { return time.sleep_ns(1000000u64) }\n")
	tokens, lexDiagnostics := lexer.Lex(source.New("time-sleep.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	parsed, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(parsed)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(parsed, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, llvmDiagnostics := Emit(module)
	if len(llvmDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", llvmDiagnostics)
	}
	text := string(ir)
	for _, want := range []string{
		"declare i32 @vexrt_time_sleep_ns(i64)",
		"call i32 @vexrt_time_sleep_ns(i64 1000000)",
		"icmp eq i32",
		"insertvalue %vex.enum.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("std.time sleep LLVM IR missing %q:\n%s", want, text)
		}
	}
}

func TestEmitStdIOReadSomeAsTypedResult(t *testing.T) {
	src := []byte(`module main
import "std/io" as input
fn read_into(buffer: []mut byte) -> Result<u64, i32> { return input.read_some(buffer) }
`)
	tokens, lexDiagnostics := lexer.Lex(source.New("io-read-some.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	parsed, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(parsed)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(parsed, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, llvmDiagnostics := Emit(module)
	if len(llvmDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", llvmDiagnostics)
	}
	text := string(ir)
	for _, want := range []string{
		"declare i64 @vexrt_io_read_some(ptr, i64)",
		"call i64 @vexrt_io_read_some(ptr",
		"icmp sge i64",
		"insertvalue %vex.enum.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("std.io read_some LLVM IR missing %q:\n%s", want, text)
		}
	}
}

func TestEmitStdIOWriteAllAsTypedResult(t *testing.T) {
	src := []byte(`module main
import "std/io" as output
fn write(message: str) -> Result<void, i32> { return output.write_all(message) }
fn write_and_keep_result(message: str) { let result = output.write_all(message) }
`)
	tokens, lexDiagnostics := lexer.Lex(source.New("io-write-all.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	parsed, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(parsed)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(parsed, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, llvmDiagnostics := Emit(module)
	if len(llvmDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", llvmDiagnostics)
	}
	text := string(ir)
	for _, want := range []string{
		"declare i32 @vexrt_io_write_all(ptr, i64)",
		"call i32 @vexrt_io_write_all(ptr",
		"icmp eq i32",
		"insertvalue %vex.enum.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("std.io write_all LLVM IR missing %q:\n%s", want, text)
		}
	}
}

func TestEmitStdIOWriteAllBytesUsesExplicitSliceBounds(t *testing.T) {
	src := []byte(`module main
import "std/io" as output
fn write(bytes: []byte) -> Result<void, i32> { return output.write_all_bytes(bytes) }
`)
	tokens, lexDiagnostics := lexer.Lex(source.New("io-write-all-bytes.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	parsed, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(parsed)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(parsed, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, llvmDiagnostics := Emit(module)
	if len(llvmDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", llvmDiagnostics)
	}
	text := string(ir)
	for _, want := range []string{
		"extractvalue { ptr, i64, i64 }",
		"getelementptr i8, ptr",
		"call i32 @vexrt_io_write_all(ptr",
		"insertvalue %vex.enum.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("std.io write_all_bytes LLVM IR missing %q:\n%s", want, text)
		}
	}
}

func TestEmitStdIOWriteAllStderrAsTypedResult(t *testing.T) {
	src := []byte(`module main
import "std/io" as output
fn write(message: str) -> Result<void, i32> { return output.write_all_stderr(message) }
`)
	tokens, lexDiagnostics := lexer.Lex(source.New("io-write-all-stderr.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	parsed, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(parsed)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(parsed, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, llvmDiagnostics := Emit(module)
	if len(llvmDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", llvmDiagnostics)
	}
	text := string(ir)
	for _, want := range []string{
		"declare i32 @vexrt_io_write_all_stderr(ptr, i64)",
		"call i32 @vexrt_io_write_all_stderr(ptr",
		"icmp eq i32",
		"insertvalue %vex.enum.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("std.io write_all_stderr LLVM IR missing %q:\n%s", want, text)
		}
	}
}

func TestEmitStdOSArgumentByteViews(t *testing.T) {
	src := []byte(`module main
import "std/os" as process
fn count() -> u64 { return process.argument_count() }
fn get(index: u64) -> Option<[]byte> { return process.argument(index) }
fn env(name: []byte) -> Option<[]byte> { return process.environment(name) }
`)
	tokens, lexDiagnostics := lexer.Lex(source.New("os-arguments.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	parsed, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(parsed)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(parsed, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, llvmDiagnostics := Emit(module)
	if len(llvmDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", llvmDiagnostics)
	}
	text := string(ir)
	for _, want := range []string{
		"declare i64 @vexrt_os_argument_count()",
		"declare i32 @vexrt_os_argument(i64, ptr)",
		"call i64 @vexrt_os_argument_count()",
		"call i32 @vexrt_os_argument(i64",
		"declare i32 @vexrt_os_environment(ptr, i64, i64, ptr)",
		"call i32 @vexrt_os_environment(ptr",
		"insertvalue { ptr, i64, i64 } poison",
		"select i1",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("std.os argument LLVM IR missing %q:\n%s", want, text)
		}
	}
}

func TestEmitStdFSReadFileAsTypedResult(t *testing.T) {
	file := source.New("fs-read-file.vx", []byte(`module fs_read_file
import "std/fs" as filesystem
fn read(path: []byte, limit: u64) -> Result<[]byte, i32> { return filesystem.read_file(path, limit) }
`))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, emitDiagnostics := Emit(module)
	if len(emitDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", emitDiagnostics)
	}
	text := string(ir)
	for _, want := range []string{
		"declare i32 @vexrt_fs_read_file(ptr, i64, i64, i64, ptr)",
		"call i32 @vexrt_fs_read_file(ptr",
		"insertvalue { ptr, i64, i64 }",
		"type { i32, { { ptr, i64, i64 } }, { i32 } }",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("std.fs.read_file LLVM IR missing %q:\n%s", want, text)
		}
	}
}

func TestEmitStdFSWriteFileAsTypedResult(t *testing.T) {
	file := source.New("fs-write-file.vx", []byte(`module fs_write_file
import "std/fs" as filesystem
fn write(path: []byte, data: []byte) -> Result<void, i32> { return filesystem.write_file(path, data) }
`))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, emitDiagnostics := Emit(module)
	if len(emitDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", emitDiagnostics)
	}
	text := string(ir)
	for _, want := range []string{
		"declare i32 @vexrt_fs_write_file(ptr, i64, i64, ptr, i64, i64)",
		"call i32 @vexrt_fs_write_file(ptr",
		"icmp eq i32",
		"insertvalue %vex.enum.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("std.fs.write_file LLVM IR missing %q:\n%s", want, text)
		}
	}
}

func TestEmitStdFSRemoveFileAsTypedResult(t *testing.T) {
	file := source.New("fs-remove-file.vx", []byte(`module fs_remove_file
import "std/fs" as filesystem
fn remove(path: []byte) -> Result<void, i32> { return filesystem.remove_file(path) }
`))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, emitDiagnostics := Emit(module)
	if len(emitDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", emitDiagnostics)
	}
	text := string(ir)
	for _, want := range []string{
		"declare i32 @vexrt_fs_remove_file(ptr, i64, i64)",
		"call i32 @vexrt_fs_remove_file(ptr",
		"icmp eq i32",
		"insertvalue %vex.enum.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("std.fs.remove_file LLVM IR missing %q:\n%s", want, text)
		}
	}
}

func TestEmitStdCryptoRandomBytesAsTypedResult(t *testing.T) {
	src := []byte(`module main
import "std/crypto" as secure
fn fill(buffer: []mut byte) -> Result<void, i32> { return secure.random_bytes(buffer) }
`)
	tokens, lexDiagnostics := lexer.Lex(source.New("crypto-random-bytes.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	parsed, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(parsed)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(parsed, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, llvmDiagnostics := Emit(module)
	if len(llvmDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", llvmDiagnostics)
	}
	text := string(ir)
	for _, want := range []string{
		"declare i32 @vexrt_crypto_random_bytes(ptr, i64)",
		"call i32 @vexrt_crypto_random_bytes(ptr",
		"icmp eq i32",
		"insertvalue %vex.enum.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("std.crypto random_bytes LLVM IR missing %q:\n%s", want, text)
		}
	}
}

func TestEmitStdTimeDurationCheckedArithmeticAndSleep(t *testing.T) {
	src := []byte(`module main
import "std/time" as clock
fn make(ns: u64) -> clock.Duration { return clock.duration_ns(ns) }
fn nanos(value: clock.Duration) -> u64 { return clock.duration_as_ns(value) }
fn add(a: clock.Duration, b: clock.Duration) -> Option<clock.Duration> { return clock.duration_add(a, b) }
fn subtract(a: clock.Duration, b: clock.Duration) -> Option<clock.Duration> { return clock.duration_sub(a, b) }
fn pause(value: clock.Duration) -> Result<void, i32> { return clock.sleep(value) }
`)
	tokens, lexDiagnostics := lexer.Lex(source.New("time-duration.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	parsed, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(parsed)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(parsed, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, llvmDiagnostics := Emit(module)
	if len(llvmDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", llvmDiagnostics)
	}
	text := string(ir)
	for _, want := range []string{
		"call { i64, i1 } @llvm.uadd.with.overflow.i64",
		"call { i64, i1 } @llvm.usub.with.overflow.i64",
		"call i32 @vexrt_time_sleep_ns(i64",
		"insertvalue %vex.enum.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("std.time Duration LLVM IR missing %q:\n%s", want, text)
		}
	}
}

func TestEmitStdMathWrappingCheckedAndSaturatingIntegerOps(t *testing.T) {
	src := []byte(`module test
import "std/math" as numeric
fn wrap(a: i8, b: i8) -> i8 { return numeric.wrapping_add(a, b) }
fn checked(a: i32, b: i32) -> Option<i32> { return numeric.checked_add(a, b) }
fn sat_add(a: i8, b: i8) -> i8 { return numeric.saturating_add(a, b) }
fn sat_sub(a: i8, b: i8) -> i8 { return numeric.saturating_sub(a, b) }
fn sat_mul(a: i8, b: i8) -> i8 { return numeric.saturating_mul(a, b) }
`)
	tokens, lexDiagnostics := lexer.Lex(source.New("math.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	parsed, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(parsed)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(parsed, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", diagnostics)
	}
	text := string(ir)
	for _, want := range []string{
		" = add i8 ", "@llvm.sadd.with.overflow.i32", "insertvalue %vex.enum.",
		"select i1", "icmp slt i8", "xor i1",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("std.math LLVM IR missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "@math.") {
		t.Errorf("std.math intrinsic unexpectedly emitted a runtime function call:\n%s", text)
	}
}

func TestEmitCheckedCastRangeChecksAndOptionSelection(t *testing.T) {
	src := []byte(`module test
fn float_to_signed(value: f64) -> Option<i32> { return checked_cast::<i32>(value) }
fn signed_to_unsigned(value: i32) -> Option<u8> { return checked_cast::<u8>(value) }
fn unsigned_to_signed(value: u32) -> Option<i32> { return checked_cast::<i32>(value) }
fn integer_to_float(value: i32) -> Option<f32> { return checked_cast::<f32>(value) }
`)
	tokens, lexDiagnostics := lexer.Lex(source.New("checked-cast.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	parsed, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(parsed)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(parsed, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", diagnostics)
	}
	text := string(ir)
	for _, want := range []string{"fcmp oge double", "fcmp olt double", "fptosi double", "select i1", "icmp slt i32"} {
		if !strings.Contains(text, want) {
			t.Errorf("checked cast IR missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "fptosi double %arg0 to i32") {
		t.Error("float conversion used the unchecked source instead of a validated safe operand")
	}
}

func TestEmitGenericStructLayoutsWithInjectiveNames(t *testing.T) {
	src := []byte(`module test
struct Box<T> { value: T }
struct Box_i32_ { value: i32 }
fn intBox() -> Box<i32> { return Box::<i32> { value: 42 } }
fn textBox() -> Box<str> { return Box::<str> { value: "ok" } }
fn plainBox() -> Box_i32_ { return Box_i32_ { value: 7 } }
`)
	tokens, lexDiagnostics := lexer.Lex(source.New("generic-struct.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	parsed, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(parsed)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(parsed, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", diagnostics)
	}
	text := string(ir)
	for _, want := range []string{"%vex.struct.generic." + hex.EncodeToString([]byte("Box<i32>")), "%vex.struct.generic." + hex.EncodeToString([]byte("Box<str>")), "%vex.struct.Box_i32_", "type { { ptr, i64 } }"} {
		if !strings.Contains(text, want) {
			t.Errorf("generic struct IR missing %q:\n%s", want, text)
		}
	}
}

func TestEmitFieldReferencesAsInteriorPointers(t *testing.T) {
	src := []byte(`module test
struct Box { value: i32 }
fn sink(value: ref i32) {}
fn run() { let box = Box { value: 7 }; let field = ref box.value; sink(field) }
`)
	tokens, lexDiagnostics := lexer.Lex(source.New("field-reference.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	parsed, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(parsed)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(parsed, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, llvmDiagnostics := Emit(module)
	if len(llvmDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", llvmDiagnostics)
	}
	text := string(ir)
	for _, want := range []string{"getelementptr inbounds %vex.struct.Box", "call void @vex.sink(ptr", "call void @vexrt_root_push"} {
		if !strings.Contains(text, want) {
			t.Errorf("field-reference IR missing %q:\n%s", want, text)
		}
	}
}

func TestEmitReturnedAndMutableFieldReferences(t *testing.T) {
	src := []byte(`module test
struct Box { value: i32 }
fn field(owner: ref mut Box) -> ref mut i32 { return ref mut owner.value }
fn update(owner: ref mut Box) { let value = ref mut owner.value; *value = 9 }
`)
	tokens, lexDiagnostics := lexer.Lex(source.New("field-reference-mutation.vx", src))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	parsed, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(parsed)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(parsed, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, llvmDiagnostics := Emit(module)
	if len(llvmDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", llvmDiagnostics)
	}
	text := string(ir)
	for _, want := range []string{"define ptr @vex.field(ptr", "ret ptr", "store i32 9, ptr"} {
		if !strings.Contains(text, want) {
			t.Errorf("field-reference mutation IR missing %q:\n%s", want, text)
		}
	}
}

func TestEmitRejectsInvalidMIR(t *testing.T) {
	ir, ds := Emit(&mir.Module{Functions: []mir.Function{{Name: "main", Result: "i32", Blocks: []mir.Block{{ID: 0, Terminator: mir.Terminator{Op: mir.TermReturn, Value: 99}}}}}})
	if len(ds) == 0 {
		t.Fatal("expected diagnostic for undefined value")
	}
	if len(ir) != 0 {
		t.Fatal("invalid MIR must not produce IR")
	}
}

func TestEmitEnforcesMIRDominanceVerification(t *testing.T) {
	module := &mir.Module{Functions: []mir.Function{{
		Name: "main", Result: "i32",
		Blocks: []mir.Block{
			{ID: 0, Instructions: []mir.Instruction{{Dest: 0, Op: mir.OpConst, Type: "bool", Text: "true"}}, Terminator: mir.Terminator{Op: mir.TermCondBranch, Value: 0, Then: 1, Else: 2}},
			{ID: 1, Instructions: []mir.Instruction{{Dest: 1, Op: mir.OpConst, Type: "i32", Text: "1"}}, Terminator: mir.Terminator{Op: mir.TermBranch, Then: 3}},
			{ID: 2, Terminator: mir.Terminator{Op: mir.TermBranch, Then: 3}},
			{ID: 3, Terminator: mir.Terminator{Op: mir.TermReturn, Value: 1}},
		},
	}}}
	ir, diagnostics := Emit(module)
	if len(ir) != 0 {
		t.Fatal("MIR with a non-dominating value must not produce LLVM IR")
	}
	for _, diagnostic := range diagnostics {
		if strings.HasPrefix(diagnostic.Code, "VX-MV") {
			return
		}
	}
	t.Fatalf("expected a full MIR verifier diagnostic, got: %+v", diagnostics)
}

func TestEmitInherentMethodFunction(t *testing.T) {
	file := source.New("method.vx", []byte(`module test
struct Counter { value: i32 }
struct Inner { value: i32 }
struct Nested { inner: Inner }
struct Box { inner: ref mut Inner }
struct Container { child: Inner }
impl Counter {
    fn current(self: ref Counter) -> i32 { return self.value }
    fn increment(self: ref mut Counter, amount: i32) { self.value += amount }
}

impl Inner {
    fn current(self: ref Inner) -> i32 { return self.value }
    fn increment(self: ref mut Inner, amount: i32) { self.value += amount }
}
impl Nested { fn increment(self: ref mut Nested, amount: i32) { self.inner.value += amount } }
impl Box { fn increment(self: ref mut Box, amount: i32) { self.inner.value += amount } }
fn make_counter() -> Counter { return Counter { value: 1 } }
fn main() -> i32 { var counter = Counter { value: 3 }; counter.increment(2); var nested = Nested { inner: Inner { value: 4 } }; nested.increment(3); var inner = Inner { value: 2 }; var box = Box { inner: &mut inner }; box.increment(1); var container = Container { child: Inner { value: 5 } }; container.child.increment(2); return counter.current() + make_counter().current() + nested.inner.value + box.inner.value + container.child.current() }
`))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "call i32 @vex.__vex_method_7_Counter_7_current(ptr") {
		t.Fatalf("LLVM IR omitted inherent method function:\n%s", ir)
	}
	if !strings.Contains(string(ir), "getelementptr inbounds %vex.struct.Counter, ptr") {
		t.Fatalf("LLVM IR omitted a write through the mutable receiver:\n%s", ir)
	}
	if !strings.Contains(string(ir), "store %vex.struct.Nested ") {
		t.Fatalf("LLVM IR omitted nested aggregate writeback through the mutable receiver:\n%s", ir)
	}
	if !strings.Contains(string(ir), "getelementptr inbounds %vex.struct.Container, ptr") {
		t.Fatalf("LLVM IR omitted the addressable field receiver path:\n%s", ir)
	}
}

func TestEmitFunctionValuesAndIndirectCalls(t *testing.T) {
	file := source.New("function-values.vx", []byte(`module test
type Transformer = fn(i32) -> i32
fn increment(value: i32) -> i32 { return value + 1 }
fn apply(function: Transformer, value: i32) -> i32 { return function(value) }
fn main() -> i32 { let function: Transformer = increment; return apply(function, 41) }
`))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", diagnostics)
	}
	text := string(ir)
	if !strings.Contains(text, "insertvalue { ptr, ptr }") || !strings.Contains(text, "extractvalue { ptr, ptr }") || !strings.Contains(text, "call i32 %") {
		t.Fatalf("LLVM IR omitted a code/environment function value or indirect call:\n%s", text)
	}
}

func TestEmitClosureEnvironmentAndCaptureLoad(t *testing.T) {
	file := source.New("closure.vx", []byte(`module test
fn apply(captured: i32) -> i32 {
    let add: fn(i32) -> i32 = fn(value) -> i32 { return captured + value }
    return add(2)
}
fn main() -> i32 { return apply(40) }
`))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", diagnostics)
	}
	text := string(ir)
	for _, want := range []string{"call ptr @vexrt_alloc", "%closure.env", "insertvalue { ptr, ptr }", "extractvalue { ptr, ptr }", "call i32 %"} {
		if !strings.Contains(text, want) {
			t.Errorf("closure LLVM omitted %q:\n%s", want, text)
		}
	}
}

func TestEmitActiveVariantHeapDescriptorsForPayloadEnums(t *testing.T) {
	file := source.New("active-enum-descriptor.vx", []byte(`module test
struct Holder { value: ref i32 }
enum Choice { Direct(ref i32), Text(str), Nested(Holder), Array([2]ref i32) }
enum Status { Ready, Done }
fn main() {
    var pointee: i32 = 7
    var choice: Choice = Choice.Direct(ref pointee)
    let held = ref choice
    var holder: Holder = Holder { value: ref pointee }
    let heldHolder = ref holder
    var status: Status = Status.Ready
    let heldStatus = ref status
}
`))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	typed, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, typed)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, emitDiagnostics := Emit(module)
	if len(emitDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", emitDiagnostics)
	}
	text := string(ir)
	for _, want := range []string{
		"@.vex.gc.variants.1 = private constant [4 x %vex.gc.variant]",
		"i64 4, ptr @.vex.gc.variants.1 }, align 8",
		"@.vex.gc.offsets.1.0 = private constant [1 x i64]",
		"@.vex.gc.offsets.1.1 = private constant [1 x i64]",
		"@.vex.gc.offsets.1.2 = private constant [1 x i64]",
		"@.vex.gc.offsets.1.3 = private constant [2 x i64]",
		"%vex.gc.variant { i64 1, ptr @.vex.gc.offsets.1.0 }, %vex.gc.variant { i64 1, ptr @.vex.gc.offsets.1.1 }, %vex.gc.variant { i64 1, ptr @.vex.gc.offsets.1.2 }, %vex.gc.variant { i64 2, ptr @.vex.gc.offsets.1.3 }",
		"i32 0, i32 1, i32 0)",
		"i32 0, i32 2, i32 0, i32 0)",
		"i32 0, i32 3, i32 0, i32 0)",
		"i32 0, i32 4, i32 0, i32 0)",
		"i32 0, i32 4, i32 0, i32 1)",
		"i32 0, i32 0) to i64), i64 4, ptr @.vex.gc.variants.1",
		"@.vex.gc.descriptor.2 = private constant %vex.gc.descriptor { i64 ptrtoint (ptr getelementptr (%vex.struct.Holder, ptr null, i64 1) to i64), i64 1, ptr @.vex.gc.offsets.2, i64 0, i64 0, ptr null }",
		"@.vex.gc.descriptor.3 = private constant %vex.gc.descriptor { i64 ptrtoint (ptr getelementptr (i32, ptr null, i64 1) to i64), i64 0, ptr null, i64 0, i64 0, ptr null }",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("active-variant enum descriptor output omitted %q:\n%s", want, text)
		}
	}
}

func TestEmitDeferCleanupIR(t *testing.T) {
	file := source.New("defer.vx", []byte(`module test
fn record(value: i32) {}
fn main() { defer record(3); return; }
fn indirect(callback: fn(i32) -> void) { defer callback(4); return; }
`))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "call void @vexrt_defer_push(") || !strings.Contains(string(ir), "call void @vexrt_defer_run(") ||
		!strings.Contains(string(ir), "call void @vex.record(") || !strings.Contains(string(ir), "call void %") ||
		!strings.Contains(string(ir), "define internal void @vex.defer.") {
		t.Fatalf("LLVM IR omitted deferred cleanup or initialized capture storage:\n%s", ir)
	}
}

func TestEmitLoopDeferPushAndDrainIR(t *testing.T) {
	file := source.New("loop-defer.vx", []byte(`module test
fn record(value: int) {}
fn main() { var index = 0; while index < 3 { defer record(index); index += 1; } }
`))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", diagnostics)
	}
	text := string(ir)
	if !strings.Contains(text, "call void @vexrt_defer_push(") || !strings.Contains(text, "call void @vexrt_defer_run(") || !strings.Contains(text, "define internal void @vex.defer.") {
		t.Fatalf("loop defer IR omitted registration, callback or drain:\n%s", text)
	}
}

func TestEmitDeferPayloadDescriptorTracesManagedCaptures(t *testing.T) {
	file := source.New("defer-root.vx", []byte(`module test
fn consume(value: str) {}
fn use(value: str) { defer consume(value); return; }
fn main() {}
`))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", diagnostics)
	}
	text := string(ir)
	if !strings.Contains(text, "%vex.struct.__vex_defer_payload_") || !strings.Contains(text, "i64 1, ptr @.vex.gc.offsets.") {
		t.Fatalf("deferred string capture payload has no precise pointer descriptor:\n%s", text)
	}
}

func TestEmitGenericInherentMethodSpecialization(t *testing.T) {
	file := source.New("generic-method.vx", []byte(`module test
struct Holder { value: i32 }
impl Holder { fn identity<T>(self: ref Holder, value: T) -> T { return value } }
fn main() -> i32 { let holder = Holder { value: 0 }; return holder.identity(41) }
`))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "call i32 @vex.generic.") {
		t.Fatalf("LLVM IR omitted the specialized inherent method call:\n%s", ir)
	}
}

func TestEmitByteStringAsStaticReadOnlySlice(t *testing.T) {
	file := source.New("byte-string.vx", []byte(`module test
fn bytes() -> []byte { return b"A\x00B" }
fn main() { let value = bytes() }
`))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", diagnostics)
	}
	text := string(ir)
	if !strings.Contains(text, `c"A\00B\00"`) || !strings.Contains(text, "insertvalue { ptr, i64, i64 }") {
		t.Fatalf("LLVM IR omitted static byte data or slice view:\n%s", text)
	}
}

func TestEmitByteSuffixedIntegerConstant(t *testing.T) {
	file := source.New("byte-suffix.vx", []byte("module test\nfn value() -> byte { return 42byte }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "ret i8 42") {
		t.Fatalf("LLVM IR omitted byte constant:\n%s", ir)
	}
}

func TestEmitUnicodeCharacterConstants(t *testing.T) {
	file := source.New("char.vx", []byte("module test\nfn value() -> char { return '\\u{1f600}' }\nfn quote() -> char { return '\"' }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "ret i32 128512") || !strings.Contains(string(ir), "ret i32 34") {
		t.Fatalf("LLVM IR omitted Unicode scalar value:\n%s", ir)
	}
}

func TestEmitExplicitNumericCastsWithRangeGuards(t *testing.T) {
	file := source.New("casts.vx", []byte(`module test
fn narrow(value: i64) -> i8 { return value as i8 }
fn toInt(value: f64) -> i32 { return value as i32 }
fn toUnsigned(value: f64) -> u32 { return value as u32 }
fn toFloat(value: i32) -> f64 { return value as f64 }
fn unsignedToFloat(value: u64) -> f64 { return value as f64 }
fn unsignedToSigned(value: u64) -> i64 { return value as i64 }
fn signedToUnsigned(value: i64) -> u64 { return value as u64 }
fn widenUnsigned(value: u64) -> i128 { return value as i128 }
fn narrowFloat(value: f64) -> f32 { return value as f32 }
`))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", diagnostics)
	}
	text := string(ir)
	for _, want := range []string{"trunc i64", "icmp ne i64", "fcmp oge double", "fcmp olt double", "fptosi double", "fptoui double", "sitofp i32", "uitofp i64", "icmp slt i64", "zext i64", "fptrunc double"} {
		if !strings.Contains(text, want) {
			t.Errorf("LLVM IR missing cast operation %q:\n%s", want, text)
		}
	}
}

func TestEmitSingletonTupleAndProjection(t *testing.T) {
	file := source.New("singleton-tuple.vx", []byte(`module test
fn one() -> (i32,) { return (1,) }
fn first() -> i32 { return one().0 }
`))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser diagnostics: %+v", parseDiagnostics)
	}
	checked, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, checked)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("MIR diagnostics: %+v", lowerDiagnostics)
	}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", diagnostics)
	}
	text := string(ir)
	if !strings.Contains(text, "ret { i32 }") || !strings.Contains(text, "extractvalue { i32 }") {
		t.Fatalf("LLVM IR omitted singleton tuple return or projection:\n%s", text)
	}
}

func TestEmitPayloadEnumAggregateAndTagExtraction(t *testing.T) {
	module := &mir.Module{Enums: []mir.Enum{{
		Name:          "Choice",
		Variants:      []string{"Number", "Handle"},
		VariantFields: [][]mir.Field{{{Name: "value", Type: "i32"}}, {{Name: "value", Type: "str"}}},
	}}, Functions: []mir.Function{{Name: "main", Result: "i32", Blocks: []mir.Block{{
		ID: 0,
		Instructions: []mir.Instruction{
			{Dest: 0, Op: mir.OpConst, Type: "str", Text: `"hello"`},
			{Dest: 1, Op: mir.OpEnumConstruct, Type: "Choice", Slot: 1, Args: []int{0}, Left: -1, Right: -1},
			{Dest: 2, Op: mir.OpEnumTag, Type: "i32", Left: 1, Right: -1, Slot: -1},
		},
		Terminator: mir.Terminator{Op: mir.TermReturn, Value: 2},
	}}}}}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("payload enum emission diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"%vex.enum.43686f696365 = type { i32, { i32 }, { { ptr, i64 } } }", "insertvalue %vex.enum.43686f696365 zeroinitializer, i32 1, 0", "extractvalue %vex.enum.43686f696365"} {
		if !strings.Contains(string(ir), want) {
			t.Errorf("payload enum IR missing %q:\n%s", want, ir)
		}
	}
	malformed := &mir.Module{Enums: []mir.Enum{{Name: "Broken", Variants: []string{"Empty", "Value"}, VariantFields: [][]mir.Field{{}}}}}
	if ir, diagnostics := Emit(malformed); len(diagnostics) == 0 || diagnostics[0].Code != "VX-L026" || len(ir) != 0 {
		t.Fatalf("malformed enum payload metadata must be rejected: IR=%q diagnostics=%+v", ir, diagnostics)
	}
}

func TestGenericEnumLLVMNamesCannotCollideWithUserNames(t *testing.T) {
	module := &mir.Module{Enums: []mir.Enum{
		{Name: "Option<i32>", Variants: []string{"Some", "None"}, VariantFields: [][]mir.Field{{{Name: "value", Type: "i32"}}, {}}},
		{Name: "Option_i32_", Variants: []string{"Value"}, VariantFields: [][]mir.Field{{{Name: "value", Type: "i32"}}}},
	}}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("enum name emission diagnostics: %+v", diagnostics)
	}
	text := string(ir)
	if !strings.Contains(text, "%vex.enum.4f7074696f6e3c6933323e = type") || !strings.Contains(text, "%vex.enum.4f7074696f6e5f6933325f = type") {
		t.Fatalf("distinct source enum names did not produce distinct LLVM types:\n%s", text)
	}
}

func TestStringEqualityUsesValidPointerForEmptyPayloads(t *testing.T) {
	module := &mir.Module{Functions: []mir.Function{{
		Name: "same", Result: "bool", Params: []mir.Param{{Name: "left", Type: "str"}, {Name: "right", Type: "str"}}, Locals: []mir.Local{{Name: "left", Type: "str"}, {Name: "right", Type: "str"}},
		Blocks: []mir.Block{{ID: 0, Instructions: []mir.Instruction{
			{Dest: 0, Op: mir.OpParameter, Type: "str", Slot: 0},
			{Dest: 1, Op: mir.OpParameter, Type: "str", Slot: 1},
			{Dest: 2, Op: mir.OpBinary, Type: "bool", Left: 0, Right: 1, Text: "=="},
		}, Terminator: mir.Terminator{Op: mir.TermReturn, Value: 2}}},
	}}}
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("string equality emission diagnostics: %+v", diagnostics)
	}
	text := string(ir)
	for _, want := range []string{"@.vex.empty = private constant i8 0", "declare i32 @memcmp(ptr, ptr, i64)", "select i1", "ptr @.vex.empty", "call i32 @memcmp"} {
		if !strings.Contains(text, want) {
			t.Errorf("string equality IR missing %q:\n%s", want, text)
		}
	}
}

func TestEmitStringLiteralMatchPatterns(t *testing.T) {
	src := []byte("module test\nfn choose(value: str) -> i32 { return match value { \"ready\" => 1, `busy` => 2, _ => 0 } }\n")
	file := source.New("test.vx", src)
	tokens, lexDiags := lexer.Lex(file)
	if len(lexDiags) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiags)
	}
	parsed, parseDiags := parser.Parse(tokens)
	if len(parseDiags) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiags)
	}
	checked, semaDiags := sema.Check(parsed)
	if len(semaDiags) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiags)
	}
	module, mirDiags := lower.Lower(parsed, checked)
	if len(mirDiags) != 0 {
		t.Fatalf("MIR diagnostics: %+v", mirDiags)
	}
	ir, llvmDiags := Emit(module)
	if len(llvmDiags) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", llvmDiags)
	}
	if !strings.Contains(string(ir), "call i32 @memcmp") {
		t.Fatalf("string literal match did not lower through string equality:\n%s", ir)
	}
}

func TestEmitIntegerRangeMatchComparisons(t *testing.T) {
	sourceFile := source.New("range-pattern.vx", []byte("module ranges\nfn classify(value:i32)->i32{return match value{0..10=>1,10..=20=>2,_=>3}}\n"))
	tokens, lexDiagnostics := lexer.Lex(sourceFile)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	module, lowerDiagnostics := lower.Lower(program, typed)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("lower diagnostics: %+v", lowerDiagnostics)
	}
	ir, emitDiagnostics := Emit(module)
	if len(emitDiagnostics) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", emitDiagnostics)
	}
	irText := string(ir)
	for _, operator := range []string{"icmp sge", "icmp slt", "icmp sle", "and i1"} {
		if !strings.Contains(irText, operator) {
			t.Errorf("range pattern LLVM missing %q:\n%s", operator, ir)
		}
	}
}

func TestEmitMatchExpressionBlockArms(t *testing.T) {
	src := []byte("module test\nenum State { Ready, Done }\nfn choose(value: State) -> i32 { return match value { State.Ready => { let selected: i32 = 1; selected }, State.Done => { 0 } } }\n")
	tokens, lexDiags := lexer.Lex(source.New("test.vx", src))
	if len(lexDiags) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiags)
	}
	parsed, parseDiags := parser.Parse(tokens)
	if len(parseDiags) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiags)
	}
	checked, semaDiags := sema.Check(parsed)
	if len(semaDiags) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiags)
	}
	module, mirDiags := lower.Lower(parsed, checked)
	if len(mirDiags) != 0 {
		t.Fatalf("MIR diagnostics: %+v", mirDiags)
	}
	ir, llvmDiags := Emit(module)
	if len(llvmDiags) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", llvmDiags)
	}
	if !strings.Contains(string(ir), "define i32 @vex.choose") || !strings.Contains(string(ir), "store i32") {
		t.Fatalf("block-valued match arm was not emitted as LLVM IR:\n%s", ir)
	}
}

func TestEmitRefExpressionForms(t *testing.T) {
	src := []byte("module test\nfn references() -> i32 { var value: i32 = 1; let readOnly = ref value; let writable = ref mut value; *writable = 42; return *readOnly }\n")
	tokens, lexDiags := lexer.Lex(source.New("test.vx", src))
	if len(lexDiags) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiags)
	}
	parsed, parseDiags := parser.Parse(tokens)
	if len(parseDiags) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiags)
	}
	checked, semaDiags := sema.Check(parsed)
	if len(semaDiags) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiags)
	}
	module, mirDiags := lower.Lower(parsed, checked)
	if len(mirDiags) != 0 {
		t.Fatalf("MIR diagnostics: %+v", mirDiags)
	}
	ir, llvmDiags := Emit(module)
	if len(llvmDiags) != 0 {
		t.Fatalf("LLVM diagnostics: %+v", llvmDiags)
	}
	text := string(ir)
	for _, want := range []string{"define i32 @vex.references", "call ptr @vexrt_alloc", "call void @vexrt_root_push"} {
		if !strings.Contains(text, want) {
			t.Errorf("reference expression IR missing %q:\n%s", want, text)
		}
	}
}

func TestEmitRejectsLoopBackedgeWithoutPoll(t *testing.T) {
	module := &mir.Module{Functions: []mir.Function{{Name: "spin", Result: "void", Blocks: []mir.Block{{
		ID:         0,
		Terminator: mir.Terminator{Op: mir.TermBranch, Then: 0, Value: -1},
	}}}}}
	if ir, diagnostics := Emit(module); len(diagnostics) == 0 || len(ir) != 0 {
		t.Fatalf("LLVM must reject a loop without a polling safepoint, got IR %q and diagnostics %+v", ir, diagnostics)
	}
}

func TestEmitRejectsPollWithUnexpectedOperands(t *testing.T) {
	module := &mir.Module{Functions: []mir.Function{{Name: "main", Result: "void", Blocks: []mir.Block{{
		ID:           0,
		Instructions: []mir.Instruction{{Dest: -1, Op: mir.OpPoll, Safepoint: true, Type: "void", Slot: 0}},
		Terminator:   mir.Terminator{Op: mir.TermReturn, Value: -1},
	}}}}}
	attachRootMaps(module)
	if ir, diagnostics := Emit(module); len(diagnostics) == 0 || len(ir) != 0 {
		t.Fatalf("LLVM must reject malformed polling instructions, got IR %q and diagnostics %+v", ir, diagnostics)
	}
}

func TestEmitRejectsUnmarkedCallSafepoint(t *testing.T) {
	module := &mir.Module{Functions: []mir.Function{{
		Name: "main", Result: "void",
		Blocks: []mir.Block{{
			ID: 0,
			Instructions: []mir.Instruction{
				{Dest: 0, Op: mir.OpConst, Type: "i32", Text: "1"},
				{Dest: -1, Op: mir.OpCall, Type: "void", Callee: "io.println", Left: -1, Args: []int{0}},
			},
			Terminator: mir.Terminator{Op: mir.TermReturn, Value: -1},
		}},
	}}}
	if ir, diagnostics := Emit(module); len(diagnostics) == 0 || len(ir) != 0 {
		t.Fatalf("unmarked call should be rejected, got IR %q and diagnostics %+v", ir, diagnostics)
	}
}

func TestEmitPassesManagedSlotToShadowRootAPI(t *testing.T) {
	m := &mir.Module{Functions: []mir.Function{{
		Name: "keep", Result: "ref i32", Locals: []mir.Local{{Name: "value", Type: "i32", Promoted: true}},
		Blocks: []mir.Block{{
			ID: 0,
			Instructions: []mir.Instruction{
				{Dest: -1, Op: mir.OpAllocate, Safepoint: true, Type: "i32", Slot: 0},
				{Dest: 0, Op: mir.OpAddress, Type: "ref i32", Slot: 0},
			},
			Terminator: mir.Terminator{Op: mir.TermReturn, Value: 0},
		}},
	}}}
	attachRootMaps(m)
	ir, ds := Emit(m)
	if len(ds) != 0 {
		t.Fatalf("Emit diagnostics: %+v", ds)
	}
	if !strings.Contains(string(ir), "call void @vexrt_root_push(ptr %v1, ptr %v0)") {
		t.Fatalf("shadow root must receive the managed-pointer slot itself:\n%s", ir)
	}
}

func TestManagedArrayDescriptorEnumeratesEachReference(t *testing.T) {
	e := &emitter{structs: map[string]mir.Struct{}, structNames: map[string]string{}}
	offsets, valid := e.descriptorOffsetExpressions("[3]ref i32")
	if !valid || len(offsets) != 3 {
		t.Fatalf("array descriptor offsets = %v, valid = %v; want three offsets", offsets, valid)
	}
	for index, offset := range offsets {
		want := "i64 ptrtoint (ptr getelementptr ([3 x ptr], ptr null, i32 0, i32 " + strconv.Itoa(index) + ") to i64)"
		if offset != want {
			t.Errorf("offset[%d] = %q, want %q", index, offset, want)
		}
	}
}

func TestManagedStructDescriptorTraversesNestedEnumPayloads(t *testing.T) {
	enum := mir.Enum{
		Name:          "Option<str>",
		Variants:      []string{"Some", "None"},
		VariantFields: [][]mir.Field{{{Name: "value", Type: "str"}}, {}},
	}
	e := &emitter{
		structs: map[string]mir.Struct{
			"Holder": {Name: "Holder", Fields: []mir.Field{{Name: "first", Type: enum.Name}, {Name: "second", Type: enum.Name}}},
		},
		enums:       map[string]mir.Enum{enum.Name: enum},
		structNames: map[string]string{"Holder": "%vex.struct.Holder"},
	}
	offsets, valid := e.descriptorOffsetExpressions("Holder")
	want := []string{
		"i64 ptrtoint (ptr getelementptr (%vex.struct.Holder, ptr null, i32 0, i32 0, i32 1, i32 0, i32 0) to i64)",
		"i64 ptrtoint (ptr getelementptr (%vex.struct.Holder, ptr null, i32 0, i32 1, i32 1, i32 0, i32 0) to i64)",
	}
	if !valid || len(offsets) != len(want) {
		t.Fatalf("nested enum descriptor offsets = %v, valid = %v; want two payload offsets", offsets, valid)
	}
	for index := range want {
		if offsets[index] != want[index] {
			t.Errorf("nested enum offset[%d] = %q, want %q", index, offsets[index], want[index])
		}
	}
}

func TestClangCompileAndRunStaticString(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the native backend currently targets Linux x86-64")
	}
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang is unavailable; compile/run integration test skipped")
	}
	m := &mir.Module{Functions: []mir.Function{{Name: "main", Result: "void", Blocks: []mir.Block{{
		ID: 0,
		Instructions: []mir.Instruction{
			{Dest: 0, Op: mir.OpConst, Type: "str", Text: "\"llvm integration\""},
			{Dest: -1, Op: mir.OpCall, Safepoint: true, Type: "void", Callee: "io.println", Left: -1, Args: []int{0}},
			{Dest: 1, Op: mir.OpConst, Type: "str", Text: `"A\u{41}"`},
			{Dest: -1, Op: mir.OpCall, Safepoint: true, Type: "void", Callee: "io.println", Left: -1, Args: []int{1}},
			{Dest: 2, Op: mir.OpConst, Type: "str", Text: `"a\0b"`},
			{Dest: -1, Op: mir.OpCall, Safepoint: true, Type: "void", Callee: "io.println", Left: -1, Args: []int{2}},
			{Dest: 3, Op: mir.OpConst, Type: "i64", Text: "19"},
			{Dest: 4, Op: mir.OpConst, Type: "i64", Text: "23"},
			{Dest: 5, Op: mir.OpBinary, Type: "i64", Left: 3, Right: 4, Text: "+"},
			{Dest: -1, Op: mir.OpCall, Safepoint: true, Type: "void", Callee: "io.println", Left: -1, Args: []int{5}},
		},
		Terminator: mir.Terminator{Op: mir.TermReturn, Value: -1},
	}}}}}
	attachRootMaps(m)
	ir, ds := Emit(m)
	if len(ds) != 0 {
		t.Fatalf("Emit diagnostics: %+v", ds)
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "test.exe")
	if err := linker.CompileLLVM(t.Context(), linker.ExecRunner{}, clang, ir, exe, "debug"); err != nil {
		t.Fatalf("clang %s compile failed: %v", clang, err)
	}
	out, err := exec.Command(exe).CombinedOutput()
	if err != nil {
		t.Fatalf("compiled LLVM program failed: %v\n%s", err, out)
	}
	if string(out) != "llvm integration\nAA\na\x00b\n42\n" {
		t.Fatalf("program output = %q, want %q", out, "llvm integration\nAA\na\x00b\n42\n")
	}
}

func attachRootMaps(module *mir.Module) {
	structs := make(map[string]mir.Struct, len(module.Structs))
	for _, structure := range module.Structs {
		structs[structure.Name] = structure
	}
	for index := range module.Functions {
		module.Functions[index].RootMaps = mir.ComputeRootMaps(module.Functions[index], structs)
	}
}
