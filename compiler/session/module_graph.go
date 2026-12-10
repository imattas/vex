package session

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"vex/compiler/parser"
	"vex/compiler/sema"
	"vex/compiler/source"
	"vex/compiler/stdlib"
)

const (
	maxModuleDepth = 64
	maxModuleFiles = 2048
	maxModuleBytes = 64 << 20
)

var errModuleByteLimit = errors.New("module graph exceeds the source byte limit")

type loadedModule struct {
	path        string
	name        string
	program     *parser.Program
	imports     map[string]map[string]*loadedModule // source file -> alias -> module
	usedImports map[string]map[string]bool
	enumPublic  map[string]bool
	state       uint8
}

type LoadedProject struct {
	Files           *source.FileSet
	Root            *loadedModule
	flat            *parser.Program
	flatSet         bool
	flatErr         []Diagnostic
	modules         []*loadedModule
	rootDir         string
	dependencyRoots map[string]string
	byPath          map[string]*loadedModule
	stack           []string
	bytes           int64
	count           int
	overlays        map[string][]byte
}

func LoadModuleFiles(path string) (*source.FileSet, []Diagnostic) {
	project, diagnostics := LoadProject(path)
	return project.Files, diagnostics
}

func LoadProject(path string) (*LoadedProject, []Diagnostic) {
	return LoadProjectWithDependencies(path, nil)
}

// LoadProjectWithOverlays loads a project while replacing on-disk contents
// with the supplied editor buffers. Overlay keys are filesystem paths; entries
// not reached by the loaded module graph are ignored.
func LoadProjectWithOverlays(path string, overlays map[string][]byte) (*LoadedProject, []Diagnostic) {
	return LoadProjectWithDependenciesAndOverlays(path, nil, overlays)
}

// LoadProjectWithDependencies loads the root module graph and resolves package
// imports beneath the src roots supplied for each local package name.
func LoadProjectWithDependencies(path string, dependencyRoots map[string]string) (*LoadedProject, []Diagnostic) {
	return LoadProjectWithDependenciesAndOverlays(path, dependencyRoots, nil)
}

// LoadProjectWithDependenciesAndOverlays resolves dependency roots and uses
// open editor buffers in preference to on-disk source for matching paths.
func LoadProjectWithDependenciesAndOverlays(path string, dependencyRoots map[string]string, overlays map[string][]byte) (*LoadedProject, []Diagnostic) {
	project := &LoadedProject{Files: source.NewFileSet(), byPath: make(map[string]*loadedModule), dependencyRoots: make(map[string]string), overlays: make(map[string][]byte, len(overlays))}
	for overlayPath, text := range overlays {
		absolute, err := filepath.Abs(overlayPath)
		if err == nil {
			project.overlays[filepath.Clean(absolute)] = append([]byte(nil), text...)
		}
	}
	for name, directory := range dependencyRoots {
		absolute, err := filepath.Abs(directory)
		if err != nil {
			file := source.New(path, nil)
			project.Files.Add(file)
			return project, []Diagnostic{{Code: "VX-MOD001", Message: fmt.Sprintf("resolve dependency source root: %v", err), Span: file.Span(0, 0)}}
		}
		canonical, err := filepath.EvalSymlinks(absolute)
		if err != nil || canonical != absolute {
			file := source.New(path, nil)
			project.Files.Add(file)
			return project, []Diagnostic{{Code: "VX-MOD001", Message: fmt.Sprintf("dependency %q source root must not traverse symbolic links", name), Span: file.Span(0, 0)}}
		}
		info, err := os.Lstat(absolute)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			file := source.New(path, nil)
			project.Files.Add(file)
			return project, []Diagnostic{{Code: "VX-MOD001", Message: fmt.Sprintf("dependency %q source root must be a directory", name), Span: file.Span(0, 0)}}
		}
		project.dependencyRoots[name] = absolute
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		file := source.New(path, nil)
		project.Files.Add(file)
		return project, []Diagnostic{{Code: "VX-MOD001", Message: fmt.Sprintf("resolve source path: %v", err), Span: file.Span(0, 0)}}
	}
	project.rootDir, err = filepath.EvalSymlinks(filepath.Dir(absolute))
	if err != nil {
		file := source.New(absolute, nil)
		project.Files.Add(file)
		return project, []Diagnostic{{Code: "VX-MOD001", Message: fmt.Sprintf("resolve source directory: %v", err), Span: file.Span(0, 0)}}
	}
	rootInfo, err := os.Lstat(absolute)
	if err != nil {
		file := source.New(absolute, nil)
		project.Files.Add(file)
		return project, []Diagnostic{{Code: "VX-MOD001", Message: fmt.Sprintf("inspect source path: %v", err), Span: file.Span(0, 0)}}
	}
	rootFile := source.New(absolute, nil)
	if rootInfo.Mode()&os.ModeSymlink != 0 {
		project.Files.Add(rootFile)
		return project, []Diagnostic{{Code: "VX-MOD003", Message: "project source file is a symbolic link", Span: rootFile.Span(0, 0)}}
	}
	canonicalRootFile := filepath.Join(project.rootDir, filepath.Base(absolute))
	text, err := project.readModuleSource(canonicalRootFile, maxModuleBytes)
	if err != nil {
		project.Files.Add(rootFile)
		if err == errModuleByteLimit {
			return project, []Diagnostic{{Code: "VX-MOD010", Message: err.Error(), Span: rootFile.Span(0, 0)}}
		}
		return project, []Diagnostic{{Code: "VX-MOD001", Message: fmt.Sprintf("cannot read %s: %v", absolute, err), Span: rootFile.Span(0, 0)}}
	}
	rootFile = source.New(canonicalRootFile, text)
	rootProgram, parseDiagnostics := parseModuleFile(rootFile)
	project.Files.Add(rootFile)
	project.bytes += int64(len(text))
	project.count++
	if len(parseDiagnostics) != 0 {
		return project, parseDiagnostics
	}
	if rootProgram.Module == "" {
		return project, []Diagnostic{{Code: "VX-MOD002", Message: "source has no module declaration", Span: rootFile.Span(0, 0)}}
	}
	root, diagnostics := project.loadDirectory("", project.rootDir, rootProgram.Module, true, canonicalRootFile, rootProgram, rootFile)
	if len(diagnostics) != 0 {
		return project, diagnostics
	}
	project.Root = root
	if diagnostics = project.visit(root); len(diagnostics) != 0 {
		return project, diagnostics
	}
	return project, nil
}

