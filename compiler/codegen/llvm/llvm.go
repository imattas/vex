// Package llvm emits LLVM 21 opaque-pointer textual IR for the supported Vex MIR subset.
package llvm

import (
	"encoding/hex"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"

	"vex/compiler/lexer"
	"vex/compiler/mir"
	runtimeabi "vex/compiler/runtime"
	compilertarget "vex/compiler/target"
)

type Diagnostic struct{ Code, Message string }

type value struct{ typ, ref string }
type emitter struct {
	b                      strings.Builder
	ds                     []Diagnostic
	values                 map[int]value
	locals                 []string
	arrayScratch           map[int]string
	temp, trap             int
	strings                []string
	stringIDs              map[string]int
	functions              map[string]mir.Function
	structs                map[string]mir.Struct
	enums                  map[string]mir.Enum
	structNames            map[string]string
	needPrintf, needFwrite bool
	needMemcmp             bool
	needErrorReport        bool
	needUnsignedPrintf     bool
	need128Formatter       bool
	gcDescriptors          map[string]string
	gcDescriptorTypes      []string
	rootFrames             []string
	rootPointers           []string
	localRoots             map[int][]string
	valueRoots             map[int][]string
	valueRootSpills        map[int]string
	valueRootTypes         map[int]string
	valueRootIDs           []int
	rootLiveness           rootLiveness
	rootedLocals           map[int]bool
	deferHead              string
	entryErrorType         string
	entryErrorDisplay      string
}

const i128FormatterIR = `
define internal void @vex.print.i128(i128 %value, i1 %is_signed) {
entry:
  %is_negative = icmp slt i128 %value, 0
  %negative = and i1 %is_signed, %is_negative
  %negated = sub i128 0, %value
  %magnitude = select i1 %negative, i128 %negated, i128 %value
  %buffer = alloca [40 x i8], align 1
  %end = getelementptr inbounds [40 x i8], ptr %buffer, i64 0, i64 40
  br label %digits
digits:
  %number = phi i128 [ %magnitude, %entry ], [ %quotient, %digits ]
  %position = phi ptr [ %end, %entry ], [ %previous, %digits ]
  %remainder = urem i128 %number, 10
  %quotient = udiv i128 %number, 10
  %digit = trunc i128 %remainder to i8
  %character = add i8 %digit, 48
  %previous = getelementptr inbounds i8, ptr %position, i64 -1
  store i8 %character, ptr %previous, align 1
  %finished = icmp eq i128 %quotient, 0
  br i1 %finished, label %finish, label %digits
finish:
  br i1 %negative, label %minus, label %write
minus:
  %start = getelementptr inbounds i8, ptr %previous, i64 -1
  store i8 45, ptr %start, align 1
  br label %write.minus
write.minus:
  br label %write
write:
  %output_start = phi ptr [ %previous, %finish ], [ %start, %write.minus ]
  %stream = load ptr, ptr @stdout
  %start_int = ptrtoint ptr %output_start to i64
  %end_int = ptrtoint ptr %end to i64
  %length = sub i64 %end_int, %start_int
  %ignored = call i64 @fwrite(ptr %output_start, i64 1, i64 %length, ptr %stream)
  %newline = call i32 @fputc(i32 10, ptr %stream)
  ret void
}
`

func Emit(m *mir.Module) ([]byte, []Diagnostic) {
	e := &emitter{values: map[int]value{}, stringIDs: map[string]int{}, functions: map[string]mir.Function{}, structs: map[string]mir.Struct{}, enums: map[string]mir.Enum{}, structNames: map[string]string{}, gcDescriptors: map[string]string{}, entryErrorType: m.EntryErrorType, entryErrorDisplay: m.EntryErrorDisplay}
	if m == nil {
		return nil, []Diagnostic{{"VX-L001", "cannot emit a nil MIR module"}}
	}
	for _, structure := range m.Structs {
		if structure.Name == "" {
			e.fail("VX-L020", "struct has an empty name")
			continue
		}
		if _, exists := e.structs[structure.Name]; exists {
			e.fail("VX-L020", "duplicate struct "+structure.Name)
		}
		e.structs[structure.Name] = structure
		e.structNames[structure.Name] = llvmStructName(structure.Name)
	}
	for _, enum := range m.Enums {
		if enum.Name == "" || len(enum.Variants) == 0 {
			e.fail("VX-L026", "enum must have a name and at least one variant")
			continue
		}
		if _, exists := e.enums[enum.Name]; exists {
			e.fail("VX-L026", "duplicate enum "+enum.Name)
			continue
		}
		if _, exists := e.structs[enum.Name]; exists {
			e.fail("VX-L026", "enum conflicts with struct "+enum.Name)
			continue
		}
		if len(enum.VariantFields) != 0 && len(enum.VariantFields) != len(enum.Variants) {
			e.fail("VX-L026", "enum payload layout does not match its variants: "+enum.Name)
			continue
		}
		seen := map[string]bool{}
		for _, variant := range enum.Variants {
			if variant == "" || seen[variant] {
				e.fail("VX-L026", "enum has empty or duplicate variant: "+enum.Name)
			}
			seen[variant] = true
		}
		e.enums[enum.Name] = enum
	}
	for _, f := range m.Functions {
		if _, ok := e.functions[f.Name]; ok {
			e.fail("VX-L002", "duplicate function "+f.Name)
		}
		e.functions[f.Name] = f
	}
	for _, f := range m.Functions {
		e.validate(f)
		for _, diagnostic := range mir.ValidateLoopPolls(f) {
			e.fail(diagnostic.Code, diagnostic.Message)
		}
		for _, diagnostic := range mir.ValidateRootMaps(f, e.structs, e.enums) {
			e.fail(diagnostic.Code, diagnostic.Message)
		}
	}
	for _, diagnostic := range mir.Verify(m) {
		e.fail(diagnostic.Code, diagnostic.Message)
	}
	if len(e.ds) > 0 {
		return nil, e.ds
	}
	// Strings are collected during function emission; globals are prepended afterward.
	var funcs strings.Builder
	for _, f := range m.Functions {
		e.emitFunction(f)
		funcs.WriteString(e.b.String())
		e.b.Reset()
	}
	for _, f := range m.Functions {
		for _, site := range f.DeferSites {
			e.emitDeferThunk(f, site)
			funcs.WriteString(e.b.String())
			e.b.Reset()
		}
	}
	if _, ok := e.functions["main"]; ok {
		e.emitMainWrapper()
		funcs.WriteString(e.b.String())
		e.b.Reset()
	}
	var out strings.Builder
	fmt.Fprintf(&out, "; Vex LLVM IR — Linux x86-64, opaque pointers\ntarget triple = %q\n\n", compilertarget.LinuxX8664)
	out.WriteString("@.vex.empty = private constant i8 0, align 1\n")
	for i, s := range e.strings {
		out.WriteString(fmt.Sprintf("@.vex.str.%d = private unnamed_addr constant [%d x i8] c\"%s\\00\", align 1\n", i, len([]byte(s))+1, escapeBytes([]byte(s))))
	}
	if len(e.strings) > 0 {
		out.WriteByte('\n')
	}
	if e.needPrintf {
		out.WriteString("@.vex.fmt.i = private unnamed_addr constant [6 x i8] c\"%lld\\0A\\00\", align 1\n")
		if e.needUnsignedPrintf {
			out.WriteString("@.vex.fmt.u = private unnamed_addr constant [6 x i8] c\"%llu\\0A\\00\", align 1\n")
		}
	}
	if e.needPrintf {
		out.WriteString("declare i32 @printf(ptr, ...)\n")
	}
	if e.needFwrite {
		out.WriteString("@stdout = external global ptr\ndeclare i64 @fwrite(ptr, i64, i64, ptr)\ndeclare i32 @fputc(i32, ptr)\n")
	}
	if e.needErrorReport {
		out.WriteString("declare void @vexrt_report_error(ptr)\n")
	}
	if e.needMemcmp {
		out.WriteString("declare i32 @memcmp(ptr, ptr, i64)\n")
	}
	for _, structure := range m.Structs {
		fields := make([]string, len(structure.Fields))
		for i, field := range structure.Fields {
			ft, ok := e.llvmType(field.Type)
			if !ok {
				e.fail("VX-L004", "unsupported struct field type "+field.Type)
				continue
			}
			fields[i] = ft
		}
		if len(e.ds) == 0 {
			fmt.Fprintf(&out, "%s = type { %s }\n", e.structNames[structure.Name], strings.Join(fields, ", "))
		}
	}
	for _, enum := range m.Enums {
		if !enumHasPayload(enum) {
			continue
		}
		variants := make([]string, len(enum.Variants))
		for variantIndex := range enum.Variants {
			fields := enum.VariantFields[variantIndex]
			llvmFields := make([]string, len(fields))
			for fieldIndex, field := range fields {
				fieldType, ok := e.llvmType(field.Type)
				if !ok {
					e.fail("VX-L004", "unsupported enum payload type "+field.Type)
					continue
				}
				llvmFields[fieldIndex] = fieldType
			}
			variants[variantIndex] = "{ " + strings.Join(llvmFields, ", ") + " }"
		}
		fmt.Fprintf(&out, "%s = type { i32, %s }\n", llvmEnumName(enum.Name), strings.Join(variants, ", "))
	}
	if len(m.Structs)+len(m.Enums) > 0 {
		out.WriteByte(10)
	}
	if len(e.gcDescriptorTypes) != 0 {
		out.WriteString("%vex.gc.variant = type { i64, ptr }\n%vex.gc.descriptor = type { i64, i64, ptr, i64, i64, ptr }\n")
		for i, typ := range e.gcDescriptorTypes {
			llvmTyp, _ := e.llvmType(typ)
			if enum, isEnum := e.enums[typ]; isEnum && enumHasPayload(enum) {
				variantConstants := make([]string, len(enum.Variants))
				for variantIndex := range enum.Variants {
					offsets, valid := e.enumVariantDescriptorOffsetExpressions(enum, variantIndex)
					if !valid {
						e.fail("VX-L021", "managed enum variant layout is unsupported or exceeds the pointer descriptor limit: "+typ)
						continue
					}
					offsetPointer := "ptr null"
					if len(offsets) != 0 {
						fmt.Fprintf(&out, "@.vex.gc.offsets.%d.%d = private constant [%d x i64] [%s], align 8\n", i, variantIndex, len(offsets), strings.Join(offsets, ", "))
						offsetPointer = fmt.Sprintf("ptr @.vex.gc.offsets.%d.%d", i, variantIndex)
					}
					variantConstants[variantIndex] = fmt.Sprintf("%%vex.gc.variant { i64 %d, %s }", len(offsets), offsetPointer)
				}
				fmt.Fprintf(&out, "@.vex.gc.variants.%d = private constant [%d x %%vex.gc.variant] [%s], align 8\n", i, len(variantConstants), strings.Join(variantConstants, ", "))
				tagOffset := fmt.Sprintf("i64 ptrtoint (ptr getelementptr (%s, ptr null, i32 0, i32 0) to i64)", llvmTyp)
				fmt.Fprintf(&out, "@.vex.gc.descriptor.%d = private constant %%vex.gc.descriptor { i64 ptrtoint (ptr getelementptr (%s, ptr null, i64 1) to i64), i64 0, ptr null, %s, i64 %d, ptr @.vex.gc.variants.%d }, align 8\n", i, llvmTyp, tagOffset, len(variantConstants), i)
				continue
			}
			offsets, valid := e.descriptorOffsetExpressions(typ)
			if !valid {
				e.fail("VX-L021", "managed layout is unsupported or exceeds the pointer descriptor limit: "+typ)
				continue
			}
			offsetPointer := "ptr null"
			if len(offsets) != 0 {
				fmt.Fprintf(&out, "@.vex.gc.offsets.%d = private constant [%d x i64] [%s], align 8\n", i, len(offsets), strings.Join(offsets, ", "))
				offsetPointer = fmt.Sprintf("ptr @.vex.gc.offsets.%d", i)
			}
			fmt.Fprintf(&out, "@.vex.gc.descriptor.%d = private constant %%vex.gc.descriptor { i64 ptrtoint (ptr getelementptr (%s, ptr null, i64 1) to i64), i64 %d, %s, i64 0, i64 0, ptr null }, align 8\n", i, llvmTyp, len(offsets), offsetPointer)
		}
		out.WriteByte('\n')
	}
	out.WriteString("declare void @vexrt_init(i32)\ndeclare void @vexrt_shutdown()\ndeclare void @vexrt_panic(i32) noreturn\ndeclare void @vexrt_assert_fail() noreturn\ndeclare i64 @vexrt_time_monotonic_ns()\ndeclare i64 @vexrt_time_wall_ns()\ndeclare i32 @vexrt_time_sleep_ns(i64)\ndeclare i32 @vexrt_fs_read_file(ptr, i64, i64, i64, ptr)\ndeclare i32 @vexrt_fs_write_file(ptr, i64, i64, ptr, i64, i64)\ndeclare i32 @vexrt_fs_remove_file(ptr, i64, i64)\ndeclare i32 @vexrt_io_write_all(ptr, i64)\ndeclare i64 @vexrt_io_read_some(ptr, i64)\ndeclare i32 @vexrt_crypto_random_bytes(ptr, i64)\ndeclare ptr @vexrt_alloc(ptr)\ndeclare ptr @vexrt_alloc_bytes(i64)\ndeclare void @vexrt_string_format_bool(i8, ptr)\ndeclare void @vexrt_string_format_char(i32, ptr)\ndeclare void @vexrt_string_format_i128(i128, i32, i8, ptr)\ndeclare void @vexrt_string_format_f64(double, i8, ptr)\ndeclare void @vexrt_string_concat(ptr, ptr, ptr)\ndeclare void @vexrt_root_push(ptr, ptr)\ndeclare void @vexrt_root_pop(ptr)\ndeclare void @vexrt_poll()\ndeclare void @vexrt_defer_push(ptr, ptr, ptr)\ndeclare void @vexrt_defer_run(ptr)\n")
	out.WriteString("declare i32 @vexrt_io_write_all_stderr(ptr, i64)\ndeclare void @vexrt_os_set_arguments(i32, ptr)\ndeclare i64 @vexrt_os_argument_count()\ndeclare i32 @vexrt_os_argument(i64, ptr)\ndeclare i32 @vexrt_os_environment(ptr, i64, i64, ptr)\n")
	for _, w := range []int{8, 16, 32, 64, 128} {
		for _, t := range []string{"sadd", "uadd", "ssub", "usub", "smul", "umul"} {
			out.WriteString(fmt.Sprintf("declare { i%d, i1 } @llvm.%s.with.overflow.i%d(i%d, i%d)\n", w, t, w, w, w))
		}
	}
	// Actual overflow intrinsic declarations depend on operand width and are added per use below.
	// The generic i64 declarations above are retained only when a matching operation occurs.
	out.WriteByte('\n')
	out.WriteString(funcs.String())
	if e.need128Formatter {
		out.WriteString(i128FormatterIR)
	}
	if len(e.ds) != 0 {
		return nil, e.ds
	}
	return []byte(out.String()), e.ds
}

func (e *emitter) fail(code, msg string) { e.ds = append(e.ds, Diagnostic{code, msg}) }
func (e *emitter) validate(f mir.Function) {
	if f.Name == "" || len(f.Blocks) == 0 {
		e.fail("VX-L003", "function has no name or basic blocks")
		return
	}
	if _, ok := e.llvmType(f.Result); !ok {
		e.fail("VX-L004", "unsupported function result type "+f.Result)
	}
	for _, p := range f.Params {
		if _, ok := e.llvmType(p.Type); !ok {
			e.fail("VX-L004", "unsupported parameter type "+p.Type)
		}
	}
	for _, l := range f.Locals {
		if _, ok := e.llvmType(l.Type); !ok {
			e.fail("VX-L004", "unsupported local type "+l.Type)
		}
	}
	allocationCounts := make([]int, len(f.Locals))
	for _, b := range f.Blocks {
		for _, instruction := range b.Instructions {
			if instruction.Safepoint != (instruction.Op == mir.OpCall || instruction.Op == mir.OpAllocate || instruction.Op == mir.OpPoll || instruction.Op == mir.OpDeferPush || instruction.Op == mir.OpDeferRun || instruction.Op == mir.OpFormatString || instruction.Op == mir.OpStringConcat || instruction.Op == mir.OpClosureMake) {
				e.fail("VX-L022", "calls, allocations, polls, dynamic defer operations, and dynamic string operations must be marked as safepoints")
			}
			if instruction.Op == mir.OpPoll && (instruction.Dest != -1 || instruction.Type != "void" ||
				instruction.Callee != "" || len(instruction.Args) != 0 || instruction.Slot != -1 ||
				instruction.Left != -1 || instruction.Right != -1 || instruction.Text != "" || len(instruction.Fields) != 0) {
				e.fail("VX-L025", "polling safepoint must be a void instruction without operands")
			}
			if instruction.Op == mir.OpAllocate &&
				(instruction.Slot < 0 || instruction.Slot >= len(f.Locals) || !f.Locals[instruction.Slot].Promoted || f.Locals[instruction.Slot].Type != instruction.Type) {
				e.fail("VX-L023", "allocation safepoint must target a matching promoted local")
			} else if instruction.Op == mir.OpAllocate {
				allocationCounts[instruction.Slot]++
			}
		}
		if b.ID < 0 || b.ID >= len(f.Blocks) || f.Blocks[b.ID].ID != b.ID {
			e.fail("VX-L005", "basic block IDs must be dense and ordered")
		}
		if b.Terminator.Op == mir.TermInvalid {
			e.fail("VX-L006", fmt.Sprintf("block %d has invalid terminator", b.ID))
		}
	}
	for slot, local := range f.Locals {
		if local.Promoted && allocationCounts[slot] != 1 {
			e.fail("VX-L024", fmt.Sprintf("promoted local %d must have exactly one allocation safepoint", slot))
		} else if !local.Promoted && allocationCounts[slot] != 0 {
			e.fail("VX-L024", fmt.Sprintf("non-promoted local %d must not have an allocation safepoint", slot))
		}
	}
	if f.Name == "main" && len(f.Params) != 0 {
		e.fail("VX-L007", "entry function main must not take parameters")
	}
	if f.Name == "main" && f.Result != "void" && f.Result != "i32" && e.entryErrorType == "" {
		e.fail("VX-L007", "entry function main must return void or i32")
	}
}
func llvmType(t string) (string, bool) {
	if isRefType(t) {
		return "ptr", true
	}
	if strings.HasPrefix(t, "[") {
		length, element, ok := arrayParts(t)
		if !ok {
			return "", false
		}
		llvmElement, ok := llvmType(element)
		if !ok {
			return "", false
		}
		return fmt.Sprintf("[%d x %s]", length, llvmElement), true
	}
	switch t {
	case "i8", "u8", "byte":
		return "i8", true
	case "i16", "u16":
		return "i16", true
	case "i32", "u32", "char":
		return "i32", true
	case "i64", "u64", "int", "uint":
		return "i64", true
	case "time.Duration":
		return "i64", true
	case "i128", "u128":
		return "i128", true
	case "bool":
		return "i1", true
	case "f32":
		return "float", true
	case "f64":
		return "double", true
	case "str":
		return "{ ptr, i64 }", true
	case "void":
		return "void", true
	case "never":
		return "void", true
	}
	return "", false
}
func (e *emitter) llvmType(t string) (string, bool) {
	if strings.HasPrefix(t, "fn(") {
		return "{ ptr, ptr }", true
	}
	if enum, ok := e.enums[t]; ok {
		if enumHasPayload(enum) {
			return llvmEnumName(enum.Name), true
		}
		return "i32", true
	}
	if name, ok := e.structNames[t]; ok {
		return name, true
	}
	if parts, ok := mir.TupleTypeParts(t); ok {
		fields := make([]string, len(parts))
		for i, part := range parts {
			fieldType, valid := e.llvmType(part)
			if !valid {
				return "", false
			}
			fields[i] = fieldType
		}
		return "{ " + strings.Join(fields, ", ") + " }", true
	}
	if strings.HasPrefix(t, "[]") {
		return "{ ptr, i64, i64 }", true
	}
	if strings.HasPrefix(t, "[") {
		length, element, ok := arrayParts(t)
		if !ok {
			return "", false
		}
		llvmElement, ok := e.llvmType(element)
		if !ok {
			return "", false
		}
		return fmt.Sprintf("[%d x %s]", length, llvmElement), true
	}
	return llvmType(t)
}

