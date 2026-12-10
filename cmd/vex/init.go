package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const manifestTemplate = "[package]\nname = %q\nversion = \"0.1.0\"\nedition = \"2026\"\n"

const starterSource = "module main\nimport \"std/io\"\n\nfn main() {\n    io.println(\"Hello, Vex!\")\n}\n"

func initProject(args []string, stdout, stderr io.Writer) int {
	if len(args) > 1 {
		fmt.Fprintln(stderr, "usage: vex init [name]")
		return 2
	}
	target := "."
	if len(args) == 1 {
		target = args[0]
	}
	base := filepath.Base(filepath.Clean(target))
	if base == "." || base == string(filepath.Separator) {
		absolute, err := filepath.Abs(target)
		if err != nil {
			fmt.Fprintf(stderr, "vex init: resolve project directory: %v\n", err)
			return 1
		}
		base = filepath.Base(absolute)
	}
	packageName := packageSlug(base)
	if packageName == "" {
		fmt.Fprintf(stderr, "vex init: cannot derive a package name from %q\n", target)
		return 2
	}
	manifest := filepath.Join(target, "vex.toml")
	mainFile := filepath.Join(target, "src", "main.vx")
	for _, path := range []string{manifest, mainFile} {
		if _, err := os.Lstat(path); err == nil {
			fmt.Fprintf(stderr, "vex init: refusing to overwrite %s\n", path)
			return 1
		} else if !os.IsNotExist(err) {
			fmt.Fprintf(stderr, "vex init: inspect %s: %v\n", path, err)
			return 1
		}
	}
	if err := os.MkdirAll(target, 0755); err != nil {
		fmt.Fprintf(stderr, "vex init: create project directory: %v\n", err)
		return 1
	}
	srcDir := filepath.Join(target, "src")
	createdSrc := false
	if err := os.Mkdir(srcDir, 0755); err != nil {
		if !os.IsExist(err) {
			fmt.Fprintf(stderr, "vex init: create source directory: %v\n", err)
			return 1
		}
		info, statErr := os.Lstat(srcDir)
		if statErr != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			fmt.Fprintf(stderr, "vex init: source path %s must be a directory\n", srcDir)
			return 1
		}
	} else {
		createdSrc = true
	}
	if err := createExclusive(manifest, []byte(fmt.Sprintf(manifestTemplate, packageName))); err != nil {
		if createdSrc {
			_ = os.Remove(srcDir)
		}
		fmt.Fprintf(stderr, "vex init: create manifest: %v\n", err)
		return 1
	}
	if err := createExclusive(mainFile, []byte(starterSource)); err != nil {
		_ = os.Remove(manifest)
		if createdSrc {
			_ = os.Remove(srcDir)
		}
		fmt.Fprintf(stderr, "vex init: create starter source: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "created Vex project %s\n", target)
	return 0
}

func createExclusive(path string, content []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

func packageSlug(base string) string {
	base = strings.ToLower(base)
	var b strings.Builder
	separator := false
	for _, r := range base {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			separator = false
		} else if b.Len() > 0 && !separator {
			b.WriteByte('-')
			separator = true
		}
	}
	return strings.Trim(b.String(), "-")
}