func (p *LoadedProject) loadDirectory(importPath, directory, expectedModule string, root bool, rootFilePath string, rootProgram *parser.Program, rootFile *source.File) (*loadedModule, []Diagnostic) {
	module := &loadedModule{path: importPath, name: expectedModule, program: &parser.Program{Module: expectedModule}, imports: make(map[string]map[string]*loadedModule), usedImports: make(map[string]map[string]bool)}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil, []Diagnostic{{Code: "VX-MOD001", Message: fmt.Sprintf("cannot read module directory %s: %v", directory, err), Span: rootFile.Span(0, 0)}}
	}
	found := false
	var diagnostics []Diagnostic
	for _, entry := range entries { // ReadDir returns lexical order.
		if filepath.Ext(entry.Name()) != ".vx" {
			continue
		}
		candidate := filepath.Join(directory, entry.Name())
		if root && filepath.Clean(candidate) == filepath.Clean(rootFilePath) {
			found = true
			addParsedFile(module, rootProgram)
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 {
			span := rootFile.Span(0, 0)
			return nil, []Diagnostic{{Code: "VX-MOD003", Message: fmt.Sprintf("module source %s is a symbolic link", candidate), Span: span}}
		}
		info, statErr := entry.Info()
		if statErr != nil {
			return nil, []Diagnostic{{Code: "VX-MOD001", Message: fmt.Sprintf("inspect module source %s: %v", candidate, statErr), Span: rootFile.Span(0, 0)}}
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if p.count >= maxModuleFiles {
			return nil, []Diagnostic{{Code: "VX-MOD010", Message: "module graph exceeds the source file limit", Span: rootFile.Span(0, 0)}}
		}
		text, readErr := p.readModuleSource(candidate, maxModuleBytes-p.bytes)
		if readErr != nil {
			if readErr == errModuleByteLimit {
				return nil, []Diagnostic{{Code: "VX-MOD010", Message: readErr.Error(), Span: rootFile.Span(0, 0)}}
			}
			return nil, []Diagnostic{{Code: "VX-MOD001", Message: fmt.Sprintf("cannot read %s: %v", candidate, readErr), Span: rootFile.Span(0, 0)}}
		}
		file := source.New(candidate, text)
		program, fileDiagnostics := parseModuleFile(file)
		if root && program.Module != expectedModule {
			continue
		}
		found = true
		if program.Module != expectedModule {
			fileDiagnostics = append(fileDiagnostics, Diagnostic{Code: "VX-MOD002", Message: fmt.Sprintf("file declares module %q; expected %q", program.Module, expectedModule), Span: file.Span(0, 0)})
		}
		p.count++
		p.bytes += int64(len(text))
		if p.count > maxModuleFiles || p.bytes > maxModuleBytes {
			return nil, []Diagnostic{{Code: "VX-MOD010", Message: "module graph exceeds the source file or byte limit", Span: file.Span(0, 0)}}
		}
		p.Files.Add(file)
		addParsedFile(module, program)
		diagnostics = append(diagnostics, fileDiagnostics...)
	}
	if !found {
		return nil, []Diagnostic{{Code: "VX-MOD004", Message: fmt.Sprintf("module directory %s has no matching .vx source files", directory), Span: rootFile.Span(0, 0)}}
	}
	return module, diagnostics
}

func (p *LoadedProject) readModuleSource(path string, limit int64) ([]byte, error) {
	if overlay, ok := p.overlays[filepath.Clean(path)]; ok {
		if int64(len(overlay)) > limit {
			return nil, errModuleByteLimit
		}
		return append([]byte(nil), overlay...), nil
	}
	return readModuleSource(path, limit)
}

func readModuleSource(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return readBoundedModuleSource(file, limit)
}

func readBoundedModuleSource(reader io.Reader, limit int64) ([]byte, error) {
	text, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(text)) > limit {
		return nil, errModuleByteLimit
	}
	return text, nil
}

func addParsedFile(module *loadedModule, program *parser.Program) {
	if module.enumPublic == nil {
		module.enumPublic = make(map[string]bool)
	}
	module.program.Imports = append(module.program.Imports, program.Imports...)
	for _, decl := range program.Declarations {
		switch node := decl.(type) {
		case *parser.Function:
			node.ModulePath = module.path
		case *parser.StructDecl:
			node.ModulePath = module.path
		case *parser.EnumDecl:
			node.ModulePath = module.path
			module.enumPublic[node.Name] = node.Public
		case *parser.ImplDecl:
			node.ModulePath = module.path
			for _, method := range node.Methods {
				method.ModulePath = module.path
			}
		}
	}
	module.program.Declarations = append(module.program.Declarations, program.Declarations...)
	module.program.Span.End = max(module.program.Span.End, program.Span.End)
}

func (p *LoadedProject) visit(module *loadedModule) []Diagnostic {
	if module.state == 2 {
		return nil
	}
	if len(p.stack) >= maxModuleDepth {
		return []Diagnostic{{Code: "VX-MOD010", Message: "module import depth limit exceeded", Span: module.program.Span}}
	}
	module.state = 1
	p.stack = append(p.stack, module.path)
	aliasesByFile := make(map[string]map[string]bool)
	for _, imp := range module.program.Imports {
		alias := imp.Alias
		if alias == "" {
			alias = filepath.Base(filepath.FromSlash(imp.Path))
		}
		aliases := aliasesByFile[imp.Span.File]
		if aliases == nil {
			aliases = make(map[string]bool)
			aliasesByFile[imp.Span.File] = aliases
		}
		if aliases[alias] {
			return []Diagnostic{{Code: "VX-MOD007", Message: fmt.Sprintf("duplicate import alias %q", alias), Span: imp.Span}}
		}
		aliases[alias] = true
		if isBuiltinModule(imp.Path) {
			continue
		}
		if strings.HasPrefix(imp.Path, "std/") {
			return []Diagnostic{{Code: "VX-MOD005", Message: fmt.Sprintf("standard module %q is not available", imp.Path), Span: imp.Span}}
		}
		if !validImportPath(imp.Path) {
			return []Diagnostic{{Code: "VX-MOD006", Message: fmt.Sprintf("invalid local module path %q", imp.Path), Span: imp.Span}}
		}
		byAlias := module.imports[imp.Span.File]
		if byAlias == nil {
			byAlias = make(map[string]*loadedModule)
			module.imports[imp.Span.File] = byAlias
		}
		if err := checkInternalAccess(module.path, imp.Path); err != nil {
			return []Diagnostic{{Code: "VX-MOD008", Message: err.Error(), Span: imp.Span}}
		}
		child := p.byPath[imp.Path]
		if child == nil {
			directory, err := p.resolveProjectImportDirectory(imp.Path)
			if err != nil {
				return []Diagnostic{{Code: "VX-MOD004", Message: err.Error(), Span: imp.Span}}
			}
			var diagnostics []Diagnostic
			child, diagnostics = p.loadDirectory(imp.Path, directory, filepath.Base(filepath.FromSlash(imp.Path)), false, "", nil, moduleSourceFile(p, imp.Span.File))
			if len(diagnostics) != 0 {
				return diagnostics
			}
			p.byPath[imp.Path] = child
		}
		byAlias[alias] = child
		if child.state == 1 {
			return []Diagnostic{{Code: "VX-MOD009", Message: "cyclic module import: " + p.cycleTrace(child.path), Span: imp.Span}}
		}
		if diagnostics := p.visit(child); len(diagnostics) != 0 {
			return diagnostics
		}
	}
	module.state = 2
	p.stack = p.stack[:len(p.stack)-1]
	p.modules = append(p.modules, module)
	return nil
}

func (p *LoadedProject) resolveProjectImportDirectory(importPath string) (string, error) {
	packageName, relative, _ := strings.Cut(importPath, "/")
	if root, ok := p.dependencyRoots[packageName]; ok {
		if relative == "" {
			return root, nil
		}
		return resolveImportDirectory(root, relative)
	}
	return resolveImportDirectory(p.rootDir, importPath)
}

func moduleSourceFile(project *LoadedProject, name string) *source.File {
	if file, ok := project.Files.Get(name); ok {
		return file
	}
	return project.Files.First()
}

func (p *LoadedProject) cycleTrace(target string) string {
	start := 0
	for i, item := range p.stack {
		if item == target {
			start = i
			break
		}
	}
	parts := append([]string(nil), p.stack[start:]...)
	parts = append(parts, target)
	for i, part := range parts {
		if part == "" {
			parts[i] = p.Root.name
		}
	}
	return strings.Join(parts, " -> ")
}

func validImportPath(importPath string) bool {
	if importPath == "" || strings.ContainsAny(importPath, "\\:") || strings.HasPrefix(importPath, "/") {
		return false
	}
	for index, component := range strings.Split(importPath, "/") {
		if component == "" || component == "." || component == ".." {
			return false
		}
		if index == 0 && strings.Contains(component, "-") {
			// Package identifiers use the same lowercase, hyphen-separated
			// spelling as [package].name in vex.toml.
			if !packagePathName(component) {
				return false
			}
			continue
		}
		if !(component[0] == '_' || isASCIILetter(component[0])) {
			return false
		}
		for i := 1; i < len(component); i++ {
			b := component[i]
			if !(b == '_' || isASCIILetter(b) || b >= '0' && b <= '9') {
				return false
			}
		}
	}
	return true
}

func packagePathName(name string) bool {
	if name == "" || name[0] < 'a' || name[0] > 'z' || name[len(name)-1] == '-' {
		return false
	}
	previousHyphen := false
	for i := 1; i < len(name); i++ {
		b := name[i]
		if b == '-' {
			if previousHyphen {
				return false
			}
			previousHyphen = true
			continue
		}
		if !(b >= 'a' && b <= 'z' || b >= '0' && b <= '9') {
			return false
		}
		previousHyphen = false
	}
	return true
}

