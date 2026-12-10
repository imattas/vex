package mir

import (
	"encoding/json"
	"testing"
)

func TestStringLenOpcodeJSONAndVerifierShape(t *testing.T) {
	encoded, err := json.Marshal(OpStringLen)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `"string_len"` {
		t.Fatalf("OpStringLen JSON = %s, want %q", encoded, `"string_len"`)
	}
	module := Module{Functions: []Function{{
		Name: "byte_length", Result: "u64", Params: []Param{{Name: "value", Type: "str"}}, Locals: []Local{{Name: "value", Type: "str"}},
		Blocks: []Block{{Instructions: []Instruction{
			{Dest: 0, Op: OpParameter, Type: "str", Slot: 0, Left: -1, Right: -1},
			{Dest: 1, Op: OpStringLen, Type: "u64", Left: 0, Right: -1, Slot: -1},
		}, Terminator: Terminator{Op: TermReturn, Value: 1, Then: -1, Else: -1}}},
	}}}
	module.Functions[0].RootMaps = ComputeRootMaps(module.Functions[0], nil, nil)
	if diagnostics := Verify(&module); len(diagnostics) != 0 {
		t.Fatalf("valid string_len instruction rejected: %+v", diagnostics)
	}
	module.Functions[0].Blocks[0].Instructions[1].Type = "i64"
	if diagnostics := Verify(&module); !hasVerifyCode(diagnostics, "VX-MV076") {
		t.Fatalf("string_len with wrong result type accepted: %+v", diagnostics)
	}
}

func TestVerifyRequiresExactlyOneCallTarget(t *testing.T) {
	base := Module{Functions: []Function{{
		Name: "main", Result: "void",
		Blocks: []Block{{
			Instructions: []Instruction{{
				Dest: -1, Op: OpCall, Type: "void", Left: -1, Right: -1, Slot: -1,
			}},
			Terminator: Terminator{Op: TermReturn, Value: -1, Then: -1, Else: -1},
		}},
	}}}
	if diagnostics := Verify(&base); !hasVerifyCode(diagnostics, "VX-MV013") {
		t.Fatalf("call with no target should fail verification: %+v", diagnostics)
	}

	conflicting := base
	conflicting.Functions = append([]Function(nil), base.Functions...)
	conflicting.Functions[0].Blocks = append([]Block(nil), base.Functions[0].Blocks...)
	conflicting.Functions[0].Blocks[0].Instructions = append([]Instruction(nil), base.Functions[0].Blocks[0].Instructions...)
	conflicting.Functions = append(conflicting.Functions, Function{
		Name: "target", Result: "void",
		Blocks: []Block{{Terminator: Terminator{Op: TermReturn, Value: -1, Then: -1, Else: -1}}},
	})
	conflicting.Functions[0].Blocks[0].Instructions[0].Callee = "target"
	conflicting.Functions[0].Blocks[0].Instructions[0].Left = 0
	if diagnostics := Verify(&conflicting); !hasVerifyCode(diagnostics, "VX-MV013") {
		t.Fatalf("call with both direct and indirect targets should fail verification: %+v", diagnostics)
	}
}

func TestVerifyAcceptsDirectAndIndirectCallTargets(t *testing.T) {
	module := Module{Functions: []Function{
		{
			Name: "target", Result: "void",
			Blocks: []Block{{Terminator: Terminator{Op: TermReturn, Value: -1, Then: -1, Else: -1}}},
		},
		{
			Name: "main", Result: "void",
			Blocks: []Block{{
				Instructions: []Instruction{
					{Dest: 0, Op: OpFunctionRef, Type: "fn()->void", Text: "target", Left: -1, Right: -1, Slot: -1},
					{Dest: -1, Op: OpCall, Type: "void", Callee: "target", Left: -1, Right: -1, Slot: -1, Safepoint: true},
					{Dest: -1, Op: OpCall, Type: "void", Left: 0, Right: -1, Slot: -1, Safepoint: true},
				},
				Terminator: Terminator{Op: TermReturn, Value: -1, Then: -1, Else: -1},
			}},
		},
	}}
	for index := range module.Functions {
		module.Functions[index].RootMaps = ComputeRootMaps(module.Functions[index], nil, nil)
	}
	if diagnostics := Verify(&module); len(diagnostics) != 0 {
		t.Fatalf("valid direct and indirect calls should pass verification: %+v", diagnostics)
	}
}

