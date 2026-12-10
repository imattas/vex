package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCollectVexFilesSkipsLocalArchiveCache(t *testing.T) {
	root := t.TempDir()
	wanted := filepath.Join(root, "src", "main.vx")
	unwanted := filepath.Join(root, ".vex", "packages", "digest", "src", "dependency.vx")
	for path, contents := range map[string]string{
		wanted:   "module app\n",
		unwanted: "module dependency\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	files, err := collectVexFiles([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0] != wanted {
		t.Fatalf("formatted files = %v, want only project source %s", files, wanted)
	}
}
