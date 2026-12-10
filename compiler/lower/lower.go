package lower

import (
	"encoding/hex"
	"math/big"
	"sort"
	"strconv"
	"strings"

	"vex/compiler/hir"
	"vex/compiler/lexer"
	"vex/compiler/mir"
	"vex/compiler/parser"
	"vex/compiler/sema"
	"vex/compiler/source"
)

func lowerArrayParts(typ string) (length int, element string, ok bool) {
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
func lowerSliceTypeParts(typ string) (element string, mutable bool, ok bool) {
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

type lowerer struct {
	fn             *mir.Function
	module         *mir.Module
	types          *sema.Result
	diags          []mir.Diagnostic
	next           int
	names          map[string]int
	current        int
	loops          []loopTarget
	ioAliases      map[string]bool
	testingAliases map[string]bool
	constants      map[string]*parser.Constant
	imports        []parser.Import
	fieldOwners    map[int]int
	deferSites     []*deferredCall
	deferByNode    map[*parser.DeferStmt]*deferredCall
	deferBySpan    map[source.Span]*deferredCall
}
type deferredCall struct {
	id          int
	callee      string
	indirect    bool
	calleeType  string
	payloadType string
	argTypes    []string
}
type loopTarget struct {
	head, exit        int
	continueNeedsPoll bool
}

func Lower(program *parser.Program, types *sema.Result) (*mir.Module, []mir.Diagnostic) {
	m := &mir.Module{}
	var ds []mir.Diagnostic
	if program == nil {
		return m, []mir.Diagnostic{{Code: "VX-M001", Message: "cannot lower a nil program"}}
	}
	if types != nil {
		m.EntryErrorType = types.EntryErrorType
		m.EntryErrorDisplay = types.EntryErrorDisplay
	}
	for _, decl := range program.Declarations {
		switch structure := decl.(type) {
		case *parser.StructDecl:
			if len(structure.TypeParameters) != 0 {
				continue
			}
			lowered := mir.Struct{Name: structure.Name, Fields: make([]mir.Field, len(structure.Fields))}
			for i, field := range structure.Fields {
				lowered.Fields[i] = mir.Field{Name: field.Name, Type: field.Type}
			}
			m.Structs = append(m.Structs, lowered)
		case *parser.EnumDecl:
			if len(structure.TypeParameters) != 0 {
				continue
			}
			lowered := mir.Enum{Name: structure.Name, Variants: make([]string, len(structure.Variants)), VariantFields: make([][]mir.Field, len(structure.Variants))}
			for i, variant := range structure.Variants {
				lowered.Variants[i] = variant.Name
				lowered.VariantFields[i] = make([]mir.Field, len(variant.Fields))
				for fieldIndex, field := range variant.Fields {
					name := field.Name
					if name == "" {
						name = "_" + strconv.Itoa(fieldIndex)
					}
					lowered.VariantFields[i][fieldIndex] = mir.Field{Name: name, Type: field.Type}
				}
			}
			m.Enums = append(m.Enums, lowered)
		}
	}
	if types != nil {
		seenStructs := make(map[string]bool, len(m.Structs))
		for _, structure := range m.Structs {
			seenStructs[structure.Name] = true
		}
		structNames := make([]string, 0, len(types.Structs))
		for name := range types.Structs {
			structNames = append(structNames, name)
		}
		sort.Strings(structNames)
		for _, name := range structNames {
			declaration := types.Structs[name]
			if declaration == nil || len(declaration.TypeParameters) != 0 || seenStructs[name] {
				continue
			}
			lowered := mir.Struct{Name: declaration.Name, Fields: make([]mir.Field, len(declaration.Fields))}
			for index, field := range declaration.Fields {
				lowered.Fields[index] = mir.Field{Name: field.Name, Type: field.Type}
			}
			m.Structs = append(m.Structs, lowered)
			seenStructs[name] = true
		}
		seenEnums := make(map[string]bool, len(m.Enums))
		for _, enum := range m.Enums {
			seenEnums[enum.Name] = true
		}
		names := make([]string, 0, len(types.Enums))
		for name := range types.Enums {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			declaration := types.Enums[name]
			if declaration == nil || len(declaration.TypeParameters) != 0 || seenEnums[name] {
				continue
			}
			m.Enums = append(m.Enums, lowerEnumLayout(declaration))
			seenEnums[name] = true
		}
	}
	structLayouts := make(map[string]mir.Struct, len(m.Structs))
	for _, structure := range m.Structs {
		structLayouts[structure.Name] = structure
	}
	enumLayouts := make(map[string]mir.Enum, len(m.Enums))
	for _, enum := range m.Enums {
		enumLayouts[enum.Name] = enum
	}
	constants := make(map[string]*parser.Constant)
	for _, decl := range program.Declarations {
		if constant, ok := decl.(*parser.Constant); ok {
			constants[constant.Name] = constant
		}
	}
	type functionToLower struct {
		declaration *parser.Function
		symbol      string
		methodKey   string
	}
	functions := make([]functionToLower, 0)
	for _, declaration := range program.Declarations {
		switch node := declaration.(type) {
		case *parser.Function:
			functions = append(functions, functionToLower{declaration: node, symbol: node.Name})
		case *parser.ImplDecl:
			for _, method := range node.Methods {
				key := node.Target + "." + method.Name
				functions = append(functions, functionToLower{declaration: method, symbol: sema.MethodSymbol(node.Target, method.Name), methodKey: key})
			}
		case *parser.Constant, *parser.StructDecl, *parser.EnumDecl, *parser.InterfaceDecl, *parser.TypeAlias:
		default:
			ds = append(ds, mir.Diagnostic{Code: "VX-M007", Message: "unsupported top-level declaration", Span: declaration.SourceSpan()})
		}
	}
	for _, function := range functions {
		f := function.declaration
		if len(f.TypeParameters) != 0 {
			continue
		}
		l := &lowerer{fn: &mir.Function{Name: function.symbol, Result: f.Result}, module: m, types: types, names: map[string]int{}, ioAliases: map[string]bool{}, testingAliases: map[string]bool{}, constants: constants, imports: program.Imports, fieldOwners: map[int]int{}}
		for _, imp := range program.Imports {
			if imp.Span.File != f.Span.File {
				continue
			}
			if imp.Path == "std/io" {
				alias := imp.Alias
				if alias == "" {
					alias = "io"
				}
				l.ioAliases[alias] = true
			} else if imp.Path == "std/testing" {
				alias := imp.Alias
				if alias == "" {
					alias = "testing"
				}
				l.testingAliases[alias] = true
			}
		}
		if l.fn.Result == "" {
			l.fn.Result = "void"
		}
		l.newBlock()
		for _, p := range f.Parameters {
			paramType := p.Type
			if types != nil {
				functionType, ok := types.Functions[f.Name]
				if function.methodKey != "" {
					functionType, ok = types.Methods[function.methodKey]
				}
				if ok {
					for index, parameter := range f.Parameters {
						if parameter.Name == p.Name && index < len(functionType.Parameters) {
							paramType = functionType.Parameters[index].Name
							break
						}
					}
				}
			}
			l.fn.Params = append(l.fn.Params, mir.Param{Name: p.Name, Type: paramType})
			slot := len(l.fn.Locals)
			l.fn.Locals = append(l.fn.Locals, mir.Local{Name: p.Name, Type: paramType, Mutable: false})
			l.names[p.Name] = slot
			v := l.value()
			l.emit(mir.Instruction{Dest: v, Op: mir.OpParameter, Type: paramType, Slot: slot, Left: -1, Right: -1})
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: paramType, Slot: slot, Left: v, Right: -1})
		}
		if f.Body != nil {
			l.prepareDefers(f.Body)
		}
		if f.Body == nil {
			l.fail("VX-M002", "function has no body", f.Span)
		} else {
			l.block(f.Body)
		}
		if !l.terminated() && l.fn.Result == "void" {
			l.emitDefers()
		}
		l.insertPromotedAllocations()
		if !l.terminated() {
			if l.fn.Result == "void" {
				l.term(mir.Terminator{Op: mir.TermReturn, Value: -1, Then: -1, Else: -1})
			} else {
				l.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
			}
		}
		for _, structure := range m.Structs {
			structLayouts[structure.Name] = structure
		}
		l.fn.RootMaps = mir.ComputeRootMaps(*l.fn, structLayouts, enumLayouts)
		m.Functions = append(m.Functions, *l.fn)
		ds = append(ds, l.diags...)
	}
	ds = append(ds, mir.Verify(m)...)
	return m, ds
}

func lowerEnumLayout(declaration *parser.EnumDecl) mir.Enum {
	lowered := mir.Enum{Name: declaration.Name, Variants: make([]string, len(declaration.Variants)), VariantFields: make([][]mir.Field, len(declaration.Variants))}
	for i, variant := range declaration.Variants {
		lowered.Variants[i] = variant.Name
		lowered.VariantFields[i] = make([]mir.Field, len(variant.Fields))
		for fieldIndex, field := range variant.Fields {
			name := field.Name
			if name == "" {
				name = "_" + strconv.Itoa(fieldIndex)
			}
			lowered.VariantFields[i][fieldIndex] = mir.Field{Name: name, Type: field.Type}
		}
	}
	return lowered
}

func (l *lowerer) prepareDefers(body *parser.BlockStmt) {
	l.deferByNode = make(map[*parser.DeferStmt]*deferredCall)
	l.deferBySpan = make(map[source.Span]*deferredCall)
	var visitExpr func(parser.Expr)
	var visitStmt func(parser.Stmt)
	var visitBlock func(*parser.BlockStmt)
	var visitBlockExpr func(*parser.BlockExpr)
	visitBlock = func(block *parser.BlockStmt) {
		if block == nil {
			return
		}
		for _, statement := range block.Statements {
			visitStmt(statement)
		}
	}
	visitBlockExpr = func(block *parser.BlockExpr) {
		if block == nil {
			return
		}
		for _, statement := range block.Statements {
			visitStmt(statement)
		}
		visitExpr(block.Value)
	}
	visitExpr = func(expr parser.Expr) {
		switch node := expr.(type) {
		case *parser.RangePattern:
			visitExpr(node.Start)
			visitExpr(node.End)
		case *parser.UnaryExpr:
			visitExpr(node.Operand)
		case *parser.BinaryExpr:
			visitExpr(node.Left)
			visitExpr(node.Right)
		case *parser.CallExpr:
			visitExpr(node.Callee)
			for _, argument := range node.Arguments {
				visitExpr(argument)
			}
		case *parser.FieldExpr:
			visitExpr(node.Object)
		case *parser.IndexExpr:
			visitExpr(node.Object)
			visitExpr(node.Index)
		case *parser.SliceExpr:
			visitExpr(node.Object)
			visitExpr(node.Start)
			visitExpr(node.End)
		case *parser.ArrayExpr:
			for _, element := range node.Elements {
				visitExpr(element)
			}
		case *parser.TupleExpr:
			for _, element := range node.Elements {
				visitExpr(element)
			}
		case *parser.StructLiteralExpr:
			for _, field := range node.Fields {
				visitExpr(field.Value)
			}
		case *parser.PropagateExpr:
			visitExpr(node.Value)
		case *parser.CastExpr:
			visitExpr(node.Value)
		case *parser.IfExpr:
			visitExpr(node.Condition)
			visitBlockExpr(node.Then)
			visitBlockExpr(node.Else)
		case *parser.MatchExpr:
			visitExpr(node.Value)
			for _, arm := range node.Arms {
				visitExpr(arm.Guard)
				visitExpr(arm.Value)
			}
		case *parser.BlockExpr:
			visitBlockExpr(node)
		}
	}
	visitStmt = func(statement parser.Stmt) {
		switch node := statement.(type) {
		case *parser.BlockStmt:
			visitBlock(node)
		case *parser.LetStmt:
			visitExpr(node.Value)
		case *parser.ReturnStmt:
			visitExpr(node.Value)
		case *parser.ExprStmt:
			visitExpr(node.Value)
		case *parser.DeferStmt:
			visitExpr(node.Call)
			call, ok := node.Call.(*parser.CallExpr)
			if !ok || l.types == nil {
				return
			}
			callee, ok := call.Callee.(*parser.NameExpr)
			if !ok {
				return
			}
			calleeType := l.types.ExprTypes[callee].Name
			parameters, result, indirect := sema.FunctionTypeParts(calleeType)
			if indirect && l.types.FunctionValues[callee] != "" {
				indirect = false
			}
			target := l.types.CallTargets[call]
			if target == "" {
				target = callee.Name
			}
			if indirect {
				target = ""
			}
			if !indirect {
				function, exists := l.types.Functions[target]
				if !exists {
					l.fail("VX-M012", "cannot prepare deferred function target", node.Span)
					return
				}
				parameters = make([]string, len(function.Parameters))
				for index, parameter := range function.Parameters {
					parameters[index] = parameter.Name
				}
				result = function.Result.Name
			}
			if len(parameters) != len(call.Arguments) || result != "void" {
				l.fail("VX-M012", "cannot prepare deferred call signature", node.Span)
				return
			}
			id := len(l.deferSites)
			payloadType := "__vex_defer_payload_" + hex.EncodeToString([]byte(l.fn.Name)) + "_" + strconv.Itoa(id)
			fields := make([]mir.Field, 0, len(parameters)+1)
			if indirect {
				fields = append(fields, mir.Field{Name: "callee", Type: calleeType})
			}
			for index, parameterType := range parameters {
				fields = append(fields, mir.Field{Name: "arg" + strconv.Itoa(index), Type: parameterType})
			}
			deferred := &deferredCall{id: id, callee: target, indirect: indirect, calleeType: calleeType, payloadType: payloadType, argTypes: append([]string(nil), parameters...)}
			l.fn.DeferSites = append(l.fn.DeferSites, mir.DeferSite{ID: id, PayloadType: payloadType, Callee: target, Indirect: indirect, CalleeType: calleeType, ArgumentTypes: append([]string(nil), parameters...)})
			l.module.Structs = append(l.module.Structs, mir.Struct{Name: payloadType, Fields: fields})
			l.deferSites = append(l.deferSites, deferred)
			l.deferByNode[node] = deferred
			l.deferBySpan[node.Span] = deferred
		case *parser.AssignStmt:
			visitExpr(node.Target)
			visitExpr(node.Value)
		case *parser.IfStmt:
			visitExpr(node.Condition)
			visitBlock(node.Then)
			visitStmt(node.Else)
		case *parser.WhileStmt:
			visitExpr(node.Condition)
			visitBlock(node.Body)
		case *parser.LoopStmt:
			visitBlock(node.Body)
		case *parser.ForRangeStmt:
			visitExpr(node.Start)
			visitExpr(node.End)
			visitBlock(node.Body)
		case *parser.ForEachStmt:
			visitExpr(node.Iterable)
			visitBlock(node.Body)
		case *parser.MatchStmt:
			visitExpr(node.Value)
			for _, arm := range node.Arms {
				visitExpr(arm.Guard)
				visitBlock(arm.Body)
			}
		}
	}
	visitBlock(body)
}

func (l *lowerer) emitDefers() {
	if len(l.deferSites) > 0 {
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpDeferRun, Safepoint: true, Type: "void", Left: -1, Right: -1, Slot: -1})
	}
}

// prepareHIRDefers registers the statically known deferred call shapes in a
// closure before lowering its body. HIR carries the resolved target and
// function type, so this does not need to revisit parser nodes.
func (l *lowerer) prepareHIRDefers(block *hir.BlockStmt) {
	if block == nil || l.types == nil {
		return
	}
	if l.deferBySpan == nil {
		l.deferBySpan = make(map[source.Span]*deferredCall)
	}
	var visitBlock func(*hir.BlockStmt)
	var visitBlockExpr func(*hir.BlockExpr)
	var visitStmt func(hir.Stmt)
	var visitExpr func(hir.Expr)
	visitBlock = func(block *hir.BlockStmt) {
		if block == nil {
			return
		}
		for _, statement := range block.Statements {
			visitStmt(statement)
		}
	}
	visitBlockExpr = func(block *hir.BlockExpr) {
		if block == nil {
			return
		}
		for _, statement := range block.Statements {
			visitStmt(statement)
		}
		visitExpr(block.Value)
	}
	visitExpr = func(expression hir.Expr) {
		switch node := expression.(type) {
		case *hir.InterpolatedStringExpr:
			for _, segment := range node.Segments {
				visitExpr(segment.Value)
			}
		case *hir.UnaryExpr:
			visitExpr(node.Operand)
		case *hir.BorrowFieldExpr:
			visitExpr(node.Operand)
		case *hir.BorrowTemporaryExpr:
			visitExpr(node.Operand)
		case *hir.BinaryExpr:
			visitExpr(node.Left)
			visitExpr(node.Right)
		case *hir.CastExpr:
			visitExpr(node.Value)
		case *hir.MathExpr:
			for _, argument := range node.Arguments {
				visitExpr(argument)
			}
		case *hir.CheckedCastExpr:
			visitExpr(node.Value)
		case *hir.StringLenExpr:
			visitExpr(node.Value)
		case *hir.AggregateExpr:
			for _, element := range node.Elements {
				visitExpr(element)
			}
		case *hir.FieldExpr:
			visitExpr(node.Object)
		case *hir.IndexExpr:
			visitExpr(node.Object)
			visitExpr(node.Index)
		case *hir.SliceExpr:
			visitExpr(node.Object)
			visitExpr(node.Start)
			visitExpr(node.End)
		case *hir.PropagateExpr:
			visitExpr(node.Value)
		case *hir.IfExpr:
			visitExpr(node.Condition)
			visitExpr(node.Then)
			visitExpr(node.Else)
		case *hir.BlockExpr:
			visitBlockExpr(node)
		case *hir.MatchExpr:
			visitExpr(node.Value)
			for _, arm := range node.Arms {
				visitExpr(arm.Pattern.Literal)
				visitExpr(arm.Guard)
				visitExpr(arm.Value)
			}
		case *hir.CallExpr:
			visitExpr(node.Callee)
			visitExpr(node.Receiver)
			for _, argument := range node.Arguments {
				visitExpr(argument)
			}
		case *hir.ClosureExpr:
			// Nested closures prepare their own defer sites in their own function.
		}
	}
	visitStmt = func(statement hir.Stmt) {
		switch node := statement.(type) {
		case *hir.BlockStmt:
			visitBlock(node)
		case *hir.LetStmt:
			visitExpr(node.Value)
		case *hir.ReturnStmt:
			visitExpr(node.Value)
		case *hir.ExprStmt:
			visitExpr(node.Value)
		case *hir.AssignStmt:
			visitExpr(node.Target)
			visitExpr(node.Value)
		case *hir.IfStmt:
			visitExpr(node.Condition)
			visitBlock(node.Then)
			visitStmt(node.Else)
		case *hir.WhileStmt:
			visitExpr(node.Condition)
			visitBlock(node.Body)
		case *hir.LoopStmt:
			visitBlock(node.Body)
		case *hir.ForRangeStmt:
			visitExpr(node.Start)
			visitExpr(node.End)
			visitBlock(node.Body)
		case *hir.ForEachStmt:
			visitExpr(node.Iterable)
			visitBlock(node.Body)
		case *hir.MatchStmt:
			visitExpr(node.Value)
			for _, arm := range node.Arms {
				visitExpr(arm.Pattern.Literal)
				visitExpr(arm.Guard)
				visitBlock(arm.Body)
			}
		case *hir.DeferStmt:
			call := node.Call
			if call == nil || call.HasReceiver {
				l.fail("VX-M012", "cannot prepare deferred HIR call", node.Span)
				return
			}
			calleeType := ""
			var parameters []string
			result := ""
			indirect := false
			target := call.Target
			if target != "" {
				function, exists := l.types.Functions[target]
				if !exists {
					l.fail("VX-M012", "cannot prepare deferred function target", node.Span)
					return
				}
				parameters = make([]string, len(function.Parameters))
				for index, parameter := range function.Parameters {
					parameters[index] = parameter.Name
				}
				result = function.Result.Name
				calleeType = "fn("
				for index, parameter := range parameters {
					if index > 0 {
						calleeType += ", "
					}
					calleeType += parameter
				}
				calleeType += ")->" + result
			} else {
				if call.Callee == nil {
					l.fail("VX-M012", "deferred indirect HIR call has no callee expression", node.Span)
					return
				}
				calleeType = call.Callee.ExprType()
				parameters, result, indirect = sema.FunctionTypeParts(calleeType)
				indirect = true
			}
			if len(parameters) != len(call.Arguments) || result != "void" {
				l.fail("VX-M012", "cannot prepare deferred call signature", node.Span)
				return
			}
			id := len(l.deferSites)
			payloadType := "__vex_defer_payload_" + hex.EncodeToString([]byte(l.fn.Name)) + "_" + strconv.Itoa(id)
			fields := make([]mir.Field, 0, len(parameters)+1)
			if indirect {
				fields = append(fields, mir.Field{Name: "callee", Type: calleeType})
			}
			for index, parameterType := range parameters {
				fields = append(fields, mir.Field{Name: "arg" + strconv.Itoa(index), Type: parameterType})
			}
			deferred := &deferredCall{id: id, callee: target, indirect: indirect, calleeType: calleeType, payloadType: payloadType, argTypes: append([]string(nil), parameters...)}
			l.fn.DeferSites = append(l.fn.DeferSites, mir.DeferSite{ID: id, PayloadType: payloadType, Callee: target, Indirect: indirect, CalleeType: calleeType, ArgumentTypes: append([]string(nil), parameters...)})
			l.module.Structs = append(l.module.Structs, mir.Struct{Name: payloadType, Fields: fields})
			l.deferSites = append(l.deferSites, deferred)
			l.deferBySpan[node.Span] = deferred
			visitExpr(call.Callee)
			for _, argument := range call.Arguments {
				visitExpr(argument)
			}
		}
	}
	visitBlock(block)
}

