package llvm

import "vex/compiler/mir"

type instructionPosition struct{ block, index int }

type rootLiveness struct {
	valuesAfter map[instructionPosition]map[int]bool
	localsAfter map[instructionPosition]map[int]bool
}

func (live rootLiveness) rootValues(function mir.Function) []int {
	wanted := make(map[int]bool)
	for _, rootMap := range function.RootMaps {
		for _, root := range rootMap.Roots {
			if root.Kind == mir.RootValue {
				wanted[root.Index] = true
			}
		}
	}
	var result []int
	for _, block := range function.Blocks {
		for _, instruction := range block.Instructions {
			if instruction.Dest >= 0 && wanted[instruction.Dest] {
				result = append(result, instruction.Dest)
			}
		}
	}
	return result
}

func (live rootLiveness) rootLocals(function mir.Function) map[int]bool {
	wanted := make(map[int]bool)
	for slot, local := range function.Locals {
		if local.Promoted {
			// Promoted objects are allocated together in the entry prologue.
			// Their roots must be in place before the next prologue allocation
			// can trigger collection.
			wanted[slot] = true
		}
	}
	for _, rootMap := range function.RootMaps {
		for _, root := range rootMap.Roots {
			if root.Kind == mir.RootLocal {
				wanted[root.Index] = true
			}
		}
	}
	return wanted
}

func computeRootLiveness(function mir.Function, hasPointers func(string) bool) rootLiveness {
	valueUses := make(map[int]map[int]bool, len(function.Blocks))
	valueDefs := make(map[int]map[int]bool, len(function.Blocks))
	localUses := make(map[int]map[int]bool, len(function.Blocks))
	localDefs := make(map[int]map[int]bool, len(function.Blocks))
	valueIn, valueOut := make(map[int]map[int]bool), make(map[int]map[int]bool)
	localIn, localOut := make(map[int]map[int]bool), make(map[int]map[int]bool)
	for _, block := range function.Blocks {
		vu, vd, lu, ld := map[int]bool{}, map[int]bool{}, map[int]bool{}, map[int]bool{}
		for _, instruction := range block.Instructions {
			for _, id := range referenceInstructionUses(instruction) {
				if !vd[id] {
					vu[id] = true
				}
			}
			for _, slot := range rootLocalUses(function, instruction, hasPointers) {
				if !ld[slot] {
					lu[slot] = true
				}
			}
			if instruction.Dest >= 0 {
				vd[instruction.Dest] = true
			}
			for _, slot := range rootLocalDefs(function, instruction, hasPointers) {
				ld[slot] = true
			}
		}
		for _, id := range terminatorValueUses(block.Terminator) {
			if !vd[id] {
				vu[id] = true
			}
		}
		valueUses[block.ID], valueDefs[block.ID] = vu, vd
		localUses[block.ID], localDefs[block.ID] = lu, ld
		valueIn[block.ID], valueOut[block.ID] = map[int]bool{}, map[int]bool{}
		localIn[block.ID], localOut[block.ID] = map[int]bool{}, map[int]bool{}
	}
	changed := true
	for changed {
		changed = false
		for bi := len(function.Blocks) - 1; bi >= 0; bi-- {
			block := function.Blocks[bi]
			vout, lout := map[int]bool{}, map[int]bool{}
			for _, successor := range terminatorSuccessors(block.Terminator) {
				mergeSet(vout, valueIn[successor])
				mergeSet(lout, localIn[successor])
			}
			vin, lin := cloneSet(valueUses[block.ID]), cloneSet(localUses[block.ID])
			for id := range vout {
				if !valueDefs[block.ID][id] {
					vin[id] = true
				}
			}
			for slot := range lout {
				if !localDefs[block.ID][slot] {
					lin[slot] = true
				}
			}
			if !sameSet(vout, valueOut[block.ID]) || !sameSet(vin, valueIn[block.ID]) ||
				!sameSet(lout, localOut[block.ID]) || !sameSet(lin, localIn[block.ID]) {
				valueOut[block.ID], valueIn[block.ID] = vout, vin
				localOut[block.ID], localIn[block.ID] = lout, lin
				changed = true
			}
		}
	}

	result := rootLiveness{valuesAfter: map[instructionPosition]map[int]bool{}, localsAfter: map[instructionPosition]map[int]bool{}}
	for _, block := range function.Blocks {
		values := cloneSet(valueOut[block.ID])
		locals := cloneSet(localOut[block.ID])
		for _, id := range terminatorValueUses(block.Terminator) {
			values[id] = true
		}
		for index := len(block.Instructions) - 1; index >= 0; index-- {
			instruction := block.Instructions[index]
			position := instructionPosition{block: block.ID, index: index}
			result.valuesAfter[position] = cloneSet(values)
			result.localsAfter[position] = cloneSet(locals)
			if instruction.Dest >= 0 {
				delete(values, instruction.Dest)
			}
			for _, id := range referenceInstructionUses(instruction) {
				values[id] = true
			}
			for _, slot := range rootLocalDefs(function, instruction, hasPointers) {
				delete(locals, slot)
			}
			for _, slot := range rootLocalUses(function, instruction, hasPointers) {
				locals[slot] = true
			}
		}
	}
	return result
}

