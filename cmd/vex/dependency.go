package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"vex/internal/sourcearchive"
)

type addDependencySource struct {
	path, archive, archiveSHA256 string
}

const archiveCacheMarker = ".vex-source-archive-sha256"

func addDependency(args []string, stdout, stderr io.Writer) int {
	name, source, version, project, err := parseAddDependencyArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "vex add: %v\n", err)
		return 2
	}
	root, err := dependencyProjectRoot(project)
	if err != nil {
		fmt.Fprintf(stderr, "vex add: %v\n", err)
		return 2
	}
	manifest, err := readProjectManifest(filepath.Join(root, "vex.toml"))
	if err != nil {
		fmt.Fprintf(stderr, "vex add: %v\n", err)
		return 1
	}
	if _, exists := manifest.Dependencies[name]; exists {
		fmt.Fprintf(stderr, "vex add: dependency %q already exists\n", name)
		return 1
	}
	if name == manifest.Package.Name {
		fmt.Fprintf(stderr, "vex add: package cannot depend on itself\n")
		return 1
	}
	if source.archive != "" {
		if err := addArchiveDependency(root, name, source.archive, source.archiveSHA256, version); err != nil {
			fmt.Fprintf(stderr, "vex add: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "added %s from archive %s\n", name, source.archiveSHA256)
		return 0
	}
	depPath := source.path
	dependencyRoot := filepath.Clean(filepath.Join(root, filepath.FromSlash(depPath)))
	canonical, err := filepath.EvalSymlinks(dependencyRoot)
	if err != nil || canonical != dependencyRoot {
		fmt.Fprintf(stderr, "vex add: dependency path %q must exist and must not traverse symbolic links\n", depPath)
		return 1
	}
	info, err := os.Lstat(dependencyRoot)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		fmt.Fprintf(stderr, "vex add: dependency path %q must be a directory\n", depPath)
		return 1
	}
	dependencyManifest, err := readProjectManifest(filepath.Join(dependencyRoot, "vex.toml"))
	if err != nil {
		fmt.Fprintf(stderr, "vex add: dependency manifest: %v\n", err)
		return 1
	}
	if dependencyManifest.Package.Name != name {
		fmt.Fprintf(stderr, "vex add: requested name %q does not match package name %q\n", name, dependencyManifest.Package.Name)
		return 1
	}
	if err := mutateDependencyManifest(root, name, &depPath, version); err != nil {
		fmt.Fprintf(stderr, "vex add: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "added %s from %s\n", name, depPath)
	return 0
}

func addArchiveDependency(root, name, archivePath, digestHex, version string) error {
	digestBytes, err := hex.DecodeString(digestHex)
	if err != nil || len(digestBytes) != sha256.Size {
		return fmt.Errorf("invalid source archive SHA-256 digest")
	}
	var digest [sha256.Size]byte
	copy(digest[:], digestBytes)
	archivePath, err = filepath.Abs(archivePath)
	if err != nil {
		return fmt.Errorf("resolve archive path: %w", err)
	}
	archiveInfo, err := os.Lstat(archivePath)
	if err != nil || !archiveInfo.Mode().IsRegular() || archiveInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("archive %s must be a regular file", archivePath)
	}
	archiveFile, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	defer archiveFile.Close()
	workDir, err := os.MkdirTemp(root, ".vex-add-archive-*")
	if err != nil {
		return fmt.Errorf("create package staging directory: %w", err)
	}
	defer os.RemoveAll(workDir)
	stagedPackage := filepath.Join(workDir, "package")
	if err := sourcearchive.ExtractTarGz(archiveFile, stagedPackage, digest, sourcearchive.DefaultLimits()); err != nil {
		return fmt.Errorf("verify and extract source archive: %w", err)
	}
	packageManifest, err := readProjectManifest(filepath.Join(stagedPackage, "vex.toml"))
	if err != nil {
		return fmt.Errorf("archive package manifest: %w", err)
	}
	if packageManifest.Package.Name != name {
		return fmt.Errorf("archive package name %q does not match requested name %q", packageManifest.Package.Name, name)
	}
	if version != "" && !versionSatisfiesRequirement(packageManifest.Package.Version, version) {
		return fmt.Errorf("archive package version %s does not satisfy %s", packageManifest.Package.Version, version)
	}
	if _, err := os.Lstat(filepath.Join(stagedPackage, archiveCacheMarker)); err == nil {
		return fmt.Errorf("archive contains reserved cache marker %s", archiveCacheMarker)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect archive cache marker: %w", err)
	}
	incomingSourceChecksum, err := packageSourceChecksum(stagedPackage)
	if err != nil {
		return fmt.Errorf("validate archived package source: %w", err)
	}
	if err := os.WriteFile(filepath.Join(stagedPackage, archiveCacheMarker), []byte(digestHex+"\n"), 0600); err != nil {
		return fmt.Errorf("write archive cache marker: %w", err)
	}
	if err := ensureArchiveCacheDirectories(root); err != nil {
		return err
	}
	relativeInstallPath := filepath.ToSlash(filepath.Join(".vex", "packages", digestHex))
	installedPackage := filepath.Join(root, filepath.FromSlash(relativeInstallPath))
	created := false
	if _, statErr := os.Lstat(installedPackage); statErr == nil {
		if err := validateCachedArchivePackage(installedPackage, name, digestHex, version, incomingSourceChecksum); err != nil {
			return fmt.Errorf("existing archive cache entry is invalid: %w", err)
		}
	} else if !os.IsNotExist(statErr) {
		return fmt.Errorf("inspect archive cache entry: %w", statErr)
	} else {
		if err := os.Rename(stagedPackage, installedPackage); err != nil {
			return fmt.Errorf("install archive package: %w", err)
		}
		created = true
	}
	if err := mutateDependencyManifest(root, name, &relativeInstallPath, version); err != nil {
		if created {
			_ = os.RemoveAll(installedPackage)
		}
		return fmt.Errorf("add archived package dependency: %w", err)
	}
	return nil
}

func ensureArchiveCacheDirectories(root string) error {
	for _, relative := range []string{".vex", filepath.Join(".vex", "packages")} {
		path := filepath.Join(root, relative)
		if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
			return fmt.Errorf("create archive cache directory %s: %w", relative, err)
		}
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("archive cache path %s must be a regular directory", relative)
		}
	}
	return nil
}

