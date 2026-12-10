package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
	"vex/compiler/sema"
)

type projectManifest struct {
	Package struct {
		Name    string `toml:"name"`
		Version string `toml:"version"`
		Edition string `toml:"edition"`
	} `toml:"package"`
	Dependencies map[string]dependencyManifest `toml:"dependencies"`
	Build        struct {
		Optimization *int `toml:"optimization"`
	} `toml:"build"`
	Compiler struct {
		Limits struct {
			GenericEnumInstances           *int `toml:"generic_enum_instances"`
			GenericStructInstances         *int `toml:"generic_struct_instances"`
			GenericInstantiationDepth      *int `toml:"generic_instantiation_depth"`
			GenericFunctionSpecializations *int `toml:"generic_function_specializations"`
		} `toml:"limits"`
	} `toml:"compiler"`
}

type dependencyManifest struct {
	Path    string `toml:"path"`
	Version string `toml:"version"`
}

var packageNamePattern = regexp.MustCompile(`^[a-z][a-z0-9]*(?:-[a-z0-9]+)*$`)

const (
	maxConfiguredGenericInstances               = 16384
	maxConfiguredGenericInstantiationDepth      = 256
	maxConfiguredGenericFunctionSpecializations = 16384
)

func (manifest projectManifest) semanticCheckOptions() sema.CheckOptions {
	options := sema.CheckOptions{}
	if value := manifest.Compiler.Limits.GenericEnumInstances; value != nil {
		options.MaxGenericEnumInstances = *value
	}
	if value := manifest.Compiler.Limits.GenericStructInstances; value != nil {
		options.MaxGenericStructInstances = *value
	}
	if value := manifest.Compiler.Limits.GenericInstantiationDepth; value != nil {
		options.MaxGenericInstantiationDepth = *value
	}
	if value := manifest.Compiler.Limits.GenericFunctionSpecializations; value != nil {
		options.MaxGenericFunctionSpecializations = *value
	}
	return options
}

