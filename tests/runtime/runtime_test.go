package runtime_test

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestNativeRuntimeFixtures(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("native Vex backend currently targets Linux x86-64")
	}
	if _, err := exec.LookPath("clang"); err != nil {
		t.Fatalf("native runtime fixtures require clang: %v", err)
	}
	vex := filepath.Join(t.TempDir(), "vex")
	build := exec.Command("go", "build", "-o", vex, "../../cmd/vex")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build vex: %v\n%s", err, output)
	}
	smoke := exec.Command("bash", "smoke-linux.sh", vex)
	output, err := smoke.CombinedOutput()
	if err != nil {
		t.Fatalf("native runtime fixtures: %v\n%s", err, output)
	}
	t.Logf("native runtime fixtures passed:\n%s", output)
}
