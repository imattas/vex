package sema

import (
	"os"
	"strings"
	"testing"
	"vex/compiler/lexer"
	"vex/compiler/parser"
	"vex/compiler/source"
)

func FuzzCheckArbitrarySource(f *testing.F) {
	for _, seed := range []string{
		"module main\nfn main() {}",
		"module main\nenum E<T> { Empty, Data(T) }\nfn f(x: (bool, E<i32>)) -> i32 { return match x { (true, Data(3)) => 1, (_, Empty) => 0, _ => -1 } }",
		"module main\nstruct S { value: i32 }\nfn f(x: S) { match x { S { value: value } => {} } }",
		"module broken\nfn (",
		"/* unterminated",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, input []byte) {
		if len(input) > 32*1024 {
			t.Skip()
		}
		sourceFile := source.New("fuzz.vx", input)
		tokens, _ := lexer.Lex(sourceFile)
		program, _ := parser.Parse(tokens)
		_, _ = Check(program)
	})
}

func checkText(text string) []Diagnostic {
	return checkTextWithOptions(text, CheckOptions{})
}

func checkTextWithOptions(text string, options CheckOptions) []Diagnostic {
	tokens, lexErrors := lexer.Lex(source.New("test.vx", []byte(text)))
	if len(lexErrors) != 0 {

		panic(lexErrors)
	}
	program, parseErrors := parser.Parse(tokens)
	if len(parseErrors) != 0 {

		return []Diagnostic{{Code: "TEST", Message: parseErrors[0].Message}}
	}
	_, diagnostics := CheckWithOptions(program, options)
	return diagnostics
}

func TestSemanticCheckerAcceptsMaximumBinaryExpressionChain(t *testing.T) {
	expression := "0" + strings.Repeat(" + 0", 512)
	diagnostics := checkText("module main\nfn value() -> int { return " + expression + " }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("maximum supported binary expression chain diagnostics: %+v", diagnostics)
	}
}

func TestTupleDestructuringBindings(t *testing.T) {
	valid := `module main
fn sum(pair: (i32, (i32, bool))) -> i32 {
    let (left, (right, _)): (i32, (i32, bool)) = pair
    return left + right
}

fn bump(pair: (i32, i32)) -> i32 {
    var (left, right) = pair
    left += 1
    return left + right
}
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("irrefutable tuple bindings rejected: %+v", diagnostics)
	}
	for _, tc := range []struct {
		name, source, code string
	}{
		{"duplicate names", "module main\nfn f(pair: (i32, i32)) { let (same, same) = pair }\n", "VX-T070"},
		{"refutable literal", "module main\nfn f(pair: (bool, i32)) { let (true, value) = pair }\n", "VX-T069"},
		{"wrong arity", "module main\nfn f(pair: (i32, i32)) { let (first, second, third) = pair }\n", "VX-T069"},
		{"uninitialized destructuring var", "module main\nfn f() { var (left, right): (i32, i32) }\n", "VX-T028"},
		{"annotation mismatch", "module main\nfn f(pair: (i32, i32)) { let (left, right): (i32, bool) = pair }\n", "VX-T027"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if diagnostics := checkText(tc.source); !hasDiagnostic(diagnostics, tc.code) {
				t.Fatalf("diagnostics = %+v, expected %s", diagnostics, tc.code)
			}
		})
	}
}

func TestLintWarnsForUnusedLocals(t *testing.T) {
	text := "module main\nenum Choice { Empty, Data(i32) }\nfn used() -> i32 { let unused = 1; let used: i32 = 2; return used }\nfn assigned() { var overwritten: i32 = 0i32; overwritten = 1i32 }\nfn ignored() { let _ = 3 }\nfn parameter(unusedParameter: i32, usedParameter: i32) -> i32 { return usedParameter }\nfn loops(values: [1]i32) { for index in 0..2 { let _ = 0 }; for item in values { let _ = 0 } }\nfn consumed(values: [1]i32, choice: Choice) -> i32 { for item in values { let _ = item }; return match choice { Choice.Data(payload) => payload, Choice.Empty => 0 } }\nfn patterns(value: Choice) { match value { Choice.Data(payload) => {}, Choice.Empty => {} } }\n"
	if diagnostics := checkText(text); hasDiagnostic(diagnostics, "VX-T092") {
		t.Fatalf("ordinary semantic checking enabled opt-in unused-local warnings: %+v", diagnostics)
	}
	diagnostics := checkTextWithOptions(text, CheckOptions{WarnUnusedLocals: true})
	var names []string
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T092" {
			names = append(names, diagnostic.Message)
		}
	}
	want := []string{"unused local 'unused'", "unused local 'overwritten'", "unused local 'unusedParameter'", "unused local 'index'", "unused local 'item'", "unused local 'payload'"}
	if strings.Join(names, "\n") != strings.Join(want, "\n") {
		t.Fatalf("unused-local warnings = %v, want %v; all diagnostics: %+v", names, want, diagnostics)
	}
}

func TestStdTestingAssertRequiresOneBooleanAndMarksImportUsed(t *testing.T) {
	valid := `module main
import "std/testing" as check
fn main() { check.assert(1 < 2) }
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("valid testing.assert rejected: %+v", diagnostics)
	}
	if diagnostics := checkTextWithOptions(valid, CheckOptions{WarnUnusedLocals: true}); hasDiagnostic(diagnostics, "VX-T093") {
		t.Fatalf("used std/testing import reported unused: %+v", diagnostics)
	}
	defaultAlias := "module main\nimport \"std/testing\"\nfn main() { testing.assert(true) }\n"
	if diagnostics := checkText(defaultAlias); len(diagnostics) != 0 {
		t.Fatalf("default std/testing alias rejected: %+v", diagnostics)
	}
	if diagnostics := checkTextWithOptions(defaultAlias, CheckOptions{WarnUnusedLocals: true}); hasDiagnostic(diagnostics, "VX-T093") {
		t.Fatalf("used default std/testing import reported unused: %+v", diagnostics)
	}
	for _, tc := range []struct{ name, source, code string }{
		{"wrong type", "module main\nimport \"std/testing\"\nfn main() { testing.assert(\"yes\") }\n", "VX-T027"},
		{"wrong arity", "module main\nimport \"std/testing\"\nfn main() { testing.assert() }\n", "VX-T020"},
		{"too many arguments", "module main\nimport \"std/testing\"\nfn main() { testing.assert(true, false) }\n", "VX-T020"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if diagnostics := checkText(tc.source); !hasDiagnostic(diagnostics, tc.code) {
				t.Fatalf("diagnostics = %+v, expected %s", diagnostics, tc.code)
			}
		})
	}
}

func TestUnimplementedDraftStdlibModuleIsRejected(t *testing.T) {
	diagnostics := checkText(`module main
import "std/fmt"
fn main() {}
`)
	if !hasDiagnostic(diagnostics, "VX-T030") {
		t.Fatalf("unimplemented draft standard-library module must be rejected: %+v", diagnostics)
	}
}

func TestStdMathExplicitIntegerOperations(t *testing.T) {
	valid := `module main
import "std/math" as arithmetic
fn wrap(a: i8, b: i8) -> i8 { return arithmetic.wrapping_add(a, b) }
fn checked(a: u128, b: u128) -> Option<u128> { return arithmetic.checked_add(a, b) }
fn saturating(a: i32, b: i32) -> i32 { return arithmetic.saturating_add(a, b) }
fn sub(a: i64, b: i64) -> Option<i64> { return arithmetic.checked_sub(a, b) }
fn mul(a: u8, b: u8) -> u8 { return arithmetic.saturating_mul(a, b) }
fn bytes(a: byte, b: byte) -> byte { return arithmetic.wrapping_add(a, b) }
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("valid std.math calls rejected: %+v", diagnostics)
	}
}

func TestStdMathRejectsImplicitConversionsAndUnsupportedOperands(t *testing.T) {
	tests := []struct {
		name, source, code string
	}{
		{name: "mixed widths", code: "VX-T027", source: `module main
import "std/math"
fn bad(a: i32, b: u32) -> i32 { return math.wrapping_add(a, b) }
`},
		{name: "float", code: "VX-T021", source: `module main
import "std/math"
fn bad(a: f64, b: f64) -> f64 { return math.wrapping_add(a, b) }
`},
		{name: "wrong arity", code: "VX-T020", source: `module main
import "std/math"
fn bad(a: i32) -> i32 { return math.wrapping_add(a) }
`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if diagnostics := checkText(test.source); !hasDiagnostic(diagnostics, test.code) {
				t.Fatalf("diagnostics = %+v, expected %s", diagnostics, test.code)
			}
		})
	}
}

func TestStdIOReadSomeRequiresMutableByteSlice(t *testing.T) {
	valid := `module main
import "std/io" as input
fn read_into(buffer: []mut byte) -> Result<u64, i32> { return input.read_some(buffer) }
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("io.read_some rejected mutable byte slice: %+v", diagnostics)
	}
	for _, invalid := range []struct{ source, code string }{
		{`module main
import "std/io"
fn read_from(buffer: []byte) { let result = io.read_some(buffer) }
`, "VX-T021"},
		{`module main
import "std/io"
fn read_from(buffer: []mut i32) { let result = io.read_some(buffer) }
`, "VX-T021"},
		{`module main
import "std/io"
fn read_from(buffer: []mut byte) { let result = io.read_some() }
`, "VX-T020"},
	} {
		if diagnostics := checkText(invalid.source); !hasDiagnostic(diagnostics, invalid.code) {
			t.Errorf("invalid io.read_some diagnostics = %+v, want %s", diagnostics, invalid.code)
		}
	}
}

func TestStdFSRemoveFileIsTypedAndExplicit(t *testing.T) {
	valid := `module main
import "std/fs" as filesystem
fn remove(path: []byte) -> Result<void, i32> { return filesystem.remove_file(path) }
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("fs.remove_file rejected a valid byte path: %+v", diagnostics)
	}
	for _, invalid := range []struct{ source, code string }{
		{`module main
import "std/fs"
fn remove() { let result = fs.remove_file() }
`, "VX-T020"},
		{`module main
import "std/fs"
fn remove() { let result = fs.remove_file("file.txt") }
`, "VX-T027"},
	} {
		if diagnostics := checkText(invalid.source); !hasDiagnostic(diagnostics, invalid.code) {
			t.Errorf("invalid fs.remove_file diagnostics = %+v, want %s", diagnostics, invalid.code)
		}
	}
}

func TestStdIOWriteAllIsTypedAndExplicit(t *testing.T) {
	valid := `module main
import "std/io" as output
fn write(message: str) -> Result<void, i32> { return output.write_all(message) }
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("io.write_all rejected valid stdout write: %+v", diagnostics)
	}
	for _, invalid := range []struct{ source, code string }{
		{`module main
import "std/io"
fn write() { let result = io.write_all() }
`, "VX-T020"},
		{`module main
import "std/io"
fn write() { let result = io.write_all(42) }
`, "VX-T021"},
	} {
		if diagnostics := checkText(invalid.source); !hasDiagnostic(diagnostics, invalid.code) {
			t.Errorf("invalid io.write_all diagnostics = %+v, want %s", diagnostics, invalid.code)
		}
	}
}

func TestStdIOWriteAllBytesIsTypedAndExplicit(t *testing.T) {
	valid := `module main
import "std/io" as output
fn write(bytes: []byte) -> Result<void, i32> { return output.write_all_bytes(bytes) }
fn write_mutable_source() -> Result<void, i32> {
    var bytes: [1]byte = [0]
    return output.write_all_bytes(bytes[..])
}
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("io.write_all_bytes rejected valid byte-slice output: %+v", diagnostics)
	}
	for _, invalid := range []struct{ source, code string }{
		{`module main
import "std/io"
fn write() { let result = io.write_all_bytes() }
`, "VX-T020"},
		{`module main
import "std/io"
fn write() { let result = io.write_all_bytes("text") }
`, "VX-T021"},
		{`module main
import "std/io"
fn write() { let result = io.write_all_bytes(42) }
`, "VX-T021"},
		{`module main
import "std/io"
fn write(bytes: []mut byte) { let result = io.write_all_bytes(bytes) }
`, "VX-T021"},
	} {
		if diagnostics := checkText(invalid.source); !hasDiagnostic(diagnostics, invalid.code) {
			t.Errorf("invalid io.write_all_bytes diagnostics = %+v, want %s", diagnostics, invalid.code)
		}
	}
}

func TestStdIOWriteAllStderrIsTypedAndExplicit(t *testing.T) {
	valid := `module main
import "std/io" as output
fn write(message: str) -> Result<void, i32> { return output.write_all_stderr(message) }
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("io.write_all_stderr rejected a valid string write: %+v", diagnostics)
	}
	for _, invalid := range []struct{ source, code string }{
		{`module main
import "std/io"
fn write() { let result = io.write_all_stderr() }
`, "VX-T020"},
		{`module main
import "std/io"
fn write() { let result = io.write_all_stderr(42) }
`, "VX-T021"},
	} {
		if diagnostics := checkText(invalid.source); !hasDiagnostic(diagnostics, invalid.code) {
			t.Errorf("invalid io.write_all_stderr diagnostics = %+v, want %s", diagnostics, invalid.code)
		}
	}
}

func TestStdOSArgumentAccessUsesExplicitByteSlices(t *testing.T) {
	valid := `module main
import "std/os" as process
fn count() -> u64 { return process.argument_count() }
fn get(index: u64) -> Option<[]byte> { return process.argument(index) }
fn env(name: []byte) -> Option<[]byte> { return process.environment(name) }
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("std.os argument API rejected its explicit byte-slice types: %+v", diagnostics)
	}
	if diagnostics := checkTextWithOptions(valid, CheckOptions{WarnUnusedLocals: true}); hasDiagnostic(diagnostics, "VX-T093") {
		t.Fatalf("used std/os import reported unused: %+v", diagnostics)
	}
	for _, invalid := range []struct{ source, code string }{
		{`module main
import "std/os"
fn bad() { let count = os.argument_count(1u64) }
`, "VX-T020"},
		{`module main
import "std/os"
fn bad() { let value = os.argument() }
`, "VX-T020"},
		{`module main
import "std/os"
fn bad() { let value = os.argument(1i32) }
`, "VX-T027"},
		{`module main
import "std/os"
fn bad() { let value = os.environment("HOME") }
`, "VX-T027"},
		{`module main
import "std/os"
fn bad() { let value = os.environment() }
`, "VX-T020"},
		{`module main
import "std/os"
fn bad() { let value = os.environment(42) }
`, "VX-T025"},
	} {
		if diagnostics := checkText(invalid.source); !hasDiagnostic(diagnostics, invalid.code) {
			t.Errorf("invalid std.os diagnostics = %+v, want %s", diagnostics, invalid.code)
		}
	}
}

func TestStdFSReadFileUsesBoundedBytePathsAndResults(t *testing.T) {
	valid := `module main
import "std/fs" as files
fn read(path: []byte, limit: u64) -> Result<[]byte, i32> { return files.read_file(path, limit) }
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("std.fs.read_file rejected byte paths and an explicit limit: %+v", diagnostics)
	}
	if diagnostics := checkTextWithOptions(valid, CheckOptions{WarnUnusedLocals: true}); hasDiagnostic(diagnostics, "VX-T093") {
		t.Fatalf("used std/fs import reported unused: %+v", diagnostics)
	}
	for _, invalid := range []struct{ source, code string }{
		{`module main
import "std/fs"
fn bad() { let result = fs.read_file() }
`, "VX-T020"},
		{`module main
import "std/fs"
fn bad() { let result = fs.read_file("path", 1u64) }
`, "VX-T027"},
		{`module main
import "std/fs"
fn bad(path: []byte) { let result = fs.read_file(path, 1i32) }
`, "VX-T027"},
	} {
		if diagnostics := checkText(invalid.source); !hasDiagnostic(diagnostics, invalid.code) {
			t.Errorf("invalid std.fs.read_file diagnostics = %+v, want %s", diagnostics, invalid.code)
		}
	}
}

func TestStdFSWriteFileUsesExplicitByteSlices(t *testing.T) {
	diagnostics := checkText(`module main
import "std/fs" as files
fn write(path: []byte, contents: []byte) -> Result<void, i32> { return files.write_file(path, contents) }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("std.fs.write_file rejected byte slices: %+v", diagnostics)
	}
}

func TestStdFSWriteFileRejectsWrongArityAndTypes(t *testing.T) {
	for _, test := range []struct {
		name, source, code string
	}{
		{"arity", `module main
import "std/fs"
fn bad() { let result = fs.write_file(b"path") }
`, "VX-T020"},
		{"path type", `module main
import "std/fs"
fn bad(data: []byte) { let result = fs.write_file("path", data) }
`, "VX-T027"},
		{"data type", `module main
import "std/fs"
fn bad(path: []byte) { let result = fs.write_file(path, "text") }
`, "VX-T027"},
	} {
		t.Run(test.name, func(t *testing.T) {
			diagnostics := checkText(test.source)
			for _, diagnostic := range diagnostics {
				if diagnostic.Code == test.code {
					return
				}
			}
			t.Fatalf("std.fs.write_file %s diagnostics = %+v, want %s", test.name, diagnostics, test.code)
		})
	}
}

func TestStdCryptoRandomBytesRequiresMutableByteSlice(t *testing.T) {
	valid := `module main
import "std/crypto" as secure
fn fill(buffer: []mut byte) -> Result<void, i32> { return secure.random_bytes(buffer) }
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("std.crypto.random_bytes rejected mutable byte slice: %+v", diagnostics)
	}
	if diagnostics := checkTextWithOptions(valid, CheckOptions{WarnUnusedLocals: true}); hasDiagnostic(diagnostics, "VX-T093") {
		t.Fatalf("used std/crypto import reported unused: %+v", diagnostics)
	}
	for _, invalid := range []struct{ source, code string }{
		{`module main
import "std/crypto"
fn fill(buffer: []byte) { let result = crypto.random_bytes(buffer) }
`, "VX-T021"},
		{`module main
import "std/crypto"
fn fill(buffer: []mut i32) { let result = crypto.random_bytes(buffer) }
`, "VX-T021"},
		{`module main
import "std/crypto"
fn fill(buffer: []mut byte) { let result = crypto.random_bytes() }
`, "VX-T020"},
	} {
		if diagnostics := checkText(invalid.source); !hasDiagnostic(diagnostics, invalid.code) {
			t.Errorf("invalid std.crypto.random_bytes diagnostics = %+v, want %s", diagnostics, invalid.code)
		}
	}
}

func TestStdTimeClockCallsAreExplicitAndTyped(t *testing.T) {
	source := `module main
import "std/time" as clock
fn monotonic() -> i64 { return clock.monotonic_ns() }
fn wall() -> i64 { return clock.wall_time_ns() }
`
	if diagnostics := checkText(source); len(diagnostics) != 0 {
		t.Fatalf("std.time clock calls rejected: %+v", diagnostics)
	}
	if diagnostics := checkTextWithOptions(source, CheckOptions{WarnUnusedLocals: true}); hasDiagnostic(diagnostics, "VX-T093") {
		t.Fatalf("used std/time import reported unused: %+v", diagnostics)
	}
}

func TestStdTimeSleepUsesExplicitNanosecondsAndTypedErrors(t *testing.T) {
	source := `module main
import "std/time" as clock
fn pause() -> Result<void, i32> { return clock.sleep_ns(1000000u64) }
`
	if diagnostics := checkText(source); len(diagnostics) != 0 {
		t.Fatalf("std.time sleep call rejected: %+v", diagnostics)
	}
	for _, invalid := range []struct{ source, code string }{
		{`module main
import "std/time"
fn pause() { let result = time.sleep_ns(-1i64) }
`, "VX-T027"},
		{`module main
import "std/time"
fn pause() { let result = time.sleep_ns(1u64, 2u64) }
	`, "VX-T020"},
	} {
		diagnostics := checkText(invalid.source)
		if !hasDiagnostic(diagnostics, invalid.code) {
			t.Errorf("invalid std.time sleep diagnostics = %+v, want %s:\n%s", diagnostics, invalid.code, invalid.source)
		}
	}
}

func TestStdTimeDurationIsNominalAndExplicit(t *testing.T) {
	valid := `module main
import "std/time" as clock
fn make(ns: u64) -> clock.Duration { return clock.duration_ns(ns) }
fn get(value: clock.Duration) -> u64 { return clock.duration_as_ns(value) }
fn add(a: clock.Duration, b: clock.Duration) -> Option<clock.Duration> { return clock.duration_add(a, b) }
fn subtract(a: clock.Duration, b: clock.Duration) -> Option<clock.Duration> { return clock.duration_sub(a, b) }
fn pause(value: clock.Duration) -> Result<void, i32> { return clock.sleep(value) }
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("typed Duration API rejected: %+v", diagnostics)
	}
	for _, invalid := range []struct{ source, code string }{
		{`module main
import "std/time"
fn bad() -> time.Duration { return 1u64 }
`, "VX-T027"},
		{`module main
import "std/time"
fn bad() { let d = time.duration_ns(1i64) }
`, "VX-T027"},
		{`module main
import "std/time"
fn bad(d: u64) { let r = time.sleep(d) }
`, "VX-T027"},
	} {
		if diagnostics := checkText(invalid.source); !hasDiagnostic(diagnostics, invalid.code) {
			t.Errorf("invalid Duration use diagnostics = %+v, want %s", diagnostics, invalid.code)
		}
	}
}

func TestStdTextByteLengthUsesUtf8StringAndAlias(t *testing.T) {
	valid := `module main
import "std/text" as unicode_text
fn bytes(value: str) -> u64 { return unicode_text.byte_length(value) }
fn main() -> i32 { return 0 }
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("std.text byte_length rejected: %+v", diagnostics)
	}
	for _, invalid := range []string{
		`module main
import "std/text"
fn bad() { let n = text.byte_length(true) }
`,
		`module main
import "std/text"
fn bad() { let n = text.byte_length("a", "b") }
`,
	} {
		if diagnostics := checkText(invalid); !hasDiagnostic(diagnostics, "VX-T027") && !hasDiagnostic(diagnostics, "VX-T020") {
			t.Errorf("invalid std.text call diagnostics = %+v", diagnostics)
		}
	}
}

