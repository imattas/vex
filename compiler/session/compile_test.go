package session

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestCompileSourceProducesCheckedLLVMIR(t *testing.T) {
	program := []byte("module main\nimport \"std/io\"\nfn add(a: i32, b: i32) -> i32 { return a + b }\nfn main() { io.println(add(19, 23)) }\n")
	file, ir, diagnostics := CompileSource("main.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics: %+v", diagnostics)
	}
	if file.Name != "main.vx" || len(ir) == 0 {
		t.Fatalf("compile result file=%q IR length=%d", file.Name, len(ir))
	}
	for _, want := range []string{"target triple = \"x86_64-unknown-linux-gnu\"", "@llvm.sadd.with.overflow.i32", "@vex.add", "call i32 (ptr, ...) @printf", "define i32 @main(i32 %argc, ptr %argv)"} {
		if !strings.Contains(string(ir), want) {
			t.Errorf("LLVM IR is missing %q:\n%s", want, ir)
		}
	}
}

func TestCompileStaticGenericInterfaceConstraint(t *testing.T) {
	program := []byte(`module main
interface Display { fn display(self: ref Self) -> str }
struct Cat { name: str }
impl Cat { fn display(self: ref Cat) -> str { return self.name } }
fn render<T: Display>(value: ref T) -> str { return value.display() }
fn main() -> i32 { let cat = Cat { name: "Miso" }; if render::<Cat>(ref cat) == "Miso" { return 0 } else { return 1 } }
`)
	_, ir, diagnostics := CompileSource("generic-display.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("constrained generic function did not compile: %+v", diagnostics)
	}
	text := string(ir)
	if !strings.Contains(text, "call { ptr, i64 } @vex.generic.") || !strings.Contains(text, "call { ptr, i64 } @vex.__vex_method_") {
		t.Fatalf("static interface constraint did not lower through concrete generic/method symbols:\n%s", text)
	}
}

func TestCompileModuleResolvesImportedGenericInterfaceBounds(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, `module app
import "display" as d
import "helper" as h
struct Cat {}
impl Cat { pub fn display(self: ref Cat) -> str { return "ok" } pub fn render<T: d.Display>(self: ref Cat, value: ref T) -> str { return value.display() } }
fn main() -> i32 { let cat = Cat {}; if h.render::<Cat>(ref cat) == cat.render::<Cat>(ref cat) { return 0 } else { return 1 } }
`)
	writeSource(t, filepath.Join(dir, "display", "display.vx"), `module display
pub interface Display { fn display(self: ref Self) -> str }
`)
	writeSource(t, filepath.Join(dir, "helper", "helper.vx"), `module helper
import "display" as d
pub fn render<T: d.Display>(value: ref T) -> str { return value.display() }
`)
	_, ir, diagnostics := CompileModuleFile(mainPath)
	if len(diagnostics) != 0 {
		t.Fatalf("imported generic interface bound failed to compile: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "call { ptr, i64 } @vex.generic.") || !strings.Contains(string(ir), "call { ptr, i64 } @vex.__vex_method_") {
		t.Fatalf("imported interface bound did not lower through concrete generic and method symbols:\n%s", ir)
	}
}

func TestCompileModuleRejectsPrivateImportedGenericInterfaceBound(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, `module app
import "display" as d
fn render<T: d.Display>(value: ref T) -> str { return value.display() }
fn main() {}
`)
	writeSource(t, filepath.Join(dir, "display", "display.vx"), `module display
interface Display { fn display(self: ref Self) -> str }
`)
	_, diagnostics := CheckModuleFile(mainPath)
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-MOD018" {
			return
		}
	}
	t.Fatalf("private interface used as a generic bound was accepted: %+v", diagnostics)
}

func TestCompileStdIoPrintlnPrimitiveFormatting(t *testing.T) {
	program := []byte(`module main
import "std/io"
fn main() {
    io.println(true)
    io.println('é')
    io.println(1.25f32)
    io.println(-2.5)
}
`)
	_, ir, diagnostics := CompileSource("println-primitives.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("primitive io.println values failed to compile: %+v", diagnostics)
	}
	for _, want := range []string{"@vexrt_string_format_bool", "zext i1 true to i8", "@vexrt_string_format_char", "@vexrt_string_format_f64", "@fwrite"} {
		if !strings.Contains(string(ir), want) {
			t.Errorf("primitive io.println LLVM is missing %q:\n%s", want, ir)
		}
	}
}

