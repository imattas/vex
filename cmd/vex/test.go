package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const maxProjectTests = 2048
const maxCapturedTestOutput = 1 << 20

// testProject discovers tests/<name>.vx programs, builds each as an isolated
// executable, and considers a zero exit status a pass. Tests can use panic or
// return a nonzero status from main to report failure.
func testProject(root, filter string, stdout, stderr io.Writer) int {
	return testProjectWithTimeout(root, filter, 0, stdout, stderr)
}

func testProjectWithTimeout(root, filter string, timeout time.Duration, stdout, stderr io.Writer) int {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		fmt.Fprintln(stderr, "native tests are currently supported on Linux x86-64; run the compiler inside WSL on Windows")
		return 2
	}
	testsDir := filepath.Join(root, "tests")
	paths, err := discoverProjectTests(root, testsDir)
	if err != nil {
		fmt.Fprintf(stderr, "vex test: %v\n", err)
		return 2
	}
	selected := paths[:0]
	for _, path := range paths {
		rel, _ := filepath.Rel(root, path)
		name := filepath.ToSlash(rel)
		if filter == "" || strings.Contains(name, filter) {
			selected = append(selected, path)
		}
	}
	if len(selected) == 0 {
		if filter != "" {
			fmt.Fprintf(stderr, "vex test: no tests match %q\n", filter)
		} else {
			fmt.Fprintf(stderr, "vex test: no .vx tests found in %s\n", testsDir)
		}
		return 1
	}
	manifest, err := readProjectManifest(filepath.Join(root, "vex.toml"))
	if err != nil {
		fmt.Fprintf(stderr, "vex test: read project manifest: %v\n", err)
		return 2
	}
	dependencies, err := resolveProjectDependencies(root)
	if err != nil {
		fmt.Fprintf(stderr, "vex test: resolve dependencies: %v\n", err)
		return 2
	}
	// Let tests import the package's own library modules with the same
	// package/module path used for local dependencies. src/main.vx remains the
	// executable entry point and is not importable as a submodule.
	dependencies[manifest.Package.Name] = filepath.Join(root, "src")
	if err := syncProjectLock(root, false); err != nil {
		fmt.Fprintf(stderr, "vex test: resolve project lockfile: %v\n", err)
		return 2
	}
	temp, err := os.MkdirTemp("", "vex-test-*")
	if err != nil {
		fmt.Fprintf(stderr, "vex test: create temporary directory: %v\n", err)
		return 2
	}
	defer os.RemoveAll(temp)

	failures := 0
	for index, path := range selected {
		rel, _ := filepath.Rel(root, path)
		name := filepath.ToSlash(rel)
		binary := filepath.Join(temp, fmt.Sprintf("test-%04d", index))
		optimization := -1
		if manifest.Build.Optimization != nil {
			optimization = *manifest.Build.Optimization
		}
		opts := buildOptions{
			path: path, output: binary, profile: "debug", diagnosticFormat: "text",
			projectRoot: root, optimization: optimization,
			dependencyRoots: dependencies, locked: true, useCache: false,
			checkOptions: manifest.semanticCheckOptions(),
		}
		var buildOut, buildErr bytes.Buffer
		if code := buildFile(opts, &buildOut, &buildErr, true); code != 0 {
			failures++
			fmt.Fprintf(stdout, "FAIL %s (build failed)\n", name)
			if buildOut.Len() != 0 {
				_, _ = io.Copy(stderr, &buildOut)
			}
			if buildErr.Len() != 0 {
				_, _ = io.Copy(stderr, &buildErr)
			}
			continue
		}
		output, err, timedOut, truncated := runTestBinary(binary, timeout)
		if truncated {
			fmt.Fprintf(stderr, "  output truncated after %d bytes\n", maxCapturedTestOutput)
		}
		if err != nil || truncated {
			failures++
			if timedOut {
				fmt.Fprintf(stdout, "FAIL %s (timed out after %s)\n", name, timeout)
				fmt.Fprintf(stderr, "  test exceeded its %s timeout\n", timeout)
			} else {
				fmt.Fprintf(stdout, "FAIL %s\n", name)
			}
			if len(output) != 0 {
				_, _ = stderr.Write(output)
			}
			if exit, ok := err.(*exec.ExitError); ok {
				if !timedOut {
					fmt.Fprintf(stderr, "  exited with status %d\n", exit.ExitCode())
				}
			} else if truncated && err == nil {
				fmt.Fprintln(stderr, "  test exceeded its output capture limit")
			} else if !timedOut {
				fmt.Fprintf(stderr, "  run test executable: %v\n", err)
			}
			continue
		}
		fmt.Fprintf(stdout, "PASS %s\n", name)
	}
	fmt.Fprintf(stdout, "test result: %d passed; %d failed\n", len(selected)-failures, failures)
	if failures != 0 {
		return 1
	}
	return 0
}

func runTestBinary(binary string, timeout time.Duration) ([]byte, error, bool, bool) {
	ctx := context.Background()
	cancel := func() {}
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()
	cmd := exec.CommandContext(ctx, binary)
	configureTestProcess(cmd)
	output := &limitedOutput{limit: maxCapturedTestOutput}
	cmd.Stdout, cmd.Stderr = output, output
	cmd.Cancel = func() error {
		if cmd.ProcessState != nil {
			return os.ErrProcessDone
		}
		return terminateTestProcess(cmd)
	}
	err := cmd.Run()
	return output.Bytes(), err, ctx.Err() == context.DeadlineExceeded, output.Truncated()
}