func (l *lowerer) insertPromotedAllocations() {
	if len(l.fn.Blocks) == 0 {
		return
	}
	block := &l.fn.Blocks[0]
	parameterPrefix := 0
	for parameter := range l.fn.Params {
		if parameterPrefix+1 >= len(block.Instructions) ||
			block.Instructions[parameterPrefix].Op != mir.OpParameter || block.Instructions[parameterPrefix].Slot != parameter ||
			block.Instructions[parameterPrefix+1].Op != mir.OpStore || block.Instructions[parameterPrefix+1].Slot != parameter {
			break
		}
		parameterPrefix += 2
	}
	var parameterAllocations, localAllocations []mir.Instruction
	for slot, local := range l.fn.Locals {
		if !local.Promoted {
			continue
		}
		allocation := mir.Instruction{Dest: -1, Op: mir.OpAllocate, Safepoint: true, Type: local.Type, Slot: slot, Left: -1, Right: -1}
		if slot < len(l.fn.Params) {
			parameterAllocations = append(parameterAllocations, allocation)
		} else {
			localAllocations = append(localAllocations, allocation)
		}
	}
	if len(parameterAllocations)+len(localAllocations) == 0 {
		return
	}
	instructions := make([]mir.Instruction, 0, len(block.Instructions)+len(parameterAllocations)+len(localAllocations))
	instructions = append(instructions, parameterAllocations...)
	instructions = append(instructions, block.Instructions[:parameterPrefix]...)
	instructions = append(instructions, localAllocations...)
	instructions = append(instructions, block.Instructions[parameterPrefix:]...)
	block.Instructions = instructions
}
func (l *lowerer) fail(c, m string, s source.Span) {
	l.diags = append(l.diags, mir.Diagnostic{Code: c, Message: m, Span: s})
}
func (l *lowerer) value() int   { v := l.next; l.next++; return v }
func (l *lowerer) blockID() int { return len(l.fn.Blocks) }
func (l *lowerer) newBlock() int {
	id := l.blockID()
	l.fn.Blocks = append(l.fn.Blocks, mir.Block{ID: id, Terminator: mir.Terminator{Op: mir.TermInvalid, Value: -1, Then: -1, Else: -1}})
	l.current = id
	return id
}
func (l *lowerer) b() *mir.Block { return &l.fn.Blocks[l.current] }
func (l *lowerer) emit(i mir.Instruction) {
	if l.terminated() {
		return
	}
	l.b().Instructions = append(l.b().Instructions, i)
}
func (l *lowerer) term(t mir.Terminator) {
	if l.terminated() {
		return
	}
	l.b().Terminator = t
}
func (l *lowerer) terminated() bool { return l.b().Terminator.Op != mir.TermInvalid }
func (l *lowerer) block(n *parser.BlockStmt) {
	saved := clone(l.names)
	for _, s := range n.Statements {
		if l.terminated() {
			l.fail("VX-M010", "unreachable statement", s.SourceSpan())
			continue
		}
		l.stmt(s)
	}
	l.names = saved
}
func clone(m map[string]int) map[string]int {
	n := map[string]int{}
	for k, v := range m {
		n[k] = v
	}
	return n
}
func (l *lowerer) stmt(s parser.Stmt) {
	if statement, ok := buildHIRStmt(s, l.types); ok {
		l.hirStmt(statement)
		return
	}
	switch n := s.(type) {
	case *parser.BlockStmt:
		l.block(n)
	case *parser.LetStmt:
		typ := n.Type
		v := -1
		if n.Value != nil {
			v = l.expr(n.Value)
			if l.terminated() {
				return
			}
			if typ == "" {
				typ = l.typeOf(n.Value)
			}
		}
		pattern := n.Pattern
		if pattern == nil {
			pattern = &parser.NameExpr{Name: n.Name, Span: n.Span}
		}
		if name, ok := pattern.(*parser.NameExpr); ok {
			slot := len(l.fn.Locals)
			l.fn.Locals = append(l.fn.Locals, mir.Local{Name: name.Name, Type: typ, Mutable: n.Mutable})
			l.names[name.Name] = slot
			if v >= 0 {
				l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: typ, Left: v, Right: -1, Slot: slot})
			}
		} else if tuple, ok := pattern.(*parser.TupleExpr); ok && v >= 0 {
			l.bindLocalTuplePattern(tuple, v, n.Mutable)
		} else if structure, ok := pattern.(*parser.StructLiteralExpr); ok && v >= 0 {
			l.bindLocalStructPattern(structure, v, l.typeOf(structure), n.Mutable)
		} else {
			l.fail("VX-M007", "unsupported local binding pattern", pattern.SourceSpan())
		}
	case *parser.AssignStmt:
		if target, ok := n.Target.(*parser.UnaryExpr); ok && target.Operator == lexer.Star {
			reference := l.expr(target.Operand)
			targetType := l.typeOf(target)
			var value int
			if n.Operator != lexer.Equal {
				old := l.value()
				l.emit(mir.Instruction{Dest: old, Op: mir.OpDeref, Type: targetType, Left: reference, Slot: -1})
				right := l.expr(n.Value)
				value = l.value()
				l.emit(mir.Instruction{Dest: value, Op: mir.OpBinary, Type: targetType, Left: old, Right: right, Text: compoundBase(n.Operator)})
			} else {
				value = l.expr(n.Value)
			}
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpDerefStore, Type: targetType, Left: reference, Right: value, Slot: -1})
			return
		}
		if target, ok := n.Target.(*parser.FieldExpr); ok {
			var pathExprs []*parser.FieldExpr
			owner := parser.Expr(target)
			for {
				field, ok := owner.(*parser.FieldExpr)
				if !ok {
					break
				}
				pathExprs = append(pathExprs, field)
				owner = field.Object
			}
			base, ok := owner.(*parser.NameExpr)
			if !ok {
				l.fail("VX-M003", "field assignment requires a local struct value", target.Span)
				return
			}
			slot, ok := l.names[base.Name]
			if !ok {
				l.fail("VX-M004", "unknown local '"+base.Name+"'", base.Span)
				return
			}
			localType := l.fn.Locals[slot].Type
			boundaryExpr := parser.Expr(base)
			boundaryType := localType
			fieldCount := 0
			for index := len(pathExprs) - 1; index >= 1; index-- {
				prefix := pathExprs[index]
				prefixType := l.typeOf(prefix)
				if strings.HasPrefix(prefixType, "ref mut ") || strings.HasPrefix(prefixType, "ref ") {
					boundaryExpr = prefix
					boundaryType = prefixType
					fieldCount = len(pathExprs) - index
				}
			}
			throughReference := strings.HasPrefix(boundaryType, "ref mut ") || strings.HasPrefix(boundaryType, "ref ")
			structType := boundaryType
			var reference int
			if throughReference {
				structType = strings.TrimPrefix(strings.TrimPrefix(boundaryType, "ref mut "), "ref ")
				reference = l.expr(boundaryExpr)
			}
			activeExprs := pathExprs[:len(pathExprs)-fieldCount]
			path := make([]int, len(activeExprs))
			for index := range activeExprs {
				fieldExpr := activeExprs[len(activeExprs)-1-index]
				fieldIndex, found := l.types.FieldIndices[fieldExpr]
				if !found {
					l.fail("VX-M011", "missing semantic field index", fieldExpr.Span)
					return
				}
				path[index] = fieldIndex
			}
			var fieldValue int
			if n.Operator != lexer.Equal {
				var originalStruct int
				if throughReference {
					originalStruct = l.value()
					l.emit(mir.Instruction{Dest: originalStruct, Op: mir.OpDeref, Type: structType, Left: reference, Slot: -1})
				} else {
					originalStruct = l.value()
					l.emit(mir.Instruction{Dest: originalStruct, Op: mir.OpLoad, Type: structType, Slot: slot})
				}
				oldFieldAggregate := originalStruct
				for index := 0; index < len(path)-1; index++ {
					fieldExpr := activeExprs[len(activeExprs)-1-index]
					child := l.value()
					l.emit(mir.Instruction{Dest: child, Op: mir.OpField, Type: l.typeOf(fieldExpr), Left: oldFieldAggregate, Slot: path[index]})
					oldFieldAggregate = child
				}
				fieldType := l.typeOf(target)
				oldField := l.value()
				l.emit(mir.Instruction{Dest: oldField, Op: mir.OpField, Type: fieldType, Left: oldFieldAggregate, Slot: path[len(path)-1]})
				right := l.expr(n.Value)
				fieldValue = l.value()
				l.emit(mir.Instruction{Dest: fieldValue, Op: mir.OpBinary, Type: fieldType, Left: oldField, Right: right, Text: compoundBase(n.Operator)})
			} else {
				fieldValue = l.expr(n.Value)
			}
			if throughReference && len(path) == 1 {
				l.emit(mir.Instruction{Dest: -1, Op: mir.OpRefFieldStore, Type: structType, Left: reference, Right: fieldValue, Slot: path[0]})
			} else {
				var currentStruct int
				if throughReference {
					currentStruct = l.value()
					l.emit(mir.Instruction{Dest: currentStruct, Op: mir.OpDeref, Type: structType, Left: reference, Slot: -1})
				} else {
					currentStruct = l.value()
					l.emit(mir.Instruction{Dest: currentStruct, Op: mir.OpLoad, Type: structType, Slot: slot})
				}
				storeSlot := slot
				if throughReference {
					storeSlot = len(l.fn.Locals)
					l.fn.Locals = append(l.fn.Locals, mir.Local{Name: "__ref_field_update_" + strconv.Itoa(storeSlot), Type: structType, Mutable: true})
					l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: structType, Slot: storeSlot, Left: currentStruct, Right: -1})
				}
				l.emit(mir.Instruction{Dest: -1, Op: mir.OpFieldStore, Type: structType, Slot: storeSlot, Fields: path, Left: currentStruct, Right: fieldValue})
				if throughReference {
					updated := l.value()
					l.emit(mir.Instruction{Dest: updated, Op: mir.OpLoad, Type: structType, Slot: storeSlot})
					l.emit(mir.Instruction{Dest: -1, Op: mir.OpDerefStore, Type: structType, Left: reference, Right: updated, Slot: -1})
				}
			}
			return
		}
		if target, ok := n.Target.(*parser.IndexExpr); ok {
			if elementType, mutableSlice, isSlice := lowerSliceTypeParts(l.typeOf(target.Object)); isSlice {
				if !mutableSlice {
					l.fail("VX-M011", "indexed assignment requires a mutable slice", n.Span)
					return
				}
				slice := l.expr(target.Object)
				index := l.expr(target.Index)
				var value int
				if n.Operator != lexer.Equal {
					old := l.value()
					l.emit(mir.Instruction{Dest: old, Op: mir.OpIndex, Type: elementType, Left: slice, Right: index})
					right := l.expr(n.Value)
					value = l.value()
					l.emit(mir.Instruction{Dest: value, Op: mir.OpBinary, Type: elementType, Left: old, Right: right, Text: compoundBase(n.Operator)})
				} else {
					checked := l.value()
					l.emit(mir.Instruction{Dest: checked, Op: mir.OpIndex, Type: elementType, Left: slice, Right: index})
					value = l.expr(n.Value)
				}
				l.emit(mir.Instruction{Dest: -1, Op: mir.OpSliceStore, Type: elementType, Slot: -1, Left: slice, Right: index, Args: []int{value}})
				return
			}
			base, ok := target.Object.(*parser.NameExpr)
			if !ok {
				l.fail("VX-M003", "indexed assignment requires a local array", n.Span)
				return
			}
			slot, ok := l.names[base.Name]
			if !ok {
				l.fail("VX-M004", "unknown local '"+base.Name+"'", base.Span)
				return
			}
			arrayType := l.fn.Locals[slot].Type
			if elementType, mutableSlice, isSlice := lowerSliceTypeParts(arrayType); isSlice {
				if !mutableSlice {
					l.fail("VX-M011", "indexed assignment requires a mutable slice", n.Span)
					return
				}
				slice := l.expr(base)
				index := l.expr(target.Index)
				var value int
				if n.Operator != lexer.Equal {
					old := l.value()
					l.emit(mir.Instruction{Dest: old, Op: mir.OpIndex, Type: elementType, Left: slice, Right: index})
					right := l.expr(n.Value)
					value = l.value()
					l.emit(mir.Instruction{Dest: value, Op: mir.OpBinary, Type: elementType, Left: old, Right: right, Text: compoundBase(n.Operator)})
				} else {
					checked := l.value()
					l.emit(mir.Instruction{Dest: checked, Op: mir.OpIndex, Type: elementType, Left: slice, Right: index})
					value = l.expr(n.Value)
				}
				l.emit(mir.Instruction{Dest: -1, Op: mir.OpSliceStore, Type: elementType, Slot: -1, Left: slice, Right: index, Args: []int{value}})
				return
			}
			_, elementType, ok := lowerArrayParts(arrayType)
			if !ok {
				l.fail("VX-M003", "indexed assignment requires an array local", n.Span)
				return
			}
			index := l.expr(target.Index)
			var value int
			if n.Operator != lexer.Equal {
				array := l.value()
				l.emit(mir.Instruction{Dest: array, Op: mir.OpLoad, Type: arrayType, Slot: slot, Left: -1, Right: -1})
				old := l.value()
				l.emit(mir.Instruction{Dest: old, Op: mir.OpIndex, Type: elementType, Left: array, Right: index})
				right := l.expr(n.Value)
				value = l.value()
				l.emit(mir.Instruction{Dest: value, Op: mir.OpBinary, Type: elementType, Left: old, Right: right, Text: compoundBase(n.Operator)})
			} else {
				array := l.value()
				l.emit(mir.Instruction{Dest: array, Op: mir.OpLoad, Type: arrayType, Slot: slot, Left: -1, Right: -1})
				checked := l.value()
				l.emit(mir.Instruction{Dest: checked, Op: mir.OpIndex, Type: elementType, Left: array, Right: index})
				value = l.expr(n.Value)
			}
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpIndexStore, Type: elementType, Slot: slot, Left: index, Right: value})
			return
		}
		name, ok := n.Target.(*parser.NameExpr)
		if !ok {
			l.fail("VX-M003", "unsupported assignment target", n.Span)
			return
		}
		slot, ok := l.names[name.Name]
		if !ok {
			l.fail("VX-M004", "unknown local '"+name.Name+"'", n.Span)
			return
		}
		v := l.expr(n.Value)
		if n.Operator != lexer.Equal {
			old := l.value()
			typ := l.fn.Locals[slot].Type
			l.emit(mir.Instruction{Dest: old, Op: mir.OpLoad, Type: typ, Slot: slot, Left: -1, Right: -1})
			r := l.value()
			l.emit(mir.Instruction{Dest: r, Op: mir.OpBinary, Type: typ, Left: old, Right: v, Text: compoundBase(n.Operator)})
			v = r
		}
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: l.fn.Locals[slot].Type, Left: v, Slot: slot, Right: -1})
	case *parser.ReturnStmt:
		v := -1
		if n.Value != nil {
			v = l.expr(n.Value)
		}
		if l.terminated() {
			return
		}
		l.emitDefers()
		l.term(mir.Terminator{Op: mir.TermReturn, Value: v, Then: -1, Else: -1})
	case *parser.DeferStmt:
		deferred := l.deferByNode[n]
		call, ok := n.Call.(*parser.CallExpr)
		if deferred == nil || !ok {
			l.fail("VX-M012", "defer call was not prepared for lowering", n.Span)
			return
		}
		callee := -1
		if deferred.indirect {
			callee = l.expr(call.Callee)
		}
		arguments := l.lowerCallArguments(call)
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpDeferPush, Safepoint: true, Type: "void", Callee: deferred.callee, Left: callee, Right: -1, Slot: deferred.id, Args: arguments})
	case *parser.ExprStmt:
		l.expr(n.Value)
	case *parser.IfStmt:
		cond := l.expr(n.Condition)
		if l.terminated() {
			return
		}
		pred := l.current
		thenID := l.newBlock()
		elseID := l.newBlock()
		join := l.newBlock()
		l.current = pred
		l.term(mir.Terminator{Op: mir.TermCondBranch, Value: cond, Then: thenID, Else: elseID})
		liveBranch := false
		l.current = thenID
		l.block(n.Then)
		if !l.terminated() {
			l.term(mir.Terminator{Op: mir.TermBranch, Then: join, Else: -1, Value: -1})
			liveBranch = true
		}
		l.current = elseID
		if n.Else != nil {
			l.stmt(n.Else)
		}
		if !l.terminated() {
			l.term(mir.Terminator{Op: mir.TermBranch, Then: join, Else: -1, Value: -1})
			liveBranch = true
		}
		l.current = join
		if !liveBranch {
			l.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
		}
	case *parser.MatchStmt:
		l.matchStatement(n)
	case *parser.WhileStmt:
		pred := l.current
		head := l.newBlock()
		exit := l.newBlock()
		l.current = pred
		l.term(mir.Terminator{Op: mir.TermBranch, Then: head, Else: -1, Value: -1})
		l.current = head
		cond := l.expr(n.Condition)
		if l.terminated() {
			l.current = exit
			l.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
			return
		}
		body := l.newBlock()
		l.current = head
		l.term(mir.Terminator{Op: mir.TermCondBranch, Value: cond, Then: body, Else: exit})
		l.loops = append(l.loops, loopTarget{head: head, exit: exit, continueNeedsPoll: true})
		l.current = body
		l.block(n.Body)
		if !l.terminated() {
			l.loopPoll()
			l.term(mir.Terminator{Op: mir.TermBranch, Then: head, Else: -1, Value: -1})
		}
		l.loops = l.loops[:len(l.loops)-1]
		l.current = exit
	case *parser.LoopStmt:
		pred := l.current
		head := l.newBlock()
		exit := l.newBlock()
		l.current = pred
		l.term(mir.Terminator{Op: mir.TermBranch, Then: head, Else: -1, Value: -1})
		l.loops = append(l.loops, loopTarget{head: head, exit: exit, continueNeedsPoll: true})
		l.current = head
		l.block(n.Body)
		if !l.terminated() {
			l.loopPoll()
			l.term(mir.Terminator{Op: mir.TermBranch, Then: head, Else: -1, Value: -1})
		}
		l.loops = l.loops[:len(l.loops)-1]
		l.current = exit
	case *parser.ForRangeStmt:
		start := l.expr(n.Start)
		if l.terminated() {
			return
		}
		end := l.expr(n.End)
		if l.terminated() {
			return
		}
		typ := l.typeOf(n.Start)
		slot := len(l.fn.Locals)
		l.fn.Locals = append(l.fn.Locals, mir.Local{Name: n.Name, Type: typ})
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: typ, Slot: slot, Left: start, Right: -1})
		savedNames := clone(l.names)
		l.names[n.Name] = slot
		pred := l.current
		head := l.newBlock()
		body := l.newBlock()
		step := l.newBlock()
		exit := l.newBlock()
		l.current = pred
		l.term(mir.Terminator{Op: mir.TermBranch, Then: head, Else: -1, Value: -1})
		l.current = head
		index := l.value()
		l.emit(mir.Instruction{Dest: index, Op: mir.OpLoad, Type: typ, Slot: slot, Left: -1, Right: -1})
		condition := l.value()
		comparison := "<"
		if n.Inclusive {
			comparison = "<="
		}
		l.emit(mir.Instruction{Dest: condition, Op: mir.OpBinary, Type: "bool", Left: index, Right: end, Text: comparison})
		l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: body, Else: exit})
		l.loops = append(l.loops, loopTarget{head: step, exit: exit})
		l.current = body
		l.block(n.Body)
		if !l.terminated() {
			l.term(mir.Terminator{Op: mir.TermBranch, Then: step, Else: -1, Value: -1})
		}
		l.current = step
		if n.Inclusive {
			atEnd := l.value()
			l.emit(mir.Instruction{Dest: atEnd, Op: mir.OpBinary, Type: "bool", Left: index, Right: end, Text: "=="})
			increment := l.newBlock()
			l.current = step
			l.term(mir.Terminator{Op: mir.TermCondBranch, Value: atEnd, Then: exit, Else: increment})
			l.current = increment
		}
		one := l.value()
		l.emit(mir.Instruction{Dest: one, Op: mir.OpConst, Type: typ, Text: "1", Slot: -1, Left: -1, Right: -1})
		next := l.value()
		l.emit(mir.Instruction{Dest: next, Op: mir.OpBinary, Type: typ, Left: index, Right: one, Text: "+"})
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: typ, Slot: slot, Left: next, Right: -1})
		l.loopPoll()
		l.term(mir.Terminator{Op: mir.TermBranch, Then: head, Else: -1, Value: -1})
		l.loops = l.loops[:len(l.loops)-1]
		l.current = exit
		l.names = savedNames
	case *parser.ForEachStmt:
		iterableType := l.typeOf(n.Iterable)
		iterable := l.expr(n.Iterable)
		if l.terminated() {
			return
		}
		length := l.value()
		elementType := ""
		if arrayLength, element, isArray := lowerArrayParts(iterableType); isArray {
			elementType = element
			l.emit(mir.Instruction{Dest: length, Op: mir.OpConst, Type: "i64", Text: strconv.Itoa(arrayLength), Left: -1, Right: -1, Slot: -1})
		} else if element, _, isSlice := lowerSliceTypeParts(iterableType); isSlice {
			elementType = element
			l.emit(mir.Instruction{Dest: length, Op: mir.OpSliceLen, Type: "i64", Left: iterable, Right: -1, Slot: -1})
		} else {
			l.fail("VX-M007", "for-in iteration requires an array or slice", n.Iterable.SourceSpan())
			return
		}
		indexSlot := len(l.fn.Locals)
		l.fn.Locals = append(l.fn.Locals, mir.Local{Name: "$for.index." + strconv.Itoa(indexSlot), Type: "i64", Mutable: true})
		itemSlot := len(l.fn.Locals)
		l.fn.Locals = append(l.fn.Locals, mir.Local{Name: n.Name, Type: elementType})
		zero := l.value()
		l.emit(mir.Instruction{Dest: zero, Op: mir.OpConst, Type: "i64", Text: "0", Slot: -1, Left: -1, Right: -1})
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: "i64", Slot: indexSlot, Left: zero, Right: -1})
		savedNames := clone(l.names)
		l.names[n.Name] = itemSlot
		pred := l.current
		head := l.newBlock()
		body := l.newBlock()
		step := l.newBlock()
		exit := l.newBlock()
		l.current = pred
		l.term(mir.Terminator{Op: mir.TermBranch, Then: head, Else: -1, Value: -1})
		l.current = head
		index := l.value()
		l.emit(mir.Instruction{Dest: index, Op: mir.OpLoad, Type: "i64", Slot: indexSlot, Left: -1, Right: -1})
		condition := l.value()
		l.emit(mir.Instruction{Dest: condition, Op: mir.OpBinary, Type: "bool", Left: index, Right: length, Text: "<"})
		l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: body, Else: exit})
		l.loops = append(l.loops, loopTarget{head: step, exit: exit})
		l.current = body
		item := l.value()
		l.emit(mir.Instruction{Dest: item, Op: mir.OpIndex, Type: elementType, Left: iterable, Right: index})
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: elementType, Slot: itemSlot, Left: item, Right: -1})
		l.block(n.Body)
		if !l.terminated() {
			l.term(mir.Terminator{Op: mir.TermBranch, Then: step, Else: -1, Value: -1})
		}
		l.current = step
		one := l.value()
		l.emit(mir.Instruction{Dest: one, Op: mir.OpConst, Type: "i64", Text: "1", Slot: -1, Left: -1, Right: -1})
		next := l.value()
		l.emit(mir.Instruction{Dest: next, Op: mir.OpBinary, Type: "i64", Left: index, Right: one, Text: "+"})
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: "i64", Slot: indexSlot, Left: next, Right: -1})
		l.loopPoll()
		l.term(mir.Terminator{Op: mir.TermBranch, Then: head, Else: -1, Value: -1})
		l.loops = l.loops[:len(l.loops)-1]
		l.current = exit
		l.names = savedNames
	case *parser.BreakStmt:
		if len(l.loops) == 0 {
			l.fail("VX-M005", "break outside loop", n.Span)
		} else {
			l.term(mir.Terminator{Op: mir.TermBranch, Then: l.loops[len(l.loops)-1].exit, Else: -1, Value: -1})
		}
	case *parser.ContinueStmt:
		if len(l.loops) == 0 {
			l.fail("VX-M006", "continue outside loop", n.Span)
		} else {
			loop := l.loops[len(l.loops)-1]
			if loop.continueNeedsPoll {
				l.loopPoll()
			}
			l.term(mir.Terminator{Op: mir.TermBranch, Then: loop.head, Else: -1, Value: -1})
		}
	default:
		l.fail("VX-M007", "unsupported statement", s.SourceSpan())
	}
}

