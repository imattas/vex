package mir

import (
	goparser "go/parser"
	"go/token"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestPackageDoesNotDependOnFrontendOrBackend(t *testing.T) {
	_, currentFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate MIR package source directory")
	}
	directory := filepath.Dir(currentFile)
	files, err := filepath.Glob(filepath.Join(directory, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	forbidden := []string{"vex/compiler/parser", "vex/compiler/sema", "vex/compiler/codegen", "vex/compiler/linker"}
	for _, file := range files {
		parsed, err := goparser.ParseFile(token.NewFileSet(), file, nil, goparser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse imports in %s: %v", file, err)
		}
		for _, imported := range parsed.Imports {
			path, err := strconv.Unquote(imported.Path.Value)
			if err != nil {
				t.Fatalf("decode import in %s: %v", file, err)
			}
			for _, dependency := range forbidden {
				if path == dependency || strings.HasPrefix(path, dependency+"/") {
					t.Errorf("MIR package imports forbidden layer %q from %s", path, filepath.Base(file))
				}
			}
		}
	}
}
