package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"vex/compiler/diagnostics"
	"vex/compiler/linker"
	"vex/compiler/sema"
	"vex/compiler/session"
	"vex/compiler/source"
	compilertarget "vex/compiler/target"
)

type buildOptions struct {
	path, output, profile, target, emit, diagnosticFormat, projectRoot string
	optimization                                                       int // -1 means use the profile's default optimization level.
	dependencyRoots                                                    map[string]string
	checkOptions                                                       sema.CheckOptions
	locked, warningsAsErrors                                           bool
	sanitizeAddress                                                    bool
	gcStress                                                           bool
	useCache                                                           bool
}

const supportedTarget = compilertarget.LinuxX8664

func build(args []string, stdout, stderr io.Writer) int {
	opts, _, err := parseBuildArgs(args, false)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if opts.emit == "" && (runtime.GOOS != "linux" || runtime.GOARCH != "amd64") {
		fmt.Fprintln(stderr, "native build is currently supported on Linux x86-64; run the compiler inside WSL on Windows")
		return 2
	}
	if opts.sanitizeAddress && (runtime.GOOS != "linux" || runtime.GOARCH != "amd64") {
		fmt.Fprintln(stderr, "--sanitize currently requires a Linux x86-64 host with an AddressSanitizer runtime")
		return 2
	}
	status := buildFile(opts, stdout, stderr, false)
	return status
}

func runProgram(args []string, stdout, stderr io.Writer) int {
	opts, programArgs, err := parseBuildArgs(args, true)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if opts.emit != "" {
		fmt.Fprintln(stderr, "run does not accept --emit")
		return 2
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		fmt.Fprintln(stderr, "native run is currently supported on Linux x86-64; run the compiler inside WSL on Windows")
		return 2
	}
	if opts.sanitizeAddress && (runtime.GOOS != "linux" || runtime.GOARCH != "amd64") {
		fmt.Fprintln(stderr, "--sanitize currently requires a Linux x86-64 host with an AddressSanitizer runtime")
		return 2
	}
	if code := buildFile(opts, stdout, stderr, true); code != 0 {
		return code
	}
	programPath, err := filepath.Abs(filepath.Clean(outputPath(opts)))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	cmd := exec.Command(programPath, programArgs...)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.Stdin = os.Stdin
	if opts.gcStress {
		cmd.Env = overrideEnvironment(os.Environ(), "VEX_GC_STRESS", "1")
	}
	if err := cmd.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return exit.ExitCode()
		}
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func overrideEnvironment(environment []string, name, value string) []string {
	out := make([]string, 0, len(environment)+1)
	for _, entry := range environment {
		key, _, ok := strings.Cut(entry, "=")
		if ok && key == name {
			continue
		}
		out = append(out, entry)
	}
	return append(out, name+"="+value)
}

