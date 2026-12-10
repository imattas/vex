// Package bench records process-level samples for supported Vex toolchain
// cases. It intentionally does not interpret these samples as frontend-only
// timings.
package bench

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"flag"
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

type config struct {
	mode, vex, source, root, output string
	samples, warmup                 int
}

// Defaults supplies the project and CLI executable used when callers omit the
// corresponding command-line flags.
type Defaults struct {
	Vex, Source, Root string
}

type sample struct {
	ElapsedNS    int64  `json:"elapsed_ns"`
	PeakRSSBytes uint64 `json:"peak_rss_bytes,omitempty"`
}

type summary struct {
	MedianNS int64 `json:"median_ns"`
	P95NS    int64 `json:"p95_ns"`
}

type result struct {
	SchemaVersion int           `json:"schema_version"`
	Metric        string        `json:"metric"`
	Method        string        `json:"method"`
	CreatedUTC    string        `json:"created_utc"`
	Command       []string      `json:"command"`
	Source        sourceInfo    `json:"source"`
	Environment   environment   `json:"environment"`
	WarmupCount   int           `json:"warmup_count"`
	SampleCount   int           `json:"sample_count"`
	CacheState    string        `json:"cache_state"`
	Samples       []sample      `json:"samples"`
	Elapsed       summary       `json:"elapsed"`
	PeakRSSBytes  uint64        `json:"peak_rss_bytes,omitempty"`
	Artifact      *artifactInfo `json:"artifact,omitempty"`
	Notes         []string      `json:"notes"`
}

type sourceInfo struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int    `json:"bytes"`
	Lines  int    `json:"lines"`
}

type environment struct {
	OS           string `json:"os"`
	OSVersion    string `json:"os_version,omitempty"`
	Architecture string `json:"architecture"`
	CPUModel     string `json:"cpu_model,omitempty"`
	LogicalCPUs  int    `json:"logical_cpus"`
	MemoryBytes  uint64 `json:"memory_total_bytes,omitempty"`
	GoVersion    string `json:"go_version"`
	VexVersion   string `json:"vex_version,omitempty"`
	ClangVersion string `json:"clang_version,omitempty"`
	LLVMVersion  string `json:"llvm_version,omitempty"`
	Commit       string `json:"commit,omitempty"`
	DirtyTree    *bool  `json:"dirty_tree,omitempty"`
}

type artifactInfo struct {
	StrippedBytes uint64   `json:"stripped_bytes"`
	DynamicDeps   []string `json:"dynamic_dependencies,omitempty"`
}

//go:embed assets/minimal.vx
var minimalStartupProgram []byte

// Run parses benchmark options and writes one JSON result record. A nil
// Defaults value uses the standalone harness defaults.
func Run(args []string, defaults Defaults, stdout io.Writer) error {
	if defaults.Root == "" {
		defaults.Root = "."
	}
	if defaults.Source == "" {
		defaults.Source = "examples/sum.vx"
	}
	cfg := config{}
	if stdout == nil {
		stdout = os.Stdout
	}
	flags := flag.NewFlagSet("bench", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	flags.StringVar(&cfg.mode, "mode", "check", "benchmark mode: check, build, or startup-size")
	flags.StringVar(&cfg.vex, "vex", defaults.Vex, "path to a prebuilt vex CLI executable")
	flags.StringVar(&cfg.source, "source", defaults.Source, "source file used by check/build modes")
	flags.StringVar(&cfg.root, "root", defaults.Root, "project root and command working directory")
	flags.StringVar(&cfg.output, "output", "", "JSON result path (default: benchmark-results/<UTC timestamp>.json)")
	flags.IntVar(&cfg.samples, "samples", 30, "number of timed samples")
	flags.IntVar(&cfg.warmup, "warmup", 3, "number of untimed warmup commands")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected benchmark argument %q", flags.Arg(0))
	}
	return execute(cfg, stdout)
}