func TestVerifyRejectsUnsupportedPrintlnType(t *testing.T) {
	module := Module{
		Structs: []Struct{{Name: "Point", Fields: []Field{{Name: "x", Type: "i32"}}}},
		Functions: []Function{{
			Name: "main", Result: "void", Params: []Param{{Name: "point", Type: "Point"}},
			Blocks: []Block{{Instructions: []Instruction{
				{Dest: 0, Op: OpParameter, Type: "Point", Slot: 0},
				{Dest: -1, Op: OpCall, Type: "void", Callee: "io.println", Left: -1, Args: []int{0}, Safepoint: true},
			}, Terminator: Terminator{Op: TermReturn, Value: -1, Then: -1, Else: -1}}},
		}},
	}
	module.Functions[0].RootMaps = ComputeRootMaps(module.Functions[0], map[string]Struct{"Point": module.Structs[0]}, nil)
	if diagnostics := Verify(&module); !hasVerifyCode(diagnostics, "VX-M033") {
		t.Fatalf("println of a nominal value should fail verification: %+v", diagnostics)
	}
}

func TestVerifyRestrictsReadSomeToMutableByteSlices(t *testing.T) {
	result := Enum{Name: "Result<u64, i32>", Variants: []string{"Ok", "Err"}, VariantFields: [][]Field{
		{{Name: "value", Type: "u64"}}, {{Name: "error", Type: "i32"}},
	}}
	module := Module{Enums: []Enum{result}, Functions: []Function{{
		Name: "read", Result: "void", Params: []Param{{Name: "buffer", Type: "[]mut u8"}}, Locals: []Local{{Name: "buffer", Type: "[]mut u8"}},
		Blocks: []Block{{Instructions: []Instruction{
			{Dest: 0, Op: OpParameter, Type: "[]mut u8", Slot: 0},
			{Dest: 1, Op: OpCall, Type: "Result<u64, i32>", Callee: "io.read_some", Left: -1, Args: []int{0}, Safepoint: true},
		}, Terminator: Terminator{Op: TermReturn, Value: -1, Then: -1, Else: -1}}},
	}}}
	module.Functions[0].RootMaps = ComputeRootMaps(module.Functions[0], nil, nil)
	if diagnostics := Verify(&module); len(diagnostics) != 0 {
		t.Fatalf("valid read_some call rejected: %+v", diagnostics)
	}
	module.Functions[0].Params[0].Type = "[]u8"
	module.Functions[0].Locals[0].Type = "[]u8"
	module.Functions[0].Blocks[0].Instructions[0].Type = "[]u8"
	module.Functions[0].RootMaps = ComputeRootMaps(module.Functions[0], nil, nil)
	if diagnostics := Verify(&module); !hasVerifyCode(diagnostics, "VX-M033") {
		t.Fatalf("read_some accepted a read-only byte slice: %+v", diagnostics)
	}
}

func TestVerifyFSReadFileCallShape(t *testing.T) {
	result := Enum{Name: "Result<[]u8, i32>", Variants: []string{"Ok", "Err"}, VariantFields: [][]Field{
		{{Name: "value", Type: "[]u8"}}, {{Name: "error", Type: "i32"}},
	}}
	module := Module{Enums: []Enum{result}, Functions: []Function{{
		Name: "read", Result: "void", Params: []Param{{Name: "path", Type: "[]u8"}, {Name: "limit", Type: "u64"}},
		Locals: []Local{{Name: "path", Type: "[]u8"}, {Name: "limit", Type: "u64"}},
		Blocks: []Block{{Instructions: []Instruction{
			{Dest: 0, Op: OpParameter, Type: "[]u8", Slot: 0},
			{Dest: 1, Op: OpParameter, Type: "u64", Slot: 1},
			{Dest: 2, Op: OpCall, Type: "Result<[]u8, i32>", Callee: "fs.read_file", Left: -1, Args: []int{0, 1}, Safepoint: true},
		}, Terminator: Terminator{Op: TermReturn, Value: -1, Then: -1, Else: -1}}},
	}}}
	module.Functions[0].RootMaps = ComputeRootMaps(module.Functions[0], nil, nil)
	if diagnostics := Verify(&module); len(diagnostics) != 0 {
		t.Fatalf("valid fs.read_file call rejected: %+v", diagnostics)
	}
	module.Functions[0].Params[1].Type = "i32"
	module.Functions[0].Blocks[0].Instructions[1].Type = "i32"
	module.Functions[0].RootMaps = ComputeRootMaps(module.Functions[0], nil, nil)
	if diagnostics := Verify(&module); !hasVerifyCode(diagnostics, "VX-M033") {
		t.Fatalf("fs.read_file accepted a signed size limit: %+v", diagnostics)
	}
}