func validateCachedArchivePackage(root, name, digest, version, sourceChecksum string) error {
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("cache entry must be a regular directory")
	}
	markerPath := filepath.Join(root, archiveCacheMarker)
	markerInfo, err := os.Lstat(markerPath)
	if err != nil || !markerInfo.Mode().IsRegular() || markerInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("cache marker must be a regular file")
	}
	marker, err := os.ReadFile(markerPath)
	if err != nil || string(marker) != digest+"\n" {
		return fmt.Errorf("cache marker does not match archive digest")
	}
	manifest, err := readProjectManifest(filepath.Join(root, "vex.toml"))
	if err != nil {
		return err
	}
	if manifest.Package.Name != name || version != "" && !versionSatisfiesRequirement(manifest.Package.Version, version) {
		return fmt.Errorf("cached package identity or version does not match")
	}
	actualChecksum, err := packageSourceChecksum(root)
	if err != nil {
		return err
	}
	if actualChecksum != sourceChecksum {
		return fmt.Errorf("cached package source does not match the archive")
	}
	return nil
}

func removeDependency(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 || len(args) > 2 || !packageNamePattern.MatchString(args[0]) || args[0] == "std" {
		fmt.Fprintln(stderr, "usage: vex remove <package> [project]")
		return 2
	}
	project := "."
	if len(args) == 2 {
		project = args[1]
	}
	root, err := dependencyProjectRoot(project)
	if err != nil {
		fmt.Fprintf(stderr, "vex remove: %v\n", err)
		return 2
	}
	manifest, err := readProjectManifest(filepath.Join(root, "vex.toml"))
	if err != nil {
		fmt.Fprintf(stderr, "vex remove: %v\n", err)
		return 1
	}
	if _, exists := manifest.Dependencies[args[0]]; !exists {
		fmt.Fprintf(stderr, "vex remove: dependency %q was not found\n", args[0])
		return 1
	}
	if err := mutateDependencyManifest(root, args[0], nil, ""); err != nil {
		fmt.Fprintf(stderr, "vex remove: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "removed %s\n", args[0])
	return 0
}

func parseAddDependencyArgs(args []string) (name string, source addDependencySource, version, project string, err error) {
	project = "."
	projectSet := false
	pathSet, archiveSet, checksumSet := false, false, false
	versionSet := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--path" || strings.HasPrefix(arg, "--path=") {
			if pathSet {
				return "", addDependencySource{}, "", "", fmt.Errorf("--path may be specified only once")
			}
			pathSet = true
			if strings.HasPrefix(arg, "--path=") {
				source.path = strings.TrimPrefix(arg, "--path=")
			} else {
				i++
				if i >= len(args) {
					return "", addDependencySource{}, "", "", fmt.Errorf("--path requires a relative package directory")
				}
				source.path = args[i]
			}
			continue
		}
		if arg == "--archive" || strings.HasPrefix(arg, "--archive=") {
			if archiveSet {
				return "", addDependencySource{}, "", "", fmt.Errorf("--archive may be specified only once")
			}
			archiveSet = true
			if strings.HasPrefix(arg, "--archive=") {
				source.archive = strings.TrimPrefix(arg, "--archive=")
			} else {
				i++
				if i >= len(args) {
					return "", addDependencySource{}, "", "", fmt.Errorf("--archive requires a local .tar.gz file")
				}
				source.archive = args[i]
			}
			continue
		}
		if arg == "--sha256" || strings.HasPrefix(arg, "--sha256=") {
			if checksumSet {
				return "", addDependencySource{}, "", "", fmt.Errorf("--sha256 may be specified only once")
			}
			checksumSet = true
			if strings.HasPrefix(arg, "--sha256=") {
				source.archiveSHA256 = strings.TrimPrefix(arg, "--sha256=")
			} else {
				i++
				if i >= len(args) {
					return "", addDependencySource{}, "", "", fmt.Errorf("--sha256 requires a 64-character hexadecimal digest")
				}
				source.archiveSHA256 = args[i]
			}
			continue
		}
		if arg == "--version" || strings.HasPrefix(arg, "--version=") {
			if versionSet {
				return "", addDependencySource{}, "", "", fmt.Errorf("--version may be specified only once")
			}
			versionSet = true
			if strings.HasPrefix(arg, "--version=") {
				version = strings.TrimPrefix(arg, "--version=")
			} else {
				i++
				if i >= len(args) {
					return "", addDependencySource{}, "", "", fmt.Errorf("--version requires an exact semantic version or caret requirement")
				}
				version = args[i]
			}
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return "", addDependencySource{}, "", "", fmt.Errorf("unknown option %q", arg)
		}
		if name == "" {
			name = arg
		} else if !projectSet {
			project = arg
			projectSet = true
		} else {
			return "", addDependencySource{}, "", "", fmt.Errorf("too many arguments")
		}
	}
	if !packageNamePattern.MatchString(name) || name == "std" {
		return "", addDependencySource{}, "", "", fmt.Errorf("usage: vex add <package> (--path <relative-directory> | --archive <file.tar.gz> --sha256 <digest>) [--version <semver-requirement>] [project]")
	}
	if pathSet == archiveSet {
		return "", addDependencySource{}, "", "", fmt.Errorf("specify exactly one of --path or --archive")
	}
	if pathSet {
		if source.path == "" || filepath.IsAbs(filepath.FromSlash(source.path)) || filepath.Clean(filepath.FromSlash(source.path)) == "." {
			return "", addDependencySource{}, "", "", fmt.Errorf("--path must name a separate package using a relative path")
		}
		if checksumSet {
			return "", addDependencySource{}, "", "", fmt.Errorf("--sha256 is valid only with --archive")
		}
		source.path = filepath.ToSlash(filepath.Clean(filepath.FromSlash(source.path)))
	} else {
		if source.archive == "" {
			return "", addDependencySource{}, "", "", fmt.Errorf("--archive requires a local .tar.gz file")
		}
		if !checksumSet || len(source.archiveSHA256) != sha256.Size*2 {
			return "", addDependencySource{}, "", "", fmt.Errorf("--archive requires --sha256 with a 64-character hexadecimal digest")
		}
		if _, decodeErr := hex.DecodeString(source.archiveSHA256); decodeErr != nil {
			return "", addDependencySource{}, "", "", fmt.Errorf("--sha256 must be hexadecimal")
		}
		source.archiveSHA256 = strings.ToLower(source.archiveSHA256)
	}
	if versionSet && !validVersionRequirement(version) {
		return "", addDependencySource{}, "", "", fmt.Errorf("--version must be an exact semantic version or a caret requirement such as ^1.2.0")
	}
	return name, source, version, project, nil
}

