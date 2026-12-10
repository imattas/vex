package mir

import (
	"fmt"
	"sort"
	"strings"
)

const maxPointerSlots = 65536

// ManagedPointerPaths enumerates GEP selectors for each pointer stored inline
// in a value. It is shared by MIR root-map generation and LLVM layout lowering.
func ManagedPointerPaths(typ string, structs map[string]Struct) ([][]int, bool) {
	return ManagedPointerPathsWithEnums(typ, structs, nil)
}

// ManagedPointerPathsWithEnums enumerates pointer leaves in structs, arrays,
// and the disjoint per-variant payload storage used by payload enums. The enum
// representation starts with its tag at field zero; variant payload structs
// occupy fields one through N. Inactive payloads are kept zero-initialized.
func ManagedPointerPathsWithEnums(typ string, structs map[string]Struct, enums map[string]Enum) ([][]int, bool) {
	var walk func(string, map[string]bool) ([][]int, bool)
	walk = func(current string, active map[string]bool) ([][]int, bool) {
		if strings.HasPrefix(current, "fn(") {
			return [][]int{{0, 1}}, true
		}
		if strings.HasPrefix(current, "ref ") {
			return [][]int{{}}, true
		}
		if current == "str" {
			return [][]int{{0, 0}}, true
		}
		if strings.HasPrefix(current, "[]") {
			return [][]int{{0, 0}}, true
		}
		if length, element, ok := arrayParts(current); ok {
			elementPaths, valid := walk(element, active)
			if !valid {
				return nil, false
			}
			if len(elementPaths) == 0 || length == 0 {
				return nil, true
			}
			if length > maxPointerSlots/len(elementPaths) {
				return nil, false
			}
			result := make([][]int, 0, length*len(elementPaths))
			for index := 0; index < length; index++ {
				for _, path := range elementPaths {
					result = append(result, composePointerPath([]int{0, index}, path))
				}
			}
			return result, true
		}
		if parts, ok := TupleTypeParts(current); ok {
			var result [][]int
			for index, part := range parts {
				paths, valid := walk(part, active)
				if !valid || len(paths) > maxPointerSlots-len(result) {
					return nil, false
				}
				for _, path := range paths {
					result = append(result, composePointerPath([]int{0, index}, path))
				}
			}
			return result, true
		}
		structure, ok := structs[current]
		if ok {
			if active[current] {
				return nil, false
			}
			active[current] = true
			defer delete(active, current)
			var result [][]int
			for index, field := range structure.Fields {
				fieldPaths, valid := walk(field.Type, active)
				if !valid || len(fieldPaths) > maxPointerSlots-len(result) {
					return nil, false
				}
				for _, path := range fieldPaths {
					result = append(result, composePointerPath([]int{0, index}, path))
				}
			}
			return result, true
		}
		enum, ok := enums[current]
		if !ok {
			return nil, true
		}
		if active[current] {
			return nil, false
		}
		active[current] = true
		defer delete(active, current)
		if len(enum.VariantFields) != 0 && len(enum.VariantFields) != len(enum.Variants) {
			return nil, false
		}
		var result [][]int
		for variantIndex := range enum.Variants {
			if len(enum.VariantFields) == 0 {
				continue
			}
			for fieldIndex, field := range enum.VariantFields[variantIndex] {
				fieldPaths, valid := walk(field.Type, active)
				if !valid || len(fieldPaths) > maxPointerSlots-len(result) {
					return nil, false
				}
				for _, path := range fieldPaths {
					result = append(result, composePointerPath([]int{0, variantIndex + 1, fieldIndex}, path))
				}
			}
		}
		return result, true
	}
	return walk(typ, make(map[string]bool))
}

func composePointerPath(prefix, child []int) []int {
	result := append([]int(nil), prefix...)
	if len(child) > 0 {
		result = append(result, child[1:]...)
	}
	return result
}