func buildFile(opts buildOptions, stdout, stderr io.Writer, quiet bool) int {
	if opts.projectRoot != "" {
		if err := syncProjectLock(opts.projectRoot, opts.locked); err != nil {
			fmt.Fprintf(stderr, "vex: resolve project lockfile: %v\n", err)
			return 2
		}
		// The default executable is installed by the linker through a
		// path-based temporary-file and rename sequence. Refuse symlinks in
		// every generated output directory before handing it that path.
		if opts.emit == "" && opts.output == "" {
			outputDir := filepath.Dir(outputPath(opts))
			if err := ensureDefaultBuildOutputDirectory(opts.projectRoot, outputDir); err != nil {
				fmt.Fprintf(stderr, "vex: prepare build output directory: %v\n", err)
				return 2
			}
		}
	}
	if opts.emit == "mir" {
		files, module, diags := session.LowerModuleFileWithOptions(opts.path, opts.dependencyRoots, opts.checkOptions)
		if len(diags) > 0 {
			renderDiagnosticsFiles(files, diags, opts.diagnosticFormat, stdout, stderr)
			if session.HasErrors(diags) {
				return diagnosticExit(diags)
			}
			if opts.warningsAsErrors {
				return 1
			}
		}
		encoded, err := json.MarshalIndent(struct {
			Format        string `json:"format"`
			FormatVersion int    `json:"formatVersion"`
			Module        any    `json:"module"`
		}{Format: "vex-mir", FormatVersion: 1, Module: module}, "", "  ")
		if err != nil {
			fmt.Fprintf(stderr, "vex: encode MIR: %v\n", err)
			return 2
		}
		encoded = append(encoded, '\n')
		path := opts.output
		if path == "" {
			path = outputPath(opts) + ".mir.json"
		}
		if err := writeAtomic(path, encoded, 0644); err != nil {
			fmt.Fprintf(stderr, "vex: %v\n", err)
			return 2
		}
		if !quiet {
			fmt.Fprintf(stdout, "emitted %s\n", path)
		}
		return 0
	}
	if opts.emit == "ast" {
		files, program, diags := session.ParseRootModuleFile(opts.path, opts.dependencyRoots)
		if len(diags) > 0 {
			renderDiagnosticsFiles(files, diags, opts.diagnosticFormat, stdout, stderr)
			if session.HasErrors(diags) {
				return diagnosticExit(diags)
			}
			if opts.warningsAsErrors {
				return 1
			}
		}
		encoded, err := json.MarshalIndent(struct {
			Format        string `json:"format"`
			FormatVersion int    `json:"formatVersion"`
			Module        any    `json:"module"`
		}{Format: "vex-ast", FormatVersion: 1, Module: program}, "", "  ")
		if err != nil {
			fmt.Fprintf(stderr, "vex: encode AST: %v\n", err)
			return 2
		}
		encoded = append(encoded, '\n')
		path := opts.output
		if path == "" {
			path = outputPath(opts) + ".ast.json"
		}
		if err := writeAtomic(path, encoded, 0644); err != nil {
			fmt.Fprintf(stderr, "vex: %v\n", err)
			return 2
		}
		if !quiet {
			fmt.Fprintf(stdout, "emitted %s\n", path)
		}
		return 0
	}
	files, ir, diags := session.CompileModuleFileWithOptions(opts.path, opts.dependencyRoots, opts.checkOptions)
	if len(diags) > 0 {
		renderDiagnosticsFiles(files, diags, opts.diagnosticFormat, stdout, stderr)
		if session.HasErrors(diags) {
			return diagnosticExit(diags)
		}
		if opts.warningsAsErrors {
			return 1
		}
	}
	if opts.emit == "llvm-ir" {
		path := opts.output
		if path == "" {
			path = outputPath(opts) + ".ll"
		}
		if err := writeAtomic(path, ir, 0644); err != nil {
			fmt.Fprintf(stderr, "vex: %v\n", err)
			return 2
		}
		if !quiet {
			fmt.Fprintf(stdout, "emitted %s\n", path)
		}
		return 0
	}
	if opts.emit == "obj" {
		optimization := opts.optimization
		if optimization < 0 {
			optimization = 0
			if opts.profile == "release" {
				optimization = 2
			}
		}
		path := opts.output
		if path == "" {
			path = outputPath(opts) + ".o"
		}
		if err := linker.CompileLLVMObjectWithOptimizationAndSanitizer(context.Background(), linker.ExecRunner{}, "clang", ir, path, optimization, opts.sanitizeAddress); err != nil {
			renderDiagnosticsFiles(files, []session.Diagnostic{{Code: "VX-B001", Message: err.Error()}}, opts.diagnosticFormat, stdout, stderr)
			return 1
		}
		if !quiet {
			fmt.Fprintf(stdout, "emitted %s\n", path)
		}
		return 0
	}
	output := outputPath(opts)
	optimization := opts.optimization
	if optimization < 0 {
		optimization = 0
		if opts.profile == "release" {
			optimization = 2
		}
	}
	var linkErr error
	cacheHit := false
	if opts.useCache {
		identity, identityErr := nativeToolchainCacheIdentity(opts.sanitizeAddress)
		if identityErr == nil {
			cacheHit, linkErr = linker.CompileLLVMWithOptimizationCachedAndSanitizer(context.Background(), linker.ExecRunner{}, "clang", ir, output, optimization, nativeCacheDirectory(opts), identity, opts.sanitizeAddress)
		} else {
			linkErr = linker.CompileLLVMWithOptimizationAndSanitizer(context.Background(), linker.ExecRunner{}, "clang", ir, output, optimization, opts.sanitizeAddress)
		}
	} else {
		linkErr = linker.CompileLLVMWithOptimizationAndSanitizer(context.Background(), linker.ExecRunner{}, "clang", ir, output, optimization, opts.sanitizeAddress)
	}
	if linkErr != nil {
		renderDiagnosticsFiles(files, []session.Diagnostic{{Code: "VX-B001", Message: linkErr.Error()}}, opts.diagnosticFormat, stdout, stderr)
		return 1
	}
	if !quiet {
		if cacheHit {
			fmt.Fprintf(stdout, "reused cached build %s\n", output)
		} else {
			fmt.Fprintf(stdout, "built %s\n", output)
		}
	}
	return 0
}