func dependencyProjectRoot(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve project path: %w", err)
	}
	info, err := os.Lstat(absolute)
	if err != nil {
		return "", fmt.Errorf("inspect project path %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("project path %s must not be a symbolic link", path)
	}
	root := absolute
	if info.IsDir() {
		root, err = filepath.EvalSymlinks(root)
	} else if filepath.Base(absolute) == "vex.toml" && info.Mode().IsRegular() {
		root, err = filepath.EvalSymlinks(filepath.Dir(absolute))
	} else {
		return "", fmt.Errorf("project path must be a directory or vex.toml manifest")
	}
	if err != nil {
		return "", fmt.Errorf("resolve project directory: %w", err)
	}
	if _, err := readProjectManifest(filepath.Join(root, "vex.toml")); err != nil {
		return "", fmt.Errorf("read project manifest: %w", err)
	}
	return root, nil
}

// mutateDependencyManifest changes only a direct [dependencies] assignment,
// preserving the rest of the manifest text. It restores the original bytes
// if dependency validation or lockfile synchronization fails.
func mutateDependencyManifest(root, name string, addPath *string, version string) error {
	manifestPath := filepath.Join(root, "vex.toml")
	original, err := os.ReadFile(manifestPath)
	if err != nil {
		return fmt.Errorf("read manifest: %w", err)
	}
	info, err := os.Lstat(manifestPath)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("manifest must be a regular file")
	}
	updated, err := editDependencyTable(original, name, addPath, version)
	if err != nil {
		return err
	}
	if _, err := tomlDependencyManifest(updated); err != nil {
		return fmt.Errorf("updated manifest is invalid: %w", err)
	}
	if err := writeAtomic(manifestPath, updated, info.Mode().Perm()); err != nil {
		return fmt.Errorf("write manifest: %w", err)
	}
	rollback := func(cause error) error {
		if restoreErr := writeAtomic(manifestPath, original, info.Mode().Perm()); restoreErr != nil {
			return fmt.Errorf("%v; restore original manifest failed: %w", cause, restoreErr)
		}
		return cause
	}
	if _, err := resolveProjectDependencies(root); err != nil {
		return rollback(fmt.Errorf("validate dependency graph: %w", err))
	}
	if err := syncProjectLock(root, false); err != nil {
		return rollback(fmt.Errorf("update lockfile: %w", err))
	}
	return nil
}

