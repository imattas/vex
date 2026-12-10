package session

import (
	"testing"

	"vex/compiler/sema"
)

func TestCheckSourceReturnsByteSpanDiagnostics(t *testing.T) {
	text := []byte("module main\nfn bad() -> i32 { return missing }\n")
	file, diags := CheckSource("bad.vx", text)
	if len(diags) != 1 || diags[0].Code != "VX-T008" {
		t.Fatalf("diagnostics: %+v", diags)
	}
	if diags[0].Span.Start != sourceSpanStart(text, "missing") {
		t.Fatalf("span=%+v", diags[0].Span)
	}
	if diags[0].Span.File != "bad.vx" {
		t.Fatalf("diagnostic source=%q, want bad.vx", diags[0].Span.File)
	}
	line, column := file.LineColumn(diags[0].Span.Start)
	if line != 2 || column <= 1 {
		t.Fatalf("location=%d:%d", line, column)
	}
}

func TestFrontendSourceByteLimit(t *testing.T) {
	const limit = int64(len("module x\n"))
	_, _, _, exact := frontendWithSourceLimit("exact.vx", []byte("module x\n"), sema.CheckOptions{}, limit)
	if len(exact) != 0 {
		t.Fatalf("source at byte limit rejected: %+v", exact)
	}
	_, program, typed, over := frontendWithSourceLimit("over.vx", []byte("module xx\n"), sema.CheckOptions{}, limit)
	if len(over) != 1 || over[0].Code != "VX-MOD010" || program != nil || typed != nil {
		t.Fatalf("over-limit source result: program=%v typed=%v diagnostics=%+v", program, typed, over)
	}
}

func sourceSpanStart(text []byte, needle string) int {
	for i := 0; i+len(needle) <= len(text); i++ {
		if string(text[i:i+len(needle)]) == needle {
			return i
		}
	}
	return -1
}