func TestVerifyFSWriteFileCallShape(t *testing.T) {
	result := Enum{Name: "Result<void, i32>", Variants: []string{"Ok", "Err"}, VariantFields: [][]Field{{}, {{Name: "error", Type: "i32"}}}}
	module := Module{Enums: []Enum{result}, Functions: []Function{{
		Name: "write", Result: "void", Params: []Param{{Name: "path", Type: "[]u8"}, {Name: "data", Type: "[]u8"}},
		Locals: []Local{{Name: "path", Type: "[]u8"}, {Name: "data", Type: "[]u8"}},
		Blocks: []Block{{Instructions: []Instruction{
			{Dest: 0, Op: OpParameter, Type: "[]u8", Slot: 0},
			{Dest: 1, Op: OpParameter, Type: "[]u8", Slot: 1},
			{Dest: 2, Op: OpCall, Type: "Result<void, i32>", Callee: "fs.write_file", Left: -1, Args: []int{0, 1}, Safepoint: true},
		}, Terminator: Terminator{Op: TermReturn, Value: -1, Then: -1, Else: -1}}},
	}}}
	module.Functions[0].RootMaps = ComputeRootMaps(module.Functions[0], nil, nil)
	if diagnostics := Verify(&module); len(diagnostics) != 0 {
		t.Fatalf("valid fs.write_file call rejected: %+v", diagnostics)
	}
	module.Functions[0].Blocks[0].Instructions[2].Type = "i32"
	if diagnostics := Verify(&module); !hasVerifyCode(diagnostics, "VX-M033") {
		t.Fatalf("fs.write_file accepted a non-Result result: %+v", diagnostics)
	}
	module.Functions[0].Blocks[0].Instructions[2].Type = "Result<void, i32>"
	module.Functions[0].Blocks[0].Instructions[2].Safepoint = false
	module.Functions[0].RootMaps = ComputeRootMaps(module.Functions[0], nil, nil)
	if diagnostics := Verify(&module); !hasVerifyCode(diagnostics, "VX-M033") {
		t.Fatalf("fs.write_file without a safepoint accepted: %+v", diagnostics)
	}
}

func TestVerifyFSRemoveFileCallShape(t *testing.T) {
	result := Enum{Name: "Result<void, i32>", Variants: []string{"Ok", "Err"}, VariantFields: [][]Field{{}, {{Name: "error", Type: "i32"}}}}
	module := Module{Enums: []Enum{result}, Functions: []Function{{
		Name: "remove", Result: "void", Params: []Param{{Name: "path", Type: "[]u8"}}, Locals: []Local{{Name: "path", Type: "[]u8"}},
		Blocks: []Block{{Instructions: []Instruction{
			{Dest: 0, Op: OpParameter, Type: "[]u8", Slot: 0},
			{Dest: 1, Op: OpCall, Type: "Result<void, i32>", Callee: "fs.remove_file", Left: -1, Args: []int{0}, Safepoint: true},
		}, Terminator: Terminator{Op: TermReturn, Value: -1, Then: -1, Else: -1}}},
	}}}
	module.Functions[0].RootMaps = ComputeRootMaps(module.Functions[0], nil, nil)
	if diagnostics := Verify(&module); len(diagnostics) != 0 {
		t.Fatalf("valid fs.remove_file call rejected: %+v", diagnostics)
	}
	module.Functions[0].Blocks[0].Instructions[1].Safepoint = false
	module.Functions[0].RootMaps = ComputeRootMaps(module.Functions[0], nil, nil)
	if diagnostics := Verify(&module); !hasVerifyCode(diagnostics, "VX-M033") {
		t.Fatalf("fs.remove_file without a safepoint accepted: %+v", diagnostics)
	}
}

