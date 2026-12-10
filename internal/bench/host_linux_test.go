//go:build linux

package bench

import (
	"strings"
	"testing"
)

func TestParseCPUModelTrimsProcfsFieldNames(t *testing.T) {
	for _, test := range []struct {
		name string
		data string
		want string
	}{
		{name: "x86 model name with tab before colon", data: "processor : 0\nmodel name\t: Example CPU 8-Core\n", want: "Example CPU 8-Core"},
		{name: "ARM hardware field", data: "Processor : ARMv8\nHardware : Example ARM CPU\n", want: "Example ARM CPU"},
		{name: "missing model", data: "processor : 0\n", want: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := parseCPUModel(strings.NewReader(test.data)); got != test.want {
				t.Fatalf("parseCPUModel() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestParseMemoryBytesFromProcfs(t *testing.T) {
	if got, want := parseMemoryBytes(strings.NewReader("MemFree: 100 kB\nMemTotal: 32768 kB\n")), uint64(32768*1024); got != want {
		t.Fatalf("parseMemoryBytes() = %d, want %d", got, want)
	}
	if got := parseMemoryBytes(strings.NewReader("MemFree: 100 kB\n")); got != 0 {
		t.Fatalf("parseMemoryBytes() without MemTotal = %d, want 0", got)
	}
}
