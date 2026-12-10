package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// cleanProject removes the generated target directory for a project. It does
// not alter source files, manifests, lockfiles, or dependency checkouts.
func cleanProject(args []string, stdout, stderr io.Writer) int {
	if len(args) > 1 {
		fmt.Fprintln(stderr, "usage: vex clean [project]")
		return 2
	}
	path := "."
	if len(args) == 1 {
		path = args[0]
	}
	root, err := cleanProjectRoot(path)
	if err != nil {
		fmt.Fprintf(stderr, "vex clean: %v\n", err)
		return 2
	}
	target := filepath.Join(root, "target")
	info, err := os.Lstat(target)
	if os.IsNotExist(err) {
		fmt.Fprintf(stdout, "nothing to clean in %s\n", root)
		return 0
	}
	if err != nil {
		fmt.Fprintf(stderr, "vex clean: inspect target directory: %v\n", err)
		return 1
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		fmt.Fprintf(stderr, "vex clean: target path %s must be a directory and not a symbolic link\n", target)
		return 2
	}
	canonicalTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		fmt.Fprintf(stderr, "vex clean: resolve target directory: %v\n", err)
		return 1
	}
	if canonicalTarget != target || filepath.Dir(canonicalTarget) != root || filepath.Base(canonicalTarget) != "target" {
		fmt.Fprintf(stderr, "vex clean: target directory %s resolves outside the project\n", target)
		return 2
	}
	if err := os.RemoveAll(target); err != nil {
		fmt.Fprintf(stderr, "vex clean: remove target directory: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "cleaned %s\n", target)
	return 0
}

func cleanProjectRoot(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve project path: %w", err)
	}
	info, err := os.Lstat(absolute)
	if err != nil {
		return "", fmt.Errorf("inspect project path %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("project path %s must not be a symbolic link", path)
	}
	root := absolute
	if !info.IsDir() {
		if filepath.Base(absolute) != "vex.toml" || !info.Mode().IsRegular() {
			return "", fmt.Errorf("project path must be a directory or vex.toml manifest")
		}
		root = filepath.Dir(absolute)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolve project directory: %w", err)
	}
	if _, err := readProjectManifest(filepath.Join(root, "vex.toml")); err != nil {
		return "", fmt.Errorf("read project manifest: %w", err)
	}
	return root, nil
}
