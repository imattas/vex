package diagnostics

import (
	"bytes"
	"strings"
	"testing"

	"vex/compiler/session"
	"vex/compiler/source"
)

func TestTextShowsSourceAndLocation(t *testing.T) {
	file := source.New("main.vx", []byte("module main\nfn f() { missing }\n"))
	start := strings.Index(string(file.Text), "missing")
	var out bytes.Buffer
	if err := Text(&out, file, []session.Diagnostic{{Code: "VX-T008", Message: "unknown name", Span: source.Span{Start: start, End: start + 7}}}); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, expected := range []string{"main.vx:2:10", "fn f() { missing }", "^^^^^^^ unknown name"} {
		if !strings.Contains(text, expected) {
			t.Fatalf("output missing %q:\n%s", expected, text)
		}
	}
}

func TestTextFilesSelectsTheDiagnosticSource(t *testing.T) {
	main := source.New("src/main.vx", []byte("module main\nfn main() {}\n"))
	libText := []byte("module helper\nfn f() { missing }\n")
	lib := source.New("src/helper.vx", libText)
	start := strings.Index(string(libText), "missing")
	var out bytes.Buffer
	set := source.NewFileSet(main, lib)
	item := session.Diagnostic{Code: "VX-T008", Message: "unknown name", Span: lib.Span(start, start+7)}
	if err := TextFiles(&out, set, []session.Diagnostic{item}); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"src/helper.vx:2:10", "fn f() { missing }", "^^^^^^^ unknown name"} {
		if !strings.Contains(out.String(), expected) {
			t.Fatalf("output missing %q:\n%s", expected, out.String())
		}
	}
	var jsonOut bytes.Buffer
	if err := JSONFiles(&jsonOut, set, []session.Diagnostic{item}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(jsonOut.String(), `"file": "src/helper.vx"`) {
		t.Fatalf("JSON diagnostic lost source identity: %s", jsonOut.String())
	}
}

func TestWarningSeverityRendersInTextAndJSON(t *testing.T) {
	file := source.New("main.vx", []byte("module main\nfn f() {}\n"))
	item := session.Diagnostic{Code: "VX-T071", Message: "unreachable arm", Severity: session.SeverityWarning, Span: file.Span(0, 6)}
	var textOut bytes.Buffer
	if err := Text(&textOut, file, []session.Diagnostic{item}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(textOut.String(), "warning[VX-T071]") {
		t.Fatalf("text output lost warning severity: %s", textOut.String())
	}
	var jsonOut bytes.Buffer
	if err := JSON(&jsonOut, file, []session.Diagnostic{item}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(jsonOut.String(), `"severity": "warning"`) {
		t.Fatalf("JSON output lost warning severity: %s", jsonOut.String())
	}
}
