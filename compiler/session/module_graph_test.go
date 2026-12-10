package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vex/compiler/sema"
)

func writeSource(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestCompileModuleResolvesPublicFunctionImports(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, "module app\nimport \"math\" as m\nfn main() -> i32 { return m.double(21) }\n")
	writeSource(t, filepath.Join(dir, "math", "math.vx"), "module math\npub fn double(n: i32) -> i32 { return n + n }\n")

	files, ir, diagnostics := CompileModuleFile(mainPath)
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics: %+v", diagnostics)
	}
	if _, ok := files.Get(filepath.Join(dir, "math", "math.vx")); !ok {
		t.Fatal("loaded project is missing imported source file")
	}
	for _, want := range []string{"@vex.vex_m_4_math_f6_double", "call i32 @vex.vex_m_4_math_f6_double(ptr null, i32 21)", "define i32 @main(i32 %argc, ptr %argv)"} {
		if !strings.Contains(string(ir), want) {
			t.Errorf("LLVM IR missing %q:\n%s", want, ir)
		}
	}
}

func TestCompileModuleKeepsStdTestingIntrinsicImport(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, `module app
import "std/testing" as verify
fn main() { verify.assert(2 + 2 == 4) }
`)
	_, ir, diagnostics := CompileModuleFile(mainPath)
	if len(diagnostics) != 0 {
		t.Fatalf("std/testing module diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "call void @vexrt_assert_fail()") {
		t.Fatalf("std/testing intrinsic missing from IR:\n%s", ir)
	}
}

func TestCompileModuleKeepsStdMathImportAndOptionLayout(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, `module app
import "std/math" as arithmetic
fn main() -> i32 {
    match arithmetic.checked_add(40i32, 2i32) {
        Some(value) => { return value },
        None => { return 1 },
    }
}
`)
	_, ir, diagnostics := CompileModuleFile(mainPath)
	if len(diagnostics) != 0 {
		t.Fatalf("std/math module diagnostics: %+v", diagnostics)
	}
	text := string(ir)
	for _, want := range []string{"@llvm.sadd.with.overflow.i32", "insertvalue %vex.enum.", "select i1"} {
		if !strings.Contains(text, want) {
			t.Errorf("std/math lowering missing %q:\n%s", want, text)
		}
	}
}

func TestLintTracksLocalModuleImportsAcrossExpressionsAndTypes(t *testing.T) {
	tests := []struct {
		name, source, module string
		wantUnused           bool
	}{
		{"unused", "module app\nimport \"math\" as m\nfn main() {}\n", "module math\npub fn double(value: i32) -> i32 { return value + value }\n", true},
		{"function call", "module app\nimport \"math\" as m\nfn main() -> i32 { return m.double(2) }\n", "module math\npub fn double(value: i32) -> i32 { return value + value }\n", false},
		{"qualified type", "module app\nimport \"types\" as t\nfn identity(value: t.Item) -> t.Item { return value }\n", "module types\npub struct Item { value: i32 }\n", false},
		{"shadowed alias", "module app\nimport \"math\" as m\nstruct Cart {}\nimpl Cart { fn value(self) -> i32 { return 3 } }\nfn main() -> i32 { let m = Cart {}; return m.value() }\n", "module math\npub fn double(value: i32) -> i32 { return value + value }\n", true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			mainPath := filepath.Join(dir, "main.vx")
			writeSource(t, mainPath, test.source)
			moduleName := "math"
			if test.name == "qualified type" {
				moduleName = "types"
			}
			writeSource(t, filepath.Join(dir, moduleName, moduleName+".vx"), test.module)
			_, diagnostics := CheckModuleFileWithOptions(mainPath, nil, sema.CheckOptions{WarnUnusedLocals: true})
			unused := false
			for _, diagnostic := range diagnostics {
				if diagnostic.Code == "VX-T093" && (diagnostic.Message == "unused import 'm'" || diagnostic.Message == "unused import 't'") {
					unused = true
				}
			}
			if unused != test.wantUnused {
				t.Fatalf("unused import warning=%t, want %t; diagnostics=%+v", unused, test.wantUnused, diagnostics)
			}
		})
	}
}