func renderDiagnosticsFiles(files *source.FileSet, items []session.Diagnostic, format string, stdout, stderr io.Writer) {
	if format == "json" {
		if err := diagnostics.JSONFiles(stdout, files, items); err != nil {
			fmt.Fprintln(stderr, err)
		}
		return
	}
	if err := diagnostics.TextFiles(stderr, files, items); err != nil {
		fmt.Fprintln(stderr, err)
	}
}

func outputPath(opts buildOptions) string {
	if opts.output != "" {
		return opts.output
	}
	target := opts.target
	if target == "" {
		target = supportedTarget
	}
	if opts.projectRoot != "" {
		name := strings.TrimSuffix(filepath.Base(opts.path), filepath.Ext(opts.path))
		return filepath.Join(opts.projectRoot, "target", target, profileOutputDirectory(opts), name)
	}
	name := strings.TrimSuffix(filepath.Base(opts.path), filepath.Ext(opts.path))
	return filepath.Join("target", target, profileOutputDirectory(opts), name)
}

func ensureDefaultBuildOutputDirectory(projectRoot, outputDir string) error {
	root, err := filepath.Abs(filepath.Clean(projectRoot))
	if err != nil {
		return fmt.Errorf("resolve project root: %w", err)
	}
	dir, err := filepath.Abs(filepath.Clean(outputDir))
	if err != nil {
		return fmt.Errorf("resolve output directory: %w", err)
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("output directory %s is not beneath project root %s", dir, root)
	}
	parent := root
	for _, component := range strings.Split(rel, string(filepath.Separator)) {
		if component == "" || component == "." || component == ".." {
			return fmt.Errorf("invalid output directory component in %s", dir)
		}
		current := filepath.Join(parent, component)
		if err := ensureProjectDirectory(parent, current); err != nil {
			return fmt.Errorf("%s: %w", current, err)
		}
		parent = current
	}
	return nil
}

func profileOutputDirectory(opts buildOptions) string {
	if opts.sanitizeAddress {
		return opts.profile + "-asan"
	}
	return opts.profile
}

