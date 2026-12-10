package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

type projectLock struct {
	Version          int             `toml:"version"`
	RootName         string          `toml:"root_name"`
	RootVersion      string          `toml:"root_version"`
	RootDependencies []string        `toml:"root_dependencies"`
	Packages         []lockedPackage `toml:"package"`
}

type lockedPackage struct {
	Name            string   `toml:"name"`
	Version         string   `toml:"version"`
	Source          string   `toml:"source"`
	Path            string   `toml:"path"`
	Checksum        string   `toml:"checksum"`
	ArchiveChecksum string   `toml:"archive_checksum,omitempty"`
	Dependencies    []string `toml:"dependencies"`
}

const (
	maxLockedSourceFiles = 2048
	maxLockedSourceBytes = 64 << 20
	maxLockedSourceDepth = 64
)

func syncProjectLock(root string, locked bool) error {
	if _, err := resolveProjectDependencies(root); err != nil {
		return err
	}
	expected, err := buildProjectLock(root)
	if err != nil {
		return err
	}
	var encoded bytes.Buffer
	if err := toml.NewEncoder(&encoded).Encode(expected); err != nil {
		return fmt.Errorf("encode lockfile: %w", err)
	}
	path := filepath.Join(root, "vex.lock")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		if locked {
			return fmt.Errorf("lockfile vex.lock is required by --locked; run vex update")
		}
		return writeAtomic(path, encoded.Bytes(), 0644)
	}
	if err != nil {
		return fmt.Errorf("inspect lockfile: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("lockfile %s must be a regular file, not a symbolic link", path)
	}
	var current projectLock
	metadata, decodeErr := toml.DecodeFile(path, &current)
	if decodeErr == nil && len(metadata.Undecoded()) == 0 && reflect.DeepEqual(current, expected) {
		return nil
	}
	if locked {
		return fmt.Errorf("lockfile vex.lock does not match the current dependency graph; run vex update")
	}
	return writeAtomic(path, encoded.Bytes(), 0644)
}