func TestLintTracksModuleImportsPerSourceFile(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, `module app
import "math" as m
fn main() {}
`)
	extraPath := filepath.Join(dir, "extra.vx")
	writeSource(t, extraPath, `module app
import "math" as m
fn calculate() -> i32 { return m.double(2) }
`)
	writeSource(t, filepath.Join(dir, "math", "math.vx"), `module math
pub fn double(value: i32) -> i32 { return value + value }
`)

	_, diagnostics := CheckModuleFileWithOptions(mainPath, nil, sema.CheckOptions{WarnUnusedLocals: true})
	var unusedFiles []string
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T093" && diagnostic.Message == "unused import 'm'" {
			unusedFiles = append(unusedFiles, diagnostic.Span.File)
		}
	}
	if len(unusedFiles) != 1 || unusedFiles[0] != mainPath {
		t.Fatalf("unused import diagnostics=%+v, want exactly one warning at %s; all diagnostics=%+v", unusedFiles, mainPath, diagnostics)
	}
}

func TestLintTracksQualifiedEnumPatternsFromModuleImports(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, `module app
import "colors" as c
fn code(color: c.Color) -> i32 {
    return match color { c.Color.Red => 1, c.Color.Blue => 2 }
}
`)
	writeSource(t, filepath.Join(dir, "colors", "colors.vx"), `module colors
pub enum Color { Red, Blue }
`)

	_, diagnostics := CheckModuleFileWithOptions(mainPath, nil, sema.CheckOptions{WarnUnusedLocals: true})
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T093" && diagnostic.Message == "unused import 'c'" {
			t.Fatalf("qualified enum type and patterns should count as import use: %+v", diagnostics)
		}
	}
}

func TestCompileModuleRewritesTypesInImportedGenericCalls(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, `module app
import "numbers" as n
fn main() -> n.Count { return n.identity::<n.Count>(42) }
fn pass_box(value: n.Box<n.Count>) -> n.Box<n.Count> {
    return n.identity::<n.Box<n.Count>>(value)
}

`)
	writeSource(t, filepath.Join(dir, "numbers", "numbers.vx"), `module numbers
pub type Count = i32
pub enum Box<T> { Value(T) }
pub fn identity<T>(value: T) -> T { return value }
`)
	_, ir, diagnostics := CompileModuleFile(mainPath)
	if len(diagnostics) != 0 {
		t.Fatalf("imported generic function diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "call i32 @vex.generic.") {
		t.Fatalf("imported generic function was not specialized and called:\n%s", ir)
	}
}

func TestCompileModuleSupportsQualifiedGenericEnumVariantsInImportedPackage(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, `module app
import "boxes" as b
fn main() -> i32 {
    let value: b.Box<i32> = b.Box.Value(8)
    let selected = match value { b.Box.Value(item) => item, b.Box.Empty => 0 }
    return selected + b.read(b.boxed())
}
`)
	writeSource(t, filepath.Join(dir, "boxes", "boxes.vx"), `module boxes
pub enum Box<T> { Value(T), Empty }
pub fn boxed() -> Box<i32> { return Box.Value(8) }
pub fn read(value: Box<i32>) -> i32 {
    return match value { Box.Value(item) => item, Box.Empty => 0 }
}
`)
	_, ir, diagnostics := CompileModuleFile(mainPath)
	if len(ir) == 0 || len(diagnostics) != 0 {
		t.Fatalf("qualified generic enum variants in imported package failed: IR=%q diagnostics=%+v", ir, diagnostics)
	}
}

func TestCompileModuleRewritesImportedGenericStructs(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, `module app
import "types" as t
fn read(value: t.Box<i32>) -> i32 { return value.value }
fn main() -> i32 { return read(t.Box::<i32> { value: 42 }) }
`)
	writeSource(t, filepath.Join(dir, "types", "types.vx"), `module types
pub struct Box<T> { pub value: T }
`)
	_, ir, diagnostics := CompileModuleFile(mainPath)
	if len(diagnostics) != 0 {
		t.Fatalf("imported generic struct diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "%vex.struct.generic.") || !strings.Contains(string(ir), "i32 42") {
		t.Fatalf("imported generic struct layout or constructor missing from IR:\n%s", ir)
	}
}

