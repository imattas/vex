// Package sourcearchive validates and extracts content-addressed source archives.
package sourcearchive

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

const maxArchivePathBytes = 4096

// Limits bounds compressed input, extracted regular-file data, archive
// members, and symlink-resolution metadata. All values must be positive.
type Limits struct {
	MaxArchiveBytes  int64
	MaxExpandedBytes int64
	MaxEntries       int
}

// DefaultLimits is suitable for a single package source archive. Callers may
// choose tighter limits based on their package policy.
func DefaultLimits() Limits {
	return Limits{MaxArchiveBytes: 256 << 20, MaxExpandedBytes: 512 << 20, MaxEntries: 100_000}
}

// ExtractTarGz verifies the SHA-256 digest of a gzip-compressed tar archive,
// validates every member, extracts into a sibling staging directory, and
// installs the completed tree at destination. The destination must not exist.
// Callers must serialize concurrent installs to the same destination.
// Regular files, directories, and relative symlinks that resolve within the
// extraction root are supported. Hard links and special files are rejected.
func ExtractTarGz(input io.Reader, destination string, expectedSHA256 [sha256.Size]byte, limits Limits) error {
	if input == nil {
		return errors.New("source archive input is nil")
	}
	if err := validateLimits(limits); err != nil {
		return err
	}
	if strings.TrimSpace(destination) == "" {
		return errors.New("source archive destination is empty")
	}
	destination, err := filepath.Abs(destination)
	if err != nil {
		return fmt.Errorf("resolve source archive destination: %w", err)
	}
	base := filepath.Base(destination)
	if base == "." || base == string(filepath.Separator) || base == "" {
		return errors.New("source archive destination must name a new directory")
	}
	parent := filepath.Dir(destination)
	if info, statErr := os.Stat(parent); statErr != nil {
		return fmt.Errorf("source archive destination parent: %w", statErr)
	} else if !info.IsDir() {
		return errors.New("source archive destination parent is not a directory")
	}
	if _, statErr := os.Lstat(destination); statErr == nil {
		return errors.New("source archive destination already exists")
	} else if !os.IsNotExist(statErr) {
		return fmt.Errorf("inspect source archive destination: %w", statErr)
	}

	archiveFile, err := os.CreateTemp("", "vex-source-archive-*.tar.gz")
	if err != nil {
		return fmt.Errorf("create source archive spool: %w", err)
	}
	archivePath := archiveFile.Name()
	defer os.Remove(archivePath)
	hash := sha256.New()
	compressedBytes, err := io.Copy(io.MultiWriter(archiveFile, hash), io.LimitReader(input, limits.MaxArchiveBytes+1))
	if err != nil {
		_ = archiveFile.Close()
		return fmt.Errorf("read source archive: %w", err)
	}
	if compressedBytes > limits.MaxArchiveBytes {
		_ = archiveFile.Close()
		return fmt.Errorf("source archive exceeds compressed byte limit %d", limits.MaxArchiveBytes)
	}
	if err := archiveFile.Close(); err != nil {
		return fmt.Errorf("close source archive spool: %w", err)
	}
	if !bytes.Equal(hash.Sum(nil), expectedSHA256[:]) {
		return errors.New("source archive SHA-256 mismatch")
	}
	// The file was closed after writing so its contents and checksum are
	// finalized. Reopen it for decompression rather than relying on platform
	// behavior for seeking a closed file descriptor.
	archiveFile, err = os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("open verified source archive: %w", err)
	}
	defer archiveFile.Close()

	staging, err := os.MkdirTemp(parent, "."+base+".extract-*")
	if err != nil {
		return fmt.Errorf("create source archive staging directory: %w", err)
	}
	installed := false
	defer func() {
		if !installed {
			_ = os.RemoveAll(staging)
		}
	}()

	if err := extractVerifiedTarGz(archiveFile, staging, limits); err != nil {
		return err
	}
	if _, statErr := os.Lstat(destination); statErr == nil {
		return errors.New("source archive destination appeared during extraction")
	} else if !os.IsNotExist(statErr) {
		return fmt.Errorf("recheck source archive destination: %w", statErr)
	}
	if err := os.Rename(staging, destination); err != nil {
		return fmt.Errorf("install source archive: %w", err)
	}
	installed = true
	return nil
}