func enumHasPayload(enum mir.Enum) bool {
	for _, fields := range enum.VariantFields {
		if len(fields) != 0 {
			return true
		}
	}
	return false
}
func bitWidth(t string) int {
	switch t {
	case "i8", "u8", "byte":
		return 8
	case "i16", "u16":
		return 16
	case "i32", "u32", "char":
		return 32
	case "i64", "u64", "int", "uint":
		return 64
	case "time.Duration":
		return 64
	case "i128", "u128":
		return 128
	}
	return 0
}
func signed(t string) bool       { return strings.HasPrefix(t, "i") || t == "int" }
func (e *emitter) name() string  { n := e.temp; e.temp++; return fmt.Sprintf("%%v%d", n) }
func (e *emitter) label() string { n := e.trap; e.trap++; return fmt.Sprintf("trap.cont.%d", n) }
func (e *emitter) emitFunction(f mir.Function) {
	ret, _ := e.llvmType(f.Result)
	fmt.Fprintf(&e.b, "define %s @%s(ptr %%closure.env", ret, llvmFunctionName(f.Name))
	for i, p := range f.Params {
		e.b.WriteString(", ")
		t, _ := e.llvmType(p.Type)
		fmt.Fprintf(&e.b, "%s %%arg%d", t, i)
	}
	e.b.WriteString(")")
	if f.Result == "never" {
		e.b.WriteString(" noreturn")
	}
	e.b.WriteString(" {\n")
	e.values = map[int]value{}
	e.locals = make([]string, len(f.Locals))
	e.arrayScratch = make(map[int]string)
	e.rootFrames = nil
	e.rootPointers = nil
	e.localRoots = make(map[int][]string)
	e.valueRoots = make(map[int][]string)
	e.valueRootSpills = make(map[int]string)
	e.valueRootTypes = make(map[int]string)
	e.valueRootIDs = nil
	e.rootLiveness = computeRootLiveness(f, e.typeHasManagedPointers)
	e.rootedLocals = e.rootLiveness.rootLocals(f)
	e.deferHead = ""
	e.temp = 0
	e.trap = 0
	valueTypes := make(map[int]string)
	for _, block := range f.Blocks {
		for _, in := range block.Instructions {
			if in.Dest >= 0 {
				valueTypes[in.Dest] = in.Type
			}
		}
	}
	for _, p := range f.Params {
		if _, valid := e.managedPointerPaths(p.Type); !valid {
			e.fail("VX-L021", "managed parameter layout is unsupported: "+p.Type)
		}
	}
	if _, valid := e.managedPointerPaths(f.Result); !valid {
		e.fail("VX-L021", "managed result layout is unsupported: "+f.Result)
	}
	for _, local := range f.Locals {
		if _, valid := e.managedPointerPaths(local.Type); !valid {
			e.fail("VX-L021", "managed local layout is unsupported: "+local.Type)
		}
	}
	for _, block := range f.Blocks {
		for _, instruction := range block.Instructions {
			if _, valid := e.managedPointerPaths(instruction.Type); !valid {
				e.fail("VX-L021", "managed instruction layout is unsupported: "+instruction.Type)
			}
		}
	}
	for _, b := range f.Blocks {
		fmt.Fprintf(&e.b, "b%d:\n", b.ID)
		if b.ID == 0 {
			for i, l := range f.Locals {
				t, _ := e.llvmType(l.Type)
				slot := e.name()
				if l.Promoted {
					e.locals[i] = slot
					fmt.Fprintf(&e.b, "  %s = alloca ptr\n  store ptr null, ptr %s\n", slot, slot)
				} else {
					e.locals[i] = slot
					fmt.Fprintf(&e.b, "  %s = alloca %s\n", slot, t)
					if e.typeHasManagedPointers(l.Type) {
						fmt.Fprintf(&e.b, "  store %s zeroinitializer, ptr %s\n", t, slot)
					}
				}
				if e.rootedLocals[i] {
					var rootSlots []string
					if l.Promoted {
						rootSlots = []string{e.locals[i]}
					} else {
						var valid bool
						rootSlots, valid = e.appendRootPaths(e.locals[i], l.Type)
						if !valid {
							e.fail("VX-L021", "cannot enumerate local root slots for "+l.Type)
						}
					}
					e.localRoots[i] = rootSlots
					for _, rootSlot := range rootSlots {
						frame := e.name()
						e.rootFrames = append(e.rootFrames, frame)
						e.rootPointers = append(e.rootPointers, rootSlot)
						fmt.Fprintf(&e.b, "  %s = alloca { ptr, ptr }\n", frame)
					}
				}
			}
			if len(f.DeferSites) != 0 {
				e.deferHead = e.name()
				fmt.Fprintf(&e.b, "  %s = alloca ptr\n  store ptr null, ptr %s\n", e.deferHead, e.deferHead)
			}
			valueTypes := make(map[int]string)
			for _, block := range f.Blocks {
				for _, instruction := range block.Instructions {
					if instruction.Dest >= 0 {
						valueTypes[instruction.Dest] = instruction.Type
					}
				}
			}
			for _, id := range e.rootLiveness.rootValues(f) {
				valueType := valueTypes[id]
				llvmValueType, ok := e.llvmType(valueType)
				if !ok {
					e.fail("VX-L021", "cannot spill managed value type "+valueType)
					continue
				}
				valueSlot := e.name()
				e.valueRootSpills[id] = valueSlot
				e.valueRootTypes[id] = valueType
				fmt.Fprintf(&e.b, "  %s = alloca %s\n  store %s zeroinitializer, ptr %s\n", valueSlot, llvmValueType, llvmValueType, valueSlot)
				rootSlots, valid := e.appendRootPaths(valueSlot, valueType)
				if !valid {
					e.fail("VX-L021", "cannot enumerate SSA root slots for "+valueType)
					continue
				}
				e.valueRoots[id] = rootSlots
				e.valueRootIDs = append(e.valueRootIDs, id)
				for _, rootSlot := range rootSlots {
					frame := e.name()
					e.rootFrames = append(e.rootFrames, frame)
					e.rootPointers = append(e.rootPointers, rootSlot)
					fmt.Fprintf(&e.b, "  %s = alloca { ptr, ptr }\n", frame)
				}
			}
			for i, frame := range e.rootFrames {
				fmt.Fprintf(&e.b, "  call void @vexrt_root_push(ptr %s, ptr %s)\n", frame, e.rootPointers[i])
			}
			// Keep incoming references rooted before any later allocation in this function.
			for i, p := range f.Params {
				if (isRefType(p.Type) || strings.HasPrefix(p.Type, "[]")) && i < len(e.locals) && e.rootedLocals[i] {
					if isRefType(p.Type) {
						fmt.Fprintf(&e.b, "  store ptr %%arg%d, ptr %s\n", i, e.locals[i])
					} else {
						slicePtr := e.name()
						fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64, i64 } %%arg%d, 0\n", slicePtr, i)
						rootSlot := e.name()
						fmt.Fprintf(&e.b, "  %s = getelementptr inbounds { ptr, i64, i64 }, ptr %s, i64 0, i32 0\n  store ptr %s, ptr %s\n", rootSlot, e.locals[i], slicePtr, rootSlot)
					}
				}
			}
			for _, block := range f.Blocks {
				for _, in := range block.Instructions {
					if in.Op == mir.OpIndex {
						if strings.HasPrefix(valueTypes[in.Left], "[]") {
							continue
						}
						arrayType, ok := e.llvmType(valueTypes[in.Left])
						if !ok {
							e.fail("VX-L008", "invalid array type for index scratch")
							continue
						}
						ptr := e.name()
						e.arrayScratch[in.Dest] = ptr
						fmt.Fprintf(&e.b, "  %s = alloca %s\n", ptr, arrayType)
					}
				}
			}
		}
		for index, in := range b.Instructions {
			e.instruction(f, in)
			e.clearDeadRoots(f, instructionPosition{block: b.ID, index: index})
		}
		e.terminator(f, b.Terminator)
	}
	e.b.WriteString("}\n\n")
}

func isRefType(t string) bool { return strings.HasPrefix(t, "ref ") }

func (e *emitter) clearDeadRoots(function mir.Function, position instructionPosition) {
	localLive := e.rootLiveness.localsAfter[position]
	for slot := range function.Locals {
		if !localLive[slot] {
			for _, rootSlot := range e.localRoots[slot] {
				fmt.Fprintf(&e.b, "  store ptr null, ptr %s\n", rootSlot)
			}
		}
	}
	valueLive := e.rootLiveness.valuesAfter[position]
	for _, id := range e.valueRootIDs {
		if !valueLive[id] {
			for _, rootSlot := range e.valueRoots[id] {
				fmt.Fprintf(&e.b, "  store ptr null, ptr %s\n", rootSlot)
			}
		}
	}
}

func refTarget(t string) string {
	if strings.HasPrefix(t, "ref mut ") {
		return strings.TrimPrefix(t, "ref mut ")
	}
	return strings.TrimPrefix(t, "ref ")
}

func (e *emitter) gcDescriptor(t string) string {
	if name, ok := e.gcDescriptors[t]; ok {
		return name
	}
	name := fmt.Sprintf("@.vex.gc.descriptor.%d", len(e.gcDescriptorTypes))
	e.gcDescriptors[t] = name
	e.gcDescriptorTypes = append(e.gcDescriptorTypes, t)
	return name
}
func (e *emitter) structValue(i mir.Instruction) {
	layout, ok := e.structs[i.Type]
	if !ok || len(layout.Fields) != len(i.Args) {
		e.fail("VX-L008", "struct construction does not match its layout")
		return
	}
	value := "poison"
	for index, id := range i.Args {
		arg, ok := e.get(id)
		if !ok {
			return
		}
		if arg.typ != layout.Fields[index].Type {
			e.fail("VX-L008", "struct field type mismatch")
			return
		}
		ft, _ := e.llvmType(arg.typ)
		updated := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s %s, %s %s, %d\n", updated, e.structNames[i.Type], value, ft, arg.ref, index)
		value = updated
	}
	e.put(i, value)
}
func (e *emitter) fieldAddress(i mir.Instruction) {
	base, ok := e.get(i.Left)
	if !ok {
		return
	}
	structure, exists := e.structs[i.Text]
	if !exists || !isRefType(base.typ) || refTarget(base.typ) != i.Text || !isRefType(i.Type) || strings.HasPrefix(i.Type, "ref mut ") && !strings.HasPrefix(base.typ, "ref mut ") || i.Slot < 0 || i.Slot >= len(structure.Fields) || refTarget(i.Type) != structure.Fields[i.Slot].Type {
		e.fail("VX-L008", "field address does not match its reference and struct field")
		return
	}
	address := e.name()
	fmt.Fprintf(&e.b, "  %s = getelementptr inbounds %s, ptr %s, i32 0, i32 %d\n", address, e.structNames[i.Text], base.ref, i.Slot)
	e.put(i, address)
}

func (e *emitter) fieldValue(i mir.Instruction) {
	source, ok := e.get(i.Left)
	if !ok {
		return
	}
	if parts, tuple := mir.TupleTypeParts(source.typ); tuple {
		if i.Slot < 0 || i.Slot >= len(parts) || parts[i.Slot] != i.Type {
			e.fail("VX-L008", "tuple projection does not match its layout")
			return
		}
		result := e.name()
		llvmType, valid := e.llvmType(source.typ)
		if !valid {
			e.fail("VX-L008", "tuple type has no LLVM layout")
			return
		}
		fmt.Fprintf(&e.b, "  %s = extractvalue %s %s, %d\n", result, llvmType, source.ref, i.Slot)
		e.put(i, result)
		return
	}
	structure, ok := e.structs[source.typ]
	if !ok || i.Slot < 0 || i.Slot >= len(structure.Fields) || structure.Fields[i.Slot].Type != i.Type {
		e.fail("VX-L008", "field access does not match its layout")
		return
	}
	result := e.name()
	fmt.Fprintf(&e.b, "  %s = extractvalue %s %s, %d\n", result, e.structNames[source.typ], source.ref, i.Slot)
	e.put(i, result)
}
func (e *emitter) fieldStore(f mir.Function, i mir.Instruction) {
	if i.Slot < 0 || i.Slot >= len(e.locals) {
		e.fail("VX-L008", "field store local slot is out of range")
		return
	}
	_, ok := e.structs[i.Type]
	if !ok || len(i.Fields) == 0 {
		e.fail("VX-L008", "field store does not match a struct layout")
		return
	}
	base, ok := e.get(i.Left)
	if !ok {
		return
	}
	field, ok := e.get(i.Right)
	if !ok {
		return
	}
	if base.typ != i.Type {
		e.fail("VX-L008", "field store base does not match layout")
		return
	}
	containers := []value{base}
	current := base
	for _, index := range i.Fields[:len(i.Fields)-1] {
		layout, exists := e.structs[current.typ]
		if !exists || index < 0 || index >= len(layout.Fields) {
			e.fail("VX-L008", "field store path does not match a struct layout")
			return
		}
		childType := layout.Fields[index].Type
		if _, exists := e.structs[childType]; !exists {
			e.fail("VX-L008", "intermediate field store path is not a struct")
			return
		}
		childName := e.name()
		fmt.Fprintf(&e.b, "  %s = extractvalue %s %s, %d\n", childName, e.structNames[current.typ], current.ref, index)
		current = value{typ: childType, ref: childName}
		containers = append(containers, current)
	}
	layout, exists := e.structs[current.typ]
	leafIndex := i.Fields[len(i.Fields)-1]
	if !exists || leafIndex < 0 || leafIndex >= len(layout.Fields) || field.typ != layout.Fields[leafIndex].Type {
		e.fail("VX-L008", "field store value does not match layout")
		return
	}
	updated := e.name()
	fieldLLVM, _ := e.llvmType(field.typ)
	fmt.Fprintf(&e.b, "  %s = insertvalue %s %s, %s %s, %d\n", updated, e.structNames[current.typ], current.ref, fieldLLVM, field.ref, leafIndex)
	updatedType := current.typ
	for depth := len(containers) - 2; depth >= 0; depth-- {
		parent := containers[depth]
		parentIndex := i.Fields[depth]
		parentLayout := e.structs[parent.typ]
		childType := parentLayout.Fields[parentIndex].Type
		childLLVM, _ := e.llvmType(childType)
		next := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s %s, %s %s, %d\n", next, e.structNames[parent.typ], parent.ref, childLLVM, updated, parentIndex)
		updated = next
		updatedType = parent.typ
	}
	if updatedType != i.Type {
		e.fail("VX-L008", "rebuilt field store has the wrong root type")
		return
	}
	address := e.locals[i.Slot]
	if f.Locals[i.Slot].Promoted {
		address = e.name()
		fmt.Fprintf(&e.b, "  %s = load ptr, ptr %s\n", address, e.locals[i.Slot])
	}
	fmt.Fprintf(&e.b, "  store %s %s, ptr %s\n", e.structNames[i.Type], updated, address)
}