func TestCompileModuleRejectsPrivateImportedGenericStruct(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, `module app
import "types" as t
fn bad(value: t.Box<i32>) {}
fn main() {}
`)
	writeSource(t, filepath.Join(dir, "types", "types.vx"), `module types
struct Box<T> { value: T }
`)
	_, diagnostics := CheckModuleFile(mainPath)
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-MOD018" {
			return
		}
	}
	t.Fatalf("private imported generic type diagnostics = %+v, want VX-MOD018", diagnostics)
}

func TestCompileModuleRewritesQualifiedTypesInsideTuple(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, "module app\nimport \"types\" as t\nfn identity(value: (t.Item, i32)) -> (t.Item, i32) { return value }\nfn main() {}\n")
	writeSource(t, filepath.Join(dir, "types", "types.vx"), "module types\npub struct Item { value: i32 }\n")
	_, ir, diagnostics := CompileModuleFile(mainPath)
	if len(diagnostics) != 0 {
		t.Fatalf("tuple imported type diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "{ %vex.struct.") {
		t.Fatalf("tuple layout did not include imported struct:\n%s", ir)
	}
}

func TestImportedFunctionManglingAvoidsRootNameCollisions(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	reserved := mangleFunction("math", "value")
	writeSource(t, mainPath, "module app\nimport \"math\"\nfn "+reserved+"() -> i32 { return 7 }\nfn main() -> i32 { return math.value() }\n")
	writeSource(t, filepath.Join(dir, "math", "math.vx"), "module math\npub fn value() -> i32 { return 5 }\n")
	_, ir, diagnostics := CompileModuleFile(mainPath)
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "@vex."+reserved+"_1") {
		t.Fatalf("imported function did not receive a collision-free symbol:\n%s", ir)
	}
}

func TestImportedModuleDiagnosticRetainsSourceFile(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	helperPath := filepath.Join(dir, "math", "math.vx")
	writeSource(t, mainPath, "module app\nimport \"math\"\nfn main() -> i32 { return math.value() }\n")
	writeSource(t, helperPath, "module math\npub fn value() -> i32 { return missing }\n")
	files, _, diagnostics := CompileModuleFile(mainPath)
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-T008" {
		t.Fatalf("diagnostics: %+v", diagnostics)
	}
	if diagnostics[0].Span.File != helperPath {
		t.Fatalf("diagnostic source = %q, want %q", diagnostics[0].Span.File, helperPath)
	}
	if _, ok := files.Get(helperPath); !ok {
		t.Fatal("diagnostic source was not retained in the project files")
	}
}

func TestCompileModuleImportVisibilityAndMissingFunctions(t *testing.T) {
	for _, tc := range []struct {
		name, call, helper, code string
	}{
		{name: "private", call: "m.hidden()", helper: "fn hidden() -> i32 { return 1 }", code: "VX-MOD012"},
		{name: "missing", call: "m.absent()", helper: "pub fn visible() -> i32 { return 1 }", code: "VX-MOD011"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			mainPath := filepath.Join(dir, "main.vx")
			writeSource(t, mainPath, "module app\nimport \"math\" as m\nfn main() -> i32 { return "+tc.call+" }\n")
			writeSource(t, filepath.Join(dir, "math", "math.vx"), "module math\n"+tc.helper+"\n")
			_, _, diagnostics := CompileModuleFile(mainPath)
			if len(diagnostics) != 1 || diagnostics[0].Code != tc.code {
				t.Fatalf("diagnostics: %+v, want %s", diagnostics, tc.code)
			}
		})
	}
}

func TestCompileModuleImportsPublicIntegerConstants(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, "module app\nimport \"values\"\nconst Copy: i32 = values.Answer\nfn main() -> i32 { return Copy + values.value() + values.identity(1) }\n")
	writeSource(t, filepath.Join(dir, "values", "values.vx"), "module values\nconst Base: i32 = 40\npub const Answer: i32 = Base + 2\npub fn value() -> i32 { return Answer }\npub fn identity(Answer: i32) -> i32 { return Answer }\npub fn nested() -> i32 { if true { let Answer: i32 = 7 }; return Answer }\n")
	_, ir, diagnostics := CompileModuleFile(mainPath)
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "ret i32 42") {
		t.Fatalf("imported constant was not folded into generated code:\n%s", ir)
	}
}