func TestStdTimeDurationDefaultImportTypeName(t *testing.T) {
	valid := `module main
import "std/time"
fn identity(value: time.Duration) -> time.Duration { return value }
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("default std.time Duration type rejected: %+v", diagnostics)
	}
	missingImport := `module main
fn identity(value: time.Duration) -> time.Duration { return value }
`
	if diagnostics := checkText(missingImport); !hasDiagnostic(diagnostics, "VX-T003") {
		t.Fatalf("Duration must require std/time import, got %+v", diagnostics)
	}
}

func TestStdTimeRejectsUnknownOperationsAndArguments(t *testing.T) {
	for _, test := range []struct{ source, code string }{
		{"module main\nimport \"std/time\"\nfn f() { time.sleep(1) }\n", "VX-T025"},
		{"module main\nimport \"std/time\"\nfn f() { time.monotonic_ns(1) }\n", "VX-T020"},
	} {
		diagnostics := checkText(test.source)
		found := false
		for _, diagnostic := range diagnostics {
			found = found || diagnostic.Code == test.code
		}
		if !found {
			t.Errorf("std.time diagnostics = %+v, want %s", diagnostics, test.code)
		}
	}
}

func TestCheckedCastAcceptsNumericConversions(t *testing.T) {
	diagnostics := checkText(`module main
fn main() {
    let narrowed: Option<i8> = checked_cast::<i8>(127i32)
    let widened: Option<i64> = checked_cast::<i64>(-5i32)
    let unsigned: Option<u8> = checked_cast::<u8>(255i32)
    let float_to_int: Option<i32> = checked_cast::<i32>(1.75f64)
    let int_to_float: Option<f32> = checked_cast::<f32>(42i32)
    let float_narrow: Option<f32> = checked_cast::<f32>(1.5f64)
}
fn infer_from_return(value: i32) -> Option<i16> { return checked_cast(value) }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("checked numeric conversions rejected: %+v", diagnostics)
	}
}

func TestCheckedCastRejectsInvalidTypesAndArity(t *testing.T) {
	for _, test := range []struct {
		text string
		code string
	}{
		{"module main\nfn main() { checked_cast::<i32>(\"x\") }\n", "VX-T090"},
		{"module main\nfn main() { checked_cast::<str>(1i32) }\n", "VX-T090"},
		{"module main\nfn main() { checked_cast::<i32>() }\n", "VX-T020"},
		{"module main\nfn main() { checked_cast::<i32>(1i32, 2i32) }\n", "VX-T020"},
	} {
		diagnostics := checkText(test.text)
		if len(diagnostics) != 1 || diagnostics[0].Code != test.code {
			t.Errorf("checked_cast diagnostics = %+v, want only %s: %s", diagnostics, test.code, test.text)
		}
	}
}

func TestLintWarnsForUnusedIOImport(t *testing.T) {
	unused := checkTextWithOptions("module main\nimport \"std/io\" as output\nfn main() {}\n", CheckOptions{WarnUnusedLocals: true})
	if !hasDiagnostic(unused, "VX-T093") {
		t.Fatalf("unused std/io import did not produce a lint warning: %+v", unused)
	}
	used := checkTextWithOptions("module main\nimport \"std/io\" as output\nfn main() { output.println(\"ready\") }\n", CheckOptions{WarnUnusedLocals: true})
	if hasDiagnostic(used, "VX-T093") {
		t.Fatalf("used std/io import was reported unused: %+v", used)
	}
}

func hasDiagnostic(diagnostics []Diagnostic, code string) bool {
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == code {
			return true
		}
	}
	return false
}
func checkedProgram(text string) (*parser.Program, *Result, []Diagnostic) {
	tokens, lexErrors := lexer.Lex(source.New("test.vx", []byte(text)))
	if len(lexErrors) != 0 {

		panic(lexErrors)
	}
	program, parseErrors := parser.Parse(tokens)
	if len(parseErrors) != 0 {

		return program, nil, []Diagnostic{{Code: "TEST", Message: parseErrors[0].Message}}
	}
	result, diagnostics := Check(program)
	return program, result, diagnostics
}
func TestAcceptsTypedFunctionAndControlFlow(t *testing.T) {
	diagnostics := checkText("module main\nfn sum(n: i32) -> i32 {\n var x: i32 = 0\n while x < n { x += 1 }\n if x == 0 { return 0 } else { return x }\n}\n")
	if len(diagnostics) != 0 {

		t.Fatalf("unexpected diagnostics: %+v", diagnostics)
	}
}

func TestChecksTupleTypeNamesAndExpectedTupleValues(t *testing.T) {
	diagnostics := checkText(`module main
type Pair = (i32, str)
fn pair() -> Pair { return (1, "value") }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("tuple type/value rejected: %+v", diagnostics)
	}
}

func TestIoPrintlnAcceptsPrimitiveDisplayTypes(t *testing.T) {
	valid := checkText(`module main
import "std/io"
fn main() {
    io.println("text")
    io.println(42u128)
    io.println(true)
    io.println('é')
    io.println(1.25f32)
    io.println(2.5)
}

`)
	if len(valid) != 0 {
		t.Fatalf("io.println rejected supported primitive values: %+v", valid)
	}
	invalid := checkText(`module main
import "std/io"
struct Point {}
fn main() { io.println(Point {}) }
`)
	if len(invalid) != 1 || invalid[0].Code != "VX-T021" {
		t.Fatalf("io.println accepted unsupported nominal formatting: %+v", invalid)
	}
}

func TestEntryPointAcceptsOnlyDisplayResultErrors(t *testing.T) {
	valid := checkText(`module main
fn main() -> Result<void, str> { return Err("failed") }
`)
	if len(valid) != 0 {
		t.Fatalf("string Result entry point rejected: %+v", valid)
	}
	for _, test := range []struct {
		name   string
		source string
	}{
		{name: "value result", source: `module main
fn main() -> Result<i32, str> { return Ok(1) }
`},
		{name: "missing display", source: `module main
struct Failure {}
fn main() -> Result<void, Failure> { return Err(Failure {}) }
`},
		{name: "wrong display signature", source: `module main
struct Failure {}
impl Failure { fn display(self: ref Failure) -> i32 { return 1 } }
fn main() -> Result<void, Failure> { return Err(Failure {}) }
`},
	} {
		t.Run(test.name, func(t *testing.T) {
			diagnostics := checkText(test.source)
			for _, diagnostic := range diagnostics {
				if diagnostic.Code == "VX-T096" {
					return
				}
			}
			t.Fatalf("invalid Result entry point was accepted: %+v", diagnostics)
		})
	}
}

func TestChecksOptionResultPropagationRules(t *testing.T) {
	valid := checkText(`module test
fn maybe() -> Option<i32> { return Some(1); }
fn use() -> Option<i32> { let value = maybe()?; return Some(value); }
fn source() -> Result<i32, str> { return Ok(1); }
fn relay() -> Result<i32, str> { let value = source()?; return Ok(value); }
fn closure() -> fn() -> Result<i32, str> {
    return fn() -> Result<i32, str> { let value = source()?; return Ok(value); }
}

`)
	if len(valid) != 0 {
		t.Fatalf("valid propagation rejected: %+v", valid)
	}
	invalid := checkText(`module test
fn maybe() -> Option<i32> { return Some(1); }
fn wrong() -> Result<i32, str> { let value = maybe()?; return Ok(value); }
fn source() -> Result<i32, str> { return Ok(1); }
fn wrong_error() -> Result<i32, i32> { let value = source()?; return Ok(value); }
fn wrong_closure_boundary() -> Option<i32> {
    let callback: fn() -> i32 = fn() -> i32 { let value = source()?; return value; }
    return Some(callback())
}
`)
	found := false
	for _, diagnostic := range invalid {
		if diagnostic.Code == "VX-T018" {
			found = true
		}
	}
	if !found {
		t.Fatalf("incompatible propagation types accepted: %+v", invalid)
	}
	closureBoundary := checkText(`module test
fn source() -> Result<i32, str> { return Err("failed"); }
fn outer() -> Option<i32> {
    let callback: fn() -> i32 = fn() -> i32 { let value = source()?; return value; }
    return Some(callback())
}
`)
	if !hasDiagnostic(closureBoundary, "VX-T018") {
		t.Fatalf("Result propagation escaped a closure boundary: %+v", closureBoundary)
	}
}

func TestRejectsGrowingRecursiveGenericEnumInstantiation(t *testing.T) {
	diagnostics := checkText(`module test
enum Grow<T> { Next(Grow<[1]T>) }
fn use(value: Grow<i32>) {}
`)
	if len(diagnostics) == 0 {
		t.Fatal("growing recursive generic enum instantiation was accepted")
	}
}

func TestChecksAndSpecializesGenericFunctions(t *testing.T) {
	diagnostics := checkText(`module test
fn identity<T>(value: T) -> T { return value; }
fn explicit() -> i32 { return identity::<i32>(7); }
fn inferred() -> i32 { return identity(8); }
fn from_context() -> i32 { let value: i32 = identity(9); return value; }
fn first<T>(items: []T) -> T { return items[0]; }
fn array_inference() -> i32 { let items: [2]i32 = [10, 20]; return first(items[..]); }
fn mutable_array_readonly_generic_view() -> i32 { var items: [2]i32 = [10, 20]; return first(items[..]); }
fn option_value<T>(value: T) -> Option<T> { return Some(value); }
fn enum_value() -> Option<i32> { return option_value(11); }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("generic identity diagnostics: %+v", diagnostics)
	}
}

func TestGenericInterfaceConstraintChecksBodyAndConcreteMethodSet(t *testing.T) {
	diagnostics := checkText(`module test
interface Display { fn display(self: ref Self) -> str }
struct Cat {}
impl Cat { fn display(self: ref Cat) -> str { return "cat" } }
fn render<T: Display>(value: ref T) -> str { return value.display() }
fn use(cat: ref Cat) -> str { return render::<Cat>(cat) }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("valid constrained generic method call rejected: %+v", diagnostics)
	}
}

func TestGenericFunctionCanRequireMultipleInterfaces(t *testing.T) {
	diagnostics := checkText(`module test
interface Display { fn display(self: ref Self) -> str }
interface Named { fn name(self: ref Self) -> str }
struct Cat {}
impl Cat {
    fn display(self: ref Cat) -> str { return "cat" }
    fn name(self: ref Cat) -> str { return "Miso" }
}
fn describe<T: Display + Named>(value: ref T) -> str { return f"{value.display()}{value.name()}" }
fn use(cat: ref Cat) -> str { return describe::<Cat>(cat) }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("generic function with multiple interface bounds rejected: %+v", diagnostics)
	}
}

func TestGenericInherentMethodCanUseInterfaceBounds(t *testing.T) {
	diagnostics := checkText(`module test
interface Display { fn display(self: ref Self) -> str }
struct Cat {}
impl Cat { fn display(self: ref Cat) -> str { return "cat" } }
struct Renderer {}
impl Renderer { fn render<T: Display>(self: ref Renderer, value: ref T) -> str { return value.display() } }
fn use(renderer: ref Renderer, cat: ref Cat) -> str { return renderer.render::<Cat>(cat) }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("generic inherent method interface constraint rejected: %+v", diagnostics)
	}
}

func TestGenericInterfaceConstraintRejectsMissingAndMismatchedMethods(t *testing.T) {
	cases := []struct {
		name, source, want string
	}{
		{
			name: "missing method",
			source: `module test
interface Display { fn display(self: ref Self) -> str }
struct Cat {}
fn render<T: Display>(value: ref T) -> str { return value.display() }
fn use(cat: ref Cat) -> str { return render::<Cat>(cat) }
`,
			want: "missing method 'display'",
		},
		{
			name: "mismatched result",
			source: `module test
interface Display { fn display(self: ref Self) -> str }
struct Cat {}
impl Cat { fn display(self: ref Cat) -> i32 { return 1 } }
fn render<T: Display>(value: ref T) -> str { return value.display() }
fn use(cat: ref Cat) -> str { return render::<Cat>(cat) }
`,
			want: "returns i32; expected str",
		},
		{
			name: "mismatched parameter",
			source: `module test
interface Label { fn label(self: ref Self, width: i32) -> str }
struct Cat {}
impl Cat { fn label(self: ref Cat, width: f64) -> str { return "cat" } }
fn render<T: Label>(value: ref T) -> str { return value.label(4) }
fn use(cat: ref Cat) -> str { return render::<Cat>(cat) }
`,
			want: "parameter 2 has type f64; expected i32",
		},
		{
			name: "mismatched receiver",
			source: `module test
interface Display { fn display(self: ref Self) -> str }
struct Cat {}
impl Cat { fn display(self: Cat) -> str { return "cat" } }
fn render<T: Display>(value: ref T) -> str { return value.display() }
fn use(cat: ref Cat) -> str { return render::<Cat>(cat) }
`,
			want: "parameter 1 has type Cat; expected ref Cat",
		},
		{
			name: "generic implementation method",
			source: `module test
interface Display { fn display(self: ref Self) -> str }
struct Cat {}
impl Cat { fn display<U>(self: ref Cat) -> str { return "cat" } }
fn render<T: Display>(value: ref T) -> str { return value.display() }
fn use(cat: ref Cat) -> str { return render::<Cat>(cat) }
`,
			want: "method 'display' has generic type parameters",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			diagnostics := checkText(test.source)
			for _, diagnostic := range diagnostics {
				if diagnostic.Code == "VX-T095" && strings.Contains(diagnostic.Message, test.want) {
					return
				}
			}
			t.Fatalf("invalid interface implementation was not diagnosed with %q: %+v", test.want, diagnostics)
		})
	}
}

func TestGenericMethodCallsRequireDeclaredInterfaceBounds(t *testing.T) {
	diagnostics := checkText(`module test
interface Display { fn display(self: ref Self) -> str }
struct Cat {}
impl Cat { fn display(self: ref Cat) -> str { return "cat" } }
fn render<T>(value: ref T) -> str { return value.display() }
fn use(cat: ref Cat) -> str { return render::<Cat>(cat) }
`)
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T095" && strings.Contains(diagnostic.Message, "no interface bound that provides method 'display'") {
			return
		}
	}
	t.Fatalf("unbounded generic body relied on a concrete type's extra method: %+v", diagnostics)
}

func TestSpecializesClosureTypesInsideGenericFunctions(t *testing.T) {
	diagnostics := checkText(`module test
fn apply<T>(value: T, callback: fn(T) -> T) -> T { return callback(value) }
fn main() -> i32 { return apply::<i32>(7, fn(item) { return item }) }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("generic function closure specialization diagnostics: %+v", diagnostics)
	}
}

func TestRejectsAmbiguousGenericFunctionArguments(t *testing.T) {
	diagnostics := checkText(`module test
fn choose<T, U>(value: T) -> U { return value; }
fn main() { choose(1); }
`)
	found := false
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T080" {
			found = true
		}
	}
	if !found {
		t.Fatalf("ambiguous generic function arguments accepted: %+v", diagnostics)
	}
}

func TestRejectsGrowingGenericFunctionSpecialization(t *testing.T) {
	diagnostics := checkText(`module test
fn grow<T>(value: T) { grow::<[1]T>([value]); }
fn main() { grow(1); }
`)
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T080" {
			return
		}
	}
	t.Fatalf("growing recursive generic specialization was not bounded: %+v", diagnostics)
}

func TestGenericExpansionLimitsCanBeConfigured(t *testing.T) {
	cases := []struct {
		name, source string
		options      CheckOptions
	}{
		{
			name: "function specializations",
			source: `module test
fn id<T>(value: T) -> T { return value; }
fn main() { id(1); id(true); }
`,
			options: CheckOptions{MaxGenericFunctionSpecializations: 1},
		},
		{
			name: "enum instances",
			source: `module test
fn first() -> Option<i32> { return Some(1); }
fn second() -> Option<bool> { return Some(true); }
`,
			options: CheckOptions{MaxGenericEnumInstances: 1},
		},
		{
			name: "struct instances",
			source: `module test
struct Box<T> { value: T }
fn first() -> Box<i32> { return Box::<i32> { value: 1 } }
fn second() -> Box<bool> { return Box::<bool> { value: true } }
`,
			options: CheckOptions{MaxGenericStructInstances: 1},
		},
		{
			name: "instantiation depth",
			source: `module test
enum Inner<T> { Value(T) }
enum Outer<T> { Inner(Inner<T>) }
fn nested(value: Outer<i32>) {}
`,
			options: CheckOptions{MaxGenericInstantiationDepth: 1},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if diagnostics := checkText(tc.source); len(diagnostics) != 0 {
				t.Fatalf("valid source rejected with defaults: %+v", diagnostics)
			}
			diagnostics := checkTextWithOptions(tc.source, tc.options)
			if len(diagnostics) == 0 {
				t.Fatalf("configured resource limit was ignored")
			}
		})
	}
}

func TestGenericStructInstancesSubstituteFieldsAndInferFunctionArguments(t *testing.T) {
	text := `module test
struct Box<T> { value: T }
struct Pair<T> { box: Box<T> }
fn get<T>(box: Box<T>) -> T { return box.value }
fn main() -> i32 { return get(Pair::<i32> { box: Box::<i32> { value: 42 } }.box) }
`
	if diagnostics := checkText(text); len(diagnostics) != 0 {
		t.Fatalf("generic struct source rejected: %+v", diagnostics)
	}
	tokens, _ := lexer.Lex(source.New("test.vx", []byte(text)))
	program, _ := parser.Parse(tokens)
	result, diagnostics := Check(program)
	if len(diagnostics) != 0 {
		t.Fatalf("generic struct check diagnostics: %+v", diagnostics)
	}
	instance := result.Structs["Box<i32>"]
	if instance == nil || len(instance.Fields) != 1 || instance.Fields[0].Type != "i32" {
		t.Fatalf("concrete struct layout = %#v", instance)
	}
	pair := result.Structs["Pair<i32>"]
	if pair == nil || len(pair.Fields) != 1 || pair.Fields[0].Type != "Box<i32>" {
		t.Fatalf("nested concrete struct layout = %#v", pair)
	}
}

func TestGenericFunctionCanConstructGenericStructWithTypeParameters(t *testing.T) {
	sourceText := `module test
struct Pair<T, U> { left: T, right: U }
fn pair<T, U>(left: T, right: U) -> Pair<T, U> {
    return Pair::<T, U> { left: left, right: right }
}
fn use() -> Pair<i32, str> { return pair::<i32, str>(42, "vex") }
`
	if diagnostics := checkText(sourceText); len(diagnostics) != 0 {
		t.Fatalf("generic function struct construction rejected: %+v", diagnostics)
	}
}

func TestGenericFunctionStructConstructionKeepsFieldDiagnostics(t *testing.T) {
	sourceText := `module test
struct Pair<T, U> { left: T, right: U }
fn pair<T, U>(left: T) -> Pair<T, U> {
    return Pair::<T, U> { left: left }
}
`
	if diagnostics := checkText(sourceText); !hasDiagnostic(diagnostics, "VX-T056") {
		t.Fatalf("missing generic struct field diagnostic VX-T056: %+v", diagnostics)
	}
}

func TestGenericStructRejectsWrongArityAndInvalidByValueRecursion(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		want         string
	}{
		{"arity", "module test\nstruct Box<T> { value: T }\nfn bad(value: Box<i32, bool>) {}\n", "VX-T003"},
		{"unknown argument", "module test\nstruct Box<T> { value: T }\nfn bad(value: Box<Missing>) {}\n", "VX-T003"},
		{"cycle", "module test\nstruct Node<T> { next: Node<T> }\nfn bad(value: Node<i32>) {}\n", "VX-T051"},
		{"growth", "module test\nstruct Grow<T> { next: Grow<[1]T> }\nfn bad(value: Grow<i32>) {}\n", "VX-T003"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if diagnostics := checkText(tc.source); !hasDiagnostic(diagnostics, tc.want) {
				t.Fatalf("diagnostics = %+v, expected %s", diagnostics, tc.want)
			}
		})
	}
	if diagnostics := checkText("module test\nstruct Node<T> { next: ref Node<T> }\nfn read(value: Node<i32>) {}\n"); len(diagnostics) != 0 {
		t.Fatalf("reference-indirected recursive struct rejected: %+v", diagnostics)
	}
}

func TestEscapedImportPathUsesDecodedStringValue(t *testing.T) {
	source := `module main
import "std\u{2f}io"
fn main() { io.println("ok") }`
	if diagnostics := checkText(source); len(diagnostics) != 0 {
		t.Fatalf("escaped std/io import diagnostics: %+v", diagnostics)
	}
}

func TestAcceptsExplicitReadOnlyArraySliceViewAtCall(t *testing.T) {
	source := `module main
fn first(items: []i32) -> i32 { return items[0] }
fn main() -> i32 {
    let values: [2]i32 = [10, 20]
    return first(values[..])
}`
	if diagnostics := checkText(source); len(diagnostics) != 0 {
		t.Fatalf("explicit array slice-view diagnostics: %+v", diagnostics)
	}
}

