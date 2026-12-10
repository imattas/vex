package linker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"

	runtimeabi "vex/compiler/runtime"
)

const cacheMagic = "VEXC1\n"
const maxCacheArtifactBytes = 1 << 30

// CompileLLVMWithOptimizationCached reuses a validated native artifact when
// its complete caller-supplied toolchain identity and compilation inputs match.
// An unavailable or damaged cache is treated as a miss and never blocks builds.
func CompileLLVMWithOptimizationCached(ctx context.Context, runner Runner, clang string, ir []byte, output string, optimization int, cacheDir, toolchainIdentity string) (cacheHit bool, err error) {
	return CompileLLVMWithOptimizationCachedAndSanitizer(ctx, runner, clang, ir, output, optimization, cacheDir, toolchainIdentity, false)
}

// CompileLLVMWithOptimizationCachedAndSanitizer keeps instrumented and
// uninstrumented outputs in distinct cache entries.
func CompileLLVMWithOptimizationCachedAndSanitizer(ctx context.Context, runner Runner, clang string, ir []byte, output string, optimization int, cacheDir, toolchainIdentity string, addressSanitizer bool) (cacheHit bool, err error) {
	if optimization < 0 || optimization > 3 {
		return false, fmt.Errorf("unknown optimization level %d", optimization)
	}
	if runner == nil {
		runner = ExecRunner{}
	}
	if addressSanitizer {
		toolchainIdentity += "\nsanitizer=address"
	}
	key := buildCacheKey(ir, optimization, toolchainIdentity)
	cacheRoot, usable := prepareCacheDirectory(cacheDir)
	if usable {
		entry := filepath.Join(cacheRoot, key+".vexc")
		if info, statErr := os.Lstat(entry); statErr == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 && info.Size() > 0 && info.Size() <= maxCacheArtifactBytes+1024 {
			if encoded, readErr := os.ReadFile(entry); readErr == nil {
				if artifact, valid := decodeCacheEntry(encoded, key); valid {
					if installErr := installCachedArtifact(output, artifact); installErr == nil {
						return true, nil
					}
				}
			}
		}
	}
	if err := CompileLLVMWithOptimizationAndSanitizer(ctx, runner, clang, ir, output, optimization, addressSanitizer); err != nil {
		return false, err
	}
	if usable {
		artifact, readErr := os.ReadFile(output)
		if readErr == nil {
			if encoded, encodeErr := encodeCacheEntry(key, artifact); encodeErr == nil {
				_ = writeCacheEntry(cacheRoot, key, encoded)
			}
		}
	}
	return false, nil
}

func buildCacheKey(ir []byte, optimization int, toolchainIdentity string) string {
	h := sha256.New()
	_ = writeCacheFrame(h, "llvm-ir", ir)
	_ = writeCacheFrame(h, "optimization", []byte(fmt.Sprint(optimization)))
	_ = writeCacheFrame(h, "toolchain", []byte(toolchainIdentity))
	_ = writeCacheFrame(h, "runtime-abi", []byte(fmt.Sprint(runtimeabi.ABIVersion)))
	_ = writeCacheFrame(h, "runtime-source", runtimeabi.Source)
	_ = writeCacheFrame(h, "runtime-header", runtimeabi.Header)
	return hex.EncodeToString(h.Sum(nil))
}

func encodeCacheEntry(key string, artifact []byte) ([]byte, error) {
	if len(artifact) == 0 || len(artifact) > maxCacheArtifactBytes {
		return nil, fmt.Errorf("native artifact size is outside cache limits")
	}
	digest := sha256.Sum256(artifact)
	var out bytes.Buffer
	out.WriteString(cacheMagic)
	out.WriteString(key)
	out.WriteByte('\n')
	out.WriteString(hex.EncodeToString(digest[:]))
	out.WriteByte('\n')
	var size [8]byte
	binary.BigEndian.PutUint64(size[:], uint64(len(artifact)))
	out.Write(size[:])
	out.Write(artifact)
	return out.Bytes(), nil
}

func decodeCacheEntry(encoded []byte, expectedKey string) ([]byte, bool) {
	if !bytes.HasPrefix(encoded, []byte(cacheMagic)) {
		return nil, false
	}
	rest := encoded[len(cacheMagic):]
	keyEnd := bytes.IndexByte(rest, '\n')
	if keyEnd < 0 || string(rest[:keyEnd]) != expectedKey {
		return nil, false
	}
	rest = rest[keyEnd+1:]
	digestEnd := bytes.IndexByte(rest, '\n')
	if digestEnd < 0 || digestEnd != sha256.Size*2 {
		return nil, false
	}
	wantDigest, err := hex.DecodeString(string(rest[:digestEnd]))
	if err != nil {
		return nil, false
	}
	rest = rest[digestEnd+1:]
	if len(rest) < 8 {
		return nil, false
	}
	size := binary.BigEndian.Uint64(rest[:8])
	artifact := rest[8:]
	if size == 0 || size > maxCacheArtifactBytes || size != uint64(len(artifact)) {
		return nil, false
	}
	actualDigest := sha256.Sum256(artifact)
	if !bytes.Equal(wantDigest, actualDigest[:]) {
		return nil, false
	}
	return artifact, true
}

func prepareCacheDirectory(path string) (string, bool) {
	if path == "" {
		return "", false
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	volume := filepath.VolumeName(abs)
	current := volume + string(filepath.Separator)
	remainder := strings.TrimPrefix(abs, current)
	if volume == "" {
		current = string(filepath.Separator)
		remainder = strings.TrimPrefix(abs, current)
	}
	for _, component := range strings.Split(remainder, string(filepath.Separator)) {
		if component == "" {
			continue
		}
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			if err := os.Mkdir(current, 0755); err != nil {
				return "", false
			}
			info, err = os.Lstat(current)
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", false
		}
	}
	return abs, true
}

func installCachedArtifact(output string, artifact []byte) error {
	dir := filepath.Dir(output)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".vex-cache-hit-*.tmp")
	if err != nil {
		return err
	}
	temporary := f.Name()
	defer os.Remove(temporary)
	if _, err := f.Write(artifact); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(temporary, 0755); err != nil {
		return err
	}
	return os.Rename(temporary, output)
}

func writeCacheEntry(cacheRoot, key string, encoded []byte) error {
	path := filepath.Join(cacheRoot, key+".vexc")
	f, err := os.CreateTemp(cacheRoot, ".vex-cache-*.tmp")
	if err != nil {
		return err
	}
	temporary := f.Name()
	defer os.Remove(temporary)
	if _, err := io.Copy(f, bytes.NewReader(encoded)); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(temporary, 0644); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

func writeCacheFrame(h hash.Hash, name string, value []byte) error {
	var size [8]byte
	binary.BigEndian.PutUint64(size[:], uint64(len(name)))
	if _, err := h.Write(size[:]); err != nil {
		return err
	}
	if _, err := h.Write([]byte(name)); err != nil {
		return err
	}
	binary.BigEndian.PutUint64(size[:], uint64(len(value)))
	if _, err := h.Write(size[:]); err != nil {
		return err
	}
	_, err := h.Write(value)
	return err
}