func validateLimits(limits Limits) error {
	if limits.MaxArchiveBytes <= 0 || limits.MaxExpandedBytes <= 0 || limits.MaxEntries <= 0 {
		return errors.New("source archive limits must all be positive")
	}
	if limits.MaxArchiveBytes == int64(^uint64(0)>>1) {
		return errors.New("source archive compressed byte limit is too large")
	}
	maxInt := int64(^uint(0) >> 1)
	if int64(limits.MaxEntries) > (maxInt-limits.MaxExpandedBytes-1025)/1024 {
		return errors.New("source archive expansion limits overflow")
	}
	return nil
}

type deferredLink struct {
	name   string
	target string
}

func extractVerifiedTarGz(archiveFile *os.File, staging string, limits Limits) error {
	if _, err := archiveFile.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind verified source archive: %w", err)
	}
	bufferedArchive := bufio.NewReader(archiveFile)
	compressed, err := gzip.NewReader(bufferedArchive)
	if err != nil {
		return fmt.Errorf("open source gzip stream: %w", err)
	}
	defer compressed.Close()
	compressed.Multistream(false)
	maxExpandedStream := limits.MaxExpandedBytes + int64(limits.MaxEntries)*1024 + 1024
	bounded := &io.LimitedReader{R: compressed, N: maxExpandedStream + 1}
	reader := tar.NewReader(bounded)
	seen := make(map[string]byte)
	seenFolded := make(map[string]string)
	descendants := make(map[string]int)
	links := make([]deferredLink, 0)
	directories := make(map[string]os.FileMode)
	var expanded int64
	entries := 0
	rootSeen := false
	for {
		header, nextErr := reader.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return fmt.Errorf("read source tar member: %w", nextErr)
		}
		entries++
		if entries > limits.MaxEntries {
			return fmt.Errorf("source archive exceeds member limit %d", limits.MaxEntries)
		}
		name, rootEntry, pathErr := normalizeArchivePath(header.Name)
		if pathErr != nil {
			return fmt.Errorf("unsafe source archive member %q: %w", header.Name, pathErr)
		}
		if rootEntry {
			if header.Typeflag != tar.TypeDir {
				return fmt.Errorf("source archive member %q names the extraction root", header.Name)
			}
			if rootSeen {
				return errors.New("duplicate source archive extraction-root entry")
			}
			rootSeen = true
			continue
		}
		if _, duplicate := seen[name]; duplicate {
			return fmt.Errorf("duplicate source archive path %q", name)
		}
		foldedName := foldArchivePath(name)
		if previous, alias := seenFolded[foldedName]; alias && previous != name {
			return fmt.Errorf("source archive paths %q and %q are case-insensitive aliases", previous, name)
		}
		if hasSymlinkAncestor(name, seen, seenFolded) {
			return fmt.Errorf("source archive path %q descends through a symlink", name)
		}
		seenFolded[foldedName] = name
		if header.Size < 0 {
			return fmt.Errorf("source archive member %q has a negative size", name)
		}
		if header.Mode < 0 {
			return fmt.Errorf("source archive member %q has a negative mode", name)
		}
		fullPath := filepath.Join(staging, filepath.FromSlash(name))
		switch header.Typeflag {
		case tar.TypeDir:
			if header.Size != 0 {
				return fmt.Errorf("source archive directory %q has data", name)
			}
			if err := os.MkdirAll(fullPath, 0700); err != nil {
				return fmt.Errorf("create source archive directory %q: %w", name, err)
			}
			directories[name] = sanitizeMode(header.Mode)
			seen[name] = header.Typeflag
			recordDescendants(name, descendants)
		case tar.TypeReg, tar.TypeRegA:
			if header.Size > limits.MaxExpandedBytes-expanded {
				return fmt.Errorf("source archive exceeds expanded byte limit %d", limits.MaxExpandedBytes)
			}
			if err := os.MkdirAll(filepath.Dir(fullPath), 0700); err != nil {
				return fmt.Errorf("create source archive parent for %q: %w", name, err)
			}
			file, createErr := os.OpenFile(fullPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if createErr != nil {
				return fmt.Errorf("create source archive file %q: %w", name, createErr)
			}
			written, copyErr := io.CopyN(file, reader, header.Size)
			closeErr := file.Close()
			if copyErr != nil {
				return fmt.Errorf("extract source archive file %q: %w", name, copyErr)
			}
			if written != header.Size {
				return fmt.Errorf("source archive file %q is truncated", name)
			}
			if closeErr != nil {
				return fmt.Errorf("close source archive file %q: %w", name, closeErr)
			}
			if err := os.Chmod(fullPath, sanitizeMode(header.Mode)); err != nil {
				return fmt.Errorf("set source archive file mode %q: %w", name, err)
			}
			expanded += header.Size
			seen[name] = header.Typeflag
			recordDescendants(name, descendants)
		case tar.TypeSymlink:
			if descendants[name] != 0 {
				return fmt.Errorf("source archive symlink %q is also used as a directory", name)
			}
			target, targetErr := normalizeSymlinkTarget(name, header.Linkname)
			if targetErr != nil {
				return fmt.Errorf("unsafe source archive symlink %q: %w", name, targetErr)
			}
			if header.Size != 0 {
				return fmt.Errorf("source archive symlink %q has data", name)
			}
			links = append(links, deferredLink{name: name, target: target})
			seen[name] = header.Typeflag
			recordDescendants(name, descendants)
		case tar.TypeLink:
			return fmt.Errorf("source archive hard link %q is unsupported", name)
		default:
			return fmt.Errorf("source archive member %q has unsupported type %d", name, header.Typeflag)
		}
	}
	if err := verifyZeroTarPadding(bounded); err != nil {
		return err
	}
	if bounded.N == 0 {
		return errors.New("source archive exceeds decompressed stream limit")
	}
	if _, err := bufferedArchive.Peek(1); err == nil {
		return errors.New("source archive has trailing gzip data")
	} else if !errors.Is(err, io.EOF) {
		return fmt.Errorf("check source archive trailer: %w", err)
	}
	if err := validateSymlinkTargets(links, limits.MaxArchiveBytes); err != nil {
		return err
	}
	for _, link := range links {
		linkPath := filepath.Join(staging, filepath.FromSlash(link.name))
		if err := os.MkdirAll(filepath.Dir(linkPath), 0700); err != nil {
			return fmt.Errorf("create source archive symlink parent for %q: %w", link.name, err)
		}
		if err := os.Symlink(filepath.FromSlash(link.target), linkPath); err != nil {
			return fmt.Errorf("create source archive symlink %q: %w", link.name, err)
		}
	}
	directoryNames := make([]string, 0, len(directories))
	for name := range directories {
		directoryNames = append(directoryNames, name)
	}
	sort.Slice(directoryNames, func(i, j int) bool {
		depthI := strings.Count(directoryNames[i], "/")
		depthJ := strings.Count(directoryNames[j], "/")
		if depthI == depthJ {
			return directoryNames[i] < directoryNames[j]
		}
		return depthI > depthJ
	})
	for _, name := range directoryNames {
		if err := os.Chmod(filepath.Join(staging, filepath.FromSlash(name)), directories[name]); err != nil {
			return fmt.Errorf("set source archive directory mode %q: %w", name, err)
		}
	}
	return nil
}