func (e *emitter) refFieldStore(i mir.Instruction) {
	reference, ok := e.get(i.Left)
	if !ok {
		return
	}
	value, ok := e.get(i.Right)
	if !ok {
		return
	}
	structure, exists := e.structs[i.Type]
	if !exists || !strings.HasPrefix(reference.typ, "ref mut ") || refTarget(reference.typ) != i.Type || i.Slot < 0 || i.Slot >= len(structure.Fields) {
		e.fail("VX-L008", "reference field store does not match its struct layout")
		return
	}
	field := structure.Fields[i.Slot]
	if value.typ != field.Type {
		e.fail("VX-L008", "reference field store value does not match its field")
		return
	}
	fieldType, valid := e.llvmType(field.Type)
	if !valid {
		e.fail("VX-L008", "reference field store field type has no LLVM layout")
		return
	}
	address := e.name()
	fmt.Fprintf(&e.b, "  %s = getelementptr inbounds %s, ptr %s, i32 0, i32 %d\n  store %s %s, ptr %s\n", address, e.structNames[i.Type], reference.ref, i.Slot, fieldType, value.ref, address)
}
func (e *emitter) get(id int) (value, bool) {
	v, ok := e.values[id]
	if !ok {
		e.fail("VX-L008", fmt.Sprintf("use of undefined MIR value %d", id))
	}
	return v, ok
}
func (e *emitter) put(i mir.Instruction, ref string) {
	if i.Dest < 0 {
		e.fail("VX-L008", "value-producing MIR instruction has no destination")
		return
	}
	if _, ok := e.values[i.Dest]; ok {
		e.fail("VX-L008", fmt.Sprintf("duplicate MIR value %d", i.Dest))
	}
	e.values[i.Dest] = value{i.Type, ref}
	if spill := e.valueRootSpills[i.Dest]; spill != "" {
		llvmType, _ := e.llvmType(e.valueRootTypes[i.Dest])
		fmt.Fprintf(&e.b, "  store %s %s, ptr %s\n", llvmType, ref, spill)
	}
}

func (e *emitter) staticString(value string) string {
	idx, found := e.stringIDs[value]
	if !found {
		idx = len(e.strings)
		e.stringIDs[value] = idx
		e.strings = append(e.strings, value)
	}
	p := e.name()
	fmt.Fprintf(&e.b, "  %s = insertvalue { ptr, i64 } poison, ptr getelementptr inbounds ([%d x i8], ptr @.vex.str.%d, i64 0, i64 0), 0\n", p, len([]byte(value))+1, idx)
	q := e.name()
	fmt.Fprintf(&e.b, "  %s = insertvalue { ptr, i64 } %s, i64 %d, 1\n", q, p, len([]byte(value)))
	return q
}

func (e *emitter) formatString(instruction mir.Instruction) {
	value, ok := e.get(instruction.Left)
	if !ok || value.typ != instruction.Text || instruction.Type != "str" {
		e.fail("VX-L032", "string formatting operand type does not match its MIR type")
		return
	}
	out := e.name()
	fmt.Fprintf(&e.b, "  %s = alloca { ptr, i64 }, align 8\n", out)
	switch value.typ {
	case "bool":
		boolean := e.name()
		fmt.Fprintf(&e.b, "  %s = zext i1 %s to i8\n", boolean, value.ref)
		fmt.Fprintf(&e.b, "  call void @vexrt_string_format_bool(i8 %s, ptr %s)\n", boolean, out)
	case "char":
		fmt.Fprintf(&e.b, "  call void @vexrt_string_format_char(i32 %s, ptr %s)\n", value.ref, out)
	case "f32", "f64":
		floatValue := value.ref
		if value.typ == "f32" {
			floatValue = e.name()
			fmt.Fprintf(&e.b, "  %s = fpext float %s to double\n", floatValue, value.ref)
		}
		flag := 0
		if value.typ == "f32" {
			flag = 1
		}
		fmt.Fprintf(&e.b, "  call void @vexrt_string_format_f64(double %s, i8 %d, ptr %s)\n", floatValue, flag, out)
	default:
		width := bitWidth(value.typ)
		if width == 0 {
			e.fail("VX-L032", "unsupported primitive string formatting type "+value.typ)
			return
		}
		integer := value.ref
		if width < 128 {
			integer = e.name()
			extension := "zext"
			if signed(value.typ) {
				extension = "sext"
			}
			fmt.Fprintf(&e.b, "  %s = %s i%d %s to i128\n", integer, extension, width, value.ref)
		}
		flag := 0
		if signed(value.typ) {
			flag = 1
		}
		fmt.Fprintf(&e.b, "  call void @vexrt_string_format_i128(i128 %s, i32 %d, i8 %d, ptr %s)\n", integer, width, flag, out)
	}
	formatted := e.name()
	fmt.Fprintf(&e.b, "  %s = load { ptr, i64 }, ptr %s\n", formatted, out)
	e.put(instruction, formatted)
}

func (e *emitter) concatString(instruction mir.Instruction) {
	if len(instruction.Args) != 2 {
		e.fail("VX-L032", "string concatenation requires two operands")
		return
	}
	left, leftOK := e.get(instruction.Args[0])
	right, rightOK := e.get(instruction.Args[1])
	if !leftOK || !rightOK || left.typ != "str" || right.typ != "str" {
		e.fail("VX-L032", "string concatenation operands must be str")
		return
	}
	leftSlot, rightSlot, out := e.name(), e.name(), e.name()
	fmt.Fprintf(&e.b, "  %s = alloca { ptr, i64 }, align 8\n  store { ptr, i64 } %s, ptr %s\n", leftSlot, left.ref, leftSlot)
	fmt.Fprintf(&e.b, "  %s = alloca { ptr, i64 }, align 8\n  store { ptr, i64 } %s, ptr %s\n", rightSlot, right.ref, rightSlot)
	fmt.Fprintf(&e.b, "  %s = alloca { ptr, i64 }, align 8\n  call void @vexrt_string_concat(ptr %s, ptr %s, ptr %s)\n", out, leftSlot, rightSlot, out)
	result := e.name()
	fmt.Fprintf(&e.b, "  %s = load { ptr, i64 }, ptr %s\n", result, out)
	e.put(instruction, result)
}

func (e *emitter) instruction(f mir.Function, i mir.Instruction) {
	t, ok := e.llvmType(i.Type)
	if !ok {
		e.fail("VX-L004", "unsupported instruction type "+i.Type)
		return
	}
	switch i.Op {
	case mir.OpConst:
		if i.Type == "str" {
			s, err := decodeVexString(i.Text)
			if err != nil {
				e.fail("VX-L009", "invalid static string literal")
				return
			}
			e.put(i, e.staticString(s))
			return
		}
		if element, _, isSlice := sliceTypeParts(i.Type); isSlice && (element == "u8" || element == "byte") {
			data, err := lexer.DecodeByteStringLiteral(i.Text)
			if err != nil {
				e.fail("VX-L009", "invalid byte string literal")
				return
			}
			key := string(data)
			idx, found := e.stringIDs[key]
			if !found {
				idx = len(e.strings)
				e.stringIDs[key] = idx
				e.strings = append(e.strings, key)
			}
			pointer := e.name()
			fmt.Fprintf(&e.b, "  %s = getelementptr inbounds [%d x i8], ptr @.vex.str.%d, i64 0, i64 0\n", pointer, len(data)+1, idx)
			view := "poison"
			for field, value := range []string{pointer, "0", strconv.Itoa(len(data))} {
				updated := e.name()
				valueType := "i64"
				if field == 0 {
					valueType = "ptr"
				}
				fmt.Fprintf(&e.b, "  %s = insertvalue { ptr, i64, i64 } %s, %s %s, %d\n", updated, view, valueType, value, field)
				view = updated
			}
			e.put(i, view)
			return
		}
		c, err := constant(i.Type, i.Text)
		if err != nil {
			e.fail("VX-L009", err.Error())
			return
		}
		e.put(i, c)
	case mir.OpStringConst:
		e.put(i, e.staticString(i.Text))
	case mir.OpFormatString:
		e.formatString(i)
	case mir.OpStringConcat:
		e.concatString(i)
	case mir.OpMath:
		e.integerMath(i)
	case mir.OpFunctionRef:
		function, exists := e.functions[i.Text]
		if !exists || mir.FunctionValueType(function) != i.Type {
			e.fail("VX-L014", "function reference has an unknown symbol or mismatched signature")
			return
		}
		functionValue := e.name()
		functionValueWithEnv := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue { ptr, ptr } zeroinitializer, ptr @%s, 0\n", functionValue, llvmFunctionName(i.Text))
		fmt.Fprintf(&e.b, "  %s = insertvalue { ptr, ptr } %s, ptr null, 1\n", functionValueWithEnv, functionValue)
		e.put(i, functionValueWithEnv)
	case mir.OpClosureMake:
		function, exists := e.functions[i.Text]
		environment, hasEnvironment := e.structs[i.Callee]
		if !exists || mir.FunctionValueType(function) != i.Type || !hasEnvironment || function.EnvType != i.Callee || len(environment.Fields) != max(1, len(i.Args)) {
			e.fail("VX-L014", "closure target or environment layout does not match its function value")
			return
		}
		descriptor := e.gcDescriptor(i.Callee)
		env := e.name()
		fmt.Fprintf(&e.b, "  %s = call ptr @vexrt_alloc(ptr %s)\n", env, descriptor)
		for index, argumentID := range i.Args {
			argument, ok := e.get(argumentID)
			if !ok || argument.typ != environment.Fields[index].Type {
				e.fail("VX-L014", "closure capture does not match its environment field")
				return
			}
			field := e.name()
			fieldType, _ := e.llvmType(argument.typ)
			fmt.Fprintf(&e.b, "  %s = getelementptr inbounds %s, ptr %s, i32 0, i32 %d\n  store %s %s, ptr %s\n", field, e.structNames[i.Callee], env, index, fieldType, argument.ref, field)
		}
		functionValue := e.name()
		functionValueWithEnv := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue { ptr, ptr } zeroinitializer, ptr @%s, 0\n", functionValue, llvmFunctionName(i.Text))
		fmt.Fprintf(&e.b, "  %s = insertvalue { ptr, ptr } %s, ptr %s, 1\n", functionValueWithEnv, functionValue, env)
		e.put(i, functionValueWithEnv)
	case mir.OpCaptureLoad:
		environment, exists := e.structs[i.Text]
		if !exists || i.Slot < 0 || i.Slot >= len(environment.Fields) || environment.Fields[i.Slot].Type != i.Type {
			e.fail("VX-L014", "closure capture load does not match its environment layout")
			return
		}
		field := e.name()
		fieldType, _ := e.llvmType(i.Type)
		result := e.name()
		fmt.Fprintf(&e.b, "  %s = getelementptr inbounds %s, ptr %%closure.env, i32 0, i32 %d\n  %s = load %s, ptr %s\n", field, e.structNames[i.Text], i.Slot, result, fieldType, field)
		e.put(i, result)
	case mir.OpZero:
		e.put(i, "zeroinitializer")
	case mir.OpEnumConst:
		enum, exists := e.enums[i.Type]
		if !exists || i.Slot < 0 || i.Slot >= len(enum.Variants) || i.Dest < 0 || i.Left != -1 || i.Right != -1 || len(i.Args) != 0 {
			e.fail("VX-L026", "enum constant has an invalid type or tag")
			return
		}
		if enumHasPayload(enum) {
			t := llvmEnumName(enum.Name)
			tagged := e.name()
			fmt.Fprintf(&e.b, "  %s = insertvalue %s zeroinitializer, i32 %d, 0\n", tagged, t, i.Slot)
			e.put(i, tagged)
		} else {
			e.put(i, strconv.Itoa(i.Slot))
		}
	case mir.OpEnumConstruct:
		enum, exists := e.enums[i.Type]
		if !exists || i.Slot < 0 || i.Slot >= len(enum.Variants) || !enumHasPayload(enum) || len(enum.VariantFields) != len(enum.Variants) || len(i.Args) != len(enum.VariantFields[i.Slot]) {
			e.fail("VX-L026", "enum constructor does not match its payload layout")
			return
		}
		t := llvmEnumName(enum.Name)
		current := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s zeroinitializer, i32 %d, 0\n", current, t, i.Slot)
		for fieldIndex, argID := range i.Args {
			arg, ok := e.get(argID)
			if !ok {
				return
			}
			field := enum.VariantFields[i.Slot][fieldIndex]
			fieldType, _ := e.llvmType(field.Type)
			updated := e.name()
			fmt.Fprintf(&e.b, "  %s = insertvalue %s %s, %s %s, %d, %d\n", updated, t, current, fieldType, arg.ref, i.Slot+1, fieldIndex)
			current = updated
		}
		e.put(i, current)
	case mir.OpEnumTag:
		enumValue, ok := e.get(i.Left)
		if !ok {
			return
		}
		enum, exists := e.enums[enumValue.typ]
		if !exists || !enumHasPayload(enum) {
			e.fail("VX-L026", "enum tag extraction does not match a payload enum")
			return
		}
		tag := e.name()
		fmt.Fprintf(&e.b, "  %s = extractvalue %s %s, 0\n", tag, llvmEnumName(enum.Name), enumValue.ref)
		e.put(i, tag)
	case mir.OpEnumPayload:
		enumValue, ok := e.get(i.Left)
		if !ok {
			return
		}
		enum, exists := e.enums[enumValue.typ]
		if !exists || i.Slot < 0 || i.Slot >= len(enum.Variants) || len(enum.VariantFields) != len(enum.Variants) || i.Right < 0 || i.Right >= len(enum.VariantFields[i.Slot]) || enum.VariantFields[i.Slot][i.Right].Type != i.Type {
			e.fail("VX-L026", "enum payload extraction does not match its layout")
			return
		}
		field := e.name()
		fmt.Fprintf(&e.b, "  %s = extractvalue %s %s, %d, %d\n", field, llvmEnumName(enum.Name), enumValue.ref, i.Slot+1, i.Right)
		e.put(i, field)
	case mir.OpArray:
		length, elementType, valid := arrayParts(i.Type)
		if !valid || length != len(i.Args) {
			e.fail("VX-L008", "array construction does not match its type")
			return
		}
		elementLLVM, _ := e.llvmType(elementType)
		arrayValue := "zeroinitializer"
		for index, argID := range i.Args {
			arg, ok := e.get(argID)
			if !ok {
				return
			}
			if arg.typ != elementType {
				e.fail("VX-L008", "array element type mismatch")
				return
			}
			updated := e.name()
			fmt.Fprintf(&e.b, "  %s = insertvalue %s %s, %s %s, %d\n", updated, t, arrayValue, elementLLVM, arg.ref, index)
			arrayValue = updated
		}
		e.put(i, arrayValue)
	case mir.OpTuple:
		parts, valid := mir.TupleTypeParts(i.Type)
		if !valid || len(parts) != len(i.Args) {
			e.fail("VX-L008", "tuple construction does not match its type")
			return
		}
		value := "zeroinitializer"
		for index, argID := range i.Args {
			arg, ok := e.get(argID)
			if !ok {
				return
			}
			if arg.typ != parts[index] {
				e.fail("VX-L008", "tuple element type mismatch")
				return
			}
			fieldType, _ := e.llvmType(arg.typ)
			updated := e.name()
			fmt.Fprintf(&e.b, "  %s = insertvalue %s %s, %s %s, %d\n", updated, t, value, fieldType, arg.ref, index)
			value = updated
		}
		e.put(i, value)
	case mir.OpSlice:
		if i.Slot < 0 || i.Slot >= len(f.Locals) || !f.Locals[i.Slot].Promoted {
			e.fail("VX-L008", "slice conversion requires a promoted array local")
			return
		}
		length, element, valid := arrayParts(f.Locals[i.Slot].Type)
		viewElement, _, isSlice := sliceTypeParts(i.Type)
		if !valid || !isSlice || viewElement != element {
			e.fail("VX-L008", "slice conversion type does not match array local")
			return
		}
		object := e.name()
		fmt.Fprintf(&e.b, "  %s = load ptr, ptr %s\n", object, e.locals[i.Slot])
		view := "undef"
		for field, entry := range []struct{ typ, ref string }{{"ptr", object}, {"i64", "0"}, {"i64", strconv.Itoa(length)}} {
			updated := e.name()
			fmt.Fprintf(&e.b, "  %s = insertvalue { ptr, i64, i64 } %s, %s %s, %d\n", updated, view, entry.typ, entry.ref, field)
			view = updated
		}
		e.put(i, view)
	case mir.OpSliceRange:
		e.sliceRange(i)
	case mir.OpSliceLen:
		base, ok := e.get(i.Left)
		if !ok {
			return
		}
		if _, _, isSlice := sliceTypeParts(base.typ); !isSlice || i.Type != "i64" || i.Right != -1 || i.Slot != -1 || len(i.Args) != 0 {
			e.fail("VX-L008", "invalid slice length instruction")
			return
		}
		length := e.name()
		fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64, i64 } %s, 2\n", length, base.ref)
		e.put(i, length)
	case mir.OpStringLen:
		base, ok := e.get(i.Left)
		if !ok {
			return
		}
		if base.typ != "str" || i.Type != "u64" || i.Right != -1 || i.Slot != -1 || len(i.Args) != 0 {
			e.fail("VX-L008", "invalid string byte length instruction")
			return
		}
		stringValue, length := e.name(), e.name()
		fmt.Fprintf(&e.b, "  %s = load { ptr, i64 }, ptr %s\n  %s = extractvalue { ptr, i64 } %s, 1\n", stringValue, base.ref, length, stringValue)
		e.put(i, length)
	case mir.OpIndex:
		e.arrayIndex(i)
	case mir.OpIndexStore:
		e.arrayStore(f, i)
	case mir.OpSliceStore:
		e.sliceStore(i)
	case mir.OpStruct:
		e.structValue(i)
	case mir.OpField:
		e.fieldValue(i)
	case mir.OpFieldAddress:
		e.fieldAddress(i)
	case mir.OpFieldStore:
		e.fieldStore(f, i)
	case mir.OpRefFieldStore:
		e.refFieldStore(i)
	case mir.OpParameter:
		if i.Slot < 0 || i.Slot >= len(f.Params) || i.Slot >= len(e.locals) {
			e.fail("VX-L008", "parameter slot out of range")
			return
		}
		if f.Params[i.Slot].Type != i.Type || f.Locals[i.Slot].Type != i.Type {
			e.fail("VX-L008", "parameter type mismatch")
			return
		}
		arg := fmt.Sprintf("%%arg%d", i.Slot)
		if f.Locals[i.Slot].Promoted {
			payload := e.name()
			fmt.Fprintf(&e.b, "  %s = load ptr, ptr %s\n  store %s %s, ptr %s\n", payload, e.locals[i.Slot], t, arg, payload)
		} else {
			fmt.Fprintf(&e.b, "  store %s %s, ptr %s\n", t, arg, e.locals[i.Slot])
		}
		e.put(i, arg)
	case mir.OpLoad:
		if i.Slot < 0 || i.Slot >= len(e.locals) {
			e.fail("VX-L008", "local slot out of range")
			return
		}
		if f.Locals[i.Slot].Type != i.Type {
			e.fail("VX-L008", "load type does not match local")
			return
		}
		address := e.locals[i.Slot]
		if f.Locals[i.Slot].Promoted {
			address = e.name()
			fmt.Fprintf(&e.b, "  %s = load ptr, ptr %s\n", address, e.locals[i.Slot])
		}
		r := e.name()
		fmt.Fprintf(&e.b, "  %s = load %s, ptr %s\n", r, t, address)
		e.put(i, r)
	case mir.OpStore:
		v, yes := e.get(i.Left)
		if !yes {
			return
		}
		if i.Slot < 0 || i.Slot >= len(e.locals) {
			e.fail("VX-L008", "local slot out of range")
			return
		}
		if f.Locals[i.Slot].Type != i.Type {
			e.fail("VX-L008", "store type does not match local")
			return
		}
		if v.typ != i.Type {
			e.fail("VX-L008", "store type does not match value")
			return
		}
		address := e.locals[i.Slot]
		if f.Locals[i.Slot].Promoted {
			address = e.name()
			fmt.Fprintf(&e.b, "  %s = load ptr, ptr %s\n", address, e.locals[i.Slot])
		}
		fmt.Fprintf(&e.b, "  store %s %s, ptr %s\n", t, v.ref, address)
	case mir.OpAddress:
		if i.Slot < 0 || i.Slot >= len(f.Locals) || !f.Locals[i.Slot].Promoted || !isRefType(i.Type) || refTarget(i.Type) != f.Locals[i.Slot].Type {
			e.fail("VX-L008", "address operation does not match promoted local")
			return
		}
		address := e.name()
		fmt.Fprintf(&e.b, "  %s = load ptr, ptr %s\n", address, e.locals[i.Slot])
		e.put(i, address)
	case mir.OpAllocate:
		if i.Slot < 0 || i.Slot >= len(f.Locals) || !f.Locals[i.Slot].Promoted || f.Locals[i.Slot].Type != i.Type {
			e.fail("VX-L008", "allocation safepoint does not match a promoted local")
			return
		}
		descriptor := e.gcDescriptor(i.Type)
		object := e.name()
		fmt.Fprintf(&e.b, "  %s = call ptr @vexrt_alloc(ptr %s)\n  store ptr %s, ptr %s\n", object, descriptor, object, e.locals[i.Slot])
	case mir.OpPoll:
		if i.Type != "void" || i.Dest != -1 {
			e.fail("VX-L008", "polling safepoint must be void")
			return
		}
		e.b.WriteString("  call void @vexrt_poll()\n")
	case mir.OpDeref:
		reference, ok := e.get(i.Left)
		if !ok {
			return
		}
		if !isRefType(reference.typ) || refTarget(reference.typ) != i.Type {
			e.fail("VX-L008", "dereference type does not match reference")
			return
		}
		result := e.name()
		fmt.Fprintf(&e.b, "  %s = load %s, ptr %s\n", result, t, reference.ref)
		e.put(i, result)
	case mir.OpDerefStore:
		reference, ok := e.get(i.Left)
		if !ok {
			return
		}
		value, ok := e.get(i.Right)
		if !ok {
			return
		}
		if !strings.HasPrefix(reference.typ, "ref mut ") || refTarget(reference.typ) != i.Type || value.typ != i.Type {
			e.fail("VX-L008", "dereference store does not match its mutable reference")
			return
		}
		fmt.Fprintf(&e.b, "  store %s %s, ptr %s\n", t, value.ref, reference.ref)
	case mir.OpKeepAlive:
		if i.Dest != -1 || i.Type != "void" || i.Safepoint {
			e.fail("VX-L008", "invalid keep-alive instruction")
			return
		}
		if _, ok := e.get(i.Left); !ok {
			return
		}
	case mir.OpUnary:
		e.unary(i, t)
	case mir.OpBinary:
		e.binary(i, t)
	case mir.OpCast:
		e.cast(i)
	case mir.OpCheckedCast:
		e.checkedCast(i)
	case mir.OpCall:
		e.call(i, t)
	case mir.OpDeferPush:
		e.deferPush(f, i)
	case mir.OpDeferRun:
		if e.deferHead == "" || i.Type != "void" || i.Dest != -1 {
			e.fail("VX-L027", "defer stack run has no function-local stack")
			return
		}
		fmt.Fprintf(&e.b, "  call void @vexrt_defer_run(ptr %s)\n", e.deferHead)
	default:
		e.fail("VX-L010", fmt.Sprintf("unsupported MIR operation %d", i.Op))
	}
}