// ComputeRootMaps derives an exact root map at each call or managed allocation
// from CFG-aware value and local liveness.
func ComputeRootMaps(function Function, structs map[string]Struct, enumSets ...map[string]Enum) []RootMap {
	var enums map[string]Enum
	if len(enumSets) != 0 {
		enums = enumSets[0]
	}
	live := computeMIRRootLiveness(function, structs, enums)
	types := make(map[int]string)
	for _, block := range function.Blocks {
		for _, instruction := range block.Instructions {
			if instruction.Dest >= 0 {
				types[instruction.Dest] = instruction.Type
			}
		}
	}
	var maps []RootMap
	for _, block := range function.Blocks {
		for index, instruction := range block.Instructions {
			if !instruction.Safepoint {
				continue
			}
			position := mirPosition{block: block.ID, index: index}
			localSet := cloneRootSet(live.localsAfter[position])
			if instruction.Op == OpAllocate {
				// All promoted handle cells are registered before the first
				// allocation so earlier objects survive later prologue allocs.
				for slot, local := range function.Locals {
					if local.Promoted {
						localSet[slot] = true
					}
				}
			}
			valueSet := cloneRootSet(live.valuesAfter[position])
			for _, id := range instruction.Args {
				valueSet[id] = true
			}
			rootMap := RootMap{Block: block.ID, Instruction: index}
			for slot := range localSet {
				if slot < 0 || slot >= len(function.Locals) {
					continue
				}
				local := function.Locals[slot]
				if local.Promoted {
					rootMap.Roots = append(rootMap.Roots, RootLocation{Kind: RootLocal, Index: slot})
					continue
				}
				paths, valid := ManagedPointerPathsWithEnums(local.Type, structs, enums)
				if valid {
					for _, path := range paths {
						rootMap.Roots = append(rootMap.Roots, RootLocation{Kind: RootLocal, Index: slot, Path: path})
					}
				}
			}
			for id := range valueSet {
				paths, valid := ManagedPointerPathsWithEnums(types[id], structs, enums)
				if valid {
					for _, path := range paths {
						rootMap.Roots = append(rootMap.Roots, RootLocation{Kind: RootValue, Index: id, Path: path})
					}
				}
			}
			sort.Slice(rootMap.Roots, func(i, j int) bool { return lessRootLocation(rootMap.Roots[i], rootMap.Roots[j]) })
			maps = append(maps, rootMap)
		}
	}
	return maps
}

// ValidateRootMaps checks that stored metadata exactly matches the liveness
// solution. Backends must not silently accept stale or incomplete maps.
func ValidateRootMaps(function Function, structs map[string]Struct, enumSets ...map[string]Enum) []Diagnostic {
	want := ComputeRootMaps(function, structs, enumSets...)
	if equalRootMaps(want, function.RootMaps) {
		return nil
	}
	return []Diagnostic{{Code: "VX-MV063", Message: fmt.Sprintf("function %s has missing, stale, or invalid safepoint root maps", function.Name)}}
}

type mirPosition struct{ block, index int }
type mirRootLiveness struct {
	valuesAfter map[mirPosition]map[int]bool
	localsAfter map[mirPosition]map[int]bool
}