func execute(cfg config, stdout io.Writer) error {
	if cfg.mode != "check" && cfg.mode != "build" && cfg.mode != "startup-size" {
		return fmt.Errorf("unsupported mode %q (choose check, build, or startup-size)", cfg.mode)
	}
	if cfg.samples < 1 || cfg.warmup < 0 {
		return fmt.Errorf("samples must be positive and warmup must not be negative")
	}
	root, err := filepath.Abs(cfg.root)
	if err != nil {
		return err
	}
	cfg.root = root
	if cfg.vex == "" {
		return fmt.Errorf("--vex is required; build the CLI before measuring it")
	}
	if !filepath.IsAbs(cfg.vex) {
		cfg.vex = filepath.Join(root, cfg.vex)
	}
	vexPath, err := filepath.Abs(cfg.vex)
	if err != nil {
		return err
	}
	cfg.vex = vexPath
	if _, err := os.Stat(cfg.vex); err != nil {
		return fmt.Errorf("Vex CLI %q: %w", cfg.vex, err)
	}
	if cfg.mode == "startup-size" && (runtime.GOOS != "linux" || runtime.GOARCH != "amd64") {
		return fmt.Errorf("startup-size requires Linux x86-64, the current native target")
	}

	sourcePath := filepath.Join(root, filepath.Clean(cfg.source))
	if filepath.IsAbs(cfg.source) {
		sourcePath = filepath.Clean(cfg.source)
	}
	if cfg.mode == "startup-size" {
		fixtureDir, err := os.MkdirTemp("", "vex-bench-fixture-")
		if err != nil {
			return fmt.Errorf("create startup fixture directory: %w", err)
		}
		defer os.RemoveAll(fixtureDir)
		sourcePath = filepath.Join(fixtureDir, "minimal.vx")
		if err := os.WriteFile(sourcePath, minimalStartupProgram, 0600); err != nil {
			return fmt.Errorf("write startup fixture: %w", err)
		}
	}
	info, err := readSource(sourcePath, root)
	if err != nil {
		return err
	}
	command, artifact, cleanup, err := prepareCommand(cfg, sourcePath)
	if err != nil {
		return err
	}
	defer cleanup()
	recordedCommand := sanitizeCommand(command, cfg.mode, cfg.vex, sourcePath, info.Path)

	commandIndex := 0
	samples, err := collectTimedSamples(cfg.warmup, cfg.samples, func() (sample, error) {
		commandIndex++
		args := command
		if cfg.mode == "build" {
			args = append([]string(nil), command...)
			args[len(args)-1] = filepath.Join(filepath.Dir(command[len(command)-1]), fmt.Sprintf("sample-%03d", commandIndex))
		}
		return runTimed(args, cfg.root)
	})
	if err != nil {
		return err
	}
	values := make([]int64, len(samples))
	var peakRSS uint64
	for i, item := range samples {
		values[i] = item.ElapsedNS
		if item.PeakRSSBytes > peakRSS {
			peakRSS = item.PeakRSSBytes
		}
	}
	metadata := collectEnvironment(cfg.root, cfg.vex)
	res := result{
		SchemaVersion: 1,
		Metric:        metricName(cfg.mode),
		Method:        methodDescription(cfg.mode, cfg.warmup),
		CreatedUTC:    time.Now().UTC().Format(time.RFC3339Nano),
		Command:       recordedCommand,
		Source:        info,
		Environment:   metadata,
		WarmupCount:   cfg.warmup,
		SampleCount:   len(samples),
		CacheState:    "warmup_then_repeated; OS caches uncontrolled",
		Samples:       samples,
		Elapsed:       summarize(values),
		PeakRSSBytes:  peakRSS,
		Artifact:      artifact,
		Notes: []string{
			"Process-level wall time includes CLI startup, source loading, and the selected command.",
			"No cold-cache claim is made; warmup commands run first and OS caches are not controlled.",
			"Peak RSS is collected from child process resource usage where the host exposes it; zero means unavailable.",
			"Measurements are raw observations and do not indicate that any design target is met.",
		},
	}
	return writeResult(stdout, cfg.output, cfg.root, res)
}