func TestVerifyStdIOWriteAllStderrShape(t *testing.T) {
	result := Enum{Name: "Result<void, i32>", Variants: []string{"Ok", "Err"}, VariantFields: [][]Field{
		{}, {{Name: "error", Type: "i32"}},
	}}
	module := Module{Enums: []Enum{result}, Functions: []Function{{
		Name: "write", Result: "void", Params: []Param{{Name: "text", Type: "str"}}, Locals: []Local{{Name: "text", Type: "str"}},
		Blocks: []Block{{Instructions: []Instruction{
			{Dest: 0, Op: OpParameter, Type: "str", Slot: 0},
			{Dest: 1, Op: OpCall, Type: "Result<void, i32>", Callee: "io.write_all_stderr", Left: -1, Args: []int{0}, Safepoint: true},
		}, Terminator: Terminator{Op: TermReturn, Value: -1, Then: -1, Else: -1}}},
	}}}
	module.Functions[0].RootMaps = ComputeRootMaps(module.Functions[0], nil, nil)
	if diagnostics := Verify(&module); len(diagnostics) != 0 {
		t.Fatalf("valid write_all_stderr call rejected: %+v", diagnostics)
	}
	module.Functions[0].Params[0].Type = "i32"
	module.Functions[0].Locals[0].Type = "i32"
	module.Functions[0].Blocks[0].Instructions[0].Type = "i32"
	module.Functions[0].RootMaps = ComputeRootMaps(module.Functions[0], nil, nil)
	if diagnostics := Verify(&module); !hasVerifyCode(diagnostics, "VX-M033") {
		t.Fatalf("write_all_stderr accepted a non-string argument: %+v", diagnostics)
	}
}

func TestVerifyStdIOWriteAllBytesShape(t *testing.T) {
	result := Enum{Name: "Result<void, i32>", Variants: []string{"Ok", "Err"}, VariantFields: [][]Field{
		{}, {{Name: "error", Type: "i32"}},
	}}
	module := Module{Enums: []Enum{result}, Functions: []Function{{
		Name: "write", Result: "void", Params: []Param{{Name: "bytes", Type: "[]u8"}}, Locals: []Local{{Name: "bytes", Type: "[]u8"}},
		Blocks: []Block{{Instructions: []Instruction{
			{Dest: 0, Op: OpParameter, Type: "[]u8", Slot: 0},
			{Dest: 1, Op: OpCall, Type: "Result<void, i32>", Callee: "io.write_all_bytes", Left: -1, Args: []int{0}, Safepoint: true},
		}, Terminator: Terminator{Op: TermReturn, Value: -1, Then: -1, Else: -1}}},
	}}}
	module.Functions[0].RootMaps = ComputeRootMaps(module.Functions[0], nil, nil)
	if diagnostics := Verify(&module); len(diagnostics) != 0 {
		t.Fatalf("valid write_all_bytes call rejected: %+v", diagnostics)
	}
	module.Functions[0].Params[0].Type = "str"
	module.Functions[0].Locals[0].Type = "str"
	module.Functions[0].Blocks[0].Instructions[0].Type = "str"
	module.Functions[0].RootMaps = ComputeRootMaps(module.Functions[0], nil, nil)
	if diagnostics := Verify(&module); !hasVerifyCode(diagnostics, "VX-M033") {
		t.Fatalf("write_all_bytes accepted a non-byte slice: %+v", diagnostics)
	}
}

