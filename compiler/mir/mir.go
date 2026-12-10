// Package mir contains the typed control-flow intermediate representation.
package mir

import (
	"strconv"
	"strings"

	"vex/compiler/source"
)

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

// TupleTypeParts parses the canonical inline tuple type encoding, including nested types.
func TupleTypeParts(typ string) ([]string, bool) {
	if len(typ) < 4 || typ[0] != '(' || typ[len(typ)-1] != ')' {
		return nil, false
	}
	body := typ[1 : len(typ)-1]
	depth, start := 0, 0
	parts := []string{}
	for i, r := range body {
		switch r {
		case '(', '[', '<':
			depth++
		case ')', ']', '>':
			depth--
		case ',':
			if depth == 0 {
				part := strings.TrimSpace(body[start:i])
				if part == "" {
					return nil, false
				}
				parts = append(parts, part)
				start = i + 1
			}
		}
	}
	if depth != 0 {
		return nil, false
	}
	last := strings.TrimSpace(body[start:])
	if last != "" {
		parts = append(parts, last)
	}
	if len(parts) == 0 || len(parts) == 1 && !strings.HasSuffix(strings.TrimSpace(body), ",") {
		return nil, false
	}
	return parts, true
}

type Module struct {
	Structs           []Struct
	Enums             []Enum
	Functions         []Function
	EntryErrorType    string
	EntryErrorDisplay string
}
type Struct struct {
	Name   string
	Fields []Field
}
type Field struct{ Name, Type string }
type Enum struct {
	Name     string
	Variants []string
	// VariantFields is parallel to Variants. Each variant is laid out as a
	// separate payload struct after the enum tag; inactive payloads are zero.
	VariantFields [][]Field
}
type Function struct {
	Name, Result string
	EnvType      string
	Params       []Param
	Locals       []Local
	Blocks       []Block
	RootMaps     []RootMap
	DeferSites   []DeferSite
}

// DeferSite describes one statically known call shape. Each execution stores a
// fresh captured payload; runtime entries retain those payloads until function exit.
type DeferSite struct {
	ID            int
	PayloadType   string
	Callee        string
	Indirect      bool
	CalleeType    string
	ArgumentTypes []string
}

func FunctionValueType(function Function) string {
	parameters := make([]string, len(function.Params))
	for index, parameter := range function.Params {
		parameters[index] = parameter.Type
	}
	result := function.Result
	if result == "" {
		result = "void"
	}
	return "fn(" + strings.Join(parameters, ", ") + ")->" + result
}

type RootKind uint8

const (
	RootLocal RootKind = iota
	RootValue
)

// RootLocation identifies one pointer slot at a safepoint. Path contains the
// aggregate GEP selectors from a local or SSA value to the pointer leaf.
// Promoted locals use an empty path because their local slot holds the object.
type RootLocation struct {
	Kind  RootKind
	Index int
	Path  []int
}

// RootMap is the exact shadow-root coverage required at one instruction.
type RootMap struct {
	Block, Instruction int
	Roots              []RootLocation
}
type Param struct{ Name, Type string }
type Local struct {
	Name, Type string
	Mutable    bool
	Promoted   bool
}
type Block struct {
	ID           int
	Instructions []Instruction
	Terminator   Terminator
}
type Op uint8

const (
	OpConst Op = iota
	OpParameter
	OpLoad
	OpStore
	OpUnary
	OpBinary
	OpCall
	OpCast
	OpArray
	OpIndex
	OpIndexStore
	OpStruct
	OpField
	OpFieldStore
	OpRefFieldStore
	OpAddress
	OpFieldAddress
	OpDeref
	OpDerefStore
	OpKeepAlive
	OpSlice
	OpAllocate
	OpPoll
	OpEnumConst
	OpEnumTag
	OpEnumConstruct
	OpEnumPayload
	OpSliceRange
	OpSliceStore
	OpSliceLen
	OpTuple
	OpFunctionRef
	OpZero
	OpDeferPush
	OpDeferRun
	OpStringConst
	OpFormatString
	OpStringConcat
	OpMath
	OpClosureMake
	OpCaptureLoad
	OpCheckedCast
	OpStringLen
)

func (op Op) MarshalJSON() ([]byte, error) {
	names := [...]string{"const", "parameter", "load", "store", "unary", "binary", "call", "cast", "array", "index", "index_store", "struct", "field", "field_store", "ref_field_store", "address", "field_address", "deref", "deref_store", "keep_alive", "slice", "allocate", "poll", "enum_const", "enum_tag", "enum_construct", "enum_payload", "slice_range", "slice_store", "slice_len", "tuple", "function_ref", "zero", "defer_push", "defer_run", "string_const", "format_string", "string_concat", "math", "closure_make", "capture_load", "checked_cast", "string_len"}
	if int(op) >= len(names) {
		return []byte(strconv.Quote("unknown")), nil
	}
	return []byte(strconv.Quote(names[op])), nil
}

type Instruction struct {
	Dest int
	Op   Op
	// Safepoint marks operations where a runtime call may collect managed objects
	// or let the scheduler run another task.
	Safepoint    bool
	Type         string
	Left, Right  int
	Slot         int
	Text, Callee string
	Args         []int
	Fields       []int
}
type TermOp uint8

const (
	TermInvalid TermOp = iota
	TermBranch
	TermCondBranch
	TermReturn
	TermUnreachable
)

func (op TermOp) MarshalJSON() ([]byte, error) {
	names := [...]string{"invalid", "branch", "conditional_branch", "return", "unreachable"}
	if int(op) >= len(names) {
		return []byte(strconv.Quote("unknown")), nil
	}
	return []byte(strconv.Quote(names[op])), nil
}

type Terminator struct {
	Op                TermOp
	Value, Then, Else int
}
type Diagnostic struct {
	Code, Message string
	Span          source.Span
}
