package mir

import (
	"fmt"
	"strconv"
	"strings"
)

func mirFunctionTypeParts(name string) ([]string, string, bool) {
	if !strings.HasPrefix(name, "fn(") {
		return nil, "", false
	}
	depth, close := 0, -1
	for index := 2; index < len(name); index++ {
		switch name[index] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				close = index
				break
			}
		}
		if close >= 0 {
			break
		}
	}
	if close < 0 || !strings.HasPrefix(name[close+1:], "->") || close+3 > len(name) {
		return nil, "", false
	}
	body := strings.TrimSpace(name[3:close])
	parameters := []string{}
	if body != "" {
		start, nested := 0, 0
		for index, r := range body {
			switch r {
			case '(', '[', '<':
				nested++
			case ')', ']', '>':
				nested--
			case ',':
				if nested == 0 {
					parameters = append(parameters, strings.TrimSpace(body[start:index]))
					start = index + 1
				}
			}
		}
		parameters = append(parameters, strings.TrimSpace(body[start:]))
	}
	result := name[close+3:]
	return parameters, result, result != ""
}

// Verify checks CFG structure, SSA value availability, and typed operation shapes.
func Verify(m *Module) []Diagnostic {
	var ds []Diagnostic
	if m == nil {
		return []Diagnostic{{Code: "VX-MV001", Message: "nil MIR module"}}
	}
	funcs := map[string]Function{}
	structs := map[string]Struct{}
	enums := map[string]Enum{}
	for _, structure := range m.Structs {
		if structure.Name == "" {
			ds = append(ds, Diagnostic{Code: "VX-MV048", Message: "struct layout has an empty name"})
			continue
		}
		if _, exists := structs[structure.Name]; exists {
			ds = append(ds, Diagnostic{Code: "VX-MV048", Message: "duplicate struct layout " + structure.Name})
		}
		structs[structure.Name] = structure
		seenFields := make(map[string]bool)
		for _, field := range structure.Fields {
			if field.Name == "" || field.Type == "" || seenFields[field.Name] {
				ds = append(ds, Diagnostic{Code: "VX-MV048", Message: "invalid or duplicate field in struct layout " + structure.Name})
			}
			seenFields[field.Name] = true
		}
	}
	for _, enum := range m.Enums {
		if enum.Name == "" || structs[enum.Name].Name != "" {
			ds = append(ds, Diagnostic{Code: "VX-MV065", Message: "enum layout has an empty or conflicting name"})
			continue
		}
		if _, exists := enums[enum.Name]; exists {
			ds = append(ds, Diagnostic{Code: "VX-MV065", Message: "duplicate enum layout " + enum.Name})
		}
		enums[enum.Name] = enum
		seen := make(map[string]bool)
		for _, variant := range enum.Variants {
			if variant == "" || seen[variant] {
				ds = append(ds, Diagnostic{Code: "VX-MV065", Message: "invalid or duplicate enum variant in " + enum.Name})
			}
			seen[variant] = true
		}
		if len(enum.Variants) == 0 {
			ds = append(ds, Diagnostic{Code: "VX-MV065", Message: "enum layout has no variants: " + enum.Name})
		}
		if len(enum.VariantFields) != 0 && len(enum.VariantFields) != len(enum.Variants) {
			ds = append(ds, Diagnostic{Code: "VX-MV066", Message: "enum payload layouts do not match variant count: " + enum.Name})
		}
		for _, fields := range enum.VariantFields {
			fieldNames := make(map[string]bool)
			for _, field := range fields {
				if field.Name == "" || field.Type == "" || fieldNames[field.Name] {
					ds = append(ds, Diagnostic{Code: "VX-MV066", Message: "invalid or duplicate payload field in enum " + enum.Name})
				}
				fieldNames[field.Name] = true
			}
		}
	}
	for _, structure := range m.Structs {
		for _, field := range structure.Fields {
			_, layoutValid := ManagedPointerPathsWithEnums(field.Type, structs, enums)
			if !layoutValid || hasUntracedManagedLayout(field.Type, structs, make(map[string]bool)) {
				ds = append(ds, Diagnostic{Code: "VX-MV052", Message: "struct field contains a managed pointer unsupported by its descriptor"})
			}
		}
	}
	for _, enum := range m.Enums {
		if _, layoutValid := ManagedPointerPathsWithEnums(enum.Name, structs, enums); !layoutValid {
			ds = append(ds, Diagnostic{Code: "VX-MV066", Message: "enum payload layout is recursive or invalid: " + enum.Name})
		}
	}
	for _, f := range m.Functions {
		funcs[f.Name] = f
	}
	if m.EntryErrorType != "" {
		entry, exists := funcs["main"]
		resultType := "Result<void, " + m.EntryErrorType + ">"
		enum, enumExists := enums[resultType]
		valid := exists && entry.Result == resultType && len(entry.Params) == 0 && enumExists && len(enum.Variants) == 2 && enum.Variants[0] == "Ok" && enum.Variants[1] == "Err" && len(enum.VariantFields) == 2 && len(enum.VariantFields[0]) == 0 && len(enum.VariantFields[1]) == 1 && enum.VariantFields[1][0].Type == m.EntryErrorType
		if m.EntryErrorType == "str" {
			valid = valid && m.EntryErrorDisplay == ""
		} else {
			display, found := funcs[m.EntryErrorDisplay]
			valid = valid && m.EntryErrorDisplay != "" && found && display.Result == "str" && len(display.Params) == 1 && display.Params[0].Type == "ref "+m.EntryErrorType
		}
		if !valid {
			ds = append(ds, Diagnostic{Code: "VX-MV078", Message: "entry error metadata does not match a Result<void, E> entry and its display method"})
		}
	} else if m.EntryErrorDisplay != "" {
		ds = append(ds, Diagnostic{Code: "VX-MV078", Message: "entry error display symbol is present without an error type"})
	}
	for fi := range m.Functions {
		f := &m.Functions[fi]
		if f.EnvType != "" && structs[f.EnvType].Name == "" {
			ds = append(ds, Diagnostic{Code: "VX-MV077", Message: "closure function environment layout is missing: " + f.EnvType})
		}
		bad := func(code, msg string) {
			ds = append(ds, Diagnostic{Code: code, Message: fmt.Sprintf("function %s: %s", f.Name, msg)})
		}
		ds = append(ds, ValidateLoopPolls(*f)...)
		if len(f.Blocks) == 0 {
			bad("VX-MV002", "has no blocks")
			continue
		}
		blocks := map[int]int{}
		for i, b := range f.Blocks {
			if _, exists := blocks[b.ID]; exists {
				bad("VX-MV003", fmt.Sprintf("duplicate block id %d", b.ID))
			}
			blocks[b.ID] = i
		}
		if f.Result == "" {
			bad("VX-MV004", "function has empty result type")
		}
		if hasUntracedManagedLayout(f.Result, structs, make(map[string]bool)) {
			bad("VX-MV052", "function result contains a managed pointer in an unsupported aggregate")
		}
		if len(f.Params) > 0 && len(f.Locals) < len(f.Params) {
			bad("VX-MV004", "parameter slots are missing")
		}
		for i, p := range f.Params {
			if p.Type == "" {
				bad("VX-MV004", "parameter has empty type")
			}
			if i < len(f.Locals) && f.Locals[i].Type != p.Type {
				bad("VX-MV004", "parameter slot type mismatch")
			}
			if hasUntracedManagedLayout(p.Type, structs, make(map[string]bool)) {
				bad("VX-MV052", "parameter contains a managed pointer in an unsupported aggregate")
			}
		}
		for _, local := range f.Locals {
			if hasUntracedManagedLayout(local.Type, structs, make(map[string]bool)) {
				bad("VX-MV052", "local contains a managed pointer in an unsupported aggregate")
			}
		}
		allocationCounts := make([]int, len(f.Locals))
		for _, block := range f.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpAllocate && instruction.Slot >= 0 && instruction.Slot < len(allocationCounts) {
					allocationCounts[instruction.Slot]++
				}
			}
		}
		for slot, local := range f.Locals {
			if local.Promoted && allocationCounts[slot] != 1 {
				bad("VX-MV062", fmt.Sprintf("promoted local %d must have exactly one allocation safepoint", slot))
			} else if !local.Promoted && allocationCounts[slot] != 0 {
				bad("VX-MV062", fmt.Sprintf("non-promoted local %d must not have an allocation safepoint", slot))
			}
		}
		types := map[int]string{}
		defBlock := map[int]int{}
		defIndex := map[int]int{}
		for _, b := range f.Blocks {
			for ii, in := range b.Instructions {
				if in.Safepoint != isSafepoint(in.Op) {
					bad("VX-MV060", "calls, allocations, polls, dynamic defer operations, and dynamic string operations must be marked as safepoints")
				}
				if in.Op > OpStringLen {
					bad("VX-MV005", "invalid instruction opcode")
					continue
				}
				if in.Op == OpStore || in.Op == OpIndexStore || in.Op == OpFieldStore || in.Op == OpRefFieldStore || in.Op == OpDerefStore || in.Op == OpSliceStore || in.Op == OpAllocate || in.Op == OpPoll || in.Op == OpKeepAlive || in.Op == OpDeferPush || in.Op == OpDeferRun || (in.Op == OpCall && (in.Type == "void" || in.Type == "never") && in.Dest == -1) {
					if in.Dest != -1 {
						bad("VX-MV006", "store must not define a value")
					}
				} else if in.Dest < 0 {
					bad("VX-MV006", "value instruction has invalid destination")
				} else if _, ok := types[in.Dest]; ok {
					bad("VX-MV007", fmt.Sprintf("value %d is defined more than once", in.Dest))
				} else {
					types[in.Dest] = in.Type
					defBlock[in.Dest] = b.ID
					defIndex[in.Dest] = ii
				}
				if in.Type == "" {
					bad("VX-MV008", "instruction has empty type")
				}
				if in.Op == OpLoad || in.Op == OpStore || in.Op == OpParameter {
					if in.Slot < 0 || in.Slot >= len(f.Locals) {
						bad("VX-MV009", "slot out of range")
					} else if f.Locals[in.Slot].Type != in.Type {
						bad("VX-MV010", "instruction type does not match local slot")
					}
				}
				if in.Op == OpAddress && (in.Slot < 0 || in.Slot >= len(f.Locals)) {
					bad("VX-MV009", "address slot out of range")
				}
				if in.Op == OpConst && in.Text == "" {
					bad("VX-MV011", "constant has empty literal text")
				}
				if in.Op == OpUnary && in.Text == "" {
					bad("VX-MV012", "unary instruction has no operator")
				}
				if in.Op == OpBinary && in.Text == "" {
					bad("VX-MV012", "binary instruction has no operator")
				}
				if in.Op == OpFunctionRef && (in.Text == "" || in.Left != -1 || in.Right != -1 || in.Callee != "" || len(in.Args) != 0 || len(in.Fields) != 0 || in.Safepoint) {
					bad("VX-MV013", "function reference has an invalid symbol or operands")
				}
				if in.Op == OpFunctionRef {
					function, exists := funcs[in.Text]
					if !exists || FunctionValueType(function) != in.Type {
						bad("VX-MV013", "function reference target is missing or has a different signature")
					}
				}
				if in.Op == OpClosureMake {
					function, exists := funcs[in.Text]
					environment, hasEnvironment := structs[in.Callee]
					if in.Text == "" || !exists || FunctionValueType(function) != in.Type || !hasEnvironment || function.EnvType != in.Callee || len(environment.Fields) != max(1, len(in.Args)) || !in.Safepoint || in.Left != -1 || in.Right != -1 || in.Slot != -1 || len(in.Fields) != 0 {
						bad("VX-MV077", "closure construction has invalid code, environment, signature, or operands")
					} else {
						for index, argument := range in.Args {
							if index < len(environment.Fields) && types[argument] != environment.Fields[index].Type {
								bad("VX-MV077", "closure capture type does not match its environment field")
							}
						}
					}
				}
				if in.Op == OpCaptureLoad {
					environment, exists := structs[f.EnvType]
					if f.EnvType == "" || !exists || in.Slot < 0 || in.Slot >= len(environment.Fields) || environment.Fields[in.Slot].Type != in.Type || in.Text != f.EnvType || in.Left != -1 || in.Right != -1 || in.Callee != "" || len(in.Args) != 0 || len(in.Fields) != 0 || in.Safepoint {
						bad("VX-MV077", "closure capture load does not match its function environment")
					}
				}
				if in.Op == OpZero && (in.Left != -1 || in.Right != -1 || in.Slot != -1 || in.Text != "" || in.Callee != "" || len(in.Args) != 0 || len(in.Fields) != 0 || in.Safepoint) {
					bad("VX-MV013", "zero value must not have operands or metadata")
				}
				if in.Op == OpStringConst && (in.Type != "str" || in.Left != -1 || in.Right != -1 || in.Slot != -1 || in.Callee != "" || len(in.Args) != 0 || len(in.Fields) != 0 || in.Safepoint) {
					bad("VX-MV075", "string constant has invalid type or operands")
				}
				if in.Op == OpDeferPush {
					if !in.Safepoint || in.Type != "void" || in.Dest != -1 || in.Slot < 0 || in.Slot >= len(f.DeferSites) || in.Right != -1 || in.Text != "" || len(in.Fields) != 0 {
						bad("VX-MV074", "defer push has invalid site metadata or operands")
					} else {
						site := f.DeferSites[in.Slot]
						if site.ID != in.Slot || site.PayloadType == "" || site.Callee == "" && !site.Indirect || site.Callee != in.Callee || site.Indirect != (in.Left >= 0) || len(in.Args) != len(site.ArgumentTypes) {
							bad("VX-MV074", "defer push does not match its site signature")
						}
						if _, exists := structs[site.PayloadType]; !exists {
							bad("VX-MV074", "defer payload layout is missing")
						}
					}
				}
				if in.Op == OpDeferRun && (in.Safepoint != true || in.Type != "void" || in.Dest != -1 || in.Left != -1 || in.Right != -1 || in.Slot != -1 || in.Text != "" || in.Callee != "" || len(in.Args) != 0 || len(in.Fields) != 0) {
					bad("VX-MV075", "defer run must be a void safepoint without operands")
				}
				if in.Op == OpCall && (((in.Callee == "") == (in.Left < 0)) || (in.Callee != "" && in.Left != -1)) {
					bad("VX-MV013", "call must have exactly one direct or indirect callee")
				}
				if in.Op == OpEnumConst {
					enum, exists := enums[in.Type]
					if !exists || in.Slot < 0 || in.Slot >= len(enum.Variants) || in.Left != -1 || in.Right != -1 ||
						in.Callee != "" || len(in.Args) != 0 || len(in.Fields) != 0 || in.Text != "" {
						bad("VX-MV065", "enum constructor must select a valid unit variant without operands")
					}
				}
				if in.Op == OpEnumConstruct {
					enum, exists := enums[in.Type]
					valid := exists && in.Slot >= 0 && in.Slot < len(enum.Variants) &&
						len(enum.VariantFields) == len(enum.Variants) && in.Left == -1 && in.Right == -1 &&
						in.Callee == "" && len(in.Fields) == 0 && in.Text == ""
					if valid {
						valid = len(enum.VariantFields[in.Slot]) > 0 && len(in.Args) == len(enum.VariantFields[in.Slot])
					}
					if !valid {
						bad("VX-MV067", "payload enum constructor does not match its variant layout")
					}
				}
				if in.Op == OpEnumTag && (in.Type != "i32" || in.Slot != -1 || in.Right != -1 ||
					in.Callee != "" || len(in.Args) != 0 || len(in.Fields) != 0 || in.Text != "") {
					bad("VX-MV068", "enum tag extraction must define i32 without extra operands")
				}
				if in.Op == OpEnumPayload && (in.Slot < 0 || in.Right < 0 || in.Callee != "" || len(in.Args) != 0 || len(in.Fields) != 0 || in.Text != "") {
					bad("VX-MV069", "enum payload extraction must select a variant field without extra operands")
				}
				if in.Op == OpArray {
					length, _, ok := arrayParts(in.Type)
					if !ok || length != len(in.Args) {
						bad("VX-MV041", "array construction shape does not match its type")
					}
				}
				if in.Op == OpSlice {
					if in.Slot < 0 || in.Slot >= len(f.Locals) {
						bad("VX-MV070", "slice conversion local is out of range")
					} else {
						_, element, valid := arrayParts(f.Locals[in.Slot].Type)
						viewElement, _, isSlice := sliceTypeParts(in.Type)
						if !valid || !isSlice || viewElement != element || !f.Locals[in.Slot].Promoted || in.Left != -1 || in.Right != -1 || len(in.Args) != 0 {
							bad("VX-MV070", "slice conversion must match a promoted array local")
						}
					}
				}
				if in.Op == OpSliceRange && (in.Slot != -1 || in.Right < 0 || len(in.Args) != 1 || in.Callee != "" || len(in.Fields) != 0 || in.Text != "") {
					bad("VX-MV071", "slice range must have a base, start, optional end and no extra operands")
				}
				if in.Op == OpSliceStore && (in.Slot != -1 || len(in.Args) != 1 || in.Callee != "" || len(in.Fields) != 0 || in.Text != "") {
					bad("VX-MV072", "slice store must have a base, index, value and no extra operands")
				}
				if in.Op == OpSliceLen && (in.Type != "i64" || in.Slot != -1 || in.Left < 0 || in.Right != -1 || len(in.Args) != 0 || in.Callee != "" || len(in.Fields) != 0 || in.Text != "") {
					bad("VX-MV073", "slice length must define i64 from one slice operand")
				}
				if in.Op == OpStringLen && (in.Type != "u64" || in.Slot != -1 || in.Left < 0 || in.Right != -1 || len(in.Args) != 0 || in.Callee != "" || len(in.Fields) != 0 || in.Text != "") {
					bad("VX-MV076", "string byte length must define u64 from one string operand")
				}
				if in.Op == OpStruct {
					structure, ok := structs[in.Type]
					if !ok || len(structure.Fields) != len(in.Args) {
						bad("VX-MV049", "struct construction shape does not match its layout")
					}
				}
				if in.Op == OpField {
					if in.Slot < 0 {
						bad("VX-MV050", "field access has a negative index")
					}
				}
				if in.Op == OpIndexStore {
					if in.Slot < 0 || in.Slot >= len(f.Locals) {
						bad("VX-MV009", "array store slot out of range")
					} else if _, element, ok := arrayParts(f.Locals[in.Slot].Type); !ok || element != in.Type {
						bad("VX-MV045", "array store element type does not match local array")
					} else if !f.Locals[in.Slot].Mutable {
						bad("VX-MV046", "array store targets an immutable local")
					}
				}
				if in.Op == OpFieldStore {
					if in.Slot < 0 || in.Slot >= len(f.Locals) {
						bad("VX-MV054", "field store local slot is out of range")
					} else if !f.Locals[in.Slot].Mutable {
						bad("VX-MV055", "field store targets an immutable local")
					} else if f.Locals[in.Slot].Type != in.Type {
						bad("VX-MV056", "field store struct type does not match local")
					}
				}
				_ = ii
			}
		}
		// Build graph by block IDs and compute dominators from the first block.
		pred := map[int]map[int]bool{}
		succ := map[int][]int{}
		for _, b := range f.Blocks {
			t := b.Terminator
			add := func(id int) {
				if _, ok := blocks[id]; !ok {
					bad("VX-MV014", fmt.Sprintf("branch target %d is invalid", id))
					return
				}
				succ[b.ID] = append(succ[b.ID], id)
				if pred[id] == nil {
					pred[id] = map[int]bool{}
				}
				pred[id][b.ID] = true
			}
			switch t.Op {
			case TermInvalid:
				bad("VX-MV015", fmt.Sprintf("block %d is not terminated", b.ID))
			case TermBranch:
				if t.Value != -1 {
					bad("VX-MV016", "branch has an unexpected value")
				}
				add(t.Then)
			case TermCondBranch:
				add(t.Then)
				add(t.Else)
			case TermReturn:
			case TermUnreachable:
			default:
				bad("VX-MV017", "invalid terminator opcode")
			}
		}
		all := map[int]bool{}
		for id := range blocks {
			all[id] = true
		}
		reachable := map[int]bool{}
		var visit func(int)
		visit = func(id int) {
			if reachable[id] {
				return
			}
			reachable[id] = true
			for _, to := range succ[id] {
				visit(to)
			}
		}
		entry := f.Blocks[0].ID
		visit(entry)
		dom := map[int]map[int]bool{}
		for id := range blocks {
			dom[id] = map[int]bool{}
			if id == entry {
				dom[id][id] = true
			} else if reachable[id] {
				for x := range all {
					if reachable[x] {
						dom[id][x] = true
					}
				}
			} else {
				dom[id][id] = true
			}
		}
		changed := true
		for changed {
			changed = false
			for id := range blocks {
				if id == entry || !reachable[id] {
					continue
				}
				var inter map[int]bool
				for p := range pred[id] {
					if !reachable[p] {
						continue
					}
					if inter == nil {
						inter = map[int]bool{}
						for x := range dom[p] {
							inter[x] = true
						}
					} else {
						for x := range inter {
							if !dom[p][x] {
								delete(inter, x)
							}
						}
					}
				}
				if inter == nil {
					inter = map[int]bool{}
				}
				inter[id] = true
				if !sameSet(dom[id], inter) {
					dom[id] = inter
					changed = true
				}
			}
		}
		checkUse := func(v, useBlock, useIndex int) {
			if v < 0 {
				bad("VX-MV018", "invalid operand value")
				return
			}
			db, ok := defBlock[v]
			if !ok {
				bad("VX-MV019", fmt.Sprintf("use of undefined value %d", v))
				return
			}
			if db == useBlock {
				if defIndex[v] >= useIndex {
					bad("VX-MV020", fmt.Sprintf("value %d is used before its definition", v))
				}
			} else if !dom[useBlock][db] {
				bad("VX-MV021", fmt.Sprintf("definition of value %d does not dominate its use", v))
			}
		}
		valueType := func(v int) string { return types[v] }
		for _, b := range f.Blocks {
			for ii, in := range b.Instructions {
				use := func(v int) { checkUse(v, b.ID, ii) }
				switch in.Op {
				case OpClosureMake:
					for _, argument := range in.Args {
						use(argument)
					}
				case OpCaptureLoad:
				case OpEnumConst:
				case OpEnumTag:
					use(in.Left)
					if _, isEnum := enums[valueType(in.Left)]; !isEnum {
						bad("VX-MV068", "tag extraction operand is not an enum")
					}
				case OpEnumPayload:
					use(in.Left)
					enum, exists := enums[valueType(in.Left)]
					if !exists || in.Slot < 0 || in.Slot >= len(enum.Variants) || len(enum.VariantFields) != len(enum.Variants) || in.Right < 0 || in.Right >= len(enum.VariantFields[in.Slot]) {
						bad("VX-MV069", "payload extraction operand does not match an enum variant field")
					} else if enum.VariantFields[in.Slot][in.Right].Type != in.Type {
						bad("VX-MV069", "payload extraction result type does not match its field")
					}
				case OpEnumConstruct:
					enum, exists := enums[in.Type]
					if !exists || in.Slot < 0 || in.Slot >= len(enum.Variants) || len(enum.VariantFields) != len(enum.Variants) {
						break
					}
					fields := enum.VariantFields[in.Slot]
					if len(in.Args) != len(fields) {
						bad("VX-MV067", "enum constructor payload arity does not match its variant")
					}
					for index, argument := range in.Args {
						use(argument)
						if index < len(fields) && valueType(argument) != "" && valueType(argument) != fields[index].Type {
							bad("VX-MV067", "enum constructor payload type does not match its variant field")
						}
					}
				case OpMath:
					for _, argument := range in.Args {
						use(argument)
					}
					mode, arithmetic, known := splitMathOperation(in.Text)
					validShape := known && in.Dest >= 0 && !in.Safepoint && in.Left == -1 && in.Right == -1 &&
						in.Slot == -1 && in.Callee == "" && len(in.Fields) == 0 && len(in.Args) == 2
					if !validShape {
						bad("VX-MV076", "integer math instruction has invalid operation metadata or operands")
						break
					}
					operandType := valueType(in.Args[0])
					durationMath := operandType == "time.Duration" && mode == "checked" && (arithmetic == "add" || arithmetic == "sub")
					if (!isIntegerType(operandType) && !durationMath) || valueType(in.Args[1]) != operandType {
						bad("VX-MV076", "integer math operands must have one matching integer type")
					}
					if mode == "checked" {
						enum, exists := enums[in.Type]
						if in.Type != "Option<"+operandType+">" || !exists || len(enum.Variants) != 2 ||
							enum.Variants[0] != "Some" || enum.Variants[1] != "None" ||
							len(enum.VariantFields) != 2 || len(enum.VariantFields[0]) != 1 ||
							enum.VariantFields[0][0].Type != operandType || len(enum.VariantFields[1]) != 0 {
							bad("VX-MV076", "checked integer math result must use the matching Option payload")
						}
					} else if in.Type != operandType {
						bad("VX-MV076", "wrapping or saturating integer math result type must match its operands")
					}
					if arithmetic != "add" && arithmetic != "sub" && arithmetic != "mul" {
						bad("VX-MV076", "integer math operation is unsupported")
					}
				case OpCheckedCast:
					useArgs := len(in.Args)
					for _, argument := range in.Args {
						use(argument)
					}
					layout, exists := enums[in.Type]
					sourceType := ""
					if useArgs == 1 {
						sourceType = valueType(in.Args[0])
					}
					validLayout := exists && in.Type == "Option<"+in.Text+">" && len(layout.Variants) == 2 &&
						layout.Variants[0] == "Some" && layout.Variants[1] == "None" && len(layout.VariantFields) == 2 &&
						len(layout.VariantFields[0]) == 1 && layout.VariantFields[0][0].Type == in.Text && len(layout.VariantFields[1]) == 0
					if in.Dest < 0 || in.Safepoint || in.Left != -1 || in.Right != -1 || in.Slot != -1 || in.Callee != "" || len(in.Fields) != 0 || useArgs != 1 || !numericType(sourceType) || !numericType(in.Text) || !validLayout {
						bad("VX-MV077", "checked cast has invalid numeric types, Option layout or operands")
					}
				case OpParameter:
					if in.Slot >= 0 && in.Slot < len(f.Params) {
						if f.Params[in.Slot].Type != in.Type {
							bad("VX-M022", "parameter type mismatch")
						}
					} else {
						bad("VX-M022", "parameter instruction does not match a parameter")
					}
				case OpLoad:
				case OpAddress:
					if in.Slot >= 0 && in.Slot < len(f.Locals) {
						if !f.Locals[in.Slot].Promoted || !mirReferenceType(in.Type) || mirReferenceTarget(in.Type) != f.Locals[in.Slot].Type {
							bad("VX-MV052", "address operation does not match a promoted local")
						}
					}
				case OpAllocate:
					if in.Slot < 0 || in.Slot >= len(f.Locals) || !f.Locals[in.Slot].Promoted || f.Locals[in.Slot].Type != in.Type {
						bad("VX-MV061", "allocation safepoint must target a promoted local with the matching type")
					}
				case OpPoll:
					if in.Dest != -1 || in.Type != "void" || in.Callee != "" || len(in.Args) != 0 ||
						in.Slot != -1 || in.Left != -1 || in.Right != -1 || in.Text != "" || len(in.Fields) != 0 {
						bad("VX-MV064", "polling safepoint must be a void instruction without operands")
					}
				case OpDeref:
					use(in.Left)
					sourceType := valueType(in.Left)
					if !mirReferenceType(sourceType) || mirReferenceTarget(sourceType) != in.Type {
						bad("VX-MV052", "dereference type does not match reference operand")
					}
				case OpFieldAddress:
					use(in.Left)
					sourceType := valueType(in.Left)
					structure, ok := structs[in.Text]
					resultMutable := strings.HasPrefix(in.Type, "ref mut ")
					sourceMutable := strings.HasPrefix(sourceType, "ref mut ")
					resultTarget := mirReferenceTarget(in.Type)
					if !ok || mirReferenceTarget(sourceType) != in.Text || resultMutable && !sourceMutable || in.Slot < 0 || in.Slot >= len(structure.Fields) || resultTarget != structure.Fields[in.Slot].Type {
						bad("VX-MV052", "field address does not match its reference and struct field")
					}
				case OpKeepAlive:
					use(in.Left)
					if in.Dest != -1 || in.Type != "void" || in.Safepoint || !mirReferenceType(valueType(in.Left)) || in.Right != -1 || in.Slot != -1 || in.Text != "" || len(in.Args) != 0 || len(in.Fields) != 0 {
						bad("VX-MV052", "keep-alive must use one managed reference without producing a value")
					}
				case OpDerefStore:
					use(in.Left)
					use(in.Right)
					sourceType := valueType(in.Left)
					if !strings.HasPrefix(sourceType, "ref mut ") || mirReferenceTarget(sourceType) != in.Type {
						bad("VX-MV052", "dereference store requires a matching mutable reference")
					}
					if valueType(in.Right) != "" && valueType(in.Right) != in.Type {
						bad("VX-MV052", "dereference store value does not match its target type")
					}
				case OpStore:
					use(in.Left)
					if in.Slot >= 0 && in.Slot < len(f.Locals) && valueType(in.Left) != "" && valueType(in.Left) != f.Locals[in.Slot].Type {
						bad("VX-M023", "stored value type does not match local type")
					}
				case OpUnary:
					use(in.Left)
					if in.Text == "!" {
						if valueType(in.Left) != "bool" || in.Type != "bool" {
							bad("VX-M024", "logical negation requires and returns bool")
						}
					} else if valueType(in.Left) != "" && valueType(in.Left) != in.Type {
						bad("VX-M025", "unary operand type does not match result type")
					}
				case OpBinary:
					use(in.Left)
					use(in.Right)
					lt, rt := valueType(in.Left), valueType(in.Right)
					if lt != "" && rt != "" && lt != rt {
						bad("VX-M026", "binary operand types differ")
					}
					switch in.Text {
					case "&&", "||":
						if lt != "bool" || rt != "bool" || in.Type != "bool" {
							bad("VX-M027", "logical operators require bool operands and result")
						}
					case "==", "!=", "<", "<=", ">", ">=":
						if in.Type != "bool" {
							bad("VX-M028", "comparison result must be bool")
						}
						if in.Text == "==" || in.Text == "!=" {
							if !equalityComparableType(lt, structs, enums, make(map[string]bool)) {
								bad("VX-M028", "equality comparison uses a type without equality")
							}
						} else if !numericType(lt) && lt != "char" {
							bad("VX-M028", "ordered comparison requires numeric or char operands")
						}
					default:
						if lt != "" && lt != in.Type {
							bad("VX-M029", "binary operand type does not match result")
						}
					}
				case OpCast:
					use(in.Left)
					sourceType := valueType(in.Left)
					durationCast := in.Text == "duration_from_ns" && sourceType == "u64" && in.Type == "time.Duration" ||
						in.Text == "duration_to_ns" && sourceType == "time.Duration" && in.Type == "u64"
					if !durationCast && (sourceType == "" || !numericType(sourceType) || !numericType(in.Type)) {
						bad("VX-M040", "cast must convert between numeric types")
					}
				case OpFormatString:
					use(in.Left)
					sourceType := valueType(in.Left)
					if in.Type != "str" || in.Text != sourceType || !formatStringType(sourceType) || in.Right != -1 || in.Slot != -1 || in.Callee != "" || len(in.Args) != 0 || len(in.Fields) != 0 || !in.Safepoint {
						bad("VX-MV075", "string formatting operation has invalid type or operands")
					}
				case OpStringConcat:
					if in.Type != "str" || in.Left != -1 || in.Right != -1 || in.Slot != -1 || in.Text != "" || in.Callee != "" || len(in.Args) != 2 || len(in.Fields) != 0 || !in.Safepoint {
						bad("VX-MV075", "string concatenation has invalid type or operands")
					}
					for _, argument := range in.Args {
						use(argument)
						if valueType(argument) != "str" {
							bad("VX-MV075", "string concatenation operands must both be str")
						}
					}
				case OpArray:
					_, element, ok := arrayParts(in.Type)
					for _, arg := range in.Args {
						use(arg)
						if ok && valueType(arg) != element {
							bad("VX-MV042", "array element type does not match array type")
						}
					}
				case OpTuple:
					parts, ok := TupleTypeParts(in.Type)
					if !ok || len(parts) != len(in.Args) {
						bad("VX-MV072", "tuple construction does not match its type")
					}
					for index, arg := range in.Args {
						use(arg)
						if ok && index < len(parts) && valueType(arg) != parts[index] {
							bad("VX-MV073", "tuple element type does not match tuple type")
						}
					}
				case OpStruct:
					structure, ok := structs[in.Type]
					for index, arg := range in.Args {
						use(arg)
						if ok && index < len(structure.Fields) && valueType(arg) != "" && valueType(arg) != structure.Fields[index].Type {
							bad("VX-MV051", "struct field value type does not match layout")
						}
					}
				case OpField:
					use(in.Left)
					baseType := valueType(in.Left)
					if parts, tuple := TupleTypeParts(baseType); tuple {
						if in.Slot < 0 || in.Slot >= len(parts) {
							bad("VX-MV050", "tuple index is outside its layout")
						} else if parts[in.Slot] != in.Type {
							bad("VX-MV052", "tuple field result type does not match layout")
						}
					} else {
						structure, ok := structs[baseType]
						if !ok || in.Slot < 0 || in.Slot >= len(structure.Fields) {
							bad("VX-MV050", "field index is outside its struct layout")
						} else if structure.Fields[in.Slot].Type != in.Type {
							bad("VX-MV052", "field result type does not match layout")
						}
					}
				case OpFieldStore:
					use(in.Left)
					use(in.Right)
					if valueType(in.Left) != in.Type || len(in.Fields) == 0 {
						bad("VX-MV057", "field store does not match a struct layout")
						break
					}
					currentType := in.Type
					for depth, fieldIndex := range in.Fields {
						structure, ok := structs[currentType]
						if !ok || fieldIndex < 0 || fieldIndex >= len(structure.Fields) {
							bad("VX-MV057", "field store path does not match a struct layout")
							break
						}
						currentType = structure.Fields[fieldIndex].Type
						if depth < len(in.Fields)-1 && structs[currentType].Name == "" {
							bad("VX-MV057", "intermediate field store path is not a struct")
							break
						}
					}
					if valueType(in.Right) != currentType {
						bad("VX-MV058", "field store value type does not match field")
					}
				case OpRefFieldStore:
					use(in.Left)
					use(in.Right)
					if valueType(in.Left) != "ref mut "+in.Type {
						bad("VX-MV057", "reference field store requires a matching mutable reference")
					}
					structure, ok := structs[in.Type]
					if !ok || in.Slot < 0 || in.Slot >= len(structure.Fields) {
						bad("VX-MV057", "reference field store index is outside its struct layout")
					} else if valueType(in.Right) != structure.Fields[in.Slot].Type {
						bad("VX-MV058", "reference field store value does not match its field")
					}
				case OpIndex:
					use(in.Left)
					use(in.Right)
					baseType := valueType(in.Left)
					_, element, ok := arrayParts(baseType)
					if sliceElement, _, slice := sliceTypeParts(baseType); slice {
						element, ok = sliceElement, true
					}
					if !ok || element != in.Type {
						bad("VX-MV043", "array index result type does not match base array")
					}
					if !numericType(valueType(in.Right)) || !isIntegerType(valueType(in.Right)) {
						bad("VX-MV044", "array index must be an integer")
					}
				case OpSliceRange:
					use(in.Left)
					use(in.Right)
					baseType := valueType(in.Left)
					baseElement, baseMutable, baseSlice := sliceTypeParts(baseType)
					resultElement, resultMutable, resultSlice := sliceTypeParts(in.Type)
					if !baseSlice || !resultSlice || baseElement != resultElement || (resultMutable && !baseMutable) {
						bad("VX-MV071", fmt.Sprintf("slice range result must preserve the base element type (destination %d, base %q, result %q)", in.Dest, baseType, in.Type))
					}
				case OpSliceStore:
					use(in.Left)
					use(in.Right)
					if len(in.Args) == 1 {
						use(in.Args[0])
					}
					element, mutable, slice := sliceTypeParts(valueType(in.Left))
					if !slice || !mutable || element != in.Type {
						bad("VX-MV072", "slice store requires a matching mutable slice")
					}
					if !isIntegerType(valueType(in.Right)) {
						bad("VX-MV072", "slice store index must be an integer")
					}
					if len(in.Args) == 1 && valueType(in.Args[0]) != in.Type {
						bad("VX-MV072", "slice store value does not match its element type")
					}
				case OpSliceLen:
					use(in.Left)
					if _, _, isSlice := sliceTypeParts(valueType(in.Left)); !isSlice {
						bad("VX-MV073", "slice length operand must be a slice")
					}
				case OpStringLen:
					use(in.Left)
					if valueType(in.Left) != "str" {
						bad("VX-MV076", "string byte length operand must be str")
					}
				case OpIndexStore:
					use(in.Left)
					use(in.Right)
					if in.Slot >= 0 && in.Slot < len(f.Locals) {
						_, element, ok := arrayParts(f.Locals[in.Slot].Type)
						if !ok || element != in.Type || valueType(in.Right) != in.Type {
							bad("VX-MV047", "array store value type does not match element")
						}
					}
					if !numericType(valueType(in.Left)) || !isIntegerType(valueType(in.Left)) {
						bad("VX-MV044", "array index must be an integer")
					}
				case OpCall:
					if in.Callee == "" && in.Left >= 0 {
						use(in.Left)
					}
					for _, v := range in.Args {
						use(v)
					}
					if sig, ok := funcs[in.Callee]; ok {
						if len(sig.Params) != len(in.Args) {
							bad("VX-M030", "call argument count mismatch")
						}
						for i, v := range in.Args {
							if i < len(sig.Params) && valueType(v) != "" && valueType(v) != sig.Params[i].Type {
								bad("VX-M031", "call argument type mismatch")
							}
						}
						want := sig.Result
						if want == "" {
							want = "void"
						}
						if in.Type != want {
							bad("VX-M032", "call result type mismatch")
						}
					} else if in.Callee == "" {
						calleeType := valueType(in.Left)
						parameters, result, valid := mirFunctionTypeParts(calleeType)
						if !valid || len(parameters) != len(in.Args) || result != in.Type {
							bad("VX-M034", "indirect call signature does not match the callee")
						} else {
							for index, argument := range in.Args {
								if valueType(argument) != parameters[index] {
									bad("VX-M031", "indirect call argument type mismatch")
								}
							}
						}
					} else if len(in.Callee) > 8 && in.Callee[len(in.Callee)-8:] == ".println" {
						if in.Type != "void" || len(in.Args) != 1 || !printableType(valueType(in.Args[0])) {
							bad("VX-M033", "println call shape is invalid")
						}
					} else if strings.HasSuffix(in.Callee, ".assert") {
						if in.Type != "void" || len(in.Args) != 1 || valueType(in.Args[0]) != "bool" {
							bad("VX-M033", "testing.assert call shape is invalid")
						}
					} else if in.Callee == "time.monotonic_ns" || in.Callee == "time.wall_time_ns" {
						if in.Type != "i64" || len(in.Args) != 0 || in.Left != -1 {
							bad("VX-M033", "std.time clock call shape is invalid")
						}
					} else if in.Callee == "os.argument_count" {
						if in.Type != "u64" || len(in.Args) != 0 || in.Left != -1 || !in.Safepoint {
							bad("VX-M033", "std.os argument_count call shape is invalid")
						}
					} else if in.Callee == "os.argument" {
						if in.Type != "Option<[]u8>" || len(in.Args) != 1 || valueType(in.Args[0]) != "u64" || in.Left != -1 || !in.Safepoint {
							bad("VX-M033", "std.os argument call shape is invalid")
						}
					} else if in.Callee == "os.environment" {
						if in.Type != "Option<[]u8>" || len(in.Args) != 1 || valueType(in.Args[0]) != "[]u8" || in.Left != -1 || !in.Safepoint {
							bad("VX-M033", "std.os environment call shape is invalid")
						}
					} else if in.Callee == "fs.read_file" {
						if in.Type != "Result<[]u8, i32>" || len(in.Args) != 2 || valueType(in.Args[0]) != "[]u8" || valueType(in.Args[1]) != "u64" || in.Left != -1 || !in.Safepoint {
							bad("VX-M033", "std.fs read_file call shape is invalid")
						}
					} else if in.Callee == "fs.write_file" {
						if in.Type != "Result<void, i32>" || len(in.Args) != 2 || valueType(in.Args[0]) != "[]u8" || valueType(in.Args[1]) != "[]u8" || in.Left != -1 || !in.Safepoint {
							bad("VX-M033", "std.fs write_file call shape is invalid")
						}
					} else if in.Callee == "fs.remove_file" {
						if in.Type != "Result<void, i32>" || len(in.Args) != 1 || valueType(in.Args[0]) != "[]u8" || in.Left != -1 || !in.Safepoint {
							bad("VX-M033", "std.fs remove_file call shape is invalid")
						}
					} else if in.Callee == "time.sleep_ns" {
						if in.Type != "Result<void, i32>" || len(in.Args) != 1 || valueType(in.Args[0]) != "u64" || in.Left != -1 || !in.Safepoint {
							bad("VX-M033", "std.time sleep call shape is invalid")
						}
					} else if in.Callee == "time.sleep" {
						if in.Type != "Result<void, i32>" || len(in.Args) != 1 || valueType(in.Args[0]) != "time.Duration" || in.Left != -1 || !in.Safepoint {
							bad("VX-M033", "std.time Duration sleep call shape is invalid")
						}
					} else if in.Callee == "io.write_all" {
						if in.Type != "Result<void, i32>" || len(in.Args) != 1 || valueType(in.Args[0]) != "str" || in.Left != -1 || !in.Safepoint {
							bad("VX-M033", "std.io.write_all call shape is invalid")
						}
					} else if in.Callee == "io.write_all_stderr" {
						if in.Type != "Result<void, i32>" || len(in.Args) != 1 || valueType(in.Args[0]) != "str" || in.Left != -1 || !in.Safepoint {
							bad("VX-M033", "std.io.write_all_stderr call shape is invalid")
						}
					} else if in.Callee == "io.write_all_bytes" {
						if in.Type != "Result<void, i32>" || len(in.Args) != 1 || valueType(in.Args[0]) != "[]u8" || in.Left != -1 || !in.Safepoint {
							bad("VX-M033", "std.io.write_all_bytes call shape is invalid")
						}
					} else if in.Callee == "io.read_some" {
						if in.Type != "Result<u64, i32>" || len(in.Args) != 1 || valueType(in.Args[0]) != "[]mut u8" || in.Left != -1 || !in.Safepoint {
							bad("VX-M033", "std.io.read_some call shape is invalid")
						}
					} else if in.Callee == "crypto.random_bytes" {
						if in.Type != "Result<void, i32>" || len(in.Args) != 1 || valueType(in.Args[0]) != "[]mut u8" || in.Left != -1 || !in.Safepoint {
							bad("VX-M033", "std.crypto.random_bytes call shape is invalid")
						}
					} else if in.Callee == "text.byte_length" {
						bad("VX-M034", "std.text.byte_length must lower to string_len")
					} else {
						bad("VX-M034", "call targets an unknown function '"+in.Callee+"'")
					}
					if (in.Type == "void" || in.Type == "never") && in.Dest != -1 {
						bad("VX-M035", "void or never call defines a value")
					}
					if in.Type != "void" && in.Type != "never" && in.Dest < 0 {
						bad("VX-M035", "value call has no destination")
					}
				case OpDeferPush:
					if in.Slot < 0 || in.Slot >= len(f.DeferSites) {
						break
					}
					site := f.DeferSites[in.Slot]
					for index, argument := range in.Args {
						use(argument)
						if index < len(site.ArgumentTypes) && valueType(argument) != site.ArgumentTypes[index] {
							bad("VX-MV074", "deferred argument type does not match its site signature")
						}
					}
					if site.Indirect {
						use(in.Left)
						if valueType(in.Left) != site.CalleeType {
							bad("VX-MV074", "deferred function value type does not match its site signature")
						}
					}
					payload, exists := structs[site.PayloadType]
					field := 0
					if site.Indirect && exists {
						if len(payload.Fields) == 0 || payload.Fields[0].Type != site.CalleeType {
							bad("VX-MV074", "deferred payload callee field has an invalid type")
						}
						field++
					}
					if exists && len(payload.Fields) != field+len(site.ArgumentTypes) {
						bad("VX-MV074", "deferred payload argument layout has an invalid shape")
					}
					if exists {
						for index, typ := range site.ArgumentTypes {
							if payload.Fields[field+index].Type != typ {
								bad("VX-MV074", "deferred payload argument field has an invalid type")
							}
						}
					}
				case OpDeferRun:
				}
			}
			t := b.Terminator
			switch t.Op {
			case TermCondBranch:
				checkUse(t.Value, b.ID, len(b.Instructions))
				if valueType(t.Value) != "" && valueType(t.Value) != "bool" {
					bad("VX-M036", "branch condition must be bool")
				}
			case TermReturn:
				if len(f.DeferSites) > 0 && (len(b.Instructions) == 0 || b.Instructions[len(b.Instructions)-1].Op != OpDeferRun) {
					bad("VX-MV075", "return path does not drain its dynamic defer stack")
				}
				if f.Result == "void" {
					if t.Value != -1 {
						bad("VX-M037", "void return carries a value")
					}
				} else if t.Value < 0 {
					bad("VX-M038", "value return has no value")
				} else {
					checkUse(t.Value, b.ID, len(b.Instructions))
					if valueType(t.Value) != "" && valueType(t.Value) != f.Result {
						bad("VX-M039", "return value type does not match function result")
					}
				}
			}
		}
		for _, diagnostic := range ValidateRootMaps(*f, structs, enums) {
			bad(diagnostic.Code, diagnostic.Message)
		}
	}
	return ds
}

