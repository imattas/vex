package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"vex/compiler/lexer"
	"vex/compiler/parser"
	"vex/compiler/source"
)

const (
	maxDocumentationTests       = 128
	maxDocumentationTestBytes   = 1 << 20
	documentationTestTimeout    = 30 * time.Second
	documentationTestFenceOpen  = "```vx doctest"
	documentationTestFenceClose = "```"
)

type documentationTest struct {
	name   string
	source string
}

func runDocumentationTests(root string, manifest projectManifest, dependencies map[string]string, files *source.FileSet, stdout, stderr io.Writer) int {
	tests, err := collectDocumentationTests(files)
	if err != nil {
		fmt.Fprintf(stderr, "vex doc: %v\n", err)
		return 1
	}
	if len(tests) == 0 {
		fmt.Fprintln(stdout, "no doctests found")
		return 0
	}
	if len(tests) > maxDocumentationTests {
		fmt.Fprintf(stderr, "vex doc: found %d doctests; limit is %d\n", len(tests), maxDocumentationTests)
		return 2
	}
	totalBytes := 0
	for _, test := range tests {
		totalBytes += len(test.source)
		if totalBytes > maxDocumentationTestBytes {
			fmt.Fprintf(stderr, "vex doc: doctest source exceeds %d bytes in total\n", maxDocumentationTestBytes)
			return 2
		}
	}

	doctestDependencies := make(map[string]string, len(dependencies)+1)
	for name, dependencyRoot := range dependencies {
		doctestDependencies[name] = dependencyRoot
	}
	doctestDependencies[manifest.Package.Name] = filepath.Join(root, "src")

	for _, test := range tests {
		temp, err := os.MkdirTemp("", "vex-doctest-*")
		if err != nil {
			fmt.Fprintf(stderr, "vex doc: create temporary doctest directory: %v\n", err)
			return 1
		}
		status := runOneDocumentationTest(temp, test, manifest, doctestDependencies, stdout, stderr)
		removeErr := os.RemoveAll(temp)
		if status != 0 {
			if removeErr != nil {
				fmt.Fprintf(stderr, "vex doc: remove temporary doctest directory: %v\n", removeErr)
			}
			return status
		}
		if removeErr != nil {
			fmt.Fprintf(stderr, "vex doc: remove temporary doctest directory: %v\n", removeErr)
			return 1
		}
	}
	fmt.Fprintf(stdout, "doctest result: %d passed; 0 failed\n", len(tests))
	return 0
}

func runOneDocumentationTest(temp string, test documentationTest, manifest projectManifest, dependencies map[string]string, stdout, stderr io.Writer) int {
	sourcePath := filepath.Join(temp, "doctest.vx")
	binaryPath := filepath.Join(temp, "doctest")
	if err := os.WriteFile(sourcePath, []byte(test.source), 0600); err != nil {
		fmt.Fprintf(stderr, "FAIL doctest %s: write source: %v\n", test.name, err)
		return 1
	}
	optimization := 0
	if manifest.Build.Optimization != nil {
		optimization = *manifest.Build.Optimization
	}
	opts := buildOptions{
		path: sourcePath, output: binaryPath, profile: "debug", diagnosticFormat: "text",
		optimization: optimization, dependencyRoots: dependencies,
		checkOptions: manifest.semanticCheckOptions(), useCache: false,
	}
	var buildOut, buildErr bytes.Buffer
	if code := buildFile(opts, &buildOut, &buildErr, true); code != 0 {
		fmt.Fprintf(stdout, "FAIL doctest %s (build failed)\n", test.name)
		if buildOut.Len() != 0 {
			_, _ = io.Copy(stderr, &buildOut)
		}
		if buildErr.Len() != 0 {
			_, _ = io.Copy(stderr, &buildErr)
		}
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), documentationTestTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binaryPath)
	cmd.Dir = temp
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(stdout, "FAIL doctest %s\n", test.name)
		if output.Len() != 0 {
			_, _ = io.Copy(stderr, &output)
		}
		if ctx.Err() != nil {
			fmt.Fprintf(stderr, "  execution exceeded %s\n", documentationTestTimeout)
		} else if exit, ok := err.(*exec.ExitError); ok {
			fmt.Fprintf(stderr, "  exited with status %d\n", exit.ExitCode())
		} else {
			fmt.Fprintf(stderr, "  run doctest: %v\n", err)
		}
		return 1
	}
	fmt.Fprintf(stdout, "PASS doctest %s\n", test.name)
	if output.Len() != 0 {
		_, _ = io.Copy(stdout, &output)
	}
	return 0
}

