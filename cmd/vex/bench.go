package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"vex/internal/bench"
)

func benchProject(args []string, stdout, stderr io.Writer) int {
	root, source := ".", "examples/sum.vx"
	if _, err := os.Lstat(filepath.Join(root, "vex.toml")); err == nil {
		entry, projectRoot, resolveErr := resolveProjectSource(root)
		if resolveErr != nil {
			fmt.Fprintf(stderr, "vex bench: %v\n", resolveErr)
			return 2
		}
		root, source = projectRoot, entry
	} else if !os.IsNotExist(err) {
		fmt.Fprintf(stderr, "vex bench: inspect project manifest: %v\n", err)
		return 2
	}
	executable, err := os.Executable()
	if err != nil {
		fmt.Fprintf(stderr, "vex bench: locate compiler executable: %v\n", err)
		return 1
	}
	if err := bench.Run(args, bench.Defaults{Vex: executable, Source: source, Root: root}, stdout); err != nil {
		fmt.Fprintf(stderr, "vex bench: %v\n", err)
		return 2
	}
	return 0
}