func containsManagedPointer(typ string, structs map[string]Struct, seen map[string]bool) bool {
	if strings.HasPrefix(typ, "ref ") || strings.HasPrefix(typ, "[]") || typ == "str" {
		return true
	}
	if _, element, ok := arrayParts(typ); ok {
		return containsManagedPointer(element, structs, seen)
	}
	structure, ok := structs[typ]
	if !ok || seen[typ] {
		return false
	}
	seen[typ] = true
	for _, field := range structure.Fields {
		if containsManagedPointer(field.Type, structs, seen) {
			return true
		}
	}
	return false
}

func hasUntracedManagedLayout(typ string, structs map[string]Struct, seen map[string]bool) bool {
	if strings.HasPrefix(typ, "ref mut ") {
		return hasUntracedManagedLayout(strings.TrimPrefix(typ, "ref mut "), structs, seen)
	}
	if strings.HasPrefix(typ, "ref ") {
		return hasUntracedManagedLayout(strings.TrimPrefix(typ, "ref "), structs, seen)
	}
	if strings.HasPrefix(typ, "[]") {
		return false
	}
	if _, element, ok := arrayParts(typ); ok {
		return hasUntracedManagedLayout(element, structs, seen)
	}
	structure, ok := structs[typ]
	if !ok || seen[typ] {
		return false
	}
	seen[typ] = true
	for _, field := range structure.Fields {
		if hasUntracedManagedLayout(field.Type, structs, seen) {
			return true
		}
	}
	return false
}