func TestCompileModuleImportsPublicTypeAliases(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, "module app\nimport \"numbers\"\nfn main() -> numbers.Count { let value: numbers.Count = numbers.identity(42); return value }\n")
	writeSource(t, filepath.Join(dir, "numbers", "numbers.vx"), "module numbers\npub type Count = i32\npub type UserCount = Count\npub fn identity(value: UserCount) -> Count { return value }\n")
	_, ir, diagnostics := CompileModuleFile(mainPath)
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "define i32 @vex.vex_m_7_numbers_f8_identity(ptr %closure.env, i32") {
		t.Fatalf("imported type aliases did not resolve to i32:\n%s", ir)
	}
}

func TestCheckModuleImportsPublicInterfaceSignatures(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, "module app\nimport \"display\" as d\nfn render(value: d.Display) {}\n")
	writeSource(t, filepath.Join(dir, "display", "display.vx"), "module display\npub interface Display { fn display(self: ref Self) -> str }\n")
	_, diagnostics := CheckModuleFile(mainPath)
	if len(diagnostics) != 0 {
		t.Fatalf("public interface signature import failed: %+v", diagnostics)
	}
}

func TestCheckModuleRejectsPrivateImportedInterface(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, "module app\nimport \"display\" as d\nfn render(value: d.Display) {}\n")
	writeSource(t, filepath.Join(dir, "display", "display.vx"), "module display\ninterface Display { fn display(self: ref Self) -> str }\n")
	_, diagnostics := CheckModuleFile(mainPath)
	found := false
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-MOD018" {
			found = true
		}
	}
	if !found {
		t.Fatalf("private imported interface was accepted: %+v", diagnostics)
	}
}

func TestCompileModuleLoadsImportedInherentImplMethods(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, "module app\nimport \"types\"\nfn main() -> i32 { let counter = types.Counter {}; return counter.current() }\n")
	writeSource(t, filepath.Join(dir, "types", "types.vx"), "module types\npub struct Counter {}\nimpl Counter { pub fn current(self: ref Counter) -> i32 { return 7 } }\n")
	_, ir, diagnostics := CompileModuleFile(mainPath)
	if len(diagnostics) != 0 {
		t.Fatalf("imported inherent impl failed to check: %+v", diagnostics)
	}
	if !strings.Contains(string(ir), "call i32 @vex.__vex_method_") {
		t.Fatalf("imported inherent method missing from LLVM IR:\n%s", ir)
	}
}

func TestCheckModuleRejectsInherentImplForImportedType(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, "module app\nimport \"types\" as t\nimpl t.Counter { fn extra(self: ref t.Counter) {} }\n")
	writeSource(t, filepath.Join(dir, "types", "types.vx"), "module types\npub struct Counter {}\n")
	_, diagnostics := CheckModuleFile(mainPath)
	found := false
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T087" {
			found = true
		}
	}
	if !found {
		t.Fatalf("inherent method extension for imported type was accepted: %+v", diagnostics)
	}
}

func TestCheckModuleRejectsPrivateImportedMethodCall(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, "module app\nimport \"types\"\nfn main() -> i32 { let counter = types.Counter {}; return counter.hidden() }\n")
	writeSource(t, filepath.Join(dir, "types", "types.vx"), "module types\npub struct Counter {}\nimpl Counter { fn hidden(self: ref Counter) -> i32 { return 1 } }\n")
	_, diagnostics := CheckModuleFile(mainPath)
	found := false
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T089" {
			found = true
		}
	}
	if !found {
		t.Fatalf("private imported method call was accepted: %+v", diagnostics)
	}
}