func (l *lowerer) loopPoll() {
	l.emit(mir.Instruction{Dest: -1, Op: mir.OpPoll, Safepoint: true, Type: "void", Slot: -1, Left: -1, Right: -1})
}

func (l *lowerer) hirMatchStatement(node *hir.MatchStmt) {
	enumValue := l.hirExpr(node.Value)
	if l.terminated() {
		return
	}
	matchValue := enumValue
	if node.PayloadEnum {
		matchValue = l.value()
		l.emit(mir.Instruction{Dest: matchValue, Op: mir.OpEnumTag, Type: "i32", Left: enumValue, Right: -1, Slot: -1})
	}
	check := l.current
	join := l.newBlock()
	groupFailure := make(map[int]int)
	groupLast := make(map[int]bool)
	for index, arm := range node.Arms {
		if arm.Group == 0 {
			continue
		}
		if index == 0 || node.Arms[index-1].Group != arm.Group {
			groupFailure[arm.Group] = l.newBlock()
		}
		if index+1 == len(node.Arms) || node.Arms[index+1].Group != arm.Group {
			groupLast[index] = true
		}
	}
	for armIndex, arm := range node.Arms {
		armBlock := l.newBlock()
		l.current = check
		catchAll := arm.Pattern.Kind == hir.MatchCatchAll || (arm.Pattern.Kind == hir.MatchStruct || arm.Pattern.Kind == hir.MatchTuple) && !arm.Pattern.Refutable
		nextCheck := -1
		if arm.Group != 0 && !groupLast[armIndex] {
			nextCheck = l.newBlock()
		} else if arm.Group != 0 {
			nextCheck = groupFailure[arm.Group]
		} else if !catchAll || arm.Guard != nil {
			nextCheck = l.newBlock()
		}
		l.current = check
		if catchAll {
			l.term(mir.Terminator{Op: mir.TermBranch, Then: armBlock, Else: -1, Value: -1})
		} else {
			var patternValue int
			switch arm.Pattern.Kind {
			case hir.MatchEnumVariant:
				condition := l.hirEnumVariantPatternCondition(arm.Pattern, enumValue)
				l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: armBlock, Else: nextCheck})
				patternValue = -1
			case hir.MatchLiteral:
				patternValue = l.hirExpr(arm.Pattern.Literal)
			case hir.MatchRange:
				condition := l.hirRangePatternCondition(arm.Pattern, matchValue)
				l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: armBlock, Else: nextCheck})
				patternValue = -1
			case hir.MatchStruct:
				condition := l.hirStructPatternCondition(arm.Pattern, enumValue)
				l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: armBlock, Else: nextCheck})
				patternValue = -1
			case hir.MatchTuple:
				condition := l.hirTuplePatternCondition(arm.Pattern, enumValue)
				l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: armBlock, Else: nextCheck})
				patternValue = -1
			default:
				l.fail("VX-M099", "unsupported HIR match statement pattern", arm.Pattern.Span)
				return
			}
			if arm.Pattern.Kind != hir.MatchStruct && arm.Pattern.Kind != hir.MatchTuple && arm.Pattern.Kind != hir.MatchEnumVariant && arm.Pattern.Kind != hir.MatchRange {
				condition := l.value()
				l.emit(mir.Instruction{Dest: condition, Op: mir.OpBinary, Type: "bool", Left: matchValue, Right: patternValue, Text: "=="})
				l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: armBlock, Else: nextCheck})
			}
		}
		l.current = armBlock
		savedNames := clone(l.names)
		if arm.Pattern.Binding != "" {
			slot := len(l.fn.Locals)
			l.fn.Locals = append(l.fn.Locals, mir.Local{Name: arm.Pattern.Binding, Type: node.ValueType})
			l.names[arm.Pattern.Binding] = slot
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: node.ValueType, Left: enumValue, Right: -1, Slot: slot})
		}
		if arm.Pattern.Kind == hir.MatchStruct {
			l.hirBindStructPattern(arm.Pattern, enumValue)
		} else if arm.Pattern.Kind == hir.MatchTuple {
			l.hirBindTuplePattern(arm.Pattern, enumValue)
		} else if arm.Pattern.Kind == hir.MatchEnumVariant && (len(arm.Pattern.Fields) > 0 || len(arm.Pattern.Payload) > 0) {
			l.hirBindEnumVariantPattern(arm.Pattern, enumValue)
		}
		if arm.Guard != nil {
			guard := l.hirExpr(arm.Guard)
			if l.terminated() {
				l.names = savedNames
				check = nextCheck
				continue
			}
			guardBlock := l.current
			body := l.newBlock()
			guardFailure := nextCheck
			if arm.Group != 0 {
				guardFailure = groupFailure[arm.Group]
			}
			l.current = guardBlock
			l.term(mir.Terminator{Op: mir.TermCondBranch, Value: guard, Then: body, Else: guardFailure})
			l.current = body
		}
		l.hirBlock(arm.Body)
		l.names = savedNames
		if !l.terminated() {
			l.term(mir.Terminator{Op: mir.TermBranch, Then: join, Else: -1, Value: -1})
		}
		if catchAll && arm.Guard == nil {
			check = -1
			break
		}
		check = nextCheck
	}
	if check >= 0 {
		l.current = check
		l.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
	}
	l.current = join
	if node.Returns {
		l.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
	}
}

func (l *lowerer) matchStatement(node *parser.MatchStmt) {
	enumValue := l.expr(node.Value)
	if l.terminated() {
		return
	}
	value := enumValue
	payloadEnum := false
	if l.types != nil {
		if enum := l.types.Enums[l.typeOf(node.Value)]; enum != nil {
			for _, variant := range enum.Variants {
				if len(variant.Fields) != 0 {
					payloadEnum = true
					break
				}
			}
		}
	}
	if payloadEnum {
		tag := l.value()
		l.emit(mir.Instruction{Dest: tag, Op: mir.OpEnumTag, Type: "i32", Left: value, Right: -1, Slot: -1})
		value = tag
	}
	check := l.current
	join := l.newBlock()
	groupFailure := make(map[int]int)
	groupLast := make(map[int]bool)
	for index := 0; index < len(node.Arms); {
		if !node.Arms[index].OrGroup {
			index++
			continue
		}
		end := index
		for end+1 < len(node.Arms) && node.Arms[end+1].OrGroup && node.Arms[end+1].Body == node.Arms[index].Body {
			end++
		}
		failure := l.newBlock()
		for alternative := index; alternative <= end; alternative++ {
			groupFailure[alternative] = failure
		}
		groupLast[end] = true
		index = end + 1
	}
	for armIndex, arm := range node.Arms {
		armBlock := l.newBlock()
		l.current = check
		_, namePattern := arm.Pattern.(*parser.NameExpr)
		enumTag, enumVariant := -1, false
		structPattern := false
		var structValuePattern *parser.StructLiteralExpr
		tuplePattern, isTuplePattern := arm.Pattern.(*parser.TupleExpr)
		if l.types != nil {
			enumTag, enumVariant = l.types.EnumTags[arm.Pattern]
			if candidate, ok := arm.Pattern.(*parser.StructLiteralExpr); ok {
				structValuePattern = candidate
				structPattern = l.types.Structs[l.typeOf(arm.Pattern)] != nil
			}
		}
		catchAll := namePattern && !enumVariant || structPattern && l.structPatternIrrefutable(structValuePattern) || isTuplePattern && l.tuplePatternIrrefutable(tuplePattern)
		nextCheck := -1
		if groupLast[armIndex] {
			nextCheck = groupFailure[armIndex]
		} else if _, grouped := groupFailure[armIndex]; grouped || !catchAll || arm.Guard != nil {
			nextCheck = l.newBlock()
		}
		if catchAll && arm.Guard == nil {
			l.term(mir.Terminator{Op: mir.TermBranch, Then: armBlock, Else: -1, Value: -1})
		} else if catchAll {
			l.current = check
			l.term(mir.Terminator{Op: mir.TermBranch, Then: armBlock, Else: -1, Value: -1})
		} else if isTuplePattern {
			l.current = check
			condition := l.tuplePatternCondition(tuplePattern, enumValue)
			l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: armBlock, Else: nextCheck})
		} else if structPattern {
			l.current = check
			condition := l.structPatternCondition(structValuePattern, enumValue, l.typeOf(structValuePattern))
			l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: armBlock, Else: nextCheck})
		} else {
			l.current = check
			pattern := -1
			if payloadEnum {
				tag, ok := l.types.EnumTags[arm.Pattern]
				if !ok {
					l.fail("VX-M011", "missing enum tag for match arm", arm.Pattern.SourceSpan())
				} else {
					pattern = l.value()
					l.emit(mir.Instruction{Dest: pattern, Op: mir.OpConst, Type: "i32", Text: strconv.Itoa(tag)})
				}
			} else {
				if enumVariant {
					pattern = l.value()
					l.emit(mir.Instruction{Dest: pattern, Op: mir.OpEnumConst, Type: l.typeOf(node.Value), Slot: enumTag, Left: -1, Right: -1})
				} else {
					pattern = l.expr(arm.Pattern)
				}
			}
			condition := l.value()
			l.emit(mir.Instruction{Dest: condition, Op: mir.OpBinary, Type: "bool", Left: value, Right: pattern, Text: "=="})
			if payloadPattern, ok := arm.Pattern.(*parser.CallExpr); ok && payloadEnum {
				if payloadCondition := l.enumPayloadPatternCondition(payloadPattern, enumValue, enumTag); payloadCondition >= 0 {
					combined := l.value()
					l.emit(mir.Instruction{Dest: combined, Op: mir.OpBinary, Type: "bool", Left: condition, Right: payloadCondition, Text: "&&"})
					condition = combined
				}
			}
			l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: armBlock, Else: nextCheck})
		}
		l.current = armBlock
		savedNames := clone(l.names)
		if binding, ok := arm.Pattern.(*parser.NameExpr); ok && binding.Name != "_" {
			slot := len(l.fn.Locals)
			l.fn.Locals = append(l.fn.Locals, mir.Local{Name: binding.Name, Type: l.typeOf(node.Value)})
			l.names[binding.Name] = slot
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: l.typeOf(node.Value), Left: enumValue, Right: -1, Slot: slot})
		}
		if pattern, ok := arm.Pattern.(*parser.CallExpr); ok && l.types != nil {
			variantIndex, hasTag := l.types.EnumTags[arm.Pattern]
			enum := l.types.Enums[l.typeOf(node.Value)]
			if hasTag && enum != nil && variantIndex >= 0 && variantIndex < len(enum.Variants) {
				l.bindNestedEnumPattern(pattern, enumValue, l.typeOf(node.Value), variantIndex, false)
			}
		}
		if pattern, ok := arm.Pattern.(*parser.StructLiteralExpr); ok && l.types != nil {
			if variantIndex, hasTag := l.types.EnumTags[arm.Pattern]; hasTag {
				l.bindNamedEnumPattern(pattern, enumValue, variantIndex)
			} else if structPattern {
				l.bindStructPattern(pattern, enumValue)
			}
		}
		if pattern, ok := arm.Pattern.(*parser.TupleExpr); ok {
			l.bindTuplePattern(pattern, enumValue, false)
		}
		if arm.Guard != nil {
			guard := l.expr(arm.Guard)
			if l.terminated() {
				l.names = savedNames
				if catchAll {
					check = -1
					break
				}
				check = nextCheck
				continue
			}
			guardBlock := l.current
			body := l.newBlock()
			guardFailure := nextCheck
			if groupedFailure, ok := groupFailure[armIndex]; ok {
				guardFailure = groupedFailure
			}
			l.current = guardBlock
			l.term(mir.Terminator{Op: mir.TermCondBranch, Value: guard, Then: body, Else: guardFailure})
			l.current = body
		}
		l.block(arm.Body)
		l.names = savedNames
		if !l.terminated() {
			l.term(mir.Terminator{Op: mir.TermBranch, Then: join, Else: -1, Value: -1})
		}
		if catchAll && arm.Guard == nil {
			if groupLast[armIndex] {
				check = groupFailure[armIndex]
			} else {
				check = -1
			}
			break
		}
		check = nextCheck
	}
	if check >= 0 {
		l.current = check
		l.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
	}
	l.current = join
	if l.types != nil && l.types.MatchReturns[node] {
		l.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
	}
}

func (l *lowerer) bindNamedEnumPattern(pattern *parser.StructLiteralExpr, enumValue, tag int) {
	enum := l.types.Enums[l.typeOf(pattern)]
	if enum == nil || tag < 0 || tag >= len(enum.Variants) {
		l.fail("VX-M011", "missing enum layout for named payload pattern", pattern.Span)
		return
	}
	fields := enum.Variants[tag].Fields
	for _, entry := range pattern.Fields {
		name, ok := entry.Value.(*parser.NameExpr)
		if !ok || name.Name == "_" {
			continue
		}
		fieldIndex := -1
		for index, field := range fields {
			if field.Name == entry.Name {
				fieldIndex = index
				break
			}
		}
		if fieldIndex < 0 {
			l.fail("VX-M011", "missing enum payload field index for "+entry.Name, entry.Span)
			continue
		}
		fieldType := fields[fieldIndex].Type
		extracted := l.value()
		l.emit(mir.Instruction{Dest: extracted, Op: mir.OpEnumPayload, Type: fieldType, Left: enumValue, Right: fieldIndex, Slot: tag})
		slot := len(l.fn.Locals)
		l.fn.Locals = append(l.fn.Locals, mir.Local{Name: name.Name, Type: fieldType})
		l.names[name.Name] = slot
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: fieldType, Left: extracted, Right: -1, Slot: slot})
	}
}

func (l *lowerer) enumPayloadPatternCondition(pattern *parser.CallExpr, enumValue, tag int) int {
	if l.types == nil || tag < 0 {
		return -1
	}
	enum := l.types.Enums[l.typeOf(pattern)]
	if enum == nil || tag >= len(enum.Variants) {
		return -1
	}
	fields := enum.Variants[tag].Fields
	var result int = -1
	for fieldIndex, entry := range pattern.Arguments {
		if fieldIndex >= len(fields) {
			continue
		}
		payload := l.value()
		l.emit(mir.Instruction{Dest: payload, Op: mir.OpEnumPayload, Type: fields[fieldIndex].Type, Left: enumValue, Right: fieldIndex, Slot: tag})
		comparison := l.nestedEnumPatternCondition(entry, payload, fields[fieldIndex].Type)
		if comparison < 0 {
			continue
		}
		if result < 0 {
			result = comparison
		} else {
			combined := l.value()
			l.emit(mir.Instruction{Dest: combined, Op: mir.OpBinary, Type: "bool", Left: result, Right: comparison, Text: "&&"})
			result = combined
		}
	}
	return result
}

func (l *lowerer) nestedEnumPatternCondition(pattern parser.Expr, value int, typ string) int {
	if l.types == nil {
		return -1
	}
	if alternative, ok := pattern.(*parser.BinaryExpr); ok && alternative.Operator == lexer.Pipe {
		left := l.nestedEnumPatternCondition(alternative.Left, value, typ)
		right := l.nestedEnumPatternCondition(alternative.Right, value, typ)
		if left < 0 || right < 0 {
			return -1
		}
		combined := l.value()
		l.emit(mir.Instruction{Dest: combined, Op: mir.OpBinary, Type: "bool", Left: left, Right: right, Text: "||"})
		return combined
	}
	if tag, isVariant := l.types.EnumTags[pattern]; isVariant {
		enum := l.types.Enums[typ]
		if enum == nil || tag < 0 || tag >= len(enum.Variants) {
			return -1
		}
		constant := l.value()
		compareValue := value
		hasPayload := false
		for _, variant := range enum.Variants {
			if len(variant.Fields) != 0 {
				hasPayload = true
				break
			}
		}
		if hasPayload {
			compareValue = l.value()
			l.emit(mir.Instruction{Dest: compareValue, Op: mir.OpEnumTag, Type: "i32", Left: value, Slot: -1, Right: -1})
			l.emit(mir.Instruction{Dest: constant, Op: mir.OpConst, Type: "i32", Text: strconv.Itoa(tag)})
		} else {
			l.emit(mir.Instruction{Dest: constant, Op: mir.OpEnumConst, Type: typ, Slot: tag, Left: -1, Right: -1})
		}
		condition := l.value()
		l.emit(mir.Instruction{Dest: condition, Op: mir.OpBinary, Type: "bool", Left: compareValue, Right: constant, Text: "=="})
		if call, ok := pattern.(*parser.CallExpr); ok {
			for index, child := range call.Arguments {
				if index >= len(enum.Variants[tag].Fields) {
					continue
				}
				field := enum.Variants[tag].Fields[index]
				payload := l.value()
				l.emit(mir.Instruction{Dest: payload, Op: mir.OpEnumPayload, Type: field.Type, Left: value, Right: index, Slot: tag})
				childCondition := l.nestedEnumPatternCondition(child, payload, field.Type)
				if childCondition >= 0 {
					combined := l.value()
					l.emit(mir.Instruction{Dest: combined, Op: mir.OpBinary, Type: "bool", Left: condition, Right: childCondition, Text: "&&"})
					condition = combined
				}
			}
		}
		return condition
	}
	if tuple, ok := pattern.(*parser.TupleExpr); ok {
		parts, valid := mir.TupleTypeParts(typ)
		if !valid {
			return -1
		}
		var result int = -1
		for index, child := range tuple.Elements {
			if index >= len(parts) {
				continue
			}
			field := l.value()
			l.emit(mir.Instruction{Dest: field, Op: mir.OpField, Type: parts[index], Left: value, Slot: index})
			childCondition := l.nestedEnumPatternCondition(child, field, parts[index])
			if childCondition >= 0 {
				if result < 0 {
					result = childCondition
				} else {
					combined := l.value()
					l.emit(mir.Instruction{Dest: combined, Op: mir.OpBinary, Type: "bool", Left: result, Right: childCondition, Text: "&&"})
					result = combined
				}
			}
		}
		return result
	}
	if tuplePatternLiteral(pattern) {
		literal := l.expr(pattern)
		comparison := l.value()
		l.emit(mir.Instruction{Dest: comparison, Op: mir.OpBinary, Type: "bool", Left: value, Right: literal, Text: "=="})
		return comparison
	}
	return -1
}

func (l *lowerer) bindStructPattern(pattern *parser.StructLiteralExpr, value int) {
	l.bindNestedStructPattern(pattern, value, l.typeOf(pattern))
}

func (l *lowerer) structPatternIrrefutable(pattern *parser.StructLiteralExpr) bool {
	if pattern == nil {
		return false
	}
	for _, field := range pattern.Fields {
		switch value := field.Value.(type) {
		case *parser.NameExpr:
			continue
		case *parser.StructLiteralExpr:
			if l.structPatternIrrefutable(value) {
				continue
			}
		}
		return false
	}
	return true
}

func (l *lowerer) structPatternCondition(pattern *parser.StructLiteralExpr, value int, typ string) int {
	structure := l.types.Structs[typ]
	if structure == nil {
		return -1
	}
	var result int = -1
	for _, entry := range pattern.Fields {
		fieldIndex := -1
		for index, field := range structure.Fields {
			if field.Name == entry.Name {
				fieldIndex = index
				break
			}
		}
		if fieldIndex < 0 {
			continue
		}
		fieldType := structure.Fields[fieldIndex].Type
		extracted := l.value()
		l.emit(mir.Instruction{Dest: extracted, Op: mir.OpField, Type: fieldType, Left: value, Slot: fieldIndex})
		var condition int = -1
		if tuplePatternLiteral(entry.Value) {
			literal := l.expr(entry.Value)
			condition = l.value()
			l.emit(mir.Instruction{Dest: condition, Op: mir.OpBinary, Type: "bool", Left: extracted, Right: literal, Text: "=="})
		} else if nested, ok := entry.Value.(*parser.StructLiteralExpr); ok && l.types.Structs[fieldType] != nil {
			condition = l.structPatternCondition(nested, extracted, fieldType)
		}
		if condition >= 0 {
			if result < 0 {
				result = condition
			} else {
				combined := l.value()
				l.emit(mir.Instruction{Dest: combined, Op: mir.OpBinary, Type: "bool", Left: result, Right: condition, Text: "&&"})
				result = combined
			}
		}
	}
	return result
}

