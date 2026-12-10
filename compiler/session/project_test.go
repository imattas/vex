package session

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestCompileModuleCombinesSiblingFilesAndKeepsDiagnosticSources(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	helperPath := filepath.Join(dir, "helper.vx")
	if err := os.WriteFile(mainPath, []byte("module app\nfn main() -> i32 { return answer() }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	helper := []byte("module app\nfn answer() -> i32 { return missing }\n")
	if err := os.WriteFile(helperPath, helper, 0600); err != nil {
		t.Fatal(err)
	}
	files, _, ds := CompileModuleFile(mainPath)
	if len(ds) != 1 || ds[0].Code != "VX-T008" {
		t.Fatalf("diagnostics: %+v", ds)
	}
	if ds[0].Span.File != helperPath {
		t.Fatalf("diagnostic source = %q, want %q", ds[0].Span.File, helperPath)
	}
	if file, ok := files.Get(helperPath); !ok || string(file.Text) != string(helper) {
		t.Fatalf("source set does not contain diagnostic file: ok=%v file=%+v", ok, file)
	}
}

func TestCompileModuleIgnoresDifferentModulesInSiblingDirectory(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.vx")
	if err := os.WriteFile(mainPath, []byte("module app\nfn main() -> i32 { return 42 }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "unrelated.vx"), []byte("module other\nfn broken() -> i32 { return missing }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, ir, ds := CompileModuleFile(mainPath)
	if len(ds) != 0 || !bytes.Contains(ir, []byte("define i32 @main(i32 %argc, ptr %argv)")) {
		t.Fatalf("unrelated sibling affected module compile: diagnostics=%+v IR=%s", ds, ir)
	}
}