func isASCIILetter(b byte) bool { return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' }

func resolveImportDirectory(root, importPath string) (string, error) {
	current := root
	for _, component := range strings.Split(importPath, "/") {
		entries, err := os.ReadDir(current)
		if err != nil {
			return "", fmt.Errorf("cannot inspect import parent %s: %w", current, err)
		}
		var exact *os.DirEntry
		caseMatch := false
		for i := range entries {
			entry := entries[i]
			if entry.Name() == component {
				exact = &entries[i]
				break
			}
			if strings.EqualFold(entry.Name(), component) {
				caseMatch = true
			}
		}
		if exact == nil {
			if caseMatch {
				return "", fmt.Errorf("module import %q has incorrect path casing", importPath)
			}
			return "", fmt.Errorf("module import %q was not found beneath %s", importPath, root)
		}
		entry := *exact
		if entry.Type()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("module import %q traverses a symbolic link", importPath)
		}
		if !entry.IsDir() {
			return "", fmt.Errorf("module import %q contains a non-directory path component", importPath)
		}
		current = filepath.Join(current, component)
	}
	return current, nil
}

func checkInternalAccess(importer, imported string) error {
	parts := strings.Split(imported, "/")
	for i, part := range parts {
		if part != "internal" {
			continue
		}
		parent := strings.Join(parts[:i], "/")
		if parent == "" || importer == parent || strings.HasPrefix(importer, parent+"/") {
			continue
		}
		return fmt.Errorf("module %q is internal to %q", imported, parent)
	}
	return nil
}

func FrontendProject(project *LoadedProject) (*parser.Program, *sema.Result, []Diagnostic) {
	return FrontendProjectWithOptions(project, sema.CheckOptions{})
}

// FrontendProjectWithOptions resolves and checks a project with explicit
// semantic resource limits.
func FrontendProjectWithOptions(project *LoadedProject, options sema.CheckOptions) (*parser.Program, *sema.Result, []Diagnostic) {
	combined, diagnostics := flattenProject(project, options)
	if HasErrors(diagnostics) {
		return combined, nil, diagnostics
	}
	typed, typeDiagnostics := sema.CheckWithOptions(combined, options)
	for _, diagnostic := range typeDiagnostics {
		diagnostics = append(diagnostics, Diagnostic{Code: diagnostic.Code, Message: diagnostic.Message, Severity: diagnostic.Severity, Span: diagnostic.Span})
	}
	if options.WarnUnusedLocals {
		diagnostics = append(diagnostics, unusedModuleImportDiagnostics(project)...)
	}
	return combined, typed, diagnostics
}

func unusedModuleImportDiagnostics(project *LoadedProject) []Diagnostic {
	if project == nil || project.Root == nil {
		return nil
	}
	modules := append([]*loadedModule{project.Root}, project.modules...)
	seen := make(map[*loadedModule]bool, len(modules))
	var diagnostics []Diagnostic
	for _, module := range modules {
		if module == nil || seen[module] {
			continue
		}
		seen[module] = true
		for _, imp := range module.program.Imports {
			if isBuiltinModule(imp.Path) {
				continue
			}
			alias := imp.Alias
			if alias == "" {
				alias = filepath.Base(filepath.FromSlash(imp.Path))
			}
			if !module.usedImports[imp.Span.File][alias] {
				diagnostics = append(diagnostics, Diagnostic{Code: "VX-T093", Message: "unused import '" + alias + "'", Severity: SeverityWarning, Span: imp.Span})
			}
		}
	}
	return diagnostics
}

func markModuleImportUsed(module *loadedModule, file, alias string) {
	used := module.usedImports[file]
	if used == nil {
		used = make(map[string]bool)
		module.usedImports[file] = used
	}
	used[alias] = true
}

func flattenProject(project *LoadedProject, options sema.CheckOptions) (*parser.Program, []Diagnostic) {
	if project == nil || project.Root == nil {
		return &parser.Program{}, []Diagnostic{{Code: "VX-MOD001", Message: "cannot flatten an empty module graph"}}
	}
	if project.flatSet {
		return project.flat, append([]Diagnostic(nil), project.flatErr...)
	}
	project.flatSet = true
	moduleFunctions := make(map[*loadedModule]map[string]*parser.Function, len(project.modules))
	moduleConstants := make(map[*loadedModule]map[string]*parser.Constant, len(project.modules))
	symbols := make(map[*loadedModule]map[string]string, len(project.modules))
	usedSymbols := make(map[string]bool)
	for _, decl := range project.Root.program.Declarations {
		switch node := decl.(type) {
		case *parser.Function:
			usedSymbols[node.Name] = true
		case *parser.Constant:
			usedSymbols[node.Name] = true
		case *parser.TypeAlias:
			usedSymbols[node.Name] = true
		case *parser.StructDecl:
			usedSymbols[node.Name] = true
		case *parser.EnumDecl:
			usedSymbols[node.Name] = true
		case *parser.InterfaceDecl:
			usedSymbols[node.Name] = true
		}
	}
	for _, module := range project.modules {
		moduleFunctions[module] = make(map[string]*parser.Function)
		moduleConstants[module] = make(map[string]*parser.Constant)
		symbols[module] = make(map[string]string)
		moduleNames := make(map[string]bool)
		for _, decl := range module.program.Declarations {
			switch node := decl.(type) {
			case *parser.Function:
				if moduleNames[node.Name] {
					project.flatErr = []Diagnostic{{Code: "VX-MOD016", Message: fmt.Sprintf("duplicate top-level name %q in module %q", node.Name, module.name), Span: node.Span}}
					return nil, append([]Diagnostic(nil), project.flatErr...)
				}
				moduleNames[node.Name] = true
				moduleFunctions[module][node.Name] = node
				if module == project.Root {
					symbols[module][node.Name] = node.Name
				} else {
					base := mangleFunction(module.path, node.Name)
					candidate := base
					for suffix := 1; usedSymbols[candidate]; suffix++ {
						candidate = fmt.Sprintf("%s_%d", base, suffix)
					}
					symbols[module][node.Name] = candidate
					usedSymbols[candidate] = true
				}
			case *parser.Constant:
				if moduleNames[node.Name] {
					project.flatErr = []Diagnostic{{Code: "VX-MOD016", Message: fmt.Sprintf("duplicate top-level name %q in module %q", node.Name, module.name), Span: node.Span}}
					return nil, append([]Diagnostic(nil), project.flatErr...)
				}
				moduleNames[node.Name] = true
				moduleConstants[module][node.Name] = node
			case *parser.TypeAlias:
				if moduleNames[node.Name] {
					project.flatErr = []Diagnostic{{Code: "VX-MOD016", Message: fmt.Sprintf("duplicate top-level name %q in module %q", node.Name, module.name), Span: node.Span}}
					return nil, append([]Diagnostic(nil), project.flatErr...)
				}
				moduleNames[node.Name] = true
				if module == project.Root {
					symbols[module][node.Name] = node.Name
				} else {
					base := mangleType(module.path, node.Name)
					candidate := base
					for suffix := 1; usedSymbols[candidate]; suffix++ {
						candidate = fmt.Sprintf("%s_%d", base, suffix)
					}
					symbols[module][node.Name] = candidate
					usedSymbols[candidate] = true
				}
			case *parser.StructDecl:
				if moduleNames[node.Name] {
					project.flatErr = []Diagnostic{{Code: "VX-MOD016", Message: fmt.Sprintf("duplicate top-level name %q in module %q", node.Name, module.name), Span: node.Span}}
					return nil, append([]Diagnostic(nil), project.flatErr...)
				}
				moduleNames[node.Name] = true
				if module == project.Root {
					symbols[module][node.Name] = node.Name
				} else {
					base := mangleStruct(module.path, node.Name)
					candidate := base
					for suffix := 1; usedSymbols[candidate]; suffix++ {
						candidate = fmt.Sprintf("%s_%d", base, suffix)
					}
					symbols[module][node.Name] = candidate
					usedSymbols[candidate] = true
				}
			case *parser.EnumDecl:
				if moduleNames[node.Name] {
					project.flatErr = []Diagnostic{{Code: "VX-MOD016", Message: fmt.Sprintf("duplicate top-level name %q in module %q", node.Name, module.name), Span: node.Span}}
					return nil, append([]Diagnostic(nil), project.flatErr...)
				}
				moduleNames[node.Name] = true
				if module == project.Root {
					symbols[module][node.Name] = node.Name
				} else {
					base := mangleType(module.path, node.Name)
					candidate := base
					for suffix := 1; usedSymbols[candidate]; suffix++ {
						candidate = fmt.Sprintf("%s_%d", base, suffix)
					}
					symbols[module][node.Name] = candidate
					usedSymbols[candidate] = true
				}
			case *parser.InterfaceDecl:
				if moduleNames[node.Name] {
					project.flatErr = []Diagnostic{{Code: "VX-MOD016", Message: fmt.Sprintf("duplicate top-level name %q in module %q", node.Name, module.name), Span: node.Span}}
					return nil, append([]Diagnostic(nil), project.flatErr...)
				}
				moduleNames[node.Name] = true
				if module == project.Root {
					symbols[module][node.Name] = node.Name
				} else {
					base := mangleType(module.path, node.Name)
					candidate := base
					for suffix := 1; usedSymbols[candidate]; suffix++ {
						candidate = fmt.Sprintf("%s_%d", base, suffix)
					}
					symbols[module][node.Name] = candidate
					usedSymbols[candidate] = true
				}
			}
		}
	}
	for _, module := range project.modules {
		for _, decl := range module.program.Declarations {
			if diagnostics := rewriteModuleDeclTypes(module, project.Root, decl, symbols); len(diagnostics) != 0 {
				project.flatErr = append([]Diagnostic(nil), diagnostics...)
				return nil, diagnostics
			}
		}
	}
	for _, module := range project.modules {
		if module == project.Root || len(moduleConstants[module]) == 0 {
			continue
		}
		constantProgram := &parser.Program{Module: module.name}
		for _, dependency := range project.modules {
			if dependency == project.Root {
				continue
			}
			for _, decl := range dependency.program.Declarations {
				if alias, ok := decl.(*parser.TypeAlias); ok {
					copy := *alias
					copy.Name = symbols[dependency][alias.Name]
					constantProgram.Declarations = append(constantProgram.Declarations, &copy)
				}
			}
		}
		for _, decl := range module.program.Declarations {
			if _, ok := decl.(*parser.Constant); ok {
				constantProgram.Declarations = append(constantProgram.Declarations, decl)
			}
		}
		_, typeDiagnostics := sema.CheckWithOptions(constantProgram, options)
		if len(typeDiagnostics) != 0 {
			for _, diagnostic := range typeDiagnostics {
				project.flatErr = append(project.flatErr, Diagnostic{Code: diagnostic.Code, Message: diagnostic.Message, Severity: diagnostic.Severity, Span: diagnostic.Span})
			}
			if HasErrors(project.flatErr) {
				return nil, append([]Diagnostic(nil), project.flatErr...)
			}
		}
	}
	for _, module := range project.modules {
		for _, decl := range module.program.Declarations {
			switch node := decl.(type) {
			case *parser.Function:
				if module != project.Root {
					node.Name = symbols[module][node.Name]
				}
				if diagnostics := rewriteModuleBlock(module, node, project.Root, moduleFunctions, moduleConstants, symbols); len(diagnostics) != 0 {
					project.flatErr = append([]Diagnostic(nil), diagnostics...)
					return nil, diagnostics
				}
			case *parser.Constant:
				updated, diagnostics := rewriteModuleExpr(module, node.Value, project.Root, moduleFunctions, moduleConstants, symbols, nil)
				node.Value = updated
				if len(diagnostics) != 0 {
					project.flatErr = append([]Diagnostic(nil), diagnostics...)
					return nil, diagnostics
				}
			case *parser.TypeAlias:
				if module != project.Root {
					node.Name = symbols[module][node.Name]
				}
			case *parser.StructDecl:
				if module != project.Root {
					node.Name = symbols[module][node.Name]
				}
			case *parser.EnumDecl:
				if module != project.Root {
					node.Name = symbols[module][node.Name]
				}
			case *parser.InterfaceDecl:
				if module != project.Root {
					node.Name = symbols[module][node.Name]
				}
			case *parser.ImplDecl:
				for _, method := range node.Methods {
					if diagnostics := rewriteModuleBlock(module, method, project.Root, moduleFunctions, moduleConstants, symbols); len(diagnostics) != 0 {
						project.flatErr = append([]Diagnostic(nil), diagnostics...)
						return nil, diagnostics
					}
				}
			}
		}
	}
	combined := &parser.Program{Module: project.Root.name}
	ordered := append([]*loadedModule{project.Root}, project.modules...)
	seen := make(map[*loadedModule]bool, len(ordered))
	for _, module := range ordered {
		if seen[module] {
			continue
		}
		seen[module] = true
		for _, imp := range module.program.Imports {
			if isBuiltinModule(imp.Path) {
				combined.Imports = append(combined.Imports, imp)
			}
		}
		for _, decl := range module.program.Declarations {
			if module == project.Root {
				combined.Declarations = append(combined.Declarations, decl)
			} else {
				switch decl.(type) {
				case *parser.Function, *parser.TypeAlias, *parser.StructDecl, *parser.EnumDecl, *parser.InterfaceDecl, *parser.ImplDecl:
					combined.Declarations = append(combined.Declarations, decl)
				}
			}
		}
	}
	project.flat = combined
	return combined, nil
}

