// Package session coordinates a single source-checking invocation.
package session

import (
	"vex/compiler/lexer"
	"vex/compiler/parser"
	"vex/compiler/sema"
	"vex/compiler/source"
)

type Diagnostic struct {
	Code, Message string
	Severity      Severity
	Span          source.Span
}

type Severity = sema.Severity

const (
	SeverityError   = "error"
	SeverityWarning = "warning"
)

func HasErrors(items []Diagnostic) bool {
	for _, item := range items {
		if item.Severity != SeverityWarning {
			return true
		}
	}
	return false
}

func CheckSource(name string, text []byte) (*source.File, []Diagnostic) {
	file, _, _, diagnostics := Frontend(name, text)
	return file, diagnostics
}

// Frontend runs lexing, parsing and the currently implemented semantic checks.
func Frontend(name string, text []byte) (*source.File, *parser.Program, *sema.Result, []Diagnostic) {
	return FrontendWithOptions(name, text, sema.CheckOptions{})
}

// FrontendWithOptions runs lexing, parsing and semantic checks with the
// supplied per-invocation compiler limits.
func FrontendWithOptions(name string, text []byte, options sema.CheckOptions) (*source.File, *parser.Program, *sema.Result, []Diagnostic) {
	return frontendWithSourceLimit(name, text, options, maxModuleBytes)
}

func frontendWithSourceLimit(name string, text []byte, options sema.CheckOptions, limit int64) (*source.File, *parser.Program, *sema.Result, []Diagnostic) {
	file := source.New(name, text)
	if int64(len(text)) > limit {
		return file, nil, nil, []Diagnostic{{
			Code:    "VX-MOD010",
			Message: "source file exceeds the byte limit",
			Span:    file.Span(0, 0),
		}}
	}
	tokens, lexErrors := lexer.Lex(file)
	diagnostics := make([]Diagnostic, 0, len(lexErrors))
	for _, d := range lexErrors {
		diagnostics = append(diagnostics, Diagnostic{Code: d.Code, Message: d.Message, Span: d.Span})
	}
	program, parseErrors := parser.Parse(tokens)
	for _, d := range parseErrors {
		diagnostics = append(diagnostics, Diagnostic{Code: d.Code, Message: d.Message, Span: d.Span})
	}
	var typed *sema.Result
	if len(lexErrors) == 0 && len(parseErrors) == 0 {
		var typeErrors []sema.Diagnostic
		typed, typeErrors = sema.CheckWithOptions(program, options)
		for _, d := range typeErrors {
			diagnostics = append(diagnostics, Diagnostic{Code: d.Code, Message: d.Message, Severity: d.Severity, Span: d.Span})
		}
	}
	return file, program, typed, diagnostics
}
