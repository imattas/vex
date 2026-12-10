package llvm

import (
	"fmt"
	"strings"

	"vex/compiler/mir"
)

// managedPointerPaths returns LLVM GEP indices from a value's address to each
// managed handle stored inline in it. A direct reference has an empty path.
func (e *emitter) managedPointerPaths(typ string) ([][]int, bool) {
	return mir.ManagedPointerPathsWithEnums(typ, e.structs, e.enums)
}

func (e *emitter) typeHasManagedPointers(typ string) bool {
	paths, valid := e.managedPointerPaths(typ)
	return valid && len(paths) != 0
}

func (e *emitter) appendRootPaths(base, typ string) ([]string, bool) {
	paths, valid := e.managedPointerPaths(typ)
	if !valid {
		return nil, false
	}
	llvmType, supported := e.llvmType(typ)
	if !supported {
		return nil, false
	}
	result := make([]string, 0, len(paths))
	for _, indices := range paths {
		if len(indices) == 0 {
			result = append(result, base)
			continue
		}
		pointer := e.name()
		formatted := make([]string, len(indices))
		for index, value := range indices {
			formatted[index] = fmt.Sprintf("i32 %d", value)
		}
		fmt.Fprintf(&e.b, "  %s = getelementptr %s, ptr %s, %s\n", pointer, llvmType, base, strings.Join(formatted, ", "))
		result = append(result, pointer)
	}
	return result, true
}

func (e *emitter) descriptorOffsetExpressions(typ string) ([]string, bool) {
	paths, valid := e.managedPointerPaths(typ)
	if !valid {
		return nil, false
	}
	llvmType, supported := e.llvmType(typ)
	if !supported {
		return nil, false
	}
	result := make([]string, 0, len(paths))
	for _, indices := range paths {
		if len(indices) == 0 {
			result = append(result, "i64 0")
			continue
		}
		formatted := make([]string, len(indices))
		for index, value := range indices {
			formatted[index] = fmt.Sprintf("i32 %d", value)
		}
		result = append(result, fmt.Sprintf("i64 ptrtoint (ptr getelementptr (%s, ptr null, %s) to i64)", llvmType, strings.Join(formatted, ", ")))
	}
	return result, true
}

// enumVariantDescriptorOffsetExpressions returns byte offsets for pointer
// leaves in one active payload, relative to the start of the enum object.
// It intentionally does not affect stack-root maps, which still enumerate
// every zero-initialized variant payload slot.
func (e *emitter) enumVariantDescriptorOffsetExpressions(enum mir.Enum, variantIndex int) ([]string, bool) {
	if variantIndex < 0 || variantIndex >= len(enum.Variants) || len(enum.VariantFields) != len(enum.Variants) {
		return nil, false
	}
	llvmType, supported := e.llvmType(enum.Name)
	if !supported {
		return nil, false
	}
	result := make([]string, 0)
	for fieldIndex, field := range enum.VariantFields[variantIndex] {
		paths, valid := e.managedPointerPaths(field.Type)
		if !valid || len(paths) > 65536-len(result) {
			return nil, false
		}
		for _, path := range paths {
			indices := []int{0, variantIndex + 1, fieldIndex}
			if len(path) > 1 {
				indices = append(indices, path[1:]...)
			}
			formatted := make([]string, len(indices))
			for index, value := range indices {
				formatted[index] = fmt.Sprintf("i32 %d", value)
			}
			result = append(result, fmt.Sprintf("i64 ptrtoint (ptr getelementptr (%s, ptr null, %s) to i64)", llvmType, strings.Join(formatted, ", ")))
		}
	}
	return result, true
}

func localTypeHasManagedPointers(function mir.Function, slot int, hasPointers func(string) bool) bool {
	return slot >= 0 && slot < len(function.Locals) && (function.Locals[slot].Promoted || hasPointers(function.Locals[slot].Type))
}