func isBuiltinModule(path string) bool {
	_, ok := stdlib.Lookup(path)
	return ok
}

func mangleFunction(modulePath, functionName string) string {
	parts := strings.Split(modulePath, "/")
	var b strings.Builder
	b.WriteString("vex_m")
	for _, part := range parts {
		fmt.Fprintf(&b, "_%d_%s", len(part), part)
	}
	fmt.Fprintf(&b, "_f%d_%s", len(functionName), functionName)
	return b.String()
}

func mangleType(modulePath, typeName string) string {
	parts := strings.Split(modulePath, "/")
	var b strings.Builder
	b.WriteString("vex_m")
	for _, part := range parts {
		fmt.Fprintf(&b, "_%d_%s", len(part), part)
	}
	fmt.Fprintf(&b, "_t%d_%s", len(typeName), typeName)
	return b.String()
}

func mangleStruct(modulePath, typeName string) string {
	parts := strings.Split(modulePath, "/")
	var b strings.Builder
	b.WriteString("__vex_struct")
	for _, part := range parts {
		fmt.Fprintf(&b, "_%d_%s", len(part), part)
	}
	fmt.Fprintf(&b, "_%d_%s", len(typeName), typeName)
	return b.String()
}

func rewriteModuleDeclTypes(module, root *loadedModule, decl parser.Decl, symbols map[*loadedModule]map[string]string) []Diagnostic {
	switch node := decl.(type) {
	case *parser.Function:
		if diagnostics := rewriteModuleGenericBounds(module, node.TypeParameters, node.TypeParameterBounds, node.Span.File, root, symbols); len(diagnostics) != 0 {
			return diagnostics
		}
		for i := range node.Parameters {
			typ, diagnostics := rewriteModuleType(module, node.Parameters[i].Type, node.Parameters[i].Span.File, root, symbols)
			node.Parameters[i].Type = typ
			if len(diagnostics) != 0 {
				return diagnostics
			}
		}
		if node.Result != "" {
			typ, diagnostics := rewriteModuleType(module, node.Result, node.Span.File, root, symbols)
			node.Result = typ
			if len(diagnostics) != 0 {
				return diagnostics
			}
		}
		return rewriteBlockTypeNodes(module, node.Body, root, symbols)
	case *parser.Constant:
		if node.Type != "" {
			typ, diagnostics := rewriteModuleType(module, node.Type, node.Span.File, root, symbols)
			node.Type = typ
			if len(diagnostics) != 0 {
				return diagnostics
			}
		}
	case *parser.TypeAlias:
		typ, diagnostics := rewriteModuleType(module, node.Target, node.Span.File, root, symbols)
		node.Target = typ
		return diagnostics
	case *parser.StructDecl:
		for i := range node.Fields {
			typ, diagnostics := rewriteModuleType(module, node.Fields[i].Type, node.Fields[i].Span.File, root, symbols)
			node.Fields[i].Type = typ
			if len(diagnostics) != 0 {
				return diagnostics
			}
		}
	case *parser.EnumDecl:
		for variantIndex := range node.Variants {
			for fieldIndex := range node.Variants[variantIndex].Fields {
				field := &node.Variants[variantIndex].Fields[fieldIndex]
				typ, diagnostics := rewriteModuleType(module, field.Type, field.Span.File, root, symbols)
				field.Type = typ
				if len(diagnostics) != 0 {
					return diagnostics
				}
			}
		}
	case *parser.InterfaceDecl:
		for methodIndex := range node.Methods {
			method := &node.Methods[methodIndex]
			for parameterIndex := range method.Parameters {
				parameter := &method.Parameters[parameterIndex]
				typ, diagnostics := rewriteModuleType(module, parameter.Type, parameter.Span.File, root, symbols)
				parameter.Type = typ
				if len(diagnostics) != 0 {
					return diagnostics
				}
			}
			if method.Result != "" {
				typ, diagnostics := rewriteModuleType(module, method.Result, method.Span.File, root, symbols)
				method.Result = typ
				if len(diagnostics) != 0 {
					return diagnostics
				}
			}
		}
	case *parser.ImplDecl:
		typ, diagnostics := rewriteModuleType(module, node.Target, node.Span.File, root, symbols)
		node.Target = typ
		if len(diagnostics) != 0 {
			return diagnostics
		}
		for _, method := range node.Methods {
			if diagnostics = rewriteModuleGenericBounds(module, method.TypeParameters, method.TypeParameterBounds, method.Span.File, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
			for index := range method.Parameters {
				parameter := &method.Parameters[index]
				parameter.Type, diagnostics = rewriteModuleType(module, parameter.Type, parameter.Span.File, root, symbols)
				if len(diagnostics) != 0 {
					return diagnostics
				}
			}
			if method.Result != "" {
				method.Result, diagnostics = rewriteModuleType(module, method.Result, method.Span.File, root, symbols)
				if len(diagnostics) != 0 {
					return diagnostics
				}
			}
			if diagnostics = rewriteBlockTypeNodes(module, method.Body, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
		}
	}
	return nil
}

func rewriteModuleGenericBounds(module *loadedModule, parameters []string, bounds map[string][]string, file string, root *loadedModule, symbols map[*loadedModule]map[string]string) []Diagnostic {
	for _, parameter := range parameters {
		for index, bound := range bounds[parameter] {
			rewritten, diagnostics := rewriteModuleType(module, bound, file, root, symbols)
			if len(diagnostics) != 0 {
				return diagnostics
			}
			bounds[parameter][index] = rewritten
		}
	}
	return nil
}

func rewriteModuleType(module *loadedModule, typ, file string, root *loadedModule, symbols map[*loadedModule]map[string]string) (string, []Diagnostic) {
	if parts, singleton, ok := splitModuleTupleType(typ); ok {
		for index, part := range parts {
			var diagnostics []Diagnostic
			parts[index], diagnostics = rewriteModuleType(module, part, file, root, symbols)
			if len(diagnostics) != 0 {
				return typ, diagnostics
			}
		}
		joined := strings.Join(parts, ", ")
		if singleton {
			joined += ","
		}
		return "(" + joined + ")", nil
	}
	for _, prefix := range []string{"ref mut ", "ref ", "[]"} {
		if strings.HasPrefix(typ, prefix) {
			inner, diagnostics := rewriteModuleType(module, strings.TrimPrefix(typ, prefix), file, root, symbols)
			return prefix + inner, diagnostics
		}
	}
	if strings.HasPrefix(typ, "[") {
		if close := strings.IndexByte(typ, ']'); close > 1 {
			inner, diagnostics := rewriteModuleType(module, typ[close+1:], file, root, symbols)
			return typ[:close+1] + inner, diagnostics
		}
	}
	if base, arguments, generic := splitModuleGenericType(typ); generic {
		base, diagnostics := rewriteModuleType(module, base, file, root, symbols)
		if len(diagnostics) != 0 {
			return typ, diagnostics
		}
		for index, argument := range arguments {
			arguments[index], diagnostics = rewriteModuleType(module, argument, file, root, symbols)
			if len(diagnostics) != 0 {
				return typ, diagnostics
			}
		}
		return base + "<" + strings.Join(arguments, ", ") + ">", nil
	}
	if dot := strings.IndexByte(typ, '.'); dot >= 0 {
		alias, name := typ[:dot], typ[dot+1:]
		if target := module.imports[file][alias]; target != nil {
			markModuleImportUsed(module, file, alias)
			var foundName string
			var isPublic bool
			if public, exists := target.enumPublic[name]; exists {
				foundName, isPublic = name, public
			}
			for _, decl := range target.program.Declarations {
				switch candidate := decl.(type) {
				case *parser.TypeAlias:
					if candidate.Name == name {
						foundName, isPublic = candidate.Name, candidate.Public
					}
				case *parser.StructDecl:
					if candidate.Name == name {
						foundName, isPublic = candidate.Name, candidate.Public
					}
				case *parser.EnumDecl:
					if candidate.Name == name {
						foundName, isPublic = candidate.Name, candidate.Public
					}
				case *parser.InterfaceDecl:
					if candidate.Name == name {
						foundName, isPublic = candidate.Name, candidate.Public
					}
				}
			}
			if foundName == "" {
				return typ, []Diagnostic{{Code: "VX-MOD017", Message: fmt.Sprintf("module %q has no type %q", target.path, name), Span: source.Span{File: file}}}
			}
			if !isPublic {
				return typ, []Diagnostic{{Code: "VX-MOD018", Message: fmt.Sprintf("type %q is private in module %q", name, target.path), Span: source.Span{File: file}}}
			}
			return symbols[target][name], nil
		}
	}
	if module != root {
		if _, exists := module.enumPublic[typ]; exists {
			return symbols[module][typ], nil
		}
		for _, decl := range module.program.Declarations {
			switch node := decl.(type) {
			case *parser.TypeAlias:
				if node.Name == typ {
					return symbols[module][typ], nil
				}
			case *parser.StructDecl:
				if node.Name == typ {
					return symbols[module][typ], nil
				}
			case *parser.EnumDecl:
				if node.Name == typ {
					return symbols[module][typ], nil
				}
			case *parser.InterfaceDecl:
				if node.Name == typ {
					return symbols[module][node.Name], nil
				}
			}
		}
	}
	return typ, nil
}

func splitModuleTupleType(typ string) ([]string, bool, bool) {
	if len(typ) < 4 || typ[0] != '(' || typ[len(typ)-1] != ')' {
		return nil, false, false
	}
	body := typ[1 : len(typ)-1]
	depth, start := 0, 0
	parts := []string{}
	for index, char := range body {
		switch char {
		case '(', '[', '<':
			depth++
		case ')', ']', '>':
			depth--
			if depth < 0 {
				return nil, false, false
			}
		case ',':
			if depth == 0 {
				part := strings.TrimSpace(body[start:index])
				if part == "" {
					return nil, false, false
				}
				parts = append(parts, part)
				start = index + 1
			}
		}
	}
	if depth != 0 {
		return nil, false, false
	}
	last := strings.TrimSpace(body[start:])
	singleton := len(parts) == 1 && last == ""
	if last != "" {
		parts = append(parts, last)
	}
	if len(parts) < 2 && !singleton {
		return nil, false, false
	}
	return parts, singleton, true
}

func splitModuleGenericType(typ string) (string, []string, bool) {
	open := strings.IndexByte(typ, '<')
	if open <= 0 || !strings.HasSuffix(typ, ">") {
		return "", nil, false
	}
	base := strings.TrimSpace(typ[:open])
	if base == "" {
		return "", nil, false
	}
	var arguments []string
	start, depth := open+1, 0
	for index := open + 1; index < len(typ)-1; index++ {
		switch typ[index] {
		case '<':
			depth++
		case '>':
			depth--
			if depth < 0 {
				return "", nil, false
			}
		case ',':
			if depth == 0 {
				argument := strings.TrimSpace(typ[start:index])
				if argument == "" {
					return "", nil, false
				}
				arguments = append(arguments, argument)
				start = index + 1
			}
		}
	}
	if depth != 0 {
		return "", nil, false
	}
	last := strings.TrimSpace(typ[start : len(typ)-1])
	if last == "" {
		return "", nil, false
	}
	arguments = append(arguments, last)
	return base, arguments, true
}

func rewriteBlockTypeNodes(module *loadedModule, block *parser.BlockStmt, root *loadedModule, symbols map[*loadedModule]map[string]string) []Diagnostic {
	if block == nil {
		return nil
	}
	for _, stmt := range block.Statements {
		switch node := stmt.(type) {
		case *parser.BlockStmt:
			if diagnostics := rewriteBlockTypeNodes(module, node, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
		case *parser.LetStmt:
			if node.Type != "" {
				typ, diagnostics := rewriteModuleType(module, node.Type, node.Span.File, root, symbols)
				node.Type = typ
				if len(diagnostics) != 0 {
					return diagnostics
				}
			}
			if diagnostics := rewriteExprTypeNodes(module, node.Value, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
		case *parser.ReturnStmt:
			if diagnostics := rewriteExprTypeNodes(module, node.Value, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
		case *parser.ExprStmt:
			if diagnostics := rewriteExprTypeNodes(module, node.Value, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
		case *parser.DeferStmt:
			if diagnostics := rewriteExprTypeNodes(module, node.Call, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
		case *parser.AssignStmt:
			if diagnostics := rewriteExprTypeNodes(module, node.Target, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
			if diagnostics := rewriteExprTypeNodes(module, node.Value, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
		case *parser.IfStmt:
			if diagnostics := rewriteExprTypeNodes(module, node.Condition, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
			if diagnostics := rewriteBlockTypeNodes(module, node.Then, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
			switch alternative := node.Else.(type) {
			case *parser.BlockStmt:
				if diagnostics := rewriteBlockTypeNodes(module, alternative, root, symbols); len(diagnostics) != 0 {
					return diagnostics
				}
			case *parser.IfStmt:
				if diagnostics := rewriteBlockTypeNodes(module, &parser.BlockStmt{Statements: []parser.Stmt{alternative}}, root, symbols); len(diagnostics) != 0 {
					return diagnostics
				}
			}
		case *parser.WhileStmt:
			if diagnostics := rewriteExprTypeNodes(module, node.Condition, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
			if diagnostics := rewriteBlockTypeNodes(module, node.Body, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
		case *parser.LoopStmt:
			if diagnostics := rewriteBlockTypeNodes(module, node.Body, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
		case *parser.ForRangeStmt:
			if diagnostics := rewriteExprTypeNodes(module, node.Start, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
			if diagnostics := rewriteExprTypeNodes(module, node.End, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
			if diagnostics := rewriteBlockTypeNodes(module, node.Body, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
		case *parser.ForEachStmt:
			if diagnostics := rewriteExprTypeNodes(module, node.Iterable, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
			if diagnostics := rewriteBlockTypeNodes(module, node.Body, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
		}
	}
	return nil
}

func rewriteExprTypeNodes(module *loadedModule, expr parser.Expr, root *loadedModule, symbols map[*loadedModule]map[string]string) []Diagnostic {
	if expr == nil {
		return nil
	}
	switch node := expr.(type) {
	case *parser.InterpolatedStringExpr:
		for _, segment := range node.Segments {
			if diagnostics := rewriteExprTypeNodes(module, segment.Value, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
		}
	case *parser.ArrayExpr:
		for _, element := range node.Elements {
			if diagnostics := rewriteExprTypeNodes(module, element, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
		}
	case *parser.StructLiteralExpr:
		typ, diagnostics := rewriteModuleType(module, node.Type, node.Span.File, root, symbols)
		node.Type = typ
		if len(diagnostics) != 0 {
			return diagnostics
		}
		for _, field := range node.Fields {
			if diagnostics := rewriteExprTypeNodes(module, field.Value, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
		}
	case *parser.UnaryExpr:
		return rewriteExprTypeNodes(module, node.Operand, root, symbols)
	case *parser.BinaryExpr:
		if diagnostics := rewriteExprTypeNodes(module, node.Left, root, symbols); len(diagnostics) != 0 {
			return diagnostics
		}
		return rewriteExprTypeNodes(module, node.Right, root, symbols)
	case *parser.CallExpr:
		if diagnostics := rewriteExprTypeNodes(module, node.Callee, root, symbols); len(diagnostics) != 0 {
			return diagnostics
		}
		for index, argument := range node.TypeArguments {
			rewritten, diagnostics := rewriteModuleType(module, argument, node.Span.File, root, symbols)
			if len(diagnostics) != 0 {
				return diagnostics
			}
			node.TypeArguments[index] = rewritten
		}
		for _, argument := range node.Arguments {
			if diagnostics := rewriteExprTypeNodes(module, argument, root, symbols); len(diagnostics) != 0 {
				return diagnostics
			}
		}
	case *parser.FieldExpr:
		return rewriteExprTypeNodes(module, node.Object, root, symbols)
	case *parser.IndexExpr:
		if diagnostics := rewriteExprTypeNodes(module, node.Object, root, symbols); len(diagnostics) != 0 {
			return diagnostics
		}
		return rewriteExprTypeNodes(module, node.Index, root, symbols)
	case *parser.PropagateExpr:
		return rewriteExprTypeNodes(module, node.Value, root, symbols)
	case *parser.CastExpr:
		typ, diagnostics := rewriteModuleType(module, node.Type, node.Span.File, root, symbols)
		node.Type = typ
		if len(diagnostics) != 0 {
			return diagnostics
		}
		return rewriteExprTypeNodes(module, node.Value, root, symbols)
	}
	return nil
}

func rewriteModuleBlock(module *loadedModule, function *parser.Function, root *loadedModule, functions map[*loadedModule]map[string]*parser.Function, constants map[*loadedModule]map[string]*parser.Constant, symbols map[*loadedModule]map[string]string) []Diagnostic {
	if function == nil || function.Body == nil {
		return nil
	}
	shadowed := make(map[string]bool)
	for _, parameter := range function.Parameters {
		shadowed[parameter.Name] = true
	}
	return rewriteModuleBlockBody(module, function.Body, root, functions, constants, symbols, shadowed)
}

func cloneNameSet(names map[string]bool) map[string]bool {
	copy := make(map[string]bool, len(names)+1)
	for name, present := range names {
		copy[name] = present
	}
	return copy
}

func rewriteModuleBlockBody(module *loadedModule, block *parser.BlockStmt, root *loadedModule, functions map[*loadedModule]map[string]*parser.Function, constants map[*loadedModule]map[string]*parser.Constant, symbols map[*loadedModule]map[string]string, shadowed map[string]bool) []Diagnostic {
	if block == nil {
		return nil
	}
	for _, stmt := range block.Statements {
		if diagnostics := rewriteModuleStmt(module, stmt, root, functions, constants, symbols, shadowed); len(diagnostics) != 0 {
			return diagnostics
		}
	}
	return nil
}

func rewriteModuleStmt(module *loadedModule, stmt parser.Stmt, root *loadedModule, functions map[*loadedModule]map[string]*parser.Function, constants map[*loadedModule]map[string]*parser.Constant, symbols map[*loadedModule]map[string]string, shadowed map[string]bool) []Diagnostic {
	rewrite := func(expr parser.Expr) (parser.Expr, []Diagnostic) {
		return rewriteModuleExpr(module, expr, root, functions, constants, symbols, shadowed)
	}
	switch node := stmt.(type) {
	case *parser.BlockStmt:
		return rewriteModuleBlockBody(module, node, root, functions, constants, symbols, cloneNameSet(shadowed))
	case *parser.LetStmt:
		value, diagnostics := rewrite(node.Value)
		node.Value = value
		if len(diagnostics) == 0 {
			for _, binding := range parser.BindingNames(node.Pattern) {
				shadowed[binding.Name] = true
			}
			if node.Pattern == nil && node.Name != "" {
				shadowed[node.Name] = true
			}
		}
		return diagnostics
	case *parser.ReturnStmt:
		value, diagnostics := rewrite(node.Value)
		node.Value = value
		return diagnostics
	case *parser.ExprStmt:
		value, diagnostics := rewrite(node.Value)
		node.Value = value
		return diagnostics
	case *parser.DeferStmt:
		call, diagnostics := rewrite(node.Call)
		node.Call = call
		return diagnostics
	case *parser.AssignStmt:
		target, diagnostics := rewrite(node.Target)
		node.Target = target
		if len(diagnostics) != 0 {
			return diagnostics
		}
		value, diagnostics := rewrite(node.Value)
		node.Value = value
		return diagnostics
	case *parser.IfStmt:
		condition, diagnostics := rewrite(node.Condition)
		node.Condition = condition
		if len(diagnostics) != 0 {
			return diagnostics
		}
		if diagnostics = rewriteModuleBlockBody(module, node.Then, root, functions, constants, symbols, cloneNameSet(shadowed)); len(diagnostics) != 0 {
			return diagnostics
		}
		switch alternative := node.Else.(type) {
		case *parser.BlockStmt:
			return rewriteModuleBlockBody(module, alternative, root, functions, constants, symbols, cloneNameSet(shadowed))
		case *parser.IfStmt:
			return rewriteModuleStmt(module, alternative, root, functions, constants, symbols, cloneNameSet(shadowed))
		}
	case *parser.WhileStmt:
		condition, diagnostics := rewrite(node.Condition)
		node.Condition = condition
		if len(diagnostics) != 0 {
			return diagnostics
		}
		return rewriteModuleBlockBody(module, node.Body, root, functions, constants, symbols, cloneNameSet(shadowed))
	case *parser.LoopStmt:
		return rewriteModuleBlockBody(module, node.Body, root, functions, constants, symbols, cloneNameSet(shadowed))
	case *parser.ForRangeStmt:
		start, diagnostics := rewrite(node.Start)
		node.Start = start
		if len(diagnostics) != 0 {
			return diagnostics
		}
		end, diagnostics := rewrite(node.End)
		node.End = end
		if len(diagnostics) != 0 {
			return diagnostics
		}
		loopShadowed := cloneNameSet(shadowed)
		loopShadowed[node.Name] = true
		return rewriteModuleBlockBody(module, node.Body, root, functions, constants, symbols, loopShadowed)
	case *parser.ForEachStmt:
		iterable, diagnostics := rewrite(node.Iterable)
		node.Iterable = iterable
		if len(diagnostics) != 0 {
			return diagnostics
		}
		loopShadowed := cloneNameSet(shadowed)
		loopShadowed[node.Name] = true
		return rewriteModuleBlockBody(module, node.Body, root, functions, constants, symbols, loopShadowed)
	case *parser.MatchStmt:
		value, diagnostics := rewrite(node.Value)
		node.Value = value
		if len(diagnostics) != 0 {
			return diagnostics
		}
		for i := range node.Arms {
			armShadowed := cloneNameSet(shadowed)
			if pattern, ok := node.Arms[i].Pattern.(*parser.CallExpr); ok {
				// An unqualified call in a match pattern names a variant, not a
				// function or constant. Keep that name intact during import rewriting.
				if _, unqualified := pattern.Callee.(*parser.NameExpr); !unqualified {
					callee, diagnostics := rewrite(pattern.Callee)
					pattern.Callee = callee
					if len(diagnostics) != 0 {
						return diagnostics
					}
				}
				for _, binding := range pattern.Arguments {
					if name, ok := binding.(*parser.NameExpr); ok && name.Name != "_" {
						armShadowed[name.Name] = true
					}
				}
			} else if name, ok := node.Arms[i].Pattern.(*parser.NameExpr); ok {
				// A bare match name is either an unqualified unit variant or a
				// whole-value binding. Both are pattern names, so preserve them.
				if name.Name != "_" {
					armShadowed[name.Name] = true
				}
			} else {
				pattern, diagnostics := rewrite(node.Arms[i].Pattern)
				node.Arms[i].Pattern = pattern
				if len(diagnostics) != 0 {
					return diagnostics
				}
			}
			guard, diagnostics := rewriteModuleExpr(module, node.Arms[i].Guard, root, functions, constants, symbols, armShadowed)
			node.Arms[i].Guard = guard
			if len(diagnostics) != 0 {
				return diagnostics
			}
			if diagnostics := rewriteModuleBlockBody(module, node.Arms[i].Body, root, functions, constants, symbols, armShadowed); len(diagnostics) != 0 {
				return diagnostics
			}
		}
	}
	return nil
}

func rewriteModuleExpr(module *loadedModule, expr parser.Expr, root *loadedModule, functions map[*loadedModule]map[string]*parser.Function, constants map[*loadedModule]map[string]*parser.Constant, symbols map[*loadedModule]map[string]string, shadowed map[string]bool) (parser.Expr, []Diagnostic) {
	if expr == nil {
		return nil, nil
	}
	switch node := expr.(type) {
	case *parser.RangePattern:
		start, diagnostics := rewriteModuleExpr(module, node.Start, root, functions, constants, symbols, shadowed)
		node.Start = start
		if len(diagnostics) != 0 {
			return node, diagnostics
		}
		end, diagnostics := rewriteModuleExpr(module, node.End, root, functions, constants, symbols, shadowed)
		node.End = end
		return node, diagnostics
	case *parser.InterpolatedStringExpr:
		for index := range node.Segments {
			updated, diagnostics := rewriteModuleExpr(module, node.Segments[index].Value, root, functions, constants, symbols, shadowed)
			if len(diagnostics) != 0 {
				return node, diagnostics
			}
			node.Segments[index].Value = updated
		}
		return node, nil
	case *parser.NameExpr:
		if module != root && !shadowed[node.Name] && constants[module][node.Name] != nil {
			return inlineModuleConstant(module, node.Name, constants, make(map[string]bool))
		}
	case *parser.ArrayExpr:
		for i, element := range node.Elements {
			updated, diagnostics := rewriteModuleExpr(module, element, root, functions, constants, symbols, shadowed)
			if len(diagnostics) != 0 {
				return expr, diagnostics
			}
			node.Elements[i] = updated
		}
	case *parser.UnaryExpr:
		updated, diagnostics := rewriteModuleExpr(module, node.Operand, root, functions, constants, symbols, shadowed)
		node.Operand = updated
		return node, diagnostics
	case *parser.BinaryExpr:
		left, diagnostics := rewriteModuleExpr(module, node.Left, root, functions, constants, symbols, shadowed)
		node.Left = left
		if len(diagnostics) != 0 {
			return node, diagnostics
		}
		right, diagnostics := rewriteModuleExpr(module, node.Right, root, functions, constants, symbols, shadowed)
		node.Right = right
		return node, diagnostics
	case *parser.MatchExpr:
		value, diagnostics := rewriteModuleExpr(module, node.Value, root, functions, constants, symbols, shadowed)
		node.Value = value
		if len(diagnostics) != 0 {
			return node, diagnostics
		}
		for i := range node.Arms {
			armShadowed := cloneNameSet(shadowed)
			if pattern, ok := node.Arms[i].Pattern.(*parser.CallExpr); ok {
				if _, unqualified := pattern.Callee.(*parser.NameExpr); !unqualified {
					callee, diagnostics := rewriteModuleExpr(module, pattern.Callee, root, functions, constants, symbols, shadowed)
					pattern.Callee = callee
					if len(diagnostics) != 0 {
						return node, diagnostics
					}
				}
				for _, binding := range pattern.Arguments {
					if name, ok := binding.(*parser.NameExpr); ok && name.Name != "_" {
						armShadowed[name.Name] = true
					}
				}
			} else if name, ok := node.Arms[i].Pattern.(*parser.NameExpr); ok {
				if name.Name != "_" {
					armShadowed[name.Name] = true
				}
			} else {
				pattern, diagnostics := rewriteModuleExpr(module, node.Arms[i].Pattern, root, functions, constants, symbols, shadowed)
				node.Arms[i].Pattern = pattern
				if len(diagnostics) != 0 {
					return node, diagnostics
				}
			}
			guard, diagnostics := rewriteModuleExpr(module, node.Arms[i].Guard, root, functions, constants, symbols, armShadowed)
			node.Arms[i].Guard = guard
			if len(diagnostics) != 0 {
				return node, diagnostics
			}
			armValue, diagnostics := rewriteModuleExpr(module, node.Arms[i].Value, root, functions, constants, symbols, armShadowed)
			node.Arms[i].Value = armValue
			if len(diagnostics) != 0 {
				return node, diagnostics
			}
		}
		return node, nil
	case *parser.IfExpr:
		condition, diagnostics := rewriteModuleExpr(module, node.Condition, root, functions, constants, symbols, shadowed)
		node.Condition = condition
		if len(diagnostics) != 0 {
			return node, diagnostics
		}
		for _, branch := range []*parser.BlockExpr{node.Then, node.Else} {
			if branch == nil {
				continue
			}
			branchShadowed := cloneNameSet(shadowed)
			for _, stmt := range branch.Statements {
				if diagnostics := rewriteModuleStmt(module, stmt, root, functions, constants, symbols, branchShadowed); len(diagnostics) != 0 {
					return node, diagnostics
				}
			}
			value, diagnostics := rewriteModuleExpr(module, branch.Value, root, functions, constants, symbols, branchShadowed)
			branch.Value = value
			if len(diagnostics) != 0 {
				return node, diagnostics
			}
		}
		return node, nil
	case *parser.CallExpr:
		switch callee := node.Callee.(type) {
		case *parser.NameExpr:
			if module != root {
				if constants[module][callee.Name] != nil && !shadowed[callee.Name] {
					return node, []Diagnostic{{Code: "VX-MOD013", Message: fmt.Sprintf("constant %q in module %q is not callable", callee.Name, module.path), Span: callee.Span}}
				}
				if target := symbols[module][callee.Name]; target != "" {
					callee.Name = target
				}
			}
		case *parser.FieldExpr:
			if base, ok := callee.Object.(*parser.NameExpr); ok {
				if targetModule := module.imports[base.Span.File][base.Name]; targetModule != nil && !shadowed[base.Name] {
					markModuleImportUsed(module, base.Span.File, base.Name)
					function := functions[targetModule][callee.Name]
					if function == nil {
						if constant := constants[targetModule][callee.Name]; constant != nil {
							if !constant.Public {
								return node, []Diagnostic{{Code: "VX-MOD012", Message: fmt.Sprintf("constant %q is private in module %q", callee.Name, targetModule.path), Span: callee.Span}}
							}
							return node, []Diagnostic{{Code: "VX-MOD013", Message: fmt.Sprintf("constant %q in module %q is not callable", callee.Name, targetModule.path), Span: callee.Span}}
						}
						return node, []Diagnostic{{Code: "VX-MOD011", Message: fmt.Sprintf("module %q has no function %q", targetModule.path, callee.Name), Span: callee.Span}}
					}
					if !function.Public {
						return node, []Diagnostic{{Code: "VX-MOD012", Message: fmt.Sprintf("function %q is private in module %q", callee.Name, targetModule.path), Span: callee.Span}}
					}
					calleeName := symbols[targetModule][callee.Name]
					node.Callee = &parser.NameExpr{Name: calleeName, Span: callee.Span}
				}
			}
		}
		callee, diagnostics := rewriteModuleExpr(module, node.Callee, root, functions, constants, symbols, shadowed)
		node.Callee = callee
		if len(diagnostics) != 0 {
			return node, diagnostics
		}
		for i, arg := range node.Arguments {
			updated, diagnostics := rewriteModuleExpr(module, arg, root, functions, constants, symbols, shadowed)
			if len(diagnostics) != 0 {
				return node, diagnostics
			}
			node.Arguments[i] = updated
		}
	case *parser.FieldExpr:
		if base, ok := node.Object.(*parser.NameExpr); ok {
			if targetModule := module.imports[base.Span.File][base.Name]; targetModule != nil && !shadowed[base.Name] {
				markModuleImportUsed(module, base.Span.File, base.Name)
				if constant := constants[targetModule][node.Name]; constant != nil {
					if !constant.Public {
						return expr, []Diagnostic{{Code: "VX-MOD012", Message: fmt.Sprintf("constant %q is private in module %q", node.Name, targetModule.path), Span: node.Span}}
					}
					return inlineModuleConstant(targetModule, node.Name, constants, make(map[string]bool))
				}
				if isPublic, exists := targetModule.enumPublic[node.Name]; exists {
					if !isPublic {
						return expr, []Diagnostic{{Code: "VX-MOD018", Message: fmt.Sprintf("type %q is private in module %q", node.Name, targetModule.path), Span: node.Span}}
					}
					return &parser.NameExpr{Name: symbols[targetModule][node.Name], Span: node.Span}, nil
				}
			}
			if module != root {
				if _, exists := module.enumPublic[base.Name]; exists {
					if symbol := symbols[module][base.Name]; symbol != "" {
						base.Name = symbol
					}
				}
			}
		}
		object, diagnostics := rewriteModuleExpr(module, node.Object, root, functions, constants, symbols, shadowed)
		node.Object = object
		return node, diagnostics
	case *parser.IndexExpr:
		object, diagnostics := rewriteModuleExpr(module, node.Object, root, functions, constants, symbols, shadowed)
		node.Object = object
		if len(diagnostics) != 0 {
			return node, diagnostics
		}
		index, diagnostics := rewriteModuleExpr(module, node.Index, root, functions, constants, symbols, shadowed)
		node.Index = index
		return node, diagnostics
	case *parser.PropagateExpr:
		value, diagnostics := rewriteModuleExpr(module, node.Value, root, functions, constants, symbols, shadowed)
		node.Value = value
		return node, diagnostics
	case *parser.CastExpr:
		value, diagnostics := rewriteModuleExpr(module, node.Value, root, functions, constants, symbols, shadowed)
		node.Value = value
		return node, diagnostics
	}
	return expr, nil
}

func inlineModuleConstant(module *loadedModule, name string, constants map[*loadedModule]map[string]*parser.Constant, active map[string]bool) (parser.Expr, []Diagnostic) {
	constant := constants[module][name]
	if constant == nil {
		return nil, []Diagnostic{{Code: "VX-MOD011", Message: fmt.Sprintf("module %q has no constant %q", module.path, name)}}
	}
	key := module.path + "::" + name
	if active[key] {
		return nil, []Diagnostic{{Code: "VX-MOD014", Message: fmt.Sprintf("cyclic constant dependency involving %q", name), Span: constant.Span}}
	}
	active[key] = true
	expr, diagnostics := cloneModuleConstantExpr(module, constant.Value, constants, active)
	delete(active, key)
	if len(diagnostics) != 0 {
		return nil, diagnostics
	}
	if literal, ok := expr.(*parser.LiteralExpr); ok && constant.Type != "" && isNumericConstantType(constant.Type) {
		copy := *literal
		if !hasNumericSuffix(copy.Text) {
			copy.Text += constant.Type
		}
		expr = &copy
	}
	return expr, nil
}

func cloneModuleConstantExpr(module *loadedModule, expr parser.Expr, constants map[*loadedModule]map[string]*parser.Constant, active map[string]bool) (parser.Expr, []Diagnostic) {
	switch node := expr.(type) {
	case *parser.RangePattern:
		return nil, []Diagnostic{{Code: "VX-MOD015", Message: "range patterns are not integer constant expressions", Span: expr.SourceSpan()}}
	case *parser.NameExpr:
		if constants[module][node.Name] != nil {
			return inlineModuleConstant(module, node.Name, constants, active)
		}
		copy := *node
		return &copy, nil
	case *parser.LiteralExpr:
		copy := *node
		return &copy, nil
	case *parser.UnaryExpr:
		copy := *node
		var diagnostics []Diagnostic
		copy.Operand, diagnostics = cloneModuleConstantExpr(module, node.Operand, constants, active)
		return &copy, diagnostics
	case *parser.BinaryExpr:
		copy := *node
		var diagnostics []Diagnostic
		copy.Left, diagnostics = cloneModuleConstantExpr(module, node.Left, constants, active)
		if len(diagnostics) != 0 {
			return nil, diagnostics
		}
		copy.Right, diagnostics = cloneModuleConstantExpr(module, node.Right, constants, active)
		return &copy, diagnostics
	default:
		return nil, []Diagnostic{{Code: "VX-MOD015", Message: "imported constant uses an unsupported expression", Span: expr.SourceSpan()}}
	}
}

func isNumericConstantType(name string) bool {
	switch name {
	case "int", "uint", "i8", "i16", "i32", "i64", "i128", "u8", "u16", "u32", "u64", "u128", "f32", "f64":
		return true
	default:
		return false
	}
}

func hasNumericSuffix(text string) bool {
	for _, suffix := range []string{"i8", "i16", "i32", "i64", "i128", "u8", "u16", "u32", "u64", "u128", "f32", "f64"} {
		if strings.HasSuffix(text, suffix) {
			return true
		}
	}
	return false
}

func CheckModuleFile(path string) (*source.FileSet, []Diagnostic) {
	return CheckModuleFileWithDependencies(path, nil)
}

func CheckModuleFileWithDependencies(path string, dependencyRoots map[string]string) (*source.FileSet, []Diagnostic) {
	return CheckModuleFileWithOptions(path, dependencyRoots, sema.CheckOptions{})
}

func CheckModuleFileWithOptions(path string, dependencyRoots map[string]string, options sema.CheckOptions) (*source.FileSet, []Diagnostic) {
	project, diagnostics := LoadProjectWithDependencies(path, dependencyRoots)
	if len(diagnostics) != 0 {
		return project.Files, diagnostics
	}
	_, _, diagnostics = FrontendProjectWithOptions(project, options)
	return project.Files, diagnostics
}