func buildProjectLock(root string) (projectLock, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return projectLock{}, fmt.Errorf("resolve project root: %w", err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return projectLock{}, fmt.Errorf("resolve project root: %w", err)
	}
	manifest, err := readProjectManifest(filepath.Join(root, "vex.toml"))
	if err != nil {
		return projectLock{}, err
	}
	lock := projectLock{Version: 1, RootName: manifest.Package.Name, RootVersion: manifest.Package.Version}
	seen := make(map[string]bool)
	var visit func(string, projectManifest) error
	visit = func(packageRoot string, packageManifest projectManifest) error {
		for _, name := range sortedDependencyNames(packageManifest.Dependencies) {
			spec := packageManifest.Dependencies[name]
			dependencyRoot, err := filepath.EvalSymlinks(filepath.Clean(filepath.Join(packageRoot, spec.Path)))
			if err != nil {
				return fmt.Errorf("resolve dependency %q: %w", name, err)
			}
			dependencyManifest, err := readProjectManifest(filepath.Join(dependencyRoot, "vex.toml"))
			if err != nil {
				return fmt.Errorf("dependency %q manifest: %w", name, err)
			}
			if dependencyManifest.Package.Name != name {
				return fmt.Errorf("dependency key %q does not match package name %q", name, dependencyManifest.Package.Name)
			}
			ref := packageReference(name, dependencyManifest.Package.Version)
			if packageRoot == root {
				lock.RootDependencies = append(lock.RootDependencies, ref)
			}
			if seen[dependencyRoot] {
				continue
			}
			seen[dependencyRoot] = true
			relativePath, err := filepath.Rel(root, dependencyRoot)
			if err != nil {
				return fmt.Errorf("record dependency path: %w", err)
			}
			checksum, err := packageSourceChecksum(dependencyRoot)
			if err != nil {
				return fmt.Errorf("checksum dependency %q: %w", name, err)
			}
			archiveChecksum, err := packageArchiveChecksum(dependencyRoot)
			if err != nil {
				return fmt.Errorf("read dependency %q archive identity: %w", name, err)
			}
			entry := lockedPackage{
				Name: name, Version: dependencyManifest.Package.Version,
				Source: "path", Path: filepath.ToSlash(relativePath), Checksum: "sha256:" + checksum,
				ArchiveChecksum: archiveChecksum,
			}
			for _, childName := range sortedDependencyNames(dependencyManifest.Dependencies) {
				childPath := filepath.Clean(filepath.Join(dependencyRoot, dependencyManifest.Dependencies[childName].Path))
				childManifest, err := readProjectManifest(filepath.Join(childPath, "vex.toml"))
				if err != nil {
					return fmt.Errorf("dependency %q manifest: %w", childName, err)
				}
				entry.Dependencies = append(entry.Dependencies, packageReference(childName, childManifest.Package.Version))
			}
			lock.Packages = append(lock.Packages, entry)
			if err := visit(dependencyRoot, dependencyManifest); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(root, manifest); err != nil {
		return projectLock{}, err
	}
	sort.Strings(lock.RootDependencies)
	sort.Slice(lock.Packages, func(i, j int) bool {
		if lock.Packages[i].Name != lock.Packages[j].Name {
			return lock.Packages[i].Name < lock.Packages[j].Name
		}
		if lock.Packages[i].Version != lock.Packages[j].Version {
			return lock.Packages[i].Version < lock.Packages[j].Version
		}
		return lock.Packages[i].Path < lock.Packages[j].Path
	})
	return lock, nil
}

func packageArchiveChecksum(root string) (string, error) {
	markerPath := filepath.Join(root, archiveCacheMarker)
	info, err := os.Lstat(markerPath)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("archive cache marker must be a regular file")
	}
	data, err := os.ReadFile(markerPath)
	if err != nil {
		return "", err
	}
	digest := strings.TrimSpace(string(data))
	if len(digest) != sha256.Size*2 {
		return "", fmt.Errorf("archive cache marker has an invalid SHA-256 digest")
	}
	decoded, err := hex.DecodeString(digest)
	if err != nil || len(decoded) != sha256.Size {
		return "", fmt.Errorf("archive cache marker has an invalid SHA-256 digest")
	}
	return "sha256:" + strings.ToLower(digest), nil
}

func packageReference(name, version string) string { return name + "@" + version }

func packageSourceChecksum(root string) (string, error) {
	manifestPath := filepath.Join(root, "vex.toml")
	manifest, err := os.ReadFile(manifestPath)
	if err != nil {
		return "", err
	}
	files := []struct {
		name string
		data []byte
	}{{name: "vex.toml", data: manifest}}
	if len(manifest) > maxLockedSourceBytes {
		return "", fmt.Errorf("manifest exceeds lockfile source byte limit")
	}
	totalBytes := int64(len(manifest))
	sourceFiles := 0
	sourceRoot := filepath.Join(root, "src")
	info, err := os.Lstat(sourceRoot)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("src must be a regular directory")
	}
	err = filepath.WalkDir(sourceRoot, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("source tree contains symbolic link %s", path)
		}
		relativeToSource, err := filepath.Rel(sourceRoot, path)
		if err != nil {
			return err
		}
		if strings.Count(relativeToSource, string(filepath.Separator)) >= maxLockedSourceDepth {
			return fmt.Errorf("source tree exceeds lockfile directory depth limit")
		}
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".vx" {
			return nil
		}
		fileInfo, err := entry.Info()
		if err != nil {
			return err
		}
		if !fileInfo.Mode().IsRegular() {
			return fmt.Errorf("source entry %s is not a regular file", path)
		}
		sourceFiles++
		if sourceFiles > maxLockedSourceFiles {
			return fmt.Errorf("source tree exceeds lockfile file count limit")
		}
		if fileInfo.Size() < 0 || totalBytes+fileInfo.Size() > maxLockedSourceBytes {
			return fmt.Errorf("source tree exceeds lockfile source byte limit")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if int64(len(data))+totalBytes > maxLockedSourceBytes {
			return fmt.Errorf("source tree exceeds lockfile source byte limit")
		}
		totalBytes += int64(len(data))
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files = append(files, struct {
			name string
			data []byte
		}{name: filepath.ToSlash(relative), data: data})
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	h := sha256.New()
	for _, file := range files {
		if err := writeHashFrame(h, file.name, file.data); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func writeHashFrame(h hash.Hash, name string, data []byte) error {
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(name)))
	if _, err := h.Write(length[:]); err != nil {
		return err
	}
	if _, err := h.Write([]byte(name)); err != nil {
		return err
	}
	binary.BigEndian.PutUint64(length[:], uint64(len(data)))
	if _, err := h.Write(length[:]); err != nil {
		return err
	}
	_, err := h.Write(data)
	return err
}
