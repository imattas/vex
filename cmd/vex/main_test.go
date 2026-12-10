package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestVersionAndArgumentErrors(t *testing.T) {
	var out, errout bytes.Buffer
	if code := run([]string{"version"}, &out, &errout); code != 0 || !strings.Contains(out.String(), "vex 0.0.1-dev") {
		t.Fatalf("version: code=%d out=%q err=%q", code, out.String(), errout.String())
	}
	out.Reset()
	errout.Reset()
	if code := run(nil, &out, &errout); code != 2 || !strings.Contains(errout.String(), "usage:") {
		t.Fatalf("usage: code=%d err=%q", code, errout.String())
	}
}

func TestEnvReportsHostTargetAndLLVMToolPaths(t *testing.T) {
	var out, errout bytes.Buffer
	if code := run([]string{"env"}, &out, &errout); code != 0 {
		t.Fatalf("env: code=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	for _, want := range []string{
		"VEX_VERSION=" + version,
		"GO=" + runtime.Version(),
		"HOST=" + runtime.GOOS + "/" + runtime.GOARCH,
		"TARGET=x86_64-unknown-linux-gnu",
		"CLANG=", "LLVM_CONFIG=", "LLD=", "OPT=",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("env output missing %q:\n%s", want, out.String())
		}
	}
}

func TestBuildTargetFlagAcceptsOnlyTheSupportedTarget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "main.vx")
	if err := os.WriteFile(path, []byte(`module main
fn main() {}
`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--target=" + supportedTarget, path},
		{"--target", supportedTarget, path},
	} {
		options, _, err := parseBuildArgs(args, false)
		if err != nil {
			t.Fatalf("parse supported target %v: %v", args, err)
		}
		if options.target != supportedTarget {
			t.Errorf("parsed target = %q, want %q", options.target, supportedTarget)
		}
		if got, want := filepath.Clean(outputPath(options)), filepath.Join("target", supportedTarget, "debug", "main"); got != want {
			t.Errorf("target output path = %q, want %q", got, want)
		}
	}
	if _, _, err := parseBuildArgs([]string{"--target=arm64-unknown-linux-gnu", path}, false); err == nil || !strings.Contains(err.Error(), "unsupported target") {
		t.Fatalf("unsupported target was not rejected before compilation: %v", err)
	}
}

func TestSanitizerBuildFlagIsExplicitAndDebugOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "main.vx")
	if err := os.WriteFile(path, []byte(`module main
fn main() {}
`), 0600); err != nil {
		t.Fatal(err)
	}
	options, _, err := parseBuildArgs([]string{"--sanitize", path}, false)
	if err != nil {
		t.Fatalf("parse debug sanitizer build: %v", err)
	}
	if !options.sanitizeAddress {
		t.Fatal("--sanitize was not retained in build options")
	}
	if got, want := filepath.Clean(outputPath(options)), filepath.Join("target", supportedTarget, "debug-asan", "main"); got != want {
		t.Fatalf("sanitized output path = %q, want %q", got, want)
	}
	objectOptions, _, err := parseBuildArgs([]string{"--sanitize", "--emit=obj", path}, false)
	if err != nil || !objectOptions.sanitizeAddress || objectOptions.emit != "obj" {
		t.Fatalf("debug sanitized object emission parse: options=%+v err=%v", objectOptions, err)
	}
	for _, args := range [][]string{
		{"--sanitize=true", path},
		{"--sanitize", "--profile=release", path},
		{"--sanitize", "--emit=llvm-ir", path},
		{"--sanitize", "--emit=mir", path},
	} {
		if _, _, err := parseBuildArgs(args, false); err == nil {
			t.Errorf("unsupported sanitizer flag combination was accepted: %v", args)
		}
	}
}

func TestGCStressIsRunOnlyAndOverridesRuntimeEnvironment(t *testing.T) {
	path := filepath.Join(t.TempDir(), "main.vx")
	if err := os.WriteFile(path, []byte(`module main
fn main() {}
`), 0600); err != nil {
		t.Fatal(err)
	}
	options, _, err := parseBuildArgs([]string{"--gc-stress", path}, true)
	if err != nil || !options.gcStress {
		t.Fatalf("run --gc-stress parse: options=%+v err=%v", options, err)
	}
	if _, _, err := parseBuildArgs([]string{"--gc-stress", path}, false); err == nil {
		t.Fatal("build accepted a runtime-only GC stress flag")
	}
	for _, args := range [][]string{
		{"--gc-stress=true", path},
		{"--gc-stress", "--profile=release", path},
	} {
		if _, _, err := parseBuildArgs(args, true); err == nil {
			t.Errorf("unsupported GC stress arguments were accepted: %v", args)
		}
	}
	environment := overrideEnvironment([]string{"PATH=/bin", "VEX_GC_STRESS=0", "vex_gc_stress=bad"}, "VEX_GC_STRESS", "1")
	values := 0
	for _, entry := range environment {
		if strings.SplitN(entry, "=", 2)[0] == "VEX_GC_STRESS" {
			values++
			if entry != "VEX_GC_STRESS=1" {
				t.Errorf("GC stress override = %q, want VEX_GC_STRESS=1", entry)
			}
		}
	}
	if values != 1 {
		t.Fatalf("environment has %d VEX_GC_STRESS entries, want exactly one: %v", values, environment)
	}
	if !strings.Contains(strings.Join(environment, "\n"), "vex_gc_stress=bad") {
		t.Fatalf("case-distinct environment variable was unexpectedly removed: %v", environment)
	}
}