func sanitizeCommand(command []string, mode, vexPath, sourcePath, sourceIdentity string) []string {
	result := append([]string(nil), command...)
	for index, arg := range result {
		switch {
		case arg == vexPath:
			result[index] = "vex"
		case arg == sourcePath:
			result[index] = sourceIdentity
		case mode == "build" && index == len(result)-1:
			result[index] = "<fresh-output-path>"
		case mode == "startup-size" && index == 0:
			result[index] = "<embedded-minimal-executable>"
		}
	}
	return result
}

func prepareCommand(cfg config, sourcePath string) ([]string, *artifactInfo, func(), error) {
	switch cfg.mode {
	case "check":
		return []string{cfg.vex, "check", sourcePath}, nil, func() {}, nil
	case "build":
		tmp, err := os.MkdirTemp("", "vex-bench-build-")
		if err != nil {
			return nil, nil, func() {}, err
		}
		out := filepath.Join(tmp, "program")
		return []string{cfg.vex, "build", sourcePath, "--profile=debug", "--no-cache", "--out", out}, nil, func() { _ = os.RemoveAll(tmp) }, nil
	case "startup-size":
		tmp, err := os.MkdirTemp("", "vex-bench-startup-")
		if err != nil {
			return nil, nil, func() {}, err
		}
		out := filepath.Join(tmp, "program")
		cmd := exec.Command(cfg.vex, "build", sourcePath, "--no-cache", "--out", out, "--profile=release")
		cmd.Dir = cfg.root
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			_ = os.RemoveAll(tmp)
			return nil, nil, func() {}, fmt.Errorf("prepare startup executable: %w: %s", err, strings.TrimSpace(stderr.String()))
		}
		stripped := filepath.Join(tmp, "program.stripped")
		strip := exec.Command("strip", "--strip-all", "-o", stripped, out)
		if output, err := strip.CombinedOutput(); err != nil {
			_ = os.RemoveAll(tmp)
			return nil, nil, func() {}, fmt.Errorf("strip startup executable: %w: %s", err, strings.TrimSpace(string(output)))
		}
		stat, err := os.Stat(stripped)
		if err != nil {
			_ = os.RemoveAll(tmp)
			return nil, nil, func() {}, err
		}
		deps := dynamicDependencies(stripped)
		return []string{stripped}, &artifactInfo{StrippedBytes: uint64(stat.Size()), DynamicDeps: deps}, func() { _ = os.RemoveAll(tmp) }, nil
	default:
		return nil, nil, func() {}, fmt.Errorf("unsupported mode %q", cfg.mode)
	}
}

func runTimed(args []string, dir string) (sample, error) {
	started := time.Now()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	err := cmd.Run()
	item := sample{ElapsedNS: time.Since(started).Nanoseconds(), PeakRSSBytes: peakRSS(cmd.ProcessState)}
	if err != nil {
		return sample{}, fmt.Errorf("command %q failed: %w", args, err)
	}
	return item, nil
}

func collectTimedSamples(warmup, count int, run func() (sample, error)) ([]sample, error) {
	for i := 0; i < warmup; i++ {
		if _, err := run(); err != nil {
			return nil, fmt.Errorf("warmup %d: %w", i+1, err)
		}
	}
	samples := make([]sample, 0, count)
	for i := 0; i < count; i++ {
		item, err := run()
		if err != nil {
			return nil, fmt.Errorf("sample %d: %w", i+1, err)
		}
		samples = append(samples, item)
	}
	return samples, nil
}