func tomlDependencyManifest(data []byte) (projectManifest, error) {
	var manifest projectManifest
	metadata, err := toml.Decode(string(data), &manifest)
	if err != nil {
		return manifest, err
	}
	if err := validateProjectManifest(manifest, metadata); err != nil {
		return manifest, err
	}
	return manifest, nil
}

func editDependencyTable(original []byte, name string, addPath *string, version string) ([]byte, error) {
	lines := bytes.SplitAfter(original, []byte{'\n'})
	start, end := -1, len(lines)
	for i, line := range lines {
		text := strings.TrimSpace(strings.SplitN(string(line), "#", 2)[0])
		if start < 0 {
			if text == "[dependencies]" {
				start = i
			}
			continue
		}
		if strings.HasPrefix(text, "[") && strings.HasSuffix(text, "]") {
			end = i
			break
		}
	}
	if addPath != nil && start >= 0 && dependencyAssignmentIndex(lines[start+1:end], name) >= 0 {
		return nil, fmt.Errorf("dependency %q already exists", name)
	}
	if addPath == nil {
		if start < 0 {
			return nil, fmt.Errorf("dependency table does not contain %q", name)
		}
		relativeIndex := dependencyAssignmentIndex(lines[start+1:end], name)
		if relativeIndex < 0 {
			return nil, fmt.Errorf("cannot safely locate the manifest assignment for dependency %q; use a direct inline-table entry", name)
		}
		index := start + 1 + relativeIndex
		end, err := dependencyAssignmentEnd(lines[start+1:end], relativeIndex)
		if err != nil {
			return nil, err
		}
		indexEnd := start + 1 + end
		return append(bytes.Join(lines[:index], nil), bytes.Join(lines[indexEnd+1:], nil)...), nil
	}
	dependencyValue := "path = " + strconv.Quote(*addPath)
	if version != "" {
		dependencyValue += ", version = " + strconv.Quote(version)
	}
	entry := []byte(name + " = { " + dependencyValue + " }\n")
	if start < 0 {
		out := append([]byte(nil), original...)
		if len(out) > 0 && out[len(out)-1] != '\n' {
			out = append(out, '\n')
		}
		if len(out) > 0 && (len(out) < 2 || out[len(out)-2] != '\n') {
			out = append(out, '\n')
		}
		out = append(out, []byte("[dependencies]\n")...)
		return append(out, entry...), nil
	}
	prefix, suffix := bytes.Join(lines[:end], nil), bytes.Join(lines[end:], nil)
	if len(prefix) > 0 && prefix[len(prefix)-1] != '\n' {
		prefix = append(prefix, '\n')
	}
	out := make([]byte, 0, len(prefix)+len(entry)+len(suffix))
	out = append(out, prefix...)
	out = append(out, entry...)
	out = append(out, suffix...)
	return out, nil
}

