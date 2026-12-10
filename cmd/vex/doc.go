package main

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"vex/compiler/diagnostics"
	"vex/compiler/lexer"
	"vex/compiler/parser"
	"vex/compiler/session"
	"vex/compiler/source"
)

type docModule struct {
	name  string
	items []docItem
}

type docItem struct {
	key, name, anchor string
	decl              parser.Decl
	doc               string
	typeName          bool
}

var docIdentifier = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)

func documentProject(args []string, stdout, stderr io.Writer) int {
	doctest := false
	path := ""
	for _, arg := range args {
		if arg == "--doctest" {
			if doctest {
				fmt.Fprintln(stderr, "vex doc: --doctest may be specified only once")
				return 2
			}
			doctest = true
			continue
		}
		if strings.HasPrefix(arg, "-") {
			fmt.Fprintf(stderr, "vex doc: unknown option %q\n", arg)
			return 2
		}
		if path != "" {
			fmt.Fprintln(stderr, "usage: vex doc [--doctest] [project]")
			return 2
		}
		path = arg
	}
	if path == "" {
		path = "."
	}
	if doctest && (runtime.GOOS != "linux" || runtime.GOARCH != "amd64") {
		fmt.Fprintln(stderr, "vex doc --doctest currently requires Linux x86-64 native execution")
		return 2
	}
	entry, root, err := resolveProjectSource(path)
	if err != nil {
		fmt.Fprintf(stderr, "vex doc: %v\n", err)
		return 2
	}
	if root == "" {
		fmt.Fprintln(stderr, "vex doc: a project manifest is required")
		return 2
	}
	manifest, err := readProjectManifest(filepath.Join(root, "vex.toml"))
	if err != nil {
		fmt.Fprintf(stderr, "vex doc: read project manifest: %v\n", err)
		return 2
	}
	dependencies, err := resolveProjectDependencies(root)
	if err != nil {
		fmt.Fprintf(stderr, "vex doc: resolve project dependencies: %v\n", err)
		return 2
	}
	project, loadDiagnostics := session.LoadProjectWithDependencies(entry, dependencies)
	if len(loadDiagnostics) != 0 {
		if writeErr := diagnostics.TextFiles(stderr, project.Files, loadDiagnostics); writeErr != nil {
			fmt.Fprintf(stderr, "vex doc: write diagnostics: %v\n", writeErr)
		}
		return diagnosticExit(loadDiagnostics)
	}
	_, _, checkDiagnostics := session.FrontendProjectWithOptions(project, manifest.semanticCheckOptions())
	if len(checkDiagnostics) != 0 {
		if writeErr := diagnostics.TextFiles(stderr, project.Files, checkDiagnostics); writeErr != nil {
			fmt.Fprintf(stderr, "vex doc: write diagnostics: %v\n", writeErr)
		}
		if session.HasErrors(checkDiagnostics) {
			return diagnosticExit(checkDiagnostics)
		}
	}
	content, err := renderAPIDocument(project.Files)
	if err != nil {
		fmt.Fprintf(stderr, "vex doc: render API documentation: %v\n", err)
		return 1
	}
	if doctest {
		if code := runDocumentationTests(root, manifest, dependencies, project.Files, stdout, stderr); code != 0 {
			return code
		}
	}
	outputDir, err := prepareDocumentationDirectory(root)
	if err != nil {
		fmt.Fprintf(stderr, "vex doc: %v\n", err)
		return 2
	}
	outputPath := filepath.Join(outputDir, "index.md")
	if info, statErr := os.Lstat(outputPath); statErr == nil && (!info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
		fmt.Fprintf(stderr, "vex doc: output path %s must be a regular file, not a symbolic link\n", outputPath)
		return 2
	} else if statErr != nil && !os.IsNotExist(statErr) {
		fmt.Fprintf(stderr, "vex doc: inspect output file: %v\n", statErr)
		return 1
	}
	if err := writeAtomic(outputPath, content, 0644); err != nil {
		fmt.Fprintf(stderr, "vex doc: write %s: %v\n", outputPath, err)
		return 1
	}
	fmt.Fprintf(stdout, "generated %s\n", outputPath)
	return 0
}

func prepareDocumentationDirectory(root string) (string, error) {
	target := filepath.Join(root, "target")
	if err := ensureProjectDirectory(root, target); err != nil {
		return "", fmt.Errorf("target directory: %w", err)
	}
	docDir := filepath.Join(target, "doc")
	if err := ensureProjectDirectory(target, docDir); err != nil {
		return "", fmt.Errorf("documentation directory: %w", err)
	}
	return docDir, nil
}

