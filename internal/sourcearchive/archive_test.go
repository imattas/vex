package sourcearchive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type archiveEntry struct {
	name, link string
	kind       byte
	mode       int64
	data       string
}

func makeArchive(t testing.TB, entries ...archiveEntry) []byte {
	t.Helper()
	var output bytes.Buffer
	compressed := gzip.NewWriter(&output)
	writer := tar.NewWriter(compressed)
	for _, entry := range entries {
		kind := entry.kind
		if kind == 0 {
			kind = tar.TypeReg
		}
		mode := entry.mode
		if mode == 0 {
			mode = 0644
		}
		header := &tar.Header{Name: entry.name, Typeflag: kind, Mode: mode, Linkname: entry.link, Size: int64(len(entry.data))}
		if kind == tar.TypeDir {
			header.Size = 0
		}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if kind == tar.TypeReg && entry.data != "" {
			if _, err := io.WriteString(writer, entry.data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func extractForTest(t *testing.T, archive []byte, limits Limits) (string, error) {
	t.Helper()
	destination := filepath.Join(t.TempDir(), "package")
	digest := sha256.Sum256(archive)
	err := ExtractTarGz(bytes.NewReader(archive), destination, digest, limits)
	return destination, err
}

func TestExtractTarGzExtractsRegularFiles(t *testing.T) {
	archive := makeArchive(t,
		archiveEntry{name: "pkg/", kind: tar.TypeDir, mode: 0755},
		archiveEntry{name: "pkg/src/main.vx", data: "fn main() {}\n", mode: 0755},
	)
	destination, err := extractForTest(t, archive, Limits{MaxArchiveBytes: 1 << 20, MaxExpandedBytes: 1 << 20, MaxEntries: 10})
	if err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(filepath.Join(destination, "pkg", "src", "main.vx"))
	if err != nil || string(contents) != "fn main() {}\n" {
		t.Fatalf("extracted file = %q, err=%v", contents, err)
	}
	info, err := os.Stat(filepath.Join(destination, "pkg", "src", "main.vx"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0755 {
		t.Fatalf("extracted file mode = %v, want 0755", info.Mode())
	}
}

func TestExtractTarGzExtractsRelativeSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink extraction requires the Linux test environment")
	}
	archive := makeArchive(t,
		archiveEntry{name: "pkg/src/main.vx", data: "fn main() {}\n"},
		archiveEntry{name: "pkg/current.vx", kind: tar.TypeSymlink, link: "src/main.vx"},
		archiveEntry{name: "pkg/alias.vx", kind: tar.TypeSymlink, link: "current.vx"},
	)
	destination, err := extractForTest(t, archive, Limits{MaxArchiveBytes: 1 << 20, MaxExpandedBytes: 1 << 20, MaxEntries: 10})
	if err != nil {
		t.Fatal(err)
	}
	link, err := os.Readlink(filepath.Join(destination, "pkg", "current.vx"))
	if err != nil || link != "src/main.vx" {
		t.Fatalf("extracted symlink = %q, err=%v", link, err)
	}
	for _, name := range []string{"current.vx", "alias.vx"} {
		contents, readErr := os.ReadFile(filepath.Join(destination, "pkg", name))
		if readErr != nil || string(contents) != "fn main() {}\n" {
			t.Fatalf("read through safe symlink chain %q = %q, err=%v", name, contents, readErr)
		}
	}
}

func TestExtractTarGzRejectsUnsafeAndDuplicatePaths(t *testing.T) {
	for _, test := range []struct {
		name    string
		entries []archiveEntry
	}{
		{name: "parent traversal", entries: []archiveEntry{{name: "../outside", data: "bad"}}},
		{name: "absolute path", entries: []archiveEntry{{name: "/outside", data: "bad"}}},
		{name: "drive path", entries: []archiveEntry{{name: "C:/outside", data: "bad"}}},
		{name: "backslash path", entries: []archiveEntry{{name: `dir\..\outside`, data: "bad"}}},
		{name: "windows device name", entries: []archiveEntry{{name: "pkg/CON.txt", data: "bad"}}},
		{name: "trailing dot alias", entries: []archiveEntry{{name: "pkg/file.", data: "bad"}}},
		{name: "duplicate normalized path", entries: []archiveEntry{{name: "pkg/./same", data: "one"}, {name: "pkg/same", data: "two"}}},
		{name: "case-insensitive path alias", entries: []archiveEntry{{name: "pkg/File", data: "one"}, {name: "pkg/file", data: "two"}}},
		{name: "file as parent", entries: []archiveEntry{{name: "pkg", data: "file"}, {name: "pkg/child", data: "bad"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			archive := makeArchive(t, test.entries...)
			destination, err := extractForTest(t, archive, Limits{MaxArchiveBytes: 1 << 20, MaxExpandedBytes: 1 << 20, MaxEntries: 10})
			if err == nil {
				t.Fatal("unsafe archive was accepted")
			}
			if _, statErr := os.Lstat(destination); !os.IsNotExist(statErr) {
				t.Fatalf("failed extraction left destination behind: stat error=%v", statErr)
			}
		})
	}
}

func TestExtractTarGzTraversalCannotWriteBesideDestination(t *testing.T) {
	archive := makeArchive(t, archiveEntry{name: "../outside", data: "must not be written"})
	root := t.TempDir()
	destination := filepath.Join(root, "package")
	digest := sha256.Sum256(archive)
	if err := ExtractTarGz(bytes.NewReader(archive), destination, digest, Limits{MaxArchiveBytes: 1 << 20, MaxExpandedBytes: 1 << 20, MaxEntries: 10}); err == nil {
		t.Fatal("parent traversal archive was accepted")
	}
	if _, err := os.Lstat(filepath.Join(root, "outside")); !os.IsNotExist(err) {
		t.Fatalf("traversal wrote outside the destination: %v", err)
	}
}

func TestExtractTarGzRejectsEscapingAndExploitableLinks(t *testing.T) {
	for _, test := range []struct {
		name    string
		entries []archiveEntry
	}{
		{name: "escaping symlink", entries: []archiveEntry{{name: "pkg/link", kind: tar.TypeSymlink, link: "../../outside"}}},
		{name: "symlink chain escapes after parent traversal", entries: []archiveEntry{
			{name: "pkg/back", kind: tar.TypeSymlink, link: ".."},
			{name: "pkg/link", kind: tar.TypeSymlink, link: "back/../outside"},
		}},
		{name: "symlink cycle", entries: []archiveEntry{
			{name: "pkg/first", kind: tar.TypeSymlink, link: "second"},
			{name: "pkg/second", kind: tar.TypeSymlink, link: "first"},
		}},
		{name: "case-insensitive symlink alias escapes after parent traversal", entries: []archiveEntry{
			{name: "pkg/A", kind: tar.TypeSymlink, link: ".."},
			{name: "pkg/link", kind: tar.TypeSymlink, link: "a/../outside"},
		}},
		{name: "absolute symlink", entries: []archiveEntry{{name: "pkg/link", kind: tar.TypeSymlink, link: "/outside"}}},
		{name: "entry below symlink", entries: []archiveEntry{{name: "pkg/link", kind: tar.TypeSymlink, link: "src"}, {name: "pkg/link/main.vx", data: "bad"}}},
		{name: "entry below case-insensitive symlink alias", entries: []archiveEntry{{name: "pkg/Link", kind: tar.TypeSymlink, link: "src"}, {name: "pkg/link/main.vx", data: "bad"}}},
		{name: "hardlink", entries: []archiveEntry{{name: "pkg/link", kind: tar.TypeLink, link: "pkg/file"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			archive := makeArchive(t, test.entries...)
			destination, err := extractForTest(t, archive, Limits{MaxArchiveBytes: 1 << 20, MaxExpandedBytes: 1 << 20, MaxEntries: 10})
			if err == nil {
				t.Fatal("unsafe link archive was accepted")
			}
			if _, statErr := os.Lstat(destination); !os.IsNotExist(statErr) {
				t.Fatalf("rejected link archive left destination behind: stat error=%v", statErr)
			}
		})
	}
}

func TestValidateSymlinkTargetsRejectsCaseInsensitiveLinkAliases(t *testing.T) {
	links := []deferredLink{
		{name: "Pkg/A", target: ".."},
		{name: "pkg/link", target: "a/../outside"},
	}
	if err := validateSymlinkTargets(links, 1<<20); err == nil {
		t.Fatal("case-insensitive symlink alias was accepted")
	}
}

func TestFoldArchivePathMatchesUnicodeCaseFolding(t *testing.T) {
	for _, pair := range [][2]string{{"Pkg/A", "pkg/a"}, {"K", "K"}, {"Σ", "ς"}} {
		if !strings.EqualFold(pair[0], pair[1]) {
			t.Fatalf("test pair %q and %q is not case-fold equal", pair[0], pair[1])
		}
		if foldArchivePath(pair[0]) != foldArchivePath(pair[1]) {
			t.Fatalf("folded paths differ for %q and %q", pair[0], pair[1])
		}
	}
}

func TestExtractTarGzSymlinkChainCannotExposeOutsideFile(t *testing.T) {
	root := t.TempDir()
	destination := filepath.Join(root, "package")
	outside := filepath.Join(root, "outside")
	sentinel := []byte("outside sentinel")
	if err := os.WriteFile(outside, sentinel, 0600); err != nil {
		t.Fatal(err)
	}
	archive := makeArchive(t,
		archiveEntry{name: "Pkg/A", kind: tar.TypeSymlink, link: ".."},
		archiveEntry{name: "pkg/link", kind: tar.TypeSymlink, link: "a/../outside"},
	)
	digest := sha256.Sum256(archive)
	err := ExtractTarGz(bytes.NewReader(archive), destination, digest, Limits{MaxArchiveBytes: 1 << 20, MaxExpandedBytes: 1 << 20, MaxEntries: 10})
	if err == nil {
		if exposed, readErr := os.ReadFile(filepath.Join(destination, "pkg", "link")); readErr == nil && bytes.Equal(exposed, sentinel) {
			t.Fatalf("archive symlink exposed a file outside the installed package: %q", exposed)
		}
		t.Fatal("archive with escaping symlink chain was accepted")
	}
	if _, statErr := os.Lstat(destination); !os.IsNotExist(statErr) {
		t.Fatalf("rejected archive left an installed destination: stat error=%v", statErr)
	}
	if after, readErr := os.ReadFile(outside); readErr != nil || !bytes.Equal(after, sentinel) {
		t.Fatalf("outside sentinel changed after rejection: contents=%q err=%v", after, readErr)
	}
}

func TestExtractTarGzEnforcesChecksumsAndResourceLimits(t *testing.T) {
	archive := makeArchive(t, archiveEntry{name: "pkg/file", data: strings.Repeat("x", 128)})
	multipleEntries := makeArchive(t, archiveEntry{name: "pkg/a", data: "a"}, archiveEntry{name: "pkg/b", data: "b"})
	for _, test := range []struct {
		name    string
		archive []byte
		limits  Limits
		mutate  bool
	}{
		{name: "expanded bytes", archive: archive, limits: Limits{MaxArchiveBytes: 1 << 20, MaxExpandedBytes: 127, MaxEntries: 10}},
		{name: "entry count", archive: multipleEntries, limits: Limits{MaxArchiveBytes: 1 << 20, MaxExpandedBytes: 1 << 20, MaxEntries: 1}},
		{name: "compressed bytes", archive: archive, limits: Limits{MaxArchiveBytes: int64(len(archive) - 1), MaxExpandedBytes: 1 << 20, MaxEntries: 10}},
		{name: "checksum mismatch", archive: archive, limits: Limits{MaxArchiveBytes: 1 << 20, MaxExpandedBytes: 1 << 20, MaxEntries: 10}, mutate: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			destination := filepath.Join(t.TempDir(), "package")
			digest := sha256.Sum256(test.archive)
			if test.mutate {
				digest[0] ^= 0xff
			}
			err := ExtractTarGz(bytes.NewReader(test.archive), destination, digest, test.limits)
			if err == nil {
				t.Fatal("invalid archive passed verification")
			}
			if _, statErr := os.Lstat(destination); !os.IsNotExist(statErr) {
				t.Fatalf("rejected archive left destination behind: stat error=%v", statErr)
			}
		})
	}
}

func TestExtractTarGzRejectsInvalidGzipChecksum(t *testing.T) {
	archive := makeArchive(t, archiveEntry{name: "pkg/file", data: "contents"})
	archive[len(archive)-1] ^= 0xff
	digest := sha256.Sum256(archive)
	destination := filepath.Join(t.TempDir(), "package")
	if err := ExtractTarGz(bytes.NewReader(archive), destination, digest, Limits{MaxArchiveBytes: 1 << 20, MaxExpandedBytes: 1 << 20, MaxEntries: 10}); err == nil {
		t.Fatal("archive with invalid gzip trailer was accepted")
	}
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		t.Fatalf("invalid gzip archive left destination behind: %v", err)
	}
}

func TestExtractTarGzRejectsNonzeroTarTrailingData(t *testing.T) {
	var output bytes.Buffer
	compressed := gzip.NewWriter(&output)
	writer := tar.NewWriter(compressed)
	if err := writer.WriteHeader(&tar.Header{Name: "pkg/file", Typeflag: tar.TypeReg, Mode: 0644, Size: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(writer, "x"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(compressed, "hidden archive data"); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	archive := output.Bytes()
	digest := sha256.Sum256(archive)
	destination := filepath.Join(t.TempDir(), "package")
	if err := ExtractTarGz(bytes.NewReader(archive), destination, digest, Limits{MaxArchiveBytes: 1 << 20, MaxExpandedBytes: 1 << 20, MaxEntries: 10}); err == nil {
		t.Fatal("archive with hidden trailing data was accepted")
	}
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		t.Fatalf("archive with trailing data left destination behind: %v", err)
	}
}

func TestExtractTarGzRejectsConcatenatedGzipMembers(t *testing.T) {
	first := makeArchive(t, archiveEntry{name: "pkg/file", data: "first"})
	second := makeArchive(t, archiveEntry{name: "pkg/hidden", data: "second"})
	archive := append(append([]byte(nil), first...), second...)
	digest := sha256.Sum256(archive)
	destination := filepath.Join(t.TempDir(), "package")
	if err := ExtractTarGz(bytes.NewReader(archive), destination, digest, Limits{MaxArchiveBytes: 1 << 20, MaxExpandedBytes: 1 << 20, MaxEntries: 10}); err == nil {
		t.Fatal("concatenated gzip members were accepted")
	}
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		t.Fatalf("concatenated gzip archive left destination behind: %v", err)
	}
}

func TestExtractTarGzRejectsExistingDestination(t *testing.T) {
	archive := makeArchive(t, archiveEntry{name: "file", data: "replacement"})
	destination := filepath.Join(t.TempDir(), "package")
	if err := os.Mkdir(destination, 0755); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(destination, "keep")
	if err := os.WriteFile(want, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(archive)
	if err := ExtractTarGz(bytes.NewReader(archive), destination, digest, Limits{MaxArchiveBytes: 1 << 20, MaxExpandedBytes: 1 << 20, MaxEntries: 10}); err == nil {
		t.Fatal("extraction replaced an existing destination")
	}
	contents, err := os.ReadFile(want)
	if err != nil || string(contents) != "preserve" {
		t.Fatalf("existing destination changed: contents=%q err=%v", contents, err)
	}
}

func FuzzExtractTarGzStaysWithinDestination(f *testing.F) {
	f.Add(makeArchive(f, archiveEntry{name: "pkg/src/main.vx", data: "fn main() {}\n"}))
	f.Add(makeArchive(f, archiveEntry{name: "../outside", data: "escape"}))
	f.Add([]byte("not a gzip archive"))
	f.Fuzz(func(t *testing.T, input []byte) {
		if len(input) > 1<<20 {
			t.Skip()
		}
		root := t.TempDir()
		destination := filepath.Join(root, "package")
		limits := Limits{MaxArchiveBytes: 1 << 20, MaxExpandedBytes: 2 << 20, MaxEntries: 256}
		_ = ExtractTarGz(bytes.NewReader(input), destination, sha256.Sum256(input), limits)
		entries, err := os.ReadDir(root)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.Name() != "package" {
				t.Fatalf("archive wrote outside destination: unexpected sibling %q", entry.Name())
			}
		}
	})
}