func TestCompileResultMainEntryPointAndDisplay(t *testing.T) {
	program := []byte(`module main
interface Display { fn display(self: ref Self) -> str }
struct Failure { message: str }
impl Failure { fn display(self: ref Failure) -> str { return f"failed: {self.message}" } }
fn main() -> Result<void, Failure> { return Err(Failure { message: "disk" }) }
`)
	_, ir, diagnostics := CompileSource("main-result.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("Result entry point with Display error failed to compile: %+v", diagnostics)
	}
	for _, want := range []string{"@vexrt_report_error", "@vexrt_root_push", "@vexrt_root_pop", "call { ptr, i64 } @vex.__vex_method_"} {
		if !strings.Contains(string(ir), want) {
			t.Errorf("Result entry wrapper is missing %q:\n%s", want, ir)
		}
	}
}

func TestCompileSignedMinimumIntegerLiterals(t *testing.T) {
	program := []byte("module main\nimport \"std/io\"\nfn min8() -> i8 { return -128i8 }\nfn min32() -> i32 { return -2147483648i32 }\nfn min64() -> i64 { return -9223372036854775808i64 }\nfn main() { io.println(min8()); io.println(min32()); io.println(min64()) }\n")
	_, ir, diagnostics := CompileSource("minimum.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("signed minimum did not compile: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "-128") || !strings.Contains(string(ir), "-2147483648") || !strings.Contains(string(ir), "-9223372036854775808") {
		t.Fatalf("LLVM IR does not contain signed minima:\n%s", ir)
	}
}

func TestCompileI128Arithmetic(t *testing.T) {
	program := []byte("module main\nfn add(a: i128, b: i128) -> i128 { return a + b }\nfn main() {}\n")
	_, ir, diagnostics := CompileSource("wide.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("i128 arithmetic failed: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "@llvm.sadd.with.overflow.i128") {
		t.Fatalf("missing checked i128 arithmetic:\n%s", ir)
	}
}

func TestFloatConstantsUseFloatingLLVMSyntax(t *testing.T) {
	program := []byte("module main\nfn main() { let a: f64 = 2.0; let b: f32 = 3.0f32 }\n")
	_, ir, diagnostics := CompileSource("float.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("float constants failed to compile: %+v", diagnostics)
	}
	for _, want := range []string{"double 2.0", "float 3.0"} {
		if !strings.Contains(string(ir), want) {
			t.Errorf("LLVM IR missing %q:\n%s", want, ir)
		}
	}
}

func TestCompileStructValuesAndFields(t *testing.T) {
	program := []byte("module main\nimport \"std/io\"\nstruct Point { x: i32, y: i32 }\nfn identity(point: Point) -> Point { return point }\nfn main() { let point = identity(Point { y: 22, x: 20 }); io.println(point.x + point.y) }\n")
	_, ir, diagnostics := CompileSource("struct.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("struct compile diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"%vex.struct.Point = type { i32, i32 }", "insertvalue %vex.struct.Point", "extractvalue %vex.struct.Point"} {
		if !strings.Contains(string(ir), want) {
			t.Errorf("LLVM IR missing %q:\n%s", want, ir)
		}
	}
}

func TestCompileTupleValuesToLLVM(t *testing.T) {
	program := []byte(`module main
type Pair = (i32, str)
fn identity(pair: Pair) -> Pair { return pair }
fn make() -> Pair { return identity((42, "ok")) }
fn main() {}`)
	_, ir, diagnostics := CompileSource("tuple.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("tuple compile diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "insertvalue { i32, { ptr, i64 }") {
		t.Fatalf("tuple construction missing from LLVM IR:\\n%s", ir)
	}
	if !strings.Contains(string(ir), "getelementptr { i32, { ptr, i64 } }") {
		t.Fatalf("tuple string pointer is missing from precise roots:\\n%s", ir)
	}
}

func TestCompileTupleProjectionToLLVM(t *testing.T) {
	program := []byte(`module main
fn first(pair: (i32, str)) -> i32 { return pair.0 }
fn main() {}`)
	_, ir, diagnostics := CompileSource("tuple_projection.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("tuple projection diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "extractvalue { i32, { ptr, i64 }") {
		t.Fatalf("tuple projection missing from LLVM IR:\n%s", ir)
	}
}

