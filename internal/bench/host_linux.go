//go:build linux

package bench

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

func hostOSVersion() string {
	output, err := exec.Command("uname", "-srvmo").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(output))
}

func hostDetails() (string, uint64) {
	model := ""
	if file, err := os.Open("/proc/cpuinfo"); err == nil {
		model = parseCPUModel(file)
		_ = file.Close()
	}
	var memory uint64
	if file, err := os.Open("/proc/meminfo"); err == nil {
		memory = parseMemoryBytes(file)
		_ = file.Close()
	}
	return model, memory
}

func parseCPUModel(input io.Reader) string {
	scanner := bufio.NewScanner(input)
	for scanner.Scan() {
		key, value, ok := strings.Cut(scanner.Text(), ":")
		key = strings.TrimSpace(key)
		if ok && (key == "model name" || key == "Hardware") {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func parseMemoryBytes(input io.Reader) uint64 {
	scanner := bufio.NewScanner(input)
	for scanner.Scan() {
		if strings.HasPrefix(scanner.Text(), "MemTotal:") {
			fields := strings.Fields(scanner.Text())
			if len(fields) >= 2 {
				if kib, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
					return kib * 1024
				}
			}
			return 0
		}
	}
	return 0
}

func peakRSS(state *os.ProcessState) uint64 {
	if state == nil {
		return 0
	}
	rusage, ok := state.SysUsage().(*syscall.Rusage)
	if !ok || rusage.Maxrss <= 0 {
		return 0
	}
	// Linux reports ru_maxrss in KiB.
	return uint64(rusage.Maxrss) * 1024
}
