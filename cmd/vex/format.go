package main

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	vexformat "vex/compiler/format"
	"vex/compiler/source"
)

func formatFiles(args []string, stdout, stderr io.Writer) int {
	checkOnly := false
	var paths []string
	for _, arg := range args {
		if arg == "--check" {
			if checkOnly {
				fmt.Fprintln(stderr, "vex fmt: --check specified more than once")
				return 2
			}
			checkOnly = true
			continue
		}
		if strings.HasPrefix(arg, "-") {
			fmt.Fprintf(stderr, "vex fmt: unknown option %q\n", arg)
			return 2
		}
		paths = append(paths, arg)
	}
	if len(paths) == 0 {
		paths = []string{"."}
	}
	files, err := collectVexFiles(paths)
	if err != nil {
		fmt.Fprintf(stderr, "vex fmt: %v\n", err)
		return 2
	}
	changed := false
	formattedCount := 0
	failed := false
	for _, path := range files {
		original, err := os.ReadFile(path)
		if err != nil {
			fmt.Fprintf(stderr, "vex fmt: %s: %v\n", path, err)
			failed = true
			continue
		}
		formatted, diagnostics := vexformat.Format(source.New(path, original))
		if len(diagnostics) != 0 {
			file := source.New(path, original)
			for _, diagnostic := range diagnostics {
				line, column := file.LineColumn(diagnostic.Span.Start)
				fmt.Fprintf(stderr, "%s:%d:%d: error[%s]: %s\n", path, line, column, diagnostic.Code, diagnostic.Message)
			}
			failed = true
			continue
		}
		if string(original) == string(formatted) {
			continue
		}
		changed = true
		formattedCount++
		if checkOnly {
			fmt.Fprintf(stdout, "would format %s\n", path)
			continue
		}
		if err := os.WriteFile(path, formatted, 0644); err != nil {
			fmt.Fprintf(stderr, "vex fmt: %s: %v\n", path, err)
			failed = true
		}
	}
	if failed {
		return 1
	}
	if checkOnly && changed {
		return 1
	}
	if !checkOnly {
		fmt.Fprintf(stdout, "formatted %d Vex file(s)\n", formattedCount)
	}
	return 0
}

func collectVexFiles(paths []string) ([]string, error) {
	var files []string
	seen := make(map[string]bool)
	add := func(path string) {
		if !seen[path] {
			seen[path] = true
			files = append(files, path)
		}
	}
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("refusing symlink path %q", path)
		}
		if !info.IsDir() {
			if filepath.Ext(path) != ".vx" {
				return nil, fmt.Errorf("expected a .vx file or directory, got %q", path)
			}
			add(path)
			continue
		}
		err = filepath.WalkDir(path, func(current string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() && current != path && (entry.Name() == ".git" || entry.Name() == "target" || entry.Name() == "vendor" || entry.Name() == ".vex") {
				return filepath.SkipDir
			}
			if entry.Type()&os.ModeSymlink != 0 {
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if !entry.IsDir() && filepath.Ext(current) == ".vx" {
				add(current)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(files)
	return files, nil
}