func TestRejectsExplicitSliceViewWithWrongElementTypeAtCall(t *testing.T) {
	diagnostics := checkText(`module main
fn first(items: []i32) -> i32 { return items[0] }
fn main() -> i32 { let values: [2]f64 = [1.0, 2.0]; return first(values[..]) }`)
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-T027" {
		t.Fatalf("slice view with a different element type should be rejected, got %+v", diagnostics)
	}
}

func TestRejectsImplicitArrayToSliceCall(t *testing.T) {
	source := `module main
fn first(items: []i32) -> i32 { return items[0] }
fn main() -> i32 { let values: [2]i32 = [10, 20]; return first(values) }`
	diagnostics := checkText(source)
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-T027" || !strings.Contains(diagnostics[0].Message, "explicit range view") {
		t.Fatalf("implicit array-to-slice call should request an explicit view, got %+v", diagnostics)
	}
	temporary := checkText("module main\nfn first(items: []i32) -> i32 { return items[0] }\nfn main() -> i32 { return first([10i32, 20i32]) }\n")
	if len(temporary) != 1 || temporary[0].Code != "VX-T027" || !strings.Contains(temporary[0].Message, "explicit range view") {
		t.Fatalf("temporary array argument should also request an explicit view, got %+v", temporary)
	}
	readOnlyTemporary := checkText("module main\nfn first(items: []i32) -> i32 { return items[0] }\nfn main() -> i32 { return first([10i32, 20i32][..]) }\n")
	if len(readOnlyTemporary) != 0 {
		t.Fatalf("an explicit temporary array view should be accepted for a read-only slice, got %+v", readOnlyTemporary)
	}
	mutableTemporary := checkText("module main\nfn write(items: []mut i32) { items[0] = 99 }\nfn main() { write([10i32, 20i32][..]) }\n")
	if !hasDiagnostic(mutableTemporary, "VX-T009") {
		t.Fatalf("a temporary array must not create a mutable slice view, got %+v", mutableTemporary)
	}
}

func TestAcceptsExclusiveSliceRangesAndDynamicSliceParameters(t *testing.T) {
	source := `module main
fn middle(items: []i32, start: i32, end: i32) -> []i32 { return items[start..end] }
fn main() -> i32 {
    let values: [4]i32 = [10, 20, 30, 40]
    let view = middle(values[..], 1, 3)
    return view[0]
}`
	if diagnostics := checkText(source); len(diagnostics) != 0 {
		t.Fatalf("slice range diagnostics: %+v", diagnostics)
	}
}

func TestRejectsConstantSliceRangeOutsideArray(t *testing.T) {
	source := `module main
fn main() -> i32 {
    let values: [2]i32 = [10, 20]
    return values[0..3][0]
}`
	diagnostics := checkText(source)
	if len(diagnostics) == 0 || diagnostics[0].Code != "VX-T046" {
		t.Fatalf("out-of-bounds constant slice range should be rejected, got %+v", diagnostics)
	}
}

func TestRejectsWritesThroughReadOnlySlices(t *testing.T) {
	source := `module main
fn set(items: []i32) { items[0] = 2 }
fn main() {}`
	diagnostics := checkText(source)
	found := false
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T017" {
			found = true
		}
	}
	if !found {
		t.Fatalf("write through read-only slice should be rejected, got %+v", diagnostics)
	}
}

func TestAcceptsMutableSliceWritesFromMutableArray(t *testing.T) {
	source := `module main
fn set(items: []mut i32) { items[0] = 7; items[1] += 1; items[1..2][0] += 2 }
fn readonly(items: []mut i32) -> []i32 { return items[..] }
fn main() { var values: [2]i32 = [10, 20]; set(values[..]) }`
	if diagnostics := checkText(source); len(diagnostics) != 0 {
		t.Fatalf("mutable slice diagnostics: %+v", diagnostics)
	}
}

func TestGenericMutableSliceInfersElementFromArray(t *testing.T) {
	source := `module main
fn set_first<T>(items: []mut T, value: T) { items[0] = value }
fn main() { var values: [2]i32 = [10, 20]; set_first(values[..], 30) }`
	if diagnostics := checkText(source); len(diagnostics) != 0 {
		t.Fatalf("generic mutable array-to-slice diagnostics: %+v", diagnostics)
	}
}

func TestGenericMutableSliceRejectsImmutableArray(t *testing.T) {
	source := `module main
fn set_first<T>(items: []mut T, value: T) { items[0] = value }
fn main() { let values: [2]i32 = [10, 20]; set_first(values[..], 30) }`
	diagnostics := checkText(source)
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T009" {
			return
		}
	}
	t.Fatalf("generic mutable slice from immutable array should be rejected with VX-T009, got %+v", diagnostics)
}

func TestRejectsMutableSliceFromImmutableArray(t *testing.T) {
	source := `module main
fn set(items: []mut i32) { items[0] = 7 }
fn main() { let values: [2]i32 = [10, 20]; set(values[..]) }`
	diagnostics := checkText(source)
	found := false
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T009" {
			found = true
		}
	}
	if !found {
		t.Fatalf("mutable slice from immutable array should be rejected, got %+v", diagnostics)
	}
}

func TestRejectsImplicitGenericArrayToSliceCall(t *testing.T) {
	source := `module main
fn first<T>(items: []T) -> T { return items[0] }
fn main() -> i32 { let values: [2]i32 = [10, 20]; return first(values) }`
	diagnostics := checkText(source)
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-T027" || !strings.Contains(diagnostics[0].Message, "explicit range view") {
		t.Fatalf("generic array-to-slice call should request an explicit view, got %+v", diagnostics)
	}
}

func TestRejectsUpgradingReadOnlySliceToMutable(t *testing.T) {
	source := `module main
fn set(items: []mut i32) { items[0] = 7 }
fn forward(items: []i32) { set(items[..]) }
fn main() {}`
	diagnostics := checkText(source)
	found := false
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T009" {
			found = true
		}
	}
	if !found {
		t.Fatalf("read-only slice must not grant mutable access, got %+v", diagnostics)
	}
}

func TestRejectsWritesThroughReadOnlyViewOfMutableSlice(t *testing.T) {
	source := `module main
fn set(items: []mut i32) { let view: []i32 = items[..]; view[0] = 7 }
fn main() {}`
	diagnostics := checkText(source)
	found := false
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T017" {
			found = true
		}
	}
	if !found {
		t.Fatalf("write through read-only view should be rejected, got %+v", diagnostics)
	}
}
func TestAcceptsExhaustiveUnitEnumMatch(t *testing.T) {
	diagnostics := checkText("module main\nenum State { Ready, Done }\nfn code(state: State) -> i32 { match state { State.Ready => { return 1 }, State.Done => { return 0 }, } }\n")
	if len(diagnostics) != 0 {

		t.Fatalf("unexpected enum diagnostics: %+v", diagnostics)
	}
}
func TestAcceptsPayloadEnumDeclarationsAndConstructorTypes(t *testing.T) {
	source := `
module main
enum Message { Empty, Text(str), Pair { left: i32, right: bool } }
fn make_text() -> Message { return Message.Text("hello") }
fn make_pair() -> Message { return Message.Pair(7, true) }`
	if diagnostics := checkText(source); len(diagnostics) != 0 {

		t.Fatalf("payload enum diagnostics: %+v", diagnostics)
	}
}
func TestAcceptsNamedEnumConstructionAndFieldPatterns(t *testing.T) {
	source := "module main\nenum Message { Empty, Record { code: i32, text: str, value: ref i32 } }\nfn make(value: ref i32) -> Message { return Message.Record { value: value, text: \"ok\", code: 7 } }\nfn read(message: Message) -> str { return match message { Message.Empty => \"empty\", Message.Record { text: text, code: code, value: _ } => text, } }\n"
	if diagnostics := checkText(source); len(diagnostics) != 0 {
		t.Fatalf("named enum diagnostics: %+v", diagnostics)
	}
}

func TestAcceptsExhaustiveStructBindingPatterns(t *testing.T) {
	source := "module main\nstruct Point { x: i32, label: str }\nfn expression(point: Point) -> str { return match point { Point { label: label, x: _ } => label } }\nfn statement(point: Point) -> i32 { match point { Point { x: x, label: _ } => { return x } } }\n"
	if diagnostics := checkText(source); len(diagnostics) != 0 {
		t.Fatalf("struct pattern diagnostics: %+v", diagnostics)
	}
}

func TestAcceptsIrrefutableLocalStructBindingPatterns(t *testing.T) {
	diagnostics := checkText(`module main
struct Inner { enabled: bool, code: i32 }
struct Record { inner: Inner, label: str }
fn read(record: Record) -> i32 {
    let Record { label: _, inner: Inner { code: code, enabled: _ } } = record
    return code
}
fn update(varRecord: Record) -> i32 {
    var Record { label: _, inner: Inner { code: code, enabled: _ } } = varRecord
    code += 1
    return code
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("irrefutable local struct binding diagnostics: %+v", diagnostics)
	}
}

func TestAcceptsNestedTupleInLocalStructBindingPattern(t *testing.T) {
	diagnostics := checkText(`module main
struct Point { coordinates: (i32, bool), label: str }
fn read(point: Point) -> i32 {
    let Point { label: _, coordinates: (x, _) } = point
    return x
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("nested tuple local struct binding diagnostics: %+v", diagnostics)
	}
}

func TestRejectsRefutableLocalStructBindingPatterns(t *testing.T) {
	for _, text := range []string{
		`module main
struct Point { x: i32, y: i32 }
fn invalid(point: Point) { let Point { x: 0, y: _ } = point }
`,
		`module main
struct Point { x: i32, coordinates: (i32, bool) }
fn invalid(point: Point) { let Point { x: _, coordinates: (0, _) } = point }
`,
	} {
		diagnostics := checkText(text)
		found := false
		for _, diagnostic := range diagnostics {
			if diagnostic.Code == "VX-T069" {
				found = true
			}
		}
		if !found {
			t.Fatalf("refutable local struct binding should report VX-T069, got %+v", diagnostics)
		}
	}
}

func TestRefutableStructBindingCompileFailExample(t *testing.T) {
	text, err := os.ReadFile("../../examples/compile-fail/refutable_struct_binding.vx")
	if err != nil {
		t.Fatalf("read compile-fail example: %v", err)
	}
	diagnostics := checkText(string(text))
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T069" {
			return
		}
	}
	t.Fatalf("compile-fail example did not report VX-T069: %+v", diagnostics)
}

func TestLetStructBindingNamesRemainImmutable(t *testing.T) {
	diagnostics := checkText(`module main
struct Point { x: i32, y: i32 }
fn invalid(point: Point) {
    let Point { x: x, y: _ } = point
    x = 2
}
`)
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T009" {
			return
		}
	}
	t.Fatalf("let struct binding name should remain immutable: %+v", diagnostics)
}

func TestAcceptsNestedStructPatterns(t *testing.T) {
	source := `module main
struct Inner { value: i32, flag: bool }
struct Outer { inner: Inner, label: str }
fn expression(item: Outer) -> i32 {
    return match item { Outer { inner: Inner { value: value, flag: _ }, label: _ } => value }
}

fn statement(item: Outer) -> i32 {
    match item { Outer { inner: Inner { value: value, flag: _ }, label: _ } => { return value } }
}`
	if diagnostics := checkText(source); len(diagnostics) != 0 {
		t.Fatalf("nested struct pattern diagnostics: %+v", diagnostics)
	}
}

func TestAcceptsTupleBindingPatterns(t *testing.T) {
	diagnostics := checkText(`module main
fn read(pair: (i32, (str, bool))) -> str {
    return match pair { (number, (text, _)) => text }
}
fn statement(pair: (i32, str)) -> str { match pair { (_, text) => { return text } } }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("tuple binding pattern rejected: %+v", diagnostics)
	}
}

func TestTuplePatternsRejectDuplicateBindings(t *testing.T) {
	diagnostics := checkText(`module main
fn read(pair: (i32, i32)) -> i32 { return match pair { (x, x) => x } }
`)
	found := false
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T070" {
			found = true
		}
	}
	if !found {
		t.Fatalf("duplicate tuple binding accepted: %+v", diagnostics)
	}
}

func TestTupleLiteralPatternsRequireFallbackAndBindElements(t *testing.T) {
	valid := checkText(`module main
fn choose(pair: (i32, str)) -> str { return match pair { (0, text) => text, (_, _) => "other" } }
`)
	if len(valid) != 0 {
		t.Fatalf("tuple literal pattern with fallback rejected: %+v", valid)
	}
	invalid := checkText(`module main
fn choose(pair: (i32, str)) -> str { return match pair { (0, text) => text } }
`)
	found := false
	for _, diagnostic := range invalid {
		if diagnostic.Code == "VX-T065" {
			found = true
		}
	}
	if !found {
		t.Fatalf("refutable tuple match without fallback accepted: %+v", invalid)
	}
}

func TestTupleBooleanPatternsAreExhaustiveWithoutFallback(t *testing.T) {
	diagnostics := checkText(`module main
fn value(pair: (bool, bool)) -> i32 { return match pair { (false, false) => 0, (false, true) => 1, (true, false) => 2, (true, true) => 3 } }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("complete boolean tuple match rejected: %+v", diagnostics)
	}
}

func TestTupleExhaustivenessAllowsOpaqueWildcardFields(t *testing.T) {
	valid := `module main
struct Point { x: i32 }
fn value(pair: (bool, i32, Point)) -> i32 {
    return match pair {
        (true, _, Point { x: _ }) => 1,
        (false, _, Point { x: _ }) => 0
    }
}
fn statement(pair: (bool, i32)) {
    match pair { (true, _) => {}, (false, _) => {} }
}
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("finite tuple match with opaque wildcard fields rejected: %+v", diagnostics)
	}

	missingBoolean := `module main
fn value(pair: (bool, i32)) -> i32 { return match pair { (true, _) => 1 } }
`
	diagnostics := checkText(missingBoolean)
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T065" {
			return
		}
	}
	t.Fatalf("tuple match missing a boolean constructor was accepted: %+v", diagnostics)
}

func TestTupleOpaqueLiteralStillRequiresFallback(t *testing.T) {
	source := `module main
fn value(pair: (bool, i32)) -> i32 {
    return match pair { (true, 0) => 1, (false, 0) => 0 }
}
`
	diagnostics := checkText(source)
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T065" {
			return
		}
	}
	t.Fatalf("literal-only integer tuple match was treated as exhaustive: %+v", diagnostics)
}

func TestTupleBooleanPatternsRejectMissingAndRepeatedCases(t *testing.T) {
	missing := checkText(`module main
fn value(pair: (bool, bool)) -> i32 { return match pair { (false, _) => 0, (true, false) => 1 } }
`)
	foundMissing := false
	for _, diagnostic := range missing {
		if diagnostic.Code == "VX-T065" {
			foundMissing = true
		}
	}
	if !foundMissing {
		t.Fatalf("incomplete boolean tuple match accepted: %+v", missing)
	}
	repeated := checkText(`module main
fn value(pair: (bool, bool)) -> i32 { return match pair { (false, _) => 0, (false, false) => 1, _ => 2 } }
`)
	foundRepeated := false
	for _, diagnostic := range repeated {
		if diagnostic.Code == "VX-T071" {
			foundRepeated = true
		}
	}
	if !foundRepeated {
		t.Fatalf("tuple pattern fully covered by prior arms was not rejected: %+v", repeated)
	}
}

func TestTupleUnitEnumPatternsAreExhaustive(t *testing.T) {
	diagnostics := checkText(`module main
enum Shade { Day, Night }
fn value(pair: (bool, Shade)) -> i32 { return match pair { (false, Shade.Day) => 0, (false, Shade.Night) => 1, (true, Shade.Day) => 2, (true, Shade.Night) => 3 } }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("finite tuple enum match rejected: %+v", diagnostics)
	}
}