func (e *emitter) deferPush(function mir.Function, instruction mir.Instruction) {
	if e.deferHead == "" || instruction.Slot < 0 || instruction.Slot >= len(function.DeferSites) {
		e.fail("VX-L027", "defer push has no matching function-local site")
		return
	}
	site := function.DeferSites[instruction.Slot]
	if site.ID != instruction.Slot || site.PayloadType == "" || instruction.Type != "void" || instruction.Dest != -1 || len(instruction.Args) != len(site.ArgumentTypes) {
		e.fail("VX-L027", "defer push does not match its site signature")
		return
	}
	payloadType, ok := e.llvmType(site.PayloadType)
	if !ok {
		e.fail("VX-L027", "defer payload has no LLVM layout")
		return
	}
	descriptor := e.gcDescriptor(site.PayloadType)
	payload := e.name()
	fmt.Fprintf(&e.b, "  %s = call ptr @vexrt_alloc(ptr %s)\n", payload, descriptor)
	fieldIndex := 0
	if site.Indirect {
		callee, exists := e.get(instruction.Left)
		if !exists || callee.typ != site.CalleeType {
			e.fail("VX-L027", "indirect deferred callee type does not match its site")
			return
		}
		field := e.name()
		fieldType, valid := e.llvmType(site.CalleeType)
		if !valid {
			e.fail("VX-L027", "deferred function value has no LLVM type")
			return
		}
		fmt.Fprintf(&e.b, "  %s = getelementptr inbounds %s, ptr %s, i32 0, i32 0\n  store %s %s, ptr %s\n", field, payloadType, payload, fieldType, callee.ref, field)
		fieldIndex++
	} else if instruction.Left != -1 || site.Callee == "" {
		e.fail("VX-L027", "direct defer site has an unexpected indirect callee")
		return
	}
	for index, valueID := range instruction.Args {
		argument, exists := e.get(valueID)
		if !exists || argument.typ != site.ArgumentTypes[index] {
			e.fail("VX-L027", "deferred argument type does not match its site")
			return
		}
		field := e.name()
		fieldType, valid := e.llvmType(argument.typ)
		if !valid {
			e.fail("VX-L027", "deferred argument has no LLVM type")
			return
		}
		fmt.Fprintf(&e.b, "  %s = getelementptr inbounds %s, ptr %s, i32 0, i32 %d\n  store %s %s, ptr %s\n", field, payloadType, payload, fieldIndex+index, fieldType, argument.ref, field)
	}
	thunk := deferThunkName(function.Name, site.ID)
	fmt.Fprintf(&e.b, "  call void @vexrt_defer_push(ptr %s, ptr %s, ptr @%s)\n", e.deferHead, payload, thunk)
}

func deferThunkName(function string, site int) string {
	return "vex.defer." + hex.EncodeToString([]byte(function)) + "." + strconv.Itoa(site)
}

func (e *emitter) emitDeferThunk(function mir.Function, site mir.DeferSite) {
	payloadType, ok := e.llvmType(site.PayloadType)
	if !ok {
		e.fail("VX-L027", "defer thunk has no payload layout")
		return
	}
	fmt.Fprintf(&e.b, "define internal void @%s(ptr %%payload) {\nentry:\n", deferThunkName(function.Name, site.ID))
	fieldIndex := 0
	callee := ""
	envArgument := ""
	if site.Indirect {
		field := e.name()
		fmt.Fprintf(&e.b, "  %s = getelementptr inbounds %s, ptr %%payload, i32 0, i32 0\n", field, payloadType)
		calleeValue := e.name()
		fmt.Fprintf(&e.b, "  %s = load { ptr, ptr }, ptr %s\n", calleeValue, field)
		callee = e.name()
		fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, ptr } %s, 0\n", callee, calleeValue)
		env := e.name()
		fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, ptr } %s, 1\n", env, calleeValue)
		envArgument = "ptr " + env
		fieldIndex++
	}
	arguments := make([]string, len(site.ArgumentTypes))
	for index, argumentType := range site.ArgumentTypes {
		llvmArgumentType, valid := e.llvmType(argumentType)
		if !valid {
			e.fail("VX-L027", "deferred argument has no LLVM type")
			return
		}
		field := e.name()
		value := e.name()
		fmt.Fprintf(&e.b, "  %s = getelementptr inbounds %s, ptr %%payload, i32 0, i32 %d\n  %s = load %s, ptr %s\n", field, payloadType, fieldIndex+index, value, llvmArgumentType, field)
		arguments[index] = llvmArgumentType + " " + value
	}
	if site.Indirect {
		arguments = append([]string{envArgument}, arguments...)
		fmt.Fprintf(&e.b, "  call void %s(%s)\n", callee, strings.Join(arguments, ", "))
	} else {
		if len(arguments) == 0 {
			fmt.Fprintf(&e.b, "  call void @%s(ptr null)\n", llvmFunctionName(site.Callee))
		} else {
			fmt.Fprintf(&e.b, "  call void @%s(ptr null, %s)\n", llvmFunctionName(site.Callee), strings.Join(arguments, ", "))
		}
	}
	e.b.WriteString("  ret void\n}\n\n")
}

func (e *emitter) arrayIndex(i mir.Instruction) {
	array, ok := e.get(i.Left)
	if !ok {
		return
	}
	index, ok := e.get(i.Right)
	if !ok {
		return
	}
	if strings.HasPrefix(array.typ, "[]") {
		e.sliceIndex(i, array, index)
		return
	}
	length, elementType, valid := arrayParts(array.typ)
	if !valid || elementType != i.Type || !isIntegerLLVMType(index.typ) {
		e.fail("VX-L008", "invalid array index instruction")
		return
	}
	index64, ok := e.checkedArrayIndex(index, length)
	if !ok {
		return
	}
	arrayLLVM, _ := e.llvmType(array.typ)
	arrayPtr, exists := e.arrayScratch[i.Dest]
	if !exists {
		e.fail("VX-L008", "missing array index scratch storage")
		return
	}
	fmt.Fprintf(&e.b, "  store %s %s, ptr %s\n", arrayLLVM, array.ref, arrayPtr)
	elementPtr := e.name()
	fmt.Fprintf(&e.b, "  %s = getelementptr inbounds %s, ptr %s, i64 0, i64 %s\n", elementPtr, arrayLLVM, arrayPtr, index64)
	elementLLVM, _ := e.llvmType(elementType)
	result := e.name()
	fmt.Fprintf(&e.b, "  %s = load %s, ptr %s\n", result, elementLLVM, elementPtr)
	e.put(i, result)
}

func (e *emitter) sliceIndex(i mir.Instruction, slice, index value) {
	elementType, _, isSlice := sliceTypeParts(slice.typ)
	if !isSlice || elementType != i.Type || !isIntegerLLVMType(index.typ) {
		e.fail("VX-L008", "invalid slice index instruction")
		return
	}
	data := e.name()
	start := e.name()
	length := e.name()
	fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64, i64 } %s, 0\n", data, slice.ref)
	fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64, i64 } %s, 1\n", start, slice.ref)
	fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64, i64 } %s, 2\n", length, slice.ref)
	index64, ok := e.checkedDynamicIndex(index, length)
	if !ok {
		return
	}
	offset := e.name()
	fmt.Fprintf(&e.b, "  %s = add i64 %s, %s\n", offset, start, index64)
	elementLLVM, _ := e.llvmType(elementType)
	ptr := e.name()
	fmt.Fprintf(&e.b, "  %s = getelementptr inbounds %s, ptr %s, i64 %s\n", ptr, elementLLVM, data, offset)
	result := e.name()
	fmt.Fprintf(&e.b, "  %s = load %s, ptr %s\n", result, elementLLVM, ptr)
	e.put(i, result)
}

func (e *emitter) sliceStore(i mir.Instruction) {
	slice, ok := e.get(i.Left)
	if !ok {
		return
	}
	index, ok := e.get(i.Right)
	if !ok {
		return
	}
	if len(i.Args) != 1 {
		e.fail("VX-L008", "invalid mutable slice store")
		return
	}
	stored, ok := e.get(i.Args[0])
	if !ok {
		return
	}
	elementType, mutable, valid := sliceTypeParts(slice.typ)
	if !valid || !mutable || elementType != i.Type || stored.typ != i.Type || !isIntegerLLVMType(index.typ) {
		e.fail("VX-L008", "slice store does not match mutable slice")
		return
	}
	data, start, length := e.name(), e.name(), e.name()
	fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64, i64 } %s, 0\n", data, slice.ref)
	fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64, i64 } %s, 1\n", start, slice.ref)
	fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64, i64 } %s, 2\n", length, slice.ref)
	index64, ok := e.checkedDynamicIndex(index, length)
	if !ok {
		return
	}
	offset := e.name()
	fmt.Fprintf(&e.b, "  %s = add i64 %s, %s\n", offset, start, index64)
	elementLLVM, _ := e.llvmType(elementType)
	ptr := e.name()
	fmt.Fprintf(&e.b, "  %s = getelementptr inbounds %s, ptr %s, i64 %s\n", ptr, elementLLVM, data, offset)
	fmt.Fprintf(&e.b, "  store %s %s, ptr %s\n", elementLLVM, stored.ref, ptr)
}

func (e *emitter) sliceRange(i mir.Instruction) {
	base, ok := e.get(i.Left)
	if !ok {
		return
	}
	startValue, ok := e.get(i.Right)
	if !ok {
		return
	}
	elementType, baseMutable, baseIsSlice := sliceTypeParts(base.typ)
	resultElement, resultMutable, resultIsSlice := sliceTypeParts(i.Type)
	if !baseIsSlice || !resultIsSlice || elementType != resultElement || (resultMutable && !baseMutable) || len(i.Args) != 1 {
		e.fail("VX-L008", "invalid slice range instruction")
		return
	}
	data := e.name()
	baseStart := e.name()
	length := e.name()
	fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64, i64 } %s, 0\n", data, base.ref)
	fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64, i64 } %s, 1\n", baseStart, base.ref)
	fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64, i64 } %s, 2\n", length, base.ref)
	start, ok := e.checkedRangeBound(startValue, length)
	if !ok {
		return
	}
	end := length
	if i.Args[0] >= 0 {
		endValue, found := e.get(i.Args[0])
		if !found {
			return
		}
		end, ok = e.checkedRangeBound(endValue, length)
		if !ok {
			return
		}
	}
	reversed := e.name()
	fmt.Fprintf(&e.b, "  %s = icmp ugt i64 %s, %s\n", reversed, start, end)
	e.guard(reversed)
	newStart := e.name()
	fmt.Fprintf(&e.b, "  %s = add i64 %s, %s\n", newStart, baseStart, start)
	newLength := e.name()
	fmt.Fprintf(&e.b, "  %s = sub i64 %s, %s\n", newLength, end, start)
	view := "undef"
	entries := []struct{ typ, ref string }{{"ptr", data}, {"i64", newStart}, {"i64", newLength}}
	for field, entry := range entries {
		updated := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue { ptr, i64, i64 } %s, %s %s, %d\n", updated, view, entry.typ, entry.ref, field)
		view = updated
	}
	e.put(i, view)
}

func (e *emitter) checkedRangeBound(index value, length string) (string, bool) {
	indexLLVM, ok := e.llvmType(index.typ)
	if !ok || !isIntegerLLVMType(index.typ) {
		e.fail("VX-L008", "slice bound is not an integer")
		return "", false
	}
	width := bitWidth(index.typ)
	checks := []string{}
	if signed(index.typ) {
		negative := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp slt %s %s, 0\n", negative, indexLLVM, index.ref)
		checks = append(checks, negative)
	}
	bound64 := index.ref
	if width < 64 {
		bound64 = e.name()
		if signed(index.typ) {
			fmt.Fprintf(&e.b, "  %s = sext %s %s to i64\n", bound64, indexLLVM, index.ref)
		} else {
			fmt.Fprintf(&e.b, "  %s = zext %s %s to i64\n", bound64, indexLLVM, index.ref)
		}
	} else if width > 64 {
		outside := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp ugt %s %s, 18446744073709551615\n", outside, indexLLVM, index.ref)
		checks = append(checks, outside)
		bound64 = e.name()
		fmt.Fprintf(&e.b, "  %s = trunc %s %s to i64\n", bound64, indexLLVM, index.ref)
	}
	outside := e.name()
	fmt.Fprintf(&e.b, "  %s = icmp ugt i64 %s, %s\n", outside, bound64, length)
	checks = append(checks, outside)
	bad := checks[0]
	for _, check := range checks[1:] {
		joined := e.name()
		fmt.Fprintf(&e.b, "  %s = or i1 %s, %s\n", joined, bad, check)
		bad = joined
	}
	e.guard(bad)
	return bound64, true
}