func TestCompileModuleImportsPublicEnumAndMatches(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, `module app
import "colors"
fn main() -> i32 {
    let color: colors.Color = colors.Color.Green
    match color {
        colors.Color.Red => { return 0 },
        colors.Color.Green => { return colors.code(color) },
    }
}
`)
	writeSource(t, filepath.Join(dir, "colors", "colors.vx"), `module colors
pub enum Color { Red, Green }
pub fn code(color: Color) -> i32 {
    match color {
        Color.Red => { return 1 },
        Color.Green => { return 2 },
    }
}
`)
	_, ir, diagnostics := CompileModuleFile(mainPath)
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"@vex.vex_m_6_colors_f4_code", "icmp eq i32"} {
		if !strings.Contains(string(ir), want) {
			t.Errorf("LLVM IR missing %q:\n%s", want, ir)
		}
	}
}

func TestPayloadEnumSourceCompilesThroughBackend(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, `module app
enum Message { Text(str) }
fn main() { let message = Message.Text("hello") }
`)
	_, ir, diagnostics := CompileModuleFile(mainPath)
	if len(ir) == 0 || len(diagnostics) != 0 {
		t.Fatalf("payload enum should compile through LLVM: IR=%q diagnostics=%+v", ir, diagnostics)
	}
	if !strings.Contains(string(ir), "%vex.enum.4d657373616765 = type") || !strings.Contains(string(ir), "insertvalue %vex.enum.4d657373616765") {
		t.Fatalf("payload enum LLVM aggregate or constructor missing:\n%s", ir)
	}
	writeSource(t, mainPath, `module app
import "messages"
fn main() { let message: messages.Message = messages.Message.Text("hello") }
`)
	writeSource(t, filepath.Join(dir, "messages", "messages.vx"), `module messages
pub enum Message { Text(str) }
`)
	_, ir, diagnostics = CompileModuleFile(mainPath)
	if len(ir) == 0 || len(diagnostics) != 0 {
		t.Fatalf("imported payload enum should compile through LLVM: IR=%q diagnostics=%+v", ir, diagnostics)
	}
}

func TestImportedPayloadPatternBindingShadowsModuleConstant(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, `module app
import "std/io"
import "messages"
fn main() { io.println(messages.unwrap(messages.Message.Text("payload"))) }
`)
	writeSource(t, filepath.Join(dir, "messages", "messages.vx"), `module messages
pub enum Message { Empty, Text(str) }
const text: str = "wrong"
const Text: str = "also wrong"
const Empty: str = "still wrong"
const other: str = "not the enum"
pub fn unwrap(message: Message) -> str {
    match message {
        Message.Empty => { return "empty" },
        Message.Text(text) => { return text },
        other => { let copy = other; return "other" },
    }
}
`)
	_, ir, diagnostics := CompileModuleFile(mainPath)
	if len(ir) == 0 || len(diagnostics) != 0 {
		t.Fatalf("imported payload binding should shadow a module constant: IR=%q diagnostics=%+v", ir, diagnostics)
	}
	if !strings.Contains(string(ir), "extractvalue %vex.enum.") {
		t.Fatalf("imported payload binding did not lower to a field extraction:\n%s", ir)
	}
}

func TestImportedExpressionMatchRewritesBindingsWithoutConstants(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, `module app
import "messages"
fn main() { let result = messages.unwrapExpression(messages.Message.Text("payload")) }
`)
	writeSource(t, filepath.Join(dir, "messages", "messages.vx"), `module messages
pub enum Message { Empty, Text(str) }
const text: str = "wrong"
const Text: str = "also wrong"
const Empty: str = "still wrong"
pub fn unwrapExpression(message: Message) -> str {
    return match message {
        Message.Empty => "empty",
        Message.Text(text) => text,
    }
}
`)
	_, ir, diagnostics := CompileModuleFile(mainPath)
	if len(ir) == 0 || len(diagnostics) != 0 {
		t.Fatalf("imported expression match should compile: IR=%q diagnostics=%+v", ir, diagnostics)
	}
	if !strings.Contains(string(ir), "extractvalue %vex.enum.") {
		t.Fatalf("imported expression match did not extract its payload:\n%s", ir)
	}
}