func TestTupleOptionUnitPatternsAreExhaustive(t *testing.T) {
	diagnostics := checkText(`module main
fn value(pair: (bool, Option<()>)) -> i32 { return match pair { (false, None) => 0, (false, Some) => 1, (true, None) => 2, (true, Some) => 3 } }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("Option unit tuple match rejected: %+v", diagnostics)
	}
}

func TestTupleOptionBoolPayloadPatternsAreExhaustive(t *testing.T) {
	const cases = `(false, None) => 0, (false, Some(false)) => 1, (false, Some(true)) => 2, (true, None) => 3, (true, Some(false)) => 4, (true, Some(true)) => 5`
	statement := checkText(`module main
fn check(pair: (bool, Option<bool>)) { match pair { (false, None) => {}, (false, Some(false)) => {}, (false, Some(true)) => {}, (true, None) => {}, (true, Some(false)) => {}, (true, Some(true)) => {} } }
`)
	if len(statement) != 0 {
		t.Fatalf("exhaustive bool-payload statement match rejected: %+v", statement)
	}
	expression := checkText("module main\nfn value(pair: (bool, Option<bool>)) -> i32 { return match pair { " + cases + " } }\n")
	if len(expression) != 0 {
		t.Fatalf("exhaustive bool-payload expression match rejected: %+v", expression)
	}
}

func TestMixedNestedTupleConstructorPatternsAreExhaustive(t *testing.T) {
	const cases = `(false, None) => 0, (false, Some(None)) => 1, (false, Some(Some(false))) => 2, (false, Some(Some(true))) => 3, (true, None) => 4, (true, Some(None)) => 5, (true, Some(Some(false))) => 6, (true, Some(Some(true))) => 7`
	statement := checkText(`module main
fn check(value: (bool, Option<Option<bool>>)) { match value { (false, None) => {}, (false, Some(None)) => {}, (false, Some(Some(false))) => {}, (false, Some(Some(true))) => {}, (true, None) => {}, (true, Some(None)) => {}, (true, Some(Some(false))) => {}, (true, Some(Some(true))) => {} } }
`)
	if len(statement) != 0 {
		t.Fatalf("mixed nested statement patterns rejected: %+v", statement)
	}
	expression := checkText("module main\nfn value(input: (bool, Option<Option<bool>>)) -> i32 { return match input { " + cases + " } }\n")
	if len(expression) != 0 {
		t.Fatalf("mixed nested expression patterns rejected: %+v", expression)
	}
	incomplete := checkText(`module main
fn value(input: (bool, Option<Option<bool>>)) -> i32 { return match input { (false, None) => 0, (false, Some(None)) => 1, (false, Some(Some(false))) => 2, (false, Some(Some(true))) => 3, (true, None) => 4, (true, Some(None)) => 5, (true, Some(Some(false))) => 6 } }
`)
	for _, diagnostic := range incomplete {
		if diagnostic.Code == "VX-T065" {
			return
		}
	}
	t.Fatalf("missing nested constructor leaf was accepted: %+v", incomplete)
}

func TestNestedEnumConstructorPatternsAreExhaustive(t *testing.T) {
	const cases = `None => 0, Some(None) => 1, Some(Some(false)) => 2, Some(Some(true)) => 3`
	statement := checkText(`module main
fn check(value: Option<Option<bool>>) { match value { None => {}, Some(None) => {}, Some(Some(false)) => {}, Some(Some(true)) => {} } }
`)
	if len(statement) != 0 {
		t.Fatalf("nested statement enum patterns rejected: %+v", statement)
	}
	expression := checkText("module main\nfn value(input: Option<Option<bool>>) -> i32 { return match input { " + cases + " } }\n")
	if len(expression) != 0 {
		t.Fatalf("nested expression enum patterns rejected: %+v", expression)
	}
	incomplete := checkText(`module main
fn value(input: Option<Option<bool>>) -> i32 { return match input { None => 0, Some(None) => 1, Some(Some(false)) => 2 } }
`)
	for _, diagnostic := range incomplete {
		if diagnostic.Code == "VX-T065" {
			return
		}
	}
	t.Fatalf("missing nested enum leaf was accepted: %+v", incomplete)
}

func TestBindingFreeOrPatternsNestedInTupleAndEnumPayload(t *testing.T) {
	statement := checkText(`module main
fn check(value: (bool, Option<bool>)) { match value { (false | true, Some(false | true)) => {}, (_, None) => {} } }
`)
	if len(statement) != 0 {
		t.Fatalf("nested statement or-patterns rejected: %+v", statement)
	}
	expression := checkText(`module main
fn value(input: (bool, Option<bool>)) -> i32 { return match input { (false | true, Some(false | true)) => 1, (_, None) => 0 } }
`)
	if len(expression) != 0 {
		t.Fatalf("nested expression or-patterns rejected: %+v", expression)
	}
}

func TestNestedOrPatternsExpandWithEquivalentBindings(t *testing.T) {
	diagnostics := checkText(`module main
enum Value { Number(i32), Other(i32), Empty }
enum Outer { Wrap(Value), Empty }
fn unwrap(input: Outer) -> i32 {
    return match input {
        Outer.Wrap(Value.Number(payload) | Value.Other(payload)) => payload,
        Outer.Wrap(Value.Empty) => 0,
        Outer.Empty => 0,
    }
}
fn tuple(input: (Value, bool)) -> i32 {
    return match input {
        (Value.Number(payload) | Value.Other(payload), false | true) => payload,
        (Value.Empty, _) => 0,
    }
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("nested or-patterns with equivalent bindings rejected: %+v", diagnostics)
	}
}

func TestNestedOrPatternsInNamedStructFieldsRequireEquivalentBindings(t *testing.T) {
	valid := checkText(`module main
struct Inner { value: i32, active: bool }
struct Outer { inner: Inner }
fn value(input: Outer) -> i32 {
    return match input {
        Outer { inner: Inner { value: number, active: false } | Inner { value: number, active: true } } => number,
    }
}

`)
	if len(valid) != 0 {
		t.Fatalf("named-field nested or-pattern with matching bindings rejected: %+v", valid)
	}
	invalid := checkText(`module main
struct Inner { value: i32, active: bool }
struct Outer { inner: Inner }
fn value(input: Outer) -> i32 {
    return match input {
        Outer { inner: Inner { value: left, active: false } | Inner { value: right, active: true } } => left,
    }
}
`)
	if !hasDiagnostic(invalid, "VX-T075") {
		t.Fatalf("named-field alternatives with different bindings did not report VX-T075: %+v", invalid)
	}
}

func TestStructPatternsCanMatchNamedLiteralFields(t *testing.T) {
	valid := checkText(`module main
struct Record { enabled: bool, value: i32 }
fn read(input: Record) -> i32 {
    return match input {
        Record { enabled: true, value: payload } => payload,
        Record { enabled: false, value: _ } => 0,
    }
}

fn statement(input: Record) { match input { Record { enabled: true, value: _ } => {}, Record { enabled: false, value: _ } => {} } }
`)
	if len(valid) != 0 {
		t.Fatalf("exhaustive named struct literal-field patterns rejected: %+v", valid)
	}
	incomplete := checkText(`module main
struct Record { enabled: bool, value: i32 }
fn read(input: Record) -> i32 { return match input { Record { enabled: true, value: _ } => 1 } }
`)
	if !hasDiagnostic(incomplete, "VX-T065") {
		t.Fatalf("non-exhaustive struct literal-field match lacked VX-T065: %+v", incomplete)
	}
	invalidType := checkText(`module main
struct Record { enabled: bool, value: i32 }
fn read(input: Record) -> i32 { return match input { Record { enabled: 42, value: _ } => 1, _ => 0 } }
`)
	if !hasDiagnostic(invalidType, "VX-T025") {
		t.Fatalf("wrong struct field literal type lacked VX-T027: %+v", invalidType)
	}
}

func TestNamedEnumPayloadPatternsCanMatchLiteralsAndNestedStructs(t *testing.T) {
	diagnostics := checkText(`module named_enum_recursive_pattern
struct Point { x: i32 }
enum Message { Record { enabled: bool, point: Point } }
fn chooseValue(message: Message) -> bool {
    return match message {
        Message.Record { enabled: true, point: Point { x: 7 } } => true,
        _ => false,
    }
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("valid named enum payload pattern rejected: %+v", diagnostics)
	}
}

func TestNamedEnumPayloadPatternsCanNestTuplesAndEnumVariants(t *testing.T) {
	diagnostics := checkText(`module named_enum_recursive_children
enum Status { Count(i32), Off }
enum Envelope { Packet { item: (bool, Status) } }
fn read(input: Envelope) -> i32 {
    return match input {
        Envelope.Packet { item: (true, Status.Count(number)) } => number,
        _ => 0,
    }
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("recursive named enum payload pattern rejected: %+v", diagnostics)
	}
	exhaustive := checkText(`module named_enum_recursive_children_exhaustive
enum Status { Count(i32), Off }
enum Envelope { Packet { item: (bool, Status) } }
fn read(input: Envelope) -> i32 {
    return match input {
        Envelope.Packet { item: (true, Status.Off) } => 0,
        Envelope.Packet { item: (true, Status.Count(_)) } => 1,
        Envelope.Packet { item: (false, _) } => 2,
    }
}
`)
	if len(exhaustive) != 0 {
		t.Fatalf("constructor-complete nested named enum match rejected: %+v", exhaustive)
	}
	statementExhaustive := checkText(`module named_enum_recursive_children_statement_exhaustive
enum Status { Count(i32), Off }
enum Envelope { Packet { item: (bool, Status) } }
fn read(input: Envelope) -> i32 {
    match input {
        Envelope.Packet { item: (true, Status.Off) } => { return 0 },
        Envelope.Packet { item: (true, Status.Count(_)) } => { return 1 },
        Envelope.Packet { item: (false, _) } => { return 2 },
    }
}
`)
	if len(statementExhaustive) != 0 {
		t.Fatalf("constructor-complete nested named enum statement match rejected: %+v", statementExhaustive)
	}
	wrongType := checkText(`module named_enum_recursive_children_wrong_type
enum Status { Count(i32), Off }
enum Envelope { Packet { item: (bool, Status) } }
fn read(input: Envelope) -> i32 {
    return match input {
        Envelope.Packet { item: (true, Status.Count(true)) } => 1,
        _ => 0,
    }
}
`)
	if !hasDiagnostic(wrongType, "VX-T027") {
		t.Fatalf("wrong nested enum payload type must report VX-T027: %+v", wrongType)
	}
	incomplete := checkText(`module named_enum_recursive_children_incomplete
enum Status { Count(i32), Off }
enum Envelope { Packet { item: (bool, Status) } }
fn read(input: Envelope) -> i32 {
    return match input {
        Envelope.Packet { item: (true, Status.Off) } => 1,
    }
}
`)
	foundNestedCoverageDiagnostic := false
	for _, diagnostic := range incomplete {
		foundNestedCoverageDiagnostic = foundNestedCoverageDiagnostic || diagnostic.Code == "VX-T065" && strings.Contains(diagnostic.Message, "missing nested payload case")
	}
	if !foundNestedCoverageDiagnostic {
		t.Fatalf("incomplete nested enum payload coverage must report a nested-case VX-T065: %+v", incomplete)
	}
	statementIncomplete := checkText(`module named_enum_recursive_children_statement_incomplete
enum Status { Count(i32), Off }
enum Envelope { Packet { item: (bool, Status) } }
fn read(input: Envelope) -> i32 {
    match input {
        Envelope.Packet { item: (true, Status.Off) } => { return 1 },
    }
    return 0
}
`)
	foundNestedCoverageDiagnostic = false
	for _, diagnostic := range statementIncomplete {
		foundNestedCoverageDiagnostic = foundNestedCoverageDiagnostic || diagnostic.Code == "VX-T065" && strings.Contains(diagnostic.Message, "missing nested payload case")
	}
	if !foundNestedCoverageDiagnostic {
		t.Fatalf("incomplete nested enum statement coverage must report a nested-case VX-T065: %+v", statementIncomplete)
	}
	unitPayload := checkText(`module named_enum_recursive_children_unit_payload
enum Status { Count(i32), Off }
enum Envelope { Packet { status: Status } }
fn read(input: Envelope) -> i32 {
    return match input {
        Envelope.Packet { status: Status.Off() } => 1,
        _ => 0,
    }
}
`)
	if !hasDiagnostic(unitPayload, "VX-T069") {
		t.Fatalf("unit enum variant call pattern must report VX-T069: %+v", unitPayload)
	}
}

func TestNamedEnumPayloadOrPatternsPreserveBindings(t *testing.T) {
	diagnostics := checkText(`module named_enum_or_pattern
struct Point { x: i32 }
enum Message { Record { enabled: bool, point: Point } }
fn chooseValue(message: Message) -> i32 {
    return match message {
        Message.Record { enabled: false | true, point: Point { x: value } } => value,
    }
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("named enum payload or-pattern rejected or binding did not survive expansion: %+v", diagnostics)
	}
}

func TestNamedEnumPayloadPatternRejectsMismatchedLiteralType(t *testing.T) {
	diagnostics := checkText(`module named_enum_wrong_literal
enum Message { Record { enabled: bool } }
fn chooseValue(message: Message) -> bool {
    return match message {
        Message.Record { enabled: 7 } => true,
        _ => false,
    }
}
`)
	if !hasDiagnostic(diagnostics, "VX-T025") {
		t.Fatalf("mismatched named enum payload literal must report VX-T025: %+v", diagnostics)
	}
}

func TestNamedEnumPayloadLiteralCoverageRemainsExhaustive(t *testing.T) {
	const input = `module named_enum_incomplete_coverage
enum Message { Record { enabled: bool } }
fn chooseValue(message: Message) -> bool {
    return match message {
        Message.Record { enabled: true } => true,
    }
}

`
	diagnostics := checkText(input)
	if !hasDiagnostic(diagnostics, "VX-T065") {
		t.Fatalf("missing false named payload case must report VX-T065: %+v", diagnostics)
	}
}

func TestFiniteTupleCoverageStopsBeforeProductOverflow(t *testing.T) {
	tupleType := strings.TrimSuffix(strings.Repeat("Option<bool>, ", 40), ", ")
	source := "module main\nfn value(items: (" + tupleType + ")) -> i32 { return match items { _ => 0 } }\n"
	if diagnostics := checkText(source); len(diagnostics) != 0 {
		t.Fatalf("large finite tuple with wildcard should type-check without expanding its domain: %+v", diagnostics)
	}
}

func TestMatchMatrixCoversLargeBooleanTupleByConstructor(t *testing.T) {
	tupleType := strings.TrimSuffix(strings.Repeat("bool, ", 11), ", ")
	falsePattern := strings.TrimSuffix("false, "+strings.Repeat("_, ", 10), ", ")
	truePattern := strings.TrimSuffix(strings.Repeat("true, ", 1)+strings.Repeat("_, ", 10), ", ")
	statement := "module main\nfn check(items: (" + tupleType + ")) { match items { (" + falsePattern + ") => {}, (" + truePattern + ") => {} } }\n"
	if diagnostics := checkText(statement); len(diagnostics) != 0 {
		t.Fatalf("constructor-complete large tuple statement match rejected: %+v", diagnostics)
	}
	expression := "module main\nfn value(items: (" + tupleType + ")) -> i32 { return match items { (" + falsePattern + ") => 0, (" + truePattern + ") => 1 } }\n"
	if diagnostics := checkText(expression); len(diagnostics) != 0 {
		t.Fatalf("constructor-complete large tuple expression match rejected: %+v", diagnostics)
	}
}

func TestMatchMatrixDoesNotTreatRefutableEnumBindingAsCatchAll(t *testing.T) {
	const source = `module main
enum Shade { Day, Night }
fn check(pair: (Shade, bool)) { match pair { (Day, _) => {} } }
`
	diagnostics := checkText(source)
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T065" {
			return
		}
	}
	t.Fatalf("match missing Night was accepted or lacked non-exhaustive diagnostic: %+v", diagnostics)
}

func TestTupleOptionBoolPayloadCoverageFindsMissingAndRepeatedCases(t *testing.T) {
	missing := checkText(`module main
fn value(pair: (bool, Option<bool>)) -> i32 { return match pair { (false, None) => 0, (false, Some(false)) => 1, (false, Some(true)) => 2, (true, None) => 3, (true, Some(false)) => 4 } }
`)
	missingFound := false
	for _, diagnostic := range missing {
		if diagnostic.Code == "VX-T065" {
			missingFound = true
		}
	}
	if !missingFound {
		t.Fatalf("missing bool payload case was accepted: %+v", missing)
	}
	repeated := checkText(`module main
fn value(pair: (bool, Option<bool>)) -> i32 { return match pair { (false, None) => 0, (false, Some(false)) => 1, (false, Some(false)) => 2, (false, Some(true)) => 3, (true, None) => 4, (true, Some(false)) => 5, (true, Some(true)) => 6 } }
`)
	repeatedFound := false
	for _, diagnostic := range repeated {
		if diagnostic.Code == "VX-T071" {
			repeatedFound = true
		}
	}
	if !repeatedFound {
		t.Fatalf("repeated bool payload case was not detected: %+v", repeated)
	}
}

func TestTuplePatternsBindPayloadEnumFields(t *testing.T) {
	diagnostics := checkText(`module main
fn value(pair: (bool, Option<i32>)) -> i32 { return match pair { (true, Some(number)) => number, (_, None) => 0, (_, Some(_)) => -1 } }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("tuple payload enum pattern rejected: %+v", diagnostics)
	}
}

func TestTuplePayloadEnumPatternsCanMatchLiterals(t *testing.T) {
	diagnostics := checkText(`module main
fn value(pair: (bool, Option<i32>)) -> i32 { return match pair { (true, Some(7)) => 7, (_, None) => 0, (_, Some(_)) => -1 } }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("tuple payload literal pattern rejected: %+v", diagnostics)
	}
	bad := checkText(`module main
fn value(pair: (bool, Option<i32>)) -> i32 { return match pair { (_, Some(true)) => 1, (_, None) => 0, (_, Some(_)) => -1 } }
`)
	if len(bad) != 1 || bad[0].Code != "VX-T027" {
		t.Fatalf("incompatible tuple payload literal diagnostics: %+v", bad)
	}
}

func TestTuplePatternsBindNamedEnumAndStructFields(t *testing.T) {
	diagnostics := checkText(`module main
enum Event { Named { value: i32 }, Empty }
struct Point { x: i32 }
fn value(pair: (Event, Point)) -> i32 { return match pair { (Event.Named { value: number }, Point { x: x }) => x + number, (Event.Empty, Point { x: _ }) => 0 } }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("named tuple aggregate patterns rejected: %+v", diagnostics)
	}
}

func TestTuplePayloadOrPatternsRequireMatchingBindings(t *testing.T) {
	valid := checkText(`module main
fn value(pair: (bool, Option<i32>)) -> i32 { return match pair { (true, Some(number)) | (false, Some(number)) => number, (_, None) => 0 } }
`)
	if len(valid) != 0 {
		t.Fatalf("tuple payload or-pattern rejected: %+v", valid)
	}
	invalid := checkText(`module main
fn value(pair: (bool, Option<i32>)) -> i32 { return match pair { (true, Some(left)) | (false, Some(right)) => left, _ => 0 } }
`)
	found := false
	for _, diagnostic := range invalid {
		if diagnostic.Code == "VX-T075" {
			found = true
		}
	}
	if !found {
		t.Fatalf("tuple or-pattern with different bindings accepted: %+v", invalid)
	}
}

func TestTupleMatchesCanCoverPayloadEnumConstructorsWithoutFallback(t *testing.T) {
	diagnostics := checkText(`module main
fn value(pair: (bool, Option<i32>)) -> i32 { return match pair { (false, Some(_)) => 0, (false, None) => 1, (true, Some(_)) => 2, (true, None) => 3 } }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("complete payload enum tuple match rejected: %+v", diagnostics)
	}
}

func TestNestedStructPatternsRejectTypeMismatchAndDuplicateBindings(t *testing.T) {
	cases := []string{
		`module main
struct Inner { value: i32 }
struct Other { value: i32 }
struct Outer { inner: Inner }
fn f(item: Outer) -> i32 { return match item { Outer { inner: Other { value: _ } } => 0, _ => 1 } }`,
		`module main
struct Inner { value: i32 }
struct Outer { inner: Inner, other: i32 }
fn f(item: Outer) -> i32 { return match item { Outer { inner: Inner { value: value }, other: value } => value } }`,
	}
	for index, source := range cases {
		if diagnostics := checkText(source); len(diagnostics) == 0 {
			t.Errorf("invalid nested struct pattern case %d was accepted", index)
		}
	}
}

func TestStructPatternsRejectInvalidFieldsAndRequireFallback(t *testing.T) {
	cases := []string{
		"module main\nstruct Point { x: i32, y: i32 }\nfn f(point: Point) -> i32 { return match point { Point { x: _, y: _, other: _ } => 0 } }\n",
		"module main\nstruct Point { x: i32, y: i32 }\nfn f(point: Point) -> i32 { return match point { Point { x: _ } => 0 } }\n",
		"module main\nstruct Point { x: i32, y: i32 }\nfn f(point: Point) -> i32 { return match point { Point { x: x, y: x } => x } }\n",
		"module main\nstruct Point { x: i32, y: i32 }\nfn f(point: Point) -> i32 { return match point { Point { x: 1, y: _ } => 0 } }\n",
		"module main\nstruct Point { x: i32, y: i32 }\nfn f(point: Point) -> i32 { return match point { Point { x: _, y: _ } => 0, _ => 1 } }\n",
		"module main\nstruct Point { x: i32, y: i32 }\nfn f(point: Point) -> i32 { return match point { Point { x: x, y: _ } if x > 0 => 0 } }\n",
		"module main\nstruct Point { x: i32, y: i32 }\nstruct Other { x: i32, y: i32 }\nfn f(point: Point) -> i32 { return match point { Other { x: _, y: _ } => 0, _ => 1 } }\n",
	}
	for index, source := range cases {
		if diagnostics := checkText(source); len(diagnostics) == 0 {
			t.Errorf("invalid struct pattern case %d was accepted", index)
		}
	}
}
func TestNamedEnumConstructionAndPatternsRejectInvalidFields(t *testing.T) {
	cases := []struct{ name, body string }{

		{"unknown constructor field", `return Message.Record { code: 1, text: "x", missing: 2 }`},

		{"missing constructor field", `return Message.Record { code: 1 }`},

		{"duplicate constructor field", `return Message.Record { code: 1, code: 2, text: "x" }`},

		{"unknown pattern field", `match value { Message.Record { code: _, text: _, missing: _ } => {}, Message.Empty => {} }`},

		{"missing pattern field", `match value { Message.Record { code: _, text: _ } => {}, Message.Empty => {} }`},

		{"pattern expression is not a binding", `match value { Message.Record { code: 1, text: _ } => {}, Message.Empty => {} }`},
	}
	for _, tc := range cases {

		t.Run(tc.name, func(t *testing.T) {

			program := "module main\nenum Message { Empty, Record { code: i32, text: str } }\nfn run(value: Message) -> Message { " + tc.body + " }\n"

			if diagnostics := checkText(program); len(diagnostics) == 0 {

				t.Fatalf("invalid named enum case %q was accepted", tc.name)

			}

		})
	}
}
func TestAcceptsPayloadBindingsInExhaustiveMatch(t *testing.T) {
	source := `
module main
import "std/io"
enum Message { Empty, Text(str), Ref(ref i32) }
fn show(message: Message) {
    match message {
        Message.Empty => {},
        Message.Text(text) => { io.println(text) },
        Message.Ref(value) => { io.println(*value) },
    }}`
	if diagnostics := checkText(source); len(diagnostics) != 0 {

		t.Fatalf("payload binding diagnostics: %+v", diagnostics)
	}
}
func TestPayloadBindingPatternsRejectMalformedBindings(t *testing.T) {
	cases := []struct{ name, pattern string }{

		{"missing binding", `Message.Text()`},

		{"too many bindings", `Message.Text(text, other)`},

		{"duplicate binding", `Message.Pair(value, value)`},

		{"non-literal expression is not a payload pattern", `Message.Pair(1 + 2, true)`},
	}
	for _, tc := range cases {

		t.Run(tc.name, func(t *testing.T) {

			source := "module main\nenum Message { Empty, Text(str), Pair(i32, bool) }\nfn show(message: Message) { match message { Message.Empty => {}, " + tc.pattern + " => {}, Message.Pair(_, _) => {} } }\n"

			if diagnostics := checkText(source); len(diagnostics) == 0 {

				t.Fatalf("invalid payload pattern %s was accepted", tc.pattern)

			}

		})
	}
}
func TestPositionalEnumPayloadLiteralPatterns(t *testing.T) {
	valid := "module main\nenum Maybe { None, Some(i32) }\n" +
		"fn expression(value: Maybe) -> i32 { return match value { Maybe.None => 0, Maybe.Some(7) => 7, Maybe.Some(other) => other } }\n" +
		"fn statement(value: Maybe) -> i32 { var result: i32 = 0; match value { Maybe.Some(7) => { result = 7 }, Maybe.Some(other) => { result = other }, Maybe.None => {} } return result }\n"
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("positional enum payload literal patterns rejected: %+v", diagnostics)
	}

	boolExhaustive := "module main\nenum Maybe { None, Some(bool) }\n" +
		"fn choose(value: Maybe) -> i32 { return match value { Maybe.None => 0, Maybe.Some(true) => 1, Maybe.Some(false) => 2 } }\n"
	if diagnostics := checkText(boolExhaustive); len(diagnostics) != 0 {
		t.Fatalf("both bool payload values should exhaust the payload variant: %+v", diagnostics)
	}
}

func TestTopLevelEnumMultiBoolPayloadCoverage(t *testing.T) {
	valid := `module main
enum Bits { Empty, Pair(bool, bool) }
fn statement(value: Bits) { match value { Bits.Empty => {}, Bits.Pair(false, false) => {}, Bits.Pair(false, true) => {}, Bits.Pair(true, false) => {}, Bits.Pair(true, true) => {} } }
fn expression(value: Bits) -> i32 { return match value { Bits.Empty => 0, Bits.Pair(false, false) => 1, Bits.Pair(false, true) => 2, Bits.Pair(true, false) => 3, Bits.Pair(true, true) => 4 } }
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("complete multi-bool enum payload patterns rejected: %+v", diagnostics)
	}
	missing := `module main
enum Bits { Empty, Pair(bool, bool) }
fn value(bits: Bits) -> i32 { return match bits { Bits.Empty => 0, Bits.Pair(false, false) => 1, Bits.Pair(false, true) => 2, Bits.Pair(true, false) => 3 } }
`
	diagnostics := checkText(missing)
	found := false
	for _, diagnostic := range diagnostics {
		found = found || diagnostic.Code == "VX-T065"
	}
	if !found {
		t.Fatalf("missing multi-bool payload state should be non-exhaustive: %+v", diagnostics)
	}
}

func TestPositionalEnumPayloadLiteralDiagnosticsAndCoverage(t *testing.T) {
	cases := []struct{ name, source, code string }{
		{"wrong literal type", "module main\nenum Maybe { None, Some(i32) }\nfn choose(value: Maybe) -> i32 { return match value { Maybe.None => 0, Maybe.Some(true) => 1, Maybe.Some(_) => 2 } }\n", "VX-T027"},
		{"open integer domain still needs fallback", "module main\nenum Maybe { None, Some(i32) }\nfn choose(value: Maybe) -> i32 { return match value { Maybe.None => 0, Maybe.Some(7) => 1 } }\n", "VX-T065"},
		{"duplicate payload literal", "module main\nenum Maybe { None, Some(i32) }\nfn choose(value: Maybe) -> i32 { return match value { Maybe.None => 0, Maybe.Some(7) => 1, Maybe.Some(7) => 2, Maybe.Some(_) => 3 } }\n", "VX-T064"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			diagnostics := checkText(tc.source)
			found := false
			for _, diagnostic := range diagnostics {
				if diagnostic.Code == tc.code {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("diagnostics = %+v, want %s", diagnostics, tc.code)
			}
		})
	}
}

func TestIntegerRangePatternsNeedCatchAllAndValidateEndpoints(t *testing.T) {
	cases := []struct {
		name, source, code string
	}{
		{"needs fallback", "module main\nfn f(value: i32) -> i32 { return match value { 0..10 => 1 } }\n", "VX-T065"},
		{"matching endpoint types", "module main\nfn f(value: i32) -> i32 { return match value { 0..10 => 1, _ => 2 } }\n", ""},
		{"reject reversed range", "module main\nfn f(value: i32) -> i32 { return match value { 10..0 => 1, _ => 2 } }\n", "VX-T063"},
		{"reject empty exclusive range", "module main\nfn f(value: i32) -> i32 { return match value { 10..10 => 1, _ => 2 } }\n", "VX-T063"},
		{"reject endpoint type mismatch", "module main\nfn f(value: i32) -> i32 { return match value { 0u32..10u32 => 1, _ => 2 } }\n", "VX-T027"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			diagnostics := checkText(tc.source)
			if tc.code == "" {
				for _, diagnostic := range diagnostics {
					if diagnostic.Severity == SeverityError {
						t.Fatalf("valid range pattern diagnostics: %+v", diagnostics)
					}
				}
				return
			}
			if !hasDiagnostic(diagnostics, tc.code) {
				t.Fatalf("diagnostics=%+v, want %s", diagnostics, tc.code)
			}
		})
	}
}

func TestOverlappingIntegerRangePatternsWarnSeparatelyFromCoverage(t *testing.T) {
	diagnostics := checkText("module main\nfn f(value: i32) -> i32 { return match value { 0..10 => 1, 5..=12 => 2, _ => 3 } }\n")
	found := false
	for _, diagnostic := range diagnostics {
		found = found || diagnostic.Code == "VX-T071" && strings.Contains(diagnostic.Message, "range pattern overlaps")
	}
	if !found {
		t.Fatalf("overlapping ranges lacked the targeted warning: %+v", diagnostics)
	}
}

func TestAcceptsWildcardAndWholeEnumBindingArms(t *testing.T) {
	source := `
module main
enum State { Ready, Waiting, Done }
fn code(state: State) -> i32 {
    match state {
        State.Ready => { return 1 },
        other => { let copy = other; return 2 },
    }}
fn ignore(state: State) {
    match state {
        State.Ready => {},
        _ => {},
    }}`
	if diagnostics := checkText(source); len(diagnostics) != 0 {

		t.Fatalf("wildcard and whole-value binding diagnostics: %+v", diagnostics)
	}
}
func TestAcceptsQualifiedVariantPatterns(t *testing.T) {
	source := `
module main
enum State { Ready, Done }
fn code(state: State) -> i32 {
    match state {
        State.Ready => { return 1 },
        State.Done => { return 0 },
    }}`
	if diagnostics := checkText(source); len(diagnostics) != 0 {

		t.Fatalf("unqualified enum pattern diagnostics: %+v", diagnostics)
	}
}

func TestUnqualifiedCustomEnumVariantUsesReportQualificationDiagnostic(t *testing.T) {
	cases := []struct {
		name   string
		source string
	}{
		{"unit constructor", "module main\nenum State { Ready, Done }\nfn make() -> State { return Ready }\n"},
		{"payload constructor", "module main\nenum Message { Empty, Text(str) }\nfn make() -> Message { return Text(\"value\") }\n"},
		{"generic constructor", "module main\nenum Box<T> { Value(T), Empty }\nfn make() -> Box<i32> { return Value(8) }\n"},
		{"unit pattern", "module main\nenum State { Ready, Done }\nfn code(state: State) -> i32 { return match state { Ready => 1, State.Done => 0 } }\n"},
		{"payload pattern", "module main\nenum Message { Empty, Text(str) }\nfn unwrap(message: Message) -> str { return match message { Message.Empty => \"empty\", Text(text) => text } }\n"},
		{"generic pattern", "module main\nenum Box<T> { Value(T), Empty }\nfn read(value: Box<i32>) -> i32 { return match value { Value(item) => item, Box.Empty => 0 } }\n"},
		{"generic tuple pattern", "module main\nenum Box<T> { Value(T), Empty }\nfn read(value: (Box<i32>,)) -> i32 { return match value { (Value(item),) => item, (Box.Empty,) => 0, (other,) => 0 } }\n"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			diagnostics := checkText(test.source)
			if len(diagnostics) != 1 || diagnostics[0].Code != "VX-T079" {
				t.Fatalf("unqualified custom enum variant diagnostics = %+v, want one VX-T079", diagnostics)
			}
		})
	}
}