// limitedOutput keeps only a bounded prefix but reports every byte as written
// so os/exec continues draining the child pipe instead of blocking the child.
type limitedOutput struct {
	data      []byte
	limit     int
	truncated bool
}

func (w *limitedOutput) Write(data []byte) (int, error) {
	remaining := w.limit - len(w.data)
	if remaining > 0 {
		if remaining > len(data) {
			remaining = len(data)
		}
		w.data = append(w.data, data[:remaining]...)
	}
	if remaining < len(data) {
		w.truncated = true
	}
	return len(data), nil
}

func (w *limitedOutput) Bytes() []byte { return w.data }

func (w *limitedOutput) Truncated() bool { return w.truncated }

func discoverProjectTests(root, testsDir string) ([]string, error) {
	info, err := os.Lstat(testsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("inspect tests directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("tests path must be a directory, not a symbolic link")
	}
	var paths []string
	err = filepath.WalkDir(testsDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path != testsDir && entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("test tree contains symbolic link %s", path)
		}
		if entry.IsDir() {
			return nil
		}
		if filepath.Ext(entry.Name()) != ".vx" {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("test source %s is not a regular file", path)
		}
		canonical, err := filepath.EvalSymlinks(path)
		if err != nil || canonical != path {
			return fmt.Errorf("test source %s traverses a symbolic link", path)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("test source %s is outside project root", path)
		}
		paths = append(paths, path)
		if len(paths) > maxProjectTests {
			return fmt.Errorf("project has more than %d test sources", maxProjectTests)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("discover project tests: %w", err)
	}
	return paths, nil // WalkDir visits entries in lexical order.
}

func testRuntimeSuite(args []string, stdout, stderr io.Writer) int {
	filter, timeout, err := parseTestArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "vex test: %v\nusage: vex test [filter] [--timeout duration]\n", err)
		return 2
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		fmt.Fprintln(stderr, "vex test is currently supported on Linux x86-64; run the compiler inside WSL on Windows")
		return 2
	}
	if _, err := os.Lstat(filepath.Join(".", "vex.toml")); err == nil {
		_, root, resolveErr := resolveProjectSource(".")
		if resolveErr != nil {
			fmt.Fprintf(stderr, "vex test: %v\n", resolveErr)
			return 2
		}
		return testProjectWithTimeout(root, filter, timeout, stdout, stderr)
	} else if !os.IsNotExist(err) {
		fmt.Fprintf(stderr, "vex test: inspect project manifest: %v\n", err)
		return 2
	}
	root, err := findRuntimeTestRoot(".")
	if err != nil {
		fmt.Fprintf(stderr, "vex test: %v\n", err)
		return 2
	}
	executable, err := os.Executable()
	if err != nil {
		fmt.Fprintf(stderr, "vex test: locate compiler executable: %v\n", err)
		return 2
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		fmt.Fprintf(stderr, "vex test: resolve compiler executable: %v\n", err)
		return 2
	}
	argsForScript := []string{filepath.Join(root, "tests", "runtime", "smoke-linux.sh"), executable}
	if filter != "" {
		argsForScript = append(argsForScript, filter)
	}
	command, commandArgs := "bash", argsForScript
	if timeout > 0 {
		command = "timeout"
		commandArgs = append([]string{"--kill-after=1s", gnuTimeoutValue(timeout), "bash"}, argsForScript...)
	}
	cmd := exec.Command(command, commandArgs...)
	cmd.Dir = root
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			if exit.ExitCode() == 124 || exit.ExitCode() == 137 {
				fmt.Fprintf(stderr, "vex test: runtime suite exceeded its %s timeout\n", timeout)
				return 1
			}
			return exit.ExitCode()
		}
		fmt.Fprintf(stderr, "vex test: run test harness: %v\n", err)
		return 1
	}
	return 0
}

func gnuTimeoutValue(timeout time.Duration) string {
	return strconv.FormatFloat(timeout.Seconds(), 'f', -1, 64) + "s"
}

func parseTestArgs(args []string) (string, time.Duration, error) {
	var filter string
	var timeout time.Duration
	for index := 0; index < len(args); index++ {
		arg := args[index]
		var raw string
		switch {
		case arg == "--timeout":
			index++
			if index == len(args) {
				return "", 0, fmt.Errorf("--timeout requires a duration")
			}
			raw = args[index]
		case strings.HasPrefix(arg, "--timeout="):
			raw = strings.TrimPrefix(arg, "--timeout=")
		case strings.HasPrefix(arg, "-"):
			return "", 0, fmt.Errorf("unknown test option %q", arg)
		default:
			if filter != "" || arg == "" {
				return "", 0, fmt.Errorf("expected at most one non-empty test filter")
			}
			filter = arg
			continue
		}
		if timeout != 0 {
			return "", 0, fmt.Errorf("--timeout may be specified only once")
		}
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed <= 0 || parsed > 24*time.Hour {
			return "", 0, fmt.Errorf("timeout must be a positive duration no greater than 24h")
		}
		timeout = parsed
	}
	return filter, timeout, nil
}

func findRuntimeTestRoot(start string) (string, error) {
	current, err := filepath.Abs(start)
	if err != nil {
		return "", fmt.Errorf("resolve working directory: %w", err)
	}
	for {
		if info, err := os.Stat(filepath.Join(current, "go.mod")); err == nil && info.Mode().IsRegular() {
			if info, err := os.Stat(filepath.Join(current, "tests", "runtime", "smoke-linux.sh")); err == nil && info.Mode().IsRegular() {
				return current, nil
			}
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	return "", fmt.Errorf("repository runtime test suite was not found from %s", start)
}
