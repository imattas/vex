package linker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type countingRunner struct {
	calls int
}

func (r *countingRunner) Run(_ context.Context, _ string, args ...string) error {
	r.calls++
	for i, arg := range args {
		if arg == "-o" && i+1 < len(args) {
			return os.WriteFile(args[i+1], []byte("cached executable"), 0700)
		}
	}
	return os.ErrInvalid
}

func TestCachedCompileReusesOnlyMatchingVerifiedArtifact(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "target", "cache")
	runner := &countingRunner{}
	firstOutput := filepath.Join(root, "first", "app")
	hit, err := CompileLLVMWithOptimizationCached(context.Background(), runner, "clang", []byte("ir"), firstOutput, 2, cacheDir, "clang-test-identity")
	if err != nil || hit || runner.calls != 1 {
		t.Fatalf("initial compile hit=%v calls=%d err=%v", hit, runner.calls, err)
	}
	secondOutput := filepath.Join(root, "second", "app")
	hit, err = CompileLLVMWithOptimizationCached(context.Background(), runner, "clang", []byte("ir"), secondOutput, 2, cacheDir, "clang-test-identity")
	if err != nil || !hit || runner.calls != 1 {
		t.Fatalf("cache reuse hit=%v calls=%d err=%v", hit, runner.calls, err)
	}
	if contents, err := os.ReadFile(secondOutput); err != nil || string(contents) != "cached executable" {
		t.Fatalf("cached output=%q err=%v", contents, err)
	}
	for _, change := range []struct {
		ir       []byte
		level    int
		identity string
	}{
		{ir: []byte("changed ir"), level: 2, identity: "clang-test-identity"},
		{ir: []byte("ir"), level: 1, identity: "clang-test-identity"},
		{ir: []byte("ir"), level: 2, identity: "different-clang"},
	} {
		hit, err = CompileLLVMWithOptimizationCached(context.Background(), runner, "clang", change.ir, filepath.Join(root, "variant", "app"), change.level, cacheDir, change.identity)
		if err != nil || hit {
			t.Fatalf("changed cache inputs hit=%v err=%v", hit, err)
		}
	}
	if runner.calls != 4 {
		t.Fatalf("cache invalidation calls=%d, want 4", runner.calls)
	}
}

type sanitizerCountingRunner struct {
	calls      int
	clangCalls int
	optCalls   int
	args       []string
}

func (r *sanitizerCountingRunner) Run(_ context.Context, name string, args ...string) error {
	r.calls++
	if name == "clang" {
		r.clangCalls++
	} else if name == "opt" {
		r.optCalls++
	}
	r.args = append([]string(nil), args...)
	for i, arg := range args {
		if arg == "-o" && i+1 < len(args) {
			return os.WriteFile(args[i+1], []byte("cached executable"), 0700)
		}
	}
	return os.ErrInvalid
}

func TestSanitizerModeUsesDistinctCacheAndCompilerFlags(t *testing.T) {
	root := t.TempDir()
	cache := filepath.Join(root, "cache")
	runner := &sanitizerCountingRunner{}
	plain, err := CompileLLVMWithOptimizationCachedAndSanitizer(context.Background(), runner, "clang", []byte("ir"), filepath.Join(root, "plain"), 0, cache, "toolchain", false)
	if err != nil || plain || strings.Contains(strings.Join(runner.args, " "), "-fsanitize=address") {
		t.Fatalf("plain build result hit=%v args=%v err=%v", plain, runner.args, err)
	}
	sanitized, err := CompileLLVMWithOptimizationCachedAndSanitizer(context.Background(), runner, "clang", []byte("ir"), filepath.Join(root, "asan"), 0, cache, "toolchain", true)
	if err != nil || sanitized || !strings.Contains(strings.Join(runner.args, " "), "-fsanitize=address") {
		t.Fatalf("sanitized build result hit=%v args=%v err=%v", sanitized, runner.args, err)
	}
	if hit, err := CompileLLVMWithOptimizationCachedAndSanitizer(context.Background(), runner, "clang", []byte("ir"), filepath.Join(root, "asan2"), 0, cache, "toolchain", true); err != nil || !hit {
		t.Fatalf("sanitized artifact was not reused: hit=%v err=%v", hit, err)
	}
	if hit, err := CompileLLVMWithOptimizationCachedAndSanitizer(context.Background(), runner, "clang", []byte("ir"), filepath.Join(root, "plain2"), 0, cache, "toolchain", false); err != nil || !hit {
		t.Fatalf("plain artifact was not kept separate: hit=%v err=%v", hit, err)
	}
	if runner.clangCalls != 2 || runner.optCalls != 1 {
		t.Fatalf("cache invoked clang %d times and opt %d times; want two clang calls and one sanitizer instrumentation pass", runner.clangCalls, runner.optCalls)
	}
}

func TestCorruptCacheEntryRebuildsInsteadOfLoading(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "cache")
	runner := &countingRunner{}
	key := buildCacheKey([]byte("ir"), 0, "identity")
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, key+".vexc"), []byte("corrupt"), 0644); err != nil {
		t.Fatal(err)
	}
	hit, err := CompileLLVMWithOptimizationCached(context.Background(), runner, "clang", []byte("ir"), filepath.Join(root, "app"), 0, cacheDir, "identity")
	if err != nil || hit || runner.calls != 1 {
		t.Fatalf("corrupt entry result hit=%v calls=%d err=%v", hit, runner.calls, err)
	}
	hit, err = CompileLLVMWithOptimizationCached(context.Background(), runner, "clang", []byte("ir"), filepath.Join(root, "app2"), 0, cacheDir, "identity")
	if err != nil || !hit || runner.calls != 1 {
		t.Fatalf("repaired entry result hit=%v calls=%d err=%v", hit, runner.calls, err)
	}
}

func TestCacheSymlinkFallsBackToUncachedBuild(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	cacheDir := filepath.Join(root, "cache")
	if err := os.Symlink(outside, cacheDir); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	runner := &countingRunner{}
	hit, err := CompileLLVMWithOptimizationCached(context.Background(), runner, "clang", []byte("ir"), filepath.Join(root, "app"), 0, cacheDir, "identity")
	if err != nil || hit || runner.calls != 1 {
		t.Fatalf("symlinked cache fallback hit=%v calls=%d err=%v", hit, runner.calls, err)
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("cache wrote through symlink: entries=%v err=%v", entries, err)
	}
}