func TestUnqualifiedPreludeOptionAndResultVariantsRemainContextual(t *testing.T) {
	source := `
module main
fn some() -> Option<i32> { return Some(1) }
fn none() -> Option<i32> { return None }
fn ok() -> Result<i32, str> { return Ok(1) }
fn err() -> Result<i32, str> { return Err("failed") }
fn unwrap(value: Option<i32>) -> i32 { return match value { Some(number) => number, None => 0 } }
`
	if diagnostics := checkText(source); len(diagnostics) != 0 {
		t.Fatalf("context-resolved prelude variants should remain valid: %+v", diagnostics)
	}
}

func TestQualifiedGenericEnumVariantsUseExpectedAndScrutineeTypes(t *testing.T) {
	source := `
module main
enum Box<T> { Value(T), Empty }
fn boxed() -> Box<i32> { return Box.Value(8) }
fn read(value: Box<i32>) -> i32 {
    return match value { Box.Value(item) => item, Box.Empty => 0 }
}
enum Record<T> { Item { value: T }, Empty }
fn make_record() -> Record<i32> { return Record.Item { value: 8 } }
fn read_record(value: Record<i32>) -> i32 {
    return match value { Record.Item { value: item } => item, Record.Empty => 0 }
}
fn read_tuple(value: (Box<i32>,)) -> i32 {
    return match value { (Box.Value(item),) => item, (Box.Empty,) => 0, (other,) => 0 }
}
`
	if diagnostics := checkText(source); len(diagnostics) != 0 {
		t.Fatalf("qualified generic enum variants should resolve against context: %+v", diagnostics)
	}
}

func TestGenericEnumVariantConstructorsRequireConcreteExpectedType(t *testing.T) {
	for _, source := range []string{
		"module main\nenum Box<T> { Value(T), Empty }\nfn make<T>(value: T) { let _ = Box.Value(value) }\n",
		"module main\nenum Box<T> { Value(T), Empty }\nfn make() { let _ = Box.Empty }\n",
		"module main\nenum Record<T> { Item { value: T } }\nfn make<T>(value: T) { let _ = Record.Item { value: value } }\n",
	} {
		diagnostics := checkText(source)
		if len(diagnostics) != 1 || diagnostics[0].Code != "VX-T097" {
			t.Errorf("context-free generic variant diagnostics = %+v, want one VX-T097", diagnostics)
		}
	}
}

func TestAcceptsQualifiedPayloadVariantPattern(t *testing.T) {
	source := `
module main
enum Message { Empty, Text(str) }
fn unwrap(message: Message) -> str {
    match message {
        Message.Empty => { return "empty" },
        Message.Text(text) => { return text },
    }}`
	if diagnostics := checkText(source); len(diagnostics) != 0 {

		t.Fatalf("unqualified payload pattern diagnostics: %+v", diagnostics)
	}
}
func TestAcceptsExhaustiveExpressionMatch(t *testing.T) {
	source := `
module main
enum State { Ready, Done }
fn code(state: State) -> i32 {
    return match state {
        State.Ready => 1,
        State.Done => 0,
    }}`
	program, result, diagnostics := checkedProgram(source)
	if len(diagnostics) != 0 {

		t.Fatalf("expression match diagnostics: %+v", diagnostics)
	}
	function := program.Declarations[1].(*parser.Function)
	ret := function.Body.Statements[0].(*parser.ReturnStmt)
	match := ret.Value.(*parser.MatchExpr)
	if got := result.ExprTypes[match].Name; got != "i32" {

		t.Fatalf("expression match type = %q, want i32", got)
	}
}

func TestExpressionMatchAcceptsScopedBlockArms(t *testing.T) {
	source := `module main
enum State { Ready, Done }
fn code(state: State) -> i32 {
    return match state {
        State.Ready => { let selected: i32 = 1; selected },
        State.Done => { 0 },
    }
}`
	program, result, diagnostics := checkedProgram(source)
	if len(diagnostics) != 0 {
		t.Fatalf("block-valued expression match diagnostics: %+v", diagnostics)
	}
	function := program.Declarations[1].(*parser.Function)
	match := function.Body.Statements[0].(*parser.ReturnStmt).Value.(*parser.MatchExpr)
	if got := result.ExprTypes[match].Name; got != "i32" {
		t.Fatalf("block-valued match type = %q, want i32", got)
	}
	if _, ok := match.Arms[0].Value.(*parser.BlockExpr); !ok {
		t.Fatalf("first expression match arm value = %T, want *parser.BlockExpr", match.Arms[0].Value)
	}
}

func TestExpressionMatchBlockArmsRequireCompatibleValues(t *testing.T) {
	source := `module main
enum State { Ready, Done }
fn code(state: State) -> i32 {
    return match state {
        State.Ready => { 1 },
        State.Done => { "done" },
    }
}`
	diagnostics := checkText(source)
	count := 0
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T027" {
			count++
		}
	}
	if len(diagnostics) != 1 || count != 1 {
		t.Fatalf("mismatched block-valued match arms should report one VX-T027 without cascades: %+v", diagnostics)
	}
}

func TestExpressionMatchChecksArmTypesAndExhaustiveness(t *testing.T) {
	cases := []struct {
		name, arms string
	}{

		{"missing variant", `State.Ready => 1`},

		{"different arm types", `State.Ready => 1, State.Done => "done"`},
	}
	for _, tc := range cases {

		t.Run(tc.name, func(t *testing.T) {

			source := "module main\nenum State { Ready, Done }\nfn code(state: State) -> i32 { return match state { " + tc.arms + " } }\n"

			if diagnostics := checkText(source); len(diagnostics) == 0 {

				t.Fatalf("invalid expression match was accepted: %s", tc.name)

			}

		})
	}
}
func TestExpressionMatchRejectsVoidArms(t *testing.T) {
	source := `
module main
enum State { Ready, Done }
fn sideEffect() {}
fn code(state: State) {
    let result = match state {
        State.Ready => sideEffect(),
        State.Done => sideEffect(),
    }}`
	for _, diagnostic := range checkText(source) {

		if diagnostic.Code == "VX-T072" {

			return

		}
	}
	t.Fatal("match expression with void arms was not rejected")
}
func TestExpressionMatchPayloadBindingScope(t *testing.T) {
	source := `
module main
enum Message { Empty, Text(str) }
fn unwrap(message: Message) -> str {
    return match message {
        Message.Empty => "empty",
        Message.Text(text) => text,
    }}`
	program, result, diagnostics := checkedProgram(source)
	if len(diagnostics) != 0 {

		t.Fatalf("payload expression match diagnostics: %+v", diagnostics)
	}
	function := program.Declarations[1].(*parser.Function)
	ret := function.Body.Statements[0].(*parser.ReturnStmt)
	match := ret.Value.(*parser.MatchExpr)
	if got := result.ExprTypes[match].Name; got != "str" {

		t.Fatalf("payload expression match type = %q, want str", got)
	}
}
func TestConditionalExpressionChecksConditionAndArmTypes(t *testing.T) {
	source := `
module main
fn choose(flag: bool, value: i32) -> i32 {
    return if flag {
        let next = value + 1
        next
    } else {
        value
    }}`
	if diagnostics := checkText(source); len(diagnostics) != 0 {

		t.Fatalf("conditional expression diagnostics: %+v", diagnostics)
	}
}
func TestConditionalExpressionRejectsMismatchedArmTypes(t *testing.T) {
	source := `
module main
fn choose(flag: bool) -> i32 {
    return if flag { 1 } else { "wrong" }}`
	if diagnostics := checkText(source); len(diagnostics) == 0 {

		t.Fatal("conditional expression with mismatched arm types was accepted")
	} else if diagnostics[0].Code == "TEST" {

		t.Fatalf("conditional expression failed to parse instead of type-checking: %+v", diagnostics)
	}
}
func TestConditionalExpressionMergesInitialization(t *testing.T) {
	source := `
module main
fn choose(flag: bool) -> i32 {
    var value: i32
    let result = if flag {
        value = 1
        value
    } else {
        value = 2
        value
    }
    return value + result}`
	if diagnostics := checkText(source); len(diagnostics) != 0 {

		t.Fatalf("conditional expression initialization diagnostics: %+v", diagnostics)
	}
}
func TestConditionalExpressionRejectsLoopControlEscapingArm(t *testing.T) {
	for _, control := range []string{"break", "continue"} {

		source := "module main\nfn choose(flag: bool) -> i32 { loop { let value = if flag { " + control + "; 1 } else { 2 }; return value } }\n"

		diagnostics := checkText(source)

		found := false

		for _, diagnostic := range diagnostics {

			if diagnostic.Code == "VX-T073" {

				found = true

				break

			}

		}

		if !found {

			t.Errorf("%s escaping a conditional expression arm was accepted: %+v", control, diagnostics)

		}
	}
}
func TestMatchGuardsDoNotCountTowardExhaustiveness(t *testing.T) {
	valid := `
module main
enum State { Count(i32), Off }
fn expression(value: State) -> i32 {
    return match value {
        State.Count(count) if count > 0 => count,
        State.Count(_) => 0,
        State.Off => 1,
    }}
fn statement(value: State) {
    match value {
        State.Count(count) if count > 0 => {},
        State.Count(_) => {},
        State.Off => {},
    }}`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {

		t.Fatalf("valid guarded matches rejected: %+v", diagnostics)
	}
	incomplete := `
module main
enum State { Count(i32), Off }
fn expression(value: State) -> i32 {
    return match value { State.Count(count) if count > 0 => count, State.Off => 0 }}`
	found := false
	for _, diagnostic := range checkText(incomplete) {

		if diagnostic.Code == "VX-T065" {

			found = true

		}
	}
	if !found {

		t.Fatal("guarded variant was incorrectly counted as exhaustive")
	}
	badGuard := `
module main
enum State { Count(i32), Off }
fn expression(value: State) -> i32 {
    return match value { State.Count(count) if count => count, State.Count(_) => 0, State.Off => 0 }}`
	found = false
	for _, diagnostic := range checkText(badGuard) {

		if diagnostic.Code == "VX-T027" {

			found = true

		}
	}
	if !found {

		t.Fatal("non-boolean match guard was accepted")
	}
}
func TestCatchAllPatternMustBeLast(t *testing.T) {
	source := `
module main
enum State { Ready, Done }
fn f(state: State) {
    match state {
        _ => {},
        State.Ready => {},
    }}`
	diagnostics := checkText(source)
	for _, diagnostic := range diagnostics {

		if diagnostic.Code == "VX-T071" {

			return

		}
	}
	t.Fatalf("arm after catch-all must be rejected, got %+v", diagnostics)
}
func TestPayloadEnumConstructorChecksArityAndTypes(t *testing.T) {
	cases := []struct{ name, expression string }{

		{"missing argument", `Message.Text()`},

		{"wrong argument type", `Message.Text(42)`},

		{"unit variant called", `Message.Empty(1)`},
	}
	for _, tc := range cases {

		t.Run(tc.name, func(t *testing.T) {

			source := "module main\nenum Message { Empty, Text(str) }\nfn make() -> Message { return " + tc.expression + " }\n"

			if diagnostics := checkText(source); len(diagnostics) == 0 {

				t.Fatalf("invalid constructor %s was accepted", tc.expression)

			}

		})
	}
}
func TestPayloadEnumLayoutsValidateFieldsAndRecursion(t *testing.T) {
	cases := []struct{ name, source, code string }{

		{"unknown payload type", "module main\nenum Value { Wrapped(Missing) }\n", "VX-T003"},

		{"duplicate named fields", "module main\nenum Value { Pair { item: i32, item: bool } }\n", "VX-T068"},

		{"enum by-value recursion", "module main\nenum Node { Next(Node) }\n", "VX-T067"},

		{"mixed by-value recursion", "module main\nstruct Box { value: Value }\nenum Value { Wrapped(Box) }\n", "VX-T067"},
	}
	for _, tc := range cases {

		t.Run(tc.name, func(t *testing.T) {

			diagnostics := checkText(tc.source)

			for _, diagnostic := range diagnostics {

				if diagnostic.Code == tc.code {

					return

				}

			}

			t.Fatalf("expected %s, got %+v", tc.code, diagnostics)

		})
	}
	if diagnostics := checkText("module main\nenum Node { End, Next(ref Node) }\n"); len(diagnostics) != 0 {

		t.Fatalf("reference should break recursive enum layout: %+v", diagnostics)
	}
}
func TestEnumMatchChecksExhaustivenessAndVariantIdentity(t *testing.T) {
	cases := []struct {
		name, source, code string
	}{

		{"missing arm", "module main\nenum State { Ready, Done }\nfn f(state: State) { match state { State.Ready => {} } }\n", "VX-T065"},

		{"duplicate arm", "module main\nenum State { Ready, Done }\nfn f(state: State) { match state { State.Ready => {}, State.Ready => {}, State.Done => {} } }\n", "VX-T064"},

		{"wrong enum", "module main\nenum State { Ready, Done }\nenum Other { Ready, Done }\nfn f(state: State) { match state { Other.Ready => {}, State.Done => {} } }\n", "VX-T063"},

		{"unknown variant", "module main\nenum State { Ready, Done }\nfn f(state: State) { match state { State.Missing => {}, State.Done => {} } }\n", "VX-T066"},
	}
	for _, testCase := range cases {

		t.Run(testCase.name, func(t *testing.T) {

			diagnostics := checkText(testCase.source)

			for _, diagnostic := range diagnostics {

				if diagnostic.Code == testCase.code {

					return

				}

			}

			t.Fatalf("expected diagnostic %s, got %+v", testCase.code, diagnostics)

		})
	}
}

func TestUnreachableMatchArmsHaveWarningSeverity(t *testing.T) {
	diagnostics := checkText(`module main
enum State { Ready, Done }
fn value(state: State) -> i32 { return match state { State.Ready => 1, State.Ready => 2, State.Done => 3 } }
`)
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-T064" || diagnostics[0].Severity != SeverityWarning {
		t.Fatalf("unreachable enum arm should be a non-fatal warning: %+v", diagnostics)
	}
}

func TestDiscardedResultProducesWarningButExplicitDiscardDoesNot(t *testing.T) {
	diagnostics := checkText(`module main
fn work() -> Result<i32, bool> { return Ok(1) }
fn run() { work(); let _ = work() }
fn forward() -> Result<i32, bool> { return work() }
`)
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-T076" || diagnostics[0].Severity != SeverityWarning {
		t.Fatalf("discarded Result warning mismatch: %+v", diagnostics)
	}
}

func TestFunctionValuesTypeCheckAndRejectMismatches(t *testing.T) {
	valid := checkText(`module test
fn add(value: i32) -> i32 { return value + 1 }
fn apply(f: fn(i32) -> i32, value: i32) -> i32 { return f(value) }
fn main() -> i32 { let f: fn(i32) -> i32 = add; return apply(f, 4) }
`)
	if len(valid) != 0 {
		t.Fatalf("valid function value call rejected: %+v", valid)
	}
	badAssignment := checkText(`module test
fn add(value: i32) -> i32 { return value + 1 }
fn main() -> i32 { let f: fn(bool) -> i32 = add; return 0 }
`)
	badCall := checkText(`module test
fn add(value: i32) -> i32 { return value + 1 }
fn main() -> i32 { let f: fn(i32) -> i32 = add; return f(true) }
`)
	var mismatch, callMismatch bool
	for _, diagnostic := range badAssignment {
		mismatch = mismatch || diagnostic.Code == "VX-T027"
	}
	for _, diagnostic := range badCall {
		callMismatch = callMismatch || diagnostic.Code == "VX-T027"
	}
	if !mismatch || !callMismatch {
		t.Fatalf("incompatible function assignment/call diagnostics missing: assignment=%+v call=%+v", badAssignment, badCall)
	}
}