func TestImportedConditionalExpressionPreservesBranchBindings(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, `module app
import "numbers"
fn main() -> i32 { return numbers.choose(true, 41) }
`)
	writeSource(t, filepath.Join(dir, "numbers", "numbers.vx"), `module numbers
const next: i32 = 99
pub fn choose(flag: bool, value: i32) -> i32 {
    return if flag {
        let next = value + 1
        next
    } else {
        value
    }
}

`)
	_, ir, diagnostics := CompileModuleFile(mainPath)
	if len(ir) == 0 || len(diagnostics) != 0 {
		t.Fatalf("imported conditional expression should compile: IR=%q diagnostics=%+v", ir, diagnostics)
	}
	if strings.Contains(string(ir), "i32 99") || !strings.Contains(string(ir), "llvm.sadd.with.overflow.i32") {
		t.Fatalf("branch-local binding was replaced by the module constant:\n%s", ir)
	}
}

func TestImportedMatchGuardPreservesPayloadBindingShadow(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, `module app
import "events"
fn main() -> i32 { return events.positive(events.Event.Number(5)) }
`)
	writeSource(t, filepath.Join(dir, "events", "events.vx"), `module events
pub enum Event { Number(i32), Empty }
const number: i32 = 99
pub fn positive(event: Event) -> i32 {
    return match event {
        Event.Number(number) if number > 0 => number,
        Event.Number(_) => 0,
        Event.Empty => -1,
    }
}
`)
	_, ir, diagnostics := CompileModuleFile(mainPath)
	if len(ir) == 0 || len(diagnostics) != 0 {
		t.Fatalf("imported match guard should compile: IR=%q diagnostics=%+v", ir, diagnostics)
	}
	if strings.Contains(string(ir), "i32 99") || !strings.Contains(string(ir), "icmp sgt i32") {
		t.Fatalf("guard payload binding was replaced by the module constant:\n%s", ir)
	}
}

func TestCompileModuleRejectsPrivateImportedEnum(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, `module app
import "colors"
fn main() -> colors.Color { return colors.Color.Red }
`)
	writeSource(t, filepath.Join(dir, "colors", "colors.vx"), "module colors\nenum Color { Red }\n")
	_, _, diagnostics := CompileModuleFile(mainPath)
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-MOD018" {
		t.Fatalf("diagnostics: %+v, want private enum diagnostic", diagnostics)
	}
}

func TestCompileModuleRejectsPrivateImportedTypeAlias(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, "module app\nimport \"numbers\"\nfn main() -> numbers.Count { return 1 }\n")
	writeSource(t, filepath.Join(dir, "numbers", "numbers.vx"), "module numbers\ntype Count = i32\n")
	_, _, diagnostics := CompileModuleFile(mainPath)
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-MOD018" {
		t.Fatalf("diagnostics: %+v, want private type alias diagnostic", diagnostics)
	}
}

func TestCompileModuleRejectsPrivateImportedConstants(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, "module app\nimport \"values\"\nfn main() -> i32 { return values.Secret }\n")
	writeSource(t, filepath.Join(dir, "values", "values.vx"), "module values\nconst Secret: i32 = 42\n")
	_, _, diagnostics := CompileModuleFile(mainPath)
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-MOD012" {
		t.Fatalf("diagnostics: %+v, want private constant access diagnostic", diagnostics)
	}
}

func TestCompileModuleResolvesNestedImportsAndSharedDependencies(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, "module app\nimport \"left\"\nimport \"right\"\nfn main() -> i32 { return left.value() + right.value() }\n")
	writeSource(t, filepath.Join(dir, "left", "left.vx"), "module left\nimport \"shared\"\nimport \"left/internal/ops\" as ops\npub fn value() -> i32 { return ops.add(shared.value(), 1) }\n")
	writeSource(t, filepath.Join(dir, "right", "right.vx"), "module right\nimport \"shared\"\npub fn value() -> i32 { return shared.value() + 2 }\n")
	writeSource(t, filepath.Join(dir, "shared", "shared.vx"), "module shared\npub fn value() -> i32 { return 39 }\n")
	writeSource(t, filepath.Join(dir, "left", "internal", "ops", "ops.vx"), "module ops\nimport \"shared\"\npub fn add(a: i32, b: i32) -> i32 { return a + b + shared.value() - 39 }\n")

	files, ir, diagnostics := CompileModuleFile(mainPath)
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics: %+v", diagnostics)
	}
	if _, ok := files.Get(filepath.Join(dir, "shared", "shared.vx")); !ok {
		t.Fatal("shared dependency was not loaded")
	}
	if _, ok := files.Get(filepath.Join(dir, "left", "internal", "ops", "ops.vx")); !ok {
		t.Fatal("nested module was not loaded")
	}
	if strings.Count(string(ir), "define i32 @vex.vex_m_6_shared_f5_value(ptr %closure.env)") != 1 {
		t.Fatalf("shared module was emitted more than once or not emitted:\n%s", ir)
	}
}

