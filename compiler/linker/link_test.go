package linker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type fakeRunner struct {
	args []string
	fail bool
}

func (r *fakeRunner) Run(_ context.Context, _ string, args ...string) error {
	r.args = append([]string(nil), args...)
	if r.fail {
		return os.ErrInvalid
	}
	for i, arg := range args {
		if arg == "-o" && i+1 < len(args) {
			return os.WriteFile(args[i+1], []byte("native image"), 0700)
		}
	}
	return os.ErrInvalid
}

func TestCompileLLVMUsesArgumentVectorAndInstallsAtomically(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "app")
	r := &fakeRunner{}
	if err := CompileLLVM(context.Background(), r, "clang", []byte("source ir"), out, "release"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "native image" {
		t.Fatalf("output=%q", got)
	}
	joined := strings.Join(r.args, " ")
	if !strings.Contains(joined, "--target=x86_64-unknown-linux-gnu") || !strings.Contains(joined, "-x ir -O2 ") || !strings.Contains(joined, "-x c ") || !strings.Contains(joined, ".c -o ") || !strings.Contains(joined, "-pthread") || strings.Contains(joined, "source ir") {
		t.Fatalf("unexpected argv: %#v", r.args)
	}
}

func TestCompileLLVMLeavesExistingOutputOnFailure(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "app")
	if err := os.WriteFile(out, []byte("previous"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CompileLLVM(context.Background(), &fakeRunner{fail: true}, "clang", []byte("ir"), out, "debug"); err == nil {
		t.Fatal("expected linker failure")
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "previous" {
		t.Fatalf("existing output changed: %q", got)
	}
}

func TestCompileLLVMWithOptimizationValidatesAndUsesLevel(t *testing.T) {
	dir := t.TempDir()
	runner := &fakeRunner{}
	if err := CompileLLVMWithOptimization(context.Background(), runner, "clang", []byte("ir"), filepath.Join(dir, "app"), 3); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(runner.args, " "), "-O3") {
		t.Fatalf("argv does not use requested optimization: %#v", runner.args)
	}
	if err := CompileLLVMWithOptimization(context.Background(), runner, "clang", []byte("ir"), filepath.Join(dir, "bad"), 4); err == nil {
		t.Fatal("expected out-of-range optimization level to fail")
	}
}

func TestCompileLLVMAddressSanitizerInstrumentsExecutableAndRuntime(t *testing.T) {
	runner := &fakeRunner{}
	output := filepath.Join(t.TempDir(), "asan-app")
	if err := CompileLLVMWithOptimizationAndSanitizer(context.Background(), runner, "clang", []byte("ir"), output, 0, true); err != nil {
		t.Fatal(err)
	}
	arguments := strings.Join(runner.args, " ")
	if strings.Count(arguments, "-fsanitize=address") != 1 || !strings.Contains(arguments, "-x ir") || !strings.Contains(arguments, "-x c") {
		t.Fatalf("ASan executable compilation did not instrument LLVM IR and embedded runtime: %#v", runner.args)
	}
}

func TestCompileLLVMObjectAddressSanitizerAddsInstrumentation(t *testing.T) {
	runner := &fakeRunner{}
	output := filepath.Join(t.TempDir(), "asan-module.o")
	if err := CompileLLVMObjectWithOptimizationAndSanitizer(context.Background(), runner, "clang", []byte("ir"), output, 0, true); err != nil {
		t.Fatal(err)
	}
	arguments := strings.Join(runner.args, " ")
	if !strings.Contains(arguments, "-fsanitize=address") || !strings.Contains(arguments, "-c") {
		t.Fatalf("ASan object compilation missing instrumentation or compile-only flag: %#v", runner.args)
	}
}

func TestAddressSanitizerDetectsGeneratedLLVMStackBufferOverflow(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("AddressSanitizer execution is verified on Linux x86-64")
	}
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang is unavailable")
	}
	if _, err := exec.LookPath("opt"); err != nil {
		t.Skip("LLVM opt is required for the AddressSanitizer integration test")
	}
	ir := []byte(`source_filename = "asan-negative.ll"
target triple = "x86_64-unknown-linux-gnu"

define i32 @main() {
entry:
  %buffer = alloca [1 x i8], align 1
  %past_end = getelementptr inbounds [1 x i8], ptr %buffer, i64 0, i64 1
  store i8 42, ptr %past_end, align 1
  ret i32 0
}
`)
	executable := filepath.Join(t.TempDir(), "asan-negative")
	if err := CompileLLVMWithOptimizationAndSanitizer(context.Background(), ExecRunner{}, clang, ir, executable, 0, true); err != nil {
		t.Fatalf("compile ASan negative fixture: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	output, runErr := exec.CommandContext(ctx, executable).CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(runErr, &exit) || exit.ExitCode() == 0 || !strings.Contains(string(output), "AddressSanitizer: stack-buffer-overflow") {
		t.Fatalf("ASan did not diagnose generated LLVM stack overflow: err=%v output=%q", runErr, output)
	}
}

func TestCompileLLVMObjectUsesCompileOnlyAndInstallsAtomically(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "module.o")
	runner := &fakeRunner{}
	if err := CompileLLVMObjectWithOptimization(context.Background(), runner, "clang", []byte("source ir"), out, 2); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(out)
	if err != nil || string(contents) != "native image" {
		t.Fatalf("object output=%q err=%v", contents, err)
	}
	arguments := strings.Join(runner.args, " ")
	if !strings.Contains(arguments, "--target=x86_64-unknown-linux-gnu") || !strings.Contains(arguments, "-x ir -O2 -c ") || !strings.Contains(arguments, ".ll -o ") || strings.Contains(arguments, ".c") || strings.Contains(arguments, "source ir") {
		t.Fatalf("object compilation used unexpected arguments: %#v", runner.args)
	}
}

func TestCompileLLVMObjectLeavesExistingOutputOnFailure(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "module.o")
	if err := os.WriteFile(out, []byte("previous"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CompileLLVMObjectWithOptimization(context.Background(), &fakeRunner{fail: true}, "clang", []byte("ir"), out, 0); err == nil {
		t.Fatal("expected object compilation failure")
	}
	contents, err := os.ReadFile(out)
	if err != nil || string(contents) != "previous" {
		t.Fatalf("existing output changed: %q err=%v", contents, err)
	}
}