func (e *emitter) checkedDynamicIndex(index value, length string) (string, bool) {
	indexLLVM, ok := e.llvmType(index.typ)
	if !ok || !isIntegerLLVMType(index.typ) {
		e.fail("VX-L008", "slice index is not an integer")
		return "", false
	}
	width := bitWidth(index.typ)
	checks := []string{}
	if signed(index.typ) {
		negative := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp slt %s %s, 0\n", negative, indexLLVM, index.ref)
		checks = append(checks, negative)
	}
	index64 := index.ref
	if width < 64 {
		index64 = e.name()
		if signed(index.typ) {
			fmt.Fprintf(&e.b, "  %s = sext %s %s to i64\n", index64, indexLLVM, index.ref)
		} else {
			fmt.Fprintf(&e.b, "  %s = zext %s %s to i64\n", index64, indexLLVM, index.ref)
		}
	} else if width > 64 {
		outside := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp ugt %s %s, 18446744073709551615\n", outside, indexLLVM, index.ref)
		checks = append(checks, outside)
		index64 = e.name()
		fmt.Fprintf(&e.b, "  %s = trunc %s %s to i64\n", index64, indexLLVM, index.ref)
	}
	outside := e.name()
	fmt.Fprintf(&e.b, "  %s = icmp uge i64 %s, %s\n", outside, index64, length)
	checks = append(checks, outside)
	bad := checks[0]
	for _, check := range checks[1:] {
		joined := e.name()
		fmt.Fprintf(&e.b, "  %s = or i1 %s, %s\n", joined, bad, check)
		bad = joined
	}
	e.guard(bad)
	return index64, true
}

func (e *emitter) checkedArrayIndex(index value, length int) (string, bool) {
	indexLLVM, ok := e.llvmType(index.typ)
	if !ok || !isIntegerLLVMType(index.typ) {
		e.fail("VX-L008", "array index is not an integer")
		return "", false
	}
	width := bitWidth(index.typ)
	checks := []string{}
	if signed(index.typ) {
		negative := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp slt %s %s, 0\n", negative, indexLLVM, index.ref)
		checks = append(checks, negative)
	}
	max := new(big.Int).Lsh(big.NewInt(1), uint(width))
	if signed(index.typ) {
		max.Rsh(max, 1)
	}
	max.Sub(max, big.NewInt(1))
	if new(big.Int).SetUint64(uint64(length)).Cmp(max) <= 0 {
		outside := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp uge %s %s, %d\n", outside, indexLLVM, index.ref, length)
		checks = append(checks, outside)
	}
	if len(checks) == 1 {
		e.guard(checks[0])
	} else if len(checks) == 2 {
		bad := e.name()
		fmt.Fprintf(&e.b, "  %s = or i1 %s, %s\n", bad, checks[0], checks[1])
		e.guard(bad)
	}
	index64 := index.ref
	if width < 64 {
		index64 = e.name()
		fmt.Fprintf(&e.b, "  %s = zext %s %s to i64\n", index64, indexLLVM, index.ref)
	} else if width > 64 {
		index64 = e.name()
		fmt.Fprintf(&e.b, "  %s = trunc %s %s to i64\n", index64, indexLLVM, index.ref)
	}
	return index64, true
}

func (e *emitter) arrayStore(f mir.Function, i mir.Instruction) {
	if i.Slot < 0 || i.Slot >= len(f.Locals) || i.Slot >= len(e.locals) {
		e.fail("VX-L008", "array store slot out of range")
		return
	}
	if !f.Locals[i.Slot].Mutable {
		e.fail("VX-L008", "array store targets an immutable local")
		return
	}
	index, ok := e.get(i.Left)
	if !ok {
		return
	}
	stored, ok := e.get(i.Right)
	if !ok {
		return
	}
	arrayType := f.Locals[i.Slot].Type
	length, elementType, valid := arrayParts(arrayType)
	if !valid || elementType != i.Type || stored.typ != i.Type {
		e.fail("VX-L008", "invalid array store instruction")
		return
	}
	index64, ok := e.checkedArrayIndex(index, length)
	if !ok {
		return
	}
	arrayLLVM, _ := e.llvmType(arrayType)
	base := e.locals[i.Slot]
	if f.Locals[i.Slot].Promoted {
		base = e.name()
		fmt.Fprintf(&e.b, "  %s = load ptr, ptr %s\n", base, e.locals[i.Slot])
	}
	elementPtr := e.name()
	fmt.Fprintf(&e.b, "  %s = getelementptr inbounds %s, ptr %s, i64 0, i64 %s\n", elementPtr, arrayLLVM, base, index64)
	elementLLVM, _ := e.llvmType(elementType)
	fmt.Fprintf(&e.b, "  store %s %s, ptr %s\n", elementLLVM, stored.ref, elementPtr)
}

func arrayParts(typ string) (length int, element string, ok bool) {
	if !strings.HasPrefix(typ, "[") {
		return 0, "", false
	}
	close := strings.IndexByte(typ, ']')
	if close <= 1 || close == len(typ)-1 {
		return 0, "", false
	}
	length, err := strconv.Atoi(typ[1:close])
	if err != nil || length < 0 {
		return 0, "", false
	}
	return length, typ[close+1:], true
}

func sliceTypeParts(typ string) (element string, mutable bool, ok bool) {
	if strings.HasPrefix(typ, "[]mut ") {
		element = strings.TrimPrefix(typ, "[]mut ")
		return element, true, element != ""
	}
	if strings.HasPrefix(typ, "[]") {
		element = strings.TrimPrefix(typ, "[]")
		return element, false, element != ""
	}
	return "", false, false
}

func isIntegerLLVMType(typ string) bool { return bitWidth(typ) > 0 }

func (e *emitter) cast(i mir.Instruction) {
	a, ok := e.get(i.Left)
	if !ok {
		return
	}
	sw, dw := bitWidth(a.typ), bitWidth(i.Type)
	if sw == 0 || dw == 0 {
		if (a.typ == "f32" || a.typ == "f64") && dw > 0 {
			e.floatToIntegerCast(i, a, dw)
			return
		}
		if sw > 0 && (i.Type == "f32" || i.Type == "f64") {
			st, _ := e.llvmType(a.typ)
			dt, _ := e.llvmType(i.Type)
			ins := "uitofp"
			if signed(a.typ) {
				ins = "sitofp"
			}
			r := e.name()
			fmt.Fprintf(&e.b, "  %s = %s %s %s to %s\n", r, ins, st, a.ref, dt)
			e.put(i, r)
			return
		}
		if (a.typ == "f32" || a.typ == "f64") && (i.Type == "f32" || i.Type == "f64") {
			st, _ := e.llvmType(a.typ)
			dt, _ := e.llvmType(i.Type)
			ins := "fptrunc"
			if a.typ == "f32" {
				ins = "fpext"
			}
			r := e.name()
			fmt.Fprintf(&e.b, "  %s = %s %s %s to %s\n", r, ins, st, a.ref, dt)
			e.put(i, r)
			return
		}
		e.fail("VX-L015", "unsupported numeric cast")
		return
	}
	src, dst := a.typ, i.Type
	if sw == dw {
		if signed(src) && !signed(dst) {
			neg := e.name()
			st, _ := e.llvmType(src)
			fmt.Fprintf(&e.b, "  %s = icmp slt %s %s, 0\n", neg, st, a.ref)
			e.guard(neg)
		} else if !signed(src) && signed(dst) {
			neg := e.name()
			dt, _ := e.llvmType(dst)
			fmt.Fprintf(&e.b, "  %s = icmp slt %s %s, 0\n", neg, dt, a.ref)
			e.guard(neg)
		}
		e.put(i, a.ref)
		return
	}
	st, _ := e.llvmType(src)
	dt, _ := e.llvmType(dst)
	r := e.name()
	ins := "trunc"
	if sw < dw {
		ins = "zext"
		if signed(src) {
			ins = "sext"
		}
	}
	fmt.Fprintf(&e.b, "  %s = %s %s %s to %s\n", r, ins, st, a.ref, dt)
	var checks []string
	if dw < sw {
		roundtrip := e.name()
		ext := "zext"
		if signed(dst) {
			ext = "sext"
		}
		fmt.Fprintf(&e.b, "  %s = %s %s %s to %s\n", roundtrip, ext, dt, r, st)
		cmp := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp ne %s %s, %s\n", cmp, st, a.ref, roundtrip)
		checks = append(checks, cmp)
	}
	if signed(src) && !signed(dst) {
		neg := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp slt %s %s, 0\n", neg, st, a.ref)
		checks = append(checks, neg)
	}
	if !signed(src) && signed(dst) && dw <= sw {
		neg := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp slt %s %s, 0\n", neg, dt, r)
		checks = append(checks, neg)
	}
	if len(checks) > 0 {
		bad := checks[0]
		for _, check := range checks[1:] {
			combined := e.name()
			fmt.Fprintf(&e.b, "  %s = or i1 %s, %s\n", combined, bad, check)
			bad = combined
		}
		e.guard(bad)
	}
	e.put(i, r)
}

func (e *emitter) checkedCast(i mir.Instruction) {
	if len(i.Args) != 1 {
		e.fail("VX-L028", "checked cast requires one operand")
		return
	}
	input, ok := e.get(i.Args[0])
	if !ok {
		return
	}
	sourceType, targetType := input.typ, i.Text
	sourceWidth, targetWidth := bitWidth(sourceType), bitWidth(targetType)
	sourceFloat := sourceType == "f32" || sourceType == "f64"
	targetFloat := targetType == "f32" || targetType == "f64"
	if sourceWidth == 0 && !sourceFloat || targetWidth == 0 && !targetFloat {
		e.fail("VX-L028", "checked cast requires numeric source and target types")
		return
	}
	option, exists := e.enums[i.Type]
	if !exists || i.Type != "Option<"+targetType+">" || len(option.Variants) != 2 || option.Variants[0] != "Some" || option.Variants[1] != "None" || len(option.VariantFields) != 2 || len(option.VariantFields[0]) != 1 || option.VariantFields[0][0].Type != targetType || len(option.VariantFields[1]) != 0 {
		e.fail("VX-L028", "checked cast result does not have the matching Option layout")
		return
	}

	converted := ""
	invalid := "false"
	if sourceWidth > 0 && targetWidth > 0 {
		converted, invalid = e.checkedIntegerCast(input, targetType, sourceWidth, targetWidth)
	} else if sourceFloat && targetWidth > 0 {
		converted, invalid = e.checkedFloatToIntegerCast(input, targetType, targetWidth)
	} else if sourceWidth > 0 && targetFloat {
		sourceLLVM, _ := e.llvmType(sourceType)
		targetLLVM, _ := e.llvmType(targetType)
		operation := "uitofp"
		if signed(sourceType) {
			operation = "sitofp"
		}
		converted = e.name()
		fmt.Fprintf(&e.b, "  %s = %s %s %s to %s\n", converted, operation, sourceLLVM, input.ref, targetLLVM)
	} else if sourceFloat && targetFloat {
		sourceLLVM, _ := e.llvmType(sourceType)
		targetLLVM, _ := e.llvmType(targetType)
		operation := "fptrunc"
		if sourceType == "f32" {
			operation = "fpext"
		}
		converted = e.name()
		fmt.Fprintf(&e.b, "  %s = %s %s %s to %s\n", converted, operation, sourceLLVM, input.ref, targetLLVM)
	}
	if converted == "" {
		e.fail("VX-L028", "unsupported checked cast conversion")
		return
	}
	enumLLVM, _ := e.llvmType(i.Type)
	targetLLVM, _ := e.llvmType(targetType)
	someTag, someValue := e.name(), e.name()
	fmt.Fprintf(&e.b, "  %s = insertvalue %s zeroinitializer, i32 0, 0\n  %s = insertvalue %s %s, %s %s, 1, 0\n", someTag, enumLLVM, someValue, enumLLVM, someTag, targetLLVM, converted)
	noneValue := e.name()
	fmt.Fprintf(&e.b, "  %s = insertvalue %s zeroinitializer, i32 1, 0\n", noneValue, enumLLVM)
	result := e.name()
	fmt.Fprintf(&e.b, "  %s = select i1 %s, %s %s, %s %s\n", result, invalid, enumLLVM, noneValue, enumLLVM, someValue)
	e.put(i, result)
}

func (e *emitter) checkedIntegerCast(input value, targetType string, sourceWidth, targetWidth int) (string, string) {
	sourceType := input.typ
	sourceLLVM, _ := e.llvmType(sourceType)
	targetLLVM, _ := e.llvmType(targetType)
	converted := input.ref
	if sourceWidth != targetWidth {
		operation := "trunc"
		if sourceWidth < targetWidth {
			operation = "zext"
			if signed(sourceType) {
				operation = "sext"
			}
		}
		converted = e.name()
		fmt.Fprintf(&e.b, "  %s = %s %s %s to %s\n", converted, operation, sourceLLVM, input.ref, targetLLVM)
	}
	var invalid []string
	if targetWidth < sourceWidth {
		operation := "zext"
		if signed(targetType) {
			operation = "sext"
		}
		roundTrip := e.name()
		fmt.Fprintf(&e.b, "  %s = %s %s %s to %s\n", roundTrip, operation, targetLLVM, converted, sourceLLVM)
		mismatch := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp ne %s %s, %s\n", mismatch, sourceLLVM, input.ref, roundTrip)
		invalid = append(invalid, mismatch)
	}
	if signed(sourceType) && !signed(targetType) {
		negative := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp slt %s %s, 0\n", negative, sourceLLVM, input.ref)
		invalid = append(invalid, negative)
	} else if !signed(sourceType) && signed(targetType) && targetWidth <= sourceWidth {
		negative := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp slt %s %s, 0\n", negative, targetLLVM, converted)
		invalid = append(invalid, negative)
	}
	return converted, combineInvalid(e, invalid)
}

func (e *emitter) checkedFloatToIntegerCast(input value, targetType string, targetWidth int) (string, string) {
	sourceLLVM, _ := e.llvmType(input.typ)
	checkType, source := sourceLLVM, input.ref
	if input.typ == "f32" {
		checkType, source = "double", e.name()
		fmt.Fprintf(&e.b, "  %s = fpext float %s to double\n", source, input.ref)
	}
	lower, upper := 0.0, math.Ldexp(1, targetWidth)
	if signed(targetType) {
		lower = -math.Ldexp(1, targetWidth-1)
		upper = math.Ldexp(1, targetWidth-1)
	}
	lowerOK, upperOK := e.name(), e.name()
	fmt.Fprintf(&e.b, "  %s = fcmp oge %s %s, %s\n  %s = fcmp olt %s %s, %s\n", lowerOK, checkType, source, floatLLVMConstant(lower), upperOK, checkType, source, floatLLVMConstant(upper))
	valid := e.name()
	fmt.Fprintf(&e.b, "  %s = and i1 %s, %s\n", valid, lowerOK, upperOK)
	invalid := e.name()
	fmt.Fprintf(&e.b, "  %s = xor i1 %s, true\n", invalid, valid)
	safeSource := e.name()
	fmt.Fprintf(&e.b, "  %s = select i1 %s, %s %s, %s 0.0\n", safeSource, valid, sourceLLVM, input.ref, sourceLLVM)
	targetLLVM, _ := e.llvmType(targetType)
	operation := "fptoui"
	if signed(targetType) {
		operation = "fptosi"
	}
	converted := e.name()
	fmt.Fprintf(&e.b, "  %s = %s %s %s to %s\n", converted, operation, sourceLLVM, safeSource, targetLLVM)
	return converted, invalid
}

func combineInvalid(e *emitter, conditions []string) string {
	if len(conditions) == 0 {
		return "false"
	}
	invalid := conditions[0]
	for _, condition := range conditions[1:] {
		combined := e.name()
		fmt.Fprintf(&e.b, "  %s = or i1 %s, %s\n", combined, invalid, condition)
		invalid = combined
	}
	return invalid
}

func (e *emitter) floatToIntegerCast(i mir.Instruction, a value, width int) {
	ft, _ := e.llvmType(a.typ)
	checkType, source := ft, a.ref
	if a.typ == "f32" {
		checkType = "double"
		source = e.name()
		fmt.Fprintf(&e.b, "  %s = fpext float %s to double\n", source, a.ref)
	}
	lower, upper := 0.0, math.Ldexp(1, width)
	if signed(i.Type) {
		lower = -math.Ldexp(1, width-1)
		upper = math.Ldexp(1, width-1)
	}
	lo, hi := floatLLVMConstant(lower), floatLLVMConstant(upper)
	ge, lt, valid, bad := e.name(), e.name(), e.name(), e.name()
	fmt.Fprintf(&e.b, "  %s = fcmp oge %s %s, %s\n  %s = fcmp olt %s %s, %s\n  %s = and i1 %s, %s\n  %s = xor i1 %s, true\n", ge, checkType, source, lo, lt, checkType, source, hi, valid, ge, lt, bad, valid)
	e.guard(bad)
	dt, _ := e.llvmType(i.Type)
	ins := "fptoui"
	if signed(i.Type) {
		ins = "fptosi"
	}
	r := e.name()
	fmt.Fprintf(&e.b, "  %s = %s %s %s to %s\n", r, ins, ft, a.ref, dt)
	e.put(i, r)
}

func floatLLVMConstant(v float64) string { return fmt.Sprintf("0x%016X", math.Float64bits(v)) }

func decodeVexString(text string) (string, error) {
	return lexer.DecodeStringLiteral(text)
}