func verifyZeroTarPadding(reader io.Reader) error {
	buffer := make([]byte, 32*1024)
	for {
		count, err := reader.Read(buffer)
		for _, value := range buffer[:count] {
			if value != 0 {
				return errors.New("source tar has nonzero data after its end marker")
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("verify source gzip stream: %w", err)
		}
	}
}

func normalizeArchivePath(name string) (string, bool, error) {
	if name == "" || len(name) > maxArchivePathBytes || strings.ContainsAny(name, "\\:\x00") {
		return "", false, errors.New("empty, overlong, or non-portable path")
	}
	if strings.HasPrefix(name, "/") {
		return "", false, errors.New("absolute paths are not allowed")
	}
	clean := path.Clean(name)
	if clean == "." {
		return clean, true, nil
	}
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", false, errors.New("path escapes the extraction root")
	}
	if err := validatePortableComponents(clean); err != nil {
		return "", false, err
	}
	return clean, false, nil
}

func normalizeSymlinkTarget(name, target string) (string, error) {
	if target == "" || len(target) > maxArchivePathBytes || strings.ContainsAny(target, "\\:\x00") || strings.HasPrefix(target, "/") {
		return "", errors.New("empty, absolute, overlong, or non-portable target")
	}
	resolved := path.Clean(path.Join(path.Dir(name), target))
	if resolved == ".." || strings.HasPrefix(resolved, "../") {
		return "", errors.New("target escapes the extraction root")
	}
	for _, component := range strings.Split(target, "/") {
		if component == "" || component == "." || component == ".." {
			continue
		}
		if err := validatePortableComponent(component); err != nil {
			return "", err
		}
	}
	return target, nil
}

