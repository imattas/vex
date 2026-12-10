package stdlib

import "testing"

func TestLookupExposesImplementedModulesOnly(t *testing.T) {
	for path, alias := range map[string]string{
		"std/io":      "io",
		"std/math":    "math",
		"std/time":    "time",
		"std/testing": "testing",
		"std/crypto":  "crypto",
		"std/os":      "os",
		"std/fs":      "fs",
		"std/text":    "text",
	} {
		module, ok := Lookup(path)
		if !ok || module.Path != path || module.DefaultAlias != alias {
			t.Errorf("Lookup(%q) = %+v, %t; want default alias %q", path, module, ok, alias)
		}
	}
	for _, path := range []string{"std/fmt", "std/collections", "std/process", "std/path", "std/bytes", "std/unknown", "io"} {
		if module, ok := Lookup(path); ok {
			t.Errorf("Lookup(%q) = %+v, true; unsupported module must not be registered", path, module)
		}
	}
}