func arrayParts(typ string) (length int, element string, ok bool) {
	if !strings.HasPrefix(typ, "[") {
		return 0, "", false
	}
	close := strings.IndexByte(typ, ']')
	if close <= 1 || close == len(typ)-1 {
		return 0, "", false
	}
	n, err := strconv.Atoi(typ[1:close])
	if err != nil || n < 0 {
		return 0, "", false
	}
	return n, typ[close+1:], true
}

func sameSet(a, b map[int]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func numericType(t string) bool {
	switch t {
	case "i8", "i16", "i32", "i64", "i128", "u8", "u16", "u32", "u64", "u128", "int", "uint", "byte", "f32", "f64":
		return true
	default:
		return false
	}
}

func printableType(t string) bool {
	return t == "str" || t == "bool" || t == "char" || numericType(t)
}

func equalityComparableType(typ string, structs map[string]Struct, enums map[string]Enum, visiting map[string]bool) bool {
	if numericType(typ) || typ == "bool" || typ == "char" || typ == "str" || strings.HasPrefix(typ, "ref ") {
		return true
	}
	if _, element, ok := arrayParts(typ); ok {
		return equalityComparableType(element, structs, enums, visiting)
	}
	if parts, ok := TupleTypeParts(typ); ok {
		for _, part := range parts {
			if !equalityComparableType(part, structs, enums, visiting) {
				return false
			}
		}
		return true
	}
	if visiting[typ] {
		return true
	}
	if structure, ok := structs[typ]; ok {
		visiting[typ] = true
		defer delete(visiting, typ)
		for _, field := range structure.Fields {
			if !equalityComparableType(field.Type, structs, enums, visiting) {
				return false
			}
		}
		return true
	}
	if enum, ok := enums[typ]; ok {
		visiting[typ] = true
		defer delete(visiting, typ)
		for _, fields := range enum.VariantFields {
			for _, field := range fields {
				if !equalityComparableType(field.Type, structs, enums, visiting) {
					return false
				}
			}
		}
		return true
	}
	return false
}

func isIntegerType(t string) bool { return t == "byte" || numericType(t) && t != "f32" && t != "f64" }

func splitMathOperation(operation string) (mode, arithmetic string, ok bool) {
	for _, candidate := range []string{"wrapping", "checked", "saturating"} {
		for _, op := range []string{"add", "sub", "mul"} {
			if operation == candidate+"_"+op {
				return candidate, op, true
			}
		}
	}
	return "", "", false
}

func isSafepoint(op Op) bool {
	return op == OpCall || op == OpAllocate || op == OpPoll || op == OpDeferPush || op == OpDeferRun || op == OpFormatString || op == OpStringConcat || op == OpClosureMake
}

func formatStringType(typ string) bool {
	return typ == "str" || typ == "char" || typ == "bool" || numericType(typ)
}

func mirReferenceType(typ string) bool { return strings.HasPrefix(typ, "ref ") }

func mirReferenceTarget(typ string) string {
	if strings.HasPrefix(typ, "ref mut ") {
		return strings.TrimPrefix(typ, "ref mut ")
	}
	return strings.TrimPrefix(typ, "ref ")
}