func ensureProjectDirectory(parent, path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		if err := os.Mkdir(path, 0755); err != nil {
			return err
		}
		info, err = os.Lstat(path)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s must be a directory and not a symbolic link", path)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	resolvedParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return err
	}
	if resolved != path || filepath.Dir(resolved) != resolvedParent {
		return fmt.Errorf("%s resolves outside its expected parent", path)
	}
	return nil
}

func renderAPIDocument(files *source.FileSet) ([]byte, error) {
	if files == nil {
		return nil, fmt.Errorf("missing parsed project")
	}
	parsedFiles := make(map[string]*parser.Program)
	for _, file := range files.Files() {
		tokens, lexDiagnostics := lexer.Lex(file)
		parsed, parseDiagnostics := parser.Parse(tokens)
		if len(lexDiagnostics) != 0 || len(parseDiagnostics) != 0 {
			return nil, fmt.Errorf("source %s changed or failed parsing during documentation generation", file.Name)
		}
		parsedFiles[file.Name] = parsed
	}
	modules := make(map[string]*docModule)
	var items []docItem
	addItem := func(declaration parser.Decl, name string, typeName bool) error {
		file, ok := files.Get(declaration.SourceSpan().File)
		if !ok {
			return fmt.Errorf("source file %s is missing from project", declaration.SourceSpan().File)
		}
		parsed := parsedFiles[file.Name]
		if parsed == nil {
			return fmt.Errorf("source file %s was not parsed", file.Name)
		}
		moduleName := parsed.Module
		module := modules[moduleName]
		if module == nil {
			module = &docModule{name: moduleName}
			modules[moduleName] = module
		}
		key := moduleName + "." + name
		item := docItem{key: key, name: name, anchor: "api-" + hex.EncodeToString([]byte(key)), decl: declaration, doc: docCommentBefore(file.Text, declaration.SourceSpan().Start), typeName: typeName}
		module.items = append(module.items, item)
		items = append(items, item)
		return nil
	}
	for _, file := range files.Files() {
		parsed := parsedFiles[file.Name]
		for _, declaration := range parsed.Declarations {
			name, isPublic := publicDeclarationName(declaration)
			if isPublic {
				typeName := false
				switch declaration.(type) {
				case *parser.StructDecl, *parser.EnumDecl, *parser.InterfaceDecl, *parser.TypeAlias:
					typeName = true
				}
				if err := addItem(declaration, name, typeName); err != nil {
					return nil, err
				}
			}
			if implementation, ok := declaration.(*parser.ImplDecl); ok {
				for _, method := range implementation.Methods {
					if method.Public {
						if err := addItem(method, implementation.Target+"."+method.Name, false); err != nil {
							return nil, err
						}
					}
				}
			}
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].key < items[j].key })
	anchors := make(map[string][]string)
	for _, item := range items {
		if item.typeName {
			anchors[item.name] = append(anchors[item.name], item.anchor)
		}
	}
	moduleKeys := make([]string, 0, len(modules))
	for name := range modules {
		moduleKeys = append(moduleKeys, name)
	}
	sort.Strings(moduleKeys)
	var out strings.Builder
	out.WriteString("# API documentation\n")
	for _, moduleName := range moduleKeys {
		module := modules[moduleName]
		sort.Slice(module.items, func(i, j int) bool { return module.items[i].key < module.items[j].key })
		fmt.Fprintf(&out, "\n## Module `%s`\n", moduleName)
		for _, item := range module.items {
			fmt.Fprintf(&out, "\n<a id=\"%s\"></a>\n", item.anchor)
			fmt.Fprintf(&out, "### `%s`\n", item.key)
			if item.doc != "" {
				out.WriteString("\n")
				out.WriteString(item.doc)
				out.WriteString("\n")
			}
			out.WriteString("\n")
			out.WriteString(renderDocDeclaration(item.decl, anchors, files))
			out.WriteString("\n")
		}
	}
	return []byte(out.String()), nil
}

func publicDeclarationName(declaration parser.Decl) (string, bool) {
	switch node := declaration.(type) {
	case *parser.Function:
		return node.Name, node.Public
	case *parser.Constant:
		return node.Name, node.Public
	case *parser.TypeAlias:
		return node.Name, node.Public
	case *parser.StructDecl:
		return node.Name, node.Public
	case *parser.EnumDecl:
		return node.Name, node.Public
	case *parser.InterfaceDecl:
		return node.Name, node.Public
	}
	return "", false
}