func TestLoadProjectRejectsImportGraphErrors(t *testing.T) {
	for _, tc := range []struct {
		name, main, extraPath, extra, extra2Path, extra2, code, message string
	}{
		{
			name: "cycle", main: "module app\nimport \"a\"\nfn main() {}\n",
			extraPath: "a/a.vx", extra: "module a\nimport \"b\"\n",
			extra2Path: "b/b.vx", extra2: "module b\nimport \"a\"\n",
			code: "VX-MOD009", message: "a -> b -> a",
		},
		{
			name: "traversal", main: "module app\nimport \"../outside\"\nfn main() {}\n",
			code: "VX-MOD006", message: "invalid local module path",
		},
		{
			name: "missing", main: "module app\nimport \"not_here\"\nfn main() {}\n",
			code: "VX-MOD004", message: "was not found",
		},
		{
			name: "incorrect_case", main: "module app\nimport \"Math\"\nfn main() {}\n",
			extraPath: "math/math.vx", extra: "module math\npub fn f() -> i32 { return 1 }\n",
			code: "VX-MOD004", message: "incorrect path casing",
		},
		{
			name: "internal_outside_parent", main: "module app\nimport \"parent/internal/secret\"\nfn main() {}\n",
			extraPath: "parent/internal/secret/secret.vx", extra: "module secret\npub fn f() -> i32 { return 1 }\n",
			code: "VX-MOD008", message: "internal to \"parent\"",
		},
		{
			name: "builtin_alias_collision", main: "module app\nimport \"std/io\" as same\nimport \"math\" as same\nfn main() {}\n",
			extraPath: "math/math.vx", extra: "module math\npub fn f() -> i32 { return 1 }\n",
			code: "VX-MOD007", message: "duplicate import alias",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			mainPath := filepath.Join(dir, "main.vx")
			writeSource(t, mainPath, tc.main)
			if tc.extraPath != "" {
				writeSource(t, filepath.Join(dir, filepath.FromSlash(tc.extraPath)), tc.extra)
			}
			if tc.extra2Path != "" {
				writeSource(t, filepath.Join(dir, filepath.FromSlash(tc.extra2Path)), tc.extra2)
			}
			_, _, diagnostics := CompileModuleFile(mainPath)
			if len(diagnostics) == 0 || diagnostics[0].Code != tc.code || !strings.Contains(diagnostics[0].Message, tc.message) {
				t.Fatalf("diagnostics: %+v, want code %s containing %q", diagnostics, tc.code, tc.message)
			}
		})
	}
}

func TestLoadProjectRejectsSymlinkImportDirectory(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, "module app\nimport \"linked\"\nfn main() {}\n")
	outside := filepath.Join(t.TempDir(), "outside")
	writeSource(t, filepath.Join(outside, "outside.vx"), "module linked\npub fn value() -> i32 { return 1 }\n")
	link := filepath.Join(dir, "linked")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink creation is unavailable: %v", err)
	}
	_, _, diagnostics := CompileModuleFile(mainPath)
	if len(diagnostics) == 0 || diagnostics[0].Code != "VX-MOD004" || !strings.Contains(diagnostics[0].Message, "symbolic link") {
		t.Fatalf("diagnostics: %+v, want a symlink traversal error", diagnostics)
	}
}

func TestInternalModuleCanBeImportedByItsParent(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, "module app\nimport \"parent\"\nfn main() -> i32 { return parent.value() }\n")
	writeSource(t, filepath.Join(dir, "parent", "parent.vx"), "module parent\nimport \"parent/internal/secret\"\npub fn value() -> i32 { return secret.value() }\n")
	writeSource(t, filepath.Join(dir, "parent", "internal", "secret", "secret.vx"), "module secret\npub fn value() -> i32 { return 42 }\n")
	_, _, diagnostics := CompileModuleFile(mainPath)
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics: %+v", diagnostics)
	}
}