func TestCompileTupleBindingPatternToLLVM(t *testing.T) {
	program := []byte(`module main
fn second(pair: (i32, str)) -> str { return match pair { (number, text) => text } }
fn main() {}`)
	_, ir, diagnostics := CompileSource("tuple_pattern.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("tuple binding compile diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "extractvalue { i32, { ptr, i64 }") {
		t.Fatalf("tuple pattern extraction missing from IR:\n%s", ir)
	}
}

func TestCompileTupleEqualityToLLVM(t *testing.T) {
	program := []byte(`module main
fn same(left: (i32, str), right: (i32, str)) -> bool { return left == right }
fn main() {}`)
	_, ir, diagnostics := CompileSource("tuple_equality.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("tuple equality diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "extractvalue { i32, { ptr, i64 }") {
		t.Fatalf("tuple equality did not compare aggregate fields:\n%s", ir)
	}
}

func TestCompileTupleLiteralPatternToLLVM(t *testing.T) {
	program := []byte(`module main
fn choose(pair: (i32, (str, bool))) -> str { return match pair { (0, ("ok", true)) => "yes", (_, _) => "other" } }
fn main() {}`)
	_, ir, diagnostics := CompileSource("tuple_literal_pattern.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("tuple literal pattern diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "icmp eq i32") {
		t.Fatalf("tuple literal pattern comparison missing from LLVM IR:\n%s", ir)
	}
	if !strings.Contains(string(ir), "and i1") {
		t.Fatalf("multiple tuple literal tests were not combined:\n%s", ir)
	}
}

func TestCompileExhaustiveBooleanTuplePatternsToLLVM(t *testing.T) {
	program := []byte(`module main
fn value(pair: (bool, bool)) -> i32 { return match pair { (false, false) => 0, (false, true) => 1, (true, false) => 2, (true, true) => 3 } }
fn main() {}`)
	_, ir, diagnostics := CompileSource("tuple_bool_exhaustive.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("exhaustive boolean tuple compile diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "icmp eq i1") {
		t.Fatalf("boolean tuple cases were not lowered to comparisons:\n%s", ir)
	}
}

func TestCompileExhaustiveUnitEnumTuplePatternsToLLVM(t *testing.T) {
	program := []byte(`module main
enum Shade { Day, Night }
fn value(pair: (bool, Shade)) -> i32 { return match pair { (false, Shade.Day) => 0, (false, Shade.Night) => 1, (true, Shade.Day) => 2, (true, Shade.Night) => 3 } }
fn main() {}`)
	_, ir, diagnostics := CompileSource("tuple_enum_exhaustive.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("unit enum tuple compile diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "icmp eq i32") {
		t.Fatalf("enum tuple variants were not lowered to comparisons:\n%s", ir)
	}
}

func TestCompileTuplePayloadEnumPatternsToLLVM(t *testing.T) {
	program := []byte(`module main
fn value(pair: (bool, Option<i32>)) -> i32 { return match pair { (true, Some(number)) => number, (_, None) => 0, (_, Some(_)) => -1 } }
fn main() {}`)
	_, ir, diagnostics := CompileSource("tuple_payload_enum.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("tuple payload enum compile diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "extractvalue %vex.enum.4f7074696f6e3c6933323e") {
		t.Fatalf("tuple payload enum pattern did not extract values:\n%s", ir)
	}
}

func TestCompileTuplePayloadLiteralPatternToLLVM(t *testing.T) {
	program := []byte(`module main
fn value(pair: (bool, Option<i32>)) -> i32 { return match pair { (true, Some(7)) => 7, (_, None) => 0, (_, Some(_)) => -1 } }
fn main() {}`)
	_, ir, diagnostics := CompileSource("tuple_payload_literal.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("tuple payload literal diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "extractvalue %vex.enum.4f7074696f6e3c6933323e") || !strings.Contains(string(ir), "icmp eq i32") {
		t.Fatalf("tuple payload literal was not extracted and compared:\n%s", ir)
	}
}

func TestCompileExhaustiveTupleBoolPayloadPatternsToLLVM(t *testing.T) {
	program := []byte(`module main
fn value(pair: (bool, Option<bool>)) -> i32 { return match pair { (false, None) => 0, (false, Some(false)) => 1, (false, Some(true)) => 2, (true, None) => 3, (true, Some(false)) => 4, (true, Some(true)) => 5 } }
fn main() {}`)
	_, ir, diagnostics := CompileSource("tuple_bool_payload.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("tuple bool-payload compile diagnostics: %+v", diagnostics)
	}
	text := string(ir)
	if !strings.Contains(text, "extractvalue %vex.enum.4f7074696f6e3c626f6f6c3e") || !strings.Contains(text, "icmp eq i1") {
		t.Fatalf("enum bool payloads were not extracted and compared:\n%s", text)
	}
}

