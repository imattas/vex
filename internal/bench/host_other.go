//go:build !linux

package bench

import (
	"os"
	"os/exec"
	"strings"
)

func hostOSVersion() string {
	if os.Getenv("OS") == "Windows_NT" {
		output, err := exec.Command("cmd", "/c", "ver").Output()
		if err == nil {
			return strings.TrimSpace(string(output))
		}
	}
	return ""
}

func hostDetails() (string, uint64) { return os.Getenv("PROCESSOR_IDENTIFIER"), 0 }

// Peak RSS is not collected on hosts without the Linux wait4 resource fields.
func peakRSS(*os.ProcessState) uint64 { return 0 }