func constant(t, s string) (string, error) {
	switch t {
	case "bool":
		if s == "true" {
			return "true", nil
		}
		if s == "false" {
			return "false", nil
		}
	case "char":
		r, err := lexer.DecodeCharacterLiteral(s)
		if err == nil {
			return strconv.Itoa(int(r)), nil
		}
	case "f32", "f64":
		f, err := lexer.ParseFloatLiteral(s)
		if err == nil {
			formatted := strconv.FormatFloat(f, 'g', -1, 64)
			if !strings.ContainsAny(formatted, ".eE") {
				formatted += ".0"
			}
			return formatted, nil
		}
	default:
		v := s
		for _, su := range []string{"i128", "u128", "i8", "i16", "i32", "i64", "u8", "u16", "u32", "u64", "int", "uint", "byte"} {
			v = strings.TrimSuffix(v, su)
		}
		v = strings.ReplaceAll(v, "_", "")
		base := 10
		if strings.HasPrefix(v, "0x") {
			base = 16
			v = v[2:]
		} else if strings.HasPrefix(v, "0b") {
			base = 2
			v = v[2:]
		} else if strings.HasPrefix(v, "0o") {
			base = 8
			v = v[2:]
		}
		n, ok := new(big.Int).SetString(v, base)
		bits := bitWidth(t)
		if ok && bits > 0 {
			if signed(t) {
				limit := new(big.Int).Lsh(big.NewInt(1), uint(bits-1))
				min := new(big.Int).Neg(new(big.Int).Set(limit))
				max := new(big.Int).Sub(limit, big.NewInt(1))
				if n.Cmp(min) >= 0 && n.Cmp(max) <= 0 {
					return n.String(), nil
				}
			} else {
				max := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), uint(bits)), big.NewInt(1))
				if n.Sign() >= 0 && n.Cmp(max) <= 0 {
					return n.String(), nil
				}
			}
		}
	}
	return "", fmt.Errorf("invalid constant %q for %s", s, t)
}
func (e *emitter) unary(i mir.Instruction, t string) {
	a, ok := e.get(i.Left)
	if !ok {
		return
	}
	r := e.name()
	switch i.Text {
	case "+":
		e.put(i, a.ref)
		return
	case "-":
		if bitWidth(i.Type) > 0 {
			w := bitWidth(i.Type)
			sg := "s"
			if !signed(i.Type) {
				sg = "u"
			}
			pair := e.name()
			fmt.Fprintf(&e.b, "  %s = call { %s, i1 } @llvm.%ssub.with.overflow.i%d(%s 0, %s %s)\n", pair, t, sg, w, t, t, a.ref)
			fmt.Fprintf(&e.b, "  %s = extractvalue { %s, i1 } %s, 0\n", r, t, pair)
			ov := e.name()
			fmt.Fprintf(&e.b, "  %s = extractvalue { %s, i1 } %s, 1\n", ov, t, pair)
			e.guard(ov)
			e.put(i, r)
			return
		}
		fmt.Fprintf(&e.b, "  %s = fneg %s %s\n", r, t, a.ref)
	case "!":
		fmt.Fprintf(&e.b, "  %s = xor i1 %s, true\n", r, a.ref)
	case "~":
		if bitWidth(i.Type) == 0 {
			e.fail("VX-L011", "bitwise complement requires integer")
			return
		}
		fmt.Fprintf(&e.b, "  %s = xor %s %s, -1\n", r, t, a.ref)
	default:
		e.fail("VX-L011", "unsupported unary operator "+i.Text)
		return
	}
	e.put(i, r)
}

func (e *emitter) guard(bad string) {
	id := e.label()
	n := e.trap - 1
	fmt.Fprintf(&e.b, "  br i1 %s, label %%trap.%d, label %%%s\ntrap.%d:\n  call void @vexrt_panic(i32 1)\n  unreachable\n%s:\n", bad, n, id, n, id)
}
func (e *emitter) binary(i mir.Instruction, t string) {
	a, ok := e.get(i.Left)
	if !ok {
		return
	}
	b, ok := e.get(i.Right)
	if !ok {
		return
	}
	if a.typ != b.typ {
		e.fail("VX-L008", "binary operand type mismatch")
		return
	}
	ot, _ := e.llvmType(a.typ)
	w := bitWidth(a.typ)
	op := i.Text
	if op == "==" || op == "!=" {
		equal, valid := e.equalityValue(a.typ, a.ref, b.ref)
		if !valid {
			e.fail("VX-L012", "equality is not supported for type "+a.typ)
			return
		}
		if op == "!=" {
			unequal := e.name()
			fmt.Fprintf(&e.b, "  %s = xor i1 %s, true\n", unequal, equal)
			equal = unequal
		}
		e.put(i, equal)
		return
	}
	r := e.name()
	float := a.typ == "f32" || a.typ == "f64"
	if float {
		pred := map[string]string{"==": "oeq", "!=": "une", "<": "olt", "<=": "ole", ">": "ogt", ">=": "oge"}[op]
		if pred != "" {
			fmt.Fprintf(&e.b, "  %s = fcmp %s %s %s, %s\n", r, pred, ot, a.ref, b.ref)
			e.put(i, r)
			return
		}
		ins := map[string]string{"+": "fadd", "-": "fsub", "*": "fmul", "/": "fdiv", "%": "frem"}[op]
		if ins == "" {
			e.fail("VX-L012", "unsupported floating operator "+op)
			return
		}
		fmt.Fprintf(&e.b, "  %s = %s %s %s, %s\n", r, ins, t, a.ref, b.ref)
		e.put(i, r)
		return
	}
	if w == 0 {
		if i.Type == "bool" && (op == "&&" || op == "||") {
			instruction := "and"
			if op == "||" {
				instruction = "or"
			}
			fmt.Fprintf(&e.b, "  %s = %s i1 %s, %s\n", r, instruction, a.ref, b.ref)
			e.put(i, r)
			return
		}
		if i.Type != "bool" || (op != "==" && op != "!=") {
			e.fail("VX-L012", "unsupported boolean operator/type")
			return
		}
		p := "eq"
		if op == "!=" {
			p = "ne"
		}
		if _, isEnum := e.enums[a.typ]; isEnum {
			fmt.Fprintf(&e.b, "  %s = icmp %s %s %s, %s\n", r, p, ot, a.ref, b.ref)
			e.put(i, r)
			return
		}
		fmt.Fprintf(&e.b, "  %s = icmp %s i1 %s, %s\n", r, p, a.ref, b.ref)
		e.put(i, r)
		return
	}
	if p := map[string]string{"==": "eq", "!=": "ne", "<": "slt", "<=": "sle", ">": "sgt", ">=": "sge"}[op]; p != "" {
		if !signed(a.typ) {
			p = map[string]string{"==": "eq", "!=": "ne", "<": "ult", "<=": "ule", ">": "ugt", ">=": "uge"}[op]
		}
		fmt.Fprintf(&e.b, "  %s = icmp %s %s %s, %s\n", r, p, ot, a.ref, b.ref)
		e.put(i, r)
		return
	}
	if op == "/" || op == "%" {
		z := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp eq %s %s, 0\n", z, t, b.ref)
		e.guard(z)
		if signed(i.Type) {
			min := new(big.Int).Neg(new(big.Int).Lsh(big.NewInt(1), uint(w-1))).String()
			x := e.name()
			y := e.name()
			both := e.name()
			fmt.Fprintf(&e.b, "  %s = icmp eq %s %s, %s\n  %s = icmp eq %s %s, -1\n  %s = and i1 %s, %s\n", x, t, a.ref, min, y, t, b.ref, both, x, y)
			e.guard(both)
		}
	}
	if op == "<<" || op == ">>" {
		c := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp uge %s %s, %d\n", c, t, b.ref, w)
		e.guard(c)
	}
	if op == "+" || op == "-" || op == "*" {
		stem := map[string]string{"+": "add", "-": "sub", "*": "mul"}[op]
		sg := "s"
		if !signed(i.Type) {
			sg = "u"
		}
		pair := e.name()
		fmt.Fprintf(&e.b, "  %s = call { %s, i1 } @llvm.%s%s.with.overflow.i%d(%s %s, %s %s)\n", pair, t, sg, stem, w, t, a.ref, t, b.ref)
		fmt.Fprintf(&e.b, "  %s = extractvalue { %s, i1 } %s, 0\n", r, t, pair)
		ov := e.name()
		fmt.Fprintf(&e.b, "  %s = extractvalue { %s, i1 } %s, 1\n", ov, t, pair)
		e.guard(ov)
		e.put(i, r)
		return
	}
	ins := map[string]string{"/": "sdiv", "%": "srem", "<<": "shl", ">>": "ashr", "&": "and", "|": "or", "^": "xor"}[op]
	if !signed(i.Type) {
		if op == "/" {
			ins = "udiv"
		}
		if op == "%" {
			ins = "urem"
		}
		if op == ">>" {
			ins = "lshr"
		}
	}
	if ins == "" {
		e.fail("VX-L012", "unsupported integer operator "+op)
		return
	}
	fmt.Fprintf(&e.b, "  %s = %s %s %s, %s\n", r, ins, t, a.ref, b.ref)
	e.put(i, r)
}

func (e *emitter) integerMath(i mir.Instruction) {
	if len(i.Args) != 2 {
		e.fail("VX-L028", "integer math operation requires two operands")
		return
	}
	left, leftOK := e.get(i.Args[0])
	right, rightOK := e.get(i.Args[1])
	if !leftOK || !rightOK {
		return
	}
	if left.typ != right.typ || bitWidth(left.typ) == 0 {
		e.fail("VX-L028", "integer math operands must have the same integer type")
		return
	}
	mode, operation, known := splitIntegerMath(i.Text)
	if !known {
		e.fail("VX-L028", "unsupported integer math operation "+i.Text)
		return
	}
	w := bitWidth(left.typ)
	operandLLVM, ok := e.llvmType(left.typ)
	if !ok {
		e.fail("VX-L028", "integer math operand has no LLVM type")
		return
	}
	if mode != "checked" && i.Type != left.typ {
		e.fail("VX-L028", "integer math result type does not match its operands")
		return
	}
	if mode == "wrapping" {
		instruction := map[string]string{"add": "add", "sub": "sub", "mul": "mul"}[operation]
		result := e.name()
		fmt.Fprintf(&e.b, "  %s = %s %s %s, %s\n", result, instruction, operandLLVM, left.ref, right.ref)
		e.put(i, result)
		return
	}
	modifier := "s"
	if !signed(left.typ) {
		modifier = "u"
	}
	stem := map[string]string{"add": "add", "sub": "sub", "mul": "mul"}[operation]
	pair := e.name()
	fmt.Fprintf(&e.b, "  %s = call { %s, i1 } @llvm.%s%s.with.overflow.i%d(%s %s, %s %s)\n", pair, operandLLVM, modifier, stem, w, operandLLVM, left.ref, operandLLVM, right.ref)
	value := e.name()
	overflow := e.name()
	fmt.Fprintf(&e.b, "  %s = extractvalue { %s, i1 } %s, 0\n  %s = extractvalue { %s, i1 } %s, 1\n", value, operandLLVM, pair, overflow, operandLLVM, pair)
	if mode == "checked" {
		enum, exists := e.enums[i.Type]
		if !exists || i.Type != "Option<"+left.typ+">" || len(enum.Variants) != 2 || enum.Variants[0] != "Some" || enum.Variants[1] != "None" || len(enum.VariantFields) != 2 || len(enum.VariantFields[0]) != 1 || enum.VariantFields[0][0].Type != left.typ || len(enum.VariantFields[1]) != 0 {
			e.fail("VX-L028", "checked integer math result does not have the matching Option layout")
			return
		}
		enumLLVM, _ := e.llvmType(i.Type)
		someTag := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s zeroinitializer, i32 0, 0\n", someTag, enumLLVM)
		someValue := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s %s, %s %s, 1, 0\n", someValue, enumLLVM, someTag, operandLLVM, value)
		noneValue := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s zeroinitializer, i32 1, 0\n", noneValue, enumLLVM)
		result := e.name()
		fmt.Fprintf(&e.b, "  %s = select i1 %s, %s %s, %s %s\n", result, overflow, enumLLVM, noneValue, enumLLVM, someValue)
		e.put(i, result)
		return
	}
	if mode != "saturating" {
		e.fail("VX-L028", "unsupported integer math mode "+mode)
		return
	}
	var saturation string
	if !signed(left.typ) {
		saturation = "-1"
		if operation == "sub" {
			saturation = "0"
		}
	} else {
		negative := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp slt %s %s, 0\n", negative, operandLLVM, left.ref)
		if operation == "mul" {
			rightNegative := e.name()
			fmt.Fprintf(&e.b, "  %s = icmp slt %s %s, 0\n", rightNegative, operandLLVM, right.ref)
			productNegative := e.name()
			fmt.Fprintf(&e.b, "  %s = xor i1 %s, %s\n", productNegative, negative, rightNegative)
			negative = productNegative
		}
		min := new(big.Int).Neg(new(big.Int).Lsh(big.NewInt(1), uint(w-1))).String()
		max := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), uint(w-1)), big.NewInt(1)).String()
		saturation = e.name()
		fmt.Fprintf(&e.b, "  %s = select i1 %s, %s %s, %s %s\n", saturation, negative, operandLLVM, min, operandLLVM, max)
	}
	result := e.name()
	fmt.Fprintf(&e.b, "  %s = select i1 %s, %s %s, %s %s\n", result, overflow, operandLLVM, saturation, operandLLVM, value)
	e.put(i, result)
}

func splitIntegerMath(operation string) (mode, arithmetic string, ok bool) {
	for _, candidate := range []string{"wrapping", "checked", "saturating"} {
		for _, op := range []string{"add", "sub", "mul"} {
			if operation == candidate+"_"+op {
				return candidate, op, true
			}
		}
	}
	return "", "", false
}

// equalityValue emits structural equality for fixed value aggregates. Payload
// enum constructors zero inactive variant storage, so comparing every variant
// field preserves value equality while avoiding a tag-dependent control-flow
// expansion.
func (e *emitter) equalityValue(typ, left, right string) (string, bool) {
	if typ == "str" {
		leftData, leftLength := e.name(), e.name()
		rightData, rightLength := e.name(), e.name()
		fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64 } %s, 0\n  %s = extractvalue { ptr, i64 } %s, 1\n", leftData, left, leftLength, left)
		fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64 } %s, 0\n  %s = extractvalue { ptr, i64 } %s, 1\n", rightData, right, rightLength, right)
		lengthEqual := e.name()
		leftShorter := e.name()
		minLength := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp eq i64 %s, %s\n  %s = icmp ult i64 %s, %s\n  %s = select i1 %s, i64 %s, i64 %s\n", lengthEqual, leftLength, rightLength, leftShorter, leftLength, rightLength, minLength, leftShorter, leftLength, rightLength)
		zeroLength := e.name()
		safeLeft, safeRight := e.name(), e.name()
		fmt.Fprintf(&e.b, "  %s = icmp eq i64 %s, 0\n  %s = select i1 %s, ptr @.vex.empty, ptr %s\n  %s = select i1 %s, ptr @.vex.empty, ptr %s\n", zeroLength, minLength, safeLeft, zeroLength, leftData, safeRight, zeroLength, rightData)
		compared := e.name()
		bytesEqual := e.name()
		result := e.name()
		e.needMemcmp = true
		fmt.Fprintf(&e.b, "  %s = call i32 @memcmp(ptr %s, ptr %s, i64 %s)\n  %s = icmp eq i32 %s, 0\n  %s = and i1 %s, %s\n", compared, safeLeft, safeRight, minLength, bytesEqual, compared, result, lengthEqual, bytesEqual)
		return result, true
	}
	if structure, ok := e.structs[typ]; ok {
		llvmType, _ := e.llvmType(typ)
		comparisons := make([]string, 0, len(structure.Fields))
		for index, field := range structure.Fields {
			leftField, rightField := e.name(), e.name()
			fmt.Fprintf(&e.b, "  %s = extractvalue %s %s, %d\n  %s = extractvalue %s %s, %d\n", leftField, llvmType, left, index, rightField, llvmType, right, index)
			comparison, valid := e.equalityValue(field.Type, leftField, rightField)
			if !valid {
				return "", false
			}
			comparisons = append(comparisons, comparison)
		}
		return e.andEquality(comparisons), true
	}
	if parts, ok := mir.TupleTypeParts(typ); ok {
		llvmType, valid := e.llvmType(typ)
		if !valid {
			return "", false
		}
		comparisons := make([]string, 0, len(parts))
		for index, part := range parts {
			leftField, rightField := e.name(), e.name()
			fmt.Fprintf(&e.b, "  %s = extractvalue %s %s, %d\n  %s = extractvalue %s %s, %d\n", leftField, llvmType, left, index, rightField, llvmType, right, index)
			comparison, valid := e.equalityValue(part, leftField, rightField)
			if !valid {
				return "", false
			}
			comparisons = append(comparisons, comparison)
		}
		return e.andEquality(comparisons), true
	}
	if length, element, ok := arrayParts(typ); ok {
		llvmType, valid := e.llvmType(typ)
		if !valid {
			return "", false
		}
		comparisons := make([]string, 0, length)
		for index := 0; index < length; index++ {
			leftElement, rightElement := e.name(), e.name()
			fmt.Fprintf(&e.b, "  %s = extractvalue %s %s, %d\n  %s = extractvalue %s %s, %d\n", leftElement, llvmType, left, index, rightElement, llvmType, right, index)
			comparison, valid := e.equalityValue(element, leftElement, rightElement)
			if !valid {
				return "", false
			}
			comparisons = append(comparisons, comparison)
		}
		return e.andEquality(comparisons), true
	}
	if enum, ok := e.enums[typ]; ok && enumHasPayload(enum) {
		llvmType, _ := e.llvmType(typ)
		leftTag, rightTag := e.name(), e.name()
		fmt.Fprintf(&e.b, "  %s = extractvalue %s %s, 0\n  %s = extractvalue %s %s, 0\n", leftTag, llvmType, left, rightTag, llvmType, right)
		tagEqual := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp eq i32 %s, %s\n", tagEqual, leftTag, rightTag)
		comparisons := []string{tagEqual}
		for variantIndex, fields := range enum.VariantFields {
			for fieldIndex, field := range fields {
				leftField, rightField := e.name(), e.name()
				fmt.Fprintf(&e.b, "  %s = extractvalue %s %s, %d, %d\n  %s = extractvalue %s %s, %d, %d\n", leftField, llvmType, left, variantIndex+1, fieldIndex, rightField, llvmType, right, variantIndex+1, fieldIndex)
				comparison, valid := e.equalityValue(field.Type, leftField, rightField)
				if !valid {
					return "", false
				}
				comparisons = append(comparisons, comparison)
			}
		}
		return e.andEquality(comparisons), true
	}
	llvmType, ok := e.llvmType(typ)
	if !ok {
		return "", false
	}
	result := e.name()
	if typ == "f32" || typ == "f64" {
		fmt.Fprintf(&e.b, "  %s = fcmp oeq %s %s, %s\n", result, llvmType, left, right)
	} else {
		fmt.Fprintf(&e.b, "  %s = icmp eq %s %s, %s\n", result, llvmType, left, right)
	}
	return result, true
}