func TestClosureUsesExpectedFunctionTypeForParametersAndCaptures(t *testing.T) {
	program, checked, diagnostics := checkedProgram(`module main
fn use(captured: i32) -> i32 {
    let add: fn(i32) -> i32 = fn(value) -> i32 { return captured + value }
    return add(2)
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("typed closure with expected parameter type and value capture rejected: %+v", diagnostics)
	}
	use := program.Declarations[0].(*parser.Function)
	closure := use.Body.Statements[0].(*parser.LetStmt).Value.(*parser.ClosureExpr)
	captures := checked.ClosureCaptures[closure]
	if len(captures) != 1 || captures[0].Name != "captured" || captures[0].Type.Name != "i32" {
		t.Fatalf("closure capture metadata = %+v", captures)
	}
}

func TestClosureWithoutParameterTypeOrExpectedTypeIsRejected(t *testing.T) {
	diagnostics := checkText(`module main
fn use() { let add = fn(value) { return value } }
`)
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T094" {
			return
		}
	}
	t.Fatalf("untyped closure without an expected function type needs VX-T094: %+v", diagnostics)
}

func TestClosureCaptureRequiresInitializedValue(t *testing.T) {
	diagnostics := checkText(`module main
fn use() -> i32 { var value: i32; let get: fn() -> i32 = fn() -> i32 { return value }; return get() }
`)
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T014" {
			return
		}
	}
	t.Fatalf("closure capture of an uninitialized local must report VX-T014: %+v", diagnostics)
}

func TestClosureCannotMutateByValueCapture(t *testing.T) {
	diagnostics := checkText(`module main
fn use() {
    var value: i32 = 1
    let update: fn() -> void = fn() -> void { value = 2 }
}
`)
	if !hasDiagnostic(diagnostics, "VX-T009") {
		t.Fatalf("assigning a captured value must be rejected without ref mut: %+v", diagnostics)
	}
}

func TestClosureSignatureMismatchHasOnePrimaryDiagnostic(t *testing.T) {
	diagnostics := checkText(`module main
fn main() { let convert: fn(bool) -> i32 = fn(value: i32) -> i32 { return value } }
`)
	count := 0
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T027" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("closure signature mismatch should produce one primary VX-T027, got %d: %+v", count, diagnostics)
	}
}

func TestDeferRequiresDirectVoidReturningCall(t *testing.T) {
	valid := checkText(`module main
fn close(value: i32) {}
fn run() { defer close(1) }
`)
	if len(valid) != 0 {
		t.Fatalf("valid deferred call rejected: %+v", valid)
	}
	invalid := checkText(`module main
fn value() -> i32 { return 1 }
fn run() { defer value() }
`)
	found := false
	for _, diagnostic := range invalid {
		if diagnostic.Code == "VX-T078" {
			found = true
		}
	}
	if !found {
		t.Fatalf("non-void deferred call was accepted: %+v", invalid)
	}
}

func TestDeferArgumentsAreTypeCheckedAtRegistration(t *testing.T) {
	diagnostics := checkText(`module main
fn close(value: i32) {}
fn run() { defer close("wrong type") }
`)
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T027" {
			return
		}
	}
	t.Fatalf("deferred call argument type error missing: %+v", diagnostics)
}

func TestInterfaceSignaturesAreRegisteredAndValidated(t *testing.T) {
	program, _, diagnostics := checkedProgram(`module main
interface Display {
    fn display(self: ref Self) -> str
}
fn show(value: Display) {}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("valid interface declaration rejected: %+v", diagnostics)
	}
	result, diagnostics := Check(program)
	if len(diagnostics) != 0 || result.Interfaces["Display"] == nil {
		t.Fatalf("interface was not registered as a type: result=%+v diagnostics=%+v", result, diagnostics)
	}
	duplicateMethod := checkText(`module main
interface Bad { fn show(self: Self); fn show(self: Self) }
`)
	found := false
	for _, diagnostic := range duplicateMethod {
		if diagnostic.Code == "VX-T082" {
			found = true
		}
	}
	if !found {
		t.Fatalf("duplicate interface method was accepted: %+v", duplicateMethod)
	}
	invalidType := checkText(`module main
interface Invalid { fn show(self: Missing) -> str }
`)
	found = false
	for _, diagnostic := range invalidType {
		if diagnostic.Code == "VX-T003" {
			found = true
		}
	}
	if !found {
		t.Fatalf("unknown interface signature type was accepted: %+v", invalidType)
	}
	collidingName := checkText(`module main
interface Named {}
fn Named() {}
`)
	found = false
	for _, diagnostic := range collidingName {
		if diagnostic.Code == "VX-T001" {
			found = true
		}
	}
	if !found {
		t.Fatalf("interface and function name collision was accepted: %+v", collidingName)
	}
}

func TestInherentImplMethodSignaturesAndBodiesAreChecked(t *testing.T) {
	program, _, diagnostics := checkedProgram(`module main
struct Counter { value: i32 }
impl Counter {
    fn current(self: ref Counter) -> i32 { return self.value }
    fn increment(self: ref mut Counter, amount: i32) { self.value += amount }
}

fn use() -> i32 { var counter = Counter { value: 2 }; counter.increment(3); return counter.current() }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("valid inherent method rejected: %+v", diagnostics)
	}
	result, diagnostics := Check(program)
	if len(diagnostics) != 0 {
		t.Fatalf("inherent method body check failed: %+v", diagnostics)
	}
	method, exists := result.Methods["Counter.current"]
	if !exists || method.Result.Name != "i32" || method.Declaration == nil {
		t.Fatalf("inherent method signature was not registered: %#v", result.Methods)
	}
	invalid := checkText(`module main
struct Counter {}
impl Counter {
    fn bad_receiver(other: Counter) -> i32 { return 1 }
    fn bad_result(self: Counter) -> i32 { return true }
}
`)
	hasReceiver, hasReturnType := false, false
	for _, diagnostic := range invalid {
		hasReceiver = hasReceiver || diagnostic.Code == "VX-T086"
		hasReturnType = hasReturnType || diagnostic.Code == "VX-T027"
	}
	if !hasReceiver || !hasReturnType {
		t.Fatalf("invalid method receiver/body was not diagnosed: %+v", invalid)
	}
	immutableReceiver := checkText(`module main
struct Counter { value: i32 }
impl Counter { fn reset(self: ref Counter) { self.value = 0 } }
`)
	found := false
	for _, diagnostic := range immutableReceiver {
		if diagnostic.Code == "VX-T009" {
			found = true
		}
	}
	if !found {
		t.Fatalf("write through immutable reference receiver was accepted: %+v", immutableReceiver)
	}
}

func TestBareSelfImplReceiverIsByValue(t *testing.T) {
	diagnostics := checkText(`module main
struct Counter { value: i32 }
impl Counter { fn current(self) -> i32 { return self.value } }
fn read() -> i32 { return Counter { value: 5 }.current() }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("bare by-value receiver diagnostics: %+v", diagnostics)
	}
	invalid := checkText("module main\nfn invalid(self) {}\n")
	bareSelfErrors := 0
	for _, diagnostic := range invalid {
		if diagnostic.Code == "VX-T086" {
			bareSelfErrors++
		}
	}
	if bareSelfErrors != 1 {
		t.Fatalf("bare self should produce one clear diagnostic outside an impl method: %+v", invalid)
	}
}

func TestGenericInherentMethodsInferAndAcceptExplicitArguments(t *testing.T) {
	valid := checkText(`module test
struct Holder { value: i32 }
impl Holder { fn identity<T>(self: ref Holder, value: T) -> T { return value } }
fn run() -> i32 { let holder = Holder { value: 0 }; return holder.identity(41) + holder.identity::<i32>(1) }
`)
	if len(valid) != 0 {
		t.Fatalf("generic inherent method calls were rejected: %+v", valid)
	}
	invalid := checkText(`module test
struct Holder {}
impl Holder { fn identity<T>(self: ref Holder, value: T) -> T { return value } }
fn run() -> i32 { let holder = Holder {}; return holder.identity::<bool>(41) }
`)
	for _, diagnostic := range invalid {
		if diagnostic.Code == "VX-T027" {
			return
		}
	}
	t.Fatalf("generic inherent method accepted an incompatible argument: %+v", invalid)
}

func TestChecksGenericInherentMethodBodyBeforeSpecialization(t *testing.T) {
	diagnostics := checkText(`module test
struct Holder {}
impl Holder { fn invalid<T>(self: ref Holder, value: T) -> T { return value + 1 } }
fn run() {}`)
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T026" || diagnostic.Code == "VX-T027" {
			return
		}
	}
	t.Fatalf("generic method body accepted arithmetic on an unconstrained type parameter: %+v", diagnostics)
}

func TestMethodCallsCheckArgumentsAndReceiverCapabilities(t *testing.T) {
	valid := checkText(`module main
struct Counter {}
impl Counter {
    fn read(self: ref Counter, amount: i32) -> i32 { return amount }
    fn reset(self: ref mut Counter) {}
    fn owned(self: Counter) -> i32 { return 3 }
}
fn use() -> i32 {
    let readOnly = Counter {}
    var writable = Counter {}
    writable.reset()
    return readOnly.read(4) + readOnly.owned()
}
`)
	if len(valid) != 0 {
		t.Fatalf("valid method calls rejected: %+v", valid)
	}
	invalid := checkText(`module main
struct Counter {}
impl Counter { fn reset(self: ref mut Counter, amount: i32) {} }
fn use() {
    let counter = Counter {}
    counter.reset("wrong")
}
`)
	hasMutableReceiver, hasArgumentType := false, false
	for _, diagnostic := range invalid {
		hasMutableReceiver = hasMutableReceiver || diagnostic.Code == "VX-T009"
		hasArgumentType = hasArgumentType || diagnostic.Code == "VX-T027"
	}
	if !hasMutableReceiver || !hasArgumentType {
		t.Fatalf("invalid method call was not diagnosed: %+v", invalid)
	}
}

func TestMethodCallsBorrowTemporaryReceiversForCallDuration(t *testing.T) {
	valid := checkText(`module main
struct Counter { value: i32 }
impl Counter {
    fn read(self: ref Counter) -> i32 { return self.value }
    fn bump(self: ref mut Counter) { self.value += 1 }
    fn reference(self: ref Counter) -> ref Counter { return self }
}
fn make_counter() -> Counter { return Counter { value: 4 } }
fn use() -> i32 { make_counter().bump(); return Counter { value: 6 }.read() }
`)
	if len(valid) != 0 {
		t.Fatalf("temporary method receivers rejected: %+v", valid)
	}
	invalid := checkText(`module main
struct Counter {}
impl Counter { fn reference(self: ref Counter) -> ref Counter { return self } }
fn use() -> ref Counter { return Counter {}.reference() }
`)
	found := false
	for _, diagnostic := range invalid {
		if diagnostic.Code == "VX-T086" && strings.Contains(diagnostic.Message, "temporary method receiver") {
			found = true
		}
	}
	if !found {
		t.Fatalf("temporary receiver reference escape was accepted: %+v", invalid)
	}
	escapingArgument := checkText(`module main
struct Counter {}
struct Box { item: ref Counter }
impl Counter { fn stash(self: ref Counter, box: ref mut Box) { box.item = self } }
fn use() { var counter = Counter {}; var box = Box { item: &counter }; Counter {}.stash(&mut box) }
`)
	found = false
	for _, diagnostic := range escapingArgument {
		if diagnostic.Code == "VX-T086" && strings.Contains(diagnostic.Message, "may escape") {
			found = true
		}
	}
	if !found {
		t.Fatalf("temporary receiver escape through a mutable reference argument was accepted: %+v", escapingArgument)
	}
}

func TestMethodCallsBorrowAddressableFieldReceivers(t *testing.T) {
	valid := checkText(`module main
struct Inner { value: i32 }
struct Outer { inner: Inner }
impl Inner {
    fn read(self: ref Inner) -> i32 { return self.value }
    fn increment(self: ref mut Inner) { self.value += 1 }
}
fn use(pointer: ref mut Outer) -> i32 { let fixed = Outer { inner: Inner { value: 1 } }; var changed = Outer { inner: Inner { value: 2 } }; changed.inner.increment(); (*pointer).inner.increment(); return fixed.inner.read() + changed.inner.read() }
`)
	if len(valid) != 0 {
		t.Fatalf("addressable field method receivers rejected: %+v", valid)
	}
	invalid := checkText(`module main
struct Inner {}
struct Outer { inner: Inner }
impl Inner { fn increment(self: ref mut Inner) {} }
fn use() { let outer = Outer { inner: Inner {} }; outer.inner.increment() }
`)
	found := false
	for _, diagnostic := range invalid {
		if diagnostic.Code == "VX-T009" {
			found = true
		}
	}
	if !found {
		t.Fatalf("mutable method borrowed a field of an immutable value: %+v", invalid)
	}
	noEscape := checkText(`module main
struct Inner {}
struct Outer { inner: Inner }
impl Inner { fn reference(self: ref Inner) -> ref Inner { return self } }
fn escape(outer: Outer) -> ref Inner { return outer.inner.reference() }
`)
	found = false
	for _, diagnostic := range noEscape {
		if diagnostic.Code == "VX-T086" {
			found = true
		}
	}
	if !found {
		t.Fatalf("reference to an addressable field escaped its owner: %+v", noEscape)
	}
}

func TestEnumMatchDefiniteAssignmentJoinsOnlyContinuingArms(t *testing.T) {
	good := checkText("module main\nenum State { Ready, Done }\nfn f(state: State) -> i32 { var result: i32; match state { State.Ready => { result = 1 }, State.Done => { result = 2 }, } return result }\n")
	if len(good) != 0 {

		t.Fatalf("exhaustive assignments should initialize the result: %+v", good)
	}
	bad := checkText("module main\nenum State { Ready, Done }\nfn f(state: State) -> i32 { var result: i32; match state { State.Ready => { result = 1 }, State.Done => {} } return result }\n")
	found := false
	for _, diagnostic := range bad {

		if diagnostic.Code == "VX-T014" {

			found = true

		}
	}
	if !found {

		t.Fatalf("result must remain maybe-uninitialized when one continuing arm skips assignment: %+v", bad)
	}
}
func TestEnumMatchExpressionDefiniteAssignmentJoinsAlternatives(t *testing.T) {
	good := checkText("module main\nenum State { Ready, Done }\nfn f(state: State) -> i32 { var result: i32; let ignored = match state { State.Ready => if true { result = 1; 0 } else { result = 1; 0 }, State.Done => if true { result = 2; 0 } else { result = 2; 0 } }; return result }\n")
	if len(good) != 0 {
		t.Fatalf("exhaustive expression arms should initialize the result: %+v", good)
	}
	bad := checkText("module main\nenum State { Ready, Done }\nfn f(state: State) -> i32 { var result: i32; let ignored = match state { State.Ready => if true { result = 1; 0 } else { result = 1; 0 }, State.Done => 0 }; return result }\n")
	found := false
	for _, diagnostic := range bad {
		if diagnostic.Code == "VX-T014" {
			found = true
		}
	}
	if !found {
		t.Fatalf("result must remain maybe-uninitialized when an expression arm skips assignment: %+v", bad)
	}
	leaked := checkText("module main\nenum State { Ready, Done }\nfn f(state: State) -> i32 { var result: i32; return match state { State.Ready => if true { result = 1; 0 } else { result = 1; 0 }, State.Done => result } }\n")
	found = false
	for _, diagnostic := range leaked {
		if diagnostic.Code == "VX-T014" {
			found = true
		}
	}
	if !found {
		t.Fatalf("initialization from one expression arm leaked into another: %+v", leaked)
	}
}
func TestManagedReferencesToLocals(t *testing.T) {
	diagnostics := checkText("module main\nstruct Box { value: ref i32 }\nfn forward(value: ref i32) -> ref i32 { return value }\nfn make() -> ref i32 { var value: i32 = 42; return &value }\nfn make_box() -> ref Box { var value: i32 = 42; let reference = &value; var box = Box { value: reference }; return &box }\nfn read() -> i32 { var value: i32 = 1; let reference = &value; value = 42; return *reference }\nfn main() { let reference = forward(make()); let result: i32 = *reference; let box = make_box(); let nested: i32 = *((*box).value); let values = [reference, (*box).value] }\n")
	if len(diagnostics) != 0 {

		t.Fatalf("unexpected reference diagnostics: %+v", diagnostics)
	}
}

func TestMutableReferencesAllowWrites(t *testing.T) {
	diagnostics := checkText("module main\nstruct Counter { value: i32 }\nstruct Outer { counter: Counter }\nfn increment(value: ref mut i32) { *value += 1 }\nfn run() { var count: i32 = 41; let alias = &mut count; increment(alias); *alias = 43; var counter = Counter { value: 1 }; let counterAlias = &mut counter; counterAlias.value += 1; var outer = Outer { counter: counter }; let outerAlias = &mut outer; outerAlias.counter.value += 1 }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("valid mutable-reference operations rejected: %+v", diagnostics)
	}
}

func TestRefExpressionFormsShareReferenceSemantics(t *testing.T) {
	valid := checkText("module main\nfn run() -> i32 { var value: i32 = 1; let readOnly = ref value; let writable = ref mut value; *writable = 42; return *readOnly }\n")
	if len(valid) != 0 {
		t.Fatalf("ref/ref mut expression forms rejected: %+v", valid)
	}
	invalid := checkText("module main\nfn run() { let value: i32 = 1; let writable = ref mut value }\n")
	for _, diagnostic := range invalid {
		if diagnostic.Code == "VX-T009" {
			return
		}
	}
	t.Fatalf("ref mut to immutable binding was not rejected: %+v", invalid)
}

func TestRefExpressionFormsMatchAddressOfDiagnostics(t *testing.T) {
	cases := []struct {
		name         string
		declarations string
		body         string
	}{
		{"immutable binding", "", "let value: i32 = 1; let alias = FORM value"},
		{"uninitialized binding", "", "var value: i32; let alias = FORM value"},
		{"constant", "", "let alias = FORM Value"},
		{"computed operand", "", "let value: i32 = 1; let alias = FORM (value + 1)"},
	}
	for _, test := range cases {
		for _, forms := range [][2]string{{"ref ", "&"}, {"ref mut ", "&mut "}} {
			if test.name == "immutable binding" && forms[0] == "ref " {
				continue // Read-only reference creation is valid for an immutable binding.
			}
			prefix := "module main\nconst Value: i32 = 1\n" + test.declarations + "\n"
			left := checkText(prefix + "fn run() { " + strings.Replace(test.body, "FORM", forms[0], 1) + " }\n")
			right := checkText(prefix + "fn run() { " + strings.Replace(test.body, "FORM", forms[1], 1) + " }\n")
			codes := func(diagnostics []Diagnostic) []string {
				result := make([]string, len(diagnostics))
				for i, diagnostic := range diagnostics {
					result[i] = diagnostic.Code + ":" + diagnostic.Message
				}
				return result
			}
			if strings.Join(codes(left), "\n") != strings.Join(codes(right), "\n") {
				t.Errorf("%s diagnostics differ for %q vs %q: ref forms=%v, address forms=%v", test.name, forms[0], forms[1], codes(left), codes(right))
			}
			if len(left) == 0 {
				t.Errorf("%s was accepted for both %q and %q", test.name, forms[0], forms[1])
			}
		}
	}
}

func TestFieldReferenceFormsAreAccepted(t *testing.T) {
	for _, expression := range []string{"ref box.value", "ref mut box.value", "&box.value", "&mut box.value"} {
		binding := "let box = Box { value: 1 }"
		if strings.Contains(expression, "mut") || strings.Contains(expression, "&mut") {
			binding = "var box = Box { value: 1 }"
		}
		source := "module main\nstruct Box { value: i32 }\nfn run() { " + binding + "; let alias = " + expression + " }\n"
		if diagnostics := checkText(source); len(diagnostics) != 0 {
			t.Errorf("%q should be accepted with managed-owner retention, got %+v", expression, diagnostics)
		}
	}
	returned := checkText("module main\nstruct Box { value: i32 }\nfn field(box: ref mut Box) -> ref mut i32 { return ref mut box.value }\n")
	if len(returned) != 0 {
		t.Fatalf("returning a field reference from its managed owner should type-check: %+v", returned)
	}
}

func TestFieldReferenceRejectsUnavailableMutableCapability(t *testing.T) {
	for _, test := range []struct{ source, code string }{
		{"module main\nstruct Box { value: i32 }\nfn run() { let box = Box { value: 1 }; let alias = ref mut box.value }\n", "VX-T009"},
		{"module main\nstruct Box { value: i32 }\nfn run(box: ref Box) { let alias = ref mut box.value }\n", "VX-T009"},
		{"module main\nstruct Box { value: i32 }\nfn run() { var box: Box; let alias = ref box.value }\n", "VX-T014"},
		{"module main\nstruct Box { value: i32 }\nfn make() -> Box { return Box { value: 1 } }\nfn run() { let alias = ref make().value }\n", "VX-T015"},
	} {
		found := false
		for _, diagnostic := range checkText(test.source) {
			found = found || diagnostic.Code == test.code
		}
		if !found {
			t.Errorf("invalid field reference did not report %s: %s", test.code, test.source)
		}
	}
}