func (l *lowerer) bindTuplePattern(pattern *parser.TupleExpr, value int, mutable bool) {
	var bind func(*parser.TupleExpr, int)
	bind = func(tuple *parser.TupleExpr, aggregate int) {
		for index, element := range tuple.Elements {
			fieldType := l.typeOf(element)
			extracted := l.value()
			l.emit(mir.Instruction{Dest: extracted, Op: mir.OpField, Type: fieldType, Left: aggregate, Slot: index})
			if nested, ok := element.(*parser.TupleExpr); ok {
				bind(nested, extracted)
				continue
			}
			if l.types != nil {
				if variant, isVariant := l.types.EnumTags[element]; isVariant {
					if pattern, isPayloadPattern := element.(*parser.CallExpr); isPayloadPattern {
						l.bindNestedEnumPattern(pattern, extracted, fieldType, variant, mutable)
					}
					if pattern, ok := element.(*parser.StructLiteralExpr); ok {
						l.bindNamedEnumPattern(pattern, extracted, variant)
					}
					continue
				}
				if pattern, ok := element.(*parser.StructLiteralExpr); ok && l.types.Structs[fieldType] != nil {
					l.bindNestedStructPattern(pattern, extracted, fieldType)
					continue
				}
			}
			name, ok := element.(*parser.NameExpr)
			if !ok || name.Name == "_" {
				continue
			}
			slot := len(l.fn.Locals)
			l.fn.Locals = append(l.fn.Locals, mir.Local{Name: name.Name, Type: fieldType, Mutable: mutable})
			l.names[name.Name] = slot
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: fieldType, Left: extracted, Right: -1, Slot: slot})
		}
	}
	bind(pattern, value)
}

func (l *lowerer) bindNestedEnumPattern(pattern *parser.CallExpr, value int, typ string, tag int, mutable bool) {
	enum := l.types.Enums[typ]
	if enum == nil || tag < 0 || tag >= len(enum.Variants) {
		return
	}
	for index, child := range pattern.Arguments {
		if index >= len(enum.Variants[tag].Fields) {
			continue
		}
		fieldType := enum.Variants[tag].Fields[index].Type
		fieldValue := l.value()
		l.emit(mir.Instruction{Dest: fieldValue, Op: mir.OpEnumPayload, Type: fieldType, Left: value, Right: index, Slot: tag})
		if nested, isConstructor := child.(*parser.CallExpr); isConstructor {
			if nestedTag, ok := l.types.EnumTags[child]; ok {
				l.bindNestedEnumPattern(nested, fieldValue, fieldType, nestedTag, mutable)
			}
			continue
		}
		name, isName := child.(*parser.NameExpr)
		if !isName || name.Name == "_" {
			continue
		}
		if _, isVariant := l.types.EnumTags[child]; isVariant {
			continue
		}
		slot := len(l.fn.Locals)
		l.fn.Locals = append(l.fn.Locals, mir.Local{Name: name.Name, Type: fieldType, Mutable: mutable})
		l.names[name.Name] = slot
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: fieldType, Left: fieldValue, Right: -1, Slot: slot})
	}
}

func (l *lowerer) tuplePatternIrrefutable(pattern *parser.TupleExpr) bool {
	for _, item := range pattern.Elements {
		switch node := item.(type) {
		case *parser.NameExpr:
		case *parser.TupleExpr:
			if !l.tuplePatternIrrefutable(node) {
				return false
			}
		case *parser.StructLiteralExpr:
			if l.types == nil || l.types.Structs[node.Type] == nil {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func tuplePatternLiteral(expr parser.Expr) bool {
	switch node := expr.(type) {
	case *parser.LiteralExpr:
		return node.Kind == lexer.Integer || node.Kind == lexer.Float || node.Kind == lexer.String || node.Kind == lexer.RawString || node.Kind == lexer.Character || node.Kind == lexer.True || node.Kind == lexer.False
	case *parser.UnaryExpr:
		return (node.Operator == lexer.Minus || node.Operator == lexer.Plus) && tuplePatternLiteral(node.Operand)
	default:
		return false
	}
}

func (l *lowerer) tuplePatternCondition(pattern *parser.TupleExpr, aggregate int) int {
	conditions := []int{}
	var walk func(*parser.TupleExpr, int)
	walk = func(tuple *parser.TupleExpr, value int) {
		parts, hasTupleParts := mir.TupleTypeParts(l.typeOf(tuple))
		for index, element := range tuple.Elements {
			typ := l.typeOf(element)
			if typ == "" && hasTupleParts && index < len(parts) {
				typ = parts[index]
			}
			field := l.value()
			l.emit(mir.Instruction{Dest: field, Op: mir.OpField, Type: typ, Left: value, Slot: index})
			if nested, ok := element.(*parser.TupleExpr); ok {
				walk(nested, field)
				continue
			}
			if l.types != nil {
				if tag, isVariant := l.types.EnumTags[element]; isVariant {
					constant := l.value()
					enum := l.types.Enums[typ]
					payload := false
					if enum != nil {
						for _, variant := range enum.Variants {
							if len(variant.Fields) != 0 {
								payload = true
								break
							}
						}
					}
					compareValue := field
					if payload {
						compareValue = l.value()
						l.emit(mir.Instruction{Dest: compareValue, Op: mir.OpEnumTag, Type: "i32", Left: field, Slot: -1, Right: -1})
						l.emit(mir.Instruction{Dest: constant, Op: mir.OpConst, Type: "i32", Text: strconv.Itoa(tag)})
					} else {
						l.emit(mir.Instruction{Dest: constant, Op: mir.OpEnumConst, Type: typ, Slot: tag, Left: -1, Right: -1})
					}
					comparison := l.value()
					l.emit(mir.Instruction{Dest: comparison, Op: mir.OpBinary, Type: "bool", Left: compareValue, Right: constant, Text: "=="})
					conditions = append(conditions, comparison)
					if call, payloadPattern := element.(*parser.CallExpr); payloadPattern && enum != nil && tag >= 0 && tag < len(enum.Variants) {
						fields := enum.Variants[tag].Fields
						for fieldIndex, fieldPattern := range call.Arguments {
							if fieldIndex >= len(fields) {
								continue
							}
							payload := l.value()
							l.emit(mir.Instruction{Dest: payload, Op: mir.OpEnumPayload, Type: fields[fieldIndex].Type, Left: field, Right: fieldIndex, Slot: tag})
							if fieldComparison := l.nestedEnumPatternCondition(fieldPattern, payload, fields[fieldIndex].Type); fieldComparison >= 0 {
								conditions = append(conditions, fieldComparison)
							}
						}
					}
					continue
				}
			}
			if alternative, isOrPattern := element.(*parser.BinaryExpr); isOrPattern && alternative.Operator == lexer.Pipe {
				if condition := l.nestedEnumPatternCondition(alternative, field, typ); condition >= 0 {
					conditions = append(conditions, condition)
				}
				continue
			}
			if !tuplePatternLiteral(element) {
				continue
			}
			constant := l.expr(element)
			comparison := l.value()
			l.emit(mir.Instruction{Dest: comparison, Op: mir.OpBinary, Type: "bool", Left: field, Right: constant, Text: "=="})
			conditions = append(conditions, comparison)
		}
	}
	walk(pattern, aggregate)
	if len(conditions) == 0 {
		return -1
	}
	result := conditions[0]
	for _, condition := range conditions[1:] {
		combined := l.value()
		l.emit(mir.Instruction{Dest: combined, Op: mir.OpBinary, Type: "bool", Left: result, Right: condition, Text: "&&"})
		result = combined
	}
	return result
}

func (l *lowerer) bindNestedStructPattern(pattern *parser.StructLiteralExpr, value int, typ string) {
	structure := l.types.Structs[typ]
	if structure == nil {
		l.fail("VX-M011", "missing struct layout for match pattern", pattern.Span)
		return
	}
	for _, entry := range pattern.Fields {
		if name, isName := entry.Value.(*parser.NameExpr); isName && name.Name == "_" {
			continue
		}
		fieldIndex := -1
		for index, field := range structure.Fields {
			if field.Name == entry.Name {
				fieldIndex = index
				break
			}
		}
		if fieldIndex < 0 {
			l.fail("VX-M011", "missing struct field index for "+entry.Name, entry.Span)
			continue
		}
		fieldType := structure.Fields[fieldIndex].Type
		extracted := l.value()
		l.emit(mir.Instruction{Dest: extracted, Op: mir.OpField, Type: fieldType, Left: value, Slot: fieldIndex})
		if nested, isNested := entry.Value.(*parser.StructLiteralExpr); isNested {
			l.bindNestedStructPattern(nested, extracted, fieldType)
			continue
		}
		name, isName := entry.Value.(*parser.NameExpr)
		if !isName {
			continue
		}
		slot := len(l.fn.Locals)
		l.fn.Locals = append(l.fn.Locals, mir.Local{Name: name.Name, Type: fieldType})
		l.names[name.Name] = slot
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: fieldType, Left: extracted, Right: -1, Slot: slot})
	}
}

func (l *lowerer) bindLocalStructPattern(pattern *parser.StructLiteralExpr, value int, typ string, mutable bool) {
	structure := l.types.Structs[typ]
	if structure == nil {
		l.fail("VX-M011", "missing struct layout for local binding pattern", pattern.Span)
		return
	}
	for _, entry := range pattern.Fields {
		fieldIndex := -1
		for index, field := range structure.Fields {
			if field.Name == entry.Name {
				fieldIndex = index
				break
			}
		}
		if fieldIndex < 0 {
			l.fail("VX-M011", "missing struct field index for "+entry.Name, entry.Span)
			continue
		}
		fieldType := structure.Fields[fieldIndex].Type
		switch child := entry.Value.(type) {
		case *parser.NameExpr:
			if child.Name == "_" {
				continue
			}
			extracted := l.value()
			l.emit(mir.Instruction{Dest: extracted, Op: mir.OpField, Type: fieldType, Left: value, Slot: fieldIndex})
			slot := len(l.fn.Locals)
			l.fn.Locals = append(l.fn.Locals, mir.Local{Name: child.Name, Type: fieldType, Mutable: mutable})
			l.names[child.Name] = slot
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: fieldType, Left: extracted, Right: -1, Slot: slot})
		case *parser.StructLiteralExpr:
			extracted := l.value()
			l.emit(mir.Instruction{Dest: extracted, Op: mir.OpField, Type: fieldType, Left: value, Slot: fieldIndex})
			l.bindLocalStructPattern(child, extracted, fieldType, mutable)
		case *parser.TupleExpr:
			extracted := l.value()
			l.emit(mir.Instruction{Dest: extracted, Op: mir.OpField, Type: fieldType, Left: value, Slot: fieldIndex})
			l.bindLocalTuplePattern(child, extracted, mutable)
		default:
			l.fail("VX-M011", "unsupported child in irrefutable struct binding pattern", entry.Span)
		}
	}
}

func (l *lowerer) bindLocalTuplePattern(pattern *parser.TupleExpr, value int, mutable bool) {
	for index, child := range pattern.Elements {
		childType := l.typeOf(child)
		if name, isName := child.(*parser.NameExpr); isName && name.Name == "_" {
			continue
		}
		extracted := l.value()
		l.emit(mir.Instruction{Dest: extracted, Op: mir.OpField, Type: childType, Left: value, Slot: index})
		switch nested := child.(type) {
		case *parser.NameExpr:
			slot := len(l.fn.Locals)
			l.fn.Locals = append(l.fn.Locals, mir.Local{Name: nested.Name, Type: childType, Mutable: mutable})
			l.names[nested.Name] = slot
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: childType, Left: extracted, Right: -1, Slot: slot})
		case *parser.TupleExpr:
			l.bindLocalTuplePattern(nested, extracted, mutable)
		case *parser.StructLiteralExpr:
			l.bindLocalStructPattern(nested, extracted, childType, mutable)
		default:
			l.fail("VX-M011", "unsupported child in irrefutable tuple binding pattern", child.SourceSpan())
		}
	}
}

func compoundBase(k lexer.Kind) string {
	switch k {
	case lexer.PlusEqual:
		return "+"
	case lexer.MinusEqual:
		return "-"
	case lexer.StarEqual:
		return "*"
	case lexer.SlashEqual:
		return "/"
	case lexer.PercentEqual:
		return "%"
	case lexer.AmpersandEqual:
		return "&"
	case lexer.PipeEqual:
		return "|"
	case lexer.CaretEqual:
		return "^"
	case lexer.ShiftLeftEqual:
		return "<<"
	case lexer.ShiftRightEqual:
		return ">>"
	}
	return "?"
}
func (l *lowerer) typeOf(e parser.Expr) string {
	if l.types != nil {
		if t, ok := l.types.ExprTypes[e]; ok {
			return t.Name
		}
	}
	return ""
}

func (l *lowerer) interpolatedString(expression *parser.InterpolatedStringExpr) int {
	var parts []int
	for _, segment := range expression.Segments {
		if segment.Value == nil {
			if segment.Text == "" {
				continue
			}
			value := l.value()
			l.emit(mir.Instruction{Dest: value, Op: mir.OpStringConst, Type: "str", Text: segment.Text, Left: -1, Right: -1, Slot: -1})
			parts = append(parts, value)
			continue
		}
		value := l.expr(segment.Value)
		sourceType := l.typeOf(segment.Value)
		if sourceType == "str" {
			parts = append(parts, value)
			continue
		}
		if l.types != nil && l.types.DisplayTargets[segment.Value] != "" {
			target := l.types.DisplayTargets[segment.Value]
			slot := len(l.fn.Locals)
			l.fn.Locals = append(l.fn.Locals, mir.Local{Name: "$display.receiver." + strconv.Itoa(slot), Type: sourceType, Promoted: true})
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: sourceType, Slot: slot, Left: value, Right: -1})
			receiver := l.value()
			l.emit(mir.Instruction{Dest: receiver, Op: mir.OpAddress, Type: "ref " + sourceType, Slot: slot, Left: -1, Right: -1})
			formatted := l.value()
			l.emit(mir.Instruction{Dest: formatted, Op: mir.OpCall, Safepoint: true, Type: "str", Callee: target, Args: []int{receiver}, Left: -1, Right: -1, Slot: -1})
			parts = append(parts, formatted)
			continue
		}
		formatted := l.value()
		l.emit(mir.Instruction{Dest: formatted, Op: mir.OpFormatString, Type: "str", Text: sourceType, Left: value, Right: -1, Slot: -1, Safepoint: true})
		parts = append(parts, formatted)
	}
	if len(parts) == 0 {
		value := l.value()
		l.emit(mir.Instruction{Dest: value, Op: mir.OpStringConst, Type: "str", Text: "", Left: -1, Right: -1, Slot: -1})
		return value
	}
	result := parts[0]
	for _, part := range parts[1:] {
		combined := l.value()
		l.emit(mir.Instruction{Dest: combined, Op: mir.OpStringConcat, Type: "str", Left: -1, Right: -1, Slot: -1, Args: []int{result, part}, Safepoint: true})
		result = combined
	}
	return result
}

func (l *lowerer) hirInterpolatedString(expression *hir.InterpolatedStringExpr) int {
	var parts []int
	for _, segment := range expression.Segments {
		if segment.Value == nil {
			if segment.Text == "" {
				continue
			}
			value := l.value()
			l.emit(mir.Instruction{Dest: value, Op: mir.OpStringConst, Type: "str", Text: segment.Text, Left: -1, Right: -1, Slot: -1})
			parts = append(parts, value)
			continue
		}
		value := l.hirExpr(segment.Value)
		if l.terminated() {
			return -1
		}
		if segment.Value.ExprType() == "str" {
			parts = append(parts, value)
			continue
		}
		if segment.DisplayTarget != "" {
			sourceType := segment.Value.ExprType()
			slot := len(l.fn.Locals)
			l.fn.Locals = append(l.fn.Locals, mir.Local{Name: "$display.receiver." + strconv.Itoa(slot), Type: sourceType, Promoted: true})
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: sourceType, Slot: slot, Left: value, Right: -1})
			receiver := l.value()
			l.emit(mir.Instruction{Dest: receiver, Op: mir.OpAddress, Type: "ref " + sourceType, Slot: slot, Left: -1, Right: -1})
			formatted := l.value()
			l.emit(mir.Instruction{Dest: formatted, Op: mir.OpCall, Safepoint: true, Type: "str", Callee: segment.DisplayTarget, Args: []int{receiver}, Left: -1, Right: -1, Slot: -1})
			parts = append(parts, formatted)
			continue
		}
		formatted := l.value()
		l.emit(mir.Instruction{Dest: formatted, Op: mir.OpFormatString, Type: "str", Text: segment.Value.ExprType(), Left: value, Right: -1, Slot: -1, Safepoint: true})
		parts = append(parts, formatted)
	}
	if len(parts) == 0 {
		value := l.value()
		l.emit(mir.Instruction{Dest: value, Op: mir.OpStringConst, Type: "str", Text: "", Left: -1, Right: -1, Slot: -1})
		return value
	}
	result := parts[0]
	for _, part := range parts[1:] {
		combined := l.value()
		l.emit(mir.Instruction{Dest: combined, Op: mir.OpStringConcat, Type: "str", Left: -1, Right: -1, Slot: -1, Args: []int{result, part}, Safepoint: true})
		result = combined
	}
	return result
}

func (l *lowerer) addressableField(expr parser.Expr, mutable bool) (reference, owner int) {
	switch node := expr.(type) {
	case *parser.NameExpr:
		slot, exists := l.names[node.Name]
		if !exists || slot < 0 || slot >= len(l.fn.Locals) {
			l.fail("VX-M004", "unknown local '"+node.Name+"'", node.Span)
			return -1, -1
		}
		localType := l.fn.Locals[slot].Type
		if strings.HasPrefix(localType, "ref mut ") || strings.HasPrefix(localType, "ref ") {
			value := l.expr(node)
			return value, value
		}
		l.fn.Locals[slot].Promoted = true
		referenceType := "ref "
		if mutable {
			referenceType = "ref mut "
		}
		value := l.value()
		l.emit(mir.Instruction{Dest: value, Op: mir.OpAddress, Type: referenceType + localType, Slot: slot, Left: -1, Right: -1})
		return value, value
	case *parser.FieldExpr:
		objectType := l.typeOf(node.Object)
		parentType := objectType
		var parentReference int
		var rootOwner int
		if strings.HasPrefix(objectType, "ref mut ") || strings.HasPrefix(objectType, "ref ") {
			parentReference = l.expr(node.Object)
			rootOwner = parentReference
			parentType = strings.TrimPrefix(strings.TrimPrefix(objectType, "ref mut "), "ref ")
		} else {
			parentReference, rootOwner = l.addressableField(node.Object, mutable)
			if parentReference < 0 {
				return -1, -1
			}
		}
		fieldIndex, exists := l.types.FieldIndices[node]
		if !exists {
			l.fail("VX-M011", "missing semantic field index", node.Span)
			return -1, -1
		}
		referenceType := "ref "
		if mutable {
			referenceType = "ref mut "
		}
		value := l.value()
		l.emit(mir.Instruction{Dest: value, Op: mir.OpFieldAddress, Type: referenceType + l.typeOf(node), Text: parentType, Slot: fieldIndex, Left: parentReference, Right: -1})
		return value, rootOwner
	case *parser.UnaryExpr:
		if node.Operator == lexer.Star {
			value := l.expr(node.Operand)
			return value, value
		}
		l.fail("VX-M008", "field receiver is not addressable", expr.SourceSpan())
		return -1, -1
	default:
		l.fail("VX-M008", "field receiver is not addressable", expr.SourceSpan())
		return -1, -1
	}
}

