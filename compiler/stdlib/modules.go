// Package stdlib describes the standard-library modules exposed by the
// compiler. It is metadata only; implementations remain in compiler/runtime
// code until versioned Vex sources are available.
package stdlib

type Module struct {
	Path         string
	DefaultAlias string
	Kind         Kind
}

type Kind uint8

const (
	IO Kind = iota + 1
	Math
	Time
	Testing
	Crypto
	OS
	Filesystem
	Text
)

var modules = map[string]Module{
	"std/io":      {Path: "std/io", DefaultAlias: "io", Kind: IO},
	"std/math":    {Path: "std/math", DefaultAlias: "math", Kind: Math},
	"std/time":    {Path: "std/time", DefaultAlias: "time", Kind: Time},
	"std/testing": {Path: "std/testing", DefaultAlias: "testing", Kind: Testing},
	"std/crypto":  {Path: "std/crypto", DefaultAlias: "crypto", Kind: Crypto},
	"std/os":      {Path: "std/os", DefaultAlias: "os", Kind: OS},
	"std/fs":      {Path: "std/fs", DefaultAlias: "fs", Kind: Filesystem},
	"std/text":    {Path: "std/text", DefaultAlias: "text", Kind: Text},
}

// Lookup returns metadata only for modules implemented by this compiler.
func Lookup(path string) (Module, bool) {
	module, ok := modules[path]
	return module, ok
}