func TestByteStringLiteralHasReadOnlyByteSliceType(t *testing.T) {
	diagnostics := checkText(`module main
fn read() -> []byte { return b"A\x00B" }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("byte string literal diagnostics: %+v", diagnostics)
	}
}

func TestMutableReferenceWritesRequireMutability(t *testing.T) {
	for _, source := range []string{
		"module main\nfn bad(value: ref i32) { *value = 2 }\n",
		"module main\nfn bad() { let value: i32 = 1; let alias = &mut value }\n",
	} {
		if diagnostics := checkText(source); len(diagnostics) == 0 {
			t.Errorf("expected mutable-reference operation to be rejected: %s", source)
		}
	}
	diagnostics := checkText(`module main
struct Inner { value: i32 }
struct Box { inner: ref mut Inner }
fn update() { var inner = Inner { value: 1 }; let box = Box { inner: &mut inner }; box.inner.value = 2 }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("mutable reference capability stored inside an immutable value was not preserved: %+v", diagnostics)
	}
	readOnlyChain := checkText(`module main
struct Inner { value: i32 }
struct Box { inner: ref Inner }
fn bad(value: ref mut Box) { value.inner.value = 2 }
`)
	found := false
	for _, diagnostic := range readOnlyChain {
		if diagnostic.Code == "VX-T009" {
			found = true
		}
	}
	if !found {
		t.Fatalf("write through a nested read-only reference was accepted: %+v", readOnlyChain)
	}
}
func TestRejectsUnsafeOrInvalidReferenceLayouts(t *testing.T) {
	for _, text := range []string{

		"module main\nconst Value: i32 = 1\nfn bad() -> ref i32 { return &Value }\n",

		"module main\nfn bad() -> ref i32 { var value: i32; return &value }\n",

		"module main\nfn bad() -> ref i32 { var value: i32 = 1; return &(value + 1) }\n",
	} {

		if diagnostics := checkText(text); len(diagnostics) == 0 {

			t.Errorf("expected rejection for %q", text)

		}
	}
}
func TestRejectsUnknownNameAndTypeMismatch(t *testing.T) {
	diagnostics := checkText("module main\nfn bad() -> i32 {\n let x: bool = 3\n return missing\n}\n")
	if len(diagnostics) < 2 {

		t.Fatalf("expected type and name errors, got %+v", diagnostics)
	}
}
func TestRequiresReturnOnEveryNonVoidPath(t *testing.T) {
	diagnostics := checkText("module main\nfn maybe(flag: bool) -> i32 {\n if flag { return 1 }\n}\n")
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-T004" {

		t.Fatalf("expected missing-return error, got %+v", diagnostics)
	}
}
func TestInfiniteLoopFlowAndBreaks(t *testing.T) {
	good := checkText("module main\nfn f() -> i32 { loop { return 3 } }\n")
	if len(good) != 0 {

		t.Fatalf("non-fallthrough loop should satisfy return analysis: %+v", good)
	}
	branchReturns := checkText("module main\nfn f(flag: bool) -> i32 { loop { if flag { return 1 } else { return 2 } } }\n")
	if len(branchReturns) != 0 {
		t.Fatalf("loop whose every body path returns should satisfy return analysis: %+v", branchReturns)
	}
	bad := checkText("module main\nfn f(stop: bool) -> i32 { loop { if stop { break } } }\n")
	found := false
	for _, d := range bad {

		if d.Code == "VX-T004" {

			found = true

		}
	}
	if !found {

		t.Fatalf("loop with break path must not satisfy return analysis: %+v", bad)
	}
	returnAndBreak := checkText("module main\nfn f(flag: bool) -> i32 { loop { if flag { break }; return 1 } }\n")
	found = false
	for _, d := range returnAndBreak {
		if d.Code == "VX-T004" {
			found = true
		}
	}
	if !found {
		t.Fatalf("return on one path must not hide a break path that exits without a value: %+v", returnAndBreak)
	}
}
func TestIntegerRangeLoopTypesAndScope(t *testing.T) {
	good := checkText("module main\nfn f() -> i32 { var total: i32 = 0; let end: i32 = 4; for i in 0..end { total += i }; for j in 0i32..4 { total += j }; return total }\n")
	if len(good) != 0 {

		t.Fatalf("valid integer range loop rejected: %+v", good)
	}
	bad := checkText("module main\nfn f() { for i in 0..2 { i = 1 } }\n")
	found := false
	for _, d := range bad {

		if d.Code == "VX-T009" {

			found = true

		}
	}
	if !found {

		t.Fatalf("range index should be immutable: %+v", bad)
	}
	bad = checkText("module main\nfn f() { for i in 0..true {} }\n")
	found = false
	for _, d := range bad {

		if d.Code == "VX-T026" {

			found = true

		}
	}
	if !found {

		t.Fatalf("noninteger range bound should fail: %+v", bad)
	}
	bad = checkText("module main\nfn f() { for i in 0i32..2u32 {} }\n")
	found = false
	for _, d := range bad {

		if d.Code == "VX-T027" {

			found = true

		}
	}
	if !found {

		t.Fatalf("explicitly mismatched integer bounds should fail: %+v", bad)
	}
	bad = checkText("module main\nfn f() -> i32 { var value: i32; for i in 0i32..1i32 { value = i }; return value }\n")
	found = false
	for _, d := range bad {

		if d.Code == "VX-T014" {

			found = true

		}
	}
	if !found {

		t.Fatalf("assignment inside a possibly empty range must not initialize an outer local: %+v", bad)
	}
}

func TestForInAcceptsArraysAndSlices(t *testing.T) {
	source := `module main
fn sum(items: []i32) -> i32 {
    var total: i32 = 0
    for item in items { total += item }
    return total
}
fn main() -> i32 {
    let values: [3]i32 = [4, 5, 6]
    var total: i32 = 0
    for value in values { total += value }
    return total + sum(values[..])
}`
	if diagnostics := checkText(source); len(diagnostics) != 0 {
		t.Fatalf("for-in array/slice diagnostics: %+v", diagnostics)
	}
}

func TestForInRejectsNonIterableTypes(t *testing.T) {
	diagnostics := checkText("module main\nfn main() { for value in 42 { let copy = value } }\n")
	found := false
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T026" {
			found = true
		}
	}
	if !found {
		t.Fatalf("for-in on an integer should be rejected, got %+v", diagnostics)
	}
}
func TestFixedArrayLiteralAndIndexSemantics(t *testing.T) {
	good := checkText("module main\nfn first(values: [3]i32) -> i32 { return values[1] }\nfn make_values() -> [3]i32 { return [4, 5, 6] }\nfn main() { var values: [3]i32 = make_values(); let item: i32 = first(values); values[0] = 8; values[1] += 2 }\n")
	if len(good) != 0 {

		t.Fatalf("valid array construction and indexing rejected: %+v", good)
	}
	for _, source := range []string{

		"module main\nfn main() { let values: [2]i32 = [1, 2, 3] }\n",

		"module main\nfn main() { let values = [1, 2]; let item = values[2] }\n",

		"module main\nfn main() { let values = [1, 2]; let item = values[-1] }\n",

		"module main\nfn main() { let values = [1, 2]; let item = values[true] }\n",

		"module main\nfn main() { let values = [1, true] }\n",

		"module main\nfn main() { let values = [] }\n",

		"module main\nfn main() { let values = [1, 2]; values[0] = 3 }\n",
	} {

		diagnostics := checkText(source)

		if len(diagnostics) == 0 {

			t.Errorf("expected array semantic diagnostic for %q", source)

		}
	}
}

func TestStringIndexingHasTargetedDiagnostic(t *testing.T) {
	diagnostics := checkText("module main\nfn invalid(text: str) -> byte { return text[0] }\n")
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T099" && strings.Contains(diagnostic.Message, "str is validated UTF-8 text") {
			return
		}
	}
	t.Fatalf("string indexing diagnostic = %+v, want VX-T099", diagnostics)
}

func TestStringSlicingHasTargetedDiagnostic(t *testing.T) {
	diagnostics := checkText("module main\nfn invalid(text: str) -> str { return text[0..1] }\n")
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T100" {
			return
		}
	}
	t.Fatalf("string slicing diagnostic = %+v, want VX-T100", diagnostics)
}
func TestBitwiseAndShiftOperatorsRequireIntegers(t *testing.T) {
	for _, source := range []string{

		"module main\nfn f() -> f32 { return 1f32 & 2f32 }\n",

		"module main\nfn f() -> f64 { return 1f64 << 2f64 }\n",

		"module main\nfn f() -> bool { return ~true }\n",

		"module main\nfn f() { var value: f32 = 1f32; value &= 2f32 }\n",
	} {

		diagnostics := checkText(source)

		found := false

		for _, diagnostic := range diagnostics {

			if diagnostic.Code == "VX-T048" {

				found = true

			}

		}

		if !found {

			t.Errorf("expected integer-only operator diagnostic for %q, got %+v", source, diagnostics)

		}
	}
	good := checkText("module main\nfn f() -> i32 { return ~(5 & 3) << 1 }\n")
	if len(good) != 0 {

		t.Fatalf("valid integer bitwise operators rejected: %+v", good)
	}
}
func TestDefiniteAssignmentMergesBothBranches(t *testing.T) {
	bad := checkText("module main\nfn f(flag: bool) -> i32 { var x: i32; if flag { x = 1 }; return x }\n")
	found := false
	for _, d := range bad {

		if d.Code == "VX-T014" {

			found = true

		}
	}
	if !found {

		t.Fatalf("expected uninitialized read after one-sided assignment, got %+v", bad)
	}
	good := checkText("module main\nfn f(flag: bool) -> i32 { var x: i32; if flag { x = 1 } else { x = 2 }; return x }\n")
	if len(good) != 0 {

		t.Fatalf("both branches assign, got %+v", good)
	}
	loopOnly := checkText("module main\nfn f(flag: bool) -> i32 { var x: i32; while flag { x = 1 }; return x }\n")
	found = false
	for _, d := range loopOnly {

		if d.Code == "VX-T014" {

			found = true

		}
	}
	if !found {

		t.Fatalf("loop may execute zero times; expected uninitialized-read error, got %+v", loopOnly)
	}
	breakSkipsAssignment := checkText("module main\nfn f() -> i32 { var x: i32; loop { break; x = 1 }; return x }\n")
	found = false
	for _, diagnostic := range breakSkipsAssignment {
		if diagnostic.Code == "VX-T014" {
			found = true
		}
	}
	if !found {
		t.Fatalf("assignment after break must not initialize x on the loop exit: %+v", breakSkipsAssignment)
	}
	goodLoopExit := checkText("module main\nfn f(flag: bool) -> i32 { var x: i32; loop { if flag { x = 1; break } else { x = 2; break } }; return x }\n")
	if len(goodLoopExit) != 0 {
		t.Fatalf("all reachable loop exits initialize x: %+v", goodLoopExit)
	}
	missingLoopExit := checkText("module main\nfn f(flag: bool) -> i32 { var x: i32; loop { if flag { x = 1; break } else { break } }; return x }\n")
	found = false
	for _, diagnostic := range missingLoopExit {
		if diagnostic.Code == "VX-T014" {
			found = true
		}
	}
	if !found {
		t.Fatalf("every reachable break must initialize x: %+v", missingLoopExit)
	}
	returnAndBreak := checkText("module main\nfn f(flag: bool) -> i32 { var x: i32; loop { if flag { return 0 } else { x = 1; break } }; return x }\n")
	if len(returnAndBreak) != 0 {
		t.Fatalf("return paths are excluded from loop exit initialization: %+v", returnAndBreak)
	}
	continueSkipsAssignment := checkText("module main\nfn f() -> i32 { var x: i32; loop { continue; x = 1; break }; return x }\n")
	found = false
	for _, diagnostic := range continueSkipsAssignment {
		if diagnostic.Code == "VX-T014" {
			found = true
		}
	}
	if !found {
		t.Fatalf("assignment after continue must not initialize x: %+v", continueSkipsAssignment)
	}
	returnSkipsAssignment := checkText("module main\nfn f() -> i32 { var x: i32; return 1; x = 2 }\n")
	found = false
	for _, diagnostic := range returnSkipsAssignment {
		if diagnostic.Code == "VX-T005" {
			found = true
		}
	}
	if !found {
		t.Fatalf("return must make later statements unreachable: %+v", returnSkipsAssignment)
	}
}
func TestContextualIntegerTypesAndSuffixes(t *testing.T) {
	good := checkText("module main\nfn f() -> i8 { let x: i8 = 1 + 2; return x }\n")
	if len(good) != 0 {

		t.Fatalf("contextually fitting arithmetic rejected: %+v", good)
	}
	bad := checkText("module main\nfn f() -> i32 { return 3u64 }\n")
	if len(bad) == 0 {

		t.Fatal("explicit u64 suffix must not silently convert to i32")
	}
}

func TestByteSuffixUsesU8AliasRange(t *testing.T) {
	good := checkText("module main\nfn value() -> byte { return 255byte }\n")
	if len(good) != 0 {
		t.Fatalf("byte suffix at its upper bound rejected: %+v", good)
	}
	bad := checkText("module main\nfn value() -> byte { return 256byte }\n")
	for _, diagnostic := range bad {
		if diagnostic.Code == "VX-T024" {
			return
		}
	}
	t.Fatalf("out-of-range byte suffix was not rejected: %+v", bad)
}

func TestByteIsFullyTransparentU8Alias(t *testing.T) {
	const valid = `module main
fn asU8(value: byte) -> u8 { let copy: u8 = value; return copy }
fn asByte(value: u8) -> byte { let copy: byte = value; return copy }
fn nested(value: Option<byte>) -> Option<u8> { return value }
fn closureType(value: fn(byte) -> byte) -> fn(u8) -> u8 { return value }
fn assign() { var value: byte = 1byte; value = 2u8; let copy: u8 = value }
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("byte/u8 alias-compatible program rejected: %+v", diagnostics)
	}
	const invalid = `module main
fn wider(value: i16) {}
fn invalid(value: byte) { wider(value) }
`
	for _, diagnostic := range checkText(invalid) {
		if diagnostic.Code == "VX-T027" {
			return
		}
	}
	t.Fatalf("byte unexpectedly converted implicitly to i16: %+v", checkText(invalid))
}
func TestTypeAliasesAreTransparentAndCyclesAreDiagnosed(t *testing.T) {
	good := checkText("module main\ntype Count = i32\ntype Counts = [2]Count\nfn identity(value: Count) -> Count { return value }\nfn main() { let values: Counts = [1, 2]; let result: Count = identity(values[1]) }\n")
	if len(good) != 0 {

		t.Fatalf("valid aliases were rejected: %+v", good)
	}
	for _, source := range []string{

		"module main\ntype First = Second\ntype Second = First\nfn f(value: First) {}\n",

		"module main\ntype Count = Missing\nfn f() {}\n",
	} {

		diagnostics := checkText(source)

		if len(diagnostics) == 0 {

			t.Errorf("invalid aliases were accepted: %s", source)

		}
	}
	cycle := checkText("module main\ntype First = Second\ntype Second = First\nfn f(value: First) {}\n")
	found := false
	for _, diagnostic := range cycle {

		if diagnostic.Code == "VX-T049" && strings.Contains(diagnostic.Message, "cyclic") {

			found = true

		}
	}
	if !found {

		t.Fatalf("expected a type alias cycle diagnostic, got %+v", cycle)
	}
	duplicate := checkText("module main\ntype Count = i32\ntype Count = i64\nfn f() {}\n")
	found = false
	for _, diagnostic := range duplicate {

		if diagnostic.Code == "VX-T001" {

			found = true

		}
	}
	if !found {

		t.Fatalf("expected duplicate type alias diagnostic, got %+v", duplicate)
	}
}
func TestRejectsBooleanOrdering(t *testing.T) {
	diagnostics := checkText("module main\nfn f() -> bool { return true < false }\n")
	if len(diagnostics) == 0 {

		t.Fatal("boolean ordering must be rejected")
	}
}
func TestRejectsUnsupportedImportsAndInterpolation(t *testing.T) {
	diagnostics := checkText("module main\nimport \"missing/module\"\nstruct Point { x: i32 }\nfn main() { let message = f\"value={Point { x: 1 }}\" }\n")
	if len(diagnostics) < 2 {

		t.Fatalf("expected import and interpolation diagnostics, got %+v", diagnostics)
	}
}

func TestInterpolatedStringFormatsSupportedPrimitiveTypes(t *testing.T) {
	diagnostics := checkText(`module main
fn render(text: str, letter: char, flag: bool, signed: i64, unsigned: u32, decimal: f64) -> str {
    return f"{text}:{letter}:{flag}:{signed}:{unsigned}:{decimal}"
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("primitive interpolation was rejected: %+v", diagnostics)
	}
}

func TestInterpolatedStringRequiresDeclaredDisplayInterface(t *testing.T) {
	diagnostics := checkText(`module main
struct Point { x: i32 }
fn render(point: Point) -> str { return f"{point}" }
`)
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T032" && strings.Contains(diagnostic.Message, "declared Display interface") {
			return
		}
	}
	t.Fatalf("custom interpolation should report the unsupported Display type: %+v", diagnostics)
}

func TestInterpolatedStringUsesConcreteDisplayMethod(t *testing.T) {
	diagnostics := checkText(`module main
interface Display { fn display(self: ref Self) -> str }
struct Point { x: i32 }
impl Point { fn display(self: ref Point) -> str { return "point" } }
fn render(point: Point) -> str { return f"value={point}" }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("custom Display interpolation was rejected: %+v", diagnostics)
	}
}

func TestInterpolatedStringUsesDeclaredGenericDisplayBound(t *testing.T) {
	diagnostics := checkText(`module main
interface Display { fn display(self: ref Self) -> str }
struct Point { x: i32 }
impl Point { fn display(self: ref Point) -> str { return "point" } }
fn render<T: Display>(value: T) -> str { return f"value={value}" }
fn use(point: Point) -> str { return render::<Point>(point) }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("generic Display interpolation was rejected: %+v", diagnostics)
	}
}

func TestInterpolatedStringRejectsInvalidDisplayImplementations(t *testing.T) {
	cases := []struct {
		name, method string
	}{
		{name: "missing method"},
		{name: "wrong result", method: `fn display(self: ref Point) -> i32 { return 1 }`},
		{name: "wrong receiver", method: `fn display(self: Point) -> str { return "point" }`},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			method := test.method
			if method != "" {
				method = "impl Point { " + method + " }"
			}
			diagnostics := checkText(`module main
interface Display { fn display(self: ref Self) -> str }
struct Point { x: i32 }
` + method + `
fn render(point: Point) -> str { return f"value={point}" }
`)
			for _, diagnostic := range diagnostics {
				if diagnostic.Code == "VX-T032" && strings.Contains(diagnostic.Message, "Display") {
					return
				}
			}
			t.Fatalf("invalid Display implementation should report VX-T032: %+v", diagnostics)
		})
	}
}
func TestStdIOAliasResolvesPrintIntrinsic(t *testing.T) {
	diagnostics := checkText("module main\nimport \"std/io\" as output\nfn main() { output.println(1) }\n")
	if len(diagnostics) != 0 {

		t.Fatalf("unexpected diagnostics: %+v", diagnostics)
	}
}
func TestNegativeMinimumIntegerLiteralFitsContext(t *testing.T) {
	for _, source := range []string{

		"module main\nfn f() -> i8 { return -128 }\n",

		"module main\nfn f() -> i8 { return -128i8 }\n",
	} {

		diagnostics := checkText(source)

		if len(diagnostics) != 0 {

			t.Errorf("minimum i8 rejected: %+v", diagnostics)

		}
	}
}
func TestAllowsI128Print(t *testing.T) {
	diagnostics := checkText("module main\nimport \"std/io\"\nfn main() { io.println(1i128); io.println(1u128) }\n")
	if len(diagnostics) != 0 {

		t.Fatalf("i128/u128 print should type-check: %+v", diagnostics)
	}
}
func TestTypedTopLevelConstant(t *testing.T) {
	text := "module main\nconst Twice: i32 = Answer * 2\nconst Answer: i32 = 40 + 2\nfn main() -> i32 { return Twice }\n"
	diagnostics := checkText(text)
	if len(diagnostics) != 0 {

		t.Fatalf("constant reference failed: %+v", diagnostics)
	}
	tokens, _ := lexer.Lex(source.New("constant.vx", []byte(text)))
	program, _ := parser.Parse(tokens)
	result, diagnostics := Check(program)
	if len(diagnostics) != 0 {

		t.Fatalf("constant check: %+v", diagnostics)
	}
	literal, ok := result.Constants["Twice"].Value.(*parser.LiteralExpr)
	if !ok || literal.Text != "84" {

		t.Fatalf("referenced constant not folded to integer literal: %#v", result.Constants["Twice"].Value)
	}
	diagnostics = checkText("module main\nconst Bad: i8 = 127 + 1\nfn main() {}\n")
	found := false
	for _, d := range diagnostics {

		if d.Code == "VX-T024" {

			found = true

		}
	}
	if !found {

		t.Fatalf("expected compile-time overflow diagnostic: %+v", diagnostics)
	}
	diagnostics = checkText("module main\nconst Bad: i32 = 1 / 0\nfn main() {}\n")
	found = false
	for _, d := range diagnostics {

		if d.Code == "VX-T041" {

			found = true

		}
	}
	if !found {

		t.Fatalf("expected compile-time division-by-zero diagnostic: %+v", diagnostics)
	}
	diagnostics = checkText("module main\nconst First: i32 = Second + 1\nconst Second: i32 = First + 1\nfn main() {}\n")
	found = false
	for _, d := range diagnostics {

		if d.Code == "VX-T042" && strings.Contains(d.Message, "cyclic") {

			found = true

		}
	}
	if !found {

		t.Fatalf("expected explicit cycle diagnostic: %+v", diagnostics)
	}
	diagnostics = checkText("module main\nconst Missing: i32 = NotDeclared + 1\nfn main() {}\n")
	found = false
	for _, d := range diagnostics {

		if d.Code == "VX-T008" && strings.Contains(d.Message, "NotDeclared") {

			found = true

		}
	}
	if !found {

		t.Fatalf("expected unknown name diagnostic in constant expression: %+v", diagnostics)
	}
}
func TestConstantEvaluationResourceLimits(t *testing.T) {
	if diagnostics := checkText("module main\nconst Value: i32 = 1 + 2 * 3\nfn main() {}\n"); len(diagnostics) != 0 {
		t.Fatalf("small constant should fold normally: %+v", diagnostics)
	}
	deepSigns := strings.Repeat("+-", maxConstantExpressionDepth/2+20)
	deep := "module main\nconst Deep: i32 = " + deepSigns + "1\nfn main() {}\n"
	if diagnostics := checkText(deep); !hasDiagnostic(diagnostics, "VX-T098") {
		t.Fatalf("over-depth constant should report VX-T098, got %+v", diagnostics)
	}
	large := "module main\nconst Large = 0x1" + strings.Repeat("0", maxConstantIntegerBits/4+16) + "\nfn main() {}\n"
	if diagnostics := checkText(large); !hasDiagnostic(diagnostics, "VX-T098") {
		t.Fatalf("over-limit integer should report VX-T098, got %+v", diagnostics)
	}

	var broad parser.Expr
	level := make([]parser.Expr, maxConstantExpressionNodes+1)
	for index := range level {
		level[index] = &parser.LiteralExpr{Kind: lexer.Integer, Text: "1"}
	}
	for len(level) > 1 {
		next := make([]parser.Expr, 0, (len(level)+1)/2)
		for index := 0; index < len(level); index += 2 {
			if index+1 == len(level) {
				next = append(next, level[index])
				continue
			}
			next = append(next, &parser.BinaryExpr{Operator: lexer.Plus, Left: level[index], Right: level[index+1]})
		}
		level = next
	}
	broad = level[0]
	if exceeded, _ := constantExpressionExceedsBudget(broad); !exceeded {
		t.Fatal("constant preflight accepted a tree over the node budget")
	}
}

