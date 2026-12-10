// Package runtime provides the versioned C runtime source used by native links.
package runtime

import _ "embed"

// ABIVersion changes whenever compiler/runtime call contracts change.
const ABIVersion = 10

// Source is linked into every generated native executable.
//
//go:embed runtime_source.txt
var Source []byte

//go:embed runtime.h
var Header []byte
