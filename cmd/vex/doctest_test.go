package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestParseDocumentationTestFences(t *testing.T) {
	comment := "A normal example:\n```vx\nlet value = 1\n```\n\n```vx doctest\nmodule example\nfn main() {\n    let text = \"  exact spaces\"\n}\n```\n"
	tests, err := parseDocumentationTestFences(comment, "app.answer")
	if err != nil {
		t.Fatal(err)
	}
	if len(tests) != 1 {
		t.Fatalf("got %d doctests, want 1", len(tests))
	}
	if tests[0].name != "app.answer#1" || tests[0].source != "module example\nfn main() {\n    let text = \"  exact spaces\"\n}\n" {
		t.Fatalf("unexpected doctest: %#v", tests[0])
	}
}

func TestParseDocumentationTestRejectsUnterminatedFence(t *testing.T) {
	if _, err := parseDocumentationTestFences("```vx doctest\nmodule example\n", "app.answer"); err == nil || !strings.Contains(err.Error(), "unterminated") {
		t.Fatalf("unterminated doctest fence error = %v", err)
	}
}

func TestDocRunsOnlyMarkedDoctestsWhenExplicitlyRequested(t *testing.T) {
	root := t.TempDir()
	source := strings.Join([]string{
		"module app",
		"/// Example API.",
		"/// " + documentationTestFenceOpen,
		"/// module example",
		`/// import "std/io"`,
		"/// fn main() {",
		`///     io.println("doctest-ran")`,
		"/// }",
		"/// " + documentationTestFenceClose,
		"pub fn answer() -> i32 { return 42 }",
	}, "\n")
	writeDocProject(t, root, source)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"doc", root}, &stdout, &stderr); code != 0 {
		t.Fatalf("ordinary doc command: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if strings.Contains(stdout.String(), "doctest-ran") {
		t.Fatalf("ordinary doc command executed a code example: %q", stdout.String())
	}
	content, err := os.ReadFile(filepath.Join(root, "target", "doc", "index.md"))
	if err != nil || !bytes.Contains(content, []byte("```vx doctest")) {
		t.Fatalf("documentation did not preserve doctest fence: content=%q err=%v", content, err)
	}
	stdout.Reset()
	stderr.Reset()
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		if code := run([]string{"doc", "--doctest", root}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "requires Linux x86-64") {
			t.Fatalf("unsupported doctest platform: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
		return
	}
	if code := run([]string{"doc", "--doctest", root}, &stdout, &stderr); code != 0 {
		t.Fatalf("explicit doctest command: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "PASS doctest app.answer#1") || !strings.Contains(stdout.String(), "doctest-ran") {
		t.Fatalf("explicit doctest output missing pass or program output: %q", stdout.String())
	}
}

func TestDocDoctestFailurePreservesDocumentation(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("doctest execution currently requires Linux x86-64")
	}
	root := t.TempDir()
	source := strings.Join([]string{
		"module app",
		"/// Failing example.",
		"/// " + documentationTestFenceOpen,
		"/// module example",
		"/// fn main() -> i32 { return 7 }",
		"/// " + documentationTestFenceClose,
		"pub fn answer() -> i32 { return 42 }",
	}, "\n")
	writeDocProject(t, root, source)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"doc", root}, &stdout, &stderr); code != 0 {
		t.Fatalf("generate docs before failing doctest: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	docPath := filepath.Join(root, "target", "doc", "index.md")
	previous, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatalf("read existing documentation: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"doc", "--doctest", root}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "exited with status 7") {
		t.Fatalf("failing doctest result: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if actual, err := os.ReadFile(docPath); err != nil || !bytes.Equal(actual, previous) {
		t.Fatalf("failed doctest replaced existing API documentation: content=%q err=%v", actual, err)
	}
}

func TestDocDoctestCompileFailurePreservesDocumentation(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("doctest execution currently requires Linux x86-64")
	}
	root := t.TempDir()
	source := strings.Join([]string{
		"module app",
		"/// Invalid example.",
		"/// " + documentationTestFenceOpen,
		"/// module example",
		`/// fn main() { let value: i32 = "not an integer" }`,
		"/// " + documentationTestFenceClose,
		"pub fn answer() -> i32 { return 42 }",
	}, "\n")
	writeDocProject(t, root, source)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"doc", root}, &stdout, &stderr); code != 0 {
		t.Fatalf("generate docs before compile-failing doctest: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	docPath := filepath.Join(root, "target", "doc", "index.md")
	previous, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatalf("read existing documentation: %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"doc", "--doctest", root}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "VX-T027") {
		t.Fatalf("compile-failing doctest result: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if actual, err := os.ReadFile(docPath); err != nil || !bytes.Equal(actual, previous) {
		t.Fatalf("compile-failing doctest replaced existing API documentation: content=%q err=%v", actual, err)
	}
}