func TestLoadedProjectFrontendCanRunMoreThanOnce(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, "module app\nimport \"math\"\nfn main() -> i32 { return math.double(21) }\n")
	writeSource(t, filepath.Join(dir, "math", "math.vx"), "module math\npub fn double(n: i32) -> i32 { return n + n }\n")
	project, diagnostics := LoadProject(mainPath)
	if len(diagnostics) != 0 {
		t.Fatalf("load diagnostics: %+v", diagnostics)
	}
	for i := 0; i < 2; i++ {
		program, _, diagnostics := FrontendProject(project)
		if len(diagnostics) != 0 {
			t.Fatalf("frontend pass %d diagnostics: %+v", i+1, diagnostics)
		}
		if len(program.Declarations) != 2 {
			t.Fatalf("frontend pass %d declarations = %d, want 2", i+1, len(program.Declarations))
		}
	}
}

func TestLoadProjectWithOverlaysUsesOpenImportedSource(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	helperPath := filepath.Join(dir, "helpers", "helpers.vx")
	writeSource(t, mainPath, "module app\nimport \"helpers\"\nfn main() -> i32 { return helpers.answer() }\n")
	writeSource(t, helperPath, "module helpers\npub fn answer() -> i32 { return 42 }\n")
	openHelper := []byte("module helpers\npub fn answer() -> i32 { return 43 }\n")
	project, diagnostics := LoadProjectWithOverlays(mainPath, map[string][]byte{helperPath: openHelper})
	if len(diagnostics) != 0 {
		t.Fatalf("load diagnostics: %+v", diagnostics)
	}
	loadedHelper, ok := project.Files.Get(helperPath)
	if !ok {
		t.Fatalf("imported file %s is missing from loaded project", helperPath)
	}
	if string(loadedHelper.Text) != string(openHelper) {
		t.Fatalf("loaded imported file = %q, want open buffer %q", loadedHelper.Text, openHelper)
	}
	_, _, diagnostics = FrontendProject(project)
	if len(diagnostics) != 0 {
		t.Fatalf("frontend diagnostics: %+v", diagnostics)
	}
}

func TestLoadProjectWithOverlaysEnforcesProjectByteLimit(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, "module app\nfn main() {}\n")
	project, diagnostics := LoadProjectWithOverlays(mainPath, map[string][]byte{mainPath: make([]byte, maxModuleBytes+1)})
	if project == nil || !HasErrors(diagnostics) || diagnostics[0].Code != "VX-MOD010" {
		t.Fatalf("oversized root overlay: project=%v diagnostics=%+v, want VX-MOD010", project != nil, diagnostics)
	}
}

func TestReadModuleSourceEnforcesByteLimit(t *testing.T) {
	got, err := readBoundedModuleSource(strings.NewReader("four"), 4)
	if err != nil || string(got) != "four" {
		t.Fatalf("exact limit: data=%q err=%v", got, err)
	}
	if _, err := readBoundedModuleSource(strings.NewReader("oversized"), 4); !errors.Is(err, errModuleByteLimit) {
		t.Fatalf("over limit error = %v, want byte-limit error", err)
	}
}

func TestImportedOrPatternKeepsQualifiedVariants(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	writeSource(t, mainPath, `module app
import "colors"
fn main() -> i32 { return colors.code(colors.Color.Blue) }
`)
	writeSource(t, filepath.Join(dir, "colors", "colors.vx"), `module colors
pub enum Color { Red, Blue, Green }
const Blue: i32 = 99
pub fn code(color: Color) -> i32 {
    return match color { Color.Red | Color.Blue => 1, Color.Green => 2 }
}
`)
	_, ir, diagnostics := CompileModuleFile(mainPath)
	if len(ir) == 0 || len(diagnostics) != 0 {
		t.Fatalf("imported or-pattern should compile: IR=%q diagnostics=%+v", ir, diagnostics)
	}
	if strings.Contains(string(ir), "i32 99") {
		t.Fatalf("unqualified enum alternative was rewritten to a module constant:\n%s", ir)
	}
}