func (l *lowerer) expr(e parser.Expr) int {
	if e == nil || l.terminated() {
		return -1
	}
	if expression, ok := buildHIRExpr(e, l.types); ok {
		return l.hirExpr(expression)
	}
	typ := l.typeOf(e)
	switch n := e.(type) {
	case *parser.InterpolatedStringExpr:
		return l.interpolatedString(n)
	case *parser.LiteralExpr:
		v := l.value()
		l.emit(mir.Instruction{Dest: v, Op: mir.OpConst, Type: typ, Left: -1, Right: -1, Slot: -1, Text: n.Text})
		return v
	case *parser.NameExpr:
		if l.types != nil {
			if symbol := l.types.FunctionValues[n]; symbol != "" {
				v := l.value()
				l.emit(mir.Instruction{Dest: v, Op: mir.OpFunctionRef, Type: typ, Text: symbol, Left: -1, Right: -1, Slot: -1})
				return v
			}
			if tag, ok := l.types.EnumTags[n]; ok {
				v := l.value()
				l.emit(mir.Instruction{Dest: v, Op: mir.OpEnumConst, Type: typ, Slot: tag, Left: -1, Right: -1})
				return v
			}
		}
		slot, ok := l.names[n.Name]
		if !ok {
			if constant := l.constants[n.Name]; constant != nil {
				return l.expr(constant.Value)
			}
			l.fail("VX-M004", "unknown local '"+n.Name+"'", n.Span)
			return -1
		}
		v := l.value()
		l.emit(mir.Instruction{Dest: v, Op: mir.OpLoad, Type: l.fn.Locals[slot].Type, Slot: slot, Left: -1, Right: -1})
		return v
	case *parser.UnitExpr:
		return -1
	case *parser.UnaryExpr:
		if n.Operator == lexer.Ampersand {
			if l.types != nil && l.types.BorrowedFields[n] {
				reference, owner := l.addressableField(n.Operand, n.Mutable)
				if reference >= 0 && owner >= 0 {
					l.fieldOwners[reference] = owner
				}
				return reference
			}
			if l.types != nil && l.types.BorrowedTemporaries[n] {
				value := l.expr(n.Operand)
				slot := len(l.fn.Locals)
				l.fn.Locals = append(l.fn.Locals, mir.Local{Name: "__method_receiver_" + strconv.Itoa(slot), Type: l.typeOf(n.Operand), Mutable: n.Mutable, Promoted: true})
				l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: l.typeOf(n.Operand), Slot: slot, Left: value, Right: -1})
				address := l.value()
				l.emit(mir.Instruction{Dest: address, Op: mir.OpAddress, Type: typ, Slot: slot, Left: -1, Right: -1})
				return address
			}
			name, ok := n.Operand.(*parser.NameExpr)
			if !ok {
				l.fail("VX-M008", "reference operator requires a local binding", n.Span)
				return -1
			}
			slot, ok := l.names[name.Name]
			if !ok || slot < 0 || slot >= len(l.fn.Locals) {
				l.fail("VX-M004", "cannot take a reference to non-local binding '"+name.Name+"'", n.Span)
				return -1
			}
			l.fn.Locals[slot].Promoted = true
			v := l.value()
			l.emit(mir.Instruction{Dest: v, Op: mir.OpAddress, Type: typ, Slot: slot, Left: -1, Right: -1})
			return v
		}
		if n.Operator == lexer.Star {
			a := l.expr(n.Operand)
			v := l.value()
			l.emit(mir.Instruction{Dest: v, Op: mir.OpDeref, Type: typ, Left: a, Slot: -1, Right: -1})
			return v
		}
		if n.Operator == lexer.Minus && signedType(typ) {
			if literal, ok := n.Operand.(*parser.LiteralExpr); ok && literal.Kind == lexer.Integer {
				if text, valid := negatedInteger(literal.Text); valid {
					v := l.value()
					l.emit(mir.Instruction{Dest: v, Op: mir.OpConst, Type: typ, Left: -1, Right: -1, Slot: -1, Text: text})
					return v
				}
			}
		}
		a := l.expr(n.Operand)
		if l.terminated() {
			return -1
		}
		v := l.value()
		l.emit(mir.Instruction{Dest: v, Op: mir.OpUnary, Type: typ, Left: a, Right: -1, Text: n.Operator.String()})
		return v
	case *parser.BinaryExpr:
		if n.Operator == lexer.AndAnd || n.Operator == lexer.OrOr {
			return l.shortCircuit(n.Operator, typ, func() int { return l.expr(n.Left) }, func() int { return l.expr(n.Right) })
		}
		a := l.expr(n.Left)
		if l.terminated() {
			return -1
		}
		b := l.expr(n.Right)
		if l.terminated() {
			return -1
		}
		v := l.value()
		l.emit(mir.Instruction{Dest: v, Op: mir.OpBinary, Type: typ, Left: a, Right: b, Text: n.Operator.String()})
		return v
	case *parser.CastExpr:
		a := l.expr(n.Value)
		if l.terminated() {
			return -1
		}
		v := l.value()
		l.emit(mir.Instruction{Dest: v, Op: mir.OpCast, Type: typ, Left: a, Text: l.typeOf(n.Value)})
		return v
	case *parser.ArrayExpr:
		args := make([]int, 0, len(n.Elements))
		for _, element := range n.Elements {
			value := l.expr(element)
			if l.terminated() {
				return -1
			}
			args = append(args, value)
		}
		v := l.value()
		l.emit(mir.Instruction{Dest: v, Op: mir.OpArray, Type: typ, Args: args})
		return v
	case *parser.TupleExpr:
		args := make([]int, 0, len(n.Elements))
		for _, element := range n.Elements {
			value := l.expr(element)
			if l.terminated() {
				return -1
			}
			args = append(args, value)
		}
		v := l.value()
		l.emit(mir.Instruction{Dest: v, Op: mir.OpTuple, Type: typ, Args: args})
		return v
	case *parser.StructLiteralExpr:
		if typ == "never" {
			for _, field := range n.Fields {
				l.expr(field.Value)
				if l.terminated() {
					return -1
				}
			}
			l.fail("VX-M011", "diverging struct or enum initializer did not terminate", n.Span)
			return -1
		}
		if tag, isEnumVariant := l.types.EnumTags[n]; isEnumVariant {
			enum := l.types.Enums[typ]
			if enum == nil || tag < 0 || tag >= len(enum.Variants) {
				l.fail("VX-M011", "missing semantic enum layout for "+typ, n.Span)
				return -1
			}
			fields := enum.Variants[tag].Fields
			args := make([]int, len(fields))
			for _, initializer := range n.Fields {
				fieldIndex := -1
				for i, field := range fields {
					if field.Name == initializer.Name {
						fieldIndex = i
						break
					}
				}
				value := l.expr(initializer.Value)
				if l.terminated() {
					return -1
				}
				if fieldIndex < 0 {
					l.fail("VX-M011", "missing enum payload field index for "+initializer.Name, initializer.Span)
					continue
				}
				args[fieldIndex] = value
			}
			result := l.value()
			l.emit(mir.Instruction{Dest: result, Op: mir.OpEnumConstruct, Type: typ, Slot: tag, Left: -1, Right: -1, Args: args})
			return result
		}
		structure := l.types.Structs[typ]
		if structure == nil {
			l.fail("VX-M011", "missing semantic struct layout for "+typ, n.Span)
			return -1
		}
		args := make([]int, len(structure.Fields))
		for _, field := range n.Fields {
			index := -1
			for i, declared := range structure.Fields {
				if declared.Name == field.Name {
					index = i
					break
				}
			}
			value := l.expr(field.Value)
			if l.terminated() {
				return -1
			}
			if index < 0 || index >= len(args) {
				l.fail("VX-M011", "missing field index for "+field.Name, field.Span)
				continue
			}
			args[index] = value
		}
		v := l.value()
		l.emit(mir.Instruction{Dest: v, Op: mir.OpStruct, Type: typ, Args: args})
		return v
	case *parser.FieldExpr:
		if l.types != nil {
			if tag, ok := l.types.EnumTags[n]; ok {
				v := l.value()
				l.emit(mir.Instruction{Dest: v, Op: mir.OpEnumConst, Type: typ, Slot: tag, Left: -1, Right: -1})
				return v
			}
		}
		object := l.expr(n.Object)
		if l.terminated() {
			return -1
		}
		if l.types != nil && l.types.FieldDereferences[n] {
			objectType := l.typeOf(n.Object)
			baseType := strings.TrimPrefix(strings.TrimPrefix(objectType, "ref mut "), "ref ")
			dereferenced := l.value()
			l.emit(mir.Instruction{Dest: dereferenced, Op: mir.OpDeref, Type: baseType, Left: object, Slot: -1})
			object = dereferenced
		}
		index, ok := l.types.FieldIndices[n]
		if !ok {
			l.fail("VX-M011", "missing semantic field index", n.Span)
			return -1
		}
		v := l.value()
		l.emit(mir.Instruction{Dest: v, Op: mir.OpField, Type: typ, Left: object, Slot: index})
		return v
	case *parser.IndexExpr:
		array := l.expr(n.Object)
		if l.terminated() {
			return -1
		}
		index := l.expr(n.Index)
		if l.terminated() {
			return -1
		}
		v := l.value()
		l.emit(mir.Instruction{Dest: v, Op: mir.OpIndex, Type: typ, Left: array, Right: index})
		return v
	case *parser.SliceExpr:
		if typ == "<error>" || !strings.HasPrefix(typ, "[]") {
			l.fail("VX-M011", "slice range has no valid inferred slice type", n.Span)
			return -1
		}
		objectType := l.typeOf(n.Object)
		var base int
		if _, element, isArray := lowerArrayParts(objectType); isArray {
			var slot int
			if name, named := n.Object.(*parser.NameExpr); named {
				var found bool
				slot, found = l.names[name.Name]
				if !found || slot < 0 || slot >= len(l.fn.Locals) || l.fn.Locals[slot].Type != objectType {
					l.fail("VX-M011", "slice source is not a local array", n.Object.SourceSpan())
					return -1
				}
			} else {
				array := l.expr(n.Object)
				if l.terminated() {
					return -1
				}
				slot = len(l.fn.Locals)
				l.fn.Locals = append(l.fn.Locals, mir.Local{Name: "$slice.temporary." + strconv.Itoa(slot), Type: objectType, Promoted: true})
				l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: objectType, Slot: slot, Left: array, Right: -1})
			}
			l.fn.Locals[slot].Promoted = true
			base = l.value()
			baseSliceType := "[]" + element
			if desiredElement, desiredMutable, desired := lowerSliceTypeParts(typ); desired && desiredElement == element && desiredMutable {
				baseSliceType = typ
			}
			l.emit(mir.Instruction{Dest: base, Op: mir.OpSlice, Type: baseSliceType, Slot: slot, Left: -1, Right: -1})
		} else {
			base = l.expr(n.Object)
		}
		start := l.value()
		if n.Start == nil {
			l.emit(mir.Instruction{Dest: start, Op: mir.OpConst, Type: "i64", Text: "0", Left: -1, Right: -1, Slot: -1})
		} else {
			start = l.expr(n.Start)
		}
		end := -1
		if n.End != nil {
			end = l.expr(n.End)
		}
		result := l.value()
		l.emit(mir.Instruction{Dest: result, Op: mir.OpSliceRange, Type: typ, Left: base, Right: start, Args: []int{end}, Slot: -1})
		return result
	case *parser.CallExpr:
		if l.types != nil {
			if tag, isEnumConstructor := l.types.EnumTags[n]; isEnumConstructor {
				enum := l.types.Enums[typ]
				if enum == nil || tag < 0 || tag >= len(enum.Variants) {
					l.fail("VX-M011", "missing semantic enum layout for "+typ, n.Span)
					return -1
				}
				args := make([]int, 0, len(n.Arguments))
				for _, argument := range n.Arguments {
					if _, unit := argument.(*parser.UnitExpr); unit && len(enum.Variants[tag].Fields) == 0 {
						continue
					}
					args = append(args, l.expr(argument))
				}
				op := mir.OpEnumConstruct
				if len(enum.Variants[tag].Fields) == 0 {
					op = mir.OpEnumConst
				}
				dest := l.value()
				l.emit(mir.Instruction{Dest: dest, Op: op, Type: typ, Slot: tag, Left: -1, Right: -1, Args: args})
				return dest
			}
			if target := l.types.CallTargets[n]; strings.HasPrefix(target, "math.") {
				args := make([]int, 0, len(n.Arguments))
				for _, argument := range n.Arguments {
					args = append(args, l.expr(argument))
				}
				dest := l.value()
				l.emit(mir.Instruction{Dest: dest, Op: mir.OpMath, Type: typ, Text: strings.TrimPrefix(target, "math."), Left: -1, Right: -1, Slot: -1, Args: args})
				return dest
			}
			if target := l.types.CallTargets[n]; target == "time.duration_ns" || target == "time.duration_as_ns" {
				argument := l.expr(n.Arguments[0])
				dest := l.value()
				text := "duration_from_ns"
				if target == "time.duration_as_ns" {
					text = "duration_to_ns"
				}
				l.emit(mir.Instruction{Dest: dest, Op: mir.OpCast, Type: typ, Text: text, Left: argument, Right: -1, Slot: -1})
				return dest
			}
			if target := l.types.CallTargets[n]; strings.HasPrefix(target, "checked_cast:") {
				argument := l.expr(n.Arguments[0])
				dest := l.value()
				l.emit(mir.Instruction{Dest: dest, Op: mir.OpCheckedCast, Type: typ, Text: strings.TrimPrefix(target, "checked_cast:"), Left: -1, Right: -1, Slot: -1, Args: []int{argument}})
				return dest
			}
		}
		if field, ok := n.Callee.(*parser.FieldExpr); ok && l.types != nil {
			if tag, isEnumConstructor := l.types.EnumTags[field]; isEnumConstructor {
				args := make([]int, 0, len(n.Arguments))
				for _, argument := range n.Arguments {
					value := l.expr(argument)
					if l.terminated() {
						return -1
					}
					args = append(args, value)
				}
				if typ == "never" {
					l.fail("VX-M011", "diverging enum constructor did not terminate", n.Span)
					return -1
				}
				dest := l.value()
				variantFields := l.types.Enums[typ].Variants[tag].Fields
				op := mir.OpEnumConstruct
				if len(variantFields) == 0 {
					op = mir.OpEnumConst
				}
				l.emit(mir.Instruction{Dest: dest, Op: op, Type: typ, Slot: tag, Left: -1, Right: -1, Args: args})
				return dest
			}
		}
		callee, ok := n.Callee.(*parser.NameExpr)
		name := ""
		args := []int{}
		keepFieldOwner := -1
		if ok {
			if _, local := l.names[callee.Name]; !local {
				name = callee.Name
				if target := l.types.CallTargets[n]; target != "" {
					name = target
				}
			}
		} else if field, yes := n.Callee.(*parser.FieldExpr); yes {
			if l.types != nil && l.types.CallTargets[n] != "" {
				name = l.types.CallTargets[n]
				if name == "text.byte_length" {
					value := l.expr(n.Arguments[0])
					dest := l.value()
					l.emit(mir.Instruction{Dest: dest, Op: mir.OpStringLen, Type: "u64", Left: value, Right: -1, Slot: -1})
					return dest
				}
				if methodCall, exists := l.types.MethodCalls[n]; exists {
					receiver := l.expr(methodCall.Receiver)
					args = append(args, receiver)
					if owner, exists := l.fieldOwners[receiver]; exists {
						keepFieldOwner = owner
					}
				}
			} else if base, yes := field.Object.(*parser.NameExpr); yes && field.Name == "println" && l.ioAliases[base.Name] {
				name = base.Name + ".println"
			} else if base, yes := field.Object.(*parser.NameExpr); yes && field.Name == "assert" && l.testingAliases[base.Name] {
				name = base.Name + ".assert"
			}
		}
		if name == "" {
			calleeValue := l.expr(n.Callee)
			if l.terminated() {
				return -1
			}
			for _, argument := range n.Arguments {
				value := l.expr(argument)
				if l.terminated() {
					return -1
				}
				args = append(args, value)
			}
			dest := -1
			if typ != "void" && typ != "never" {
				dest = l.value()
			}
			l.emit(mir.Instruction{Dest: dest, Op: mir.OpCall, Safepoint: true, Type: typ, Slot: -1, Left: calleeValue, Right: -1, Args: args})
			if typ == "never" {
				l.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
			}
			return dest
		}
		args = append(args, l.lowerCallArguments(n)...)
		dest := -1
		if typ != "void" && typ != "never" {
			dest = l.value()
		}
		l.emit(mir.Instruction{Dest: dest, Op: mir.OpCall, Safepoint: true, Type: typ, Slot: -1, Left: -1, Right: -1, Callee: name, Args: args})
		if typ == "never" {
			l.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
		}
		if keepFieldOwner >= 0 {
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpKeepAlive, Type: "void", Left: keepFieldOwner, Right: -1, Slot: -1})
		}
		return dest
	case *parser.PropagateExpr:
		info, ok := l.types.Propagations[n]
		if !ok {
			l.fail("VX-M011", "missing semantic propagation information", n.Span)
			return -1
		}
		sourceValue := l.expr(n.Value)
		tag := l.value()
		l.emit(mir.Instruction{Dest: tag, Op: mir.OpEnumTag, Type: "i32", Left: sourceValue, Right: -1, Slot: -1})
		expectedTag := l.value()
		l.emit(mir.Instruction{Dest: expectedTag, Op: mir.OpConst, Type: "i32", Text: strconv.Itoa(info.SuccessTag), Left: -1, Right: -1, Slot: -1})
		condition := l.value()
		l.emit(mir.Instruction{Dest: condition, Op: mir.OpBinary, Type: "bool", Left: tag, Right: expectedTag, Text: "=="})
		pred := l.current
		success, failure := l.newBlock(), l.newBlock()
		l.current = pred
		l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: success, Else: failure})
		l.current = failure
		var errorValue int = -1
		sourceEnum := l.types.Enums[info.SourceType]
		if info.FailureField >= 0 && sourceEnum != nil {
			fieldType := sourceEnum.Variants[info.FailureTag].Fields[info.FailureField].Type
			errorValue = l.value()
			l.emit(mir.Instruction{Dest: errorValue, Op: mir.OpEnumPayload, Type: fieldType, Left: sourceValue, Right: info.FailureField, Slot: info.FailureTag})
		}
		targetEnum := l.types.Enums[info.TargetType]
		if targetEnum == nil {
			l.fail("VX-M011", "missing target enum layout for propagation", n.Span)
			l.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
		} else {
			op, args := mir.OpEnumConst, []int(nil)
			if len(targetEnum.Variants[info.FailureTag].Fields) > 0 {
				op, args = mir.OpEnumConstruct, []int{errorValue}
			}
			result := l.value()
			l.emit(mir.Instruction{Dest: result, Op: op, Type: info.TargetType, Slot: info.FailureTag, Left: -1, Right: -1, Args: args})
			l.emitDefers()
			l.term(mir.Terminator{Op: mir.TermReturn, Value: result, Then: -1, Else: -1})
		}
		l.current = success
		if info.SuccessField < 0 {
			return -1
		}
		payload := l.value()
		l.emit(mir.Instruction{Dest: payload, Op: mir.OpEnumPayload, Type: info.PayloadType, Left: sourceValue, Right: info.SuccessField, Slot: info.SuccessTag})
		return payload
	case *parser.MatchExpr:
		return l.matchExpression(n)
	case *parser.BlockExpr:
		return l.blockExpression(n)
	case *parser.IfExpr:
		return l.ifExpression(n)
	case *parser.ClosureExpr:
		return l.closureExpression(n)
	default:
		l.fail("VX-M009", "unsupported expression", e.SourceSpan())
		return -1
	}
}

