package session

import (
	"context"

	"vex/compiler/codegen/llvm"
	"vex/compiler/linker"
	"vex/compiler/lower"
	"vex/compiler/mir"
	"vex/compiler/parser"
	"vex/compiler/sema"
	"vex/compiler/source"
)

// CompileSource checks, lowers and emits LLVM IR for the implemented subset.
func CompileSource(name string, text []byte) (*source.File, []byte, []Diagnostic) {
	file, program, typed, diagnostics := Frontend(name, text)
	if HasErrors(diagnostics) {
		return file, nil, diagnostics
	}
	ir, compileDiagnostics := compileProgram(program, typed)
	return file, ir, append(diagnostics, compileDiagnostics...)
}

func CompileModuleFile(path string) (*source.FileSet, []byte, []Diagnostic) {
	return CompileModuleFileWithDependencies(path, nil)
}

// ParseRootModuleFile loads a module graph and returns the parsed AST for its
// selected root source file without running semantic analysis or lowering.
func ParseRootModuleFile(path string, dependencyRoots map[string]string) (*source.FileSet, *parser.Program, []Diagnostic) {
	project, diagnostics := LoadProjectWithDependencies(path, dependencyRoots)
	if HasErrors(diagnostics) || project.Root == nil {
		return project.Files, nil, diagnostics
	}
	return project.Files, project.Root.program, diagnostics
}

func CompileModuleFileWithDependencies(path string, dependencyRoots map[string]string) (*source.FileSet, []byte, []Diagnostic) {
	return CompileModuleFileWithOptions(path, dependencyRoots, sema.CheckOptions{})
}

// CompileModuleFileWithOptions compiles a module graph using explicit semantic
// resource limits.
func CompileModuleFileWithOptions(path string, dependencyRoots map[string]string, options sema.CheckOptions) (*source.FileSet, []byte, []Diagnostic) {
	files, module, diagnostics := LowerModuleFileWithOptions(path, dependencyRoots, options)
	if HasErrors(diagnostics) {
		return files, nil, diagnostics
	}
	ir, codegenDiagnostics := llvm.Emit(module)
	diagnostics = append(diagnostics, llvmDiagnostics(codegenDiagnostics)...)
	if HasErrors(diagnostics) {
		return files, nil, diagnostics
	}
	return files, ir, diagnostics
}

// LowerModuleFileWithOptions resolves, checks and lowers a module graph without
// invoking a backend. Tooling that inspects typed MIR can use this boundary.
func LowerModuleFileWithOptions(path string, dependencyRoots map[string]string, options sema.CheckOptions) (*source.FileSet, *mir.Module, []Diagnostic) {
	project, diagnostics := LoadProjectWithDependencies(path, dependencyRoots)
	if HasErrors(diagnostics) {
		return project.Files, nil, diagnostics
	}
	program, typed, diagnostics := FrontendProjectWithOptions(project, options)
	if HasErrors(diagnostics) {
		return project.Files, nil, diagnostics
	}
	module, lowerErrors := lower.Lower(program, typed)
	diagnostics = append(diagnostics, mirDiagnostics(lowerErrors)...)
	if HasErrors(diagnostics) {
		return project.Files, nil, diagnostics
	}
	return project.Files, module, diagnostics
}

func compileProgram(program *parser.Program, typed *sema.Result) ([]byte, []Diagnostic) {
	module, lowerErrors := lower.Lower(program, typed)
	if len(lowerErrors) != 0 {
		return nil, mirDiagnostics(lowerErrors)
	}
	ir, codegenErrors := llvm.Emit(module)
	diagnostics := llvmDiagnostics(codegenErrors)
	if len(diagnostics) != 0 {
		return nil, diagnostics
	}
	return ir, nil
}

func mirDiagnostics(items []mir.Diagnostic) []Diagnostic {
	diagnostics := make([]Diagnostic, 0, len(items))
	for _, item := range items {
		diagnostics = append(diagnostics, Diagnostic{Code: item.Code, Message: item.Message, Span: item.Span})
	}
	return diagnostics
}

func llvmDiagnostics(items []llvm.Diagnostic) []Diagnostic {
	diagnostics := make([]Diagnostic, 0, len(items))
	for _, item := range items {
		diagnostics = append(diagnostics, Diagnostic{Code: item.Code, Message: item.Message, Span: source.Span{Start: 0, End: 0}})
	}
	return diagnostics
}

// BuildSource compiles one source file and atomically links it with clang.
func BuildSource(ctx context.Context, name string, text []byte, output, profile, clang string) []Diagnostic {
	_, ir, diagnostics := CompileSource(name, text)
	if HasErrors(diagnostics) {
		return diagnostics
	}
	if err := linker.CompileLLVM(ctx, linker.ExecRunner{}, clang, ir, output, profile); err != nil {
		return append(diagnostics, Diagnostic{Code: "VX-B001", Message: err.Error(), Span: source.Span{Start: 0, End: 0}})
	}
	return diagnostics
}