func validateSymlinkTargets(links []deferredLink, maxResolutionBytes int64) error {
	targets := make(map[string]string, len(links))
	foldedTargets := make(map[string]string, len(links))
	for _, link := range links {
		foldedName := foldArchivePath(link.name)
		if previous, duplicate := foldedTargets[foldedName]; duplicate && previous != link.name {
			return fmt.Errorf("unsafe source archive symlinks %q and %q have case-insensitive path aliases", previous, link.name)
		}
		targets[link.name] = link.target
		foldedTargets[foldedName] = link.name
	}
	const (
		resolving uint8 = iota + 1
		resolved
	)
	states := make(map[string]uint8, len(links))
	type resolvedSymlinkTarget struct {
		components []string
	}
	resolvedPaths := make(map[string]resolvedSymlinkTarget, len(links))
	var resolvedBytes int64
	type frame struct {
		name        string
		components  []string
		next        int
		stack       []string
		stackShared bool
		waitingOn   string
	}
	initialFrame := func(name, target string) frame {
		parent := path.Dir(name)
		var stack []string
		if parent != "." {
			stack = strings.Split(parent, "/")
		}
		return frame{name: name, components: strings.Split(target, "/"), stack: stack}
	}
	for _, root := range links {
		if states[root.name] == resolved {
			continue
		}
		states[root.name] = resolving
		frames := []frame{initialFrame(root.name, root.target)}
		for len(frames) != 0 {
			current := &frames[len(frames)-1]
			if current.waitingOn != "" {
				if states[current.waitingOn] != resolved {
					return fmt.Errorf("could not resolve source archive symlink %q", root.name)
				}
				cached := resolvedPaths[current.waitingOn]
				current.stack = cached.components
				current.stackShared = true
				current.waitingOn = ""
				continue
			}
			if current.next == len(current.components) {
				pathLength := 0
				for index, component := range current.stack {
					pathLength += len(component)
					if index != 0 {
						pathLength++
					}
				}
				if pathLength > maxArchivePathBytes {
					return fmt.Errorf("unsafe source archive symlink %q: resolved target is overlong", root.name)
				}
				resolutionCost := int64(pathLength) + int64(len(current.stack))*int64(strconv.IntSize/4)
				if resolutionCost > maxResolutionBytes-resolvedBytes {
					return errors.New("source archive symlink resolution exceeds its bounded metadata budget")
				}
				resolvedBytes += resolutionCost
				resolvedPaths[current.name] = resolvedSymlinkTarget{components: current.stack}
				states[current.name] = resolved
				frames = frames[:len(frames)-1]
				continue
			}
			component := current.components[current.next]
			current.next++
			switch component {
			case "", ".":
				continue
			case "..":
				if len(current.stack) == 0 {
					return fmt.Errorf("unsafe source archive symlink %q: target escapes extraction root", root.name)
				}
				current.stack = current.stack[:len(current.stack)-1]
				continue
			}
			candidateParts := make([]string, 0, len(current.stack)+1)
			candidateParts = append(candidateParts, current.stack...)
			candidateParts = append(candidateParts, component)
			candidate := strings.Join(candidateParts, "/")
			if _, isLink := targets[candidate]; !isLink {
				if alias, isCaseInsensitiveAlias := foldedTargets[foldArchivePath(candidate)]; isCaseInsensitiveAlias {
					return fmt.Errorf("unsafe source archive symlink %q: target refers to symlink %q through a case-insensitive path alias", root.name, alias)
				}
				if current.stackShared {
					current.stack = append([]string(nil), current.stack...)
					current.stackShared = false
				}
				current.stack = append(current.stack, component)
				continue
			}
			switch states[candidate] {
			case resolving:
				return fmt.Errorf("unsafe source archive symlink %q: target contains a symlink cycle", root.name)
			case resolved:
				cached := resolvedPaths[candidate]
				current.stack = cached.components
				current.stackShared = true
			default:
				current.waitingOn = candidate
				states[candidate] = resolving
				frames = append(frames, initialFrame(candidate, targets[candidate]))
			}
		}
	}
	return nil
}