func (l *lowerer) hirExpr(expression hir.Expr) int {
	if expression == nil || l.terminated() {
		return -1
	}
	typ := expression.ExprType()
	switch node := expression.(type) {
	case *hir.LiteralExpr:
		value := l.value()
		l.emit(mir.Instruction{Dest: value, Op: mir.OpConst, Type: node.Type, Left: -1, Right: -1, Slot: -1, Text: node.Text})
		return value
	case *hir.UnitExpr:
		return -1
	case *hir.InterpolatedStringExpr:
		return l.hirInterpolatedString(node)
	case *hir.NameExpr:
		if node.Function != "" {
			value := l.value()
			l.emit(mir.Instruction{Dest: value, Op: mir.OpFunctionRef, Type: node.Type, Text: node.Function, Left: -1, Right: -1, Slot: -1})
			return value
		}
		if node.HasEnumTag {
			value := l.value()
			l.emit(mir.Instruction{Dest: value, Op: mir.OpEnumConst, Type: node.Type, Slot: node.EnumTag, Left: -1, Right: -1})
			return value
		}
		slot, ok := l.names[node.Name]
		if !ok {
			if constant := l.constants[node.Name]; constant != nil {
				return l.expr(constant.Value)
			}
			l.fail("VX-M004", "unknown local '"+node.Name+"'", node.Span)
			return -1
		}
		value := l.value()
		l.emit(mir.Instruction{Dest: value, Op: mir.OpLoad, Type: l.fn.Locals[slot].Type, Slot: slot, Left: -1, Right: -1})
		return value
	case *hir.UnaryExpr:
		if node.Operator == lexer.Minus && signedType(typ) {
			if literal, ok := node.Operand.(*hir.LiteralExpr); ok && literal.Kind == lexer.Integer {
				if text, valid := negatedInteger(literal.Text); valid {
					value := l.value()
					l.emit(mir.Instruction{Dest: value, Op: mir.OpConst, Type: typ, Left: -1, Right: -1, Slot: -1, Text: text})
					return value
				}
			}
		}
		operand := l.hirExpr(node.Operand)
		if l.terminated() {
			return -1
		}
		value := l.value()
		if node.Operator == lexer.Star {
			l.emit(mir.Instruction{Dest: value, Op: mir.OpDeref, Type: typ, Left: operand, Slot: -1, Right: -1})
		} else {
			l.emit(mir.Instruction{Dest: value, Op: mir.OpUnary, Type: typ, Left: operand, Right: -1, Text: node.Operator.String()})
		}
		return value
	case *hir.BorrowExpr:
		slot, ok := l.names[node.Name]
		if !ok || slot < 0 || slot >= len(l.fn.Locals) {
			l.fail("VX-M004", "cannot take a reference to non-local binding '"+node.Name+"'", node.Span)
			return -1
		}
		l.fn.Locals[slot].Promoted = true
		value := l.value()
		l.emit(mir.Instruction{Dest: value, Op: mir.OpAddress, Type: typ, Slot: slot, Left: -1, Right: -1})
		return value
	case *hir.BorrowFieldExpr:
		reference, owner := l.hirAddressableField(node.Operand, node.Mutable)
		if reference >= 0 && owner >= 0 {
			l.fieldOwners[reference] = owner
		}
		return reference
	case *hir.BorrowTemporaryExpr:
		value := l.hirExpr(node.Operand)
		if l.terminated() {
			return -1
		}
		slot := len(l.fn.Locals)
		name := "__method_receiver_" + strconv.Itoa(slot)
		valueType := node.Operand.ExprType()
		l.fn.Locals = append(l.fn.Locals, mir.Local{Name: name, Type: valueType, Mutable: node.Mutable, Promoted: true})
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: valueType, Slot: slot, Left: value, Right: -1})
		address := l.value()
		l.emit(mir.Instruction{Dest: address, Op: mir.OpAddress, Type: typ, Slot: slot, Left: -1, Right: -1})
		return address
	case *hir.BinaryExpr:
		if node.Operator == lexer.AndAnd || node.Operator == lexer.OrOr {
			return l.shortCircuit(node.Operator, typ, func() int { return l.hirExpr(node.Left) }, func() int { return l.hirExpr(node.Right) })
		}
		left := l.hirExpr(node.Left)
		if l.terminated() {
			return -1
		}
		right := l.hirExpr(node.Right)
		if l.terminated() {
			return -1
		}
		value := l.value()
		l.emit(mir.Instruction{Dest: value, Op: mir.OpBinary, Type: typ, Left: left, Right: right, Text: node.Operator.String()})
		return value
	case *hir.CastExpr:
		value := l.hirExpr(node.Value)
		if l.terminated() {
			return -1
		}
		result := l.value()
		l.emit(mir.Instruction{Dest: result, Op: mir.OpCast, Type: node.Type, Left: value, Text: node.From})
		return result
	case *hir.MathExpr:
		args := make([]int, 0, len(node.Arguments))
		for _, argument := range node.Arguments {
			value := l.hirExpr(argument)
			if l.terminated() {
				return -1
			}
			args = append(args, value)
		}
		result := l.value()
		l.emit(mir.Instruction{Dest: result, Op: mir.OpMath, Type: typ, Text: node.Operation, Left: -1, Right: -1, Slot: -1, Args: args})
		return result
	case *hir.CheckedCastExpr:
		value := l.hirExpr(node.Value)
		if l.terminated() {
			return -1
		}
		result := l.value()
		l.emit(mir.Instruction{Dest: result, Op: mir.OpCheckedCast, Type: typ, Text: node.Target, Left: -1, Right: -1, Slot: -1, Args: []int{value}})
		return result
	case *hir.AggregateExpr:
		values := make([]int, 0, len(node.Elements))
		for _, element := range node.Elements {
			value := l.hirExpr(element)
			if l.terminated() {
				return -1
			}
			values = append(values, value)
		}
		value := l.value()
		op := mir.OpArray
		slot := -1
		switch node.Kind {
		case hir.Tuple:
			op = mir.OpTuple
		case hir.Struct:
			op = mir.OpStruct
		case hir.EnumPayload:
			op = mir.OpEnumConstruct
			slot = node.Tag
			if len(values) == 0 {
				op = mir.OpEnumConst
			}
		}
		l.emit(mir.Instruction{Dest: value, Op: op, Type: typ, Slot: slot, Left: -1, Right: -1, Args: values})
		return value
	case *hir.FieldExpr:
		if node.HasEnumTag {
			value := l.value()
			l.emit(mir.Instruction{Dest: value, Op: mir.OpEnumConst, Type: typ, Slot: node.EnumTag, Left: -1, Right: -1})
			return value
		}
		object := l.hirExpr(node.Object)
		if l.terminated() {
			return -1
		}
		if node.Dereference {
			objectType := node.Object.ExprType()
			baseType := strings.TrimPrefix(strings.TrimPrefix(objectType, "ref mut "), "ref ")
			dereferenced := l.value()
			l.emit(mir.Instruction{Dest: dereferenced, Op: mir.OpDeref, Type: baseType, Left: object, Slot: -1})
			object = dereferenced
		}
		value := l.value()
		l.emit(mir.Instruction{Dest: value, Op: mir.OpField, Type: typ, Left: object, Slot: node.Index})
		return value
	case *hir.IndexExpr:
		object := l.hirExpr(node.Object)
		if l.terminated() {
			return -1
		}
		index := l.hirExpr(node.Index)
		if l.terminated() {
			return -1
		}
		value := l.value()
		l.emit(mir.Instruction{Dest: value, Op: mir.OpIndex, Type: typ, Left: object, Right: index})
		return value
	case *hir.SliceExpr:
		if typ == "<error>" || !strings.HasPrefix(typ, "[]") {
			l.fail("VX-M011", "slice range has no valid inferred slice type", expression.SourceSpan())
			return -1
		}
		objectType := node.Object.ExprType()
		var base int
		if _, element, isArray := lowerArrayParts(objectType); isArray {
			var slot int
			if name, named := node.Object.(*hir.NameExpr); named {
				var found bool
				slot, found = l.names[name.Name]
				if !found || slot < 0 || slot >= len(l.fn.Locals) || l.fn.Locals[slot].Type != objectType {
					l.fail("VX-M011", "slice source is not a local array", node.Object.SourceSpan())
					return -1
				}
			} else {
				array := l.hirExpr(node.Object)
				if l.terminated() {
					return -1
				}
				slot = len(l.fn.Locals)
				l.fn.Locals = append(l.fn.Locals, mir.Local{Name: "$slice.temporary." + strconv.Itoa(slot), Type: objectType, Promoted: true})
				l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: objectType, Slot: slot, Left: array, Right: -1})
			}
			l.fn.Locals[slot].Promoted = true
			base = l.value()
			baseSliceType := "[]" + element
			if desiredElement, desiredMutable, desired := lowerSliceTypeParts(typ); desired && desiredElement == element && desiredMutable {
				baseSliceType = typ
			}
			l.emit(mir.Instruction{Dest: base, Op: mir.OpSlice, Type: baseSliceType, Slot: slot, Left: -1, Right: -1})
		} else {
			base = l.hirExpr(node.Object)
			if l.terminated() {
				return -1
			}
		}
		start := -1
		if node.Start == nil {
			start = l.value()
			l.emit(mir.Instruction{Dest: start, Op: mir.OpConst, Type: "i64", Text: "0", Left: -1, Right: -1, Slot: -1})
		} else {
			start = l.hirExpr(node.Start)
			if l.terminated() {
				return -1
			}
		}
		end := -1
		if node.End != nil {
			end = l.hirExpr(node.End)
			if l.terminated() {
				return -1
			}
		}
		result := l.value()
		l.emit(mir.Instruction{Dest: result, Op: mir.OpSliceRange, Type: typ, Left: base, Right: start, Args: []int{end}, Slot: -1})
		return result
	case *hir.StringLenExpr:
		value := l.hirExpr(node.Value)
		if l.terminated() {
			return -1
		}
		result := l.value()
		l.emit(mir.Instruction{Dest: result, Op: mir.OpStringLen, Type: "u64", Left: value, Right: -1, Slot: -1})
		return result
	case *hir.PropagateExpr:
		sourceValue := l.hirExpr(node.Value)
		if l.terminated() {
			return -1
		}
		tag := l.value()
		l.emit(mir.Instruction{Dest: tag, Op: mir.OpEnumTag, Type: "i32", Left: sourceValue, Right: -1, Slot: -1})
		expectedTag := l.value()
		l.emit(mir.Instruction{Dest: expectedTag, Op: mir.OpConst, Type: "i32", Text: strconv.Itoa(node.SuccessTag), Left: -1, Right: -1, Slot: -1})
		condition := l.value()
		l.emit(mir.Instruction{Dest: condition, Op: mir.OpBinary, Type: "bool", Left: tag, Right: expectedTag, Text: "=="})
		pred := l.current
		success, failure := l.newBlock(), l.newBlock()
		l.current = pred
		l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: success, Else: failure})
		l.current = failure
		var errorValue int = -1
		if node.FailureField >= 0 {
			errorValue = l.value()
			l.emit(mir.Instruction{Dest: errorValue, Op: mir.OpEnumPayload, Type: node.FailurePayloadType, Left: sourceValue, Right: node.FailureField, Slot: node.FailureTag})
		}
		if node.TargetFailureHasPayload {
			result := l.value()
			l.emit(mir.Instruction{Dest: result, Op: mir.OpEnumConstruct, Type: node.TargetType, Slot: node.FailureTag, Left: -1, Right: -1, Args: []int{errorValue}})
			l.emitDefers()
			l.term(mir.Terminator{Op: mir.TermReturn, Value: result, Then: -1, Else: -1})
		} else {
			result := l.value()
			l.emit(mir.Instruction{Dest: result, Op: mir.OpEnumConst, Type: node.TargetType, Slot: node.FailureTag, Left: -1, Right: -1})
			l.emitDefers()
			l.term(mir.Terminator{Op: mir.TermReturn, Value: result, Then: -1, Else: -1})
		}
		l.current = success
		if node.SuccessField < 0 {
			return -1
		}
		payload := l.value()
		l.emit(mir.Instruction{Dest: payload, Op: mir.OpEnumPayload, Type: node.PayloadType, Left: sourceValue, Right: node.SuccessField, Slot: node.SuccessTag})
		return payload
	case *hir.IfExpr:
		return l.lowerIfExpression(typ, func() int { return l.hirExpr(node.Condition) }, func() int { return l.hirExpr(node.Then) }, func() int { return l.hirExpr(node.Else) })
	case *hir.BlockExpr:
		return l.hirBlockExpression(node)
	case *hir.MatchExpr:
		return l.hirMatchExpression(node)
	case *hir.ClosureExpr:
		return l.hirClosureExpression(node)
	case *hir.CallExpr:
		args := make([]int, 0, len(node.Arguments)+1)
		keepFieldOwner := -1
		if node.HasReceiver {
			receiver := l.hirExpr(node.Receiver)
			if l.terminated() {
				return -1
			}
			args = append(args, receiver)
			if owner, exists := l.fieldOwners[receiver]; exists {
				keepFieldOwner = owner
			}
		}
		calleeName := node.Target
		indirect := false
		if callee, ok := node.Callee.(*hir.NameExpr); ok && calleeName == "" {
			if _, local := l.names[callee.Name]; local {
				indirect = true
			} else {
				calleeName = callee.Name
			}
		}
		calleeValue := -1
		if indirect || calleeName == "" {
			calleeValue = l.hirExpr(node.Callee)
			if l.terminated() {
				return -1
			}
		}
		for _, argument := range node.Arguments {
			value := l.hirExpr(argument)
			if l.terminated() {
				return -1
			}
			args = append(args, value)
		}
		dest := -1
		if typ != "void" && typ != "never" {
			dest = l.value()
		}
		l.emit(mir.Instruction{Dest: dest, Op: mir.OpCall, Safepoint: true, Type: typ, Slot: -1, Left: calleeValue, Right: -1, Callee: calleeName, Args: args})
		if typ == "never" {
			l.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
		}
		if keepFieldOwner >= 0 {
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpKeepAlive, Type: "void", Left: keepFieldOwner, Right: -1, Slot: -1})
		}
		return dest
	default:
		l.fail("VX-M099", "unsupported HIR expression", expression.SourceSpan())
		return -1
	}
}

func (l *lowerer) hirAddressableField(expression hir.Expr, mutable bool) (reference, owner int) {
	switch node := expression.(type) {
	case *hir.NameExpr:
		slot, exists := l.names[node.Name]
		if !exists || slot < 0 || slot >= len(l.fn.Locals) {
			l.fail("VX-M004", "unknown local '"+node.Name+"'", node.Span)
			return -1, -1
		}
		localType := l.fn.Locals[slot].Type
		if strings.HasPrefix(localType, "ref mut ") || strings.HasPrefix(localType, "ref ") {
			value := l.hirExpr(node)
			return value, value
		}
		l.fn.Locals[slot].Promoted = true
		capability := "ref "
		if mutable {
			capability = "ref mut "
		}
		value := l.value()
		l.emit(mir.Instruction{Dest: value, Op: mir.OpAddress, Type: capability + localType, Slot: slot, Left: -1, Right: -1})
		return value, value
	case *hir.FieldExpr:
		if node.Index < 0 {
			l.fail("VX-M011", "missing semantic field index", node.Span)
			return -1, -1
		}
		parentType := node.Object.ExprType()
		var parentReference, rootOwner int
		if strings.HasPrefix(parentType, "ref mut ") || strings.HasPrefix(parentType, "ref ") {
			parentReference = l.hirExpr(node.Object)
			rootOwner = parentReference
			parentType = strings.TrimPrefix(strings.TrimPrefix(parentType, "ref mut "), "ref ")
		} else {
			parentReference, rootOwner = l.hirAddressableField(node.Object, mutable)
			if parentReference < 0 {
				return -1, -1
			}
		}
		capability := "ref "
		if mutable {
			capability = "ref mut "
		}
		value := l.value()
		l.emit(mir.Instruction{Dest: value, Op: mir.OpFieldAddress, Type: capability + node.Type, Text: parentType, Slot: node.Index, Left: parentReference, Right: -1})
		return value, rootOwner
	case *hir.UnaryExpr:
		if node.Operator == lexer.Star {
			value := l.hirExpr(node.Operand)
			return value, value
		}
	}
	l.fail("VX-M008", "field receiver is not addressable", expression.SourceSpan())
	return -1, -1
}

func (l *lowerer) closureExpression(node *parser.ClosureExpr) int {
	if l.types == nil {
		l.fail("VX-M011", "closure lowering requires semantic capture metadata", node.Span)
		return -1
	}
	functionType := l.typeOf(node)
	parameters, result, valid := sema.FunctionTypeParts(functionType)
	if !valid {
		l.fail("VX-M011", "closure has no resolved function signature", node.Span)
		return -1
	}
	symbol := "__vex_closure_" + strconv.Itoa(len(l.fn.Name)) + "_" + l.fn.Name + "_" + strconv.Itoa(node.Span.Start)
	envType := symbol + "_env"
	captures := l.types.ClosureCaptures[node]
	environment := mir.Struct{Name: envType, Fields: make([]mir.Field, len(captures))}
	for index, capture := range captures {
		fieldName := "capture_" + strconv.Itoa(index) + "_" + capture.Name
		environment.Fields[index] = mir.Field{Name: fieldName, Type: capture.Type.Name}
	}
	if len(environment.Fields) == 0 {
		environment.Fields = []mir.Field{{Name: "empty", Type: "u8"}}
	}
	l.module.Structs = append(l.module.Structs, environment)

	closure := &lowerer{
		fn: &mir.Function{Name: symbol, Result: result, EnvType: envType}, module: l.module, types: l.types,
		names: map[string]int{}, ioAliases: map[string]bool{}, testingAliases: map[string]bool{}, constants: l.constants,
		imports: l.imports, fieldOwners: map[int]int{},
	}
	for _, imp := range closure.imports {
		if imp.Span.File != node.Span.File {
			continue
		}
		alias := imp.Alias
		if alias == "" {
			switch imp.Path {
			case "std/io":
				alias = "io"
			case "std/testing":
				alias = "testing"
			}
		}
		if imp.Path == "std/io" {
			closure.ioAliases[alias] = true
		} else if imp.Path == "std/testing" {
			closure.testingAliases[alias] = true
		}
	}
	closure.newBlock()
	closureParameters := l.types.ClosureParameters[node]
	for index, parameter := range node.Parameters {
		parameterType := "<error>"
		if index < len(closureParameters) {
			parameterType = closureParameters[index].Name
		} else if index < len(parameters) {
			parameterType = parameters[index]
		}
		closure.fn.Params = append(closure.fn.Params, mir.Param{Name: parameter.Name, Type: parameterType})
		slot := len(closure.fn.Locals)
		closure.fn.Locals = append(closure.fn.Locals, mir.Local{Name: parameter.Name, Type: parameterType})
		closure.names[parameter.Name] = slot
		value := closure.value()
		closure.emit(mir.Instruction{Dest: value, Op: mir.OpParameter, Type: parameterType, Slot: index, Left: -1, Right: -1})
		closure.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: parameterType, Slot: slot, Left: value, Right: -1})
	}
	for index, capture := range captures {
		slot := len(closure.fn.Locals)
		closure.fn.Locals = append(closure.fn.Locals, mir.Local{Name: capture.Name, Type: capture.Type.Name})
		closure.names[capture.Name] = slot
		value := closure.value()
		closure.emit(mir.Instruction{Dest: value, Op: mir.OpCaptureLoad, Type: capture.Type.Name, Slot: index, Text: envType, Left: -1, Right: -1})
		closure.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: capture.Type.Name, Slot: slot, Left: value, Right: -1})
	}
	closure.prepareDefers(node.Body)
	closure.block(node.Body)
	if !closure.terminated() && closure.fn.Result == "void" {
		closure.emitDefers()
	}
	closure.insertPromotedAllocations()
	if !closure.terminated() {
		if closure.fn.Result == "void" {
			closure.term(mir.Terminator{Op: mir.TermReturn, Value: -1, Then: -1, Else: -1})
		} else {
			closure.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
		}
	}
	structLayouts := make(map[string]mir.Struct, len(l.module.Structs))
	for _, structure := range l.module.Structs {
		structLayouts[structure.Name] = structure
	}
	enumLayouts := make(map[string]mir.Enum, len(l.module.Enums))
	for _, enum := range l.module.Enums {
		enumLayouts[enum.Name] = enum
	}
	closure.fn.RootMaps = mir.ComputeRootMaps(*closure.fn, structLayouts, enumLayouts)
	l.module.Functions = append(l.module.Functions, *closure.fn)
	l.diags = append(l.diags, closure.diags...)

	values := make([]int, 0, len(captures))
	for _, capture := range captures {
		name := &parser.NameExpr{Name: capture.Name, Span: capture.Span}
		values = append(values, l.expr(name))
	}
	resultValue := l.value()
	l.emit(mir.Instruction{Dest: resultValue, Op: mir.OpClosureMake, Safepoint: true, Type: functionType, Text: symbol, Callee: envType, Args: values, Left: -1, Right: -1, Slot: -1})
	return resultValue
}

func (l *lowerer) hirClosureExpression(node *hir.ClosureExpr) int {
	if node == nil {
		return -1
	}
	parameters, result, valid := sema.FunctionTypeParts(node.Type)
	if !valid || len(parameters) != len(node.Parameters) {
		l.fail("VX-M011", "closure has no resolved function signature", node.Span)
		return -1
	}
	symbol := "__vex_closure_" + strconv.Itoa(len(l.fn.Name)) + "_" + l.fn.Name + "_" + strconv.Itoa(node.Span.Start)
	envType := symbol + "_env"
	environment := mir.Struct{Name: envType, Fields: make([]mir.Field, len(node.Captures))}
	for index, capture := range node.Captures {
		fieldName := "capture_" + strconv.Itoa(index) + "_" + capture.Name
		environment.Fields[index] = mir.Field{Name: fieldName, Type: capture.Type}
	}
	if len(environment.Fields) == 0 {
		environment.Fields = []mir.Field{{Name: "empty", Type: "u8"}}
	}
	l.module.Structs = append(l.module.Structs, environment)
	closure := &lowerer{
		fn: &mir.Function{Name: symbol, Result: result, EnvType: envType}, module: l.module, types: l.types,
		names: map[string]int{}, ioAliases: map[string]bool{}, testingAliases: map[string]bool{}, constants: l.constants,
		imports: l.imports, fieldOwners: map[int]int{}, deferByNode: map[*parser.DeferStmt]*deferredCall{}, deferBySpan: map[source.Span]*deferredCall{},
	}
	for _, imp := range closure.imports {
		if imp.Span.File != node.Span.File {
			continue
		}
		alias := imp.Alias
		if alias == "" {
			switch imp.Path {
			case "std/io":
				alias = "io"
			case "std/testing":
				alias = "testing"
			}
		}
		if imp.Path == "std/io" {
			closure.ioAliases[alias] = true
		} else if imp.Path == "std/testing" {
			closure.testingAliases[alias] = true
		}
	}
	closure.newBlock()
	for index, parameter := range node.Parameters {
		closure.fn.Params = append(closure.fn.Params, mir.Param{Name: parameter.Name, Type: parameter.Type})
		slot := len(closure.fn.Locals)
		closure.fn.Locals = append(closure.fn.Locals, mir.Local{Name: parameter.Name, Type: parameter.Type})
		closure.names[parameter.Name] = slot
		value := closure.value()
		closure.emit(mir.Instruction{Dest: value, Op: mir.OpParameter, Type: parameter.Type, Slot: index, Left: -1, Right: -1})
		closure.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: parameter.Type, Slot: slot, Left: value, Right: -1})
	}
	for index, capture := range node.Captures {
		slot := len(closure.fn.Locals)
		closure.fn.Locals = append(closure.fn.Locals, mir.Local{Name: capture.Name, Type: capture.Type})
		closure.names[capture.Name] = slot
		value := closure.value()
		closure.emit(mir.Instruction{Dest: value, Op: mir.OpCaptureLoad, Type: capture.Type, Slot: index, Text: envType, Left: -1, Right: -1})
		closure.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: capture.Type, Slot: slot, Left: value, Right: -1})
	}
	closure.prepareHIRDefers(node.Body)
	closure.hirBlock(node.Body)
	if !closure.terminated() && closure.fn.Result == "void" {
		closure.emitDefers()
	}
	closure.insertPromotedAllocations()
	if !closure.terminated() {
		if closure.fn.Result == "void" {
			closure.term(mir.Terminator{Op: mir.TermReturn, Value: -1, Then: -1, Else: -1})
		} else {
			closure.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
		}
	}
	structLayouts := make(map[string]mir.Struct, len(l.module.Structs))
	for _, structure := range l.module.Structs {
		structLayouts[structure.Name] = structure
	}
	enumLayouts := make(map[string]mir.Enum, len(l.module.Enums))
	for _, enum := range l.module.Enums {
		enumLayouts[enum.Name] = enum
	}
	closure.fn.RootMaps = mir.ComputeRootMaps(*closure.fn, structLayouts, enumLayouts)
	l.module.Functions = append(l.module.Functions, *closure.fn)
	l.diags = append(l.diags, closure.diags...)

	values := make([]int, 0, len(node.Captures))
	for _, capture := range node.Captures {
		values = append(values, l.hirExpr(&hir.NameExpr{Name: capture.Name, Type: capture.Type, Span: capture.Span}))
		if l.terminated() {
			return -1
		}
	}
	resultValue := l.value()
	l.emit(mir.Instruction{Dest: resultValue, Op: mir.OpClosureMake, Safepoint: true, Type: node.Type, Text: symbol, Callee: envType, Args: values, Left: -1, Right: -1, Slot: -1})
	return resultValue
}

func (l *lowerer) lowerCallArguments(call *parser.CallExpr) []int {
	arguments := make([]int, 0, len(call.Arguments))
	for _, argument := range call.Arguments {
		arguments = append(arguments, l.expr(argument))
	}
	return arguments
}

func (l *lowerer) hirStructPatternField(field hir.MatchStructField, value int) int {
	extracted := l.value()
	l.emit(mir.Instruction{Dest: extracted, Op: mir.OpField, Type: field.Type, Left: value, Slot: field.Index})
	return extracted
}

func (l *lowerer) hirStructPatternCondition(pattern hir.MatchPattern, value int) int {
	result := -1
	for _, field := range pattern.Fields {
		var condition int
		switch {
		case field.Literal != nil:
			fieldValue := l.hirStructPatternField(field, value)
			literal := l.hirExpr(field.Literal)
			condition = l.value()
			l.emit(mir.Instruction{Dest: condition, Op: mir.OpBinary, Type: "bool", Left: fieldValue, Right: literal, Text: "=="})
		case field.Nested != nil && field.Nested.Refutable:
			fieldValue := l.hirStructPatternField(field, value)
			condition = l.hirStructPatternCondition(*field.Nested, fieldValue)
		default:
			continue
		}
		if result < 0 {
			result = condition
		} else {
			combined := l.value()
			l.emit(mir.Instruction{Dest: combined, Op: mir.OpBinary, Type: "bool", Left: result, Right: condition, Text: "&&"})
			result = combined
		}
	}
	return result
}

func (l *lowerer) hirBindStructPattern(pattern hir.MatchPattern, value int) {
	for _, field := range pattern.Fields {
		if field.Binding != "" {
			extracted := l.hirStructPatternField(field, value)
			slot := len(l.fn.Locals)
			l.fn.Locals = append(l.fn.Locals, mir.Local{Name: field.Binding, Type: field.Type})
			l.names[field.Binding] = slot
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: field.Type, Left: extracted, Right: -1, Slot: slot})
		}
		if field.Nested != nil {
			extracted := l.hirStructPatternField(field, value)
			l.hirBindStructPattern(*field.Nested, extracted)
		}
	}
}

func (l *lowerer) hirTuplePatternCondition(pattern hir.MatchPattern, value int) int {
	var result int = -1
	for _, field := range pattern.Fields {
		var condition int
		switch {
		case field.Literal != nil:
			fieldValue := l.hirStructPatternField(field, value)
			literal := l.hirExpr(field.Literal)
			condition = l.value()
			l.emit(mir.Instruction{Dest: condition, Op: mir.OpBinary, Type: "bool", Left: fieldValue, Right: literal, Text: "=="})
		case field.Nested != nil && field.Nested.Refutable:
			fieldValue := l.hirStructPatternField(field, value)
			condition = l.hirNestedPatternCondition(*field.Nested, fieldValue)
		default:
			continue
		}
		if result < 0 {
			result = condition
		} else {
			combined := l.value()
			l.emit(mir.Instruction{Dest: combined, Op: mir.OpBinary, Type: "bool", Left: result, Right: condition, Text: "&&"})
			result = combined
		}
	}
	return result
}

