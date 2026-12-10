package runtime_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestExpectPanicChecksStatusAndOptionalExactDiagnostic(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the panic helper is a Bash script")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is unavailable")
	}
	_, testFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not locate panic helper test source")
	}
	dir := t.TempDir()
	program := filepath.Join(dir, "panic.sh")
	if err := os.WriteFile(program, []byte("#!/usr/bin/env bash\nprintf '%s\\n' 'vex: runtime safety check 1 failed' >&2\nexit 101\n"), 0700); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(filepath.Dir(testFile), "expect-panic.sh")
	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{name: "exact diagnostic", args: []string{program, "--expect", "vex: runtime safety check 1 failed"}, want: 0},
		{name: "legacy diagnostic presence", args: []string{program}, want: 0},
		{name: "wrong diagnostic", args: []string{program, "--expect", "vex: different"}, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command := exec.Command(bash, append([]string{helper}, tc.args...)...)
			output, err := command.CombinedOutput()
			got := 0
			if err != nil {
				if exit, ok := err.(*exec.ExitError); ok {
					got = exit.ExitCode()
				} else {
					t.Fatal(err)
				}
			}
			if got != tc.want {
				t.Fatalf("helper exit=%d, want %d; output=%s", got, tc.want, strings.TrimSpace(string(output)))
			}
		})
	}
}
