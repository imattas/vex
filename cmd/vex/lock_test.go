package main

import (
	"bytes"
	"crypto/sha256"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func TestProjectLockTracksLocalDependencyGraphAndChecksums(t *testing.T) {
	root, dependency := makeLockFixture(t)
	var out, errout bytes.Buffer
	if code := run([]string{"update", root}, &out, &errout); code != 0 {
		t.Fatalf("update status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}
	lockPath := filepath.Join(root, "vex.lock")
	original, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"root_name = \"app\"", "root_version = \"1.0.0\"", "name = \"helper\"", "source = \"path\"", "path = \"../helper\"", "checksum = \"sha256:"} {
		if !strings.Contains(string(original), expected) {
			t.Fatalf("lockfile missing %q:\n%s", expected, original)
		}
	}
	if err := syncProjectLock(root, true); err != nil {
		t.Fatalf("fresh lockfile rejected in locked mode: %v", err)
	}
	out.Reset()
	errout.Reset()
	if code := run([]string{"check", "--locked", root}, &out, &errout); code != 0 {
		t.Fatalf("locked check status=%d stdout=%q stderr=%q", code, out.String(), errout.String())
	}

	source := filepath.Join(dependency, "src", "math", "math.vx")
	if err := os.WriteFile(source, []byte("module math\npub fn answer() -> i32 { return 43 }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := syncProjectLock(root, true); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("locked mode error = %v, want stale lockfile error", err)
	}
	out.Reset()
	errout.Reset()
	if code := run([]string{"check", "--locked", root}, &out, &errout); code != 2 || !strings.Contains(errout.String(), "does not match") {
		t.Fatalf("stale locked check status=%d stderr=%q", code, errout.String())
	}
	unchanged, err := os.ReadFile(lockPath)
	if err != nil || !bytes.Equal(unchanged, original) {
		t.Fatalf("locked mode changed the lockfile: read error=%v", err)
	}
	if err := syncProjectLock(root, false); err != nil {
		t.Fatalf("unlocked mode did not refresh the lockfile: %v", err)
	}
	if err := syncProjectLock(root, true); err != nil {
		t.Fatalf("refreshed lockfile rejected in locked mode: %v", err)
	}
}

func TestLockAndNativeBuildAreReproducibleAcrossCheckoutPaths(t *testing.T) {
	firstRoot, _ := makeLockFixture(t)
	secondRoot, _ := makeLockFixture(t)
	firstLock, err := buildProjectLock(firstRoot)
	if err != nil {
		t.Fatal(err)
	}
	secondLock, err := buildProjectLock(secondRoot)
	if err != nil {
		t.Fatal(err)
	}
	var firstEncoded, secondEncoded bytes.Buffer
	if err := toml.NewEncoder(&firstEncoded).Encode(firstLock); err != nil {
		t.Fatal(err)
	}
	if err := toml.NewEncoder(&secondEncoded).Encode(secondLock); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(firstEncoded.Bytes(), secondEncoded.Bytes()) {
		t.Fatalf("lockfiles differ across checkout paths:\nfirst:\n%s\nsecond:\n%s", firstEncoded.Bytes(), secondEncoded.Bytes())
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("native reproducible build comparison is Linux x86-64 only")
	}
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang is unavailable")
	}
	hashes := make([][32]byte, 2)
	for i, root := range []string{firstRoot, secondRoot} {
		opts, _, err := parseBuildArgs([]string{root}, false)
		if err != nil {
			t.Fatal(err)
		}
		var out, errout bytes.Buffer
		if code := buildFile(opts, &out, &errout, true); code != 0 {
			t.Fatalf("build %d status=%d stderr=%q", i+1, code, errout.String())
		}
		binary, err := os.ReadFile(outputPath(opts))
		if err != nil {
			t.Fatal(err)
		}
		hashes[i] = sha256.Sum256(binary)
		cacheEntries, err := os.ReadDir(filepath.Join(root, "target", "cache"))
		if err != nil || len(cacheEntries) != 1 {
			t.Fatalf("build %d did not create exactly one cache entry: entries=%v err=%v", i+1, cacheEntries, err)
		}
		if i == 0 {
			var cachedOut, cachedErr bytes.Buffer
			if code := buildFile(opts, &cachedOut, &cachedErr, false); code != 0 || !strings.Contains(cachedOut.String(), "reused cached build") {
				t.Fatalf("second build did not reuse cache: status=%d stdout=%q stderr=%q", code, cachedOut.String(), cachedErr.String())
			}
		}
	}
	if hashes[0] != hashes[1] {
		t.Fatalf("native binary hashes differ across checkout paths: %x != %x", hashes[0], hashes[1])
	}
}

func TestLockedBuildRequiresExistingProjectLockfile(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "src"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "vex.toml"), []byte(`[package]
name = "app"
version = "1.0.0"
edition = "2026"
`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "main.vx"), []byte("module main\nfn main() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	opts, _, err := parseBuildArgs([]string{"--locked", root}, false)
	if err != nil {
		t.Fatalf("parse locked build options: %v", err)
	}
	if err := syncProjectLock(opts.projectRoot, opts.locked); err == nil || !strings.Contains(err.Error(), "required by --locked") {
		t.Fatalf("locked build error = %v, want missing lockfile error", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "vex.lock")); !os.IsNotExist(err) {
		t.Fatalf("locked build created a lockfile: %v", err)
	}
}

func TestLocalDependencyVersionRequirement(t *testing.T) {
	root, _ := makeLockFixture(t)
	manifestPath := filepath.Join(root, "vex.toml")
	manifest, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	constrained := strings.Replace(string(manifest), `helper = { path = "../helper" }`, `helper = { path = "../helper", version = "^0.3.0" }`, 1)
	if err := os.WriteFile(manifestPath, []byte(constrained), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveProjectDependencies(root); err != nil {
		t.Fatalf("compatible local dependency rejected: %v", err)
	}
	if err := syncProjectLock(root, false); err != nil {
		t.Fatalf("lock compatible local dependency: %v", err)
	}
	changed := strings.Replace(constrained, `version = "^0.3.0"`, `version = "^0.4.0"`, 1)
	if err := os.WriteFile(manifestPath, []byte(changed), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveProjectDependencies(root); err == nil || !strings.Contains(err.Error(), "does not satisfy ^0.4.0") {
		t.Fatalf("incompatible local dependency error = %v", err)
	}
	if err := syncProjectLock(root, true); err == nil || !strings.Contains(err.Error(), "does not satisfy ^0.4.0") {
		t.Fatalf("locked incompatible dependency error = %v", err)
	}
}

func makeLockFixture(t *testing.T) (root, dependency string) {
	t.Helper()
	workspace := t.TempDir()
	root = filepath.Join(workspace, "app")
	dependency = filepath.Join(workspace, "helper")
	for _, dir := range []string{filepath.Join(root, "src"), filepath.Join(dependency, "src", "math")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(root, "vex.toml"): `[package]
name = "app"
version = "1.0.0"
edition = "2026"
[dependencies]
helper = { path = "../helper" }
`,
		filepath.Join(root, "src", "main.vx"): "module main\nimport \"helper/math\"\nfn main() -> i32 { return math.answer() }\n",
		filepath.Join(dependency, "vex.toml"): `[package]
name = "helper"
version = "0.3.0"
edition = "2026"
`,
		filepath.Join(dependency, "src", "math", "math.vx"): "module math\npub fn answer() -> i32 { return 42 }\n",
	}
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root, dependency
}