func (l *lowerer) hirNestedPatternCondition(pattern hir.MatchPattern, value int) int {
	switch pattern.Kind {
	case hir.MatchStruct:
		return l.hirStructPatternCondition(pattern, value)
	case hir.MatchTuple:
		return l.hirTuplePatternCondition(pattern, value)
	case hir.MatchEnumVariant:
		return l.hirEnumVariantPatternCondition(pattern, value)
	default:
		return -1
	}
}

func (l *lowerer) hirRangePatternCondition(pattern hir.MatchPattern, value int) int {
	start := l.hirExpr(pattern.RangeStart)
	end := l.hirExpr(pattern.RangeEnd)
	lowerCheck := l.value()
	l.emit(mir.Instruction{Dest: lowerCheck, Op: mir.OpBinary, Type: "bool", Left: value, Right: start, Text: ">="})
	upperCheck := l.value()
	upperOperator := "<"
	if pattern.Inclusive {
		upperOperator = "<="
	}
	l.emit(mir.Instruction{Dest: upperCheck, Op: mir.OpBinary, Type: "bool", Left: value, Right: end, Text: upperOperator})
	condition := l.value()
	l.emit(mir.Instruction{Dest: condition, Op: mir.OpBinary, Type: "bool", Left: lowerCheck, Right: upperCheck, Text: "&&"})
	return condition
}

func (l *lowerer) hirEnumVariantPatternCondition(pattern hir.MatchPattern, value int) int {
	enum := l.types.Enums[pattern.Type]
	if enum == nil || pattern.Tag < 0 || pattern.Tag >= len(enum.Variants) {
		l.fail("VX-M011", "missing enum layout for nested match pattern", pattern.Span)
		return -1
	}
	hasPayload := false
	for _, variant := range enum.Variants {
		if len(variant.Fields) != 0 {
			hasPayload = true
			break
		}
	}
	compareValue := value
	constant := l.value()
	if hasPayload {
		compareValue = l.value()
		l.emit(mir.Instruction{Dest: compareValue, Op: mir.OpEnumTag, Type: "i32", Left: value, Right: -1, Slot: -1})
		l.emit(mir.Instruction{Dest: constant, Op: mir.OpConst, Type: "i32", Text: strconv.Itoa(pattern.Tag), Left: -1, Right: -1, Slot: -1})
	} else {
		l.emit(mir.Instruction{Dest: constant, Op: mir.OpEnumConst, Type: pattern.Type, Slot: pattern.Tag, Left: -1, Right: -1})
	}
	result := l.value()
	l.emit(mir.Instruction{Dest: result, Op: mir.OpBinary, Type: "bool", Left: compareValue, Right: constant, Text: "=="})
	for _, field := range pattern.Fields {
		if field.Index < 0 || field.Index >= len(enum.Variants[pattern.Tag].Fields) {
			l.fail("VX-M011", "invalid enum payload index in nested match pattern", field.Span)
			return -1
		}
		payload := l.value()
		l.emit(mir.Instruction{Dest: payload, Op: mir.OpEnumPayload, Type: field.Type, Left: value, Right: field.Index, Slot: pattern.Tag})
		var condition int
		if field.Literal != nil {
			literal := l.hirExpr(field.Literal)
			condition = l.value()
			l.emit(mir.Instruction{Dest: condition, Op: mir.OpBinary, Type: "bool", Left: payload, Right: literal, Text: "=="})
		} else if field.Nested != nil {
			condition = l.hirNestedPatternCondition(*field.Nested, payload)
		} else {
			continue
		}
		combined := l.value()
		l.emit(mir.Instruction{Dest: combined, Op: mir.OpBinary, Type: "bool", Left: result, Right: condition, Text: "&&"})
		result = combined
	}
	return result
}

func (l *lowerer) hirBindEnumVariantPattern(pattern hir.MatchPattern, value int) {
	enum := l.types.Enums[pattern.Type]
	if enum == nil || pattern.Tag < 0 || pattern.Tag >= len(enum.Variants) {
		l.fail("VX-M011", "missing enum layout for nested match binding", pattern.Span)
		return
	}
	if len(pattern.Fields) == 0 {
		for index, binding := range pattern.Payload {
			if binding.Name == "_" {
				continue
			}
			payload := l.value()
			l.emit(mir.Instruction{Dest: payload, Op: mir.OpEnumPayload, Type: binding.Type, Left: value, Right: index, Slot: pattern.Tag})
			slot := len(l.fn.Locals)
			l.fn.Locals = append(l.fn.Locals, mir.Local{Name: binding.Name, Type: binding.Type})
			l.names[binding.Name] = slot
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: binding.Type, Left: payload, Right: -1, Slot: slot})
		}
		return
	}
	for _, field := range pattern.Fields {
		if field.Index < 0 || field.Index >= len(enum.Variants[pattern.Tag].Fields) {
			l.fail("VX-M011", "invalid enum payload index in nested match binding", field.Span)
			continue
		}
		payload := l.value()
		l.emit(mir.Instruction{Dest: payload, Op: mir.OpEnumPayload, Type: field.Type, Left: value, Right: field.Index, Slot: pattern.Tag})
		if field.Binding != "" {
			slot := len(l.fn.Locals)
			l.fn.Locals = append(l.fn.Locals, mir.Local{Name: field.Binding, Type: field.Type})
			l.names[field.Binding] = slot
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: field.Type, Left: payload, Right: -1, Slot: slot})
		}
		if field.Nested != nil {
			switch field.Nested.Kind {
			case hir.MatchEnumVariant:
				l.hirBindEnumVariantPattern(*field.Nested, payload)
			case hir.MatchStruct:
				l.hirBindStructPattern(*field.Nested, payload)
			case hir.MatchTuple:
				l.hirBindTuplePattern(*field.Nested, payload)
			}
		}
	}
}

func (l *lowerer) hirBindTuplePattern(pattern hir.MatchPattern, value int) {
	for _, field := range pattern.Fields {
		if field.Binding != "" {
			extracted := l.hirStructPatternField(field, value)
			slot := len(l.fn.Locals)
			l.fn.Locals = append(l.fn.Locals, mir.Local{Name: field.Binding, Type: field.Type})
			l.names[field.Binding] = slot
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: field.Type, Left: extracted, Right: -1, Slot: slot})
		}
		if field.Nested != nil {
			extracted := l.hirStructPatternField(field, value)
			switch field.Nested.Kind {
			case hir.MatchStruct:
				l.hirBindStructPattern(*field.Nested, extracted)
			case hir.MatchTuple:
				l.hirBindTuplePattern(*field.Nested, extracted)
			case hir.MatchEnumVariant:
				l.hirBindEnumVariantPattern(*field.Nested, extracted)
			}
		}
	}
}

func (l *lowerer) hirMatchExpression(node *hir.MatchExpr) int {
	enumValue := l.hirExpr(node.Value)
	if l.terminated() {
		return -1
	}
	matchValue := enumValue
	if node.PayloadEnum {
		matchValue = l.value()
		l.emit(mir.Instruction{Dest: matchValue, Op: mir.OpEnumTag, Type: "i32", Left: enumValue, Right: -1, Slot: -1})
	}
	resultSlot := len(l.fn.Locals)
	l.fn.Locals = append(l.fn.Locals, mir.Local{Name: "$match.result", Type: node.Type, Mutable: true})
	check := l.current
	join := l.newBlock()
	liveArm, hasCatchAll := false, false
	groupFailure := make(map[int]int)
	groupLast := make(map[int]bool)
	for index, arm := range node.Arms {
		if arm.Group == 0 {
			continue
		}
		if index == 0 || node.Arms[index-1].Group != arm.Group {
			groupFailure[arm.Group] = l.newBlock()
		}
		if index+1 == len(node.Arms) || node.Arms[index+1].Group != arm.Group {
			groupLast[index] = true
		}
	}
	for armIndex, arm := range node.Arms {
		armBlock := l.newBlock()
		l.current = check
		catchAll := arm.Pattern.Kind == hir.MatchCatchAll || (arm.Pattern.Kind == hir.MatchStruct || arm.Pattern.Kind == hir.MatchTuple) && !arm.Pattern.Refutable
		nextCheck := -1
		if arm.Group != 0 && !groupLast[armIndex] {
			nextCheck = l.newBlock()
		} else if arm.Group != 0 {
			nextCheck = groupFailure[arm.Group]
		} else if !catchAll || arm.Guard != nil {
			nextCheck = l.newBlock()
		}
		if catchAll {
			l.term(mir.Terminator{Op: mir.TermBranch, Then: armBlock, Value: -1, Else: -1})
		} else {
			l.current = check
			var patternValue int
			switch arm.Pattern.Kind {
			case hir.MatchEnumVariant:
				condition := l.hirEnumVariantPatternCondition(arm.Pattern, enumValue)
				l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: armBlock, Else: nextCheck})
				patternValue = -1
			case hir.MatchLiteral:
				patternValue = l.hirExpr(arm.Pattern.Literal)
			case hir.MatchRange:
				condition := l.hirRangePatternCondition(arm.Pattern, matchValue)
				l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: armBlock, Else: nextCheck})
				patternValue = -1
			case hir.MatchStruct:
				condition := l.hirStructPatternCondition(arm.Pattern, enumValue)
				l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: armBlock, Else: nextCheck})
				patternValue = -1
			case hir.MatchTuple:
				condition := l.hirTuplePatternCondition(arm.Pattern, enumValue)
				l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: armBlock, Else: nextCheck})
				patternValue = -1
			default:
				l.fail("VX-M099", "unsupported HIR match pattern", arm.Pattern.Span)
				l.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
				return -1
			}
			if arm.Pattern.Kind != hir.MatchStruct && arm.Pattern.Kind != hir.MatchTuple && arm.Pattern.Kind != hir.MatchEnumVariant && arm.Pattern.Kind != hir.MatchRange {
				condition := l.value()
				l.emit(mir.Instruction{Dest: condition, Op: mir.OpBinary, Type: "bool", Left: matchValue, Right: patternValue, Text: "=="})
				l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: armBlock, Else: nextCheck})
			}
		}
		l.current = armBlock
		savedNames := clone(l.names)
		if arm.Pattern.Binding != "" {
			slot := len(l.fn.Locals)
			l.fn.Locals = append(l.fn.Locals, mir.Local{Name: arm.Pattern.Binding, Type: node.ValueType})
			l.names[arm.Pattern.Binding] = slot
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: node.ValueType, Left: enumValue, Right: -1, Slot: slot})
		}
		if arm.Pattern.Kind == hir.MatchStruct {
			l.hirBindStructPattern(arm.Pattern, enumValue)
		} else if arm.Pattern.Kind == hir.MatchTuple {
			l.hirBindTuplePattern(arm.Pattern, enumValue)
		} else if arm.Pattern.Kind == hir.MatchEnumVariant && len(arm.Pattern.Fields) > 0 {
			l.hirBindEnumVariantPattern(arm.Pattern, enumValue)
		}
		for fieldIndex, binding := range arm.Pattern.Payload {
			if binding.Name == "_" {
				continue
			}
			payload := l.value()
			l.emit(mir.Instruction{Dest: payload, Op: mir.OpEnumPayload, Type: binding.Type, Left: enumValue, Right: fieldIndex, Slot: arm.Pattern.Tag})
			slot := len(l.fn.Locals)
			l.fn.Locals = append(l.fn.Locals, mir.Local{Name: binding.Name, Type: binding.Type})
			l.names[binding.Name] = slot
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: binding.Type, Left: payload, Right: -1, Slot: slot})
		}
		if arm.Guard != nil {
			guard := l.hirExpr(arm.Guard)
			if l.terminated() {
				l.names = savedNames
				check = nextCheck
				continue
			}
			guardPred := l.current
			guardedBody := l.newBlock()
			guardFailure := nextCheck
			if arm.Group != 0 {
				guardFailure = groupFailure[arm.Group]
			}
			l.current = guardPred
			l.term(mir.Terminator{Op: mir.TermCondBranch, Value: guard, Then: guardedBody, Else: guardFailure})
			l.current = guardedBody
		}
		if catchAll && arm.Guard == nil {
			hasCatchAll = true
		}
		armValue := l.hirExpr(arm.Value)
		l.names = savedNames
		if l.terminated() {
			if catchAll && arm.Guard == nil {
				break
			}
			check = nextCheck
			continue
		}
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: node.Type, Left: armValue, Right: -1, Slot: resultSlot})
		l.term(mir.Terminator{Op: mir.TermBranch, Then: join, Else: -1, Value: -1})
		liveArm = true
		if catchAll && arm.Guard == nil {
			break
		}
		check = nextCheck
	}
	if !hasCatchAll {
		l.current = check
		l.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
	}
	l.current = join
	if !liveArm {
		l.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
		return -1
	}
	result := l.value()
	l.emit(mir.Instruction{Dest: result, Op: mir.OpLoad, Type: node.Type, Slot: resultSlot, Left: -1, Right: -1})
	return result
}

func (l *lowerer) matchExpression(node *parser.MatchExpr) int {
	enumValue := l.expr(node.Value)
	if l.terminated() {
		return -1
	}
	payloadEnum := false
	if l.types != nil {
		if enum := l.types.Enums[l.typeOf(node.Value)]; enum != nil {
			for _, variant := range enum.Variants {
				if len(variant.Fields) != 0 {
					payloadEnum = true
					break
				}
			}
		}
	}
	value := enumValue
	if payloadEnum {
		value = l.value()
		l.emit(mir.Instruction{Dest: value, Op: mir.OpEnumTag, Type: "i32", Left: enumValue, Right: -1, Slot: -1})
	}
	resultType := l.typeOf(node)
	resultSlot := len(l.fn.Locals)
	l.fn.Locals = append(l.fn.Locals, mir.Local{Name: "$match.result", Type: resultType, Mutable: true})
	check := l.current
	join := l.newBlock()
	liveArm := false
	groupFailure := make(map[int]int)
	groupLast := make(map[int]bool)
	for index := 0; index < len(node.Arms); {
		if !node.Arms[index].OrGroup {
			index++
			continue
		}
		end := index
		for end+1 < len(node.Arms) && node.Arms[end+1].OrGroup && node.Arms[end+1].Value == node.Arms[index].Value {
			end++
		}
		failure := l.newBlock()
		for alternative := index; alternative <= end; alternative++ {
			groupFailure[alternative] = failure
		}
		groupLast[end] = true
		index = end + 1
	}
	l.current = check
	for armIndex, arm := range node.Arms {
		armBlock := l.newBlock()
		l.current = check
		_, namePattern := arm.Pattern.(*parser.NameExpr)
		enumTag, enumVariant := -1, false
		structPattern := false
		var structValuePattern *parser.StructLiteralExpr
		tuplePattern, isTuplePattern := arm.Pattern.(*parser.TupleExpr)
		if l.types != nil {
			enumTag, enumVariant = l.types.EnumTags[arm.Pattern]
			if candidate, ok := arm.Pattern.(*parser.StructLiteralExpr); ok {
				structValuePattern = candidate
				structPattern = l.types.Structs[l.typeOf(arm.Pattern)] != nil
			}
		}
		catchAll := namePattern && !enumVariant || structPattern && l.structPatternIrrefutable(structValuePattern) || isTuplePattern && l.tuplePatternIrrefutable(tuplePattern)
		nextCheck := -1
		if groupLast[armIndex] {
			nextCheck = groupFailure[armIndex]
		} else if _, grouped := groupFailure[armIndex]; grouped || !catchAll || arm.Guard != nil {
			nextCheck = l.newBlock()
		}
		if catchAll && arm.Guard == nil {
			l.term(mir.Terminator{Op: mir.TermBranch, Then: armBlock, Else: -1, Value: -1})
		} else if catchAll {
			l.current = check
			l.term(mir.Terminator{Op: mir.TermBranch, Then: armBlock, Else: -1, Value: -1})
		} else if isTuplePattern {
			l.current = check
			condition := l.tuplePatternCondition(tuplePattern, enumValue)
			l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: armBlock, Else: nextCheck})
		} else if structPattern {
			l.current = check
			condition := l.structPatternCondition(structValuePattern, enumValue, l.typeOf(structValuePattern))
			l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: armBlock, Else: nextCheck})
		} else {
			l.current = check
			var patternValue int
			if payloadEnum {
				tag, ok := l.types.EnumTags[arm.Pattern]
				if !ok {
					l.fail("VX-M011", "missing enum tag for match arm", arm.Pattern.SourceSpan())
					patternValue = -1
				} else {
					patternValue = l.value()
					l.emit(mir.Instruction{Dest: patternValue, Op: mir.OpConst, Type: "i32", Text: strconv.Itoa(tag)})
				}
			} else if enumVariant {
				patternValue = l.value()
				l.emit(mir.Instruction{Dest: patternValue, Op: mir.OpEnumConst, Type: l.typeOf(node.Value), Slot: enumTag, Left: -1, Right: -1})
			} else {
				patternValue = l.expr(arm.Pattern)
			}
			condition := l.value()
			l.emit(mir.Instruction{Dest: condition, Op: mir.OpBinary, Type: "bool", Left: value, Right: patternValue, Text: "=="})
			if payloadPattern, ok := arm.Pattern.(*parser.CallExpr); ok && payloadEnum {
				if payloadCondition := l.enumPayloadPatternCondition(payloadPattern, enumValue, enumTag); payloadCondition >= 0 {
					combined := l.value()
					l.emit(mir.Instruction{Dest: combined, Op: mir.OpBinary, Type: "bool", Left: condition, Right: payloadCondition, Text: "&&"})
					condition = combined
				}
			}
			l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: armBlock, Else: nextCheck})
		}
		l.current = armBlock
		savedNames := clone(l.names)
		if binding, ok := arm.Pattern.(*parser.NameExpr); ok && binding.Name != "_" && !enumVariant {
			slot := len(l.fn.Locals)
			l.fn.Locals = append(l.fn.Locals, mir.Local{Name: binding.Name, Type: l.typeOf(node.Value)})
			l.names[binding.Name] = slot
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: l.typeOf(node.Value), Left: enumValue, Right: -1, Slot: slot})
		}
		if pattern, ok := arm.Pattern.(*parser.CallExpr); ok && l.types != nil {
			variantIndex, hasTag := l.types.EnumTags[arm.Pattern]
			enum := l.types.Enums[l.typeOf(node.Value)]
			if hasTag && enum != nil && variantIndex >= 0 && variantIndex < len(enum.Variants) {
				l.bindNestedEnumPattern(pattern, enumValue, l.typeOf(node.Value), variantIndex, false)
			}
		}
		if pattern, ok := arm.Pattern.(*parser.StructLiteralExpr); ok && l.types != nil {
			if variantIndex, hasTag := l.types.EnumTags[arm.Pattern]; hasTag {
				l.bindNamedEnumPattern(pattern, enumValue, variantIndex)
			} else if structPattern {
				l.bindStructPattern(pattern, enumValue)
			}
		}
		if pattern, ok := arm.Pattern.(*parser.TupleExpr); ok {
			l.bindTuplePattern(pattern, enumValue, false)
		}
		if arm.Guard != nil {
			guard := l.expr(arm.Guard)
			guardBlock := l.current
			body := l.newBlock()
			guardFailure := nextCheck
			if groupedFailure, ok := groupFailure[armIndex]; ok {
				guardFailure = groupedFailure
			}
			l.current = guardBlock
			l.term(mir.Terminator{Op: mir.TermCondBranch, Value: guard, Then: body, Else: guardFailure})
			l.current = body
		}
		armValue := l.expr(arm.Value)
		l.names = savedNames
		if l.terminated() {
			if catchAll && arm.Guard == nil {
				check = -1
				break
			}
			check = nextCheck
			continue
		}
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: resultType, Left: armValue, Right: -1, Slot: resultSlot})
		l.term(mir.Terminator{Op: mir.TermBranch, Then: join, Else: -1, Value: -1})
		liveArm = true
		if catchAll && arm.Guard == nil {
			if groupLast[armIndex] {
				check = groupFailure[armIndex]
			} else {
				check = -1
			}
			break
		}
		check = nextCheck
	}
	if check >= 0 {
		l.current = check
		l.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
	}
	l.current = join
	if !liveArm {
		l.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
		return -1
	}
	result := l.value()
	l.emit(mir.Instruction{Dest: result, Op: mir.OpLoad, Type: resultType, Slot: resultSlot, Left: -1, Right: -1})
	return result
}

func (l *lowerer) blockExpression(block *parser.BlockExpr) int {
	if block == nil {
		return -1
	}
	savedNames := clone(l.names)
	for _, stmt := range block.Statements {
		if l.terminated() {
			l.fail("VX-M010", "unreachable statement in expression block", stmt.SourceSpan())
			continue
		}
		l.stmt(stmt)
	}
	value := -1
	if l.terminated() {
		l.fail("VX-M010", "expression block has no reachable result", block.Span)
	} else if block.Value != nil {
		value = l.expr(block.Value)
	} else {
		l.fail("VX-M010", "expression block is missing its result", block.Span)
	}
	l.names = savedNames
	return value
}

func (l *lowerer) hirBlockExpression(block *hir.BlockExpr) int {
	if block == nil {
		return -1
	}
	savedNames := clone(l.names)
	for _, statement := range block.Statements {
		if l.terminated() {
			l.fail("VX-M010", "unreachable statement in HIR expression block", statement.SourceSpan())
			continue
		}
		l.hirStmt(statement)
	}
	value := -1
	if l.terminated() {
		l.fail("VX-M010", "HIR expression block has no reachable result", block.Span)
	} else if block.Value != nil {
		value = l.hirExpr(block.Value)
	} else {
		l.fail("VX-M010", "HIR expression block is missing its result", block.Span)
	}
	l.names = savedNames
	return value
}

func (l *lowerer) hirBlock(block *hir.BlockStmt) {
	if block == nil {
		return
	}
	saved := clone(l.names)
	for _, statement := range block.Statements {
		if l.terminated() {
			l.fail("VX-M010", "unreachable statement in HIR block", statement.SourceSpan())
			continue
		}
		l.hirStmt(statement)
	}
	l.names = saved
}