func TestCheckReportsUnreachableArmWarningAndSucceeds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "main.vx")
	source := []byte("module main\nenum State { Ready, Done }\nfn value(state: State) -> i32 { return match state { State.Ready => 1, State.Ready => 2, State.Done => 3 } }\n")
	if err := os.WriteFile(path, source, 0600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	code := check([]string{"--diagnostic-format=json", path}, &out, &errOut)
	if code != 0 {
		t.Fatalf("check should succeed with warnings: code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), `"severity": "warning"`) || !strings.Contains(out.String(), "checked ") {
		t.Fatalf("check did not report warning severity and success: %q", out.String())
	}
	out.Reset()
	errOut.Reset()
	if code := check([]string{"--warnings-as-errors", path}, &out, &errOut); code != 1 {
		t.Fatalf("warnings-as-errors should fail check: code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
}

func TestCompileFailExamplesAreRejected(t *testing.T) {
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not locate repository from test source")
	}
	fixtureDir := filepath.Join(filepath.Dir(sourceFile), "..", "..", "examples", "compile-fail")
	readme, err := os.ReadFile(filepath.Join(fixtureDir, "README.md"))
	if err != nil {
		t.Fatalf("read compile-fail documentation: %v", err)
	}
	documented := compileFailDiagnosticCodes(string(readme))
	type fixture struct {
		key, path string
		isolated  bool
	}
	var fixtures []fixture
	entries, err := os.ReadDir(fixtureDir)
	if err != nil {
		t.Fatalf("read compile-fail fixtures: %v", err)
	}
	for _, entry := range entries {
		path := filepath.Join(fixtureDir, entry.Name())
		if entry.IsDir() {
			if mainPath := filepath.Join(path, "main.vx"); fileExists(mainPath) {
				fixtures = append(fixtures, fixture{key: entry.Name(), path: mainPath})
			}
			continue
		}
		if filepath.Ext(entry.Name()) == ".vx" {
			fixtures = append(fixtures, fixture{key: entry.Name(), path: path, isolated: true})
		}
	}
	checked := 0
	for _, item := range fixtures {
		checked++
		path := item.path
		if item.isolated {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read compile-fail example %s: %v", item.key, err)
			}
			directory := filepath.Join(t.TempDir(), "compile-fail")
			if err := os.MkdirAll(directory, 0700); err != nil {
				t.Fatalf("create isolated compile-fail directory: %v", err)
			}
			path = filepath.Join(directory, filepath.Base(path))
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatalf("copy compile-fail example: %v", err)
			}
		}
		var stdout, stderr bytes.Buffer
		if code := check([]string{path}, &stdout, &stderr); code == 0 {
			t.Errorf("compile-fail example %s was accepted; stdout=%q stderr=%q", item.key, stdout.String(), stderr.String())
			continue
		} else if code != 1 {
			t.Errorf("compile-fail example %s failed outside the compiler diagnostic path: code=%d stdout=%q stderr=%q", item.key, code, stdout.String(), stderr.String())
			continue
		}
		actual := make(map[string]bool)
		for _, code := range diagnosticCodePattern.FindAllString(stdout.String()+stderr.String(), -1) {
			actual[code] = true
		}
		want, documentedExample := documented[item.key]
		if !documentedExample {
			t.Errorf("compile-fail example %s has no README diagnostic entry", item.key)
		}
		for code := range want {
			if !actual[code] {
				t.Errorf("compile-fail example %s did not produce documented %s; stdout=%q stderr=%q", item.key, code, stdout.String(), stderr.String())
			}
		}
		for code := range actual {
			if !want[code] {
				t.Errorf("compile-fail example %s produced undocumented diagnostic %s; stdout=%q stderr=%q", item.key, code, stdout.String(), stderr.String())
			}
		}
	}
	if checked == 0 {
		t.Fatal("no compile-fail examples were checked")
	}
}

var diagnosticCodePattern = regexp.MustCompile(`VX-[A-Z]+[0-9]{3}`)