func parseBuildArgs(args []string, allowSeparator bool) (buildOptions, []string, error) {
	opts := buildOptions{profile: "debug", target: supportedTarget, diagnosticFormat: "text", optimization: -1, useCache: true}
	var programArgs []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" && allowSeparator {
			programArgs = append(programArgs, args[i+1:]...)
			break
		}
		key, value, hasValue := strings.Cut(arg, "=")
		if strings.HasPrefix(arg, "--") {
			switch key {
			case "--locked":
				if hasValue {
					return opts, nil, fmt.Errorf("%s does not take a value", key)
				}
				opts.locked = true
			case "--warnings-as-errors":
				if hasValue {
					return opts, nil, fmt.Errorf("%s does not take a value", key)
				}
				opts.warningsAsErrors = true
			case "--no-cache":
				if hasValue {
					return opts, nil, fmt.Errorf("%s does not take a value", key)
				}
				opts.useCache = false
			case "--sanitize":
				if hasValue {
					return opts, nil, fmt.Errorf("%s does not take a value", key)
				}
				opts.sanitizeAddress = true
			case "--gc-stress":
				if !allowSeparator {
					return opts, nil, fmt.Errorf("--gc-stress is only available with run")
				}
				if hasValue {
					return opts, nil, fmt.Errorf("%s does not take a value", key)
				}
				opts.gcStress = true
			case "--out", "--profile", "--target", "--emit", "--diagnostic-format":
				if !hasValue {
					i++
					if i >= len(args) {
						return opts, nil, fmt.Errorf("%s requires a value", key)
					}
					value = args[i]
				}
				switch key {
				case "--out":
					opts.output = value
				case "--profile":
					opts.profile = value
				case "--target":
					opts.target = value
				case "--emit":
					opts.emit = value
				case "--diagnostic-format":
					opts.diagnosticFormat = value
				}
			default:
				return opts, nil, fmt.Errorf("unknown option %q", arg)
			}
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return opts, nil, fmt.Errorf("unknown option %q", arg)
		}
		if opts.path != "" {
			return opts, nil, fmt.Errorf("one source file is supported at this stage")
		}
		opts.path = arg
	}
	if opts.path == "" {
		opts.path = "."
	}
	if opts.profile != "debug" && opts.profile != "release" {
		return opts, nil, fmt.Errorf("invalid profile %q", opts.profile)
	}
	if opts.sanitizeAddress && opts.profile != "debug" {
		return opts, nil, fmt.Errorf("--sanitize requires --profile=debug")
	}
	if opts.gcStress && opts.profile != "debug" {
		return opts, nil, fmt.Errorf("--gc-stress requires --profile=debug")
	}
	if opts.target != supportedTarget {
		return opts, nil, fmt.Errorf("unsupported target %q (only %s is supported)", opts.target, supportedTarget)
	}
	if opts.emit != "" && opts.emit != "llvm-ir" && opts.emit != "mir" && opts.emit != "ast" && opts.emit != "obj" {
		return opts, nil, fmt.Errorf("unsupported emit format %q", opts.emit)
	}
	if opts.sanitizeAddress && opts.emit != "" && opts.emit != "obj" {
		return opts, nil, fmt.Errorf("--sanitize is only supported for linked builds and --emit=obj")
	}
	if opts.diagnosticFormat != "text" && opts.diagnosticFormat != "json" {
		return opts, nil, fmt.Errorf("invalid diagnostic format %q", opts.diagnosticFormat)
	}
	resolved, projectRoot, err := resolveProjectSource(opts.path)
	if err != nil {
		return opts, nil, fmt.Errorf("resolve project source: %w", err)
	}
	opts.path = resolved
	opts.projectRoot = projectRoot
	if projectRoot != "" {
		manifest, err := readProjectManifest(filepath.Join(projectRoot, "vex.toml"))
		if err != nil {
			return opts, nil, fmt.Errorf("read project manifest: %w", err)
		}
		if manifest.Build.Optimization != nil {
			opts.optimization = *manifest.Build.Optimization
		}
		opts.checkOptions = manifest.semanticCheckOptions()
		opts.dependencyRoots, err = resolveProjectDependencies(projectRoot)
		if err != nil {
			return opts, nil, fmt.Errorf("resolve project dependencies: %w", err)
		}
	} else if opts.locked {
		return opts, nil, fmt.Errorf("--locked requires a project manifest")
	}
	return opts, programArgs, nil
}

func renderDiagnostics(file *source.File, items []session.Diagnostic, format string, stdout, stderr io.Writer) {
	if format == "json" {
		if err := diagnostics.JSON(stdout, file, items); err != nil {
			fmt.Fprintln(stderr, err)
		}
		return
	}
	if err := diagnostics.Text(stderr, file, items); err != nil {
		fmt.Fprintln(stderr, err)
	}
}
func diagnosticExit(items []session.Diagnostic) int {
	if !session.HasErrors(items) {
		return 0
	}
	for _, d := range items {
		if strings.HasPrefix(d.Code, "VX-ICE") {
			return 3
		}
	}
	return 1
}
func writeAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	f, err := os.CreateTemp(dir, ".vex-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary output: %w", err)
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err = f.Write(data); err != nil {
		f.Close()
		return fmt.Errorf("write temporary output: %w", err)
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Chmod(tmp, mode); err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		return fmt.Errorf("install output: %w", err)
	}
	return nil
}