func (e *emitter) andEquality(values []string) string {
	if len(values) == 0 {
		return "true"
	}
	result := values[0]
	for _, value := range values[1:] {
		combined := e.name()
		fmt.Fprintf(&e.b, "  %s = and i1 %s, %s\n", combined, result, value)
		result = combined
	}
	return result
}
func (e *emitter) call(i mir.Instruction, _ string) {
	args := make([]value, len(i.Args))
	for n, id := range i.Args {
		v, ok := e.get(id)
		if !ok {
			return
		}
		args[n] = v
	}
	if i.Callee == "os.argument_count" {
		if len(args) != 0 || i.Type != "u64" || i.Dest < 0 {
			e.fail("VX-L013", "std.os.argument_count intrinsic has an invalid signature")
			return
		}
		count := e.name()
		fmt.Fprintf(&e.b, "  %s = call i64 @vexrt_os_argument_count()\n", count)
		e.put(i, count)
		return
	}
	if i.Callee == "os.argument" {
		enum, exists := e.enums[i.Type]
		if len(args) != 1 || args[0].typ != "u64" || i.Type != "Option<[]u8>" || !exists ||
			len(enum.Variants) != 2 || enum.Variants[0] != "Some" || enum.Variants[1] != "None" ||
			len(enum.VariantFields) != 2 || len(enum.VariantFields[0]) != 1 || enum.VariantFields[0][0].Type != "[]u8" ||
			len(enum.VariantFields[1]) != 0 || i.Dest < 0 {
			e.fail("VX-L013", "std.os.argument intrinsic has an invalid signature")
			return
		}
		out := e.name()
		found := e.name()
		fmt.Fprintf(&e.b, "  %s = alloca { ptr, i64 }, align 8\n  %s = call i32 @vexrt_os_argument(i64 %s, ptr %s)\n", out, found, args[0].ref, out)
		stringValue := e.name()
		data := e.name()
		length := e.name()
		fmt.Fprintf(&e.b, "  %s = load { ptr, i64 }, ptr %s, align 8\n  %s = extractvalue { ptr, i64 } %s, 0\n  %s = extractvalue { ptr, i64 } %s, 1\n", stringValue, out, data, stringValue, length, stringValue)
		slice := e.name()
		sliceStart := e.name()
		sliceValue := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue { ptr, i64, i64 } poison, ptr %s, 0\n  %s = insertvalue { ptr, i64, i64 } %s, i64 0, 1\n  %s = insertvalue { ptr, i64, i64 } %s, i64 %s, 2\n", slice, data, sliceStart, slice, sliceValue, sliceStart, length)
		enumLLVM := llvmEnumName(i.Type)
		someTag := e.name()
		some := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s zeroinitializer, i32 0, 0\n  %s = insertvalue %s %s, { ptr, i64, i64 } %s, 1, 0\n", someTag, enumLLVM, some, enumLLVM, someTag, sliceValue)
		none := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s zeroinitializer, i32 1, 0\n", none, enumLLVM)
		present := e.name()
		result := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp ne i32 %s, 0\n  %s = select i1 %s, %s %s, %s %s\n", present, found, result, present, enumLLVM, some, enumLLVM, none)
		e.put(i, result)
		return
	}
	if i.Callee == "os.environment" {
		enum, exists := e.enums[i.Type]
		if len(args) != 1 || args[0].typ != "[]u8" || i.Type != "Option<[]u8>" || !exists ||
			len(enum.Variants) != 2 || enum.Variants[0] != "Some" || enum.Variants[1] != "None" ||
			len(enum.VariantFields) != 2 || len(enum.VariantFields[0]) != 1 || enum.VariantFields[0][0].Type != "[]u8" ||
			len(enum.VariantFields[1]) != 0 || i.Dest < 0 {
			e.fail("VX-L013", "std.os.environment intrinsic has an invalid signature")
			return
		}
		out := e.name()
		found := e.name()
		nameData := e.name()
		nameStart := e.name()
		nameLength := e.name()
		fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64, i64 } %s, 0\n  %s = extractvalue { ptr, i64, i64 } %s, 1\n  %s = extractvalue { ptr, i64, i64 } %s, 2\n", nameData, args[0].ref, nameStart, args[0].ref, nameLength, args[0].ref)
		fmt.Fprintf(&e.b, "  %s = alloca { ptr, i64 }, align 8\n  %s = call i32 @vexrt_os_environment(ptr %s, i64 %s, i64 %s, ptr %s)\n", out, found, nameData, nameStart, nameLength, out)
		stringValue := e.name()
		data := e.name()
		length := e.name()
		fmt.Fprintf(&e.b, "  %s = load { ptr, i64 }, ptr %s, align 8\n  %s = extractvalue { ptr, i64 } %s, 0\n  %s = extractvalue { ptr, i64 } %s, 1\n", stringValue, out, data, stringValue, length, stringValue)
		slice := e.name()
		sliceStart := e.name()
		sliceValue := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue { ptr, i64, i64 } poison, ptr %s, 0\n  %s = insertvalue { ptr, i64, i64 } %s, i64 0, 1\n  %s = insertvalue { ptr, i64, i64 } %s, i64 %s, 2\n", slice, data, sliceStart, slice, sliceValue, sliceStart, length)
		enumLLVM := llvmEnumName(i.Type)
		someTag := e.name()
		some := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s zeroinitializer, i32 0, 0\n  %s = insertvalue %s %s, { ptr, i64, i64 } %s, 1, 0\n", someTag, enumLLVM, some, enumLLVM, someTag, sliceValue)
		none := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s zeroinitializer, i32 1, 0\n", none, enumLLVM)
		present := e.name()
		result := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp ne i32 %s, 0\n  %s = select i1 %s, %s %s, %s %s\n", present, found, result, present, enumLLVM, some, enumLLVM, none)
		e.put(i, result)
		return
	}
	if i.Callee == "fs.read_file" {
		enum, exists := e.enums[i.Type]
		if len(args) != 2 || args[0].typ != "[]u8" || args[1].typ != "u64" || i.Type != "Result<[]u8, i32>" || !exists ||
			len(enum.Variants) != 2 || enum.Variants[0] != "Ok" || enum.Variants[1] != "Err" ||
			len(enum.VariantFields) != 2 || len(enum.VariantFields[0]) != 1 || enum.VariantFields[0][0].Type != "[]u8" ||
			len(enum.VariantFields[1]) != 1 || enum.VariantFields[1][0].Type != "i32" || i.Dest < 0 {
			e.fail("VX-L013", "std.fs.read_file intrinsic has an invalid signature")
			return
		}
		pathData, pathStart, pathLength := e.name(), e.name(), e.name()
		fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64, i64 } %s, 0\n  %s = extractvalue { ptr, i64, i64 } %s, 1\n  %s = extractvalue { ptr, i64, i64 } %s, 2\n", pathData, args[0].ref, pathStart, args[0].ref, pathLength, args[0].ref)
		out := e.name()
		status := e.name()
		fmt.Fprintf(&e.b, "  %s = alloca { ptr, i64 }, align 8\n  %s = call i32 @vexrt_fs_read_file(ptr %s, i64 %s, i64 %s, i64 %s, ptr %s)\n", out, status, pathData, pathStart, pathLength, args[1].ref, out)
		stringValue, data, length := e.name(), e.name(), e.name()
		fmt.Fprintf(&e.b, "  %s = load { ptr, i64 }, ptr %s, align 8\n  %s = extractvalue { ptr, i64 } %s, 0\n  %s = extractvalue { ptr, i64 } %s, 1\n", stringValue, out, data, stringValue, length, stringValue)
		slice, sliceStart, sliceValue := e.name(), e.name(), e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue { ptr, i64, i64 } poison, ptr %s, 0\n  %s = insertvalue { ptr, i64, i64 } %s, i64 0, 1\n  %s = insertvalue { ptr, i64, i64 } %s, i64 %s, 2\n", slice, data, sliceStart, slice, sliceValue, sliceStart, length)
		enumLLVM := llvmEnumName(i.Type)
		okTag, okValue := e.name(), e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s zeroinitializer, i32 0, 0\n  %s = insertvalue %s %s, { ptr, i64, i64 } %s, 1, 0\n", okTag, enumLLVM, okValue, enumLLVM, okTag, sliceValue)
		errTag, errValue := e.name(), e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s zeroinitializer, i32 1, 0\n  %s = insertvalue %s %s, i32 %s, 2, 0\n", errTag, enumLLVM, errValue, enumLLVM, errTag, status)
		isOK, result := e.name(), e.name()
		fmt.Fprintf(&e.b, "  %s = icmp eq i32 %s, 0\n  %s = select i1 %s, %s %s, %s %s\n", isOK, status, result, isOK, enumLLVM, okValue, enumLLVM, errValue)
		e.put(i, result)
		return
	}
	if i.Callee == "fs.write_file" {
		enum, exists := e.enums[i.Type]
		if len(args) != 2 || args[0].typ != "[]u8" || args[1].typ != "[]u8" || i.Type != "Result<void, i32>" || !exists ||
			len(enum.Variants) != 2 || enum.Variants[0] != "Ok" || enum.Variants[1] != "Err" ||
			len(enum.VariantFields) != 2 || len(enum.VariantFields[0]) != 0 || len(enum.VariantFields[1]) != 1 || enum.VariantFields[1][0].Type != "i32" || i.Dest < 0 {
			e.fail("VX-L013", "std.fs.write_file intrinsic has an invalid signature")
			return
		}
		pathData, pathStart, pathLength := e.name(), e.name(), e.name()
		dataData, dataStart, dataLength := e.name(), e.name(), e.name()
		fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64, i64 } %s, 0\n  %s = extractvalue { ptr, i64, i64 } %s, 1\n  %s = extractvalue { ptr, i64, i64 } %s, 2\n", pathData, args[0].ref, pathStart, args[0].ref, pathLength, args[0].ref)
		fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64, i64 } %s, 0\n  %s = extractvalue { ptr, i64, i64 } %s, 1\n  %s = extractvalue { ptr, i64, i64 } %s, 2\n", dataData, args[1].ref, dataStart, args[1].ref, dataLength, args[1].ref)
		status := e.name()
		fmt.Fprintf(&e.b, "  %s = call i32 @vexrt_fs_write_file(ptr %s, i64 %s, i64 %s, ptr %s, i64 %s, i64 %s)\n", status, pathData, pathStart, pathLength, dataData, dataStart, dataLength)
		isOK, tag := e.name(), e.name()
		fmt.Fprintf(&e.b, "  %s = icmp eq i32 %s, 0\n  %s = select i1 %s, i32 0, i32 1\n", isOK, status, tag, isOK)
		enumType := llvmEnumName(i.Type)
		value, errorValue := e.name(), e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s zeroinitializer, i32 %s, 0\n  %s = insertvalue %s %s, i32 %s, 2, 0\n", value, enumType, tag, errorValue, enumType, value, status)
		e.put(i, errorValue)
		return
	}
	if i.Callee == "fs.remove_file" {
		enum, exists := e.enums[i.Type]
		if len(args) != 1 || args[0].typ != "[]u8" || i.Type != "Result<void, i32>" || !exists ||
			len(enum.Variants) != 2 || enum.Variants[0] != "Ok" || enum.Variants[1] != "Err" ||
			len(enum.VariantFields) != 2 || len(enum.VariantFields[0]) != 0 || len(enum.VariantFields[1]) != 1 || enum.VariantFields[1][0].Type != "i32" || i.Dest < 0 {
			e.fail("VX-L013", "std.fs.remove_file intrinsic has an invalid signature")
			return
		}
		pathData, pathStart, pathLength := e.name(), e.name(), e.name()
		fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64, i64 } %s, 0\n  %s = extractvalue { ptr, i64, i64 } %s, 1\n  %s = extractvalue { ptr, i64, i64 } %s, 2\n", pathData, args[0].ref, pathStart, args[0].ref, pathLength, args[0].ref)
		status := e.name()
		fmt.Fprintf(&e.b, "  %s = call i32 @vexrt_fs_remove_file(ptr %s, i64 %s, i64 %s)\n", status, pathData, pathStart, pathLength)
		isOK, tag := e.name(), e.name()
		fmt.Fprintf(&e.b, "  %s = icmp eq i32 %s, 0\n  %s = select i1 %s, i32 0, i32 1\n", isOK, status, tag, isOK)
		enumType := llvmEnumName(i.Type)
		value, errorValue := e.name(), e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s zeroinitializer, i32 %s, 0\n  %s = insertvalue %s %s, i32 %s, 2, 0\n", value, enumType, tag, errorValue, enumType, value, status)
		e.put(i, errorValue)
		return
	}
	if i.Callee == "crypto.random_bytes" {
		enum, exists := e.enums[i.Type]
		if len(args) != 1 || args[0].typ != "[]mut u8" || i.Type != "Result<void, i32>" || !exists ||
			len(enum.Variants) != 2 || enum.Variants[0] != "Ok" || enum.Variants[1] != "Err" ||
			len(enum.VariantFields) != 2 || len(enum.VariantFields[0]) != 0 ||
			len(enum.VariantFields[1]) != 1 || enum.VariantFields[1][0].Type != "i32" || i.Dest < 0 {
			e.fail("VX-L013", "std.crypto.random_bytes intrinsic has an invalid signature")
			return
		}
		base, start, length := e.name(), e.name(), e.name()
		data := e.name()
		fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64, i64 } %s, 0\n  %s = extractvalue { ptr, i64, i64 } %s, 1\n  %s = extractvalue { ptr, i64, i64 } %s, 2\n", base, args[0].ref, start, args[0].ref, length, args[0].ref)
		// Empty slices may have a null base; plain GEP preserves the zero-length
		// runtime contract without asserting that null is inside an allocation.
		fmt.Fprintf(&e.b, "  %s = getelementptr i8, ptr %s, i64 %s\n", data, base, start)
		status := e.name()
		fmt.Fprintf(&e.b, "  %s = call i32 @vexrt_crypto_random_bytes(ptr %s, i64 %s)\n", status, data, length)
		isOK := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp eq i32 %s, 0\n", isOK, status)
		tag := e.name()
		fmt.Fprintf(&e.b, "  %s = select i1 %s, i32 0, i32 1\n", tag, isOK)
		enumType := llvmEnumName(i.Type)
		value := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s zeroinitializer, i32 %s, 0\n", value, enumType, tag)
		errorValue := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s %s, i32 %s, 2, 0\n", errorValue, enumType, value, status)
		e.put(i, errorValue)
		return
	}
	if i.Callee == "io.read_some" {
		enum, exists := e.enums[i.Type]
		if len(args) != 1 || args[0].typ != "[]mut u8" || i.Type != "Result<u64, i32>" || !exists ||
			len(enum.Variants) != 2 || enum.Variants[0] != "Ok" || enum.Variants[1] != "Err" ||
			len(enum.VariantFields) != 2 || len(enum.VariantFields[0]) != 1 || enum.VariantFields[0][0].Type != "u64" ||
			len(enum.VariantFields[1]) != 1 || enum.VariantFields[1][0].Type != "i32" || i.Dest < 0 {
			e.fail("VX-L013", "std.io.read_some intrinsic has an invalid signature")
			return
		}
		base := e.name()
		start := e.name()
		length := e.name()
		data := e.name()
		fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64, i64 } %s, 0\n  %s = extractvalue { ptr, i64, i64 } %s, 1\n  %s = extractvalue { ptr, i64, i64 } %s, 2\n", base, args[0].ref, start, args[0].ref, length, args[0].ref)
		fmt.Fprintf(&e.b, "  %s = getelementptr inbounds i8, ptr %s, i64 %s\n", data, base, start)
		result := e.name()
		fmt.Fprintf(&e.b, "  %s = call i64 @vexrt_io_read_some(ptr %s, i64 %s)\n", result, data, length)
		isOK := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp sge i64 %s, 0\n", isOK, result)
		error64 := e.name()
		error32 := e.name()
		fmt.Fprintf(&e.b, "  %s = sub i64 0, %s\n  %s = trunc i64 %s to i32\n", error64, result, error32, error64)
		enumLLVM := llvmEnumName(i.Type)
		okTag, okValue := e.name(), e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s zeroinitializer, i32 0, 0\n  %s = insertvalue %s %s, i64 %s, 1, 0\n", okTag, enumLLVM, okValue, enumLLVM, okTag, result)
		errTag, errValue := e.name(), e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s zeroinitializer, i32 1, 0\n  %s = insertvalue %s %s, i32 %s, 2, 0\n", errTag, enumLLVM, errValue, enumLLVM, errTag, error32)
		value := e.name()
		fmt.Fprintf(&e.b, "  %s = select i1 %s, %s %s, %s %s\n", value, isOK, enumLLVM, okValue, enumLLVM, errValue)
		e.put(i, value)
		return
	}
	if i.Callee == "io.write_all" || i.Callee == "io.write_all_stderr" || i.Callee == "io.write_all_bytes" {
		enum, exists := e.enums[i.Type]
		wantType := "str"
		if i.Callee == "io.write_all_bytes" {
			wantType = "[]u8"
		}
		if len(args) != 1 || args[0].typ != wantType || i.Type != "Result<void, i32>" || !exists || len(enum.Variants) != 2 || enum.Variants[0] != "Ok" || enum.Variants[1] != "Err" || len(enum.VariantFields) != 2 || len(enum.VariantFields[0]) != 0 || len(enum.VariantFields[1]) != 1 || enum.VariantFields[1][0].Type != "i32" || i.Dest < 0 {
			e.fail("VX-L013", "std.io.write_all intrinsic has an invalid signature")
			return
		}
		pointer := e.name()
		length := e.name()
		if i.Callee == "io.write_all_bytes" {
			base := e.name()
			start := e.name()
			fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64, i64 } %s, 0\n  %s = extractvalue { ptr, i64, i64 } %s, 1\n  %s = extractvalue { ptr, i64, i64 } %s, 2\n", base, args[0].ref, start, args[0].ref, length, args[0].ref)
			fmt.Fprintf(&e.b, "  %s = getelementptr i8, ptr %s, i64 %s\n", pointer, base, start)
		} else {
			fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64 } %s, 0\n", pointer, args[0].ref)
			fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64 } %s, 1\n", length, args[0].ref)
		}
		status := e.name()
		runtimeCall := "@vexrt_io_write_all"
		if i.Callee == "io.write_all_stderr" {
			runtimeCall = "@vexrt_io_write_all_stderr"
		}
		fmt.Fprintf(&e.b, "  %s = call i32 %s(ptr %s, i64 %s)\n", status, runtimeCall, pointer, length)
		isOK := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp eq i32 %s, 0\n", isOK, status)
		tag := e.name()
		fmt.Fprintf(&e.b, "  %s = select i1 %s, i32 0, i32 1\n", tag, isOK)
		enumType := llvmEnumName(i.Type)
		value := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s zeroinitializer, i32 %s, 0\n", value, enumType, tag)
		errorValue := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s %s, i32 %s, 2, 0\n", errorValue, enumType, value, status)
		e.put(i, errorValue)
		return
	}
	if i.Callee == "time.monotonic_ns" || i.Callee == "time.wall_time_ns" {
		if len(args) != 0 || i.Type != "i64" || i.Dest < 0 {
			e.fail("VX-L013", "std.time clock intrinsic has an invalid signature")
			return
		}
		function := "vexrt_time_monotonic_ns"
		if i.Callee == "time.wall_time_ns" {
			function = "vexrt_time_wall_ns"
		}
		result := e.name()
		fmt.Fprintf(&e.b, "  %s = call i64 @%s()\n", result, function)
		e.put(i, result)
		return
	}
	if i.Callee == "time.sleep" || i.Callee == "time.sleep_ns" {
		enum, exists := e.enums[i.Type]
		wantArgument := "u64"
		if i.Callee == "time.sleep" {
			wantArgument = "time.Duration"
		}
		if len(args) != 1 || args[0].typ != wantArgument || i.Type != "Result<void, i32>" ||
			!exists || len(enum.Variants) != 2 || enum.Variants[0] != "Ok" || enum.Variants[1] != "Err" ||
			len(enum.VariantFields) != 2 || len(enum.VariantFields[0]) != 0 || len(enum.VariantFields[1]) != 1 || enum.VariantFields[1][0].Type != "i32" || i.Dest < 0 {
			e.fail("VX-L013", "std.time.sleep intrinsic has an invalid signature")
			return
		}
		status := e.name()
		fmt.Fprintf(&e.b, "  %s = call i32 @vexrt_time_sleep_ns(i64 %s)\n", status, args[0].ref)
		isOK := e.name()
		fmt.Fprintf(&e.b, "  %s = icmp eq i32 %s, 0\n", isOK, status)
		tag := e.name()
		fmt.Fprintf(&e.b, "  %s = select i1 %s, i32 0, i32 1\n", tag, isOK)
		enumType := llvmEnumName(i.Type)
		value := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s zeroinitializer, i32 %s, 0\n", value, enumType, tag)
		errorValue := e.name()
		fmt.Fprintf(&e.b, "  %s = insertvalue %s %s, i32 %s, 2, 0\n", errorValue, enumType, value, status)
		e.put(i, errorValue)
		return
	}
	if strings.HasSuffix(i.Callee, ".println") {
		if len(args) != 1 {
			e.fail("VX-L013", "std.io.println requires one argument")
			return
		}
		v := args[0]
		if v.typ == "str" {
			p := e.name()
			n := e.name()
			fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64 } %s, 0\n", p, v.ref)
			fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64 } %s, 1\n", n, v.ref)
			e.printlnBytes(p, n)
			return
		}
		if v.typ == "bool" || v.typ == "char" || v.typ == "f32" || v.typ == "f64" {
			out := e.name()
			fmt.Fprintf(&e.b, "  %s = alloca { ptr, i64 }, align 8\n", out)
			switch v.typ {
			case "bool":
				boolean := e.name()
				fmt.Fprintf(&e.b, "  %s = zext i1 %s to i8\n", boolean, v.ref)
				fmt.Fprintf(&e.b, "  call void @vexrt_string_format_bool(i8 %s, ptr %s)\n", boolean, out)
			case "char":
				fmt.Fprintf(&e.b, "  call void @vexrt_string_format_char(i32 %s, ptr %s)\n", v.ref, out)
			case "f32", "f64":
				floatValue := v.ref
				flag := 0
				if v.typ == "f32" {
					floatValue = e.name()
					fmt.Fprintf(&e.b, "  %s = fpext float %s to double\n", floatValue, v.ref)
					flag = 1
				}
				fmt.Fprintf(&e.b, "  call void @vexrt_string_format_f64(double %s, i8 %d, ptr %s)\n", floatValue, flag, out)
			}
			formatted := e.name()
			p := e.name()
			n := e.name()
			fmt.Fprintf(&e.b, "  %s = load { ptr, i64 }, ptr %s\n", formatted, out)
			fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64 } %s, 0\n", p, formatted)
			fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, i64 } %s, 1\n", n, formatted)
			e.printlnBytes(p, n)
			return
		}
		if bitWidth(v.typ) == 0 {
			e.fail("VX-L013", "std.io.println received an unsupported value type")
			return
		}
		if bitWidth(v.typ) == 128 {
			e.need128Formatter = true
			e.needFwrite = true
			signedFlag := "false"
			if signed(v.typ) {
				signedFlag = "true"
			}
			fmt.Fprintf(&e.b, "  call void @vex.print.i128(i128 %s, i1 %s)\n", v.ref, signedFlag)
			return
		}
		if bitWidth(v.typ) > 128 {
			e.fail("VX-L013", "unsupported integer width for std.io.println")
			return
		}
		arg := v.ref
		if bitWidth(v.typ) < 64 {
			cast := e.name()
			ext := "zext"
			if signed(v.typ) {
				ext = "sext"
			}
			vt, _ := e.llvmType(v.typ)
			fmt.Fprintf(&e.b, "  %s = %s %s %s to i64\n", cast, ext, vt, v.ref)
			arg = cast
		}
		e.needPrintf = true
		format := "@.vex.fmt.i"
		if !signed(v.typ) {
			format = "@.vex.fmt.u"
			e.needUnsignedPrintf = true
		}
		fmt.Fprintf(&e.b, "  %%fmtptr.%d = getelementptr inbounds [6 x i8], ptr %s, i64 0, i64 0\n  call i32 (ptr, ...) @printf(ptr %%fmtptr.%d, i64 %s)\n", e.temp, format, e.temp, arg)
		e.temp++
		return
	}
	if strings.HasSuffix(i.Callee, ".assert") {
		if len(args) != 1 || args[0].typ != "bool" || i.Type != "void" || i.Dest != -1 {
			e.fail("VX-L013", "std.testing.assert requires one boolean argument")
			return
		}
		block := e.temp
		e.temp++
		fmt.Fprintf(&e.b, "  br i1 %s, label %%assert.ok.%d, label %%assert.fail.%d\nassert.fail.%d:\n  call void @vexrt_assert_fail()\n  unreachable\nassert.ok.%d:\n", args[0].ref, block, block, block, block)
		return
	}
	var parameterTypes []string
	resultType := ""
	target := ""
	callEnvironment := "null"
	if i.Callee != "" {
		f, exists := e.functions[i.Callee]
		if !exists {
			e.fail("VX-L014", "call to unknown MIR function "+i.Callee)
			return
		}
		for _, parameter := range f.Params {
			parameterTypes = append(parameterTypes, parameter.Type)
		}
		resultType = f.Result
		target = "@" + llvmFunctionName(i.Callee)
	} else {
		callee, ok := e.get(i.Left)
		if !ok {
			return
		}
		parameters, result, valid := llvmFunctionTypeParts(callee.typ)
		if !valid {
			e.fail("VX-L014", "indirect call target does not have a function type")
			return
		}
		parameterTypes, resultType = parameters, result
		code := e.name()
		callEnvironment = e.name()
		fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, ptr } %s, 0\n", code, callee.ref)
		fmt.Fprintf(&e.b, "  %s = extractvalue { ptr, ptr } %s, 1\n", callEnvironment, callee.ref)
		target = code
	}
	if len(args) != len(parameterTypes) {
		e.fail("VX-L014", "wrong argument count for function call")
		return
	}
	if i.Type != resultType {
		e.fail("VX-L014", "call result type does not match function signature")
		return
	}
	rt, _ := e.llvmType(resultType)
	e.b.WriteString("  ")
	var result string
	if resultType != "void" && resultType != "never" {
		if i.Dest < 0 {
			e.fail("VX-L008", "value call has no destination")
			return
		}
		result = e.name()
		fmt.Fprintf(&e.b, "%s = ", result)
	} else if i.Dest >= 0 {
		e.fail("VX-L008", "void call has a destination")
		return
	}
	fmt.Fprintf(&e.b, "call %s %s(ptr %s", rt, target, callEnvironment)
	if len(args) != 0 {
		e.b.WriteString(", ")
	}
	for n, v := range args {
		if n > 0 {
			e.b.WriteString(", ")
		}
		at, _ := e.llvmType(parameterTypes[n])
		if parameterTypes[n] != v.typ {
			e.fail("VX-L014", "call argument type mismatch")
			return
		}
		fmt.Fprintf(&e.b, "%s %s", at, v.ref)
	}
	e.b.WriteString(")\n")
	if result != "" {
		e.put(i, result)
	}
}