func compileFailDiagnosticCodes(readme string) map[string]map[string]bool {
	result := make(map[string]map[string]bool)
	for _, section := range strings.Split(readme, "## `")[1:] {
		end := strings.IndexByte(section, '`')
		if end < 0 {
			continue
		}
		name := strings.TrimSuffix(section[:end], "/")
		codes := make(map[string]bool)
		for _, code := range diagnosticCodePattern.FindAllString(section[end+1:], -1) {
			codes[code] = true
		}
		result[name] = codes
	}
	return result
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func TestPositiveExamplesPassCheck(t *testing.T) {
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not locate repository from test source")
	}
	examplesDir := filepath.Join(filepath.Dir(sourceFile), "..", "..", "examples")
	var paths []string
	entries, err := os.ReadDir(examplesDir)
	if err != nil {
		t.Fatalf("read examples: %v", err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if filepath.Ext(entry.Name()) == ".vx" {
			paths = append(paths, filepath.Join(examplesDir, entry.Name()))
		}
	}
	err = filepath.WalkDir(examplesDir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if filepath.Base(path) == "compile-fail" {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Name() == "main.vx" && filepath.Dir(path) != examplesDir {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk example packages: %v", err)
	}
	checked := 0
	for index, path := range paths {
		checked++
		if filepath.Dir(path) == examplesDir {
			directory := filepath.Join(t.TempDir(), "standalone", strconv.Itoa(index))
			if err := os.MkdirAll(directory, 0700); err != nil {
				t.Fatalf("create isolated example directory: %v", err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read positive example %s: %v", path, err)
			}
			path = filepath.Join(directory, filepath.Base(path))
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatalf("copy positive example to isolated directory: %v", err)
			}
		}
		var stdout, stderr bytes.Buffer
		if code := check([]string{path}, &stdout, &stderr); code != 0 {
			t.Errorf("positive example %s failed check: code=%d stdout=%q stderr=%q", path, code, stdout.String(), stderr.String())
		}
	}
	if checked == 0 {
		t.Fatal("no positive examples were checked")
	}
}

func TestLintReportsUnusedLocalsAndSupportsStrictWarnings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "main.vx")
	if err := os.WriteFile(path, []byte("module main\nimport \"std/io\" as output\nfn main() { let unused = 1 }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := check([]string{path}, &stdout, &stderr); code != 0 || strings.Contains(stdout.String()+stderr.String(), "VX-T092") {
		t.Fatalf("check should not enable opt-in unused-local linting: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := lint([]string{"--diagnostic-format=json", path}, &stdout, &stderr); code != 0 {
		t.Fatalf("lint failed: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), `"code": "VX-T092"`) || !strings.Contains(stdout.String(), "linted ") {
		t.Fatalf("lint did not report unused local and success: %q", stdout.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := lint([]string{"--warnings-as-errors", path}, &stdout, &stderr); code != 1 {
		t.Fatalf("strict lint should fail on unused local warning: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestBuildEmitsIRDespiteUnreachableArmWarning(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "main.vx")
	source := []byte("module main\nenum State { Ready, Done }\nfn value(state: State) -> i32 { return match state { State.Ready => 1, State.Ready => 2, State.Done => 3 } }\nfn main() {}\n")
	if err := os.WriteFile(path, source, 0600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "main.ll")
	var stdout, stderr bytes.Buffer
	options := buildOptions{path: path, output: output, emit: "llvm-ir"}
	if code := buildFile(options, &stdout, &stderr, false); code != 0 {
		t.Fatalf("IR build should succeed with warnings: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "warning[VX-T064]") {
		t.Fatalf("build did not render the unreachable-arm warning: %q", stderr.String())
	}
	if contents, err := os.ReadFile(output); err != nil || !bytes.Contains(contents, []byte("define i32 @main(i32 %argc, ptr %argv)")) {
		t.Fatalf("build did not emit LLVM IR: err=%v IR=%q", err, contents)
	}
	strictOutput := filepath.Join(dir, "strict.ll")
	strictOptions, _, err := parseBuildArgs([]string{"--warnings-as-errors", "--emit=llvm-ir", path}, false)
	if err != nil {
		t.Fatalf("parse strict build options: %v", err)
	}
	strictOptions.output = strictOutput
	stdout.Reset()
	stderr.Reset()
	if code := buildFile(strictOptions, &stdout, &stderr, false); code != 1 {
		t.Fatalf("warnings-as-errors should fail IR build: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(strictOutput); !os.IsNotExist(err) {
		t.Fatalf("warnings-as-errors unexpectedly emitted IR: err=%v", err)
	}
}

func TestBuildEmitsVersionedMIRJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "main.vx")
	if err := os.WriteFile(path, []byte("module main\nfn main() -> i32 { return 7 }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "main.mir.json")
	var stdout, stderr bytes.Buffer
	if code := build([]string{"--emit=mir", "--out", output, path}, &stdout, &stderr); code != 0 {
		t.Fatalf("MIR emit failed: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	contents, err := os.ReadFile(output)
	if err != nil {
		t.Fatalf("read MIR output: %v", err)
	}
	for _, want := range []string{`"format": "vex-mir"`, `"formatVersion": 1`, `"Name": "main"`, `"Op": "const"`, `"Op": "return"`} {
		if !bytes.Contains(contents, []byte(want)) {
			t.Errorf("MIR JSON missing %q:\n%s", want, contents)
		}
	}
}

func TestMIREmissionStopsOnSemanticErrors(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "main.vx")
	if err := os.WriteFile(path, []byte("module main\nfn main() -> i32 { return true }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "invalid.mir.json")
	var stdout, stderr bytes.Buffer
	if code := build([]string{"--emit=mir", "--out", output, path}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "VX-T027") {
		t.Fatalf("invalid MIR source should report its semantic error: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatalf("invalid source unexpectedly produced MIR output: stat err=%v", err)
	}
}

func TestBuildEmitsRootASTBeforeSemanticAnalysis(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "main.vx")
	if err := os.WriteFile(path, []byte("module main\nfn main() -> i32 { return true }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "main.ast.json")
	var stdout, stderr bytes.Buffer
	if code := build([]string{"--emit=ast", "--out", output, path}, &stdout, &stderr); code != 0 {
		t.Fatalf("AST emission should not require semantic validity: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	contents, err := os.ReadFile(output)
	if err != nil {
		t.Fatalf("read AST output: %v", err)
	}
	for _, want := range []string{`"format": "vex-ast"`, `"formatVersion": 1`, `"Module": "main"`, `"Name": "main"`, `"Text": "true"`} {
		if !bytes.Contains(contents, []byte(want)) {
			t.Errorf("AST JSON missing %q:\n%s", want, contents)
		}
	}
}

func TestBuildEmitsNativeObjectWithoutLinking(t *testing.T) {
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang is unavailable")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "main.vx")
	if err := os.WriteFile(path, []byte("module main\nfn main() -> i32 { return 7 }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "main.o")
	var stdout, stderr bytes.Buffer
	if code := build([]string{"--emit=obj", "--out", output, path}, &stdout, &stderr); code != 0 {
		t.Fatalf("object emission failed (clang=%s): code=%d stdout=%q stderr=%q", clang, code, stdout.String(), stderr.String())
	}
	object, err := os.ReadFile(output)
	if err != nil {
		t.Fatalf("read object: %v", err)
	}
	if len(object) < 4 || !bytes.Equal(object[:4], []byte{0x7f, 'E', 'L', 'F'}) {
		t.Fatalf("expected Linux ELF object, got % x", object[:min(len(object), 8)])
	}
}

func TestFormatCommandAndCheckMode(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	path := filepath.Join(dir, "main.vx")
	original := []byte("module main\nfn main(){let value:i32=42}\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	var out, errout bytes.Buffer
	if code := run([]string{"fmt", "--check", path}, &out, &errout); code != 1 || !strings.Contains(out.String(), "would format") {
		t.Fatalf("fmt --check: code=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	actual, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(actual, original) {
		t.Fatalf("fmt --check modified source: %q, err=%v", actual, err)
	}
	out.Reset()
	errout.Reset()
	if code := run([]string{"fmt", path}, &out, &errout); code != 0 {
		t.Fatalf("fmt: code=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	formatted, err := os.ReadFile(path)
	if err != nil || bytes.Equal(formatted, original) {
		t.Fatalf("fmt did not update source: %q, err=%v", formatted, err)
	}
	if code := run([]string{"fmt", "--check", path}, &out, &errout); code != 0 {
		t.Fatalf("fmt --check after formatting: code=%d stderr=%q", code, errout.String())
	}
}

func TestFormatCommandDoesNotRewriteMalformedSource(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "broken.vx")
	original := []byte("module broken\nfn main( {\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	var out, errout bytes.Buffer
	if code := run([]string{"fmt", path}, &out, &errout); code != 1 || errout.Len() == 0 {
		t.Fatalf("fmt malformed source: code=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	actual, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(actual, original) {
		t.Fatalf("fmt rewrote malformed source: %q, err=%v", actual, err)
	}
}

func TestDocCommandGeneratesPublicAPIWithDocsAndTypeLinks(t *testing.T) {
	root := t.TempDir()
	docSource := `module app
import "util"
/// A person record.
pub struct Person {
    /// Display name.
    pub name: str,
    secret: i32
}
/// Render a person as text.
///
/// ` + "```vx" + `
/// let person = Person { name: "Ada" };
/// let text = render(person);
/// ` + "```" + `
pub fn render(person: Person) -> str { return person.name }
pub const Answer: i32 = 42
pub type PersonName = str
pub enum State { Ready, Named(Person) }
pub interface Display { fn text(self: ref Self) -> str }
impl Person {
    /// Show the person's display name.
    pub fn display(self: ref Person) -> str { return self.name }
}
pub fn label_text(label: util.Label) -> str { return label.text }
fn privateHelper() {}
`
	writeDocProject(t, root, docSource)
	utilDir := filepath.Join(root, "src", "util")
	if err := os.MkdirAll(utilDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(utilDir, "util.vx"), []byte("module util\n/// A reusable label.\npub struct Label { pub text: str }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"doc", root}, &stdout, &stderr); code != 0 {
		t.Fatalf("doc command: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	outputPath := filepath.Join(root, "target", "doc", "index.md")
	content, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("read generated API docs: %v", err)
	}
	for _, want := range []string{
		"## Module `app`", "A person record.", "Render a person as text.",
		"### `app.Person`", "### `app.render`", "`name`: str", "Display name.", "const Answer",
		"```vx\nlet person = Person { name: \"Ada\" };\nlet text = render(person);\n```",
		"type PersonName", "enum State", "interface Display", "[Person](#api-6170702e506572736f6e)",
		"### `app.Person.display`", "Show the person's display name.",
		"## Module `util`", "### `util.Label`", "[Label](#api-7574696c2e4c6162656c)",
	} {
		if !strings.Contains(string(content), want) {
			t.Errorf("generated API docs missing %q:\n%s", want, content)
		}
	}
	for _, unwanted := range []string{"secret: i32", "privateHelper"} {
		if strings.Contains(string(content), unwanted) {
			t.Errorf("generated API docs expose private item %q:\n%s", unwanted, content)
		}
	}
	previous := append([]byte(nil), content...)
	writeDocProject(t, root, "module app\npub fn invalid( -> i32 {}\n")
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"doc", root}, &stdout, &stderr); code == 0 {
		t.Fatalf("doc command accepted malformed source: stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
	content, err = os.ReadFile(outputPath)
	if err != nil || !bytes.Equal(content, previous) {
		t.Fatalf("failed documentation generation changed prior output: content=%q err=%v", content, err)
	}
}

func writeDocProject(t *testing.T, root, source string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "src"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "vex.toml"), []byte("[package]\nname = \"doc-test\"\nversion = \"0.1.0\"\nedition = \"2026\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "main.vx"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestDocCommandRejectsSymlinkedTarget(t *testing.T) {
	root := t.TempDir()
	writeDocProject(t, root, "module app\n/// Public API.\npub fn answer() -> i32 { return 42 }\n")
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "target")); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"doc", root}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "must be a directory and not a symbolic link") {
		t.Fatalf("doc command accepted symlinked target: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(filepath.Join(outside, "doc")); !os.IsNotExist(err) {
		t.Fatalf("doc command wrote through target symlink: stat err=%v", err)
	}
}

func TestProjectBuildRefusesSymlinkedDefaultOutputDirectory(t *testing.T) {
	workspace := t.TempDir()
	project := filepath.Join(workspace, "project")
	outside := filepath.Join(workspace, "outside")
	if err := os.MkdirAll(filepath.Join(project, "target", supportedTarget), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(outside, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "vex.toml"), []byte("[package]\nname = \"project\"\nversion = \"0.1.0\"\nedition = \"2026\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(project, "src"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "src", "main.vx"), []byte("module main\nfn main() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(project, "target", supportedTarget, "debug")
	if err := os.Symlink(outside, profile); err != nil {
		t.Skipf("create output directory symlink: %v", err)
	}
	options, _, err := parseBuildArgs([]string{project}, false)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := buildFile(options, &stdout, &stderr, false); code == 0 || !strings.Contains(stderr.String(), "not a symbolic link") {
		t.Fatalf("build status=%d stdout=%q stderr=%q, want symlink refusal", code, stdout.String(), stderr.String())
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("build wrote through output symlink: outside entries=%v", entries)
	}
}

func TestEnsureDefaultBuildOutputDirectoryRejectsSymlinkComponents(t *testing.T) {
	for _, component := range []string{"target", supportedTarget, "debug"} {
		t.Run(component, func(t *testing.T) {
			workspace := t.TempDir()
			project := filepath.Join(workspace, "project")
			outside := filepath.Join(workspace, "outside")
			if err := os.MkdirAll(project, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(outside, 0755); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(project, "target")
			if component != "target" {
				link = filepath.Join(link, supportedTarget)
			}
			if component == "debug" {
				link = filepath.Join(link, "debug")
			}
			if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, link); err != nil {
				t.Skipf("create directory symlink: %v", err)
			}
			outputDir := filepath.Join(project, "target", supportedTarget, "debug")
			if err := ensureDefaultBuildOutputDirectory(project, outputDir); err == nil {
				t.Fatalf("accepted output directory traversing symlink component %q", component)
			}
			entries, err := os.ReadDir(outside)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("created files outside project through symlink: %v", entries)
			}
		})
	}
}

func TestEnsureDefaultBuildOutputDirectoryCreatesProjectLocalPath(t *testing.T) {
	project := t.TempDir()
	outputDir := filepath.Join(project, "target", supportedTarget, "debug")
	if err := ensureDefaultBuildOutputDirectory(project, outputDir); err != nil {
		t.Fatalf("valid default output directory rejected: %v", err)
	}
	info, err := os.Stat(outputDir)
	if err != nil || !info.IsDir() {
		t.Fatalf("default output directory was not created: info=%v err=%v", info, err)
	}
}

func TestInitCreatesRunnableProjectAndRefusesOverwrite(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	var out, errout bytes.Buffer
	if code := run([]string{"init", "Hello World"}, &out, &errout); code != 0 {
		t.Fatalf("init status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	manifest, err := os.ReadFile(filepath.Join("Hello World", "vex.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(manifest) != "[package]\nname = \"hello-world\"\nversion = \"0.1.0\"\nedition = \"2026\"\n" {
		t.Fatalf("manifest = %q", manifest)
	}
	mainPath := filepath.Join("Hello World", "src", "main.vx")
	mainSource, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(mainSource), "TODO") {
		t.Fatalf("starter source contains a placeholder: %s", mainSource)
	}
	if code := run([]string{"check", mainPath}, &out, &errout); code != 0 {
		t.Fatalf("generated source failed check: status=%d stderr=%q", code, errout.String())
	}
	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
		if _, err := exec.LookPath("clang"); err == nil {
			out.Reset()
			errout.Reset()
			if code := runProgram([]string{mainPath, "--out", filepath.Join("Hello World", "hello")}, &out, &errout); code != 0 || out.String() != "Hello, Vex!\n" {
				t.Fatalf("generated source did not run: status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
			}
		}
	}
	out.Reset()
	errout.Reset()
	if code := run([]string{"init", "Hello World"}, &out, &errout); code != 1 || !strings.Contains(errout.String(), "refusing to overwrite") {
		t.Fatalf("repeat init: status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
}

func TestProjectRootCommandsUseManifestEntryPoint(t *testing.T) {
	workspace := t.TempDir()
	project := filepath.Join(workspace, "hello")
	t.Chdir(workspace)
	var out, errout bytes.Buffer
	if code := run([]string{"init", "hello"}, &out, &errout); code != 0 {
		t.Fatalf("init status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	out.Reset()
	errout.Reset()
	if code := run([]string{"check", project}, &out, &errout); code != 0 {
		t.Fatalf("directory check status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	out.Reset()
	errout.Reset()
	if code := run([]string{"check", filepath.Join(project, "vex.toml")}, &out, &errout); code != 0 {
		t.Fatalf("manifest check status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	t.Chdir(project)
	out.Reset()
	errout.Reset()
	if code := run([]string{"check"}, &out, &errout); code != 0 {
		t.Fatalf("default project check status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	t.Chdir(workspace)
	options, _, err := parseBuildArgs([]string{project}, false)
	if err != nil {
		t.Fatal(err)
	}
	wantOutput := filepath.Join(project, "target", "x86_64-unknown-linux-gnu", "debug", "main")
	if got := outputPath(options); got != wantOutput {
		t.Fatalf("project output path = %q, want %q", got, wantOutput)
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return
	}
	if _, err := exec.LookPath("clang"); err != nil {
		return
	}
	out.Reset()
	errout.Reset()
	if code := runProgram([]string{project}, &out, &errout); code != 0 || out.String() != "Hello, Vex!\n" {
		t.Fatalf("project run status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	if _, err := os.Stat(wantOutput); err != nil {
		t.Fatalf("project artifact was not written under its own target directory: %v", err)
	}
}

func TestProjectManifestValidation(t *testing.T) {
	tests := []struct {
		name, content, wantError string
	}{
		{"valid", `[package]
name = "ok-name"
version = "1.2.3"
edition = "2026"
[build]
optimization = 2
`, ""},
		{"invalid version", `[package]
name = "ok"
version = "1.2"
edition = "2026"
`, "semantic version"},
		{"unsupported edition", `[package]
name = "ok"
version = "1.2.3"
edition = "2025"
`, "unsupported package edition"},
		{"unknown key", `[package]
name = "ok"
version = "1.2.3"
edition = "2026"
extra = true
`, "unknown manifest key"},
		{"declared dependency", `[package]
name = "ok"
version = "1.2.3"
edition = "2026"
[dependencies]
helper = { path = "../helper" }
`, ""},
		{"version constrained dependency", `[package]
name = "ok"
version = "1.2.3"
edition = "2026"
[dependencies]
helper = { path = "../helper", version = "^1.0.0" }
`, ""},
		{"invalid dependency version requirement", `[package]
name = "ok"
version = "1.2.3"
edition = "2026"
[dependencies]
helper = { path = "../helper", version = ">=1.0.0" }
`, "exact semantic version or a caret requirement"},
		{"bad optimization", `[package]
name = "ok"
version = "1.2.3"
edition = "2026"
[build]
optimization = 4
`, "optimization must be between"},
		{"zero generic limit", `[package]
name = "ok"
version = "1.2.3"
edition = "2026"
[compiler.limits]
generic_function_specializations = 0
`, "generic_function_specializations must be between"},
		{"excessive generic depth", `[package]
name = "ok"
version = "1.2.3"
edition = "2026"
[compiler.limits]
generic_instantiation_depth = 257
`, "generic_instantiation_depth must be between"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "vex.toml")
			if err := os.WriteFile(path, []byte(tt.content), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := readProjectManifest(path)
			if tt.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("error = %v, want containing %q", err, tt.wantError)
			}
		})
	}
}

func TestProjectGenericLimitsApplyToCheckAndBuildOptions(t *testing.T) {
	root := t.TempDir()
	manifestPath := filepath.Join(root, "vex.toml")
	if err := os.WriteFile(manifestPath, []byte(`[package]
name = "limited"
version = "1.0.0"
edition = "2026"
[compiler.limits]
generic_function_specializations = 1
`), 0600); err != nil {
		t.Fatal(err)
	}
	sourceDir := filepath.Join(root, "src")
	if err := os.MkdirAll(sourceDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceDir, "main.vx"), []byte(`module app
fn identity<T>(value: T) -> T { return value }
fn main() { identity(1); identity(true); }
`), 0600); err != nil {
		t.Fatal(err)
	}
	options, _, err := parseBuildArgs([]string{root}, false)
	if err != nil {
		t.Fatalf("parse project build options: %v", err)
	}
	if options.checkOptions.MaxGenericFunctionSpecializations != 1 {
		t.Fatalf("build generic specialization limit = %d, want 1", options.checkOptions.MaxGenericFunctionSpecializations)
	}
	var stdout, stderr bytes.Buffer
	if code := check([]string{root}, &stdout, &stderr); code == 0 || !strings.Contains(stderr.String(), "generic function specialization limit exceeded") {
		t.Fatalf("configured check status=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestProjectGenericStructLimitIsApplied(t *testing.T) {
	root := t.TempDir()
	manifestPath := filepath.Join(root, "vex.toml")
	if err := os.WriteFile(manifestPath, []byte(`[package]
name = "limited-structs"
version = "1.0.0"
edition = "2026"
[compiler.limits]
generic_struct_instances = 1
`), 0600); err != nil {
		t.Fatal(err)
	}
	manifest, err := readProjectManifest(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := manifest.semanticCheckOptions().MaxGenericStructInstances; got != 1 {
		t.Fatalf("generic struct limit = %d, want 1", got)
	}
}

func TestProjectCommandsResolveLocalPathDependency(t *testing.T) {
	workspace := t.TempDir()
	project := filepath.Join(workspace, "app")
	helper := filepath.Join(workspace, "helper")
	leaf := filepath.Join(workspace, "leaf")
	for _, dir := range []string{filepath.Join(project, "src"), filepath.Join(helper, "src", "math"), filepath.Join(leaf, "src", "values")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	rootManifest := `[package]
name = "app"
version = "0.1.0"
edition = "2026"
[dependencies]
helper = { path = "../helper" }
`
	helperManifest := `[package]
name = "helper"
version = "0.1.0"
edition = "2026"
[dependencies]
leaf = { path = "../leaf" }
`
	leafManifest := `[package]
name = "leaf"
version = "0.2.0"
edition = "2026"
`
	for path, content := range map[string]string{
		filepath.Join(project, "vex.toml"): rootManifest,
		filepath.Join(project, "src", "main.vx"): `module app
import "helper/math"
import "std/io"
fn main() { io.println(math.answer()) }
`,
		filepath.Join(helper, "vex.toml"): helperManifest,
		filepath.Join(helper, "src", "math", "math.vx"): `module math
import "leaf/values"
pub fn answer() -> i32 { return values.answer() }
`,
		filepath.Join(leaf, "vex.toml"):                   leafManifest,
		filepath.Join(leaf, "src", "values", "values.vx"): "module values\npub fn answer() -> i32 { return 42 }\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out, errout bytes.Buffer
	if code := run([]string{"check", project}, &out, &errout); code != 0 {
		t.Fatalf("dependency check status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	out.Reset()
	errout.Reset()
	if code := run([]string{"check", filepath.Join(project, "src", "main.vx")}, &out, &errout); code != 0 {
		t.Fatalf("dependency source-path check status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
		if _, err := exec.LookPath("clang"); err == nil {
			out.Reset()
			errout.Reset()
			if code := runProgram([]string{project}, &out, &errout); code != 0 || out.String() != "42\n" {
				t.Fatalf("dependency run status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
			}
		}
	}
}

func TestProjectBuildOptimizationComesFromManifest(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0700); err != nil {
		t.Fatal(err)
	}
	manifest := `[package]
name = "optimized"
version = "1.0.0"
edition = "2026"
[build]
optimization = 3
`
	if err := os.WriteFile(filepath.Join(dir, "vex.toml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "main.vx"), []byte("module main\nfn main() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	opts, _, err := parseBuildArgs([]string{dir}, false)
	if err != nil {
		t.Fatal(err)
	}
	if opts.optimization != 3 {
		t.Fatalf("manifest optimization = %d, want 3", opts.optimization)
	}
}

func TestBuildNoCacheFlagDisablesArtifactCache(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "main.vx")
	if err := os.WriteFile(source, []byte("module main\nfn main() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	defaultOptions, _, err := parseBuildArgs([]string{source}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !defaultOptions.useCache {
		t.Fatal("native build cache should be enabled by default")
	}
	noCacheOptions, _, err := parseBuildArgs([]string{"--no-cache", source}, false)
	if err != nil {
		t.Fatal(err)
	}
	if noCacheOptions.useCache {
		t.Fatal("--no-cache did not disable the native artifact cache")
	}
}

func TestVexTestAcceptsSingleFilterAndFindsRepositorySuite(t *testing.T) {
	if code := run([]string{"test", "one", "two"}, &bytes.Buffer{}, &bytes.Buffer{}); code != 2 {
		t.Fatalf("too many test filters status=%d, want 2", code)
	}
	root, err := findRuntimeTestRoot(filepath.Join("tests", "runtime"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "tests", "runtime", "smoke-linux.sh")); err != nil {
		t.Fatalf("test root %q has no runtime suite: %v", root, err)
	}
}

func TestParseTestArgsTimeoutAndValidation(t *testing.T) {
	filter, timeout, err := parseTestArgs([]string{"math", "--timeout=150ms"})
	if err != nil || filter != "math" || timeout != 150*time.Millisecond {
		t.Fatalf("parsed filter=%q timeout=%s err=%v", filter, timeout, err)
	}
	filter, timeout, err = parseTestArgs([]string{"--timeout", "2s"})
	if err != nil || filter != "" || timeout != 2*time.Second {
		t.Fatalf("split timeout parsed filter=%q timeout=%s err=%v", filter, timeout, err)
	}
	for _, args := range [][]string{
		{"--timeout"}, {"--timeout=0s"}, {"--timeout=-1s"}, {"--timeout=25h"},
		{"--timeout=1s", "--timeout=2s"}, {"one", "two"}, {"--unknown"},
	} {
		if _, _, err := parseTestArgs(args); err == nil {
			t.Errorf("parseTestArgs(%q) unexpectedly succeeded", args)
		}
	}
}

func TestGNUTimeoutValueUsesSecondsSyntax(t *testing.T) {
	for duration, want := range map[time.Duration]string{
		2 * time.Minute:        "120s",
		150 * time.Millisecond: "0.15s",
	} {
		if got := gnuTimeoutValue(duration); got != want {
			t.Errorf("gnuTimeoutValue(%s)=%q, want %q", duration, got, want)
		}
	}
}

func TestRunTestBinaryEnforcesExplicitTimeout(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("test executable timeout process behavior is checked on Linux")
	}
	binary := filepath.Join(t.TempDir(), "sleep.sh")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexec /bin/sleep 5\n"), 0700); err != nil {
		t.Fatal(err)
	}
	_, err, timedOut, _ := runTestBinary(binary, 50*time.Millisecond)
	if err == nil || !timedOut {
		t.Fatalf("runTestBinary error=%v timedOut=%t; want deadline termination", err, timedOut)
	}
}

func TestRunTestBinaryTimeoutTerminatesDescendants(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("process-group timeout behavior is Linux-specific")
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "parent.sh")
	marker := filepath.Join(dir, "child-finished")
	script := "#!/bin/sh\n/bin/sh -c 'sleep 0.3; printf finished > \"$1\"' child " + marker + " &\nsleep 5\n"
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	_, err, timedOut, _ := runTestBinary(binary, 50*time.Millisecond)
	if err == nil || !timedOut {
		t.Fatalf("runTestBinary error=%v timedOut=%t; want deadline termination", err, timedOut)
	}
	time.Sleep(400 * time.Millisecond)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("test descendant survived timeout and wrote marker: stat err=%v", err)
	}
}

func TestLimitedOutputBoundsMemoryAndContinuesDraining(t *testing.T) {
	writer := &limitedOutput{limit: 4}
	for _, part := range [][]byte{[]byte("ab"), []byte("cdefgh")} {
		written, err := writer.Write(part)
		if err != nil || written != len(part) {
			t.Fatalf("Write(%q) = %d, %v; want full write", part, written, err)
		}
	}
	if string(writer.Bytes()) != "abcd" || !writer.Truncated() {
		t.Fatalf("limited output = %q truncated=%t; want abcd and true", writer.Bytes(), writer.Truncated())
	}
}

func TestRunTestBinaryReportsOutputTruncation(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("test executable process behavior is checked on Linux")
	}
	binary := filepath.Join(t.TempDir(), "output.sh")
	script := "#!/bin/sh\ni=0\nwhile [ $i -lt 30000 ]; do printf '0123456789abcdef0123456789abcdef'\n i=$((i+1))\ndone\n"
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	output, err, timedOut, truncated := runTestBinary(binary, 10*time.Second)
	if err != nil || timedOut || !truncated || len(output) != maxCapturedTestOutput {
		t.Fatalf("runTestBinary output=%d err=%v timeout=%t truncated=%t", len(output), err, timedOut, truncated)
	}
}

func TestRunTestBinaryCapsCombinedStdoutAndStderr(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("test executable process behavior is checked on Linux")
	}
	binary := filepath.Join(t.TempDir(), "streams.sh")
	script := "#!/bin/sh\nprintf '%1048576s' 'o'\nprintf 'overflow' >&2\n"
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	output, err, timedOut, truncated := runTestBinary(binary, 10*time.Second)
	if err != nil || timedOut || !truncated || len(output) != maxCapturedTestOutput {
		t.Fatalf("combined capture output=%d err=%v timeout=%t truncated=%t", len(output), err, timedOut, truncated)
	}
}

func TestDiscoverProjectTestsFindsVexSourcesInStableOrder(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{"tests/z/main.vx", "tests/a/main.vx", "tests/notes.txt"} {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("module test\nfn main() {}\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	paths, err := discoverProjectTests(root, filepath.Join(root, "tests"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(root, "tests", "a", "main.vx"), filepath.Join(root, "tests", "z", "main.vx")}
	if strings.Join(paths, "\n") != strings.Join(want, "\n") {
		t.Fatalf("discovered %v, want %v", paths, want)
	}
}

func TestProjectTestsBuildAndRunIndependently(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("native CLI execution is Linux x86-64 only")
	}
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang is unavailable")
	}
	root := t.TempDir()
	for _, dir := range []string{"src", "src/math", "tests/pass", "tests/fail"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	manifest := "[package]\nname = \"test-runner-check\"\nversion = \"1.0.0\"\nedition = \"2026\"\n"
	if err := os.WriteFile(filepath.Join(root, "vex.toml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{
		"src/main.vx":        "module app\nfn main() {}\n",
		"src/math/math.vx":   "module math\npub fn answer() -> i32 { return 42 }\n",
		"tests/pass/main.vx": "module passing\nimport \"test-runner-check/math\" as math\nfn main() -> i32 { return math.answer() - 42 }\n",
		"tests/fail/main.vx": "module failing\nfn main() -> i32 { return 3 }\n",
	} {
		if err := os.WriteFile(filepath.Join(root, path), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out, errout bytes.Buffer
	if code := testProject(root, "pass", &out, &errout); code != 0 || !strings.Contains(out.String(), "PASS tests/pass/main.vx") {
		t.Fatalf("passing test status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	out.Reset()
	errout.Reset()
	if code := testProject(root, "fail", &out, &errout); code != 1 || !strings.Contains(out.String(), "FAIL tests/fail/main.vx") {
		t.Fatalf("failing test status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
}

func TestInitRejectsExtraArgumentsAndKeepsExistingFiles(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile("vex.toml", []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	var out, errout bytes.Buffer
	if code := run([]string{"init", "one", "two"}, &out, &errout); code != 2 {
		t.Fatalf("extra args status=%d stderr=%q", code, errout.String())
	}
	out.Reset()
	errout.Reset()
	if code := run([]string{"init"}, &out, &errout); code != 1 {
		t.Fatalf("existing manifest status=%d stderr=%q", code, errout.String())
	}
	content, err := os.ReadFile("vex.toml")
	if err != nil || string(content) != "keep" {
		t.Fatalf("existing manifest changed: %q, %v", content, err)
	}
}

func TestCleanRemovesOnlyProjectTargetArtifacts(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"src", "target/x86_64-unknown-linux-gnu/debug", "target/cache"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	manifest := "[package]\nname = \"clean-check\"\nversion = \"1.0.0\"\nedition = \"2026\"\n"
	for path, content := range map[string]string{
		"vex.toml":           manifest,
		"vex.lock":           "version = 1\n",
		"src/main.vx":        "module app\nfn main() {}\n",
		"target/cache/index": "cache data",
		"target/x86_64-unknown-linux-gnu/debug/app": "binary",
	} {
		if err := os.WriteFile(filepath.Join(root, path), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out, errout bytes.Buffer
	if code := run([]string{"clean", root}, &out, &errout); code != 0 {
		t.Fatalf("clean status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	if _, err := os.Lstat(filepath.Join(root, "target")); !os.IsNotExist(err) {
		t.Fatalf("target still exists after clean: %v", err)
	}
	for _, path := range []string{"vex.toml", "vex.lock", "src/main.vx"} {
		if _, err := os.Stat(filepath.Join(root, path)); err != nil {
			t.Fatalf("clean removed or damaged %s: %v", path, err)
		}
	}
}

func TestCleanRefusesSymlinkedTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating directory symlinks may require elevated privileges on Windows")
	}
	root, outside := t.TempDir(), t.TempDir()
	manifest := "[package]\nname = \"clean-link-check\"\nversion = \"1.0.0\"\nedition = \"2026\"\n"
	if err := os.WriteFile(filepath.Join(root, "vex.toml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "target")
	if err := os.Symlink(outside, target); err != nil {
		t.Skipf("create directory symlink: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("safe"), 0600); err != nil {
		t.Fatal(err)
	}
	var out, errout bytes.Buffer
	if code := run([]string{"clean", root}, &out, &errout); code != 2 {
		t.Fatalf("clean status=%d, want symlink refusal; stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Fatalf("external target data was modified: %v", err)
	}
}

func TestCleanRefusesTargetFile(t *testing.T) {
	root := t.TempDir()
	manifest := "[package]\nname = \"clean-file-check\"\nversion = \"1.0.0\"\nedition = \"2026\"\n"
	if err := os.WriteFile(filepath.Join(root, "vex.toml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "target")
	if err := os.WriteFile(target, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	var out, errout bytes.Buffer
	if code := run([]string{"clean", root}, &out, &errout); code != 2 {
		t.Fatalf("clean status=%d, want refusal; stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "keep" {
		t.Fatalf("target file changed: data=%q err=%v", data, err)
	}
}

func TestAddAndRemoveLocalDependencyUpdatesManifestAndLock(t *testing.T) {
	workspace := t.TempDir()
	project, dependency := filepath.Join(workspace, "app"), filepath.Join(workspace, "lib")
	for _, dir := range []string{filepath.Join(project, "src"), filepath.Join(dependency, "src")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	rootManifest := "# keep this project comment\n[package]\nname = \"dependency-cli-check\"\nversion = \"1.0.0\"\nedition = \"2026\"\n"
	depManifest := "[package]\nname = \"utility-lib\"\nversion = \"0.2.0\"\nedition = \"2026\"\n"
	for path, content := range map[string]string{
		filepath.Join(project, "vex.toml"):          rootManifest,
		filepath.Join(project, "src", "main.vx"):    "module app\nfn main() {}\n",
		filepath.Join(dependency, "vex.toml"):       depManifest,
		filepath.Join(dependency, "src", "main.vx"): "module library\npub fn answer() -> i32 { return 42 }\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out, errout bytes.Buffer
	if code := run([]string{"add", "utility-lib", "--path", "../lib", "--version", "^0.2.0", project}, &out, &errout); code != 0 {
		t.Fatalf("add status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	added, err := os.ReadFile(filepath.Join(project, "vex.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(added), "# keep this project comment") {
		t.Fatalf("add did not preserve unrelated manifest text: %s", added)
	}
	manifest, err := readProjectManifest(filepath.Join(project, "vex.toml"))
	if err != nil || manifest.Dependencies["utility-lib"].Path != "../lib" || manifest.Dependencies["utility-lib"].Version != "^0.2.0" {
		t.Fatalf("updated manifest dependencies=%v err=%v", manifest.Dependencies, err)
	}
	lock, err := os.ReadFile(filepath.Join(project, "vex.lock"))
	if err != nil || !strings.Contains(string(lock), "utility-lib") {
		t.Fatalf("updated lockfile missing local dependency: %q err=%v", lock, err)
	}
	out.Reset()
	errout.Reset()
	if code := run([]string{"remove", "utility-lib", project}, &out, &errout); code != 0 {
		t.Fatalf("remove status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	manifest, err = readProjectManifest(filepath.Join(project, "vex.toml"))
	if err != nil || len(manifest.Dependencies) != 0 {
		t.Fatalf("removed manifest dependencies=%v err=%v", manifest.Dependencies, err)
	}
	lock, err = os.ReadFile(filepath.Join(project, "vex.lock"))
	if err != nil || strings.Contains(string(lock), "utility-lib") {
		t.Fatalf("updated lockfile still contains removed dependency: %q err=%v", lock, err)
	}
}

func TestAddDependencyRollsBackWhenLockfileCannotBeReplaced(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating file symlinks may require elevated privileges on Windows")
	}
	workspace := t.TempDir()
	project, dependency := filepath.Join(workspace, "app"), filepath.Join(workspace, "lib")
	for _, dir := range []string{filepath.Join(project, "src"), filepath.Join(dependency, "src")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	manifest := "[package]\nname = \"rollback-check\"\nversion = \"1.0.0\"\nedition = \"2026\"\n"
	depManifest := "[package]\nname = \"rollback-lib\"\nversion = \"1.0.0\"\nedition = \"2026\"\n"
	for path, content := range map[string]string{
		filepath.Join(project, "vex.toml"):          manifest,
		filepath.Join(project, "src", "main.vx"):    "module app\nfn main() {}\n",
		filepath.Join(dependency, "vex.toml"):       depManifest,
		filepath.Join(dependency, "src", "main.vx"): "module lib\nfn main() {}\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(workspace, "outside-lock")
	if err := os.WriteFile(outside, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(project, "vex.lock")); err != nil {
		t.Skipf("create lockfile symlink: %v", err)
	}
	var out, errout bytes.Buffer
	if code := run([]string{"add", "rollback-lib", "--path=../lib", project}, &out, &errout); code != 1 {
		t.Fatalf("add status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	got, err := os.ReadFile(filepath.Join(project, "vex.toml"))
	if err != nil || string(got) != manifest {
		t.Fatalf("manifest was not rolled back: got=%q err=%v", got, err)
	}
	got, err = os.ReadFile(outside)
	if err != nil || string(got) != "keep" {
		t.Fatalf("external lock target changed: got=%q err=%v", got, err)
	}
}

func TestBenchCommandWritesBenchmarkResult(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "src"), 0700); err != nil {
		t.Fatal(err)
	}
	manifest := "[package]\nname = \"bench-check\"\nversion = \"1.0.0\"\nedition = \"2026\"\n"
	if err := os.WriteFile(filepath.Join(root, "vex.toml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "main.vx"), []byte("module app\nfn main() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(t.TempDir(), "vex")
	if runtime.GOOS == "windows" {
		executable += ".exe"
	}
	build := exec.Command("go", "build", "-o", executable, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v\n%s", err, output)
	}
	command := exec.Command(executable, "bench", "--mode=check", "--samples=1", "--warmup=0", "--output=benchmark.json")
	command.Dir = root
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("vex bench: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "1 samples") {
		t.Fatalf("bench summary missing sample count: %q", output)
	}
	data, err := os.ReadFile(filepath.Join(root, "benchmark.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"metric": "cli_check_wall_time_process_inclusive"`) || !strings.Contains(string(data), `"sample_count": 1`) {
		t.Fatalf("benchmark record lacks expected metric and count: %s", data)
	}
	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
		startup := exec.Command(executable, "bench", "--mode=startup-size", "--samples=1", "--warmup=0", "--output=startup.json")
		startup.Dir = root
		output, err := startup.CombinedOutput()
		if err != nil {
			t.Fatalf("vex bench startup-size: %v\n%s", err, output)
		}
		data, err := os.ReadFile(filepath.Join(root, "startup.json"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), `"metric": "minimal_process_startup_and_stripped_size"`) || !strings.Contains(string(data), `"stripped_bytes":`) || !strings.Contains(string(data), "vex-bench-fixture-") {
			t.Fatalf("startup-size record does not describe the embedded fixture: %s", data)
		}
	}
}

func TestRunUsesRelativeOutputInCurrentDirectory(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("native CLI execution is Linux x86-64 only")
	}
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang is unavailable")
	}
	dir := t.TempDir()
	t.Chdir(dir)
	source := "module main\nimport \"std/io\" as output\nfn main() { output.println(answer()) }\n"
	if err := os.WriteFile("main.vx", []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("helper.vx", []byte("module main\nimport \"std/io\" as output\nfn answer() -> i32 { output.println(\"helper\"); return 42 }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var out, errout bytes.Buffer
	if code := runProgram([]string{"main.vx", "--out=app"}, &out, &errout); code != 0 {
		t.Fatalf("run status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	if out.String() != "helper\n42\n" {
		t.Fatalf("run output=%q", out.String())
	}
}

func TestRunBuildsLocalImportedModules(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("native CLI execution is Linux x86-64 only")
	}
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang is unavailable")
	}
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	if err := os.WriteFile(mainPath, []byte("module app\nimport \"std/io\"\nimport \"values\"\nfn main() { io.println(values.Answer); io.println(values.answer()) }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	valuesDir := filepath.Join(dir, "values")
	if err := os.MkdirAll(valuesDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(valuesDir, "values.vx"), []byte("module values\nconst Base: i32 = 40\npub const Answer: i32 = Base + 2\npub fn answer() -> i32 { return Answer }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var out, errout bytes.Buffer
	if code := runProgram([]string{mainPath, "--out", filepath.Join(dir, "app")}, &out, &errout); code != 0 {
		t.Fatalf("run status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	if out.String() != "42\n42\n" {
		t.Fatalf("run output=%q, want two lines of 42", out.String())
	}
}

func TestCheckCommandReportsTypeErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.vx")
	if err := os.WriteFile(path, []byte("module main\nfn main() { let n: bool = 1 }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var out, errout bytes.Buffer
	if code := run([]string{"check", path}, &out, &errout); code != 1 || !strings.Contains(errout.String(), "VX-T025") {
		t.Fatalf("check: code=%d out=%q err=%q", code, out.String(), errout.String())
	}
}

func TestCheckLoadsSiblingDeclarationsAndReportsTheirSource(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	helperPath := filepath.Join(dir, "helper.vx")
	if err := os.WriteFile(mainPath, []byte("module app\nfn main() { answer() }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helperPath, []byte("module app\nfn answer() -> i32 { return missing }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var out, errout bytes.Buffer
	if code := run([]string{"check", mainPath}, &out, &errout); code != 1 {
		t.Fatalf("check status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	if !strings.Contains(errout.String(), helperPath+":2:") || !strings.Contains(errout.String(), "fn answer() -> i32 { return missing }") {
		t.Fatalf("diagnostic did not identify helper source:\n%s", errout.String())
	}
}