// foldArchivePath gives paths the same Unicode simple-fold equivalence used by
// strings.EqualFold, while preserving separators. It lets archive validation
// reject a link lookup that Windows could resolve to a differently-cased link.
func foldArchivePath(name string) string {
	var folded strings.Builder
	folded.Grow(len(name))
	for _, character := range name {
		minimum := character
		for next := unicode.SimpleFold(character); next != character; next = unicode.SimpleFold(next) {
			if next < minimum {
				minimum = next
			}
		}
		folded.WriteRune(minimum)
	}
	return folded.String()
}

func validatePortableComponents(name string) error {
	for _, component := range strings.Split(name, "/") {
		if err := validatePortableComponent(component); err != nil {
			return err
		}
	}
	return nil
}

func validatePortableComponent(component string) error {
	if component == "" || strings.ContainsAny(component, "<>\"|?*") || strings.HasSuffix(component, ".") || strings.HasSuffix(component, " ") {
		return errors.New("path contains a non-portable component")
	}
	for _, character := range component {
		if character < 0x20 {
			return errors.New("path contains a control character")
		}
	}
	deviceName := strings.ToUpper(strings.SplitN(component, ".", 2)[0])
	switch deviceName {
	case "CON", "PRN", "AUX", "NUL":
		return errors.New("path contains a reserved device name")
	}
	if len(deviceName) == 4 {
		prefix, number := deviceName[:3], deviceName[3]
		if (prefix == "COM" || prefix == "LPT") && number >= '1' && number <= '9' {
			return errors.New("path contains a reserved device name")
		}
	}
	return nil
}

func hasSymlinkAncestor(name string, entries map[string]byte, foldedEntries map[string]string) bool {
	for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
		if entries[parent] == tar.TypeSymlink {
			return true
		}
		if original, ok := foldedEntries[foldArchivePath(parent)]; ok && entries[original] == tar.TypeSymlink {
			return true
		}
	}
	return false
}

func recordDescendants(name string, descendants map[string]int) {
	for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
		descendants[parent]++
	}
}

func sanitizeMode(mode int64) os.FileMode {
	return os.FileMode(mode) & 0777
}
