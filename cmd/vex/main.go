// Command vex is the Vex compiler and toolchain entry point.
package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"vex/compiler/diagnostics"
	"vex/compiler/session"
)

const version = "0.0.1-dev"

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	switch args[0] {
	case "init":
		return initProject(args[1:], stdout, stderr)
	case "version":
		if len(args) != 1 {
			fmt.Fprintln(stderr, "vex version takes no arguments")
			return 2
		}
		fmt.Fprintf(stdout, "vex %s\nhost: %s/%s\nsupported target: %s\n", version, runtime.GOOS, runtime.GOARCH, supportedTarget)
		return 0
	case "env":
		if len(args) != 1 {
			fmt.Fprintln(stderr, "vex env takes no arguments")
			return 2
		}
		fmt.Fprintf(stdout, "VEX_VERSION=%s\nGO=%s\nHOST=%s/%s\nTARGET=%s\n", version, runtime.Version(), runtime.GOOS, runtime.GOARCH, supportedTarget)
		for _, tool := range []struct{ name, key string }{
			{"clang", "CLANG"}, {"llvm-config", "LLVM_CONFIG"}, {"ld.lld", "LLD"}, {"opt", "OPT"},
		} {
			if path, err := exec.LookPath(tool.name); err == nil {
				fmt.Fprintf(stdout, "%s=%s\n", tool.key, path)
			} else {
				fmt.Fprintf(stdout, "%s=not found\n", tool.key)
			}
		}
		return 0
	case "check":
		return check(args[1:], stdout, stderr)
	case "lint":
		return lint(args[1:], stdout, stderr)
	case "build":
		return build(args[1:], stdout, stderr)
	case "run":
		return runProgram(args[1:], stdout, stderr)
	case "update":
		return updateProject(args[1:], stdout, stderr)
	case "add":
		return addDependency(args[1:], stdout, stderr)
	case "remove":
		return removeDependency(args[1:], stdout, stderr)
	case "clean":
		return cleanProject(args[1:], stdout, stderr)
	case "doc":
		return documentProject(args[1:], stdout, stderr)
	case "bench":
		return benchProject(args[1:], stdout, stderr)
	case "fmt":
		return formatFiles(args[1:], stdout, stderr)
	case "test":
		return testRuntimeSuite(args[1:], stdout, stderr)
	case "lsp":
		if len(args) != 1 {
			fmt.Fprintln(stderr, "vex lsp takes no arguments")
			return 2
		}
		if err := runLanguageServer(os.Stdin, stdout); err != nil {
			fmt.Fprintf(stderr, "vex lsp: %v\n", err)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n", args[0])
		usage(stderr)
		return 2
	}
}

func check(args []string, stdout, stderr io.Writer) int {
	return checkCommand(args, stdout, stderr, false)
}

func lint(args []string, stdout, stderr io.Writer) int {
	return checkCommand(args, stdout, stderr, true)
}

func checkCommand(args []string, stdout, stderr io.Writer, lintMode bool) int {
	command := "check"
	if lintMode {
		command = "lint"
	}
	format := "text"
	locked := false
	warningsAsErrors := false
	path := ""
	for _, arg := range args {
		if arg == "--locked" {
			locked = true
			continue
		}
		if arg == "--warnings-as-errors" {
			warningsAsErrors = true
			continue
		}
		if strings.HasPrefix(arg, "--diagnostic-format=") {
			format = strings.TrimPrefix(arg, "--diagnostic-format=")
			continue
		}
		if strings.HasPrefix(arg, "-") {
			fmt.Fprintf(stderr, "unknown %s option %q\n", command, arg)
			return 2
		}
		if path != "" {
			fmt.Fprintf(stderr, "vex %s accepts one source file at this stage\n", command)
			return 2
		}
		path = arg
	}
	if path == "" {
		path = "."
	}
	if format != "text" && format != "json" {
		fmt.Fprintf(stderr, "unknown diagnostic format %q\n", format)
		return 2
	}
	resolved, projectRoot, err := resolveProjectSource(path)
	if err != nil {
		fmt.Fprintf(stderr, "vex %s: %v\n", command, err)
		return 2
	}
	var dependencyRoots map[string]string
	var checkOptions = projectManifest{}.semanticCheckOptions()
	checkOptions.WarnUnusedLocals = lintMode
	if projectRoot != "" {
		manifest, manifestErr := readProjectManifest(filepath.Join(projectRoot, "vex.toml"))
		if manifestErr != nil {
			fmt.Fprintf(stderr, "vex %s: read project manifest: %v\n", command, manifestErr)
			return 2
		}
		checkOptions = manifest.semanticCheckOptions()
		checkOptions.WarnUnusedLocals = lintMode
		dependencyRoots, err = resolveProjectDependencies(projectRoot)
		if err != nil {
			fmt.Fprintf(stderr, "vex %s: resolve project dependencies: %v\n", command, err)
			return 2
		}
		if locked {
			if err := syncProjectLock(projectRoot, true); err != nil {
				fmt.Fprintf(stderr, "vex %s: %v\n", command, err)
				return 2
			}
		}
	} else if locked {
		fmt.Fprintf(stderr, "vex %s: --locked requires a project manifest\n", command)
		return 2
	}
	files, diags := session.CheckModuleFileWithOptions(resolved, dependencyRoots, checkOptions)
	if len(diags) > 0 {
		if format == "json" {
			if err := diagnostics.JSONFiles(stdout, files, diags); err != nil {
				fmt.Fprintln(stderr, err)
				return 3
			}
		} else {
			if err := diagnostics.TextFiles(stderr, files, diags); err != nil {
				fmt.Fprintln(stderr, err)
				return 3
			}
		}
		if session.HasErrors(diags) {
			return 1
		}
		if warningsAsErrors {
			return 1
		}
	}
	verb := "checked"
	if lintMode {
		verb = "linted"
	}
	fmt.Fprintf(stdout, "%s %s\n", verb, resolved)
	return 0
}

func updateProject(args []string, stdout, stderr io.Writer) int {
	if len(args) > 1 {
		fmt.Fprintln(stderr, "usage: vex update [project]")
		return 2
	}
	path := "."
	if len(args) == 1 {
		path = args[0]
	}
	_, root, err := resolveProjectSource(path)
	if err != nil {
		fmt.Fprintf(stderr, "vex update: %v\n", err)
		return 2
	}
	if root == "" {
		fmt.Fprintln(stderr, "vex update: a project manifest is required")
		return 2
	}
	if err := syncProjectLock(root, false); err != nil {
		fmt.Fprintf(stderr, "vex update: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "updated %s\n", filepath.Join(root, "vex.lock"))
	return 0
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: vex <init|version|env|check|lint|build|run|test|bench|fmt|doc|add|remove|update|clean|lsp> [arguments]")
	fmt.Fprintf(w, "build/run options: --target=%s --profile=debug|release --sanitize --warnings-as-errors --diagnostic-format=text|json\n", supportedTarget)
	fmt.Fprintln(w, "run-only debug option: --gc-stress")
}