func TestCompileContinuesAfterUnreachableArmWarning(t *testing.T) {
	program := []byte(`module main
enum State { Ready, Done }
fn value(state: State) -> i32 { return match state { State.Ready => 1, State.Ready => 2, State.Done => 3 } }
fn main() {}`)
	_, ir, diagnostics := CompileSource("unreachable_warning.vx", program)
	if !strings.Contains(string(ir), "define i32 @main(i32 %argc, ptr %argv)") || HasErrors(diagnostics) {
		t.Fatalf("warning should not prevent IR emission: IR=%q diagnostics=%+v", ir, diagnostics)
	}
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-T064" || diagnostics[0].Severity != SeverityWarning {
		t.Fatalf("unexpected unreachable-arm diagnostic: %+v", diagnostics)
	}
}

func TestCompilePreservesIgnoredResultWarning(t *testing.T) {
	program := []byte(`module main
fn work() -> Result<i32, bool> { return Ok(1) }
fn main() { work() }
`)
	_, ir, diagnostics := CompileSource("ignored_result.vx", program)
	if !strings.Contains(string(ir), "define i32 @main(i32 %argc, ptr %argv)") || HasErrors(diagnostics) {
		t.Fatalf("ignored Result warning should not prevent IR emission: IR=%q diagnostics=%+v", ir, diagnostics)
	}
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-T076" || diagnostics[0].Severity != SeverityWarning {
		t.Fatalf("unexpected ignored Result diagnostic: %+v", diagnostics)
	}
}

func TestCompileTupleNamedEnumAndStructPatternsToLLVM(t *testing.T) {
	program := []byte(`module main
enum Event { Named { value: i32 }, Empty }
struct Point { x: i32 }
fn value(pair: (Event, Point)) -> i32 { return match pair { (Event.Named { value: number }, Point { x: x }) => x + number, (Event.Empty, Point { x: _ }) => 0 } }
fn main() {}`)
	_, ir, diagnostics := CompileSource("tuple_named_aggregate.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("tuple named enum/struct diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "extractvalue %vex.enum.") || !strings.Contains(string(ir), "%vex.struct.Point") {
		t.Fatalf("tuple aggregate projections missing from IR:\n%s", ir)
	}
}

func TestCompileTuplePayloadOrPatternsToLLVM(t *testing.T) {
	program := []byte(`module main
fn value(pair: (bool, Option<i32>)) -> i32 { return match pair { (true, Some(number)) | (false, Some(number)) => number, (_, None) => 0 } }
fn main() {}`)
	_, ir, diagnostics := CompileSource("tuple_payload_or.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("tuple payload or-pattern diagnostics: %+v", diagnostics)
	}
	if strings.Count(string(ir), "extractvalue %vex.enum.4f7074696f6e3c6933323e") < 2 {
		t.Fatalf("or-pattern alternatives did not lower their payload checks:\n%s", ir)
	}
}

func TestCompileMutableStructFields(t *testing.T) {
	program := []byte("module main\nstruct Point { x: i32 }\nfn main() -> i32 { var point = Point { x: 20 }; point.x += 22; return point.x }\n")
	_, ir, diagnostics := CompileSource("struct_mutation.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("struct mutation diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "insertvalue %vex.struct.Point") {
		t.Fatalf("LLVM IR did not rebuild the updated struct value:\n%s", ir)
	}
}

func TestCompileNestedStructBindingPatternToLLVM(t *testing.T) {
	program := []byte(`module main
struct Inner { value: i32, flag: bool }
struct Outer { inner: Inner, label: str }
fn read(item: Outer) -> i32 {
    return match item { Outer { inner: Inner { value: value, flag: _ }, label: _ } => value }
}
`)
	_, ir, diagnostics := CompileSource("nested_struct_pattern.vx", program)
	if len(diagnostics) != 0 {
		t.Fatalf("nested struct pattern compile diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "extractvalue %vex.struct.Outer") || !strings.Contains(string(ir), "extractvalue %vex.struct.Inner") {
		t.Fatalf("nested struct pattern did not lower to both field extractions:\n%s", ir)
	}
}