// dependencyAssignmentEnd finds the last physical line of a dependency value.
// It understands multiline inline tables and ignores braces in strings and
// comments; malformed or unsupported values fail without changing the file.
func dependencyAssignmentEnd(lines [][]byte, start int) (int, error) {
	depth := 0
	opened := false
	quoteMode := byte(0) // 0 none, 1 basic, 2 literal, 3 multi-basic, 4 multi-literal
	escaped := false
	for i := start; i < len(lines); i++ {
		line := lines[i]
		if i == start {
			_, value, ok := strings.Cut(string(line), "=")
			if !ok {
				return 0, fmt.Errorf("cannot parse dependency assignment")
			}
			line = []byte(value)
		}
		for j := 0; j < len(line); j++ {
			ch := line[j]
			if quoteMode == 1 || quoteMode == 3 {
				if escaped {
					escaped = false
					continue
				}
				if ch == '\\' {
					escaped = true
					continue
				}
				if quoteMode == 1 && ch == '"' {
					quoteMode = 0
				} else if quoteMode == 3 && ch == '"' && j+2 < len(line) && line[j+1] == '"' && line[j+2] == '"' {
					quoteMode = 0
					j += 2
				}
				continue
			}
			if quoteMode == 2 || quoteMode == 4 {
				if quoteMode == 2 && ch == '\'' {
					quoteMode = 0
				} else if quoteMode == 4 && ch == '\'' && j+2 < len(line) && line[j+1] == '\'' && line[j+2] == '\'' {
					quoteMode = 0
					j += 2
				}
				continue
			}
			switch ch {
			case '#':
				j = len(line)
			case '"':
				if j+2 < len(line) && line[j+1] == '"' && line[j+2] == '"' {
					quoteMode = 3
					j += 2
				} else {
					quoteMode = 1
				}
			case '\'':
				if j+2 < len(line) && line[j+1] == '\'' && line[j+2] == '\'' {
					quoteMode = 4
					j += 2
				} else {
					quoteMode = 2
				}
			case '{':
				opened = true
				depth++
			case '}':
				depth--
				if depth < 0 {
					return 0, fmt.Errorf("dependency %q has an unmatched closing brace", strings.TrimSpace(string(lines[start])))
				}
				if opened && depth == 0 {
					return i, nil
				}
			}
		}
	}
	if opened {
		return 0, fmt.Errorf("dependency value has an unclosed inline table")
	}
	return 0, fmt.Errorf("cannot safely locate dependency inline table")
}

func dependencyAssignmentIndex(lines [][]byte, name string) int {
	for i, line := range lines {
		content := strings.TrimSpace(strings.SplitN(string(line), "#", 2)[0])
		key, _, ok := strings.Cut(content, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if strings.HasPrefix(key, "\"") && strings.HasSuffix(key, "\"") {
			if decoded, err := strconv.Unquote(key); err == nil {
				key = decoded
			}
		} else if strings.HasPrefix(key, "'") && strings.HasSuffix(key, "'") {
			key = strings.Trim(key, "'")
		}
		if key == name {
			return i
		}
	}
	return -1
}