func computeMIRRootLiveness(function Function, structs map[string]Struct, enums map[string]Enum) mirRootLiveness {
	hasPointers := func(typ string) bool {
		paths, valid := ManagedPointerPathsWithEnums(typ, structs, enums)
		return valid && len(paths) > 0
	}
	valueUses, valueDefs := map[int]map[int]bool{}, map[int]map[int]bool{}
	localUses, localDefs := map[int]map[int]bool{}, map[int]map[int]bool{}
	valueIn, valueOut, localIn, localOut := map[int]map[int]bool{}, map[int]map[int]bool{}, map[int]map[int]bool{}, map[int]map[int]bool{}
	for _, block := range function.Blocks {
		vu, vd, lu, ld := map[int]bool{}, map[int]bool{}, map[int]bool{}, map[int]bool{}
		for _, instruction := range block.Instructions {
			for _, id := range mirInstructionUses(instruction) {
				if !vd[id] {
					vu[id] = true
				}
			}
			for _, slot := range mirLocalUses(function, instruction, hasPointers) {
				if !ld[slot] {
					lu[slot] = true
				}
			}
			if instruction.Dest >= 0 {
				vd[instruction.Dest] = true
			}
			for _, slot := range mirLocalDefs(function, instruction, hasPointers) {
				ld[slot] = true
			}
		}
		for _, id := range mirTerminatorUses(block.Terminator) {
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
		for blockIndex := len(function.Blocks) - 1; blockIndex >= 0; blockIndex-- {
			block := function.Blocks[blockIndex]
			valueLiveOut, localLiveOut := map[int]bool{}, map[int]bool{}
			for _, successor := range mirSuccessors(block.Terminator) {
				mergeRootSet(valueLiveOut, valueIn[successor])
				mergeRootSet(localLiveOut, localIn[successor])
			}
			valueLiveIn, localLiveIn := cloneRootSet(valueUses[block.ID]), cloneRootSet(localUses[block.ID])
			for id := range valueLiveOut {
				if !valueDefs[block.ID][id] {
					valueLiveIn[id] = true
				}
			}
			for slot := range localLiveOut {
				if !localDefs[block.ID][slot] {
					localLiveIn[slot] = true
				}
			}
			if !sameSet(valueLiveOut, valueOut[block.ID]) || !sameSet(valueLiveIn, valueIn[block.ID]) ||
				!sameSet(localLiveOut, localOut[block.ID]) || !sameSet(localLiveIn, localIn[block.ID]) {
				valueOut[block.ID], valueIn[block.ID] = valueLiveOut, valueLiveIn
				localOut[block.ID], localIn[block.ID] = localLiveOut, localLiveIn
				changed = true
			}
		}
	}
	result := mirRootLiveness{valuesAfter: map[mirPosition]map[int]bool{}, localsAfter: map[mirPosition]map[int]bool{}}
	for _, block := range function.Blocks {
		values, locals := cloneRootSet(valueOut[block.ID]), cloneRootSet(localOut[block.ID])
		for _, id := range mirTerminatorUses(block.Terminator) {
			values[id] = true
		}
		for index := len(block.Instructions) - 1; index >= 0; index-- {
			instruction := block.Instructions[index]
			position := mirPosition{block: block.ID, index: index}
			result.valuesAfter[position], result.localsAfter[position] = cloneRootSet(values), cloneRootSet(locals)
			if instruction.Dest >= 0 {
				delete(values, instruction.Dest)
			}
			for _, id := range mirInstructionUses(instruction) {
				values[id] = true
			}
			for _, slot := range mirLocalDefs(function, instruction, hasPointers) {
				delete(locals, slot)
			}
			for _, slot := range mirLocalUses(function, instruction, hasPointers) {
				locals[slot] = true
			}
		}
	}
	return result
}

func cloneRootSet(input map[int]bool) map[int]bool {
	result := make(map[int]bool, len(input))
	mergeRootSet(result, input)
	return result
}

func mergeRootSet(target, source map[int]bool) {
	for value := range source {
		target[value] = true
	}
}

func mirInstructionUses(in Instruction) []int {
	switch in.Op {
	case OpStore, OpUnary, OpCast, OpDeref, OpField, OpFieldAddress, OpKeepAlive, OpSliceLen, OpStringLen, OpFormatString:
		return []int{in.Left}
	case OpBinary, OpIndex, OpIndexStore, OpFieldStore, OpRefFieldStore, OpDerefStore:
		return []int{in.Left, in.Right}
	case OpSliceRange:
		uses := []int{in.Left, in.Right}
		if len(in.Args) == 1 && in.Args[0] >= 0 {
			uses = append(uses, in.Args[0])
		}
		return uses
	case OpSliceStore:
		if len(in.Args) == 1 {
			return []int{in.Left, in.Right, in.Args[0]}
		}
		return []int{in.Left, in.Right}
	case OpCall:
		uses := append([]int(nil), in.Args...)
		if in.Callee == "" && in.Left >= 0 {
			uses = append(uses, in.Left)
		}
		return uses
	case OpDeferPush:
		uses := append([]int(nil), in.Args...)
		if in.Left >= 0 {
			uses = append(uses, in.Left)
		}
		return uses
	case OpArray, OpStruct, OpEnumConstruct, OpTuple, OpStringConcat, OpMath, OpClosureMake, OpCheckedCast:
		return in.Args
	case OpEnumTag, OpEnumPayload:
		return []int{in.Left}
	default:
		return nil
	}
}

func mirLocalUses(function Function, in Instruction, hasPointers func(string) bool) []int {
	if in.Slot < 0 || in.Slot >= len(function.Locals) {
		return nil
	}
	local := function.Locals[in.Slot]
	if !local.Promoted && !hasPointers(local.Type) {
		return nil
	}
	switch in.Op {
	case OpLoad, OpAddress, OpSlice, OpFieldStore, OpIndexStore:
		return []int{in.Slot}
	case OpStore, OpParameter:
		if local.Promoted {
			return []int{in.Slot}
		}
	}
	return nil
}

func mirLocalDefs(function Function, in Instruction, hasPointers func(string) bool) []int {
	if in.Slot < 0 || in.Slot >= len(function.Locals) {
		return nil
	}
	local := function.Locals[in.Slot]
	if !local.Promoted && hasPointers(local.Type) && (in.Op == OpStore || in.Op == OpParameter) {
		return []int{in.Slot}
	}
	return nil
}

func mirTerminatorUses(term Terminator) []int {
	if term.Op == TermCondBranch || term.Op == TermReturn && term.Value >= 0 {
		return []int{term.Value}
	}
	return nil
}

func mirSuccessors(term Terminator) []int {
	switch term.Op {
	case TermBranch:
		return []int{term.Then}
	case TermCondBranch:
		return []int{term.Then, term.Else}
	default:
		return nil
	}
}

// ValidateLoopPolls requires every CFG edge to a dominating block to end in a
// poll. These are the loop backedges where cooperative scheduling can run.
func ValidateLoopPolls(function Function) []Diagnostic {
	if len(function.Blocks) == 0 {
		return nil
	}
	blocks := make(map[int]Block, len(function.Blocks))
	predecessors := make(map[int]map[int]bool, len(function.Blocks))
	for _, block := range function.Blocks {
		blocks[block.ID] = block
	}
	for _, block := range function.Blocks {
		for _, successor := range mirSuccessors(block.Terminator) {
			if _, valid := blocks[successor]; !valid {
				continue
			}
			if predecessors[successor] == nil {
				predecessors[successor] = make(map[int]bool)
			}
			predecessors[successor][block.ID] = true
		}
	}
	entry := function.Blocks[0].ID
	reachable := map[int]bool{entry: true}
	queue := []int{entry}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		block := blocks[id]
		for _, successor := range mirSuccessors(block.Terminator) {
			if _, valid := blocks[successor]; !valid || reachable[successor] {
				continue
			}
			reachable[successor] = true
			queue = append(queue, successor)
		}
	}
	dominators := make(map[int]map[int]bool, len(blocks))
	for id := range blocks {
		dominators[id] = make(map[int]bool)
		if id == entry {
			dominators[id][id] = true
		} else if reachable[id] {
			for other := range reachable {
				dominators[id][other] = true
			}
		} else {
			dominators[id][id] = true
		}
	}
	changed := true
	for changed {
		changed = false
		for id := range reachable {
			if id == entry {
				continue
			}
			var intersection map[int]bool
			for predecessor := range predecessors[id] {
				if !reachable[predecessor] {
					continue
				}
				if intersection == nil {
					intersection = cloneRootSet(dominators[predecessor])
					continue
				}
				for candidate := range intersection {
					if !dominators[predecessor][candidate] {
						delete(intersection, candidate)
					}
				}
			}
			if intersection == nil {
				intersection = make(map[int]bool)
			}
			intersection[id] = true
			if !sameSet(dominators[id], intersection) {
				dominators[id] = intersection
				changed = true
			}
		}
	}
	var diagnostics []Diagnostic
	for _, block := range function.Blocks {
		for _, successor := range mirSuccessors(block.Terminator) {
			if !dominators[block.ID][successor] {
				continue
			}
			if len(block.Instructions) == 0 || block.Instructions[len(block.Instructions)-1].Op != OpPoll {
				diagnostics = append(diagnostics, Diagnostic{Code: "VX-MV064", Message: fmt.Sprintf("function %s: loop backedge from block %d to block %d must end with a polling safepoint", function.Name, block.ID, successor)})
			}
		}
	}
	return diagnostics
}

func lessRootLocation(left, right RootLocation) bool {
	if left.Kind != right.Kind {
		return left.Kind < right.Kind
	}
	if left.Index != right.Index {
		return left.Index < right.Index
	}
	for index := 0; index < len(left.Path) && index < len(right.Path); index++ {
		if left.Path[index] != right.Path[index] {
			return left.Path[index] < right.Path[index]
		}
	}
	return len(left.Path) < len(right.Path)
}

func equalRootMaps(left, right []RootMap) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index].Block != right[index].Block || left[index].Instruction != right[index].Instruction || len(left[index].Roots) != len(right[index].Roots) {
			return false
		}
		for rootIndex := range left[index].Roots {
			l, r := left[index].Roots[rootIndex], right[index].Roots[rootIndex]
			if l.Kind != r.Kind || l.Index != r.Index || len(l.Path) != len(r.Path) {
				return false
			}
			for pathIndex := range l.Path {
				if l.Path[pathIndex] != r.Path[pathIndex] {
					return false
				}
			}
		}
	}
	return true
}