func docCommentBefore(text []byte, offset int) string {
	if offset < 0 || offset > len(text) {
		return ""
	}
	lineStart := bytes.LastIndexByte(text[:offset], '\n') + 1
	var lines []string
	for lineStart > 0 {
		previousEnd := lineStart - 1
		if previousEnd > 0 && text[previousEnd-1] == '\r' {
			previousEnd--
		}
		previousStart := bytes.LastIndexByte(text[:previousEnd], '\n') + 1
		line := strings.TrimSpace(string(text[previousStart:previousEnd]))
		if !strings.HasPrefix(line, "///") {
			break
		}
		content := strings.TrimSpace(strings.TrimPrefix(line, "///"))
		lines = append(lines, content)
		lineStart = previousStart
	}
	for left, right := 0, len(lines)-1; left < right; left, right = left+1, right-1 {
		lines[left], lines[right] = lines[right], lines[left]
	}
	return strings.Join(lines, "\n")
}

func renderDocDeclaration(declaration parser.Decl, anchors map[string][]string, files *source.FileSet) string {
	linkType := func(name string) string { return linkedDocType(name, anchors) }
	switch node := declaration.(type) {
	case *parser.Function:
		var params []string
		for _, parameter := range node.Parameters {
			params = append(params, parameter.Name+": "+linkType(parameter.Type))
		}
		result := node.Result
		if result == "" {
			result = "void"
		}
		return "`fn " + node.Name + "`(" + strings.Join(params, ", ") + ") -> " + linkType(result)
	case *parser.Constant:
		return "`const " + node.Name + "`: " + linkType(node.Type)
	case *parser.TypeAlias:
		return "`type " + node.Name + " =` " + linkType(node.Target)
	case *parser.StructDecl:
		var out strings.Builder
		out.WriteString("`struct " + node.Name + "`\n")
		for _, field := range node.Fields {
			if field.Public {
				fmt.Fprintf(&out, "\n- `%s`: %s", field.Name, linkType(field.Type))
				if comment := docCommentForSpan(files, field.Span); comment != "" {
					out.WriteString("\n\n  " + strings.ReplaceAll(comment, "\n", "\n  "))
				}
			}
		}
		return out.String()
	case *parser.EnumDecl:
		var out strings.Builder
		out.WriteString("`enum " + node.Name + "`\n")
		for _, variant := range node.Variants {
			var fields []string
			for _, field := range variant.Fields {
				if field.Name == "" {
					fields = append(fields, linkType(field.Type))
				} else {
					fields = append(fields, field.Name+": "+linkType(field.Type))
				}
			}
			line := "\n- `" + variant.Name + "`"
			if len(fields) != 0 {
				line += "(" + strings.Join(fields, ", ") + ")"
			}
			out.WriteString(line)
			if comment := docCommentForSpan(files, variant.Span); comment != "" {
				out.WriteString(" — " + strings.ReplaceAll(comment, "\n", " "))
			}
			out.WriteString("\n")
		}
		return out.String()
	case *parser.InterfaceDecl:
		var out strings.Builder
		out.WriteString("`interface " + node.Name + "`\n")
		for _, method := range node.Methods {
			var params []string
			for _, parameter := range method.Parameters {
				params = append(params, parameter.Name+": "+linkType(parameter.Type))
			}
			result := method.Result
			if result == "" {
				result = "void"
			}
			fmt.Fprintf(&out, "\n- `fn %s`(%s) -> %s", method.Name, strings.Join(params, ", "), linkType(result))
			if comment := docCommentForSpan(files, method.Span); comment != "" {
				out.WriteString("\n\n  " + strings.ReplaceAll(comment, "\n", "\n  "))
			}
			out.WriteString("\n")
		}
		return out.String()
	default:
		return ""
	}
}

func docCommentForSpan(files *source.FileSet, span source.Span) string {
	if file, ok := files.Get(span.File); ok {
		return docCommentBefore(file.Text, span.Start)
	}
	return ""
}

func linkedDocType(typ string, anchors map[string][]string) string {
	var out strings.Builder
	last := 0
	for _, match := range docIdentifier.FindAllStringIndex(typ, -1) {
		out.WriteString(typ[last:match[0]])
		name := typ[match[0]:match[1]]
		if targets := anchors[name]; len(targets) == 1 {
			out.WriteString("[" + name + "](#" + targets[0] + ")")
		} else {
			out.WriteString(name)
		}
		last = match[1]
	}
	out.WriteString(typ[last:])
	return out.String()
}