func referenceInstructionUses(instruction mir.Instruction) []int {
	switch instruction.Op {
	case mir.OpStore, mir.OpUnary, mir.OpCast, mir.OpDeref, mir.OpField, mir.OpSliceLen, mir.OpStringLen, mir.OpFormatString:
		return []int{instruction.Left}
	case mir.OpBinary, mir.OpIndex, mir.OpIndexStore, mir.OpFieldStore, mir.OpDerefStore:
		return []int{instruction.Left, instruction.Right}
	case mir.OpSliceRange:
		uses := []int{instruction.Left, instruction.Right}
		if len(instruction.Args) == 1 && instruction.Args[0] >= 0 {
			uses = append(uses, instruction.Args[0])
		}
		return uses
	case mir.OpSliceStore:
		if len(instruction.Args) == 1 {
			return []int{instruction.Left, instruction.Right, instruction.Args[0]}
		}
		return []int{instruction.Left, instruction.Right}
	case mir.OpCall:
		uses := append([]int(nil), instruction.Args...)
		if instruction.Callee == "" && instruction.Left >= 0 {
			uses = append(uses, instruction.Left)
		}
		return uses
	case mir.OpDeferPush:
		uses := append([]int(nil), instruction.Args...)
		if instruction.Left >= 0 {
			uses = append(uses, instruction.Left)
		}
		return uses
	case mir.OpArray, mir.OpStruct, mir.OpTuple, mir.OpStringConcat, mir.OpClosureMake:
		return instruction.Args
	default:
		return nil
	}
}

func rootLocalUses(function mir.Function, instruction mir.Instruction, hasPointers func(string) bool) []int {
	if instruction.Slot < 0 || instruction.Slot >= len(function.Locals) {
		return nil
	}
	local := function.Locals[instruction.Slot]
	tracked := local.Promoted || hasPointers(local.Type)
	if !tracked {
		return nil
	}
	switch instruction.Op {
	case mir.OpLoad, mir.OpAddress, mir.OpSlice, mir.OpFieldStore, mir.OpIndexStore:
		return []int{instruction.Slot}
	case mir.OpStore:
		if local.Promoted {
			return []int{instruction.Slot}
		}
	case mir.OpParameter:
		if local.Promoted {
			return []int{instruction.Slot}
		}
	}
	return nil
}

func rootLocalDefs(function mir.Function, instruction mir.Instruction, hasPointers func(string) bool) []int {
	if instruction.Slot < 0 || instruction.Slot >= len(function.Locals) {
		return nil
	}
	local := function.Locals[instruction.Slot]
	if !local.Promoted && hasPointers(local.Type) && (instruction.Op == mir.OpStore || instruction.Op == mir.OpParameter) {
		return []int{instruction.Slot}
	}
	return nil
}

func terminatorValueUses(terminator mir.Terminator) []int {
	if terminator.Op == mir.TermCondBranch || terminator.Op == mir.TermReturn && terminator.Value >= 0 {
		return []int{terminator.Value}
	}
	return nil
}

func terminatorSuccessors(terminator mir.Terminator) []int {
	switch terminator.Op {
	case mir.TermBranch:
		return []int{terminator.Then}
	case mir.TermCondBranch:
		return []int{terminator.Then, terminator.Else}
	default:
		return nil
	}
}

func cloneSet(input map[int]bool) map[int]bool {
	result := make(map[int]bool, len(input))
	mergeSet(result, input)
	return result
}

func mergeSet(target, source map[int]bool) {
	for value := range source {
		target[value] = true
	}
}

func sameSet(left, right map[int]bool) bool {
	if len(left) != len(right) {
		return false
	}
	for value := range left {
		if !right[value] {
			return false
		}
	}
	return true
}