func summarize(values []int64) summary {
	ordered := append([]int64(nil), values...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i] < ordered[j] })
	if len(ordered) == 0 {
		return summary{}
	}
	median := ordered[len(ordered)/2]
	if len(ordered)%2 == 0 {
		median = ordered[len(ordered)/2-1] + (ordered[len(ordered)/2]-ordered[len(ordered)/2-1])/2
	}
	p95Index := (95*len(ordered)+99)/100 - 1 // nearest-rank percentile
	return summary{MedianNS: median, P95NS: ordered[p95Index]}
}

func readSource(path, root string) (sourceInfo, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return sourceInfo{}, fmt.Errorf("read benchmark source: %w", err)
	}
	hash := sha256.Sum256(data)
	lines := 0
	if len(data) > 0 {
		lines = bytes.Count(data, []byte{'\n'})
		if data[len(data)-1] != '\n' {
			lines++
		}
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return sourceInfo{}, err
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return sourceInfo{}, err
	}
	rel, err := filepath.Rel(rootAbs, abs)
	if err != nil {
		return sourceInfo{}, err
	}
	identity := filepath.ToSlash(rel)
	if rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		identity = "external/" + filepath.Base(abs)
	}
	return sourceInfo{Path: identity, SHA256: hex.EncodeToString(hash[:]), Bytes: len(data), Lines: lines}, nil
}

func collectEnvironment(root, vexPath string) environment {
	env := environment{OS: runtime.GOOS, OSVersion: hostOSVersion(), Architecture: runtime.GOARCH, LogicalCPUs: runtime.NumCPU(), GoVersion: runtime.Version()}
	if output, err := exec.Command(vexPath, "version").Output(); err == nil {
		for _, line := range strings.Split(string(output), "\n") {
			if strings.HasPrefix(line, "vex ") {
				env.VexVersion = strings.TrimSpace(strings.TrimPrefix(line, "vex "))
			}
		}
	}
	if output, err := exec.Command("clang", "--version").Output(); err == nil {
		lines := strings.Split(string(output), "\n")
		if len(lines) > 0 {
			env.ClangVersion = strings.TrimSpace(lines[0])
		}
	}
	if output, err := exec.Command("llvm-config", "--version").Output(); err == nil {
		env.LLVMVersion = strings.TrimSpace(string(output))
	}
	if output, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output(); err == nil {
		env.Commit = strings.TrimSpace(string(output))
		if status, err := exec.Command("git", "-C", root, "status", "--porcelain").Output(); err == nil {
			dirty := len(bytes.TrimSpace(status)) != 0
			env.DirtyTree = &dirty
		}
	}
	env.CPUModel, env.MemoryBytes = hostDetails()
	return env
}

func metricName(mode string) string {
	switch mode {
	case "check":
		return "cli_check_wall_time_process_inclusive"
	case "build":
		return "cli_build_wall_time_fresh_output"
	case "startup-size":
		return "minimal_process_startup_and_stripped_size"
	default:
		return mode
	}
}

func methodDescription(mode string, warmup int) string {
	if mode == "startup-size" {
		return "Build once before timing in release profile, strip the output, then measure direct launch through process exit."
	}
	if mode == "build" {
		return fmt.Sprintf("Run vex build in a new process with native artifact caching disabled and a distinct output path for each command; %d untimed warmups; OS caches are uncontrolled.", warmup)
	}
	return fmt.Sprintf("Run the selected CLI command in a new process for each sample; %d untimed warmups; OS caches are uncontrolled.", warmup)
}

func writeResult(stdout io.Writer, path, root string, res result) error {
	data, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if path == "" {
		path = filepath.Join("benchmark-results", time.Now().UTC().Format("20060102T150405Z")+".json")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "wrote %s (%s median=%s p95=%s, %d samples)\n", path, res.Metric, time.Duration(res.Elapsed.MedianNS), time.Duration(res.Elapsed.P95NS), len(res.Samples))
	return nil
}

func dynamicDependencies(path string) []string {
	output, err := exec.Command("ldd", path).Output()
	if err != nil {
		return nil
	}
	var deps []string
	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && line != "statically linked" {
			deps = append(deps, line)
		}
	}
	return deps
}