func (l *lowerer) hirStmt(statement hir.Stmt) {
	if statement == nil || l.terminated() {
		return
	}
	switch node := statement.(type) {
	case *hir.BlockStmt:
		l.hirBlock(node)
	case *hir.LetStmt:
		value := -1
		if node.Value != nil {
			value = l.hirExpr(node.Value)
			if l.terminated() {
				return
			}
		}
		if node.Pattern != nil {
			if value < 0 {
				l.fail("VX-M007", "tuple binding requires an initializer", node.Span)
				return
			}
			l.bindHIRBindingPattern(node.Pattern, value, node.Mutable)
			return
		}
		slot := len(l.fn.Locals)
		l.fn.Locals = append(l.fn.Locals, mir.Local{Name: node.Name, Type: node.Type, Mutable: node.Mutable})
		l.names[node.Name] = slot
		if value >= 0 {
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: node.Type, Left: value, Right: -1, Slot: slot})
		}
	case *hir.ReturnStmt:
		value := -1
		if node.Value != nil {
			value = l.hirExpr(node.Value)
			if l.terminated() {
				return
			}
		}
		l.emitDefers()
		l.term(mir.Terminator{Op: mir.TermReturn, Value: value, Then: -1, Else: -1})
	case *hir.ExprStmt:
		l.hirExpr(node.Value)
	case *hir.AssignStmt:
		switch target := node.Target.(type) {
		case *hir.NameExpr:
			slot, ok := l.names[target.Name]
			if !ok {
				l.fail("VX-M004", "unknown local '"+target.Name+"'", node.Span)
				return
			}
			var old int
			if node.Operator != lexer.Equal {
				old = l.value()
				l.emit(mir.Instruction{Dest: old, Op: mir.OpLoad, Type: node.Type, Slot: slot, Left: -1, Right: -1})
			}
			value := l.hirExpr(node.Value)
			if l.terminated() {
				return
			}
			if node.Operator != lexer.Equal {
				combined := l.value()
				l.emit(mir.Instruction{Dest: combined, Op: mir.OpBinary, Type: node.Type, Left: old, Right: value, Text: compoundBase(node.Operator)})
				value = combined
			}
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: node.Type, Left: value, Right: -1, Slot: slot})
		case *hir.FieldExpr, *hir.UnaryExpr:
			reference, owner := l.hirAddressableField(node.Target, true)
			if reference < 0 || l.terminated() {
				return
			}
			var old int
			if node.Operator != lexer.Equal {
				old = l.value()
				l.emit(mir.Instruction{Dest: old, Op: mir.OpDeref, Type: node.Type, Left: reference, Slot: -1})
			}
			value := l.hirExpr(node.Value)
			if l.terminated() {
				return
			}
			if node.Operator != lexer.Equal {
				combined := l.value()
				l.emit(mir.Instruction{Dest: combined, Op: mir.OpBinary, Type: node.Type, Left: old, Right: value, Text: compoundBase(node.Operator)})
				value = combined
			}
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpDerefStore, Type: node.Type, Left: reference, Right: value, Slot: -1})
			if owner >= 0 {
				l.emit(mir.Instruction{Dest: -1, Op: mir.OpKeepAlive, Type: "void", Left: owner, Right: -1, Slot: -1})
			}
		case *hir.IndexExpr:
			objectType := target.Object.ExprType()
			if elementType, mutable, isSlice := lowerSliceTypeParts(objectType); isSlice {
				if !mutable {
					l.fail("VX-M011", "indexed assignment requires a mutable slice", node.Span)
					return
				}
				slice := l.hirExpr(target.Object)
				if l.terminated() {
					return
				}
				index := l.hirExpr(target.Index)
				if l.terminated() {
					return
				}
				checked := l.value()
				l.emit(mir.Instruction{Dest: checked, Op: mir.OpIndex, Type: elementType, Left: slice, Right: index})
				value := checked
				if node.Operator != lexer.Equal {
					right := l.hirExpr(node.Value)
					if l.terminated() {
						return
					}
					combined := l.value()
					l.emit(mir.Instruction{Dest: combined, Op: mir.OpBinary, Type: elementType, Left: checked, Right: right, Text: compoundBase(node.Operator)})
					value = combined
				} else {
					value = l.hirExpr(node.Value)
					if l.terminated() {
						return
					}
				}
				l.emit(mir.Instruction{Dest: -1, Op: mir.OpSliceStore, Type: elementType, Slot: -1, Left: slice, Right: index, Args: []int{value}})
				return
			}
			name, isLocalArray := target.Object.(*hir.NameExpr)
			if !isLocalArray {
				l.fail("VX-M003", "indexed assignment requires a local array", node.Span)
				return
			}
			index := l.hirExpr(target.Index)
			if l.terminated() {
				return
			}
			slot, exists := l.names[name.Name]
			if !exists || slot < 0 || slot >= len(l.fn.Locals) {
				l.fail("VX-M004", "unknown local '"+name.Name+"'", name.Span)
				return
			}
			_, elementType, isArray := lowerArrayParts(l.fn.Locals[slot].Type)
			if !isArray {
				l.fail("VX-M003", "indexed assignment requires an array local", node.Span)
				return
			}
			array := l.value()
			l.emit(mir.Instruction{Dest: array, Op: mir.OpLoad, Type: l.fn.Locals[slot].Type, Slot: slot, Left: -1, Right: -1})
			checked := l.value()
			l.emit(mir.Instruction{Dest: checked, Op: mir.OpIndex, Type: elementType, Left: array, Right: index})
			value := checked
			if node.Operator != lexer.Equal {
				right := l.hirExpr(node.Value)
				if l.terminated() {
					return
				}
				combined := l.value()
				l.emit(mir.Instruction{Dest: combined, Op: mir.OpBinary, Type: elementType, Left: checked, Right: right, Text: compoundBase(node.Operator)})
				value = combined
			} else {
				value = l.hirExpr(node.Value)
				if l.terminated() {
					return
				}
			}
			l.emit(mir.Instruction{Dest: -1, Op: mir.OpIndexStore, Type: elementType, Slot: slot, Left: index, Right: value})
		default:
			l.fail("VX-M008", "unsupported HIR assignment target", node.Span)
		}
	case *hir.IfStmt:
		condition := l.hirExpr(node.Condition)
		if l.terminated() {
			return
		}
		pred := l.current
		thenID := l.newBlock()
		elseID := l.newBlock()
		join := l.newBlock()
		l.current = pred
		l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: thenID, Else: elseID})
		live := false
		l.current = thenID
		l.hirBlock(node.Then)
		if !l.terminated() {
			l.term(mir.Terminator{Op: mir.TermBranch, Then: join, Else: -1, Value: -1})
			live = true
		}
		l.current = elseID
		if node.Else != nil {
			l.hirStmt(node.Else)
		}
		if !l.terminated() {
			l.term(mir.Terminator{Op: mir.TermBranch, Then: join, Else: -1, Value: -1})
			live = true
		}
		l.current = join
		if !live {
			l.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
		}
	case *hir.MatchStmt:
		l.hirMatchStatement(node)
	case *hir.WhileStmt:
		pred := l.current
		head := l.newBlock()
		exit := l.newBlock()
		l.current = pred
		l.term(mir.Terminator{Op: mir.TermBranch, Then: head, Else: -1, Value: -1})
		l.current = head
		condition := l.hirExpr(node.Condition)
		if l.terminated() {
			l.current = exit
			l.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
			return
		}
		body := l.newBlock()
		l.current = head
		l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: body, Else: exit})
		l.loops = append(l.loops, loopTarget{head: head, exit: exit, continueNeedsPoll: true})
		l.current = body
		l.hirBlock(node.Body)
		if !l.terminated() {
			l.loopPoll()
			l.term(mir.Terminator{Op: mir.TermBranch, Then: head, Else: -1, Value: -1})
		}
		l.loops = l.loops[:len(l.loops)-1]
		l.current = exit
	case *hir.LoopStmt:
		pred := l.current
		head := l.newBlock()
		exit := l.newBlock()
		l.current = pred
		l.term(mir.Terminator{Op: mir.TermBranch, Then: head, Else: -1, Value: -1})
		l.loops = append(l.loops, loopTarget{head: head, exit: exit, continueNeedsPoll: true})
		l.current = head
		l.hirBlock(node.Body)
		if !l.terminated() {
			l.loopPoll()
			l.term(mir.Terminator{Op: mir.TermBranch, Then: head, Else: -1, Value: -1})
		}
		l.loops = l.loops[:len(l.loops)-1]
		l.current = exit
	case *hir.ForRangeStmt:
		start := l.hirExpr(node.Start)
		if l.terminated() {
			return
		}
		end := l.hirExpr(node.End)
		if l.terminated() {
			return
		}
		slot := len(l.fn.Locals)
		l.fn.Locals = append(l.fn.Locals, mir.Local{Name: node.Name, Type: node.Type})
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: node.Type, Slot: slot, Left: start, Right: -1})
		savedNames := clone(l.names)
		l.names[node.Name] = slot
		pred := l.current
		head := l.newBlock()
		body := l.newBlock()
		step := l.newBlock()
		exit := l.newBlock()
		l.current = pred
		l.term(mir.Terminator{Op: mir.TermBranch, Then: head, Else: -1, Value: -1})
		l.current = head
		index := l.value()
		l.emit(mir.Instruction{Dest: index, Op: mir.OpLoad, Type: node.Type, Slot: slot, Left: -1, Right: -1})
		condition := l.value()
		comparison := "<"
		if node.Inclusive {
			comparison = "<="
		}
		l.emit(mir.Instruction{Dest: condition, Op: mir.OpBinary, Type: "bool", Left: index, Right: end, Text: comparison})
		l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: body, Else: exit})
		l.loops = append(l.loops, loopTarget{head: step, exit: exit})
		l.current = body
		l.hirBlock(node.Body)
		if !l.terminated() {
			l.term(mir.Terminator{Op: mir.TermBranch, Then: step, Else: -1, Value: -1})
		}
		l.current = step
		if node.Inclusive {
			atEnd := l.value()
			l.emit(mir.Instruction{Dest: atEnd, Op: mir.OpBinary, Type: "bool", Left: index, Right: end, Text: "=="})
			increment := l.newBlock()
			l.current = step
			l.term(mir.Terminator{Op: mir.TermCondBranch, Value: atEnd, Then: exit, Else: increment})
			l.current = increment
		}
		one := l.value()
		l.emit(mir.Instruction{Dest: one, Op: mir.OpConst, Type: node.Type, Text: "1", Slot: -1, Left: -1, Right: -1})
		next := l.value()
		l.emit(mir.Instruction{Dest: next, Op: mir.OpBinary, Type: node.Type, Left: index, Right: one, Text: "+"})
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: node.Type, Slot: slot, Left: next, Right: -1})
		l.loopPoll()
		l.term(mir.Terminator{Op: mir.TermBranch, Then: head, Else: -1, Value: -1})
		l.loops = l.loops[:len(l.loops)-1]
		l.current = exit
		l.names = savedNames
	case *hir.ForEachStmt:
		iterableType := node.IterableType
		iterable := l.hirExpr(node.Iterable)
		if l.terminated() {
			return
		}
		length := l.value()
		elementType := ""
		if arrayLength, element, isArray := lowerArrayParts(iterableType); isArray {
			elementType = element
			l.emit(mir.Instruction{Dest: length, Op: mir.OpConst, Type: "i64", Text: strconv.Itoa(arrayLength), Left: -1, Right: -1, Slot: -1})
		} else if element, _, isSlice := lowerSliceTypeParts(iterableType); isSlice {
			elementType = element
			l.emit(mir.Instruction{Dest: length, Op: mir.OpSliceLen, Type: "i64", Left: iterable, Right: -1, Slot: -1})
		} else {
			l.fail("VX-M007", "for-in iteration requires an array or slice", node.Iterable.SourceSpan())
			return
		}
		indexSlot := len(l.fn.Locals)
		l.fn.Locals = append(l.fn.Locals, mir.Local{Name: "$for.index." + strconv.Itoa(indexSlot), Type: "i64", Mutable: true})
		itemSlot := len(l.fn.Locals)
		l.fn.Locals = append(l.fn.Locals, mir.Local{Name: node.Name, Type: elementType})
		zero := l.value()
		l.emit(mir.Instruction{Dest: zero, Op: mir.OpConst, Type: "i64", Text: "0", Slot: -1, Left: -1, Right: -1})
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: "i64", Slot: indexSlot, Left: zero, Right: -1})
		savedNames := clone(l.names)
		l.names[node.Name] = itemSlot
		pred := l.current
		head := l.newBlock()
		body := l.newBlock()
		step := l.newBlock()
		exit := l.newBlock()
		l.current = pred
		l.term(mir.Terminator{Op: mir.TermBranch, Then: head, Else: -1, Value: -1})
		l.current = head
		index := l.value()
		l.emit(mir.Instruction{Dest: index, Op: mir.OpLoad, Type: "i64", Slot: indexSlot, Left: -1, Right: -1})
		condition := l.value()
		l.emit(mir.Instruction{Dest: condition, Op: mir.OpBinary, Type: "bool", Left: index, Right: length, Text: "<"})
		l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: body, Else: exit})
		l.loops = append(l.loops, loopTarget{head: step, exit: exit})
		l.current = body
		item := l.value()
		l.emit(mir.Instruction{Dest: item, Op: mir.OpIndex, Type: elementType, Left: iterable, Right: index})
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: elementType, Slot: itemSlot, Left: item, Right: -1})
		l.hirBlock(node.Body)
		if !l.terminated() {
			l.term(mir.Terminator{Op: mir.TermBranch, Then: step, Else: -1, Value: -1})
		}
		l.current = step
		one := l.value()
		l.emit(mir.Instruction{Dest: one, Op: mir.OpConst, Type: "i64", Text: "1", Slot: -1, Left: -1, Right: -1})
		next := l.value()
		l.emit(mir.Instruction{Dest: next, Op: mir.OpBinary, Type: "i64", Left: index, Right: one, Text: "+"})
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: "i64", Slot: indexSlot, Left: next, Right: -1})
		l.loopPoll()
		l.term(mir.Terminator{Op: mir.TermBranch, Then: head, Else: -1, Value: -1})
		l.loops = l.loops[:len(l.loops)-1]
		l.current = exit
		l.names = savedNames
	case *hir.BreakStmt:
		if len(l.loops) == 0 {
			l.fail("VX-M010", "break has no loop target", node.Span)
			return
		}
		l.term(mir.Terminator{Op: mir.TermBranch, Then: l.loops[len(l.loops)-1].exit, Else: -1, Value: -1})
	case *hir.DeferStmt:
		deferred := l.deferBySpan[node.Span]
		if deferred == nil || node.Call == nil {
			l.fail("VX-M012", "defer call was not prepared for HIR lowering", node.Span)
			return
		}
		callee := -1
		if deferred.indirect {
			callee = l.hirExpr(node.Call.Callee)
			if l.terminated() {
				return
			}
		}
		arguments := make([]int, 0, len(node.Call.Arguments))
		for _, argument := range node.Call.Arguments {
			value := l.hirExpr(argument)
			if l.terminated() {
				return
			}
			arguments = append(arguments, value)
		}
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpDeferPush, Safepoint: true, Type: "void", Callee: deferred.callee, Left: callee, Right: -1, Slot: deferred.id, Args: arguments})
	case *hir.ContinueStmt:
		if len(l.loops) == 0 {
			l.fail("VX-M010", "continue has no loop target", node.Span)
			return
		}
		loop := l.loops[len(l.loops)-1]
		if loop.continueNeedsPoll {
			l.loopPoll()
		}
		l.term(mir.Terminator{Op: mir.TermBranch, Then: loop.head, Else: -1, Value: -1})
	default:
		l.fail("VX-M099", "unsupported HIR statement", statement.SourceSpan())
	}
}

func hirPatternHasBinding(pattern *hir.BindingPattern) bool {
	if pattern == nil {
		return false
	}
	if !pattern.Struct && len(pattern.Elements) == 0 {
		return pattern.Name != "" && pattern.Name != "_"
	}
	for index := range pattern.Elements {
		if hirPatternHasBinding(&pattern.Elements[index]) {
			return true
		}
	}
	for index := range pattern.Fields {
		if hirPatternHasBinding(&pattern.Fields[index].Pattern) {
			return true
		}
	}
	return false
}

func (l *lowerer) bindHIRBindingPattern(pattern *hir.BindingPattern, value int, mutable bool) {
	if pattern == nil {
		l.fail("VX-M007", "missing destructuring binding pattern", source.Span{})
		return
	}
	if pattern.Struct {
		for index := range pattern.Fields {
			field := &pattern.Fields[index]
			if !hirPatternHasBinding(&field.Pattern) {
				continue
			}
			extracted := l.value()
			l.emit(mir.Instruction{Dest: extracted, Op: mir.OpField, Type: field.Pattern.Type, Left: value, Slot: field.Index})
			l.bindHIRBindingPattern(&field.Pattern, extracted, mutable)
		}
		return
	}
	if len(pattern.Elements) == 0 {
		if pattern.Name == "" || pattern.Name == "_" {
			return
		}
		slot := len(l.fn.Locals)
		l.fn.Locals = append(l.fn.Locals, mir.Local{Name: pattern.Name, Type: pattern.Type, Mutable: mutable})
		l.names[pattern.Name] = slot
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: pattern.Type, Left: value, Right: -1, Slot: slot})
		return
	}
	for index := range pattern.Elements {
		child := &pattern.Elements[index]
		if !hirPatternHasBinding(child) {
			continue
		}
		extracted := l.value()
		l.emit(mir.Instruction{Dest: extracted, Op: mir.OpField, Type: child.Type, Left: value, Slot: index})
		l.bindHIRBindingPattern(child, extracted, mutable)
	}
}

func (l *lowerer) ifExpression(node *parser.IfExpr) int {
	return l.lowerIfExpression(l.typeOf(node), func() int { return l.expr(node.Condition) }, func() int { return l.blockExpression(node.Then) }, func() int { return l.blockExpression(node.Else) })
}

func (l *lowerer) lowerIfExpression(resultType string, lowerCondition, lowerThen, lowerElse func() int) int {
	condition := lowerCondition()
	if l.terminated() {
		return -1
	}
	resultSlot := len(l.fn.Locals)
	l.fn.Locals = append(l.fn.Locals, mir.Local{Name: "$if.result", Type: resultType, Mutable: true})
	pred := l.current
	thenID := l.newBlock()
	elseID := l.newBlock()
	join := l.newBlock()
	l.current = pred
	l.term(mir.Terminator{Op: mir.TermCondBranch, Value: condition, Then: thenID, Else: elseID})
	l.current = thenID
	thenValue := lowerThen()
	liveBranch := false
	if !l.terminated() {
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: resultType, Left: thenValue, Right: -1, Slot: resultSlot})
		l.term(mir.Terminator{Op: mir.TermBranch, Then: join, Else: -1, Value: -1})
		liveBranch = true
	}
	l.current = elseID
	elseValue := lowerElse()
	if !l.terminated() {
		l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: resultType, Left: elseValue, Right: -1, Slot: resultSlot})
		l.term(mir.Terminator{Op: mir.TermBranch, Then: join, Else: -1, Value: -1})
		liveBranch = true
	}
	l.current = join
	if !liveBranch {
		l.term(mir.Terminator{Op: mir.TermUnreachable, Value: -1, Then: -1, Else: -1})
		return -1
	}
	result := l.value()
	l.emit(mir.Instruction{Dest: result, Op: mir.OpLoad, Type: resultType, Slot: resultSlot, Left: -1, Right: -1})
	return result
}

func signedType(t string) bool { return strings.HasPrefix(t, "i") || t == "int" }

func negatedInteger(text string) (string, bool) {
	v := strings.ReplaceAll(text, "_", "")
	for _, suffix := range []string{"i128", "u128", "i64", "u64", "i32", "u32", "i16", "u16", "i8", "u8", "uint", "int"} {
		v = strings.TrimSuffix(v, suffix)
	}
	base := 10
	if strings.HasPrefix(v, "0x") || strings.HasPrefix(v, "0X") {
		base = 16
		v = v[2:]
	}
	if strings.HasPrefix(v, "0b") || strings.HasPrefix(v, "0B") {
		base = 2
		v = v[2:]
	}
	if strings.HasPrefix(v, "0o") || strings.HasPrefix(v, "0O") {
		base = 8
		v = v[2:]
	}
	n, ok := new(big.Int).SetString(v, base)
	if !ok || n.Sign() < 0 {
		return "", false
	}
	return n.Neg(n).String(), true
}

// shortCircuit preserves && and || evaluation order with explicit control flow.
func (l *lowerer) shortCircuit(operator lexer.Kind, typ string, lowerLeft, lowerRight func() int) int {
	left := lowerLeft()
	if l.terminated() {
		return -1
	}
	pred := l.current
	rhs, short, join := l.newBlock(), l.newBlock(), l.newBlock()
	if operator == lexer.AndAnd {
		l.current = pred
		l.term(mir.Terminator{Op: mir.TermCondBranch, Value: left, Then: rhs, Else: short})
	} else {
		l.current = pred
		l.term(mir.Terminator{Op: mir.TermCondBranch, Value: left, Then: short, Else: rhs})
	}
	slot := len(l.fn.Locals)
	l.fn.Locals = append(l.fn.Locals, mir.Local{Name: "$short", Type: "bool", Mutable: true})
	shortText := "false"
	if operator == lexer.OrOr {
		shortText = "true"
	}
	l.current = short
	sv := l.value()
	l.emit(mir.Instruction{Dest: sv, Op: mir.OpConst, Type: "bool", Text: shortText, Slot: -1, Left: -1, Right: -1})
	l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: "bool", Slot: slot, Left: sv, Right: -1})
	l.term(mir.Terminator{Op: mir.TermBranch, Then: join, Value: -1, Else: -1})
	l.current = rhs
	rv := lowerRight()
	if l.terminated() {
		l.current = join
		out := l.value()
		l.emit(mir.Instruction{Dest: out, Op: mir.OpLoad, Type: typ, Slot: slot, Left: -1, Right: -1})
		return out
	}
	l.emit(mir.Instruction{Dest: -1, Op: mir.OpStore, Type: "bool", Slot: slot, Left: rv, Right: -1})
	l.term(mir.Terminator{Op: mir.TermBranch, Then: join, Value: -1, Else: -1})
	l.current = join
	out := l.value()
	l.emit(mir.Instruction{Dest: out, Op: mir.OpLoad, Type: typ, Slot: slot, Left: -1, Right: -1})
	return out
}