func readProjectManifest(path string) (projectManifest, error) {
	var manifest projectManifest
	info, err := os.Lstat(path)
	if err != nil {
		return manifest, fmt.Errorf("inspect manifest: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return manifest, fmt.Errorf("manifest must be a regular file, not a symbolic link")
	}
	metadata, err := toml.DecodeFile(path, &manifest)
	if err != nil {
		return manifest, fmt.Errorf("parse manifest: %w", err)
	}
	if err := validateProjectManifest(manifest, metadata); err != nil {
		return manifest, err
	}
	return manifest, nil
}

func validateProjectManifest(manifest projectManifest, metadata toml.MetaData) error {
	if undecoded := metadata.Undecoded(); len(undecoded) != 0 {
		return fmt.Errorf("unknown manifest key %q", undecoded[0])
	}
	if !packageNamePattern.MatchString(manifest.Package.Name) || manifest.Package.Name == "std" {
		return fmt.Errorf("[package].name must be a lowercase package name")
	}
	if _, ok := parseSemanticVersion(manifest.Package.Version); !ok {
		return fmt.Errorf("[package].version must be a semantic version")
	}
	if manifest.Package.Edition != "2026" {
		return fmt.Errorf("unsupported package edition %q (supported: 2026)", manifest.Package.Edition)
	}
	for _, name := range sortedDependencyNames(manifest.Dependencies) {
		dependency := manifest.Dependencies[name]
		if !packageNamePattern.MatchString(name) {
			return fmt.Errorf("dependency name %q must be a lowercase package name", name)
		}
		if name == "std" {
			return fmt.Errorf("dependency name %q is reserved", name)
		}
		if dependency.Path == "" || filepath.IsAbs(dependency.Path) {
			return fmt.Errorf("dependency %q must specify a relative path", name)
		}
		if filepath.Clean(dependency.Path) == "." {
			return fmt.Errorf("dependency %q path must name a separate package directory", name)
		}
		if dependency.Version != "" && !validVersionRequirement(dependency.Version) {
			return fmt.Errorf("dependency %q version must be an exact semantic version or a caret requirement such as ^1.2.0", name)
		}
	}
	if manifest.Build.Optimization != nil && (*manifest.Build.Optimization < 0 || *manifest.Build.Optimization > 3) {
		return fmt.Errorf("[build].optimization must be between 0 and 3")
	}
	limits := manifest.Compiler.Limits
	for _, limit := range []struct {
		name  string
		value *int
		max   int
	}{
		{"generic_enum_instances", limits.GenericEnumInstances, maxConfiguredGenericInstances},
		{"generic_struct_instances", limits.GenericStructInstances, maxConfiguredGenericInstances},
		{"generic_instantiation_depth", limits.GenericInstantiationDepth, maxConfiguredGenericInstantiationDepth},
		{"generic_function_specializations", limits.GenericFunctionSpecializations, maxConfiguredGenericFunctionSpecializations},
	} {
		if limit.value != nil && (*limit.value < 1 || *limit.value > limit.max) {
			return fmt.Errorf("[compiler.limits].%s must be between 1 and %d", limit.name, limit.max)
		}
	}
	return nil
}

func resolveProjectDependencies(root string) (map[string]string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve project root: %w", err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("resolve project root: %w", err)
	}
	rootManifest, err := readProjectManifest(filepath.Join(root, "vex.toml"))
	if err != nil {
		return nil, err
	}
	type packageIdentity struct{ version, root string }
	identities := map[string]packageIdentity{rootManifest.Package.Name: {rootManifest.Package.Version, root}}
	roots := make(map[string]string)
	active := make(map[string]bool)
	visited := make(map[string]bool)
	var visit func(string, projectManifest, int) error
	visit = func(packageRoot string, manifest projectManifest, depth int) error {
		if depth > 64 {
			return fmt.Errorf("dependency graph exceeds 64 packages")
		}
		if active[packageRoot] {
			return fmt.Errorf("local dependency cycle includes %s", packageRoot)
		}
		if visited[packageRoot] {
			return nil
		}
		active[packageRoot] = true
		defer delete(active, packageRoot)
		for _, name := range sortedDependencyNames(manifest.Dependencies) {
			dependency := manifest.Dependencies[name]
			dependencyRoot := filepath.Clean(filepath.Join(packageRoot, dependency.Path))
			canonical, resolveErr := filepath.EvalSymlinks(dependencyRoot)
			if resolveErr != nil {
				return fmt.Errorf("dependency %q path %q: %w", name, dependency.Path, resolveErr)
			}
			if canonical != dependencyRoot {
				return fmt.Errorf("dependency %q path %q traverses a symbolic link", name, dependency.Path)
			}
			info, statErr := os.Lstat(dependencyRoot)
			if statErr != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("dependency %q path %q must be a directory", name, dependency.Path)
			}
			dependencyManifest, manifestErr := readProjectManifest(filepath.Join(dependencyRoot, "vex.toml"))
			if manifestErr != nil {
				return fmt.Errorf("dependency %q manifest: %w", name, manifestErr)
			}
			if dependencyManifest.Package.Name != name {
				return fmt.Errorf("dependency key %q does not match package name %q", name, dependencyManifest.Package.Name)
			}
			if dependency.Version != "" && !versionSatisfiesRequirement(dependencyManifest.Package.Version, dependency.Version) {
				return fmt.Errorf("dependency %q version %s does not satisfy %s", name, dependencyManifest.Package.Version, dependency.Version)
			}
			if old, exists := identities[name]; exists && (old.version != dependencyManifest.Package.Version || old.root != dependencyRoot) {
				return fmt.Errorf("conflicting local dependency identity for %q", name)
			}
			identities[name] = packageIdentity{dependencyManifest.Package.Version, dependencyRoot}
			sourceRoot := filepath.Join(dependencyRoot, "src")
			sourceInfo, sourceErr := os.Lstat(sourceRoot)
			if sourceErr != nil || !sourceInfo.IsDir() || sourceInfo.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("dependency %q must have a regular src directory", name)
			}
			roots[name] = sourceRoot
			if err := visit(dependencyRoot, dependencyManifest, depth+1); err != nil {
				return err
			}
		}
		visited[packageRoot] = true
		return nil
	}
	if err := visit(root, rootManifest, 0); err != nil {
		return nil, err
	}
	return roots, nil
}

