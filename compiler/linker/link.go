// Package linker invokes LLVM's clang driver without a shell.
package linker

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	runtimeabi "vex/compiler/runtime"
	compilertarget "vex/compiler/target"
)

type Runner interface {
	Run(context.Context, string, ...string) error
}
type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s failed: %w\n%s", name, err, output)
	}
	return nil
}

// CompileLLVM compiles textual LLVM IR to a native executable and atomically
// replaces output only after clang completes successfully.
func CompileLLVM(ctx context.Context, runner Runner, clang string, ir []byte, output, profile string) error {
	optimization := 0
	if profile == "release" {
		optimization = 2
	} else if profile != "debug" {
		return fmt.Errorf("unknown profile %q", profile)
	}
	return CompileLLVMWithOptimization(ctx, runner, clang, ir, output, optimization)
}

// CompileLLVMWithOptimization compiles textual LLVM IR at an explicit clang
// optimization level and atomically replaces output only after clang succeeds.
func CompileLLVMWithOptimization(ctx context.Context, runner Runner, clang string, ir []byte, output string, optimization int) error {
	return CompileLLVMWithOptimizationAndSanitizer(ctx, runner, clang, ir, output, optimization, false)
}

// CompileLLVMWithOptimizationAndSanitizer optionally instruments both the
// generated module and embedded runtime with AddressSanitizer.
func CompileLLVMWithOptimizationAndSanitizer(ctx context.Context, runner Runner, clang string, ir []byte, output string, optimization int, addressSanitizer bool) error {
	if runner == nil {
		runner = ExecRunner{}
	}
	if clang == "" {
		clang = "clang"
	}
	if optimization < 0 || optimization > 3 {
		return fmt.Errorf("unknown optimization level %d", optimization)
	}
	opt := fmt.Sprintf("-O%d", optimization)
	dir := filepath.Dir(output)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	workDir, err := os.MkdirTemp(dir, ".vex-build-*")
	if err != nil {
		return fmt.Errorf("create temporary build directory: %w", err)
	}
	defer os.RemoveAll(workDir)
	irPath := filepath.Join(workDir, "module.ll")
	runtimePath := filepath.Join(workDir, "runtime.c")
	headerPath := filepath.Join(workDir, "runtime.h")
	if err := os.WriteFile(irPath, ir, 0600); err != nil {
		return fmt.Errorf("write temporary IR: %w", err)
	}
	if addressSanitizer {
		instrumentedPath := filepath.Join(workDir, "module.asan.ll")
		instrumentedIR := addAddressSanitizerAttributes(ir)
		if err := os.WriteFile(irPath, instrumentedIR, 0600); err != nil {
			return fmt.Errorf("prepare AddressSanitizer IR: %w", err)
		}
		if err := runner.Run(ctx, "opt", "-passes=asan", "-S", irPath, "-o", instrumentedPath); err != nil {
			return fmt.Errorf("instrument LLVM module with AddressSanitizer: %w", err)
		}
		irPath = instrumentedPath
	}
	if err := os.WriteFile(runtimePath, runtimeabi.Source, 0600); err != nil {
		return fmt.Errorf("write temporary runtime source: %w", err)
	}
	if err := os.WriteFile(headerPath, runtimeabi.Header, 0600); err != nil {
		return fmt.Errorf("write temporary runtime header: %w", err)
	}
	tempOutput := filepath.Join(workDir, "program")
	args := []string{"--target=" + compilertarget.LinuxX8664, "-pthread"}
	if addressSanitizer {
		args = append(args, "-fsanitize=address")
	}
	args = append(args, "-x", "ir", opt, irPath, "-x", "c", runtimePath, "-o", tempOutput)
	if err = runner.Run(ctx, clang, args...); err != nil {
		return err
	}
	if err = os.Chmod(tempOutput, 0755); err != nil {
		return fmt.Errorf("set executable permissions: %w", err)
	}
	if err = os.Rename(tempOutput, output); err != nil {
		return fmt.Errorf("install executable: %w", err)
	}
	return nil
}

// CompileLLVMObjectWithOptimization compiles textual LLVM IR to a target object
// without linking the Vex runtime or an executable. The output is installed
// atomically only after clang succeeds.
func CompileLLVMObjectWithOptimization(ctx context.Context, runner Runner, clang string, ir []byte, output string, optimization int) error {
	return CompileLLVMObjectWithOptimizationAndSanitizer(ctx, runner, clang, ir, output, optimization, false)
}

// CompileLLVMObjectWithOptimizationAndSanitizer instruments the object with
// AddressSanitizer when requested. The final executable must link its runtime.
func CompileLLVMObjectWithOptimizationAndSanitizer(ctx context.Context, runner Runner, clang string, ir []byte, output string, optimization int, addressSanitizer bool) error {
	if runner == nil {
		runner = ExecRunner{}
	}
	if clang == "" {
		clang = "clang"
	}
	if optimization < 0 || optimization > 3 {
		return fmt.Errorf("unknown optimization level %d", optimization)
	}
	dir := filepath.Dir(output)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	workDir, err := os.MkdirTemp(dir, ".vex-object-*")
	if err != nil {
		return fmt.Errorf("create temporary object directory: %w", err)
	}
	defer os.RemoveAll(workDir)
	irPath := filepath.Join(workDir, "module.ll")
	if err := os.WriteFile(irPath, ir, 0600); err != nil {
		return fmt.Errorf("write temporary IR: %w", err)
	}
	if addressSanitizer {
		instrumentedPath := filepath.Join(workDir, "module.asan.ll")
		instrumentedIR := addAddressSanitizerAttributes(ir)
		if err := os.WriteFile(irPath, instrumentedIR, 0600); err != nil {
			return fmt.Errorf("prepare AddressSanitizer IR: %w", err)
		}
		if err := runner.Run(ctx, "opt", "-passes=asan", "-S", irPath, "-o", instrumentedPath); err != nil {
			return fmt.Errorf("instrument LLVM module with AddressSanitizer: %w", err)
		}
		irPath = instrumentedPath
	}
	tempOutput := filepath.Join(workDir, "module.o")
	args := []string{"--target=" + compilertarget.LinuxX8664}
	if addressSanitizer {
		args = append(args, "-fsanitize=address")
	}
	args = append(args, "-x", "ir", fmt.Sprintf("-O%d", optimization), "-c", irPath, "-o", tempOutput)
	if err := runner.Run(ctx, clang, args...); err != nil {
		return err
	}
	if err := os.Rename(tempOutput, output); err != nil {
		return fmt.Errorf("install object file: %w", err)
	}
	return nil
}

// addAddressSanitizerAttributes asks LLVM's AddressSanitizer pass to instrument
// compiler-emitted function bodies. clang's -fsanitize flag alone only
// instruments the C runtime when the other input is already textual LLVM IR.
func addAddressSanitizerAttributes(ir []byte) []byte {
	lines := strings.Split(string(ir), "\n")
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "define ") && strings.HasSuffix(trimmed, " {") {
			open := strings.LastIndex(line, " {")
			lines[index] = line[:open] + " sanitize_address" + line[open:]
		}
	}
	return []byte(strings.Join(lines, "\n"))
}
