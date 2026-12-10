package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

func nativeCacheDirectory(opts buildOptions) string {
	if opts.projectRoot != "" {
		return filepath.Join(opts.projectRoot, "target", "cache")
	}
	return filepath.Join("target", "cache")
}

func nativeToolchainCacheIdentity(addressSanitizer bool) (string, error) {
	clangPath, err := exec.LookPath("clang")
	if err != nil {
		return "", fmt.Errorf("locate clang for cache identity: %w", err)
	}
	clangPath, err = filepath.Abs(clangPath)
	if err != nil {
		return "", err
	}
	clangPath, err = filepath.EvalSymlinks(clangPath)
	if err != nil {
		return "", fmt.Errorf("resolve clang for cache identity: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	clangVersion, err := exec.CommandContext(ctx, clangPath, "--version").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("read clang version for cache identity: %w", err)
	}
	clangDigest, err := hashExecutable(clangPath)
	if err != nil {
		return "", fmt.Errorf("hash clang for cache identity: %w", err)
	}
	resourceDirOutput, err := exec.CommandContext(ctx, clangPath, "-print-resource-dir").Output()
	if err != nil {
		return "", fmt.Errorf("resolve clang resource directory for cache identity: %w", err)
	}
	linkerPathOutput, err := exec.CommandContext(ctx, clangPath, "-print-prog-name=ld").Output()
	if err != nil {
		return "", fmt.Errorf("resolve linker for cache identity: %w", err)
	}
	linkerName := strings.TrimSpace(string(linkerPathOutput))
	if linkerName == "" {
		return "", fmt.Errorf("clang returned an empty linker name")
	}
	linkerPath := linkerName
	if !filepath.IsAbs(linkerPath) {
		linkerPath, err = exec.LookPath(linkerPath)
		if err != nil {
			return "", fmt.Errorf("locate linker %q for cache identity: %w", linkerName, err)
		}
	}
	linkerPath, err = filepath.Abs(linkerPath)
	if err != nil {
		return "", err
	}
	linkerPath, err = filepath.EvalSymlinks(linkerPath)
	if err != nil {
		return "", fmt.Errorf("resolve linker for cache identity: %w", err)
	}
	linkerVersion, err := exec.CommandContext(ctx, linkerPath, "--version").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("read linker version for cache identity: %w", err)
	}
	linkerDigest, err := hashExecutable(linkerPath)
	if err != nil {
		return "", fmt.Errorf("hash linker for cache identity: %w", err)
	}
	optPath, optVersion, optDigest := "", "", ""
	if addressSanitizer {
		optPath, err = exec.LookPath("opt")
		if err != nil {
			return "", fmt.Errorf("locate opt for AddressSanitizer cache identity: %w", err)
		}
		optPath, err = filepath.Abs(optPath)
		if err != nil {
			return "", err
		}
		optPath, err = filepath.EvalSymlinks(optPath)
		if err != nil {
			return "", fmt.Errorf("resolve opt for cache identity: %w", err)
		}
		versionOutput, versionErr := exec.CommandContext(ctx, optPath, "--version").CombinedOutput()
		if versionErr != nil {
			return "", fmt.Errorf("read opt version for cache identity: %w", versionErr)
		}
		optVersion = strings.TrimSpace(string(versionOutput))
		optDigest, err = hashExecutable(optPath)
		if err != nil {
			return "", fmt.Errorf("hash opt for cache identity: %w", err)
		}
	}
	environment := os.Environ()
	sort.Strings(environment)
	envHash := sha256.New()
	for _, value := range environment {
		_, _ = io.WriteString(envHash, fmt.Sprintf("%d:%s", len(value), value))
	}
	return fmt.Sprintf("vex=%s\ntarget=%s\nhost=%s/%s\nclang-path=%s\nclang-version=%s\nclang-sha256=%s\nclang-resource-dir=%s\nlinker-path=%s\nlinker-version=%s\nlinker-sha256=%s\nopt-path=%s\nopt-version=%s\nopt-sha256=%s\nenv-sha256=%s",
		version, supportedTarget, runtime.GOOS, runtime.GOARCH, clangPath, strings.TrimSpace(string(clangVersion)), clangDigest,
		strings.TrimSpace(string(resourceDirOutput)), linkerPath, strings.TrimSpace(string(linkerVersion)), linkerDigest,
		optPath, optVersion, optDigest,
		hex.EncodeToString(envHash.Sum(nil))), nil
}

func hashExecutable(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