func TestStructLiteralFieldAccessAndByValueCalls(t *testing.T) {
	source := "module main\nstruct Point { x: i32, y: i32 }\nfn identity(value: Point) -> Point { return value }\nfn main() -> i32 { let point: Point = identity(Point { x: 20, y: 22 }); return point.x + point.y }\n"
	if diagnostics := checkText(source); len(diagnostics) != 0 {

		t.Fatalf("valid struct value program rejected: %+v", diagnostics)
	}
}
func TestStructTypesAreNominalAndLiteralsRequireEveryField(t *testing.T) {
	for _, source := range []string{

		"module main\nstruct First { value: i32 }\nstruct Second { value: i32 }\nfn bad() { let first: First = Second { value: 1 } }\n",

		"module main\nstruct Point { x: i32, y: i32 }\nfn bad() { let point = Point { x: 1 } }\n",

		"module main\nstruct Point { x: i32 }\nfn bad() { let point = Point { x: 1, x: 2 } }\n",

		"module main\nstruct Point { x: i32 }\nfn bad() { let point = Point { y: 1 } }\n",

		"module main\nstruct Point { x: i32 }\nfn bad() { let point = Point { x: true } }\n",
	} {

		if diagnostics := checkText(source); len(diagnostics) == 0 {

			t.Errorf("invalid struct program accepted: %s", source)

		}
	}
}
func TestStructFieldReadsAndVisibility(t *testing.T) {
	valid := "module main\nstruct Point { pub x: i32, y: i32 }\nfn read(point: Point) -> i32 { return point.x + point.y }\n"
	if diagnostics := checkText(valid); len(diagnostics) != 0 {

		t.Fatalf("same-module private field access rejected: %+v", diagnostics)
	}
	programText := "module app\nstruct Point { pub x: i32, y: i32 }\nfn read(point: Point) -> i32 { return point.y }\n"
	tokens, _ := lexer.Lex(source.New("access.vx", []byte(programText)))
	program, _ := parser.Parse(tokens)
	program.Declarations[0].(*parser.StructDecl).ModulePath = "types"
	program.Declarations[1].(*parser.Function).ModulePath = "consumer"
	_, diagnostics := Check(program)
	found := false
	for _, diagnostic := range diagnostics {

		if diagnostic.Code == "VX-T055" {

			found = true

		}
	}
	if !found {

		t.Fatalf("expected private field access diagnostic, got %+v", diagnostics)
	}
}
func TestStructRejectsRecursiveByValueLayout(t *testing.T) {
	for _, source := range []string{

		"module main\nstruct Node { next: Node }\nfn main() {}\n",

		"module main\nstruct First { second: Second }\nstruct Second { first: First }\nfn main() {}\n",

		"module main\nstruct Node { children: [2]Node }\nfn main() {}\n",
	} {

		diagnostics := checkText(source)

		found := false

		for _, diagnostic := range diagnostics {

			if diagnostic.Code == "VX-T051" {

				found = true

			}

		}

		if !found {

			t.Errorf("expected recursive layout diagnostic for %q, got %+v", source, diagnostics)

		}
	}
}
func TestStructFieldAssignmentRequiresMutableInitializedOwner(t *testing.T) {
	valid := "module main\nstruct Point { x: i32 }\nfn update() -> i32 { var point = Point { x: 20 }; point.x += 22; return point.x }\n"
	if diagnostics := checkText(valid); len(diagnostics) != 0 {

		t.Fatalf("valid mutable field assignment rejected: %+v", diagnostics)
	}
	for _, source := range []string{

		"module main\nstruct Point { x: i32 }\nfn bad() { let point = Point { x: 1 }; point.x = 2 }\n",

		"module main\nstruct Point { x: i32 }\nfn bad() { var point: Point; point.x = 2 }\n",

		"module main\nstruct Point { x: i32 }\nfn bad() { var point = Point { x: 1 }; point.x = true }\n",
	} {

		if diagnostics := checkText(source); len(diagnostics) == 0 {

			t.Errorf("invalid field assignment accepted: %s", source)

		}
	}
}
func TestBooleanAndIntegerLiteralMatchPatterns(t *testing.T) {
	valid := `
module main
fn boolean(value: bool) -> i32 {
    return match value { true => 1, false => 0 }}
fn integer(value: i32) -> i32 {
    return match value { 0 => 0, 42 => 1, _ => -1 }}
fn statement(value: bool) {
    match value { true => {}, false => {} }}
fn floating(value: f64) -> i32 {
    return match value { -1.5f64 => 1, _ => 0 }}
fn character(value: char) -> i32 {
    return match value { 'x' => 1, '\u{e9}' => 2, _ => 0 }}`
	valid += "\nfn string(value: str) -> i32 { return match value { \"ready\" => 1, `busy` => 2, _ => 0 } }\nfn stringExpression(value: str) -> i32 { return match value { \"ready\" => 1, `busy` => 2, _ => -1 } }\n"
	if diagnostics := checkText(valid); len(diagnostics) != 0 {

		t.Fatalf("valid literal matches rejected: %+v", diagnostics)
	}
	for _, source := range []string{

		"module main\nfn f(value: bool) -> i32 { return match value { true => 1 } }\n",

		"module main\nfn f(value: i32) -> i32 { return match value { 1 => 1, 2 => 2 } }\n",

		"module main\nfn f(value: i32) -> i32 { return match value { 1 => 1, 1 => 2, _ => 0 } }\n",

		"module main\nfn f(value: f64) -> i32 { return match value { 1.0f64 => 1, 1.00f64 => 2, _ => 0 } }\n",

		"module main\nfn f(value: f64) -> i32 { return match value { 0.0f64 => 1, -0.0f64 => 2, _ => 0 } }\n",

		"module main\nfn f(value: f64) -> i32 { return match value { 1e999f64 => 1, _ => 0 } }\n",

		"module main\nfn f(value: f32) -> i32 { return match value { 1e39f32 => 1, _ => 0 } }\n",

		"module main\nfn f(value: char) -> i32 { return match value { 'x' => 1, 'x' => 2, _ => 0 } }\n",

		"module main\nfn f(value: str) -> i32 { return match value { \"ready\" => 1 } }\n",

		"module main\nfn f(value: str) -> i32 { return match value { \"ready\" => 1, `ready` => 2, _ => 0 } }\n",

		"module main\nfn f(value: i32) -> i32 { return match value { true => 1, _ => 0 } }\n",
	} {

		if diagnostics := checkText(source); len(diagnostics) == 0 {

			t.Errorf("invalid literal match accepted: %s", source)

		}
	}
}

func TestFloatPatternDuplicatesUseTargetPrecision(t *testing.T) {
	for _, source := range []string{
		"module main\nfn f(value: f32) -> i32 { return match value { 16777216.0f32 => 1, 16777217.0f32 => 2, _ => 0 } }\n",
		"module main\nfn f(value: f32) -> i32 { return match value { 16777216.0 => 1, 16777217.0 => 2, _ => 0 } }\n",
	} {
		diagnostics := checkText(source)
		foundDuplicate := false
		for _, diagnostic := range diagnostics {
			if diagnostic.Code == "VX-T064" {
				foundDuplicate = true
			}
		}
		if !foundDuplicate {
			t.Errorf("f32 literals equal after rounding were not diagnosed as duplicate arms: %s (%+v)", source, diagnostics)
		}
	}

	distinctF64 := checkText("module main\nfn f(value: f64) -> i32 { return match value { 16777216.0f64 => 1, 16777217.0f64 => 2, _ => 0 } }\n")
	if len(distinctF64) != 0 {
		t.Fatalf("distinct f64 literal arms were treated as duplicates: %+v", distinctF64)
	}
}

func TestFloatLiteralsOutsideFiniteTypeRangeAreDiagnosed(t *testing.T) {
	for _, source := range []string{
		"module main\nfn f(value: f32) -> i32 { return match value { 1e39f32 => 1, _ => 0 } }\n",
		"module main\nfn f(value: f64) -> i32 { return match value { 1e999f64 => 1, _ => 0 } }\n",
	} {
		diagnostics := checkText(source)
		if len(diagnostics) != 1 || diagnostics[0].Code != "VX-T091" {
			t.Errorf("out-of-range float literal diagnostics = %+v, want only VX-T091: %s", diagnostics, source)
		}
	}
}

func TestFloatLiteralsMayUnderflowToFiniteIEEEValues(t *testing.T) {
	source := `module main
fn underflow() -> f64 { return 1e-999 }
fn subnormal() -> f64 { return 1e-320f64 }
fn f32_underflow() -> f32 { return 1e-999f32 }
`
	if diagnostics := checkText(source); len(diagnostics) != 0 {
		t.Fatalf("finite underflow should follow IEEE rounding: %+v", diagnostics)
	}
}

func TestUnsuffixedFloatDefaultsToF64(t *testing.T) {
	valid := `module main
fn inferred() -> f64 { let value = 1.25; return value }
fn explicit_f32() -> f32 { return 1.25f32 }
fn arithmetic() -> f64 { return 1.0 + 2.0 }
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("f64 default or explicit f32 suffix rejected: %+v", diagnostics)
	}
	for _, source := range []struct {
		text string
		code string
	}{
		{"module main\nfn f() -> f32 { return 1.0 }\n", "VX-T027"},
		{"module main\nfn f() -> f32 { return 1.0f64 }\n", "VX-T027"},
	} {
		diagnostics := checkText(source.text)
		if len(diagnostics) != 1 || diagnostics[0].Code != source.code {
			t.Errorf("diagnostics = %+v, want only %s: %s", diagnostics, source.code, source.text)
		}
	}
}

func TestStringLiteralMatchPatternsUseDecodedValues(t *testing.T) {
	valid := "module main\nfn choose(value: str) -> i32 { return match value { \"ready\" => 1, `busy` => 2, _ => 0 } }\n"
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("string literal match patterns rejected: %+v", diagnostics)
	}
	missingFallback := checkText(`module main
fn choose(value: str) -> i32 { return match value { "ready" => 1 } }
`)
	foundNonExhaustive := false
	for _, diagnostic := range missingFallback {
		if diagnostic.Code == "VX-T065" {
			foundNonExhaustive = true
		}
	}
	if !foundNonExhaustive {
		t.Fatalf("string literal match without fallback was accepted: %+v", missingFallback)
	}
	duplicate := checkText("module main\nfn choose(value: str) -> i32 { return match value { \"ready\" => 1, `ready` => 2, _ => 0 } }\n")
	foundDuplicate := false
	for _, diagnostic := range duplicate {
		if diagnostic.Code == "VX-T064" {
			foundDuplicate = true
		}
	}
	if !foundDuplicate {
		t.Fatalf("ordinary and raw equivalent string patterns were not diagnosed as duplicates: %+v", duplicate)
	}
}

func TestExplicitlyGroupedComparisonCanBeCompared(t *testing.T) {
	source := `module main
fn below(a: i32, b: i32) -> bool { return (a < b) == true }
`
	if diagnostics := checkText(source); len(diagnostics) != 0 {
		t.Fatalf("explicitly grouped comparison rejected: %+v", diagnostics)
	}
}

func TestAddressOfAndBitwiseAndHaveDistinctSemantics(t *testing.T) {
	source := "module main\nfn combine(value: i32, mask: i32) -> i32 { return value & mask + *&value }\n"
	if diagnostics := checkText(source); len(diagnostics) != 0 {
		t.Fatalf("unary address-of and binary bitwise-and rejected: %+v", diagnostics)
	}
}

func TestNumericCastsRequireNumericSourceAndTarget(t *testing.T) {
	valid := `module main
type Count = i64
fn convert(value: Count, real: f64) -> f32 {
    let narrow: i8 = value as i8
    let integer: i32 = real as i32
    let widened: f64 = integer as f64
    return real as f32
}
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("valid numeric casts rejected: %+v", diagnostics)
	}
	for _, test := range []struct{ source, code string }{
		{source: "module main\nfn invalid(value: bool) -> i32 { return value as i32 }\n", code: "VX-T090"},
		{source: "module main\nfn invalid(value: i32) -> bool { return value as bool }\n", code: "VX-T090"},
		{source: "module main\nfn invalid(value: i32) -> i32 { return value as Missing }\n", code: "VX-T003"},
		{source: "module main\nfn invalid() -> i32 { return missing as i32 }\n", code: "VX-T008"},
	} {
		diagnostics := checkText(test.source)
		if len(diagnostics) != 1 || diagnostics[0].Code != test.code {
			t.Errorf("invalid numeric cast diagnostics for %q = %+v, want one %s", test.source, diagnostics, test.code)
		}
	}
}

func TestSingletonTupleRequiresTrailingCommaSemantically(t *testing.T) {
	valid := `module main
fn grouped() -> i32 { return (1) }
fn singleton() -> (i32,) { return (1,) }
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("valid grouping or singleton tuple rejected: %+v", diagnostics)
	}
	invalid := `module main
fn singleton() -> (i32,) { return (1) }
`
	diagnostics := checkText(invalid)
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-T025" || diagnostics[0].Message != "integer literal cannot have type (i32,)" {
		t.Fatalf("grouped scalar used as singleton tuple diagnostics = %+v, want targeted VX-T025", diagnostics)
	}
}

func TestOrPatternsCoverAlternativesAndRequireEquivalentBindings(t *testing.T) {
	valid := `
module main
enum State { Ready, Done, Other }
fn expression(value: State) -> i32 {
    return match value { State.Ready | State.Done => 1, State.Other => 0 }}
fn boolean(value: bool) -> i32 {
    return match value { true | false => 1 }}`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {

		t.Fatalf("valid or-patterns rejected: %+v", diagnostics)
	}
	for _, source := range []string{

		`
module main
enum State { Ready, Done }
fn f(value: State) -> i32 { return match value { State.Ready | Nope => 1, State.Done => 0 } }`,

		`
module main
enum State { Value(i32), Empty }
fn f(value: State) -> i32 { return match value { State.Value(number) | State.Empty => 1, State.Value(_) => 0 } }`,

		`
module main
enum State { Ready, Done }
fn f(value: State) -> i32 { return match value { State.Ready | x => 1 } }`,
	} {

		if diagnostics := checkText(source); len(diagnostics) == 0 {

			t.Errorf("invalid or-pattern accepted: %s", source)

		}
	}
	bindingValid := "module main\nenum Number { Whole(i32), Count(i32), Empty }\nfn expression(value: Number) -> i32 { return match value { Number.Whole(number) | Number.Count(number) if number > 0 => number, Number.Whole(_) | Number.Count(_) => 0, Number.Empty => 0 } }\nfn statement(value: Number) -> i32 { match value { Number.Whole(number) | Number.Count(number) => { return number }, Number.Empty => { return 0 } } }\n"
	if diagnostics := checkText(bindingValid); len(diagnostics) != 0 {

		t.Fatalf("equivalent binding alternatives rejected: %+v", diagnostics)
	}
	wildcardValid := "module main\nenum State { Ready, Done }\nfn f(value: State) -> i32 { return match value { State.Ready | _ => 1 } }\n"
	if diagnostics := checkText(wildcardValid); len(diagnostics) != 0 {

		t.Fatalf("non-binding wildcard alternative rejected: %+v", diagnostics)
	}
	for _, source := range []string{

		"module main\nenum State { Left(i32), Right(i32), Empty }\nfn f(value: State) -> i32 { return match value { State.Left(left) | State.Right(right) => 1, State.Empty => 0 } }\n",

		"module main\nenum State { Left(i32), Right(bool), Empty }\nfn f(value: State) -> i32 { return match value { State.Left(item) | State.Right(item) => 1, State.Empty => 0 } }\n",
	} {

		diagnostics := checkText(source)

		found := false

		for _, diagnostic := range diagnostics {

			found = found || diagnostic.Code == "VX-T075"

		}

		if !found {

			t.Errorf("or-pattern with unequal bindings did not report VX-T075: %+v", diagnostics)

		}
	}
}

func TestDeferInsideLoopIsAcceptedForPerExecutionRegistration(t *testing.T) {
	diagnostics := checkText(`module test
fn close() {}
fn run(count: int) { var index = 0; while index < count { defer close(); index += 1; } }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("loop defer should be accepted with dynamic per-execution registration: %+v", diagnostics)
	}
}

func TestDeferRejectsUninitializedFunctionPointer(t *testing.T) {
	diagnostics := checkText(`module test
fn run() { var callback: fn() -> void; defer callback(); }
`)
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-T014" {
			return
		}
	}
	t.Fatalf("defer must reject an uninitialized function pointer: %+v", diagnostics)
}

func TestNeverFunctionResultRequiresDivergence(t *testing.T) {
	valid := `module main
fn stop() -> never { loop {} }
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
fn shortCircuitNever() -> bool { return false && stop() }
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("diverging never function rejected: %+v", diagnostics)
	}

	invalid := `module main
fn stop() -> never { return }
`
	diagnostics := checkText(invalid)
	if !hasDiagnostic(diagnostics, "VX-T010") {
		t.Fatalf("never function must not return normally, got %+v", diagnostics)
	}
	for _, source := range []string{
		"module main\nfn f(value: never) {}\n",
		"module main\nfn stop() -> never { loop {} }\nfn f() { let value: never = stop() }\n",
		"module main\nstruct Holder { value: never }\n",
		"module main\nenum Holder { Value(never) }\n",
	} {
		diagnostics := checkText(source)
		if !hasDiagnostic(diagnostics, "VX-T003") {
			t.Errorf("never storage/parameter position should be rejected: source=%q diagnostics=%+v", source, diagnostics)
		}
		if len(diagnostics) != 1 {
			t.Errorf("expected one focused never diagnostic: source=%q diagnostics=%+v", source, diagnostics)
		}
	}
}

func TestNeverFlowsThroughClosureAndGenericFunctionResults(t *testing.T) {
	source := `module main
fn stop() -> never { loop {} }
fn invoke<T>(function: fn() -> T) -> T { return function() }
fn use_closure() -> i32 {
    let terminate: fn() -> never = fn() -> never { loop {} }
    return terminate()
}
fn use_generic() -> i32 {
    return invoke::<never>(fn() -> never { loop {} })
}
`
	if diagnostics := checkText(source); len(diagnostics) != 0 {
		t.Fatalf("never closure/generic result should propagate as bottom: %+v", diagnostics)
	}
}

func TestBreakAndContinueRequireTheCurrentFunctionLoop(t *testing.T) {
	valid := `module main
fn count(limit: i32) -> i32 {
    var value: i32 = 0
    loop {
        if value >= limit { break }
        value += 1
        continue
    }
    return value
}
fn nested() {
    while true {
        loop { break }
        continue
    }
}
`
	if diagnostics := checkText(valid); len(diagnostics) != 0 {
		t.Fatalf("loop-local break/continue rejected: %+v", diagnostics)
	}

	invalid := `module main
fn outside() { break; continue }
fn closure_boundary() {
    while true {
        let callback: fn() -> void = fn() { break; continue }
        break
    }
}
`
	diagnostics := checkText(invalid)
	foundBreak, foundContinue := 0, 0
	for _, diagnostic := range diagnostics {
		switch diagnostic.Code {
		case "VX-T012":
			foundBreak++
		case "VX-T013":
			foundContinue++
		}
	}
	if foundBreak != 2 || foundContinue != 2 {
		t.Fatalf("expected outside-loop and closure-boundary diagnostics (2 each), got %+v", diagnostics)
	}
}
