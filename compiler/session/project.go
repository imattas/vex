package session

import (
	"fmt"

	"vex/compiler/lexer"
	"vex/compiler/parser"
	"vex/compiler/sema"
	"vex/compiler/source"
)

// FrontendFiles parses several files belonging to one module and checks their
// declarations as a shared symbol table. Imports remain file-local.
func FrontendFiles(files []*source.File) (*parser.Program, *sema.Result, []Diagnostic) {
	return FrontendFilesWithOptions(files, sema.CheckOptions{})
}

// FrontendFilesWithOptions checks a module's files with per-invocation limits.
func FrontendFilesWithOptions(files []*source.File, options sema.CheckOptions) (*parser.Program, *sema.Result, []Diagnostic) {
	program := &parser.Program{}
	var diagnostics []Diagnostic
	moduleName := ""
	for _, file := range files {
		parsed, parseDiagnostics := parseModuleFile(file)
		diagnostics = append(diagnostics, parseDiagnostics...)
		if moduleName == "" {
			moduleName = parsed.Module
		} else if parsed.Module != moduleName {
			diagnostics = append(diagnostics, Diagnostic{Code: "VX-MOD002", Message: fmt.Sprintf("file declares module %q; expected %q", parsed.Module, moduleName), Span: file.Span(0, 0)})
		}
		program.Imports = append(program.Imports, parsed.Imports...)
		program.Declarations = append(program.Declarations, parsed.Declarations...)
	}
	program.Module = moduleName
	if len(diagnostics) != 0 {
		return program, nil, diagnostics
	}
	typed, typeDiagnostics := sema.CheckWithOptions(program, options)
	for _, diagnostic := range typeDiagnostics {
		diagnostics = append(diagnostics, Diagnostic{Code: diagnostic.Code, Message: diagnostic.Message, Severity: diagnostic.Severity, Span: diagnostic.Span})
	}
	return program, typed, diagnostics
}

func parseModuleFile(file *source.File) (*parser.Program, []Diagnostic) {
	tokens, lexDiagnostics := lexer.Lex(file)
	program, parseDiagnostics := parser.Parse(tokens)
	diagnostics := make([]Diagnostic, 0, len(lexDiagnostics)+len(parseDiagnostics))
	for _, diagnostic := range lexDiagnostics {
		diagnostics = append(diagnostics, Diagnostic{Code: diagnostic.Code, Message: diagnostic.Message, Span: diagnostic.Span})
	}
	for _, diagnostic := range parseDiagnostics {
		diagnostics = append(diagnostics, Diagnostic{Code: diagnostic.Code, Message: diagnostic.Message, Span: diagnostic.Span})
	}
	return program, diagnostics
}