func collectDocumentationTests(files *source.FileSet) ([]documentationTest, error) {
	if files == nil {
		return nil, fmt.Errorf("missing parsed project")
	}
	var tests []documentationTest
	totalBytes := 0
	for _, file := range files.Files() {
		tokens, lexDiagnostics := lexer.Lex(file)
		parsed, parseDiagnostics := parser.Parse(tokens)
		if len(lexDiagnostics) != 0 || len(parseDiagnostics) != 0 {
			return nil, fmt.Errorf("source %s changed or failed parsing while extracting doctests", file.Name)
		}
		appendDeclaration := func(declaration parser.Decl, name string) error {
			comment := rawDocCommentBefore(file.Text, declaration.SourceSpan().Start)
			found, err := parseDocumentationTestFences(comment, parsed.Module+"."+name)
			if err != nil {
				return err
			}
			tests = append(tests, found...)
			for _, test := range found {
				totalBytes += len(test.source)
				if totalBytes > maxDocumentationTestBytes {
					return fmt.Errorf("doctest source exceeds %d bytes in total", maxDocumentationTestBytes)
				}
			}
			if len(tests) > maxDocumentationTests {
				return fmt.Errorf("found more than %d doctests", maxDocumentationTests)
			}
			return nil
		}
		for _, declaration := range parsed.Declarations {
			if name, isPublic := publicDeclarationName(declaration); isPublic {
				if err := appendDeclaration(declaration, name); err != nil {
					return nil, err
				}
			}
			if implementation, ok := declaration.(*parser.ImplDecl); ok {
				for _, method := range implementation.Methods {
					if method.Public {
						if err := appendDeclaration(method, implementation.Target+"."+method.Name); err != nil {
							return nil, err
						}
					}
				}
			}
		}
	}
	return tests, nil
}

func rawDocCommentBefore(text []byte, offset int) string {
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
		raw := bytes.TrimLeft(text[previousStart:previousEnd], " \t")
		if !bytes.HasPrefix(raw, []byte("///")) {
			break
		}
		content := raw[3:]
		if len(content) > 0 && content[0] == ' ' {
			content = content[1:]
		}
		lines = append(lines, string(content))
		lineStart = previousStart
	}
	for left, right := 0, len(lines)-1; left < right; left, right = left+1, right-1 {
		lines[left], lines[right] = lines[right], lines[left]
	}
	return strings.Join(lines, "\n")
}

func parseDocumentationTestFences(comment, owner string) ([]documentationTest, error) {
	var tests []documentationTest
	var source strings.Builder
	open := false
	for _, line := range strings.Split(comment, "\n") {
		marker := strings.TrimSpace(line)
		if !open {
			if marker == documentationTestFenceOpen {
				open = true
				source.Reset()
			}
			continue
		}
		if marker == documentationTestFenceClose {
			tests = append(tests, documentationTest{name: fmt.Sprintf("%s#%d", owner, len(tests)+1), source: source.String()})
			open = false
			continue
		}
		source.WriteString(line)
		source.WriteByte('\n')
	}
	if open {
		return nil, fmt.Errorf("unterminated %q fence for %s", documentationTestFenceOpen, owner)
	}
	return tests, nil
}
