package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func createTestPackageArchive(t *testing.T, name, version string) (string, string) {
	t.Helper()
	var output bytes.Buffer
	compressed := gzip.NewWriter(&output)
	writer := tar.NewWriter(compressed)
	files := map[string]string{
		"vex.toml":    "[package]\nname = \"" + name + "\"\nversion = \"" + version + "\"\nedition = \"2026\"\n",
		"src/main.vx": "module " + name + "\nfn value() -> i32 { return 42 }\n",
	}
	for path, content := range files {
		if err := writer.WriteHeader(&tar.Header{Name: path, Typeflag: tar.TypeReg, Mode: 0644, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(writer, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	data := output.Bytes()
	digest := sha256.Sum256(data)
	archivePath := filepath.Join(t.TempDir(), "package.tar.gz")
	if err := os.WriteFile(archivePath, data, 0600); err != nil {
		t.Fatal(err)
	}
	return archivePath, hex.EncodeToString(digest[:])
}

func writeTestProject(t *testing.T, root, name string) {
	t.Helper()
	manifest := "[package]\nname = \"" + name + "\"\nversion = \"1.0.0\"\nedition = \"2026\"\n"
	if err := os.WriteFile(filepath.Join(root, "vex.toml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestEditDependencyTablePreservesOtherTables(t *testing.T) {
	original := []byte("# original\n[package]\nname = \"manifest-edit-check\"\nversion = \"1.0.0\"\nedition = \"2026\"\n\n[dependencies] # local packages\n# keep this comment\nalpha = { path = \"../alpha\" }\n\n[build]\noptimization = 2\n")
	path := "../beta's"
	added, err := editDependencyTable(original, "beta", &path, "^1.2.0")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := tomlDependencyManifest(added)
	if err != nil {
		t.Fatalf("decode updated manifest: %v\n%s", err, added)
	}
	if manifest.Dependencies["alpha"].Path != "../alpha" || manifest.Dependencies["beta"].Path != path || manifest.Dependencies["beta"].Version != "^1.2.0" || manifest.Build.Optimization == nil || *manifest.Build.Optimization != 2 {
		t.Fatalf("updated manifest lost dependency or build data: %+v", manifest)
	}
	if !strings.Contains(string(added), "# original") || !strings.Contains(string(added), "# keep this comment") {
		t.Fatalf("updated manifest lost comments: %s", added)
	}
	removed, err := editDependencyTable(added, "alpha", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err = tomlDependencyManifest(removed)
	if err != nil {
		t.Fatalf("decode manifest after removal: %v\n%s", err, removed)
	}
	if _, exists := manifest.Dependencies["alpha"]; exists || manifest.Dependencies["beta"].Path != path {
		t.Fatalf("removal result dependencies = %v", manifest.Dependencies)
	}
}

func TestEditDependencyTableRemovesMultilineInlineValue(t *testing.T) {
	original := []byte("[package]\nname = \"multiline-edit-check\"\nversion = \"1.0.0\"\nedition = \"2026\"\n[dependencies]\nalpha = {\n path = \"../alpha\"\n}\nbeta = { path = \"../beta\" }\n")
	if _, err := tomlDependencyManifest(original); err != nil {
		t.Skipf("the configured TOML parser does not accept multiline inline tables: %v", err)
	}
	updated, err := editDependencyTable(original, "alpha", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := tomlDependencyManifest(updated)
	if err != nil {
		t.Fatalf("decode manifest after removing multiline value: %v\n%s", err, updated)
	}
	if len(manifest.Dependencies) != 1 || manifest.Dependencies["beta"].Path != "../beta" {
		t.Fatalf("dependencies after multiline removal = %v", manifest.Dependencies)
	}
}

func TestDependencyAssignmentEndIgnoresBracesInTripleQuotedStrings(t *testing.T) {
	lines := [][]byte{
		[]byte(`alpha = {`),
		[]byte(` path = """../alpha}part""", # } ignored`),
		[]byte(` metadata = { key = '}' }`),
		[]byte(`}`),
	}
	end, err := dependencyAssignmentEnd(lines, 0)
	if err != nil || end != 3 {
		t.Fatalf("dependencyAssignmentEnd() = %d, %v; want end line 3", end, err)
	}
}

func TestParseAddDependencyArgsRequiresOnePath(t *testing.T) {
	for _, args := range [][]string{
		{"util"},
		{"util", "--path", "../util", ".", "other"},
		{"util", "--path", "."},
		{"util", "--path", "../util", "--path", "../other"},
		{"util", "--path", "../util", "--archive", "util.tar.gz", "--sha256", strings.Repeat("a", 64)},
		{"util", "--archive", "util.tar.gz"},
		{"util", "--archive", "util.tar.gz", "--sha256", "bad"},
		{"util", "--path", "../util", "--sha256", strings.Repeat("a", 64)},
		{"std", "--path", "../std"},
	} {
		if _, _, _, _, err := parseAddDependencyArgs(args); err == nil {
			t.Errorf("parseAddDependencyArgs(%q) unexpectedly succeeded", args)
		}
	}
	name, source, version, project, err := parseAddDependencyArgs([]string{"util-lib", "--path=../util-lib", "--version", "^1.2.0", "app"})
	if err != nil || name != "util-lib" || source.path != "../util-lib" || version != "^1.2.0" || project != "app" {
		t.Fatalf("parseAddDependencyArgs() = %q %+v %q %q, %v", name, source, version, project, err)
	}
	digest := strings.Repeat("A", 64)
	name, source, version, project, err = parseAddDependencyArgs([]string{"util-lib", "--archive", "./util.tar.gz", "--sha256=" + digest, "--version=^1.2.0", "app"})
	if err != nil || name != "util-lib" || source.archive != "./util.tar.gz" || source.archiveSHA256 != strings.ToLower(digest) || source.path != "" || version != "^1.2.0" || project != "app" {
		t.Fatalf("archive parse = %q %+v %q %q, %v", name, source, version, project, err)
	}
}

func TestAddDependencyFromVerifiedArchive(t *testing.T) {
	root := t.TempDir()
	writeTestProject(t, root, "sample-app")
	archive, digest := createTestPackageArchive(t, "helper", "1.2.3")
	var stdout, stderr bytes.Buffer
	status := addDependency([]string{"helper", "--archive", archive, "--sha256", digest, "--version", "^1.2.0", root}, &stdout, &stderr)
	if status != 0 || stderr.Len() != 0 {
		t.Fatalf("archive add status=%d stdout=%q stderr=%q", status, stdout.String(), stderr.String())
	}
	manifest, err := readProjectManifest(filepath.Join(root, "vex.toml"))
	if err != nil {
		t.Fatal(err)
	}
	dependency := manifest.Dependencies["helper"]
	wantPath := filepath.ToSlash(filepath.Join(".vex", "packages", digest))
	if dependency.Path != wantPath || dependency.Version != "^1.2.0" {
		t.Fatalf("archive dependency = %+v, want path %q and version ^1.2.0", dependency, wantPath)
	}
	installed := filepath.Join(root, filepath.FromSlash(wantPath))
	if _, err := os.Stat(filepath.Join(installed, "src", "main.vx")); err != nil {
		t.Fatalf("installed source missing: %v", err)
	}
	lock, err := os.ReadFile(filepath.Join(root, "vex.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(lock), "archive_checksum = \"sha256:"+digest+"\"") {
		t.Fatalf("lockfile omits archive identity:\n%s", lock)
	}
	if _, err := resolveProjectDependencies(root); err != nil {
		t.Fatalf("installed archive dependency did not resolve: %v", err)
	}
	var removeOut, removeErr bytes.Buffer
	if status := removeDependency([]string{"helper", root}, &removeOut, &removeErr); status != 0 {
		t.Fatalf("remove archive dependency status=%d out=%q err=%q", status, removeOut.String(), removeErr.String())
	}
	var repeatOut, repeatErr bytes.Buffer
	if status := addDependency([]string{"helper", "--archive", archive, "--sha256", digest, root}, &repeatOut, &repeatErr); status != 0 || repeatErr.Len() != 0 {
		t.Fatalf("repeat archive add status=%d out=%q err=%q", status, repeatOut.String(), repeatErr.String())
	}
}

func TestAddDependencyFromArchiveRejectsUntrustedInputsTransactionally(t *testing.T) {
	for _, test := range []struct {
		name, packageName, version, requestedVersion string
		wrongDigest, lockBlock                       bool
	}{
		{name: "checksum mismatch", packageName: "helper", version: "1.2.3", wrongDigest: true},
		{name: "package name mismatch", packageName: "other", version: "1.2.3"},
		{name: "version mismatch", packageName: "helper", version: "2.0.0", requestedVersion: "^1.0.0"},
		{name: "lockfile prevents commit", packageName: "helper", version: "1.2.3", lockBlock: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			writeTestProject(t, root, "sample-app")
			if test.lockBlock {
				if err := os.Mkdir(filepath.Join(root, "vex.lock"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			original, err := os.ReadFile(filepath.Join(root, "vex.toml"))
			if err != nil {
				t.Fatal(err)
			}
			archive, digest := createTestPackageArchive(t, test.packageName, test.version)
			archiveDigest := digest
			if test.wrongDigest {
				digest = strings.Repeat("0", 64)
			}
			args := []string{"helper", "--archive", archive, "--sha256", digest}
			if test.requestedVersion != "" {
				args = append(args, "--version", test.requestedVersion)
			}
			args = append(args, root)
			var stdout, stderr bytes.Buffer
			if status := addDependency(args, &stdout, &stderr); status == 0 || stderr.Len() == 0 {
				t.Fatalf("invalid archive add status=%d stdout=%q stderr=%q", status, stdout.String(), stderr.String())
			}
			after, err := os.ReadFile(filepath.Join(root, "vex.toml"))
			if err != nil || !bytes.Equal(after, original) {
				t.Fatalf("failed archive add changed manifest: err=%v contents=%q", err, after)
			}
			cache := filepath.Join(root, ".vex", "packages", archiveDigest)
			if _, err := os.Lstat(cache); !os.IsNotExist(err) {
				t.Fatalf("failed archive add left installed cache: %v", err)
			}
			if !test.lockBlock {
				if _, err := os.Stat(filepath.Join(root, ".vex", "packages")); !os.IsNotExist(err) {
					t.Fatalf("early archive rejection created package cache directories: %v", err)
				}
			}
		})
	}
}