func (e *emitter) printlnBytes(pointer, length string) {
	stream := e.name()
	written := e.name()
	e.needFwrite = true
	fmt.Fprintf(&e.b, "  %s = load ptr, ptr @stdout\n", stream)
	fmt.Fprintf(&e.b, "  %s = call i64 @fwrite(ptr %s, i64 1, i64 %s, ptr %s)\n", written, pointer, length, stream)
	fmt.Fprintf(&e.b, "  call i32 @fputc(i32 10, ptr %s)\n", stream)
}

func llvmFunctionTypeParts(name string) ([]string, string, bool) {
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

func (e *emitter) terminator(f mir.Function, t mir.Terminator) {
	switch t.Op {
	case mir.TermBranch:
		if t.Then < 0 || t.Then >= len(f.Blocks) {
			e.fail("VX-L015", "branch target out of range")
			return
		}
		fmt.Fprintf(&e.b, "  br label %%b%d\n", t.Then)
	case mir.TermCondBranch:
		v, ok := e.get(t.Value)
		if !ok {
			return
		}
		if v.typ != "bool" {
			e.fail("VX-L015", "conditional branch requires bool")
			return
		}
		if t.Then < 0 || t.Then >= len(f.Blocks) || t.Else < 0 || t.Else >= len(f.Blocks) {
			e.fail("VX-L015", "conditional branch target out of range")
			return
		}
		fmt.Fprintf(&e.b, "  br i1 %s, label %%b%d, label %%b%d\n", v.ref, t.Then, t.Else)
	case mir.TermReturn:
		for i := len(e.rootFrames) - 1; i >= 0; i-- {
			fmt.Fprintf(&e.b, "  call void @vexrt_root_pop(ptr %s)\n", e.rootFrames[i])
		}
		if f.Result == "void" {
			if t.Value >= 0 {
				e.fail("VX-L015", "void function returns a value")
			}
			e.b.WriteString("  ret void\n")
		} else {
			v, ok := e.get(t.Value)
			if !ok {
				return
			}
			rt, _ := e.llvmType(f.Result)
			if v.typ != f.Result {
				e.fail("VX-L015", "return type mismatch")
				return
			}
			fmt.Fprintf(&e.b, "  ret %s %s\n", rt, v.ref)
		}
	case mir.TermUnreachable:
		e.b.WriteString("  unreachable\n")
	default:
		e.fail("VX-L015", "unsupported terminator")
	}
}
func (e *emitter) emitMainWrapper() {
	f := e.functions["main"]
	e.b.WriteString("define i32 @main(i32 %argc, ptr %argv) {\nentry:\n")
	fmt.Fprintf(&e.b, "  call void @vexrt_init(i32 %d)\n", runtimeabi.ABIVersion)
	e.b.WriteString("  call void @vexrt_os_set_arguments(i32 %argc, ptr %argv)\n")
	if e.entryErrorType != "" {
		e.emitResultMainWrapper(f)
		e.b.WriteString("}\n\n")
		return
	}
	if f.Result == "void" {
		e.b.WriteString("  call void @vex.main(ptr null)\n  call void @vexrt_shutdown()\n  ret i32 0\n")
	} else {
		e.b.WriteString("  %result = call i32 @vex.main(ptr null)\n  call void @vexrt_shutdown()\n  ret i32 %result\n")
	}
	e.b.WriteString("}\n\n")
}

func (e *emitter) emitResultMainWrapper(function mir.Function) {
	enum, exists := e.enums[function.Result]
	if !exists || len(enum.Variants) != 2 || enum.Variants[0] != "Ok" || enum.Variants[1] != "Err" || len(enum.VariantFields) != 2 || len(enum.VariantFields[0]) != 0 || len(enum.VariantFields[1]) != 1 || enum.VariantFields[1][0].Type != e.entryErrorType {
		e.fail("VX-L007", "entry result must have the Result<void, E> layout")
		return
	}
	resultLLVMType, _ := e.llvmType(function.Result)
	result := e.name()
	resultSlot := e.name()
	fmt.Fprintf(&e.b, "  %s = call %s @%s(ptr null)\n", result, resultLLVMType, llvmFunctionName("main"))
	fmt.Fprintf(&e.b, "  %s = alloca %s\n  store %s %s, ptr %s\n", resultSlot, resultLLVMType, resultLLVMType, result, resultSlot)
	rootSlots, validRoots := e.appendRootPaths(resultSlot, function.Result)
	if !validRoots {
		e.fail("VX-L021", "cannot root entry Result value")
		return
	}
	rootFrames := make([]string, len(rootSlots))
	for index, rootSlot := range rootSlots {
		rootFrame := e.name()
		rootFrames[index] = rootFrame
		fmt.Fprintf(&e.b, "  %s = alloca { ptr, ptr }\n  call void @vexrt_root_push(ptr %s, ptr %s)\n", rootFrame, rootFrame, rootSlot)
	}
	tag := e.name()
	isSuccess := e.name()
	fmt.Fprintf(&e.b, "  %s = extractvalue %s %s, 0\n", tag, resultLLVMType, result)
	fmt.Fprintf(&e.b, "  %s = icmp eq i32 %s, 0\n  br i1 %s, label %%entry.result.ok, label %%entry.result.error\n", isSuccess, tag, isSuccess)
	e.b.WriteString("entry.result.ok:\n")
	for index := len(rootFrames) - 1; index >= 0; index-- {
		fmt.Fprintf(&e.b, "  call void @vexrt_root_pop(ptr %s)\n", rootFrames[index])
	}
	e.b.WriteString("  call void @vexrt_shutdown()\n  ret i32 0\nentry.result.error:\n")
	errorValue := e.name()
	errorType := enum.VariantFields[1][0].Type
	errorLLVMType, _ := e.llvmType(errorType)
	fmt.Fprintf(&e.b, "  %s = extractvalue %s %s, 2, 0\n", errorValue, resultLLVMType, result)
	var message string
	if errorType == "str" {
		message = errorValue
	} else {
		descriptor := e.gcDescriptor(errorType)
		errorOwner := e.name()
		errorSlot := e.name()
		fmt.Fprintf(&e.b, "  %s = call ptr @vexrt_alloc(ptr %s)\n  store %s %s, ptr %s\n  %s = alloca ptr\n  store ptr %s, ptr %s\n", errorOwner, descriptor, errorLLVMType, errorValue, errorOwner, errorSlot, errorOwner, errorSlot)
		errorRoot := e.name()
		fmt.Fprintf(&e.b, "  %s = alloca { ptr, ptr }\n  call void @vexrt_root_push(ptr %s, ptr %s)\n", errorRoot, errorRoot, errorSlot)
		message = e.name()
		fmt.Fprintf(&e.b, "  %s = call { ptr, i64 } @%s(ptr null, ptr %s)\n", message, llvmFunctionName(e.entryErrorDisplay), errorOwner)
		fmt.Fprintf(&e.b, "  call void @vexrt_root_pop(ptr %s)\n", errorRoot)
	}
	messageSlot := e.name()
	e.needErrorReport = true
	fmt.Fprintf(&e.b, "  %s = alloca { ptr, i64 }, align 8\n  store { ptr, i64 } %s, ptr %s\n  call void @vexrt_report_error(ptr %s)\n", messageSlot, message, messageSlot, messageSlot)
	for index := len(rootFrames) - 1; index >= 0; index-- {
		fmt.Fprintf(&e.b, "  call void @vexrt_root_pop(ptr %s)\n", rootFrames[index])
	}
	e.b.WriteString("  call void @vexrt_shutdown()\n  ret i32 1\n")
}

// llvmEnumName uses an injective encoding: distinct source type names can
// never collapse to the same LLVM identified type after punctuation removal.
func llvmEnumName(name string) string {
	return "%vex.enum." + hex.EncodeToString([]byte(name))
}

func llvmFunctionName(name string) string {
	if strings.Contains(name, "$g$") {
		return "vex.generic." + hex.EncodeToString([]byte(name))
	}
	return "vex." + sanitize(name)
}

func llvmStructName(name string) string {
	if strings.Contains(name, "<") {
		return "%vex.struct.generic." + hex.EncodeToString([]byte(name))
	}
	return "%vex.struct." + sanitize(name)
}

func sanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}
func escapeBytes(bs []byte) string {
	var b strings.Builder
	for _, c := range bs {
		if c >= 32 && c <= 126 && c != '"' && c != '\\' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "\\%02X", c)
		}
	}
	return b.String()
}