func TestVerifyStdOSArgumentIntrinsicShapes(t *testing.T) {
	option := Enum{Name: "Option<[]u8>", Variants: []string{"Some", "None"}, VariantFields: [][]Field{
		{{Name: "value", Type: "[]u8"}}, {},
	}}
	module := Module{Enums: []Enum{option}, Functions: []Function{{
		Name: "argument", Result: "void", Params: []Param{{Name: "index", Type: "u64"}, {Name: "name", Type: "[]u8"}}, Locals: []Local{{Name: "index", Type: "u64"}, {Name: "name", Type: "[]u8"}},
		Blocks: []Block{{Instructions: []Instruction{
			{Dest: 0, Op: OpParameter, Type: "u64", Slot: 0},
			{Dest: 1, Op: OpParameter, Type: "[]u8", Slot: 1},
			{Dest: 2, Op: OpCall, Type: "u64", Callee: "os.argument_count", Left: -1, Safepoint: true},
			{Dest: 3, Op: OpCall, Type: "Option<[]u8>", Callee: "os.argument", Left: -1, Args: []int{0}, Safepoint: true},
			{Dest: 4, Op: OpCall, Type: "Option<[]u8>", Callee: "os.environment", Left: -1, Args: []int{1}, Safepoint: true},
		}, Terminator: Terminator{Op: TermReturn, Value: -1, Then: -1, Else: -1}}},
	}}}
	module.Functions[0].RootMaps = ComputeRootMaps(module.Functions[0], nil, nil)
	if diagnostics := Verify(&module); len(diagnostics) != 0 {
		t.Fatalf("valid std.os argument calls rejected: %+v", diagnostics)
	}
	module.Functions[0].Blocks[0].Instructions[2].Type = "i32"
	if diagnostics := Verify(&module); !hasVerifyCode(diagnostics, "VX-M033") {
		t.Fatalf("argument_count accepted a non-u64 result: %+v", diagnostics)
	}
	module.Functions[0].Blocks[0].Instructions[2].Type = "u64"
	module.Functions[0].Blocks[0].Instructions[4].Type = "i32"
	if diagnostics := Verify(&module); !hasVerifyCode(diagnostics, "VX-M033") {
		t.Fatalf("environment accepted a non-option result: %+v", diagnostics)
	}
}

func TestVerifyRestrictsRandomBytesToMutableByteSlices(t *testing.T) {
	result := Enum{Name: "Result<void, i32>", Variants: []string{"Ok", "Err"}, VariantFields: [][]Field{
		{}, {{Name: "error", Type: "i32"}},
	}}
	module := Module{Enums: []Enum{result}, Functions: []Function{{
		Name: "fill", Result: "void", Params: []Param{{Name: "buffer", Type: "[]mut u8"}}, Locals: []Local{{Name: "buffer", Type: "[]mut u8"}},
		Blocks: []Block{{Instructions: []Instruction{
			{Dest: 0, Op: OpParameter, Type: "[]mut u8", Slot: 0},
			{Dest: 1, Op: OpCall, Type: "Result<void, i32>", Callee: "crypto.random_bytes", Left: -1, Args: []int{0}, Safepoint: true},
		}, Terminator: Terminator{Op: TermReturn, Value: -1, Then: -1, Else: -1}}},
	}}}
	module.Functions[0].RootMaps = ComputeRootMaps(module.Functions[0], nil, nil)
	if diagnostics := Verify(&module); len(diagnostics) != 0 {
		t.Fatalf("valid random_bytes call rejected: %+v", diagnostics)
	}
	module.Functions[0].Params[0].Type = "[]u8"
	module.Functions[0].Locals[0].Type = "[]u8"
	module.Functions[0].Blocks[0].Instructions[0].Type = "[]u8"
	module.Functions[0].RootMaps = ComputeRootMaps(module.Functions[0], nil, nil)
	if diagnostics := Verify(&module); !hasVerifyCode(diagnostics, "VX-M033") {
		t.Fatalf("random_bytes accepted a read-only byte slice: %+v", diagnostics)
	}
}

func hasVerifyCode(diagnostics []Diagnostic, code string) bool {
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == code {
			return true
		}
	}
	return false
}

func TestVerifyRestrictsDurationMathToCheckedAddAndSubtract(t *testing.T) {
	option := Enum{Name: "Option<time.Duration>", Variants: []string{"Some", "None"}, VariantFields: [][]Field{{{Name: "value", Type: "time.Duration"}}, {}}}
	module := Module{Enums: []Enum{option}, Functions: []Function{{
		Name: "main", Result: "void", Params: []Param{{Name: "a", Type: "time.Duration"}, {Name: "b", Type: "time.Duration"}},
		Blocks: []Block{{Instructions: []Instruction{
			{Dest: 0, Op: OpParameter, Type: "time.Duration", Slot: 0},
			{Dest: 1, Op: OpParameter, Type: "time.Duration", Slot: 1},
			{Dest: 2, Op: OpMath, Type: "Option<time.Duration>", Text: "checked_mul", Left: -1, Right: -1, Slot: -1, Args: []int{0, 1}},
		}, Terminator: Terminator{Op: TermReturn, Value: -1, Then: -1, Else: -1}}},
	}}}
	if diagnostics := Verify(&module); !hasVerifyCode(diagnostics, "VX-MV076") {
		t.Fatalf("duration multiplication must not bypass checked add/sub API: %+v", diagnostics)
	}
}
