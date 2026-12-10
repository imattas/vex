package llvm

import (
	"strings"
	"testing"

	"vex/compiler/mir"
)

func TestRootLivenessClearsDeadTemporaryAndKeepsLiveLocalAcrossCall(t *testing.T) {
	function := mir.Function{
		Name:   "use",
		Params: []mir.Param{{Name: "value", Type: "ref i32"}},
		Locals: []mir.Local{{Name: "value", Type: "ref i32"}},
		Blocks: []mir.Block{{
			ID: 0,
			Instructions: []mir.Instruction{
				{Dest: 0, Op: mir.OpParameter, Type: "ref i32", Slot: 0},
				{Dest: -1, Op: mir.OpStore, Type: "ref i32", Slot: 0, Left: 0},
				{Dest: 1, Op: mir.OpLoad, Type: "ref i32", Slot: 0},
				{Dest: -1, Op: mir.OpCall, Safepoint: true, Type: "void", Callee: "sink", Left: -1, Args: []int{1}},
				{Dest: 2, Op: mir.OpLoad, Type: "ref i32", Slot: 0},
				{Dest: 3, Op: mir.OpDeref, Type: "i32", Left: 2},
			},
			Terminator: mir.Terminator{Op: mir.TermReturn, Value: -1},
		}},
	}
	function.RootMaps = mir.ComputeRootMaps(function, nil)
	hasPointers := func(typ string) bool { return isRefType(typ) }
	live := computeRootLiveness(function, hasPointers)
	rootValues := live.rootValues(function)
	if len(rootValues) != 1 || rootValues[0] != 1 {
		t.Fatalf("reference SSA roots = %v, want only the value live during the call", rootValues)
	}
	rootLocals := live.rootLocals(function)
	if !rootLocals[0] {
		t.Fatal("reference local live across a call must have a root slot")
	}
	callPosition := instructionPosition{block: 0, index: 3}
	if live.valuesAfter[callPosition][1] {
		t.Fatal("reference temporary used only as a call argument should be dead after the call")
	}
	if !live.localsAfter[callPosition][0] {
		t.Fatal("reference local read after the call must stay rooted across the call")
	}
	if live.localsAfter[instructionPosition{block: 0, index: 4}][0] {
		t.Fatal("reference local should be dead after its final load")
	}
	if live.valuesAfter[instructionPosition{block: 0, index: 5}][2] {
		t.Fatal("loaded reference temporary should be dead after its final dereference")
	}
}

func TestClosureAllocationRootsManagedCaptureValues(t *testing.T) {
	function := mir.Function{
		Name: "closure_owner", Result: "void",
		Locals: []mir.Local{{Name: "captured", Type: "str"}},
		Blocks: []mir.Block{{ID: 0, Instructions: []mir.Instruction{
			{Dest: 0, Op: mir.OpLoad, Type: "str", Slot: 0},
			{Dest: 1, Op: mir.OpClosureMake, Safepoint: true, Type: "fn()->void", Text: "closure", Callee: "closure_env", Args: []int{0}, Slot: -1, Left: -1, Right: -1},
		}, Terminator: mir.Terminator{Op: mir.TermReturn, Value: -1}}},
	}
	function.RootMaps = mir.ComputeRootMaps(function, nil)
	live := computeRootLiveness(function, func(typ string) bool { return typ == "str" })
	if got := live.rootValues(function); len(got) != 1 || got[0] != 0 {
		t.Fatalf("SSA roots at closure allocation = %v, want managed capture value 0", got)
	}
}

func TestEmitRegistersOnlyCallRelevantReferenceRoots(t *testing.T) {
	module := &mir.Module{Functions: []mir.Function{
		{
			Name: "sink", Result: "void", Params: []mir.Param{{Name: "value", Type: "ref i32"}},
			Locals: []mir.Local{{Name: "value", Type: "ref i32"}},
			Blocks: []mir.Block{{ID: 0, Instructions: []mir.Instruction{
				{Dest: 0, Op: mir.OpParameter, Type: "ref i32", Slot: 0},
				{Dest: -1, Op: mir.OpStore, Type: "ref i32", Slot: 0, Left: 0},
			}, Terminator: mir.Terminator{Op: mir.TermReturn, Value: -1}}},
		},
		{
			Name: "main", Result: "void",
			Locals: []mir.Local{{Name: "number", Type: "i32", Mutable: true, Promoted: true}, {Name: "reference", Type: "ref i32", Mutable: true}},
			Blocks: []mir.Block{{ID: 0, Instructions: []mir.Instruction{
				{Dest: -1, Op: mir.OpAllocate, Safepoint: true, Type: "i32", Slot: 0},
				{Dest: 0, Op: mir.OpConst, Type: "i32", Text: "42"},
				{Dest: -1, Op: mir.OpStore, Type: "i32", Slot: 0, Left: 0},
				{Dest: 1, Op: mir.OpAddress, Type: "ref i32", Slot: 0},
				{Dest: -1, Op: mir.OpStore, Type: "ref i32", Slot: 1, Left: 1},
				{Dest: 2, Op: mir.OpLoad, Type: "ref i32", Slot: 1},
				{Dest: -1, Op: mir.OpCall, Safepoint: true, Type: "void", Callee: "sink", Left: -1, Args: []int{2}},
				{Dest: 3, Op: mir.OpLoad, Type: "ref i32", Slot: 1},
				{Dest: 4, Op: mir.OpDeref, Type: "i32", Left: 3},
				{Dest: -1, Op: mir.OpCall, Safepoint: true, Type: "void", Callee: "io.println", Left: -1, Args: []int{4}},
			}, Terminator: mir.Terminator{Op: mir.TermReturn, Value: -1}}},
		},
	}}
	module.Functions[0].RootMaps = mir.ComputeRootMaps(module.Functions[0], nil)
	module.Functions[1].RootMaps = mir.ComputeRootMaps(module.Functions[1], nil)
	ir, diagnostics := Emit(module)
	if len(diagnostics) != 0 {
		t.Fatalf("Emit diagnostics: %+v", diagnostics)
	}
	text := string(ir)
	if got := strings.Count(text, "call void @vexrt_root_push"); got != 3 {
		t.Fatalf("registered root frames = %d, want promoted local, live local and call argument", got)
	}
	call := strings.Index(text, "call void @vex.sink(")
	if call < 0 || !strings.Contains(text[call:], "\n  store ptr null,") {
		t.Fatalf("dead call-argument root was not cleared after its call:\n%s", text)
	}
}