func sortedDependencyNames(dependencies map[string]dependencyManifest) []string {
	names := make([]string, 0, len(dependencies))
	for name := range dependencies {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// projectSource resolves a project directory or vex.toml path to the
// conventional src/main.vx entry file. Source-file arguments remain supported.
func projectSource(path string) (string, error) {
	source, _, err := resolveProjectSource(path)
	return source, err
}

func resolveProjectSource(path string) (string, string, error) {
	if path == "" {
		path = "."
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", "", fmt.Errorf("resolve project path: %w", err)
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return "", "", fmt.Errorf("inspect project path %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", "", fmt.Errorf("project path %s must not be a symbolic link", path)
	}
	if info.IsDir() {
		return projectEntry(abs)
	}
	if filepath.Base(abs) == "vex.toml" {
		if !info.Mode().IsRegular() {
			return "", "", fmt.Errorf("manifest %s must be a regular file", abs)
		}
		return projectEntry(filepath.Dir(abs))
	}
	if !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("source path %s must be a regular file", abs)
	}
	for sourceDir := filepath.Dir(abs); sourceDir != filepath.Dir(sourceDir); sourceDir = filepath.Dir(sourceDir) {
		base := filepath.Base(sourceDir)
		if base != "src" && base != "tests" {
			continue
		}
		projectRoot := filepath.Dir(sourceDir)
		if _, err := os.Lstat(filepath.Join(projectRoot, "vex.toml")); err != nil {
			continue
		}
		_, canonicalRoot, err := projectEntry(projectRoot)
		if err != nil {
			return "", "", err
		}
		canonicalSource, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return "", "", fmt.Errorf("resolve project source: %w", err)
		}
		relative, err := filepath.Rel(filepath.Join(canonicalRoot, base), canonicalSource)
		if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative) {
			return canonicalSource, canonicalRoot, nil
		}
		return "", "", fmt.Errorf("source %s is outside project src directory", abs)
	}
	return abs, "", nil
}

func projectEntry(root string) (string, string, error) {
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", "", fmt.Errorf("resolve project directory: %w", err)
	}
	manifest := filepath.Join(root, "vex.toml")
	manifestInfo, err := os.Lstat(manifest)
	if err != nil {
		return "", "", fmt.Errorf("project manifest %s is required: %w", manifest, err)
	}
	if !manifestInfo.Mode().IsRegular() {
		return "", "", fmt.Errorf("project manifest %s must be a regular file", manifest)
	}
	if _, err := readProjectManifest(manifest); err != nil {
		return "", "", fmt.Errorf("project manifest %s: %w", manifest, err)
	}
	sourceDir := filepath.Join(root, "src")
	sourceInfo, err := os.Lstat(sourceDir)
	if err != nil {
		return "", "", fmt.Errorf("inspect project source directory: %w", err)
	}
	if !sourceInfo.IsDir() || sourceInfo.Mode()&os.ModeSymlink != 0 {
		return "", "", fmt.Errorf("project source path %s must be a directory, not a symbolic link", sourceDir)
	}
	entry := filepath.Join(sourceDir, "main.vx")
	entryInfo, err := os.Lstat(entry)
	if err != nil {
		return "", "", fmt.Errorf("project entry source %s is required: %w", entry, err)
	}
	if !entryInfo.Mode().IsRegular() || entryInfo.Mode()&os.ModeSymlink != 0 {
		return "", "", fmt.Errorf("project entry source %s must be a regular file, not a symbolic link", entry)
	}
	return entry, root, nil
}
