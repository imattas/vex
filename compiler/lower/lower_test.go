package lower

import (
	"os"
	"strings"
	"testing"
	"vex/compiler/hir"
	"vex/compiler/lexer"
	. "vex/compiler/mir"
	"vex/compiler/parser"
	"vex/compiler/sema"
	"vex/compiler/source"
)

func lowerSource(t *testing.T, text string) (*Module, []Diagnostic) {
	t.Helper()
	tokens, ld := lexer.Lex(source.New("test.vx", []byte(text)))
	if len(ld) > 0 {
		t.Fatalf("lex: %#v", ld)
	}
	p, pd := parser.Parse(tokens)
	if len(pd) > 0 {
		t.Fatalf("parse: %#v", pd)
	}
	st, sd := sema.Check(p)
	if len(sd) > 0 {
		t.Fatalf("sema: %#v", sd)
	}
	return Lower(p, st)
}

func TestBuildHIRPreservesTypedBinaryExpressionAndSpans(t *testing.T) {
	file := source.New("hir.vx", []byte("left + right"))
	left := &parser.NameExpr{Name: "left", Span: file.Span(0, 4)}
	right := &parser.NameExpr{Name: "right", Span: file.Span(7, 12)}
	expression := &parser.BinaryExpr{Left: left, Operator: lexer.Plus, Right: right, Span: file.Span(0, 12)}
	types := &sema.Result{ExprTypes: map[parser.Expr]sema.Type{
		left: {Name: "i32"}, right: {Name: "i32"}, expression: {Name: "i32"},
	}}

	hirExpression, supported := buildHIRExpr(expression, types)
	if !supported {
		t.Fatal("binary expression was not represented in HIR")
	}
	binary, ok := hirExpression.(*hir.BinaryExpr)
	if !ok {
		t.Fatalf("HIR expression has type %T, want *hir.BinaryExpr", hirExpression)
	}
	if binary.Type != "i32" || binary.Operator != lexer.Plus || binary.Span != file.Span(0, 12) {
		t.Fatalf("binary HIR lost type, operator, or span: %+v", binary)
	}
	if binary.Left.ExprType() != "i32" || binary.Right.ExprType() != "i32" {
		t.Fatalf("binary HIR children lost resolved types: left=%q right=%q", binary.Left.ExprType(), binary.Right.ExprType())
	}
}

func TestBuildHIRPreservesShortCircuitAndLocalBorrowResolution(t *testing.T) {
	left := &parser.LiteralExpr{Kind: lexer.Integer, Text: "1"}
	right := &parser.LiteralExpr{Kind: lexer.Integer, Text: "2"}
	shortCircuit := &parser.BinaryExpr{Left: left, Operator: lexer.AndAnd, Right: right}
	borrowedName := &parser.NameExpr{Name: "value"}
	borrow := &parser.UnaryExpr{Operator: lexer.Ampersand, Mutable: true, Operand: borrowedName}
	fieldOwner := &parser.NameExpr{Name: "box"}
	borrowedField := &parser.FieldExpr{Object: fieldOwner, Name: "item"}
	fieldBorrow := &parser.UnaryExpr{Operator: lexer.Ampersand, Operand: borrowedField}
	temporaryValue := &parser.LiteralExpr{Kind: lexer.Integer, Text: "9"}
	temporaryBorrow := &parser.UnaryExpr{Operator: lexer.Ampersand, Mutable: true, Operand: temporaryValue}
	types := &sema.Result{ExprTypes: map[parser.Expr]sema.Type{
		left: {Name: "bool"}, right: {Name: "bool"}, shortCircuit: {Name: "bool"}, borrowedName: {Name: "i32"}, borrow: {Name: "ref mut i32"}, fieldOwner: {Name: "Box"}, borrowedField: {Name: "i32"}, fieldBorrow: {Name: "ref i32"}, temporaryValue: {Name: "i32"}, temporaryBorrow: {Name: "ref mut i32"},
	}, FieldIndices: map[*parser.FieldExpr]int{borrowedField: 2}, BorrowedFields: map[*parser.UnaryExpr]bool{fieldBorrow: true}, BorrowedTemporaries: map[*parser.UnaryExpr]bool{temporaryBorrow: true}}
	shortCircuitHIR, supported := buildHIRExpr(shortCircuit, types)
	if !supported {
		t.Fatal("short-circuit expression was not represented in HIR")
	}
	binary, ok := shortCircuitHIR.(*hir.BinaryExpr)
	if !ok || binary.Operator != lexer.AndAnd || binary.Left.ExprType() != "bool" || binary.Right.ExprType() != "bool" {
		t.Fatalf("short-circuit HIR lost operator or typed operands: %#v", shortCircuitHIR)
	}
	result, supported := buildHIRExpr(borrow, types)
	borrowHIR, ok := result.(*hir.BorrowExpr)
	if !supported || !ok || borrowHIR.Name != "value" || !borrowHIR.Mutable || borrowHIR.Type != "ref mut i32" || borrowHIR.Span != borrow.Span {
		t.Fatalf("local borrow HIR lost resolved binding, capability, type or span: %#v", result)
	}
	result, supported = buildHIRExpr(fieldBorrow, types)
	fieldHIR, ok := result.(*hir.BorrowFieldExpr)
	if !supported || !ok || fieldHIR.Operand == nil || fieldHIR.Operand.SourceSpan() != borrowedField.Span || fieldHIR.Type != "ref i32" {
		t.Fatalf("field borrow HIR lost typed field path: %#v", result)
	}
	result, supported = buildHIRExpr(temporaryBorrow, types)
	temporaryHIR, ok := result.(*hir.BorrowTemporaryExpr)
	if !supported || !ok || temporaryHIR.Operand.ExprType() != "i32" || !temporaryHIR.Mutable || temporaryHIR.Type != "ref mut i32" {
		t.Fatalf("temporary borrow HIR lost spill operand or capability: %#v", result)
	}
}

func TestBuildHIRPreservesResolvedFieldAndIndexOperations(t *testing.T) {
	object := &parser.NameExpr{Name: "point"}
	field := &parser.FieldExpr{Object: object, Name: "x"}
	values := &parser.NameExpr{Name: "values"}
	index := &parser.LiteralExpr{Kind: lexer.Integer, Text: "0"}
	indexed := &parser.IndexExpr{Object: values, Index: index}
	types := &sema.Result{
		ExprTypes: map[parser.Expr]sema.Type{
			object: {Name: "ref Point"}, field: {Name: "i32"},
			values: {Name: "[2]i32"}, index: {Name: "i32"}, indexed: {Name: "i32"},
		},
		FieldIndices:      map[*parser.FieldExpr]int{field: 3},
		FieldDereferences: map[*parser.FieldExpr]bool{field: true},
	}

	fieldHIR, ok := buildHIRExpr(field, types)
	if !ok {
		t.Fatal("resolved field expression was not represented in HIR")
	}
	resolvedField, ok := fieldHIR.(*hir.FieldExpr)
	if !ok || resolvedField.Index != 3 || !resolvedField.Dereference || resolvedField.Object.ExprType() != "ref Point" {
		t.Fatalf("field HIR did not retain semantic access: %#v", fieldHIR)
	}
	indexHIR, ok := buildHIRExpr(indexed, types)
	if !ok {
		t.Fatal("index expression was not represented in HIR")
	}
	resolvedIndex, ok := indexHIR.(*hir.IndexExpr)
	if !ok || resolvedIndex.Object.ExprType() != "[2]i32" || resolvedIndex.Index.ExprType() != "i32" {
		t.Fatalf("index HIR lost typed operands: %#v", indexHIR)
	}
}

func TestBuildHIRPreservesDirectAndMethodCallResolution(t *testing.T) {
	callee := &parser.NameExpr{Name: "compute"}
	argument := &parser.LiteralExpr{Kind: lexer.Integer, Text: "4"}
	direct := &parser.CallExpr{Callee: callee, Arguments: []parser.Expr{argument}}
	receiver := &parser.NameExpr{Name: "counter"}
	method := &parser.CallExpr{Callee: &parser.FieldExpr{Object: receiver, Name: "add"}, Arguments: []parser.Expr{argument}}
	types := &sema.Result{
		ExprTypes: map[parser.Expr]sema.Type{
			callee: {Name: "fn(i32)->i32"}, argument: {Name: "i32"}, direct: {Name: "i32"},
			receiver: {Name: "Counter"}, method.Callee: {Name: "fn(i32)->i32"}, method: {Name: "i32"},
		},
		CallTargets: map[*parser.CallExpr]string{direct: "compute$specialized", method: "__method_add"},
		MethodCalls: map[*parser.CallExpr]sema.MethodCallInfo{method: {MethodKey: "Counter.add", Receiver: receiver}},
	}
	for _, item := range []struct {
		call   *parser.CallExpr
		callee string
		method bool
	}{{direct, "compute$specialized", false}, {method, "__method_add", true}} {
		converted, ok := buildHIRExpr(item.call, types)
		if !ok {
			t.Fatalf("%s call was not represented in HIR", item.callee)
		}
		call, ok := converted.(*hir.CallExpr)
		if !ok || call.Target != item.callee || call.HasReceiver != item.method || len(call.Arguments) != 1 {
			t.Fatalf("call HIR lost target, receiver, or arguments: %#v", converted)
		}
	}
}

func TestBuildHIRPreservesMathAndCheckedCastOperations(t *testing.T) {
	file := source.New("math-cast.vx", []byte("numeric.wrapping_add(value, 1) checked_cast::<i32>(value)"))
	value := &parser.NameExpr{Name: "value", Span: file.Span(21, 26)}
	literal := &parser.LiteralExpr{Kind: lexer.Integer, Text: "1", Span: file.Span(28, 29)}
	mathCall := &parser.CallExpr{Callee: &parser.FieldExpr{Object: &parser.NameExpr{Name: "numeric"}, Name: "wrapping_add"}, Arguments: []parser.Expr{value, literal}, Span: file.Span(0, 30)}
	castValue := &parser.NameExpr{Name: "value", Span: file.Span(50, 55)}
	castCall := &parser.CallExpr{Arguments: []parser.Expr{castValue}, Span: file.Span(31, 56)}
	types := &sema.Result{ExprTypes: map[parser.Expr]sema.Type{
		value: {Name: "i8"}, literal: {Name: "i8"}, mathCall: {Name: "i8"}, castValue: {Name: "f64"}, castCall: {Name: "Option<i32>"},
	}, CallTargets: map[*parser.CallExpr]string{mathCall: "math.wrapping_add", castCall: "checked_cast:i32"}}
	mathHIR, ok := buildHIRExpr(mathCall, types)
	if !ok {
		t.Fatal("math operation was not represented in HIR")
	}
	math, ok := mathHIR.(*hir.MathExpr)
	if !ok || math.Operation != "wrapping_add" || math.ExprType() != "i8" || len(math.Arguments) != 2 || math.SourceSpan() != mathCall.Span {
		t.Fatalf("math HIR lost its resolved operation, type, operands, or span: %#v", mathHIR)
	}
	castHIR, ok := buildHIRExpr(castCall, types)
	if !ok {
		t.Fatal("checked cast was not represented in HIR")
	}
	cast, ok := castHIR.(*hir.CheckedCastExpr)
	if !ok || cast.Target != "i32" || cast.ExprType() != "Option<i32>" || cast.Value.ExprType() != "f64" || cast.SourceSpan() != castCall.Span {
		t.Fatalf("checked-cast HIR lost its target, types, operand, or span: %#v", castHIR)
	}
}

func TestBuildHIRPreservesResolvedTestingIntrinsicWithoutCalleeValue(t *testing.T) {
	file := source.New("hir-testing-intrinsic.vx", []byte("module hir_testing_intrinsic\nimport \"std/testing\"\nfn check() { testing.assert(true) }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	function := program.Declarations[0].(*parser.Function)
	statement := function.Body.Statements[0].(*parser.ExprStmt)
	callExpression := statement.Value.(*parser.CallExpr)
	converted, ok := buildHIRExpr(callExpression, typed)
	if !ok {
		t.Fatal("resolved testing intrinsic was not represented in HIR")
	}
	call, ok := converted.(*hir.CallExpr)
	if !ok || call.Target != "testing.assert" || call.Callee != nil || len(call.Arguments) != 1 {
		t.Fatalf("intrinsic HIR lost direct target or argument: %#v", converted)
	}
	module, lowerDiagnostics := Lower(program, typed)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("lower diagnostics: %+v; module: %#v", lowerDiagnostics, module)
	}
	found := false
	for _, block := range module.Functions[0].Blocks {
		for _, instruction := range block.Instructions {
			found = found || instruction.Op == OpCall && instruction.Callee == "testing.assert"
		}
	}
	if !found {
		t.Fatal("testing intrinsic did not lower through the resolved HIR call target")
	}
}

func TestBuildHIRPreservesOptionalSliceBoundsAndViewType(t *testing.T) {
	values := &parser.NameExpr{Name: "values"}
	start := &parser.LiteralExpr{Kind: lexer.Integer, Text: "1"}
	slice := &parser.SliceExpr{Object: values, Start: start}
	types := &sema.Result{ExprTypes: map[parser.Expr]sema.Type{
		values: {Name: "[3]i32"}, start: {Name: "i32"}, slice: {Name: "[]i32"},
	}}
	converted, ok := buildHIRExpr(slice, types)
	if !ok {
		t.Fatal("slice expression was not represented in HIR")
	}
	view, ok := converted.(*hir.SliceExpr)
	if !ok || view.Type != "[]i32" || view.Object.ExprType() != "[3]i32" || view.Start.ExprType() != "i32" || view.End != nil {
		t.Fatalf("slice HIR lost its view type or optional bounds: %#v", converted)
	}
}

func TestBuildHIRCarriesResolvedPropagationEdges(t *testing.T) {
	value := &parser.NameExpr{Name: "result"}
	propagate := &parser.PropagateExpr{Value: value}
	types := &sema.Result{
		ExprTypes: map[parser.Expr]sema.Type{value: {Name: "Result<i32,str>"}, propagate: {Name: "i32"}},
		Propagations: map[*parser.PropagateExpr]sema.PropagationInfo{
			propagate: {SourceType: "Result<i32,str>", TargetType: "Result<u64,str>", SuccessTag: 0, FailureTag: 1, SuccessField: 0, FailureField: 0, PayloadType: "i32"},
		},
		Enums: map[string]*parser.EnumDecl{
			"Result<i32,str>": {Variants: []parser.EnumVariant{{Fields: []parser.EnumField{{Type: "i32"}}}, {Fields: []parser.EnumField{{Type: "str"}}}}},
			"Result<u64,str>": {Variants: []parser.EnumVariant{{Fields: []parser.EnumField{{Type: "u64"}}}, {Fields: []parser.EnumField{{Type: "str"}}}}},
		},
	}
	converted, ok := buildHIRExpr(propagate, types)
	if !ok {
		t.Fatal("propagation expression was not represented in HIR")
	}
	expression, ok := converted.(*hir.PropagateExpr)
	if !ok || expression.SourceType != "Result<i32,str>" || expression.TargetType != "Result<u64,str>" || expression.SuccessTag != 0 || expression.FailureTag != 1 || expression.PayloadType != "i32" || expression.FailurePayloadType != "str" || !expression.TargetFailureHasPayload {
		t.Fatalf("propagation HIR lost semantic edge or payload data: %#v", converted)
	}
}

func TestBuildHIROrdersResolvedNamedAggregateFields(t *testing.T) {
	first := &parser.LiteralExpr{Kind: lexer.Integer, Text: "1"}
	second := &parser.LiteralExpr{Kind: lexer.Integer, Text: "2"}
	point := &parser.StructLiteralExpr{Type: "Point", Fields: []parser.StructLiteralField{{Name: "y", Value: second}, {Name: "x", Value: first}}}
	types := &sema.Result{
		ExprTypes: map[parser.Expr]sema.Type{first: {Name: "i32"}, second: {Name: "i32"}, point: {Name: "Point"}},
		Structs:   map[string]*parser.StructDecl{"Point": {Name: "Point", Fields: []parser.StructField{{Name: "x", Type: "i32"}, {Name: "y", Type: "i32"}}}},
	}
	converted, ok := buildHIRExpr(point, types)
	if !ok {
		t.Fatal("named struct literal was not represented in HIR")
	}
	aggregate, ok := converted.(*hir.AggregateExpr)
	if !ok || aggregate.Kind != hir.Struct || len(aggregate.Elements) != 2 || aggregate.Elements[0].(*hir.LiteralExpr).Text != "1" || aggregate.Elements[1].(*hir.LiteralExpr).Text != "2" {
		t.Fatalf("struct HIR did not use declared field order: %#v", converted)
	}
}

func TestBuildHIRRepresentsEnumConstructorCalls(t *testing.T) {
	file := source.New("hir-enum-constructors.vx", []byte("module hir_enum_constructors\nenum Maybe { None, Some(i32) }\nfn some() -> Maybe { return Maybe.Some(42) }\nfn none() -> Maybe { return Maybe.None() }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	for index, want := range []struct {
		tag      int
		payloads int
	}{{tag: 1, payloads: 1}, {tag: 0, payloads: 0}} {
		function := program.Declarations[index+1].(*parser.Function)
		returned := function.Body.Statements[0].(*parser.ReturnStmt)
		converted, ok := buildHIRExpr(returned.Value, typed)
		if !ok {
			t.Fatalf("%s constructor call was not represented in HIR", function.Name)
		}
		aggregate, ok := converted.(*hir.AggregateExpr)
		if !ok || aggregate.Kind != hir.EnumPayload || aggregate.Type != "Maybe" || aggregate.Tag != want.tag || len(aggregate.Elements) != want.payloads {
			t.Fatalf("%s constructor HIR = %#v, want enum payload tag %d with %d fields", function.Name, converted, want.tag, want.payloads)
		}
	}
	module, lowerDiagnostics := Lower(program, typed)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("lower diagnostics: %+v; module: %#v", lowerDiagnostics, module.Functions[1])
	}
	constructors := 0
	for _, function := range module.Functions {
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpEnumConstruct || instruction.Op == OpEnumConst {
					constructors++
				}
			}
		}
	}
	if constructors != 2 {
		t.Fatalf("enum constructor calls lowered to %d constructor instructions, want 2", constructors)
	}
}

func TestBuildHIRRejectsIllTypedEnumConstructorCall(t *testing.T) {
	file := source.New("hir-invalid-enum-constructor.vx", []byte("module hir_invalid_enum_constructor\nenum Maybe { Some(i32) }\nfn invalid() -> Maybe { return Maybe.Some() }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, diagnostics := sema.Check(program)
	if len(diagnostics) == 0 {
		t.Fatal("semantic analysis accepted enum constructor with missing payload")
	}
	function := program.Declarations[1].(*parser.Function)
	returned := function.Body.Statements[0].(*parser.ReturnStmt)
	if _, ok := buildHIRExpr(returned.Value, typed); ok {
		t.Fatal("ill-typed enum constructor call was represented in HIR")
	}
}

func TestBuildHIRPreservesInterpolatedStringSegments(t *testing.T) {
	value := &parser.LiteralExpr{Kind: lexer.Integer, Text: "7"}
	expression := &parser.InterpolatedStringExpr{Segments: []parser.InterpolatedStringSegment{
		{Text: "value="}, {Value: value}, {Text: "!"},
	}}
	types := &sema.Result{ExprTypes: map[parser.Expr]sema.Type{value: {Name: "i32"}, expression: {Name: "str"}}}
	converted, ok := buildHIRExpr(expression, types)
	if !ok {
		t.Fatal("interpolated string was not represented in HIR")
	}
	interpolation, ok := converted.(*hir.InterpolatedStringExpr)
	if !ok || len(interpolation.Segments) != 3 || interpolation.Segments[0].Text != "value=" || interpolation.Segments[1].Value.ExprType() != "i32" || interpolation.Segments[2].Text != "!" {
		t.Fatalf("interpolated string HIR lost segment order or type: %#v", converted)
	}
}

func TestBuildHIRPreservesCustomDisplayTarget(t *testing.T) {
	file := source.New("hir-display.vx", []byte(`module hir_display
interface Display { fn display(self: ref Self) -> str }
struct Point { x: i32 }
impl Point { fn display(self: ref Point) -> str { return "point" } }
fn render(point: Point) -> str { return f"value={point}" }
`))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	function := program.Declarations[3].(*parser.Function)
	returned := function.Body.Statements[0].(*parser.ReturnStmt)
	converted, ok := buildHIRExpr(returned.Value, typed)
	if !ok {
		t.Fatal("custom Display interpolation was not represented in HIR")
	}
	interpolation := converted.(*hir.InterpolatedStringExpr)
	if got, want := interpolation.Segments[1].DisplayTarget, sema.MethodSymbol("Point", "display"); got != want {
		t.Fatalf("HIR Display target = %q, want %q", got, want)
	}
}

func TestBuildHIRPreservesTypedConditionalBranches(t *testing.T) {
	condition := &parser.LiteralExpr{Kind: lexer.Identifier, Text: "true"}
	thenValue := &parser.LiteralExpr{Kind: lexer.Integer, Text: "1"}
	elseValue := &parser.LiteralExpr{Kind: lexer.Integer, Text: "2"}
	expression := &parser.IfExpr{
		Condition: condition,
		Then:      &parser.BlockExpr{Value: thenValue},
		Else:      &parser.BlockExpr{Value: elseValue},
	}
	types := &sema.Result{ExprTypes: map[parser.Expr]sema.Type{
		condition: {Name: "bool"}, thenValue: {Name: "i32"}, elseValue: {Name: "i32"}, expression: {Name: "i32"},
	}}
	converted, ok := buildHIRExpr(expression, types)
	if !ok {
		t.Fatal("statement-free if expression was not represented in HIR")
	}
	conditional, ok := converted.(*hir.IfExpr)
	if !ok || conditional.Type != "i32" || conditional.Condition.ExprType() != "bool" || conditional.Then.ExprType() != "i32" || conditional.Else.ExprType() != "i32" {
		t.Fatalf("conditional HIR lost typed branches: %#v", converted)
	}
}

func TestBuildHIRPreservesStatementBearingIfExpressionArms(t *testing.T) {
	file := source.New("hir-if-blocks.vx", []byte("module hir_if_blocks\nfn choose(flag: bool) -> int { let selected = if flag { let value = 40; value + 2 } else { let fallback = 0; fallback }; return selected }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	function := program.Declarations[0].(*parser.Function)
	binding := function.Body.Statements[0].(*parser.LetStmt)
	converted, ok := buildHIRExpr(binding.Value, typed)
	if !ok {
		t.Fatal("statement-bearing if expression was not represented in HIR")
	}
	conditional, ok := converted.(*hir.IfExpr)
	if !ok || conditional.Type != "int" {
		t.Fatalf("conditional HIR lost result type: %#v", converted)
	}
	thenBlock, thenOK := conditional.Then.(*hir.BlockExpr)
	elseBlock, elseOK := conditional.Else.(*hir.BlockExpr)
	if !thenOK || !elseOK || len(thenBlock.Statements) != 1 || len(elseBlock.Statements) != 1 || thenBlock.Value.ExprType() != "int" || elseBlock.Value.ExprType() != "int" {
		t.Fatalf("conditional HIR lost arm statements or trailing values: then=%#v else=%#v", conditional.Then, conditional.Else)
	}
}

func TestLowerStatementBearingIfExpressionInsideHIRClosure(t *testing.T) {
	module, diagnostics := lowerSource(t, `module hir_if_blocks
fn run() -> int {
    let choose = fn(flag: bool) -> int {
        let selected = if flag { let local = 40; local + 2 } else { let fallback = 0; fallback }
        return selected
    }
    return choose(true)
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("statement-bearing if closure lowering diagnostics: %+v", diagnostics)
	}
	for _, function := range module.Functions {
		if !strings.HasPrefix(function.Name, "__vex_closure_") {
			continue
		}
		locals := map[string]bool{}
		hasBranch := false
		for _, local := range function.Locals {
			locals[local.Name] = true
		}
		for _, block := range function.Blocks {
			if block.Terminator.Op == TermCondBranch {
				hasBranch = true
			}
		}
		if !locals["local"] || !locals["fallback"] || !locals["selected"] || !hasBranch {
			t.Fatalf("statement-bearing if closure MIR: locals=%v conditional branch=%t", locals, hasBranch)
		}
		return
	}
	t.Fatal("statement-bearing if closure function missing from MIR")
}

func TestIfArmWithDeferredNestedClosureLowersThroughHIR(t *testing.T) {
	text := `module defer_if_fallback
fn cleanup() {}
fn choose(flag: bool) -> int {
    return if flag { let callback = fn() { defer cleanup() }; 1 } else { 0 }
}
`
	file := source.New("defer-if-fallback.vx", []byte(text))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	choose := program.Declarations[1].(*parser.Function)
	returnStatement := choose.Body.Statements[0].(*parser.ReturnStmt)
	if _, ok := buildHIRExpr(returnStatement.Value, typed); !ok {
		t.Fatal("if arm with a nested defer-containing closure was not represented in HIR")
	}
	module, diagnostics := Lower(program, typed)
	if len(diagnostics) != 0 {
		t.Fatalf("AST fallback lowering diagnostics: %+v", diagnostics)
	}
	deferPush := false
	for _, function := range module.Functions {
		if !strings.HasPrefix(function.Name, "__vex_closure_") {
			continue
		}
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpDeferPush {
					deferPush = true
				}
			}
		}
	}
	if !deferPush {
		t.Fatal("HIR lowering lost the deferred call from the nested closure")
	}
}

func TestIfExpressionArmsWithDeferredNestedClosureLowerThroughHIR(t *testing.T) {
	module, diagnostics := lowerSource(t, `module defer_expression_hir
fn cleanup(value: i32) {}
fn choose(flag: bool) -> i32 {
    return if flag { let callback = fn() { defer cleanup(1) }; 10 } else { 20 }
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("deferred expression-arm lowering diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("deferred expression-arm MIR verification diagnostics: %+v", diagnostics)
	}
	for _, function := range module.Functions {
		if !strings.HasPrefix(function.Name, "__vex_closure_") {
			continue
		}
		pushes, runs := 0, 0
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				switch instruction.Op {
				case OpDeferPush:
					pushes++
				case OpDeferRun:
					runs++
				}
			}
		}
		if len(function.DeferSites) != 1 || pushes != 1 || runs != 1 {
			t.Fatalf("nested closure defer sites/pushes/runs = %d/%d/%d; want 1/1/1", len(function.DeferSites), pushes, runs)
		}
		return
	}
	t.Fatal("deferred nested closure missing from MIR")
}
func TestClosureWithDeferIsRepresentedAndLoweredInHIR(t *testing.T) {
	text := `module closure_defer_hir
fn cleanup(value: i32) {}
fn make(value: i32, enabled: bool) { let callback = fn() { if enabled { defer cleanup(value); return } } }
`
	tokens, lexDiagnostics := lexer.Lex(source.New("closure-defer-hir.vx", []byte(text)))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	makeFunction := program.Declarations[1].(*parser.Function)
	let := makeFunction.Body.Statements[0].(*parser.LetStmt)
	converted, ok := buildHIRExpr(let.Value, typed)
	if !ok {
		t.Fatal("defer-containing closure body was not represented in HIR")
	}
	closureHIR, ok := converted.(*hir.ClosureExpr)
	if !ok || len(closureHIR.Body.Statements) != 1 {
		t.Fatalf("closure HIR body = %#v", converted)
	}
	conditional, ok := closureHIR.Body.Statements[0].(*hir.IfStmt)
	if !ok || len(conditional.Then.Statements) != 2 {
		t.Fatalf("closure HIR conditional defer body = %#v", closureHIR.Body.Statements[0])
	}
	if _, ok := conditional.Then.Statements[0].(*hir.DeferStmt); !ok {
		t.Fatalf("nested closure HIR defer statement = %T", conditional.Then.Statements[0])
	}
	module, diagnostics := Lower(program, typed)
	if len(diagnostics) != 0 {
		t.Fatalf("lower diagnostics: %+v", diagnostics)
	}
	for _, function := range module.Functions {
		if !strings.HasPrefix(function.Name, "__vex_closure_") {
			continue
		}
		if len(function.DeferSites) != 1 {
			t.Fatalf("closure defer sites = %+v; want one direct cleanup site", function.DeferSites)
		}
		if function.DeferSites[0].Indirect || function.DeferSites[0].Callee != "cleanup" || len(function.DeferSites[0].ArgumentTypes) != 1 || function.DeferSites[0].ArgumentTypes[0] != "i32" {
			t.Fatalf("closure defer site did not preserve its direct target and argument type: %+v", function.DeferSites[0])
		}
		var pushes, runs int
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				switch instruction.Op {
				case OpDeferPush:
					if instruction.Callee != "cleanup" || instruction.Slot != 0 || len(instruction.Args) != 1 {
						t.Fatalf("direct closure defer push = %+v", instruction)
					}
					pushes++
				case OpDeferRun:
					runs++
				}
			}
		}
		if pushes != 1 || runs != 2 {
			t.Fatalf("closure defer MIR has %d pushes and %d runs; want one push and cleanup on return and fallthrough", pushes, runs)
		}
		return
	}
	t.Fatal("defer-containing closure missing from MIR")
}

func TestClosureWithIndirectDeferIsPreparedInHIR(t *testing.T) {
	module, diagnostics := lowerSource(t, `module closure_indirect_defer_hir
fn cleanup() {}
fn make() { let callback = fn() { let action = cleanup; defer action() } }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("lower diagnostics: %+v", diagnostics)
	}
	for _, function := range module.Functions {
		if !strings.HasPrefix(function.Name, "__vex_closure_") {
			continue
		}
		if len(function.DeferSites) != 1 || !function.DeferSites[0].Indirect || function.DeferSites[0].Callee != "" || function.DeferSites[0].CalleeType != "fn()->void" {
			t.Fatalf("closure indirect defer site = %+v", function.DeferSites)
		}
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpDeferPush && instruction.Left < 0 {
					t.Fatal("indirect defer push did not capture the function value")
				}
			}
		}
		return
	}
	t.Fatal("defer-containing closure missing from MIR")
}

func TestBuildHIRPreservesSimpleMatchArmPatternsAndValues(t *testing.T) {
	scrutinee := &parser.NameExpr{Name: "flag"}
	truePattern := &parser.LiteralExpr{Kind: lexer.Identifier, Text: "true"}
	falsePattern := &parser.LiteralExpr{Kind: lexer.Identifier, Text: "false"}
	firstValue := &parser.LiteralExpr{Kind: lexer.Integer, Text: "1"}
	secondValue := &parser.LiteralExpr{Kind: lexer.Integer, Text: "0"}
	expression := &parser.MatchExpr{Value: scrutinee, Arms: []parser.MatchExprArm{
		{Pattern: truePattern, Value: firstValue}, {Pattern: falsePattern, Value: secondValue},
	}}
	types := &sema.Result{ExprTypes: map[parser.Expr]sema.Type{
		scrutinee: {Name: "bool"}, truePattern: {Name: "bool"}, falsePattern: {Name: "bool"},
		firstValue: {Name: "i32"}, secondValue: {Name: "i32"}, expression: {Name: "i32"},
	}}
	converted, ok := buildHIRExpr(expression, types)
	if !ok {
		t.Fatal("unguarded literal match was not represented in HIR")
	}
	match, ok := converted.(*hir.MatchExpr)
	if !ok || match.Type != "i32" || match.Value.ExprType() != "bool" || len(match.Arms) != 2 || match.Arms[0].Pattern.Kind != hir.MatchLiteral || match.Arms[0].Value.ExprType() != "i32" {
		t.Fatalf("match HIR lost scrutinee, patterns, or result types: %#v", converted)
	}
}

func TestBuildHIRPreservesGuardedMatchExpressionArms(t *testing.T) {
	file := source.New("hir-match-guards.vx", []byte("module hir_match_guards\nfn choose(value: bool, allowed: bool) -> int { return match value { true if allowed => { let selected = 1; selected }, true => 2, false => 0 } }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	function := program.Declarations[0].(*parser.Function)
	returnStatement := function.Body.Statements[0].(*parser.ReturnStmt)
	converted, ok := buildHIRExpr(returnStatement.Value, typed)
	if !ok {
		t.Fatal("guarded match expression was not represented in HIR")
	}
	match, ok := converted.(*hir.MatchExpr)
	if !ok || len(match.Arms) != 3 || match.Arms[0].Guard == nil || match.Arms[0].Guard.ExprType() != "bool" {
		t.Fatalf("guarded match HIR lost arm guard or type: %#v", converted)
	}
	valueBlock, ok := match.Arms[0].Value.(*hir.BlockExpr)
	if !ok || len(valueBlock.Statements) != 1 || valueBlock.Value.ExprType() != "int" {
		t.Fatalf("guarded match HIR lost block-valued arm: %#v", match.Arms[0].Value)
	}

	module, diagnostics := Lower(program, typed)
	if len(diagnostics) != 0 {
		t.Fatalf("guarded match lowering diagnostics: %+v", diagnostics)
	}
	conditionalBranches := 0
	allowedSlot := -1
	for index, local := range module.Functions[0].Locals {
		if local.Name == "allowed" {
			allowedSlot = index
			break
		}
	}
	patternFailure, guardFailure := -1, -1
	for _, lowered := range module.Functions {
		if lowered.Name != "choose" {
			continue
		}
		for _, block := range lowered.Blocks {
			if block.Terminator.Op == TermCondBranch {
				conditionalBranches++
			}
			patternComparison, guardLoad := false, false
			for _, instruction := range block.Instructions {
				if instruction.Op == OpBinary && instruction.Text == "==" {
					patternComparison = true
				}
				if instruction.Op == OpLoad && instruction.Slot == allowedSlot {
					guardLoad = true
				}
			}
			if block.Terminator.Op == TermCondBranch && patternComparison && patternFailure < 0 {
				patternFailure = block.Terminator.Else
			}
			if block.Terminator.Op == TermCondBranch && guardLoad {
				guardFailure = block.Terminator.Else
			}
		}
	}
	if conditionalBranches != 4 {
		t.Fatalf("guarded match MIR has %d conditional branches, want 4 (three pattern tests and the guard fallthrough test)", conditionalBranches)
	}
	if patternFailure < 0 || guardFailure != patternFailure {
		t.Fatalf("false guard should fall through to the next pattern test: pattern failure block=%d guard failure block=%d", patternFailure, guardFailure)
	}
}

func TestBuildHIRPreservesNestedStructPatternFields(t *testing.T) {
	file := source.New("hir-struct-pattern.vx", []byte("module hir_struct_pattern\nstruct Inner { active: bool, score: i32 }\nstruct Record { inner: Inner, id: i32 }\nfn read(input: Record) -> i32 { return match input { Record { inner: Inner { active: true, score: result }, id: _ } => result, Record { inner: Inner { active: false, score: _ }, id: _ } => 0 } }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	read := program.Declarations[2].(*parser.Function)
	returned := read.Body.Statements[0].(*parser.ReturnStmt)
	converted, ok := buildHIRExpr(returned.Value, typed)
	if !ok {
		t.Fatal("nested struct-field match expression was not represented in HIR")
	}
	match, ok := converted.(*hir.MatchExpr)
	if !ok || len(match.Arms) != 2 {
		t.Fatalf("struct pattern match HIR has wrong shape: %#v", converted)
	}
	for index, arm := range match.Arms {
		if arm.Pattern.Kind != hir.MatchStruct || !arm.Pattern.Refutable || len(arm.Pattern.Fields) != 2 || arm.Pattern.Fields[0].Nested == nil || arm.Pattern.Fields[0].Nested.Type != "Inner" {
			t.Fatalf("arm %d lost nested struct pattern layout: %+v", index, arm.Pattern)
		}
	}
	module, lowerDiagnostics := Lower(program, typed)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("lower diagnostics: %+v", lowerDiagnostics)
	}
	fieldReads, comparisons := 0, 0
	for _, block := range module.Functions[0].Blocks {
		for _, instruction := range block.Instructions {
			if instruction.Op == OpField {
				fieldReads++
			}
			if instruction.Op == OpBinary && instruction.Text == "==" {
				comparisons++
			}
		}
	}
	if fieldReads < 6 || comparisons != 2 {
		t.Fatalf("nested struct pattern MIR has %d field reads and %d comparisons, want nested access and two literal checks", fieldReads, comparisons)
	}
}

func TestBuildHIRRejectsIncompleteStructPatternShape(t *testing.T) {
	file := source.New("hir-incomplete-struct-pattern.vx", []byte("module hir_incomplete_struct_pattern\nstruct Pair { x: i32, y: i32 }\nfn read(value: Pair) -> i32 { return match value { Pair { x: _ } => 0 } }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, diagnostics := sema.Check(program)
	if len(diagnostics) == 0 {
		t.Fatal("semantic analysis accepted an incomplete struct pattern")
	}
	read := program.Declarations[1].(*parser.Function)
	returned := read.Body.Statements[0].(*parser.ReturnStmt)
	if _, ok := buildHIRExpr(returned.Value, typed); ok {
		t.Fatal("incomplete struct pattern was represented in HIR")
	}
}

func TestBuildHIRPreservesStructPatternsInMatchStatements(t *testing.T) {
	file := source.New("hir-struct-pattern-stmt.vx", []byte("module hir_struct_pattern_stmt\nstruct Pair { x: i32, y: i32 }\nfn inspect(value: Pair) { match value { Pair { x: 0, y: _ } => {}, Pair { x: _, y: _ } => {} } }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, diagnostics := sema.Check(program)
	if len(diagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", diagnostics)
	}
	inspect := program.Declarations[1].(*parser.Function)
	statement := inspect.Body.Statements[0].(*parser.MatchStmt)
	converted, ok := buildHIRStmt(statement, typed)
	match, isMatch := converted.(*hir.MatchStmt)
	if !ok || !isMatch || len(match.Arms) != 2 || match.Arms[0].Pattern.Kind != hir.MatchStruct || !match.Arms[0].Pattern.Refutable || match.Arms[1].Pattern.Refutable {
		t.Fatalf("struct pattern statement HIR lost its refutability: %#v", converted)
	}
	if _, lowerDiagnostics := Lower(program, typed); len(lowerDiagnostics) != 0 {
		t.Fatalf("struct pattern statement lowering diagnostics: %+v", lowerDiagnostics)
	}
}

func TestBuildHIRPreservesNestedTupleMatchPatterns(t *testing.T) {
	file := source.New("hir-tuple-pattern.vx", []byte("module hir_tuple_pattern\nfn read(input: (bool, (bool, i32))) -> i32 { return match input { (false, (flag, number)) => number, (true, (_, _)) => 0 } }\nfn inspect(input: (bool, i32)) { match input { (false, number) => {}, (true, _) => {} } }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	read := program.Declarations[0].(*parser.Function)
	returned := read.Body.Statements[0].(*parser.ReturnStmt)
	converted, ok := buildHIRExpr(returned.Value, typed)
	match, isMatch := converted.(*hir.MatchExpr)
	if !ok || !isMatch || len(match.Arms) != 2 || match.Arms[0].Pattern.Kind != hir.MatchTuple || !match.Arms[0].Pattern.Refutable || match.Arms[0].Pattern.Fields[1].Nested == nil || match.Arms[0].Pattern.Fields[1].Nested.Type != "(bool, i32)" {
		t.Fatalf("nested tuple expression pattern was not preserved in HIR: %#v", converted)
	}
	inspect := program.Declarations[1].(*parser.Function)
	statement := inspect.Body.Statements[0].(*parser.MatchStmt)
	convertedStmt, ok := buildHIRStmt(statement, typed)
	stmtMatch, isStmtMatch := convertedStmt.(*hir.MatchStmt)
	if !ok || !isStmtMatch || len(stmtMatch.Arms) != 2 || stmtMatch.Arms[0].Pattern.Kind != hir.MatchTuple || !stmtMatch.Arms[0].Pattern.Refutable {
		t.Fatalf("tuple statement pattern was not preserved in HIR: %#v", convertedStmt)
	}
	module, lowerDiagnostics := Lower(program, typed)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("tuple pattern lowering diagnostics: %+v", lowerDiagnostics)
	}
	comparisons, fields := 0, 0
	for _, function := range module.Functions {
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpField {
					fields++
				}
				if instruction.Op == OpBinary && instruction.Text == "==" {
					comparisons++
				}
			}
		}
	}
	if fields < 6 || comparisons != 4 {
		t.Fatalf("nested tuple MIR has %d field extractions and %d literal comparisons, want nested extraction and four bool checks across both matches", fields, comparisons)
	}
}

func TestBuildHIRRejectsMalformedTupleMatchPattern(t *testing.T) {
	file := source.New("hir-incomplete-tuple-pattern.vx", []byte("module hir_incomplete_tuple_pattern\nfn read(input: (bool, i32)) -> i32 { return match input { (false,) => 0, (true, _) => 1 } }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, diagnostics := sema.Check(program)
	if len(diagnostics) == 0 {
		t.Fatal("semantic analysis accepted a tuple pattern with the wrong arity")
	}
	read := program.Declarations[0].(*parser.Function)
	returned := read.Body.Statements[0].(*parser.ReturnStmt)
	if _, ok := buildHIRExpr(returned.Value, typed); ok {
		t.Fatal("malformed tuple pattern was represented in HIR")
	}
}

func TestBuildHIRPreservesStructPatternsNestedInTupleMatches(t *testing.T) {
	file := source.New("hir-tuple-struct-pattern.vx", []byte("module hir_tuple_struct_pattern\nstruct Flags { active: bool, code: i32 }\nfn read(input: (Flags, i32)) -> i32 { return match input { (Flags { active: true, code: _ }, result) => result, (Flags { active: false, code: _ }, _) => 0 } }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	read := program.Declarations[1].(*parser.Function)
	returned := read.Body.Statements[0].(*parser.ReturnStmt)
	converted, ok := buildHIRExpr(returned.Value, typed)
	match, isMatch := converted.(*hir.MatchExpr)
	if !ok || !isMatch || len(match.Arms) != 2 || match.Arms[0].Pattern.Kind != hir.MatchTuple || match.Arms[0].Pattern.Fields[0].Nested == nil || match.Arms[0].Pattern.Fields[0].Nested.Kind != hir.MatchStruct {
		t.Fatalf("named struct pattern nested in a tuple was not represented in HIR: %#v", converted)
	}
	if _, diagnostics := Lower(program, typed); len(diagnostics) != 0 {
		t.Fatalf("tuple-nested struct lowering diagnostics: %+v", diagnostics)
	}
}

func TestBuildHIRPreservesNestedEnumPatternsInTupleMatches(t *testing.T) {
	file := source.New("hir-tuple-enum-pattern.vx", []byte("module hir_tuple_enum_pattern\nenum Inner { Off, On(bool) }\nenum Outer { Empty, Wrap(Inner) }\nfn read(input: (bool, Outer)) -> i32 { return match input { (false, Outer.Empty) => 0, (false, Outer.Wrap(Inner.Off)) => 1, (false, Outer.Wrap(Inner.On(false))) => 2, (false, Outer.Wrap(Inner.On(true))) => 3, (true, _) => 4 } }\nfn payload(input: (bool, Outer)) -> bool { return match input { (false, Outer.Empty) => false, (false, Outer.Wrap(Inner.Off)) => false, (false, Outer.Wrap(Inner.On(value))) => value, (true, _) => false } }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	read := program.Declarations[2].(*parser.Function)
	returned := read.Body.Statements[0].(*parser.ReturnStmt)
	converted, ok := buildHIRExpr(returned.Value, typed)
	match, isMatch := converted.(*hir.MatchExpr)
	if !ok || !isMatch || len(match.Arms) != 5 {
		t.Fatalf("nested enum tuple arms were not represented in HIR: %#v", converted)
	}
	for index, arm := range match.Arms[:4] {
		pattern := arm.Pattern
		if pattern.Kind != hir.MatchTuple || len(pattern.Fields) != 2 || pattern.Fields[1].Nested == nil || pattern.Fields[1].Nested.Kind != hir.MatchEnumVariant {
			t.Fatalf("arm %d lost nested enum tag pattern: %+v", index, pattern)
		}
	}
	payloadFunction := program.Declarations[3].(*parser.Function)
	payloadReturned := payloadFunction.Body.Statements[0].(*parser.ReturnStmt)
	payloadHIR, ok := buildHIRExpr(payloadReturned.Value, typed)
	payloadMatch, isMatch := payloadHIR.(*hir.MatchExpr)
	if !ok || !isMatch || len(payloadMatch.Arms) != 4 || payloadMatch.Arms[2].Pattern.Fields[1].Nested == nil || payloadMatch.Arms[2].Pattern.Fields[1].Nested.Fields[0].Nested == nil || len(payloadMatch.Arms[2].Pattern.Fields[1].Nested.Fields[0].Nested.Payload) != 1 || payloadMatch.Arms[2].Pattern.Fields[1].Nested.Fields[0].Nested.Payload[0].Name != "value" {
		t.Fatalf("nested enum payload binding was not retained in HIR: %#v", payloadHIR)
	}
	module, diagnostics := Lower(program, typed)
	if len(diagnostics) != 0 {
		t.Fatalf("nested enum tuple lowering diagnostics: %+v", diagnostics)
	}
	tags, payloads, comparisons := 0, 0, 0
	for _, function := range module.Functions {
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpEnumTag {
					tags++
				}
				if instruction.Op == OpEnumPayload {
					payloads++
				}
				if instruction.Op == OpBinary && instruction.Text == "==" {
					comparisons++
				}
			}
		}
	}
	if tags < 4 || payloads < 3 || comparisons < 8 {
		t.Fatalf("nested enum tuple MIR has %d tag reads, %d payload reads, and %d comparisons", tags, payloads, comparisons)
	}
}

func TestBuildHIRGroupsNestedTupleEnumOrPatternAlternatives(t *testing.T) {
	file := source.New("hir-tuple-enum-or-pattern.vx", []byte("module hir_tuple_enum_or_pattern\nenum Value { Number(i32), Other(i32), Empty }\nfn read(input: (Value, bool)) -> i32 { return match input { (Value.Number(number) | Value.Other(number), false | true) => number, (Value.Empty, _) => 0 } }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	read := program.Declarations[1].(*parser.Function)
	returned := read.Body.Statements[0].(*parser.ReturnStmt)
	converted, ok := buildHIRExpr(returned.Value, typed)
	match, isMatch := converted.(*hir.MatchExpr)
	if !ok || !isMatch || len(match.Arms) != 5 {
		t.Fatalf("nested tuple enum or-pattern arms were not represented in HIR: %#v", converted)
	}
	group := match.Arms[0].Group
	if group == 0 || match.Arms[3].Group != group || match.Arms[4].Group != 0 {
		t.Fatalf("nested tuple enum alternatives lost their shared group: %+v", match.Arms)
	}
	for index := 0; index < 4; index++ {
		pattern := match.Arms[index].Pattern
		if pattern.Kind != hir.MatchTuple || len(pattern.Fields) != 2 || pattern.Fields[0].Nested == nil || pattern.Fields[0].Nested.Kind != hir.MatchEnumVariant || len(pattern.Fields[0].Nested.Payload) != 1 || pattern.Fields[0].Nested.Payload[0].Name != "number" {
			t.Fatalf("alternative %d lost its nested enum binding: %+v", index, pattern)
		}
	}
	if _, diagnostics := Lower(program, typed); len(diagnostics) != 0 {
		t.Fatalf("nested tuple enum or-pattern lowering diagnostics: %+v", diagnostics)
	}
}

func TestBuildHIRKeepsNestedStructOrPatternsInOneGuardedGroup(t *testing.T) {
	file := source.New("hir-struct-or-pattern.vx", []byte("module hir_struct_or_pattern\nstruct Inner { active: bool, code: i32 }\nstruct Outer { inner: Inner }\nfn probe() -> bool { return true }\nfn choose(value: Outer) -> i32 { return match value { Outer { inner: Inner { active: false | true, code: _ } } if probe() => 1, _ => 0 } }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	choose := program.Declarations[3].(*parser.Function)
	returned := choose.Body.Statements[0].(*parser.ReturnStmt)
	converted, ok := buildHIRExpr(returned.Value, typed)
	if !ok {
		t.Fatal("nested struct-field or-pattern match expression was not represented in HIR")
	}
	match, ok := converted.(*hir.MatchExpr)
	if !ok || len(match.Arms) != 3 || match.Arms[0].Group == 0 || match.Arms[0].Group != match.Arms[1].Group || match.Arms[2].Group != 0 {
		t.Fatalf("nested struct or-pattern HIR lost its alternatives or group: %#v", converted)
	}
	for index := 0; index < 2; index++ {
		pattern := match.Arms[index].Pattern
		if pattern.Kind != hir.MatchStruct || !pattern.Refutable || len(pattern.Fields) != 1 || pattern.Fields[0].Nested == nil || !pattern.Fields[0].Nested.Refutable {
			t.Fatalf("alternative %d lost nested struct pattern: %+v", index, pattern)
		}
	}
	module, lowerDiagnostics := Lower(program, typed)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("nested struct or-pattern lowering diagnostics: %+v", lowerDiagnostics)
	}
	patternFailure, guardFailure := -1, -1
	for _, function := range module.Functions {
		if function.Name != "choose" {
			continue
		}
		for _, block := range function.Blocks {
			if block.Terminator.Op != TermCondBranch {
				continue
			}
			patternComparison, guardCall := false, false
			for _, instruction := range block.Instructions {
				patternComparison = patternComparison || instruction.Op == OpBinary && instruction.Text == "=="
				guardCall = guardCall || instruction.Op == OpCall && instruction.Callee == "probe"
			}
			if patternComparison {
				patternFailure = block.Terminator.Else
			}
			if guardCall {
				guardFailure = block.Terminator.Else
			}
		}
	}
	if patternFailure < 0 || guardFailure != patternFailure {
		t.Fatalf("false nested struct or-pattern guard should skip the whole group: pattern failure block=%d guard failure block=%d", patternFailure, guardFailure)
	}
}

func TestBuildHIRKeepsNestedStructOrPatternStatementsInOneGuardedGroup(t *testing.T) {
	file := source.New("hir-struct-or-pattern-stmt.vx", []byte("module hir_struct_or_pattern_stmt\nstruct Inner { active: bool, code: i32 }\nstruct Outer { inner: Inner }\nfn probe() -> bool { return true }\nfn inspect(value: Outer) { match value { Outer { inner: Inner { active: false | true, code: _ } } if probe() => {}, _ => {} } }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	inspect := program.Declarations[3].(*parser.Function)
	statement := inspect.Body.Statements[0].(*parser.MatchStmt)
	converted, ok := buildHIRStmt(statement, typed)
	match, isMatch := converted.(*hir.MatchStmt)
	if !ok || !isMatch || len(match.Arms) != 3 || match.Arms[0].Group == 0 || match.Arms[0].Group != match.Arms[1].Group || match.Arms[2].Group != 0 {
		t.Fatalf("nested struct or-pattern statement HIR lost alternatives or group: %#v", converted)
	}
	module, lowerDiagnostics := Lower(program, typed)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("nested struct or-pattern statement lowering diagnostics: %+v", lowerDiagnostics)
	}
	patternFailure, guardFailure := -1, -1
	for _, function := range module.Functions {
		if function.Name != "inspect" {
			continue
		}
		for _, block := range function.Blocks {
			if block.Terminator.Op != TermCondBranch {
				continue
			}
			patternComparison, guardCall := false, false
			for _, instruction := range block.Instructions {
				patternComparison = patternComparison || instruction.Op == OpBinary && instruction.Text == "=="
				guardCall = guardCall || instruction.Op == OpCall && instruction.Callee == "probe"
			}
			if patternComparison {
				patternFailure = block.Terminator.Else
			}
			if guardCall {
				guardFailure = block.Terminator.Else
			}
		}
	}
	if patternFailure < 0 || guardFailure != patternFailure {
		t.Fatalf("false statement-match guard should skip the whole struct or-pattern group: pattern failure block=%d guard failure block=%d", patternFailure, guardFailure)
	}
}

func TestBuildHIRKeepsOrPatternAlternativesInOneGuardedGroup(t *testing.T) {
	file := source.New("hir-or-guard.vx", []byte("module hir_or_guard\nfn probe() -> bool { return true }\nfn choose(value: i32) -> i32 { return match value { 1 | 2 if probe() => 3, _ => 0 } }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	choose := program.Declarations[1].(*parser.Function)
	returned := choose.Body.Statements[0].(*parser.ReturnStmt)
	converted, ok := buildHIRExpr(returned.Value, typed)
	if !ok {
		t.Fatal("literal or-pattern match expression was not represented in HIR")
	}
	match, ok := converted.(*hir.MatchExpr)
	if !ok || len(match.Arms) != 3 || match.Arms[0].Group == 0 || match.Arms[0].Group != match.Arms[1].Group || match.Arms[2].Group != 0 {
		t.Fatalf("HIR lost or-pattern grouping: %#v", converted)
	}
	module, lowerDiagnostics := Lower(program, typed)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("lower diagnostics: %+v; function: %+v", lowerDiagnostics, module.Functions[1])
	}
	var guardFailure int = -2
	guardCalls := 0
	for _, block := range module.Functions[1].Blocks {
		for _, instruction := range block.Instructions {
			if instruction.Op != OpCall || instruction.Callee != "probe" {
				continue
			}
			guardCalls++
			if block.Terminator.Op != TermCondBranch {
				t.Fatalf("guard call block %d does not branch on its result", block.ID)
			}
			if guardFailure == -2 {
				guardFailure = block.Terminator.Else
			} else if guardFailure != block.Terminator.Else {
				t.Fatalf("or-pattern guard failures target different blocks: %d and %d", guardFailure, block.Terminator.Else)
			}
		}
	}
	if guardCalls != 2 || guardFailure < 0 {
		t.Fatalf("guard lowered to %d test blocks with failure target %d, want two alternative checks sharing one group fallback", guardCalls, guardFailure)
	}
}

func TestBuildHIRPreservesGuardedEnumPayloadBindings(t *testing.T) {
	file := source.New("hir-payload-guards.vx", []byte("module hir_payload_guards\nenum Event { Number(i32), Empty }\nfn score(event: Event) -> i32 { return match event { Event.Number(value) if value > 0 => value + 1, Event.Number(_) => 0, Event.Empty => -1 } }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	score := program.Declarations[1].(*parser.Function)
	returnStatement := score.Body.Statements[0].(*parser.ReturnStmt)
	converted, ok := buildHIRExpr(returnStatement.Value, typed)
	if !ok {
		t.Fatal("guarded enum payload bindings were not represented in HIR")
	}
	match, ok := converted.(*hir.MatchExpr)
	if !ok || len(match.Arms) != 3 {
		t.Fatalf("payload match HIR has wrong shape: %#v", converted)
	}
	if match.Arms[0].Pattern.Kind != hir.MatchEnumVariant || len(match.Arms[0].Pattern.Payload) != 1 || match.Arms[0].Pattern.Payload[0].Name != "value" || match.Arms[0].Pattern.Payload[0].Type != "i32" || match.Arms[0].Guard == nil {
		t.Fatalf("guarded payload name/type was not preserved in HIR: %+v", match.Arms[0])
	}
	if len(match.Arms[1].Pattern.Payload) != 1 || match.Arms[1].Pattern.Payload[0].Name != "_" {
		t.Fatalf("payload discard was not preserved in HIR: %+v", match.Arms[1].Pattern)
	}
	module, diagnostics := Lower(program, typed)
	if len(diagnostics) != 0 {
		t.Fatalf("HIR payload match lowering diagnostics: %+v", diagnostics)
	}
	function := module.Functions[0]
	var extracted bool
	for _, block := range function.Blocks {
		for _, instruction := range block.Instructions {
			extracted = extracted || instruction.Op == OpEnumPayload && instruction.Type == "i32" && instruction.Slot == 0 && instruction.Right == 0
		}
	}
	if !extracted {
		t.Fatal("HIR payload match did not extract the enum field in MIR")
	}
}

func TestBuildHIRPreservesLiteralEnumPayloadPatterns(t *testing.T) {
	file := source.New("hir-literal-payload.vx", []byte("module hir_literal_payload\nenum Event { Number(i32), Empty }\nfn score(event: Event) -> i32 { return match event { Event.Number(1) => 1, Event.Number(_) => 0, Event.Empty => -1 } }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	score := program.Declarations[1].(*parser.Function)
	returnStatement := score.Body.Statements[0].(*parser.ReturnStmt)
	converted, ok := buildHIRExpr(returnStatement.Value, typed)
	match, isMatch := converted.(*hir.MatchExpr)
	if !ok || !isMatch || len(match.Arms) != 3 || match.Arms[0].Pattern.Kind != hir.MatchEnumVariant || len(match.Arms[0].Pattern.Fields) != 1 || match.Arms[0].Pattern.Fields[0].Literal == nil {
		t.Fatalf("literal enum payload pattern was not represented in HIR: %#v", converted)
	}
	if _, diagnostics := Lower(program, typed); len(diagnostics) != 0 {
		t.Fatalf("literal enum payload HIR lowering diagnostics: %+v", diagnostics)
	}
}

func TestBuildHIRPreservesRecursiveRootEnumPatterns(t *testing.T) {
	file := source.New("hir-root-enum-pattern.vx", []byte("module hir_root_enum_pattern\nenum Inner { Off, On(bool) }\nenum Outer { Empty, Wrap(Inner) }\nenum Message { Empty, Record { code: i32, active: bool } }\nfn nested(input: Outer) -> i32 { return match input { Outer.Empty => 0, Outer.Wrap(Inner.Off) => 1, Outer.Wrap(Inner.On(false)) => 2, Outer.Wrap(Inner.On(true)) => 3 } }\nfn named(input: Message) -> i32 { return match input { Message.Empty => 0, Message.Record { active: _, code: result } => result } }\nfn inspect(input: Message) { match input { Message.Empty => {}, Message.Record { active: _, code: result } => { let _ = result; } } }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	nested := program.Declarations[3].(*parser.Function)
	returned := nested.Body.Statements[0].(*parser.ReturnStmt)
	converted, ok := buildHIRExpr(returned.Value, typed)
	nestedMatch, isMatch := converted.(*hir.MatchExpr)
	if !ok || !isMatch || len(nestedMatch.Arms) != 4 || nestedMatch.Arms[2].Pattern.Kind != hir.MatchEnumVariant || nestedMatch.Arms[2].Pattern.Fields[0].Nested == nil || nestedMatch.Arms[2].Pattern.Fields[0].Nested.Kind != hir.MatchEnumVariant || nestedMatch.Arms[2].Pattern.Fields[0].Nested.Fields[0].Literal == nil {
		t.Fatalf("recursive root enum pattern was not represented in HIR: %#v", converted)
	}
	named := program.Declarations[4].(*parser.Function)
	namedReturned := named.Body.Statements[0].(*parser.ReturnStmt)
	namedHIR, ok := buildHIRExpr(namedReturned.Value, typed)
	namedMatch, isMatch := namedHIR.(*hir.MatchExpr)
	if !ok || !isMatch || len(namedMatch.Arms) != 2 || len(namedMatch.Arms[1].Pattern.Payload) != 2 || namedMatch.Arms[1].Pattern.Payload[0].Name != "result" {
		t.Fatalf("named enum payload bindings were not represented in declaration order: %#v", namedHIR)
	}
	inspect := program.Declarations[5].(*parser.Function)
	statement := inspect.Body.Statements[0].(*parser.MatchStmt)
	statementHIR, ok := buildHIRStmt(statement, typed)
	stmtMatch, isMatch := statementHIR.(*hir.MatchStmt)
	if !ok || !isMatch || len(stmtMatch.Arms) != 2 || len(stmtMatch.Arms[1].Pattern.Payload) != 2 {
		t.Fatalf("named enum payload statement pattern was not represented in HIR: %#v", statementHIR)
	}
	module, diagnostics := Lower(program, typed)
	if len(diagnostics) != 0 {
		t.Fatalf("recursive root enum pattern lowering diagnostics: %+v", diagnostics)
	}
	tags, payloads := 0, 0
	for _, function := range module.Functions {
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpEnumTag {
					tags++
				}
				if instruction.Op == OpEnumPayload {
					payloads++
				}
			}
		}
	}
	if tags < 4 || payloads < 4 {
		t.Fatalf("recursive root enum MIR has %d tag reads and %d payload extractions", tags, payloads)
	}
}

func TestBuildHIRPreservesTypedLocalAndReturnStatements(t *testing.T) {
	value := &parser.LiteralExpr{Kind: lexer.Integer, Text: "3"}
	name := &parser.NameExpr{Name: "count"}
	block := &parser.BlockStmt{Statements: []parser.Stmt{
		&parser.LetStmt{Name: "count", Mutable: true, Value: value},
		&parser.ReturnStmt{Value: name},
	}}
	types := &sema.Result{ExprTypes: map[parser.Expr]sema.Type{value: {Name: "i32"}, name: {Name: "i32"}}}
	converted, ok := buildHIRBlock(block, types)
	if !ok || len(converted.Statements) != 2 {
		t.Fatalf("simple block was not fully represented in HIR: %#v", converted)
	}
	let, letOK := converted.Statements[0].(*hir.LetStmt)
	ret, returnOK := converted.Statements[1].(*hir.ReturnStmt)
	if !letOK || let.Name != "count" || let.Type != "i32" || !let.Mutable || !returnOK || ret.Value.ExprType() != "i32" {
		t.Fatalf("typed block HIR lost local or return data: %#v", converted)
	}
}

func TestBuildHIRPreservesNestedTupleBindingPatterns(t *testing.T) {
	file := source.New("tuple-hir.vx", []byte("module tuple_hir\nfn split() { var ((left, _), right) = ((1, 2), 3) }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	function := program.Declarations[0].(*parser.Function)
	converted, ok := buildHIRStmt(function.Body.Statements[0], typed)
	if !ok {
		t.Fatal("nested tuple binding was not represented in HIR")
	}
	let, ok := converted.(*hir.LetStmt)
	if !ok || !let.Mutable || let.Pattern == nil || len(let.Pattern.Elements) != 2 {
		t.Fatalf("tuple binding HIR lost pattern or mutability: %#v", converted)
	}
	nested := let.Pattern.Elements[0]
	if len(nested.Elements) != 2 || nested.Elements[0].Name != "left" || nested.Elements[1].Name != "_" || let.Pattern.Elements[1].Name != "right" {
		t.Fatalf("tuple binding HIR lost nested names and discard: %#v", let.Pattern)
	}
	if nested.Elements[0].Type != "int" || nested.Elements[1].Type != "int" || let.Pattern.Elements[1].Type != "int" {
		t.Fatalf("tuple binding HIR lost leaf types: %#v", let.Pattern)
	}
}

func TestLowerNestedTupleBindingInsideHIRClosure(t *testing.T) {
	module, diagnostics := lowerSource(t, `module tuple_hir
fn run() -> int {
    let split = fn() -> int {
        let ((left, _), right) = ((20, 99), 22)
        return left + right
    }
    return split()
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("tuple closure lowering diagnostics: %+v", diagnostics)
	}
	for _, function := range module.Functions {
		if !strings.HasPrefix(function.Name, "__vex_closure_") {
			continue
		}
		locals := map[string]bool{}
		fieldExtracts := 0
		for _, local := range function.Locals {
			locals[local.Name] = true
		}
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpField {
					fieldExtracts++
				}
			}
		}
		if !locals["left"] || !locals["right"] || fieldExtracts != 3 {
			t.Fatalf("HIR closure tuple binding MIR: locals=%v field extracts=%d", locals, fieldExtracts)
		}
		return
	}
	t.Fatal("tuple closure function missing from MIR")
}

func TestBuildHIRPreservesLoopPollSemantics(t *testing.T) {
	condition := &parser.LiteralExpr{Kind: lexer.Identifier, Text: "true"}
	body := &parser.BlockStmt{Statements: []parser.Stmt{&parser.ContinueStmt{}}}
	loop := &parser.WhileStmt{Condition: condition, Body: body}
	types := &sema.Result{ExprTypes: map[parser.Expr]sema.Type{condition: {Name: "bool"}}}
	converted, ok := buildHIRStmt(loop, types)
	while, isWhile := converted.(*hir.WhileStmt)
	if !ok || !isWhile || while.Condition.ExprType() != "bool" || len(while.Body.Statements) != 1 {
		t.Fatalf("while HIR lost typed condition or body: %#v", converted)
	}
}

func TestBuildHIRPreservesGuardedSimpleMatchStatements(t *testing.T) {
	value := &parser.NameExpr{Name: "flag"}
	pattern := &parser.LiteralExpr{Kind: lexer.Identifier, Text: "true"}
	guard := &parser.NameExpr{Name: "allowed"}
	match := &parser.MatchStmt{Value: value, Arms: []parser.MatchArm{{Pattern: pattern, Guard: guard, Body: &parser.BlockStmt{}}}}
	types := &sema.Result{ExprTypes: map[parser.Expr]sema.Type{
		value: {Name: "bool"}, pattern: {Name: "bool"}, guard: {Name: "bool"},
	}}
	converted, ok := buildHIRStmt(match, types)
	statement, isMatch := converted.(*hir.MatchStmt)
	if !ok || !isMatch || statement.Value.ExprType() != "bool" || len(statement.Arms) != 1 || statement.Arms[0].Pattern.Kind != hir.MatchLiteral || statement.Arms[0].Guard.ExprType() != "bool" {
		t.Fatalf("guarded simple match statement was not represented completely: %#v", converted)
	}
}

func TestBuildHIRKeepsStatementOrPatternGuardInOneGroup(t *testing.T) {
	file := source.New("hir-or-guard-statement.vx", []byte("module hir_or_guard_statement\nfn probe() -> bool { return true }\nfn choose(value: i32) { match value { 1 | 2 if probe() => {}, _ => {} } }\n"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("sema diagnostics: %+v", semaDiagnostics)
	}
	choose := program.Declarations[1].(*parser.Function)
	statement := choose.Body.Statements[0].(*parser.MatchStmt)
	converted, ok := buildHIRStmt(statement, typed)
	match, isMatch := converted.(*hir.MatchStmt)
	if !ok || !isMatch || len(match.Arms) != 3 || match.Arms[0].Group == 0 || match.Arms[0].Group != match.Arms[1].Group || match.Arms[2].Group != 0 {
		t.Fatalf("HIR lost statement or-pattern grouping: %#v", converted)
	}
	module, lowerDiagnostics := Lower(program, typed)
	if len(lowerDiagnostics) != 0 {
		t.Fatalf("lower diagnostics: %+v", lowerDiagnostics)
	}
	guardFailure := -1
	guardCalls := 0
	for _, block := range module.Functions[1].Blocks {
		for _, instruction := range block.Instructions {
			if instruction.Op != OpCall || instruction.Callee != "probe" {
				continue
			}
			guardCalls++
			if block.Terminator.Op != TermCondBranch {
				t.Fatalf("guard call block %d does not branch on its result", block.ID)
			}
			if guardFailure < 0 {
				guardFailure = block.Terminator.Else
			} else if guardFailure != block.Terminator.Else {
				t.Fatalf("statement or-pattern guard failures target different blocks: %d and %d", guardFailure, block.Terminator.Else)
			}
		}
	}
	if guardCalls != 2 || guardFailure < 0 {
		t.Fatalf("statement guard lowered to %d test blocks with fallback %d, want two checks sharing one group fallback", guardCalls, guardFailure)
	}
}

func TestBuildHIRCarriesClosureSignatureAndCaptureLayout(t *testing.T) {
	parameter := &parser.NameExpr{Name: "x"}
	capture := &parser.NameExpr{Name: "base"}
	bodyValue := &parser.BinaryExpr{Left: parameter, Operator: lexer.Plus, Right: capture}
	closure := &parser.ClosureExpr{Parameters: []parser.Parameter{{Name: "x"}}, Body: &parser.BlockStmt{Statements: []parser.Stmt{&parser.ReturnStmt{Value: bodyValue}}}}
	types := &sema.Result{
		ExprTypes:         map[parser.Expr]sema.Type{parameter: {Name: "i32"}, capture: {Name: "i32"}, bodyValue: {Name: "i32"}, closure: {Name: "fn(i32)->i32"}},
		ClosureParameters: map[*parser.ClosureExpr][]sema.Type{closure: {{Name: "i32"}}},
		ClosureCaptures:   map[*parser.ClosureExpr][]sema.ClosureCapture{closure: {{Name: "base", Type: sema.Type{Name: "i32"}}}},
	}
	converted, ok := buildHIRExpr(closure, types)
	function, isClosure := converted.(*hir.ClosureExpr)
	if !ok || !isClosure || function.Type != "fn(i32)->i32" || len(function.Parameters) != 1 || function.Parameters[0].Type != "i32" || len(function.Captures) != 1 || function.Captures[0].Name != "base" || function.Captures[0].Type != "i32" || len(function.Body.Statements) != 1 {
		t.Fatalf("closure HIR lost resolved signature, capture or body: %#v", converted)
	}
}

func TestLowerRefExpressionFormsToManagedAddresses(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn references() -> i32 {
    var value: i32 = 1
    let readOnly = ref value
    let writable = ref mut value
    *writable = 42
    return *readOnly
}

`)
	if len(diagnostics) != 0 {
		t.Fatalf("ref expression lowering diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("ref expression MIR verification diagnostics: %+v", diagnostics)
	}
	var function *Function
	for index := range module.Functions {
		if module.Functions[index].Name == "references" {
			function = &module.Functions[index]
			break
		}
	}
	if function == nil {
		t.Fatal("references function missing from MIR")
	}
	addresses := make(map[string]int)
	for _, block := range function.Blocks {
		for _, instruction := range block.Instructions {
			if instruction.Op == OpAddress {
				addresses[instruction.Type]++
				if instruction.Slot < 0 || instruction.Slot >= len(function.Locals) || !function.Locals[instruction.Slot].Promoted {
					t.Errorf("reference expression does not use a promoted local: %+v", instruction)
				}
			}
		}
	}
	if addresses["ref i32"] != 1 || addresses["ref mut i32"] != 1 {
		t.Fatalf("ref spellings lowered to unexpected address instructions: %v", addresses)
	}
}

func TestFunctionValueEnvironmentIsAManagedRoot(t *testing.T) {
	paths, ok := ManagedPointerPaths("fn()->void", nil)
	if !ok || len(paths) != 1 || len(paths[0]) != 2 || paths[0][0] != 0 || paths[0][1] != 1 {
		t.Fatalf("function value managed pointer paths = %v, %v; want environment field {0,1}", paths, ok)
	}
}

func TestLowerClosureCaptureToEnvironmentAndCallableValue(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn apply(captured: i32) -> i32 {
    let add: fn(i32) -> i32 = fn(value) -> i32 { return captured + value }
    return add(2)
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("closure lowering diagnostics: %+v", diagnostics)
	}
	if len(module.Functions) < 2 {
		t.Fatalf("lowered module contains no generated closure function: %+v", module.Functions)
	}
}

func TestLowerTestingAssertAsVisibleRuntimeCall(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
import "std/testing"
fn main() { testing.assert(1 < 2) }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("testing.assert lowering diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("testing.assert MIR verification diagnostics: %+v", diagnostics)
	}
	found := false
	for _, function := range module.Functions {
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpCall && instruction.Callee == "testing.assert" && instruction.Type == "void" && len(instruction.Args) == 1 {
					found = true
				}
			}
		}
	}
	if !found {
		t.Fatal("testing.assert was not preserved as an explicit MIR call")
	}
}

func TestLowerStdMathOperationsToVerifiedPureInstructions(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
import "std/math" as numeric
fn wrap_add(a: i8, b: i8) -> i8 { return numeric.wrapping_add(a, b) }
fn wrap_sub(a: u16, b: u16) -> u16 { return numeric.wrapping_sub(a, b) }
fn wrap_mul(a: i32, b: i32) -> i32 { return numeric.wrapping_mul(a, b) }
fn checked_add(a: i64, b: i64) -> Option<i64> { return numeric.checked_add(a, b) }
fn checked_sub(a: u32, b: u32) -> Option<u32> { return numeric.checked_sub(a, b) }
fn checked_mul(a: i128, b: i128) -> Option<i128> { return numeric.checked_mul(a, b) }
fn saturating_add(a: i8, b: i8) -> i8 { return numeric.saturating_add(a, b) }
fn saturating_sub(a: u64, b: u64) -> u64 { return numeric.saturating_sub(a, b) }
fn saturating_mul(a: i128, b: i128) -> i128 { return numeric.saturating_mul(a, b) }
fn byte_add(a: byte, b: byte) -> byte { return numeric.wrapping_add(a, b) }
fn machine_add(a: int, b: int) -> Option<int> { return numeric.checked_add(a, b) }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("std.math lowering diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("std.math MIR verification diagnostics: %+v", diagnostics)
	}
	found := make(map[string]bool)
	for _, function := range module.Functions {
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpMath {
					found[instruction.Text] = true
					if instruction.Safepoint {
						t.Errorf("pure integer math operation marked as safepoint: %+v", instruction)
					}
				}
			}
		}
	}
	for _, operation := range []string{
		"wrapping_add", "wrapping_sub", "wrapping_mul",
		"checked_add", "checked_sub", "checked_mul",
		"saturating_add", "saturating_sub", "saturating_mul",
	} {
		if !found[operation] {
			t.Errorf("missing MIR operation %q: %v", operation, found)
		}
	}
	for index := range module.Functions {
		for blockIndex := range module.Functions[index].Blocks {
			for instructionIndex := range module.Functions[index].Blocks[blockIndex].Instructions {
				instruction := &module.Functions[index].Blocks[blockIndex].Instructions[instructionIndex]
				if instruction.Op == OpMath {
					instruction.Text = "wrapping_div"
					diagnostics := Verify(module)
					if !hasDiagnostic(diagnostics, "VX-MV076") {
						t.Fatalf("invalid integer math MIR was accepted: %+v", diagnostics)
					}
					return
				}
			}
		}
	}
	t.Fatal("no std.math MIR operation found")
}

func TestLowerCheckedCastToVerifiedInstruction(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn cast(value: f64) -> Option<i32> { return checked_cast::<i32>(value) }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("checked cast lowering diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("checked cast verifier diagnostics: %+v", diagnostics)
	}
	found := false
	for _, function := range module.Functions {
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpCheckedCast {
					found = true
					if instruction.Type != "Option<i32>" || instruction.Text != "i32" || instruction.Safepoint || len(instruction.Args) != 1 {
						t.Errorf("checked cast MIR has invalid shape: %+v", instruction)
					}
				}
			}
		}
	}
	if !found {
		t.Fatal("checked_cast did not lower to OpCheckedCast")
	}
	for functionIndex := range module.Functions {
		for blockIndex := range module.Functions[functionIndex].Blocks {
			for instructionIndex := range module.Functions[functionIndex].Blocks[blockIndex].Instructions {
				instruction := &module.Functions[functionIndex].Blocks[blockIndex].Instructions[instructionIndex]
				if instruction.Op == OpCheckedCast {
					instruction.Text = "str"
					if diagnostics := Verify(module); !hasDiagnostic(diagnostics, "VX-MV077") {
						t.Fatalf("malformed checked cast MIR was accepted: %+v", diagnostics)
					}
					return
				}
			}
		}
	}
}

func TestLowerGenericStructInstancesOnly(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
struct Box<T> { value: T }
fn get<T>(box: Box<T>) -> T { return box.value }
fn make() -> i32 {
    let first = Box::<i32> { value: 7 }
    return get(Box::<i32> { value: first.value })
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("generic struct lowering diagnostics: %+v", diagnostics)
	}
	if len(module.Structs) != 1 || module.Structs[0].Name != "Box<i32>" || len(module.Structs[0].Fields) != 1 || module.Structs[0].Fields[0].Type != "i32" {
		t.Fatalf("MIR generic struct layouts = %#v", module.Structs)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("generic struct MIR verification diagnostics: %+v", diagnostics)
	}
}

func TestLowerGenericStructConstructionInsideGenericFunction(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
struct Pair<T, U> { left: T, right: U }
fn pair<T, U>(left: T, right: U) -> Pair<T, U> {
    return Pair::<T, U> { left: left, right: right }
}
fn main() -> i32 {
    let value = pair::<i32, str>(42, "vex")
    return value.left
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("generic struct construction lowering diagnostics: %+v", diagnostics)
	}
	if len(module.Structs) != 1 || module.Structs[0].Name != "Pair<i32, str>" {
		t.Fatalf("specialized generic struct layout missing from MIR: %#v", module.Structs)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("generic struct construction MIR verification diagnostics: %+v", diagnostics)
	}
}

func TestLowerInterpolatedStringToRuntimeFormatting(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn render(value: i32) -> str { return f"value={value}" }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("interpolation lowering diagnostics: %+v", diagnostics)
	}
	var operations int
	for _, function := range module.Functions {
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op > OpDeferRun {
					operations++
				}
			}
		}
	}
	if operations < 2 {
		t.Fatalf("interpolation MIR operations = %d; want format and concatenation operations", operations)
	}
}

func TestLowerCustomDisplayInterpolationUsesDirectMethodCall(t *testing.T) {
	module, diagnostics := lowerSource(t, `module custom_display
interface Display { fn display(self: ref Self) -> str }
struct Point { x: i32 }
impl Point { fn display(self: ref Point) -> str { return "point" } }
fn render(point: Point) -> str { return f"value={point}" }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("custom Display lowering diagnostics: %+v", diagnostics)
	}
	target := sema.MethodSymbol("Point", "display")
	for _, function := range module.Functions {
		if function.Name != "render" {
			continue
		}
		var found bool
		var receiver int
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpCall && instruction.Callee == target {
					if instruction.Type != "str" || len(instruction.Args) != 1 {
						t.Fatalf("Display call shape = %+v", instruction)
					}
					receiver = instruction.Args[0]
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("render function did not call concrete Display method %q", target)
		}
		addressed := false
		receiverSlot := -1
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpAddress && instruction.Dest == receiver && instruction.Type == "ref Point" {
					addressed = true
					receiverSlot = instruction.Slot
				}
			}
		}
		if !addressed {
			t.Fatalf("Display receiver %d is not an explicit ref Point temporary", receiver)
		}
		for _, local := range function.Locals {
			if receiverSlot >= 0 && function.Locals[receiverSlot] == local && local.Type == "Point" && local.Promoted {
				return
			}
		}
		t.Fatalf("render function has no promoted call-scoped Display receiver: %+v", function.Locals)
	}
	t.Fatal("render function missing from MIR")
}

func TestLowerCustomDisplayInterpolationEvaluatesExpressionOnce(t *testing.T) {
	module, diagnostics := lowerSource(t, `module custom_display_once
interface Display { fn display(self: ref Self) -> str }
struct Point { x: i32 }
impl Point { fn display(self: ref Point) -> str { return "point" } }
fn make() -> Point { return Point { x: 1 } }
fn render() -> str { return f"value={make()}" }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("custom Display lowering diagnostics: %+v", diagnostics)
	}
	makeCalls, displayCalls := 0, 0
	for _, function := range module.Functions {
		if function.Name != "render" {
			continue
		}
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpCall && instruction.Callee == "make" {
					makeCalls++
				}
				if instruction.Op == OpCall && instruction.Callee == sema.MethodSymbol("Point", "display") {
					displayCalls++
				}
			}
		}
	}
	if makeCalls != 1 || displayCalls != 1 {
		t.Fatalf("interpolation calls: make=%d Display=%d; want one evaluation and one formatting call", makeCalls, displayCalls)
	}
}

func TestLowerGenericDisplayInterpolationUsesConcreteSpecialization(t *testing.T) {
	module, diagnostics := lowerSource(t, `module generic_custom_display
interface Display { fn display(self: ref Self) -> str }
struct Point { x: i32 }
impl Point { fn display(self: ref Point) -> str { return "point" } }
fn render<T: Display>(value: T) -> str { return f"value={value}" }
fn use(point: Point) -> str { return render::<Point>(point) }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("generic custom Display lowering diagnostics: %+v", diagnostics)
	}
	target := sema.MethodSymbol("Point", "display")
	for _, function := range module.Functions {
		if !strings.HasPrefix(function.Name, "render$g$") {
			continue
		}
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpCall && instruction.Callee == target && instruction.Type == "str" && len(instruction.Args) == 1 {
					return
				}
			}
		}
		t.Fatalf("generic specialization did not use concrete Display target %q", target)
	}
	t.Fatal("concrete Display generic specialization is missing")
}

func TestLowerFieldReferenceKeepsInteriorPointerLiveAtCall(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
struct Box { value: i32 }
fn sink(value: ref i32) {}
fn run() { let box = Box { value: 7 }; let field = ref box.value; sink(field) }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("field-reference lowering diagnostics: %+v", diagnostics)
	}
	for _, function := range module.Functions {
		if function.Name != "run" {
			continue
		}
		for _, block := range function.Blocks {
			for index, instruction := range block.Instructions {
				if instruction.Op != OpCall || instruction.Callee != "sink" || len(instruction.Args) != 1 {
					continue
				}
				for _, rootMap := range function.RootMaps {
					if rootMap.Block != block.ID || rootMap.Instruction != index {
						continue
					}
					for _, root := range rootMap.Roots {
						if root.Kind == RootValue && root.Index == instruction.Args[0] {
							return
						}
					}
				}
				t.Fatalf("field-reference argument %d was not rooted at call safepoint: %+v", instruction.Args[0], function.RootMaps)
			}
		}
	}
	t.Fatal("run function or sink call missing")
}

func TestLowerExpressionMatchBlockArms(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
enum State { Ready, Done }
fn choose(state: State) -> i32 {
    return match state {
        State.Ready => { let selected: i32 = 1; selected },
        State.Done => { 0 },
    }
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("block-valued match lowering diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("block-valued match MIR verification diagnostics: %+v", diagnostics)
	}
}

func TestLowerBranchesAndLoops(t *testing.T) {
	m, ds := lowerSource(t, "module test\nfn run() -> int { var x: int = 0; while x < 3 { if x == 1 { x += 1; } x += 1; } return x; }")
	if len(ds) > 0 {
		t.Fatalf("lower diagnostics: %#v", ds)
	}
	if len(m.Functions) != 1 || len(m.Functions[0].Blocks) < 7 {
		t.Fatalf("expected CFG blocks, got %#v", m)
	}
	if ds := Verify(m); len(ds) > 0 {
		t.Fatalf("verify: %#v", ds)
	}
}

func TestLowerIncludesInherentMethodsAsDirectFunctions(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
struct Counter { value: i32 }
impl Counter { fn current(self: ref Counter) -> i32 { return 7 } }
fn main() -> i32 { return 0 }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("inherent method lowering diagnostics: %+v", diagnostics)
	}
	want := "__vex_method_7_Counter_7_current"
	for _, function := range module.Functions {
		if function.Name == want {
			if function.Result != "i32" || len(function.Params) != 1 || function.Params[0].Type != "ref Counter" {
				t.Fatalf("lowered method signature mismatch: %+v", function)
			}
			return
		}
	}
	t.Fatalf("lowered method %q missing from MIR: %+v", want, module.Functions)
}

func TestLowerDirectMethodCallPassesBorrowedReceiverFirst(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
struct Counter { value: i32 }
impl Counter {
    fn add(self: ref Counter, amount: i32) -> i32 { return self.value + amount }
    fn set(self: ref mut Counter, value: i32) { self.value = value }
}
fn main() -> i32 {
    var counter = Counter { value: 3 }
    counter.set(5)
    return counter.add(4)
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("method call lowering diagnostics: %+v", diagnostics)
	}
	var main *Function
	for index := range module.Functions {
		if module.Functions[index].Name == "main" {
			main = &module.Functions[index]
		}
	}
	if main == nil {
		t.Fatal("main function missing")
	}
	callFound, addressFound, fieldAddressFound, fieldStoreFound := false, false, false, false
	for _, function := range module.Functions {
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpAddress {
					addressFound = true
				}
				if instruction.Op == OpFieldAddress {
					fieldAddressFound = true
				}
				if instruction.Op == OpDerefStore {
					fieldStoreFound = true
				}
				if instruction.Op == OpCall && instruction.Callee == sema.MethodSymbol("Counter", "add") {
					callFound = true
					if len(instruction.Args) != 2 {
						t.Fatalf("method call args = %v, want receiver then explicit argument", instruction.Args)
					}
				}
			}
		}
	}
	if !callFound || !addressFound || !fieldAddressFound || !fieldStoreFound {
		t.Fatalf("method call, implicit borrow, field address, or referenced field store missing: call=%t address=%t fieldAddress=%t fieldStore=%t", callFound, addressFound, fieldAddressFound, fieldStoreFound)
	}
}

func TestLowerTemporaryMethodReceiverToPromotedCallLocal(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
struct Counter { value: i32 }
impl Counter {
    fn read(self: ref Counter) -> i32 { return self.value }
    fn bump(self: ref mut Counter) { self.value += 1 }
}
fn make_counter() -> Counter { return Counter { value: 8 } }
fn main() -> i32 { make_counter().bump(); return make_counter().read() }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("temporary receiver lowering diagnostics: %+v", diagnostics)
	}
	for _, function := range module.Functions {
		if function.Name != "main" {
			continue
		}
		readAddressed, bumpAddressed := false, false
		readCalled, bumpCalled := false, false
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpAddress {
					if instruction.Slot < 0 || instruction.Slot >= len(function.Locals) || !function.Locals[instruction.Slot].Promoted || function.Locals[instruction.Slot].Type != "Counter" {
						t.Fatalf("temporary receiver address does not use a promoted Counter local: %+v", instruction)
					}
					if function.Locals[instruction.Slot].Mutable {
						bumpAddressed = true
					} else {
						readAddressed = true
					}
					if function.Locals[instruction.Slot].Mutable {
						bumpAddressed = true
					} else {
						readAddressed = true
					}
				}
				if instruction.Op == OpCall && (instruction.Callee == sema.MethodSymbol("Counter", "read") || instruction.Callee == sema.MethodSymbol("Counter", "bump")) {
					if len(instruction.Args) != 1 {
						t.Fatalf("temporary receiver was not passed as the method receiver: %+v", instruction)
					}
					if instruction.Callee == sema.MethodSymbol("Counter", "read") {
						readCalled = true
					} else {
						bumpCalled = true
					}
				}
			}
		}
		if !readAddressed || !bumpAddressed || !readCalled || !bumpCalled {
			t.Fatalf("temporary receiver method call missing: read_address=%t bump_address=%t read_call=%t bump_call=%t", readAddressed, bumpAddressed, readCalled, bumpCalled)
		}
		return
	}
	t.Fatal("main function missing")
}

func TestLowerNestedFieldUpdateThroughMutableReference(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
struct Inner { value: i32 }
struct Outer { inner: Inner }
struct Box { inner: ref mut Inner }
fn update(value: ref mut Outer, delta: i32) { value.inner.value += delta }
fn update_box(value: ref mut Box) { value.inner.value += 1 }
fn update_held_reference() { var inner = Inner { value: 1 }; let box = Box { inner: &mut inner }; box.inner.value = 2 }
fn write_after_call(value: ref mut Outer) { value.inner.value = mutate(value) }
fn mutate(value: ref mut Outer) -> i32 { value.inner.value = 7; return 8 }
fn main() -> i32 { var outer = Outer { inner: Inner { value: 3 } }; let alias = &mut outer; update(alias, 2); return outer.inner.value }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("nested reference field lowering diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("nested reference field MIR verification diagnostics: %+v", diagnostics)
	}
	for _, function := range module.Functions {
		if function.Name != "update" && function.Name != "update_box" && function.Name != "update_held_reference" {
			continue
		}
		fieldAddresses, dereferenceStores, keepAlives := 0, 0, 0
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpFieldAddress {
					fieldAddresses++
				}
				if instruction.Op == OpDerefStore {
					dereferenceStores++
				}
				if instruction.Op == OpKeepAlive {
					keepAlives++
				}
			}
		}
		if fieldAddresses == 0 || dereferenceStores == 0 || keepAlives == 0 {
			t.Errorf("%s field assignment did not use typed field addresses, dereference stores, and owner retention: addresses=%d stores=%d keepalives=%d", function.Name, fieldAddresses, dereferenceStores, keepAlives)
		}
	}
	for _, function := range module.Functions {
		if function.Name != "write_after_call" {
			continue
		}
		callIndex, fieldAddressIndex, storeIndex := -1, -1, -1
		for _, block := range function.Blocks {
			for index, instruction := range block.Instructions {
				if instruction.Op == OpCall && instruction.Callee == "mutate" {
					callIndex = index
				}
				if instruction.Op == OpFieldAddress {
					fieldAddressIndex = index
				}
				if instruction.Op == OpDerefStore {
					storeIndex = index
				}
			}
		}
		if fieldAddressIndex < 0 || callIndex <= fieldAddressIndex || storeIndex <= callIndex {
			t.Fatalf("nested direct assignment target/RHS/store order = %d/%d/%d", fieldAddressIndex, callIndex, storeIndex)
		}
		return
	}
	t.Fatal("write_after_call function missing")
}

func TestLowerValueFieldAssignmentsThroughHIR(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
struct Inner { value: i32 }
struct Outer { inner: Inner }
fn rhs() -> i32 { return 2 }
fn update() { var outer = Outer { inner: Inner { value: 1 } }; outer.inner.value += rhs() }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("local nested field assignment diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("local nested field assignment MIR verification diagnostics: %+v", diagnostics)
	}
	for _, function := range module.Functions {
		if function.Name != "update" {
			continue
		}
		fieldAddress, oldValue, call, combine, store, keepAlive := -1, -1, -1, -1, -1, -1
		for _, block := range function.Blocks {
			for index, instruction := range block.Instructions {
				switch instruction.Op {
				case OpFieldAddress:
					if fieldAddress < 0 {
						fieldAddress = index
					}
				case OpDeref:
					if oldValue < 0 {
						oldValue = index
					}
				case OpCall:
					if instruction.Callee == "rhs" {
						call = index
					}
				case OpBinary:
					if instruction.Text == "+" {
						combine = index
					}
				case OpDerefStore:
					store = index
				case OpKeepAlive:
					if store >= 0 && keepAlive < 0 {
						keepAlive = index
					}
				case OpFieldStore:
					t.Fatal("local value field assignment unexpectedly bypassed its typed HIR target")
				}
			}
		}
		if fieldAddress < 0 || oldValue <= fieldAddress || call <= oldValue || combine <= call || store <= combine || keepAlive <= store {
			t.Fatalf("field compound assignment order = address:%d old:%d rhs:%d combine:%d store:%d keepalive:%d", fieldAddress, oldValue, call, combine, store, keepAlive)
		}
		return
	}
	t.Fatal("update function missing")
}

func TestLowerArrayAndMutableSliceAssignmentsThroughHIR(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn index() -> i32 { return 0 }
fn rhs() -> i32 { return 2 }
fn update_array() { var values: [2]i32 = [1, 2]; values[index()] = rhs() }
fn update_slice() { var values: [2]i32 = [1, 2]; let view: []mut i32 = values[..]; view[index()] += rhs() }
fn update_subslice() { var values: [2]i32 = [1, 2]; values[0..2][index()] = rhs() }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("indexed assignment diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("indexed assignment MIR verification diagnostics: %+v", diagnostics)
	}
	for _, test := range []struct {
		function string
		store    Op
	}{
		{function: "update_array", store: OpIndexStore},
		{function: "update_slice", store: OpSliceStore},
		{function: "update_subslice", store: OpSliceStore},
	} {
		indexCall, boundsCheck, foundRHSCall, foundStore := -1, -1, -1, -1
		for _, function := range module.Functions {
			if function.Name != test.function {
				continue
			}
			for _, block := range function.Blocks {
				for index, instruction := range block.Instructions {
					if instruction.Op == OpCall && instruction.Callee == "index" {
						indexCall = index
					}
					if instruction.Op == OpIndex {
						boundsCheck = index
					}
					if instruction.Op == OpCall && instruction.Callee == "rhs" {
						foundRHSCall = index
					}
					if instruction.Op == test.store {
						foundStore = index
					}
				}
			}
		}
		if indexCall < 0 || boundsCheck <= indexCall || foundRHSCall <= boundsCheck || foundStore <= foundRHSCall {
			t.Errorf("%s indexed target evaluation/check/RHS/store order = %d/%d/%d/%d", test.function, indexCall, boundsCheck, foundRHSCall, foundStore)
		}
	}
}

func TestLowerAddressableFieldMethodReceiverKeepsItsOwnerAlive(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
struct Inner { value: i32 }
struct Outer { inner: Inner }
impl Inner {
    fn read(self: ref Inner) -> i32 { return self.value }
    fn increment(self: ref mut Inner) { self.value += 1 }
}
fn main() -> i32 { var outer = Outer { inner: Inner { value: 3 } }; outer.inner.increment(); return outer.inner.read() }
fn through_reference(value: ref mut Outer) { (*value).inner.increment() }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("field receiver lowering diagnostics: %+v", diagnostics)
	}
	fieldAddress, keepAlive, methodCall := false, false, false
	callBlock, callIndex, owner := -1, -1, -1
	for _, function := range module.Functions {
		if function.Name != "main" {
			continue
		}
		for _, block := range function.Blocks {
			for index, instruction := range block.Instructions {
				fieldAddress = fieldAddress || instruction.Op == OpFieldAddress
				if instruction.Op == OpKeepAlive && !keepAlive {
					keepAlive = true
					owner = instruction.Left
				}
				if instruction.Op == OpCall && instruction.Callee == sema.MethodSymbol("Inner", "increment") {
					methodCall = true
					callBlock, callIndex = block.ID, index
				}
			}
		}
		for _, rootMap := range function.RootMaps {
			if rootMap.Block != callBlock || rootMap.Instruction != callIndex {
				continue
			}
			for _, root := range rootMap.Roots {
				if root.Kind == RootValue && root.Index == owner {
					return
				}
			}
		}
	}
	if !fieldAddress || !keepAlive || !methodCall {
		t.Fatalf("field receiver lowering missing address, owner root, or call: address=%t keep_alive=%t call=%t", fieldAddress, keepAlive, methodCall)
	}
	t.Fatal("containing managed object was not rooted across the field receiver call")
}

func TestLowerForInArrayAndSlice(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn sum(items: []i32) -> i32 { var total: i32 = 0; for item in items { total += item }; return total }
fn main() -> i32 { let values: [2]i32 = [10, 20]; var total: i32 = 0; for item in values { total += item }; return total + sum(values[..]) }`)
	if len(diagnostics) != 0 {
		t.Fatalf("for-in lowering diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("verify for-in MIR: %+v", diagnostics)
	}
	sliceLengths := 0
	for _, fn := range module.Functions {
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpSliceLen {
					sliceLengths++
				}
			}
		}
	}
	if sliceLengths != 1 {
		t.Fatalf("slice length operations = %d, want 1", sliceLengths)
	}
}

func TestLowerTextByteLengthAsPureMIRInstruction(t *testing.T) {
	module, diagnostics := lowerSource(t, `module text_bytes
import "std/text"
fn main() -> i32 { return 0 }
fn size(value: str) -> u64 { return text.byte_length(value) }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("text.byte_length lowering diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("text.byte_length MIR verification: %+v", diagnostics)
	}
	for _, function := range module.Functions {
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpStringLen {
					if instruction.Type != "u64" || instruction.Safepoint {
						t.Fatalf("string length operation has wrong type/safepoint: %+v", instruction)
					}
					return
				}
			}
		}
	}
	t.Fatal("text.byte_length did not lower to OpStringLen")
}

func TestLowerArrayToSlicePromotesBackingArray(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn first(items: []i32) -> i32 { return items[0] }
fn main() -> i32 {
    let values: [2]i32 = [10, 20]
    return first(values[..])
}`)
	if len(diagnostics) != 0 {
		t.Fatalf("slice lowering diagnostics: %+v", diagnostics)
	}
	main := module.Functions[1]
	found := false
	for _, local := range main.Locals {
		if local.Name == "values" && local.Promoted {
			found = true
		}
	}
	if !found {
		t.Fatal("array backing a slice was not promoted")
	}
	for _, block := range main.Blocks {
		for _, instruction := range block.Instructions {
			if instruction.Op == OpSlice && instruction.Type == "[]i32" {
				return
			}
		}
	}
	t.Fatal("array-to-slice conversion did not lower to OpSlice")
}

func TestLowerTemporaryArrayToReadonlySlicePromotesBackingArray(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn first(items: []i32) -> i32 { return items[0] }
fn main() -> i32 { return first([10i32, 20i32][..]) }`)
	if len(diagnostics) != 0 {
		t.Fatalf("temporary slice lowering diagnostics: %+v", diagnostics)
	}
	main := module.Functions[1]
	temporarySlot := -1
	for slot, local := range main.Locals {
		if strings.HasPrefix(local.Name, "$slice.temporary.") {
			if !local.Promoted || local.Type != "[2]i32" {
				t.Fatalf("temporary slice backing local is not promoted [2]i32: %+v", local)
			}
			temporarySlot = slot
		}
	}
	if temporarySlot < 0 {
		t.Fatal("temporary array backing local was not created")
	}
	stored, viewed := false, false
	for _, block := range main.Blocks {
		for _, instruction := range block.Instructions {
			if instruction.Op == OpStore && instruction.Slot == temporarySlot && instruction.Type == "[2]i32" {
				stored = true
			}
			if instruction.Op == OpSlice && instruction.Slot == temporarySlot && instruction.Type == "[]i32" {
				viewed = true
			}
		}
	}
	if !stored || !viewed {
		t.Fatalf("temporary backing not stored before slice construction: stored=%t viewed=%t", stored, viewed)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("temporary slice MIR verification: %+v", diagnostics)
	}
}

func TestLowerReturnedTemporaryArraySlicePromotesBackingArray(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn make_view() -> []str { return ["first", "second"][..] }
fn main() { let view = make_view(); let first = view[0] }`)
	if len(diagnostics) != 0 {
		t.Fatalf("returned temporary slice lowering diagnostics: %+v", diagnostics)
	}
	makeView := module.Functions[0]
	var backingSlot = -1
	for slot, local := range makeView.Locals {
		if strings.HasPrefix(local.Name, "$slice.temporary.") {
			if !local.Promoted || local.Type != "[2]str" {
				t.Fatalf("returned slice backing local is not promoted [2]str: %+v", local)
			}
			backingSlot = slot
		}
	}
	if backingSlot < 0 {
		t.Fatal("returned temporary slice backing local was not created")
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("returned temporary slice MIR verification: %+v", diagnostics)
	}
}

func TestLowerSliceRangeChecksAndPreservesViewType(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn middle(items: []i32, start: i32, end: i32) -> []i32 { return items[start..end] }
fn main() -> i32 {
    let values: [4]i32 = [10, 20, 30, 40]
    return middle(values[..], 1, 3)[0]
}`)
	if len(diagnostics) != 0 {
		t.Fatalf("slice-range lowering diagnostics: %+v", diagnostics)
	}
	found := false
	for _, function := range module.Functions {
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpSliceRange && instruction.Type == "[]i32" && len(instruction.Args) == 1 {
					found = true
				}
			}
		}
	}
	if !found {
		t.Fatal("slice range did not lower to typed MIR")
	}
}

func TestLowerMutableSliceStores(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn set(items: []mut i32) { items[0] = 5; items[1] += 2; items[0..1][0] += 3 }
fn readonly(items: []mut i32) -> []i32 { return items[..] }
fn main() { var values: [2]i32 = [1, 2]; set(values[..]) }`)
	if len(diagnostics) != 0 {
		t.Fatalf("mutable slice lowering diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("verify mutable slice MIR: %+v", diagnostics)
	}
	stores := 0
	for _, fn := range module.Functions {
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpSliceStore {
					stores++
				}
			}
		}
	}
	if stores != 3 {
		t.Fatalf("slice stores = %d, want 3", stores)
	}
}

func TestLowerExhaustiveUnitEnumMatch(t *testing.T) {
	module, diagnostics := lowerSource(t, "module test\nenum State { Ready, Done }\nfn code(state: State) -> i32 { match state { State.Ready => { return 1 }, State.Done => { return 0 }, } }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("enum lowering diagnostics: %+v", diagnostics)
	}
	if len(module.Enums) != 1 || module.Enums[0].Name != "State" || len(module.Enums[0].Variants) != 2 {
		t.Fatalf("enum layout = %+v", module.Enums)
	}
	constructors, comparisons, matchedBranches := 0, 0, 0
	for _, block := range module.Functions[0].Blocks {
		for _, instruction := range block.Instructions {
			if instruction.Op == OpEnumConst {
				constructors++
			}
			if instruction.Op == OpBinary && instruction.Text == "==" && instruction.Type == "bool" {
				comparisons++
			}
		}
		if block.Terminator.Op == TermCondBranch {
			matchedBranches++
		}
	}
	if constructors != 2 || comparisons != 2 || matchedBranches != 2 {
		t.Fatalf("lowered enum match has constructors=%d comparisons=%d conditional branches=%d", constructors, comparisons, matchedBranches)
	}
}

func TestLowerExpressionMatchToValueJoin(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
enum State { Ready, Done }
fn code(state: State) -> i32 {
    return match state {
        State.Ready => 1,
        State.Done => 0,
    }
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("expression match lowering diagnostics: %+v", diagnostics)
	}
	function := module.Functions[0]
	branches, stores, loads := 0, 0, 0
	for _, block := range function.Blocks {
		if block.Terminator.Op == TermCondBranch {
			branches++
		}
		for _, instruction := range block.Instructions {
			if instruction.Op == OpStore {
				stores++
			}
			if instruction.Op == OpLoad {
				loads++
			}
		}
	}
	if branches != 2 || stores < 2 || loads < 1 {
		t.Fatalf("match value join shape: branches=%d stores=%d loads=%d", branches, stores, loads)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("verify: %+v", diagnostics)
	}
}

func TestLowerPayloadExpressionMatchExtractsBoundField(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
enum Message { Empty, Text(str) }
fn unwrap(message: Message) -> str {
    return match message {
        Message.Empty => "empty",
        Message.Text(text) => text,
    }
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("payload expression match lowering diagnostics: %+v", diagnostics)
	}
	found := false
	for _, block := range module.Functions[0].Blocks {
		for _, instruction := range block.Instructions {
			found = found || instruction.Op == OpEnumPayload
		}
	}
	if !found {
		t.Fatal("expression match did not extract its bound payload")
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("verify: %+v", diagnostics)
	}
}

func TestLowerTupleDestructuringBindings(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn sum(pair: (i32, (i32, bool))) -> i32 {
    let (left, (right, _)) = pair
    return left + right
}
fn bump(pair: (i32, i32)) -> i32 {
    var (left, right) = pair
    left += 1
    return left + right
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("tuple binding lowering diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("verify: %+v", diagnostics)
	}
	for _, function := range module.Functions {
		fields := 0
		for _, local := range function.Locals {
			if (local.Name == "left" || local.Name == "right") && function.Name == "bump" && !local.Mutable {
				t.Errorf("var destructured local %q is immutable", local.Name)
			}
		}
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpField {
					fields++
				}
			}
		}
		if fields < 2 {
			t.Errorf("function %s lowered %d tuple projections, want at least two", function.Name, fields)
		}
	}
}

func TestLowerPositionalEnumPayloadLiteralPatterns(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
enum Maybe { None, Some(i32) }
fn expression(value: Maybe) -> i32 { return match value { Maybe.None => 0, Maybe.Some(7) => 7, Maybe.Some(other) => other } }
fn statement(value: Maybe) -> i32 { var result: i32 = 0; match value { Maybe.Some(7) => { result = 7 }, Maybe.Some(other) => { result = other }, Maybe.None => {} } return result }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("payload literal lowering diagnostics: %+v", diagnostics)
	}
	for _, function := range module.Functions {
		payloads, comparisons := 0, 0
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpEnumPayload && instruction.Type == "i32" {
					payloads++
				}
				if instruction.Op == OpBinary && instruction.Text == "==" && instruction.Type == "bool" {
					comparisons++
				}
			}
		}
		if payloads == 0 || comparisons < 3 {
			t.Fatalf("function %s lacks payload extraction and comparisons: payloads=%d comparisons=%d", function.Name, payloads, comparisons)
		}
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("verify: %+v", diagnostics)
	}
}
func TestLowerNamedEnumConstructionAndPatternBindings(t *testing.T) {
	text := "module test\nenum Message { Empty, Record { code: i32, text: str } }\nfn make() -> Message { return Message.Record { text: \"value\", code: 23 } }\nfn read(message: Message) -> str { return match message { Message.Empty => \"empty\", Message.Record { text: text, code: _ } => text, } }\n"
	module, diagnostics := lowerSource(t, text)
	if len(diagnostics) != 0 {
		t.Fatalf("named enum lowering diagnostics: %+v", diagnostics)
	}
	constructor := false
	for _, block := range module.Functions[0].Blocks {
		for _, instruction := range block.Instructions {
			if instruction.Op == OpEnumConstruct && instruction.Type == "Message" {
				constructor = len(instruction.Args) == 2
			}
		}
	}
	if !constructor {
		t.Fatal("named constructor did not lower payload fields")
	}
	fieldExtracted := false
	for _, block := range module.Functions[1].Blocks {
		for _, instruction := range block.Instructions {
			fieldExtracted = fieldExtracted || instruction.Op == OpEnumPayload && instruction.Type == "str" && instruction.Right == 1
		}
	}
	if !fieldExtracted {
		t.Fatal("named pattern did not extract the declared string field")
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("verify: %+v", diagnostics)
	}
}

func TestLowerNamedEnumPayloadLiteralAndNestedStructPatterns(t *testing.T) {
	sourceText := `module named_enum_nested_pattern
struct Point { x: i32 }
enum Message { Record { enabled: bool, point: Point } }
fn chooseValue(message: Message) -> bool {
    return match message {
        Message.Record { enabled: false | true, point: Point { x: 7 } } => true,
        _ => false,
    }
}
`
	module, diagnostics := lowerSource(t, sourceText)
	if len(diagnostics) != 0 {
		t.Fatalf("nested named enum lowering diagnostics: %+v", diagnostics)
	}
	if len(module.Functions) != 1 {
		t.Fatalf("lowered functions = %d, want one", len(module.Functions))
	}
	tags, payloads, fields, comparisons := 0, 0, 0, 0
	for _, block := range module.Functions[0].Blocks {
		for _, instruction := range block.Instructions {
			switch instruction.Op {
			case OpEnumTag:
				tags++
			case OpEnumPayload:
				payloads++
			case OpField:
				fields++
			case OpBinary:
				if instruction.Text == "==" {
					comparisons++
				}
			}
		}
	}
	if tags == 0 || payloads < 2 || fields == 0 || comparisons < 2 {
		t.Fatalf("nested enum MIR lacks recursive tests: tag=%d payload=%d field=%d comparisons=%d", tags, payloads, fields, comparisons)
	}
}

func TestLowerNamedEnumPayloadNestedTupleAndEnumPatternsThroughHIR(t *testing.T) {
	sourceText := `module named_enum_recursive_hir
enum Status { Count(i32), Off }
enum Envelope { Packet { item: (bool, Status) } }
fn read(input: Envelope) -> i32 {
    return match input {
        Envelope.Packet { item: (true, Status.Count(number)) } => number,
        _ => 0,
    }
}
	`
	tokens, lexDiagnostics := lexer.Lex(source.New("nested-named-enum.vx", []byte(sourceText)))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	function := program.Declarations[2].(*parser.Function)
	returned := function.Body.Statements[0].(*parser.ReturnStmt)
	converted, ok := buildHIRExpr(returned.Value, typed)
	if !ok {
		t.Fatal("recursive named enum payload pattern did not convert to HIR")
	}
	match, ok := converted.(*hir.MatchExpr)
	if !ok || len(match.Arms) == 0 {
		t.Fatalf("recursive named enum match HIR = %#v", converted)
	}
	outer := match.Arms[0].Pattern
	if outer.Kind != hir.MatchEnumVariant || len(outer.Fields) != 1 || outer.Fields[0].Nested == nil {
		t.Fatalf("named enum payload pattern HIR = %#v", outer)
	}
	tuple := outer.Fields[0].Nested
	if tuple.Kind != hir.MatchTuple || len(tuple.Fields) != 2 || tuple.Fields[1].Nested == nil {
		t.Fatalf("nested tuple payload HIR = %#v", tuple)
	}
	inner := tuple.Fields[1].Nested
	if inner.Kind != hir.MatchEnumVariant || len(inner.Payload) != 1 || inner.Payload[0].Name != "number" {
		t.Fatalf("nested enum payload HIR = %#v", inner)
	}

	module, diagnostics := lowerSource(t, sourceText)
	if len(diagnostics) != 0 {
		t.Fatalf("recursive named enum HIR lowering diagnostics: %+v", diagnostics)
	}
	if len(module.Functions) != 1 {
		t.Fatalf("lowered functions = %d, want one", len(module.Functions))
	}
	tags, payloads, tupleFields, comparisons := 0, 0, 0, 0
	for _, block := range module.Functions[0].Blocks {
		for _, instruction := range block.Instructions {
			switch instruction.Op {
			case OpEnumTag:
				tags++
			case OpEnumPayload:
				payloads++
			case OpField:
				tupleFields++
			case OpBinary:
				if instruction.Text == "==" {
					comparisons++
				}
			}
		}
	}
	if tags < 2 || payloads < 2 || tupleFields < 2 || comparisons == 0 {
		t.Fatalf("nested named enum MIR lacks recursive extraction/tests: tags=%d payloads=%d tuple fields=%d comparisons=%d", tags, payloads, tupleFields, comparisons)
	}
}

func TestBuildHIRPreservesRecursiveNamedEnumPayloadPatternsInMatchStatements(t *testing.T) {
	text := `module named_enum_recursive_statement_hir
enum Status { Count(i32), Off }
enum Envelope { Packet { item: (bool, Status) } }
fn read(input: Envelope) -> i32 {
    match input {
        Envelope.Packet { item: (true, Status.Count(number)) } => { return number },
        _ => { return 0 },
    }
}
`
	tokens, lexDiagnostics := lexer.Lex(source.New("nested-named-enum-stmt.vx", []byte(text)))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semanticDiagnostics := sema.Check(program)
	if len(semanticDiagnostics) != 0 {
		t.Fatalf("semantic diagnostics: %+v", semanticDiagnostics)
	}
	function := program.Declarations[2].(*parser.Function)
	statement := function.Body.Statements[0].(*parser.MatchStmt)
	converted, ok := buildHIRStmt(statement, typed)
	if !ok {
		t.Fatal("recursive named enum payload statement did not convert to HIR")
	}
	match, ok := converted.(*hir.MatchStmt)
	if !ok || len(match.Arms) == 0 {
		t.Fatalf("recursive named enum statement HIR = %#v", converted)
	}
	outer := match.Arms[0].Pattern
	if outer.Kind != hir.MatchEnumVariant || len(outer.Fields) != 1 || outer.Fields[0].Nested == nil {
		t.Fatalf("named enum statement payload HIR = %#v", outer)
	}
	tuple := outer.Fields[0].Nested
	if tuple.Kind != hir.MatchTuple || len(tuple.Fields) != 2 || tuple.Fields[1].Nested == nil || tuple.Fields[1].Nested.Kind != hir.MatchEnumVariant {
		t.Fatalf("nested tuple/enum statement payload HIR = %#v", tuple)
	}
}

func TestVerifyEnumConstructorPayloadArity(t *testing.T) {
	module, diagnostics := lowerSource(t, "module test\nenum Pair { Value { left: i32, right: bool } }\nfn make() -> Pair { return Pair.Value { left: 1, right: true } }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("lower diagnostics: %+v", diagnostics)
	}
	for blockIndex := range module.Functions[0].Blocks {
		for instructionIndex := range module.Functions[0].Blocks[blockIndex].Instructions {
			instruction := &module.Functions[0].Blocks[blockIndex].Instructions[instructionIndex]
			if instruction.Op == OpEnumConstruct {
				instruction.Args = instruction.Args[:1]
				goto verify
			}
		}
	}
	t.Fatal("fixture did not contain an enum constructor")

verify:
	for _, diagnostic := range Verify(module) {
		if diagnostic.Code == "VX-MV067" {
			return
		}
	}
	t.Fatal("verifier accepted an enum constructor with a missing named payload field")
}

func TestLowerGuardedStatementAndExpressionMatches(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
enum State { Count(i32), Off }
fn expression(state: State) -> i32 {
    return match state {
        State.Count(count) if count > 0 => count,
        State.Count(_) => 0,
        State.Off => 1,
    }
}

fn statement(state: State) -> i32 {
    match state {
        State.Count(count) if count > 0 => { return count },
        State.Count(_) => { return 0 },
        State.Off => { return 1 },
    }
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("guarded match lowering diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("guarded match verifier diagnostics: %+v", diagnostics)
	}
	for _, function := range module.Functions {
		guardBranches := 0
		for _, block := range function.Blocks {
			if block.Terminator.Op == TermCondBranch {
				guardBranches++
			}
		}
		if guardBranches == 0 {
			t.Errorf("function %s did not lower a guard branch", function.Name)
		}
	}
}

func TestExpressionMatchEvaluatesScrutineeOnce(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
enum State { Ready, Done }
fn current() -> State { return State.Ready }
fn code() -> i32 {
    return match current() {
        State.Ready => 1,
        State.Done => 0,
    }
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("single-evaluation match diagnostics: %+v", diagnostics)
	}
	calls := 0
	for _, block := range module.Functions[1].Blocks {
		for _, instruction := range block.Instructions {
			if instruction.Op == OpCall && instruction.Callee == "current" {
				calls++
			}
		}
	}
	if calls != 1 {
		t.Fatalf("scrutinee call count = %d, want 1", calls)
	}
}

func TestLowerConditionalExpressionWithBlockValues(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn choose(flag: bool, value: i32) -> i32 {
    return if flag {
        let next = value + 1
        next
    } else {
        value
    }
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("conditional expression lowering diagnostics: %+v", diagnostics)
	}
	function := module.Functions[0]
	branches, stores, loads := 0, 0, 0
	for _, block := range function.Blocks {
		if block.Terminator.Op == TermCondBranch {
			branches++
		}
		for _, instruction := range block.Instructions {
			switch instruction.Op {
			case OpStore:
				stores++
			case OpLoad:
				loads++
			}
		}
	}
	if branches != 1 || stores < 2 || loads < 1 {
		t.Fatalf("conditional value join: branches=%d stores=%d loads=%d", branches, stores, loads)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("verify: %+v", diagnostics)
	}
}

func TestLowerPayloadEnumConstructionAndTagMatch(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
enum Message { Empty, Text(str) }
fn make_message() -> Message { return Message.Text("hello") }
fn consume(value: i32) {}
fn keep(message: Message) { let copy = message; consume(1); let after = copy; }
fn kind(message: Message) -> i32 {
    match message {
        Message.Empty => { return 0 },
        Message.Text => { return 1 },
    }
}

`)
	if len(diagnostics) != 0 {
		t.Fatalf("payload enum lowering diagnostics: %+v", diagnostics)
	}
	if len(module.Enums) != 1 || len(module.Enums[0].VariantFields) != 2 || module.Enums[0].VariantFields[1][0].Type != "str" {
		t.Fatalf("payload enum layout missing from MIR: %+v", module.Enums)
	}
	constructors, tagReads := 0, 0
	rootedPayload := false
	for _, function := range module.Functions {
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpEnumConstruct {
					constructors++
				}
				if instruction.Op == OpEnumTag {
					tagReads++
				}
			}
		}
		if function.Name == "keep" {
			for _, rootMap := range function.RootMaps {
				block := function.Blocks[rootMap.Block]
				if block.Instructions[rootMap.Instruction].Op != OpCall {
					continue
				}
				for _, root := range rootMap.Roots {
					if root.Kind == RootLocal && function.Locals[root.Index].Name == "copy" && equalPath(root.Path, []int{0, 2, 0, 0}) {
						rootedPayload = true
					}
				}
			}
		}
	}
	if constructors != 1 || tagReads != 1 || !rootedPayload {
		t.Fatalf("payload enum MIR has constructors=%d tag reads=%d rooted payload=%v", constructors, tagReads, rootedPayload)
	}
}

func TestLowerGenericOptionConstructionAndMatch(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn make_some() -> Option<i32> { return Some(7); }
fn make_none() -> Option<i32> { return None; }
fn make_nested() -> Option<Option<i32>> { return Some(Some(7)); }
fn make_unit() -> Option<()> { return Some(()); }
enum Box<T> { Value(T), Empty }
fn make_box() -> Box<i32> { return Box.Value(8); }
fn read_box(value: Box<i32>) -> i32 { return match value { Box.Value(item) => item, Box.Empty => 0 }; }
fn unwrap(value: Option<i32>) -> i32 {
    return match value { Some(item) => item, None => 0 };
}

`)
	if len(diagnostics) != 0 {
		t.Fatalf("generic option lowering diagnostics: %+v", diagnostics)
	}
	found, foundBox := false, false
	for _, enum := range module.Enums {
		if enum.Name == "Option<i32>" && len(enum.Variants) == 2 && len(enum.VariantFields[0]) == 1 && enum.VariantFields[0][0].Type == "i32" {
			found = true
		}
		if enum.Name == "Box<i32>" && len(enum.VariantFields) == 2 && enum.VariantFields[0][0].Type == "i32" {
			foundBox = true
		}
	}
	if !found || !foundBox {
		t.Fatalf("instantiated generic enum layout missing (Option=%v, Box=%v): %+v", found, foundBox, module.Enums)
	}
	if ds := Verify(module); len(ds) != 0 {
		t.Fatalf("generic option MIR verification: %+v", ds)
	}
}

func TestLowerOptionAndResultPropagation(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn maybe(flag: bool) -> Option<i32> { if flag { return Some(7); } return None; }
fn get(flag: bool) -> Option<i32> { let value = maybe(flag)?; return Some(value + 1); }
fn answer(flag: bool) -> Result<i32, str> { if flag { return Ok(8); } return Err("stop"); }
fn relay(flag: bool) -> Result<i32, str> { let value = answer(flag)?; return Ok(value + 1); }
fn complete(flag: bool) -> Result<(), str> { if flag { return Ok(()); } return Err("failed"); }
fn finish(flag: bool) -> Result<(), str> { complete(flag)?; return Ok(()); }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("propagation lowering diagnostics: %+v", diagnostics)
	}
	if ds := Verify(module); len(ds) != 0 {
		t.Fatalf("propagation MIR verification: %+v", ds)
	}
	returns := 0
	for _, function := range module.Functions {
		if function.Name != "get" && function.Name != "relay" {
			continue
		}
		for _, block := range function.Blocks {
			if block.Terminator.Op == TermReturn {
				returns++
			}
		}
	}
	if returns < 4 {
		t.Fatalf("expected early-propagation and normal returns, got %d", returns)
	}
}

func TestLowerPayloadMatchBindingProducesNoDiagnostics(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
enum Message { Empty, Ref(ref i32) }
fn consume(value: ref i32) {}
fn use(message: Message) {
    match message {
        Message.Empty => {},
        Message.Ref(value) => { consume(value); consume(value) },
    }
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("payload match lowering diagnostics: %+v", diagnostics)
	}
	var extract, rootedBinding bool
	for _, function := range module.Functions {
		if function.Name != "use" {
			continue
		}
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpEnumPayload && instruction.Type == "ref i32" && instruction.Slot == 1 && instruction.Right == 0 {
					extract = true
				}
			}
		}
		for _, rootMap := range function.RootMaps {
			block := function.Blocks[rootMap.Block]
			if block.Instructions[rootMap.Instruction].Op != OpCall {
				continue
			}
			for _, root := range rootMap.Roots {
				if root.Kind == RootLocal && function.Locals[root.Index].Name == "value" {
					rootedBinding = true
				}
			}
		}
	}
	if !extract || !rootedBinding {
		t.Fatalf("payload match should extract its field and root the binding across a call; extract=%v rooted=%v", extract, rootedBinding)
	}
}

func TestLowerWholeEnumBindingInCatchAllArm(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
enum State { Ready, Waiting, Done }
fn code(state: State) -> i32 {
    match state {
        State.Ready => { return 1 },
        other => { let copy = other; return 2 },
    }
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("catch-all match lowering diagnostics: %+v", diagnostics)
	}
	foundCopy := false
	for _, function := range module.Functions {
		if function.Name != "code" {
			continue
		}
		for _, local := range function.Locals {
			if local.Name == "other" || local.Name == "copy" {
				foundCopy = true
			}
		}
	}
	if !foundCopy {
		t.Fatal("catch-all binding should copy the scrutinee into a local")
	}
}

func TestVerifyRejectsEnumTagOutsideDeclaredVariants(t *testing.T) {
	module := &Module{Enums: []Enum{{Name: "State", Variants: []string{"Ready"}}}, Functions: []Function{{
		Name: "bad", Result: "State", Blocks: []Block{{ID: 0,
			Instructions: []Instruction{{Dest: 0, Op: OpEnumConst, Type: "State", Slot: 1, Left: -1, Right: -1}},
			Terminator:   Terminator{Op: TermReturn, Value: 0},
		}},
	}}}
	if diagnostics := Verify(module); !hasDiagnostic(diagnostics, "VX-MV065") {
		t.Fatalf("out-of-range enum tag must be rejected, got %+v", diagnostics)
	}
}

func TestVerifyRejectsInvalidPayloadEnumLayouts(t *testing.T) {
	for name, enum := range map[string]Enum{
		"variant count":      {Name: "Choice", Variants: []string{"Empty", "Value"}, VariantFields: [][]Field{{}}},
		"by-value recursion": {Name: "Recursive", Variants: []string{"Next"}, VariantFields: [][]Field{{{Name: "value", Type: "Recursive"}}}},
	} {
		t.Run(name, func(t *testing.T) {
			diagnostics := Verify(&Module{Enums: []Enum{enum}})
			if len(diagnostics) == 0 {
				t.Fatalf("invalid enum metadata accepted: %+v", enum)
			}
		})
	}
}

func TestVerifyRejectsPayloadExtractionWithWrongFieldType(t *testing.T) {
	module := &Module{
		Enums: []Enum{{Name: "Choice", Variants: []string{"Value"}, VariantFields: [][]Field{{{Name: "value", Type: "ref i32"}}}}},
		Functions: []Function{{
			Name: "bad", Result: "bool", Params: []Param{{Name: "choice", Type: "Choice"}}, Locals: []Local{{Name: "choice", Type: "Choice"}},
			Blocks: []Block{{ID: 0, Instructions: []Instruction{
				{Dest: 0, Op: OpParameter, Type: "Choice", Slot: 0, Left: -1, Right: -1},
				{Dest: 1, Op: OpEnumPayload, Type: "bool", Left: 0, Right: 0, Slot: 0},
			}, Terminator: Terminator{Op: TermReturn, Value: 1}}},
		}},
	}
	if diagnostics := Verify(module); !hasDiagnostic(diagnostics, "VX-MV069") {
		t.Fatalf("payload field extraction with the wrong type must be rejected, got %+v", diagnostics)
	}
}

func TestLowerLoopBackedgesInsertPollingSafepoints(t *testing.T) {
	module, diagnostics := lowerSource(t, "module test\nfn while_loop(value: ref i32) -> i32 { var index: i32 = 0; while index < 2 { index += 1; } return *value; }\nfn forever() { loop { continue; } }\nfn range_loop() { for index in 0..2 { let copy = index; } }")
	if len(diagnostics) != 0 {
		t.Fatalf("lower diagnostics: %+v", diagnostics)
	}
	for _, function := range module.Functions {
		backedges := 0
		for _, block := range function.Blocks {
			if block.Terminator.Op != TermBranch || block.Terminator.Then > block.ID {
				continue
			}
			backedges++
			if len(block.Instructions) == 0 {
				t.Errorf("%s block %d has a loop backedge without a polling safepoint", function.Name, block.ID)
				continue
			}
			poll := block.Instructions[len(block.Instructions)-1]
			if poll.Op != OpPoll || !poll.Safepoint {
				t.Errorf("%s block %d backedge ends with %+v, want an OpPoll safepoint", function.Name, block.ID, poll)
			}
		}
		if backedges == 0 {
			t.Errorf("%s has no backedge to verify", function.Name)
		}
	}
	whileFunction := module.Functions[0]
	for _, rootMap := range whileFunction.RootMaps {
		if whileFunction.Blocks[rootMap.Block].Instructions[rootMap.Instruction].Op == OpPoll {
			foundRoot := false
			for _, root := range rootMap.Roots {
				if root.Kind == RootLocal && root.Index == 0 {
					foundRoot = true
				}
			}
			if !foundRoot {
				t.Fatal("reference used after the loop must stay rooted at its backedge poll")
			}
		}
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("loop poll MIR verification: %+v", diagnostics)
	}
}

func TestVerifyRejectsLoopBackedgeWithoutPoll(t *testing.T) {
	module := &Module{Functions: []Function{{Name: "spin", Result: "void", Blocks: []Block{{
		ID:         0,
		Terminator: Terminator{Op: TermBranch, Then: 0, Value: -1},
	}}}}}
	if diagnostics := Verify(module); !hasDiagnostic(diagnostics, "VX-MV064") {
		t.Fatalf("loop backedge without a poll must be rejected, got %+v", diagnostics)
	}
}

func TestVerifyRejectsPollWithUnexpectedOperands(t *testing.T) {
	function := Function{Name: "poll", Result: "void", Blocks: []Block{{
		ID:           0,
		Instructions: []Instruction{{Dest: -1, Op: OpPoll, Safepoint: true, Type: "void", Slot: 0}},
		Terminator:   Terminator{Op: TermReturn, Value: -1},
	}}}
	function.RootMaps = ComputeRootMaps(function, nil)
	module := &Module{Functions: []Function{function}}
	if diagnostics := Verify(module); !hasDiagnostic(diagnostics, "VX-MV064") {
		t.Fatalf("poll with an unexpected local slot must be rejected, got %+v", diagnostics)
	}
}

func TestLowerManagedReferencesPromoteTheirLocal(t *testing.T) {
	m, ds := lowerSource(t, "module test\nfn make() -> ref i32 { var value: i32 = 42; return &value }\nfn read(value: ref i32) -> i32 { return *value }\n")
	if len(ds) != 0 {
		t.Fatalf("lower diagnostics: %+v", ds)
	}
	if len(m.Functions) != 2 || len(m.Functions[0].Locals) != 1 || !m.Functions[0].Locals[0].Promoted {
		t.Fatalf("address-taken local was not promoted: %+v", m.Functions)
	}
	addresses, dereferences := 0, 0
	allocations := 0
	for _, function := range m.Functions {
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpAddress {
					addresses++
				}
				if instruction.Op == OpDeref {
					dereferences++
				}
				if instruction.Op == OpAllocate && instruction.Safepoint {
					allocations++
				}
			}
		}
	}
	if addresses != 1 || dereferences != 1 || allocations != 1 {
		t.Fatalf("reference ops = address %d, dereference %d, allocation safepoints %d", addresses, dereferences, allocations)
	}
}

func TestLowerReferenceLocalsRemainRootedAcrossCalls(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn collect() {}
fn read_after_call() -> i32 {
    var value: i32 = 42
    let reference = ref value
    collect()
    return *reference
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("reference safepoint lowering diagnostics: %+v", diagnostics)
	}
	function := module.Functions[1]
	ownerSlot, referenceSlot := -1, -1
	for slot, local := range function.Locals {
		switch local.Name {
		case "value":
			ownerSlot = slot
			if !local.Promoted {
				t.Fatal("addressed owner local was not promoted")
			}
		case "reference":
			referenceSlot = slot
		}
	}
	if ownerSlot < 0 || referenceSlot < 0 {
		t.Fatalf("reference locals missing: %+v", function.Locals)
	}
	for _, rootMap := range function.RootMaps {
		instruction := function.Blocks[rootMap.Block].Instructions[rootMap.Instruction]
		if instruction.Op != OpCall || instruction.Callee != "collect" {
			continue
		}
		rootedReference := false
		for _, root := range rootMap.Roots {
			rootedReference = rootedReference || root.Kind == RootLocal && root.Index == referenceSlot
		}
		if !rootedReference {
			t.Fatalf("live reference must be rooted across collect: %+v (owner slot %d)", rootMap.Roots, ownerSlot)
		}
		return
	}
	t.Fatal("collect safepoint root map not found")
}

func TestLowerIntegerRangeLoop(t *testing.T) {
	m, ds := lowerSource(t, "module test\nfn sum() -> i32 { var total: i32 = 0; for i in 0i32..=3i32 { total += i }; return total }")
	if len(ds) != 0 {
		t.Fatalf("range lowering diagnostics: %#v", ds)
	}
	if ds := Verify(m); len(ds) != 0 {
		t.Fatalf("range MIR verification: %#v", ds)
	}
}

func TestLowerIntegerRangeMatchConditions(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn choose(value: i32) -> i32 { return match value { 0..10 => 1, 10..=20 => 2, _ => 3 } }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("range match lowering diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("range match MIR verification: %+v", diagnostics)
	}
	operators := map[string]int{}
	for _, block := range module.Functions[0].Blocks {
		for _, instruction := range block.Instructions {
			if instruction.Op == OpBinary {
				operators[instruction.Text]++
			}
		}
	}
	if operators[">="] != 2 || operators["<"] != 1 || operators["<="] != 1 || operators["&&"] != 2 {
		t.Fatalf("range comparison operators = %#v, want two lower, one exclusive upper, one inclusive upper and two conjunctions", operators)
	}
}

func TestLowerArrayLiteralAndIndex(t *testing.T) {
	m, ds := lowerSource(t, "module test\nfn at(values: [2]i32, index: i32) -> i32 { return values[index] }\nfn make_values() -> [2]i32 { return [7, 9] }\nfn main() -> i32 { var values: [2]i32 = make_values(); values[0] = 8; values[1] += 2; return at(values, 1) }")
	if len(ds) != 0 {
		t.Fatalf("array lowering diagnostics: %#v", ds)
	}
	if ds := Verify(m); len(ds) != 0 {
		t.Fatalf("array MIR verification: %#v", ds)
	}
	stores := 0
	for _, block := range m.Functions[2].Blocks {
		for _, in := range block.Instructions {
			if in.Op == OpIndexStore {
				stores++
			}
		}
	}
	if stores != 2 {
		t.Fatalf("expected two indexed stores, found %d", stores)
	}
}

func TestVerifyRejectsMismatchedStructFieldStore(t *testing.T) {
	m := &Module{
		Structs: []Struct{{Name: "Point", Fields: []Field{{Name: "x", Type: "i32"}}}},
		Functions: []Function{{Name: "bad", Result: "void", Locals: []Local{{Name: "point", Type: "Point", Mutable: true}}, Blocks: []Block{{
			ID: 0,
			Instructions: []Instruction{
				{Dest: 0, Op: OpConst, Type: "i32", Text: "1"},
				{Dest: 1, Op: OpConst, Type: "bool", Text: "true"},
				{Dest: 2, Op: OpStruct, Type: "Point", Args: []int{0}},
				{Dest: -1, Op: OpFieldStore, Type: "Point", Slot: 0, Fields: []int{0}, Left: 2, Right: 1},
			},
			Terminator: Terminator{Op: TermReturn, Value: -1},
		}}}},
	}
	diagnostics := Verify(m)
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-MV058" {
			return
		}
	}
	t.Fatalf("expected field-store type diagnostic, got %+v", diagnostics)
}

func TestLowerParameterInitializesLocalSlot(t *testing.T) {
	m, ds := lowerSource(t, "module test\nfn identity(value: int) -> int { return value; }")
	if len(ds) != 0 {
		t.Fatalf("lower diagnostics: %#v", ds)
	}
	var argValue int = -1
	var storedArg, loadedSlot bool
	for _, b := range m.Functions[0].Blocks {
		for _, in := range b.Instructions {
			if in.Op == OpParameter && in.Slot == 0 {
				argValue = in.Dest
			}
			if in.Op == OpStore && in.Slot == 0 && in.Left == argValue {
				storedArg = true
			}
			if in.Op == OpLoad && in.Slot == 0 {
				loadedSlot = true
			}
		}
	}
	if argValue < 0 || !storedArg || !loadedSlot {
		t.Fatalf("parameter was not stored then read from its local slot: %#v", m.Functions[0])
	}
}

func TestLowerIfBranchesBothReturn(t *testing.T) {
	m, ds := lowerSource(t, "module test\nfn choose(flag: bool) -> int { if flag { return 1; } else { return 2; } }")
	if len(ds) != 0 {
		t.Fatalf("lower diagnostics: %#v", ds)
	}
	f := m.Functions[0]
	if len(f.Blocks) != 4 || f.Blocks[3].Terminator.Op != TermUnreachable {
		t.Fatalf("expected a terminated unreachable join block: %#v", f.Blocks)
	}
	if ds := Verify(m); len(ds) != 0 {
		t.Fatalf("verify: %#v", ds)
	}
}

func TestVerifyRejectsMalformedMIR(t *testing.T) {
	m := &Module{Functions: []Function{{Name: "bad", Result: "int", Locals: []Local{{Name: "x", Type: "int"}}, Blocks: []Block{{ID: 0, Instructions: []Instruction{{Dest: 1, Op: OpStore, Type: "int", Slot: 4, Left: 99}}, Terminator: Terminator{Op: TermBranch, Then: 8, Value: -1}}}}}}
	if ds := Verify(m); len(ds) < 3 {
		t.Fatalf("expected slot, operand, and target errors; got %#v", ds)
	}
}

func TestVerifyRequiresExplicitCallSafepoints(t *testing.T) {
	module := &Module{Functions: []Function{
		{Name: "callee", Result: "void", Blocks: []Block{{ID: 0, Terminator: Terminator{Op: TermReturn, Value: -1}}}},
		{Name: "caller", Result: "void", Blocks: []Block{{
			ID:           0,
			Instructions: []Instruction{{Dest: -1, Op: OpCall, Type: "void", Callee: "callee", Left: -1}},
			Terminator:   Terminator{Op: TermReturn, Value: -1},
		}}},
	}}
	if diagnostics := Verify(module); !hasDiagnostic(diagnostics, "VX-MV060") {
		t.Fatalf("unmarked call should be rejected as a missing safepoint: %+v", diagnostics)
	}
	module.Functions[1].Blocks[0].Instructions[0].Safepoint = true
	if diagnostics := Verify(module); hasDiagnostic(diagnostics, "VX-MV060") {
		t.Fatalf("marked call should pass safepoint verification: %+v", diagnostics)
	}
	module.Functions[1].Blocks[0].Instructions[0].Op = OpConst
	module.Functions[1].Blocks[0].Instructions[0].Dest = 0
	module.Functions[1].Blocks[0].Instructions[0].Type = "i32"
	if diagnostics := Verify(module); !hasDiagnostic(diagnostics, "VX-MV060") {
		t.Fatal("non-call instruction with safepoint metadata should be rejected")
	}
}

func TestSafepointRootMapCoversLiveLocalAndCallArgument(t *testing.T) {
	function := Function{
		Name: "use", Result: "void",
		Params: []Param{{Name: "value", Type: "ref i32"}},
		Locals: []Local{{Name: "value", Type: "ref i32"}},
		Blocks: []Block{{ID: 0, Instructions: []Instruction{
			{Dest: 0, Op: OpParameter, Type: "ref i32", Slot: 0},
			{Dest: -1, Op: OpStore, Type: "ref i32", Slot: 0, Left: 0},
			{Dest: 1, Op: OpLoad, Type: "ref i32", Slot: 0},
			{Dest: -1, Op: OpCall, Safepoint: true, Type: "void", Callee: "sink", Left: -1, Args: []int{1}},
			{Dest: 2, Op: OpLoad, Type: "ref i32", Slot: 0},
		}, Terminator: Terminator{Op: TermReturn, Value: -1}}},
	}
	function.RootMaps = ComputeRootMaps(function, nil)
	if len(function.RootMaps) != 1 || len(function.RootMaps[0].Roots) != 2 {
		t.Fatalf("root map = %+v, want the live local and safepoint call argument", function.RootMaps)
	}
	want := []RootLocation{{Kind: RootLocal, Index: 0}, {Kind: RootValue, Index: 1}}
	for index, root := range want {
		got := function.RootMaps[0].Roots[index]
		if got.Kind != root.Kind || got.Index != root.Index || len(got.Path) != 0 {
			t.Fatalf("root[%d] = %+v, want %+v", index, got, root)
		}
	}
	if diagnostics := ValidateRootMaps(function, nil); len(diagnostics) != 0 {
		t.Fatalf("generated root map should validate: %+v", diagnostics)
	}
	sink := Function{
		Name: "sink", Result: "void",
		Params: []Param{{Name: "value", Type: "ref i32"}},
		Locals: []Local{{Name: "value", Type: "ref i32"}},
		Blocks: []Block{{ID: 0, Instructions: []Instruction{
			{Dest: 0, Op: OpParameter, Type: "ref i32", Slot: 0},
			{Dest: -1, Op: OpStore, Type: "ref i32", Slot: 0, Left: 0},
		}, Terminator: Terminator{Op: TermReturn, Value: -1}}},
	}
	module := &Module{Functions: []Function{sink, function}}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("verified root map should pass MIR verification: %+v", diagnostics)
	}
	function.RootMaps[0].Roots = function.RootMaps[0].Roots[:1]
	module.Functions[1].RootMaps = function.RootMaps
	if diagnostics := Verify(module); !hasDiagnostic(diagnostics, "VX-MV063") {
		t.Fatalf("missing root must fail map validation: %+v", diagnostics)
	}
}

func TestManagedPointerPathsAndRootMapForNestedArray(t *testing.T) {
	structs := map[string]Struct{"Outer": {
		Name: "Outer", Fields: []Field{{Name: "children", Type: "[2]ref i32"}},
	}}
	paths, valid := ManagedPointerPaths("Outer", structs)
	wantPaths := [][]int{{0, 0, 0}, {0, 0, 1}}
	if !valid || len(paths) != len(wantPaths) {
		t.Fatalf("pointer paths = %v, valid = %v; want %v", paths, valid, wantPaths)
	}
	for index := range paths {
		if !equalInts(paths[index], wantPaths[index]) {
			t.Fatalf("pointer path[%d] = %v, want %v", index, paths[index], wantPaths[index])
		}
	}
	function := Function{
		Name: "inspect", Result: "void",
		Params: []Param{{Name: "outer", Type: "Outer"}},
		Locals: []Local{{Name: "outer", Type: "Outer"}},
		Blocks: []Block{{ID: 0, Instructions: []Instruction{
			{Dest: 0, Op: OpParameter, Type: "Outer", Slot: 0},
			{Dest: -1, Op: OpStore, Type: "Outer", Slot: 0, Left: 0},
			{Dest: -1, Op: OpCall, Safepoint: true, Type: "void", Callee: "sink", Left: -1},
			{Dest: 1, Op: OpLoad, Type: "Outer", Slot: 0},
		}, Terminator: Terminator{Op: TermReturn, Value: -1}}},
	}
	function.RootMaps = ComputeRootMaps(function, structs)
	if len(function.RootMaps) != 1 || len(function.RootMaps[0].Roots) != 2 {
		t.Fatalf("nested aggregate root map = %+v, want two pointer leaves", function.RootMaps)
	}
	for index, root := range function.RootMaps[0].Roots {
		if root.Kind != RootLocal || root.Index != 0 || !equalInts(root.Path, wantPaths[index]) {
			t.Fatalf("nested root[%d] = %+v, want local 0 path %v", index, root, wantPaths[index])
		}
	}
}

func TestManagedPointerPathsAndRootMapForNestedTuple(t *testing.T) {
	typ := "(i32, (str, ref i32))"
	paths, valid := ManagedPointerPaths(typ, nil)
	want := [][]int{{0, 1, 0, 0}, {0, 1, 1}}
	if !valid || len(paths) != len(want) {
		t.Fatalf("tuple paths=%v valid=%v", paths, valid)
	}
	for i := range want {
		if !equalPath(paths[i], want[i]) {
			t.Fatalf("tuple path %d=%v want %v", i, paths[i], want[i])
		}
	}
	function := Function{Name: "tuple_roots", Result: "void", Locals: []Local{{Name: "tuple", Type: typ}}, Blocks: []Block{{ID: 0, Instructions: []Instruction{{Dest: -1, Op: OpCall, Safepoint: true, Type: "void"}, {Dest: 0, Op: OpLoad, Type: typ, Slot: 0}}, Terminator: Terminator{Op: TermReturn, Value: -1}}}}
	function.RootMaps = ComputeRootMaps(function, nil)
	if len(function.RootMaps) != 1 || len(function.RootMaps[0].Roots) != 2 {
		t.Fatalf("tuple roots=%+v", function.RootMaps)
	}
	if diagnostics := ValidateRootMaps(function, nil); len(diagnostics) != 0 {
		t.Fatalf("tuple roots rejected: %+v", diagnostics)
	}
}

func TestManagedPointerPathsAndRootMapsForPayloadEnum(t *testing.T) {
	enums := map[string]Enum{
		"Choice": {
			Name:     "Choice",
			Variants: []string{"Number", "Handle"},
			VariantFields: [][]Field{
				{{Name: "value", Type: "i32"}},
				{{Name: "value", Type: "ref i32"}},
			},
		},
	}
	paths, valid := ManagedPointerPathsWithEnums("Choice", nil, enums)
	if !valid || len(paths) != 1 || !equalPath(paths[0], []int{0, 2, 0}) {
		t.Fatalf("Choice pointer paths = %v, valid=%v; want [[0 2 0]]", paths, valid)
	}
	structs := map[string]Struct{"Envelope": {Name: "Envelope", Fields: []Field{{Name: "choice", Type: "Choice"}}}}
	paths, valid = ManagedPointerPathsWithEnums("Envelope", structs, enums)
	if !valid || len(paths) != 1 || !equalPath(paths[0], []int{0, 0, 2, 0}) {
		t.Fatalf("Envelope pointer paths = %v, valid=%v; want [[0 0 2 0]]", paths, valid)
	}
	function := Function{
		Name:   "root_enum",
		Result: "void",
		Locals: []Local{{Name: "choice", Type: "Choice"}},
		Blocks: []Block{{ID: 0, Instructions: []Instruction{
			{Dest: -1, Op: OpCall, Safepoint: true, Type: "void"},
			{Dest: 0, Op: OpLoad, Type: "Choice", Slot: 0},
		}, Terminator: Terminator{Op: TermReturn, Value: -1}}},
	}
	function.RootMaps = ComputeRootMaps(function, nil, enums)
	if len(function.RootMaps) != 1 || len(function.RootMaps[0].Roots) != 1 ||
		function.RootMaps[0].Roots[0].Kind != RootLocal ||
		!equalPath(function.RootMaps[0].Roots[0].Path, []int{0, 2, 0}) {
		t.Fatalf("payload enum root maps = %+v", function.RootMaps)
	}
	if diagnostics := ValidateRootMaps(function, nil, enums); len(diagnostics) != 0 {
		t.Fatalf("valid payload enum root map rejected: %+v", diagnostics)
	}
}

func equalPath(left, right []int) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func equalInts(left, right []int) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func hasDiagnostic(diagnostics []Diagnostic, code string) bool {
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == code {
			return true
		}
	}
	return false
}

func TestVerifyRejectsNondominatingValueAndTypeMismatches(t *testing.T) {
	m := &Module{Functions: []Function{{Name: "bad", Result: "bool", Locals: []Local{{Name: "x", Type: "int"}}, Blocks: []Block{
		{ID: 0, Terminator: Terminator{Op: TermCondBranch, Value: 0, Then: 1, Else: 2}},
		{ID: 1, Instructions: []Instruction{{Dest: 1, Op: OpUnary, Type: "bool", Left: 2, Text: "!"}}, Terminator: Terminator{Op: TermReturn, Value: 1}},
		{ID: 2, Instructions: []Instruction{{Dest: 0, Op: OpConst, Type: "int", Text: "1"}, {Dest: 2, Op: OpConst, Type: "int", Text: "2"}}, Terminator: Terminator{Op: TermReturn, Value: 2}},
	}}}}
	ds := Verify(m)
	if len(ds) < 3 {
		t.Fatalf("expected dominance, condition type, and return type errors; got %#v", ds)
	}
}

func TestLowerShortCircuitAndIOPrintln(t *testing.T) {
	m, ds := lowerSource(t, "module test\nimport \"std/io\"\nfn yes() -> bool { return true }\nfn main() { let ok: bool = false && yes(); io.println(\"done\"); }")
	if len(ds) != 0 {
		t.Fatalf("lower diagnostics: %#v", ds)
	}
	var condBranches, printlnCalls int
	for _, f := range m.Functions {
		for _, b := range f.Blocks {
			if b.Terminator.Op == TermCondBranch {
				condBranches++
			}
			for _, in := range b.Instructions {
				if in.Op == OpCall && in.Callee == "io.println" {
					if !in.Safepoint {
						t.Fatal("lowered call must carry safepoint metadata")
					}
					printlnCalls++
				}
			}
		}
	}
	if condBranches == 0 {
		t.Fatal("short-circuit expression did not create a conditional branch")
	}
	if printlnCalls != 1 {
		t.Fatalf("expected one io.println call, got %d", printlnCalls)
	}
}

func TestLowerBooleanAndIntegerLiteralMatches(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn boolean(value: bool) -> i32 {
    return match value { true => 1, false => 0 }
}
fn integer(value: i32) -> i32 {
    return match value { -1 => 1, 42 => 2, _ => 0 }
}
fn floating(value: f64) -> i32 {
    return match value { -1.5f64 => 1, _ => 0 }
}
fn character(value: char) -> i32 {
    return match value { 'x' => 1, _ => 0 }
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("literal match lowering diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("literal match verifier diagnostics: %+v", diagnostics)
	}
}

func TestLowerStructBindingPatternsThroughFieldReads(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
struct Point { x: i32, label: str }
fn expression(point: Point) -> str {
    return match point { Point { label: label, x: _ } => label }
}
fn statement(point: Point) -> i32 {
    match point { Point { x: x, label: _ } => { return x } }
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("struct pattern lowering diagnostics: %+v", diagnostics)
	}
	for _, function := range module.Functions {
		if diagnostics := Verify(&Module{Structs: module.Structs, Enums: module.Enums, Functions: []Function{function}}); len(diagnostics) != 0 {
			t.Fatalf("%s MIR verification failed: %+v", function.Name, diagnostics)
		}
		fields := make(map[int]bool)
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpField {
					fields[instruction.Slot] = true
				}
			}
		}
		if len(fields) != 1 {
			t.Fatalf("%s field binding lowered to unexpected reads: %v", function.Name, fields)
		}
	}
}

func TestLowerIrrefutableLocalStructBindingsThroughHIR(t *testing.T) {
	text := `module test
struct Inner { code: i32, enabled: bool, coordinates: (i32, bool) }
struct Record { inner: Inner, label: str }
fn read(record: Record) -> i32 {
    let Record { label: _, inner: Inner { code: code, enabled: _, coordinates: (extra, _) } } = record
    return code + extra
}
fn update(record: Record) -> i32 {
    var Record { label: _, inner: Inner { code: code, enabled: _, coordinates: (extra, _) } } = record
    code += 1
    return code + extra
}
`
	file := source.New("struct-binding.vx", []byte(text))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 0 {
		t.Fatalf("struct binding lex diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("struct binding parse diagnostics: %+v", parseDiagnostics)
	}
	typed, semaDiagnostics := sema.Check(program)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("struct binding semantic diagnostics: %+v", semaDiagnostics)
	}
	for _, declaration := range program.Declarations {
		function, ok := declaration.(*parser.Function)
		if !ok || function.Name == "" {
			continue
		}
		converted, ok := buildHIRStmt(function.Body.Statements[0], typed)
		if !ok {
			t.Fatalf("%s local struct binding was not represented in HIR", function.Name)
		}
		binding := converted.(*hir.LetStmt)
		if binding.Pattern == nil || !binding.Pattern.Struct || len(binding.Pattern.Fields) != 2 {
			t.Fatalf("%s local binding HIR lost struct field paths: %#v", function.Name, binding.Pattern)
		}
	}
	module, diagnostics := Lower(program, typed)
	if len(diagnostics) != 0 {
		t.Fatalf("local struct binding lowering diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("local struct binding MIR verification diagnostics: %+v", diagnostics)
	}
	for _, function := range module.Functions {
		if function.Name != "read" && function.Name != "update" {
			continue
		}
		if function.Name == "update" {
			foundMutableBindings := map[string]bool{}
			for _, local := range function.Locals {
				if (local.Name == "code" || local.Name == "extra") && local.Mutable {
					foundMutableBindings[local.Name] = true
				}
			}
			if !foundMutableBindings["code"] || !foundMutableBindings["extra"] {
				t.Fatalf("var struct binding did not make all extracted locals mutable: %v", foundMutableBindings)
			}
		}
		reads := 0
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpField {
					reads++
				}
			}
		}
		if reads != 4 {
			t.Fatalf("%s emitted %d field reads for nested struct/tuple pattern, want 4", function.Name, reads)
		}
	}
}

func TestStructBindingsExampleLowers(t *testing.T) {
	text, err := os.ReadFile("../../examples/struct_bindings.vx")
	if err != nil {
		t.Fatalf("read struct binding example: %v", err)
	}
	module, diagnostics := lowerSource(t, string(text))
	if len(diagnostics) != 0 {
		t.Fatalf("struct binding example lowering diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("struct binding example MIR verification diagnostics: %+v", diagnostics)
	}
}

func TestLowerNestedStructPatternsThroughNestedFieldReads(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
struct Inner { value: i32, flag: bool }
struct Outer { inner: Inner, label: str }
fn expression(item: Outer) -> i32 {
    return match item { Outer { inner: Inner { value: value, flag: _ }, label: _ } => value }
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("nested struct pattern lowering diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("nested struct pattern MIR verification diagnostics: %+v", diagnostics)
	}
	fieldReads := 0
	for _, function := range module.Functions {
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpField {
					fieldReads++
				}
			}
		}
	}
	if fieldReads != 2 {
		t.Fatalf("nested pattern emitted %d field reads, want 2", fieldReads)
	}
}

func TestLowerBindingOrPatternsAcrossPayloadVariants(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
enum Number { Whole(i32), Count(i32), Empty }
fn expression(value: Number) -> i32 {
    return match value {
        Number.Whole(number) | Number.Count(number) => number,
        Number.Empty => 0,
    }
}
fn statement(value: Number) -> i32 {
    match value {
        Number.Whole(number) | Number.Count(number) => { return number },
        Number.Empty => { return 0 },
    }
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("binding or-pattern lowering diagnostics: %+v", diagnostics)
	}
	for _, function := range module.Functions {
		if diagnostics := Verify(&Module{Enums: module.Enums, Functions: []Function{function}}); len(diagnostics) != 0 {
			t.Fatalf("%s MIR verification failed: %+v", function.Name, diagnostics)
		}
	}
	for _, function := range module.Functions {
		extractions := 0
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpEnumPayload && instruction.Type == "i32" {
					extractions++
				}
			}
		}
		if extractions < 2 {
			t.Fatalf("%s must extract payloads for both alternatives, got %d", function.Name, extractions)
		}
	}
}

func TestLowerOrPatternsAsEquivalentMatchAlternatives(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
enum State { Ready, Done, Other }
fn code(value: State) -> i32 {
    return match value { State.Ready | State.Done => 1, State.Other => 0 }
}

fn boolean(value: bool) -> i32 { return match value { true | false => 1 } }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("or-pattern lowering diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("or-pattern verifier diagnostics: %+v", diagnostics)
	}
}

func TestVerifyRejectsUnknownFunctionReference(t *testing.T) {
	module := &Module{Functions: []Function{{Name: "main", Result: "void", Blocks: []Block{{
		ID:           0,
		Instructions: []Instruction{{Dest: 0, Op: OpFunctionRef, Type: "fn()->void", Text: "missing", Left: -1, Right: -1, Slot: -1}},
		Terminator:   Terminator{Op: TermReturn, Value: -1},
	}}}}}
	diagnostics := Verify(module)
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-MV013" {
			return
		}
	}
	t.Fatalf("expected unknown function reference diagnostic, got %+v", diagnostics)
}

func TestLowerDeferCapturesArgumentsAndRunsInLIFOOrder(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn record(value: i32) {}
fn explicit_return() { var value: i32 = 1; defer record(value); value = 2; defer record(value); return; }
fn fallthrough() { defer record(3); }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("defer lowering diagnostics: %+v", diagnostics)
	}
	var explicit, implicit Function
	for _, function := range module.Functions {
		switch function.Name {
		case "explicit_return":
			explicit = function
		case "fallthrough":
			implicit = function
		}
	}
	if len(explicit.Blocks) == 0 {
		t.Fatal("explicit-return function was not lowered")
	}
	var pushes []Instruction
	runs := 0
	for _, block := range explicit.Blocks {
		for _, instruction := range block.Instructions {
			if instruction.Op == OpDeferPush {
				pushes = append(pushes, instruction)
			}
			if instruction.Op == OpDeferRun {
				runs++
			}
		}
	}
	if len(pushes) != 2 || runs != 1 {
		t.Fatalf("defer registration/drain counts = %d/%d, want two/one", len(pushes), runs)
	}
	if pushes[0].Args[0] == pushes[1].Args[0] || pushes[0].Slot != 0 || pushes[1].Slot != 1 {
		t.Fatalf("each registration must capture distinct values and identify its call site: %+v", pushes)
	}
	fallthroughPushes, fallthroughRuns := 0, 0
	for _, block := range implicit.Blocks {
		for _, instruction := range block.Instructions {
			if instruction.Op == OpDeferPush {
				fallthroughPushes++
			}
			if instruction.Op == OpDeferRun {
				fallthroughRuns++
			}
		}
	}
	if fallthroughPushes != 1 || fallthroughRuns != 1 {
		t.Fatalf("void fallthrough should register and drain its deferred call once, got %d/%d", fallthroughPushes, fallthroughRuns)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("deferred MIR verification diagnostics: %+v", diagnostics)
	}
}

func TestLowerDeferRunsOnErrorPropagation(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn record(value: i32) {}
fn process(value: Result<i32, str>) -> Result<i32, str> {
    defer record(1)
    return Ok(value?)
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("defer propagation lowering diagnostics: %+v", diagnostics)
	}
	var process *Function
	for index := range module.Functions {
		if module.Functions[index].Name == "process" {
			process = &module.Functions[index]
		}
	}
	if process == nil {
		t.Fatal("process function was not lowered")
	}
	pushes, runs := 0, 0
	for _, block := range process.Blocks {
		for _, instruction := range block.Instructions {
			if instruction.Op == OpDeferPush {
				pushes++
			}
			if instruction.Op == OpDeferRun {
				runs++
			}
		}
	}
	if pushes != 1 || runs != 2 {
		t.Fatalf("defer should register once and drain on both propagation failure and normal return, got %d pushes/%d drains", pushes, runs)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("defer propagation MIR verification diagnostics: %+v", diagnostics)
	}
}

func TestDeferredManagedArgumentsRemainRootedAcrossCalls(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn consume(value: str) {}
fn intervening() {}
fn use(value: str) { defer consume(value); intervening(); return; }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("managed defer lowering diagnostics: %+v", diagnostics)
	}
	var function *Function
	for index := range module.Functions {
		if module.Functions[index].Name == "use" {
			function = &module.Functions[index]
		}
	}
	if function == nil {
		t.Fatal("use function was not lowered")
	}
	foundRootedCapture := false
	for _, rootMap := range function.RootMaps {
		block := function.Blocks[rootMap.Block]
		instruction := block.Instructions[rootMap.Instruction]
		if instruction.Op != OpDeferPush {
			continue
		}
		for _, root := range rootMap.Roots {
			if root.Kind == RootValue && len(instruction.Args) == 1 && root.Index == instruction.Args[0] && len(root.Path) > 0 {
				foundRootedCapture = true
			}
		}
	}
	if !foundRootedCapture {
		t.Fatal("managed deferred argument is not rooted while its payload is allocated")
	}
}

func TestReturnValueRemainsRootedWhileDeferredCallbacksRun(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn consume(value: str) {}
fn pass(value: str) -> str { defer consume(value); return value; }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("deferred return root diagnostics: %+v", diagnostics)
	}
	var function *Function
	for index := range module.Functions {
		if module.Functions[index].Name == "pass" {
			function = &module.Functions[index]
		}
	}
	if function == nil {
		t.Fatal("pass function was not lowered")
	}
	for _, block := range function.Blocks {
		if block.Terminator.Op != TermReturn || block.Terminator.Value < 0 {
			continue
		}
		for index, instruction := range block.Instructions {
			if instruction.Op != OpDeferRun {
				continue
			}
			for _, rootMap := range function.RootMaps {
				if rootMap.Block != block.ID || rootMap.Instruction != index {
					continue
				}
				for _, root := range rootMap.Roots {
					if root.Kind == RootValue && root.Index == block.Terminator.Value && len(root.Path) > 0 {
						return
					}
				}
			}
		}
	}
	t.Fatal("return value is not rooted across the deferred callback drain")
}

func TestLowerDeferCapturesFunctionPointerCallee(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn run(callback: fn(i32) -> void, value: i32) { defer callback(value); return; }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("indirect defer lowering diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("indirect defer MIR verification diagnostics: %+v", diagnostics)
	}
	for _, function := range module.Functions {
		if function.Name != "run" {
			continue
		}
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpDeferPush && instruction.Callee == "" && instruction.Left >= 0 {
					return
				}
			}
		}
	}
	t.Fatal("deferred local function pointer was not lowered as an indirect call")
}

func TestLowerLoopDeferRegistersInsideLoopAndDrainsOnExit(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn record(value: int) {}
fn run(limit: int) {
    var index = 0
    while index < limit {
        defer record(index)
        index += 1
        if index == 3 { break; }
        continue
    }
}`)
	if len(diagnostics) != 0 {
		t.Fatalf("loop defer lowering diagnostics: %+v", diagnostics)
	}
	var run *Function
	for index := range module.Functions {
		if module.Functions[index].Name == "run" {
			run = &module.Functions[index]
		}
	}
	if run == nil || len(run.DeferSites) != 1 {
		t.Fatalf("loop defer site was not registered in MIR: %+v", run)
	}
	pushes, drains := 0, 0
	for _, block := range run.Blocks {
		for _, instruction := range block.Instructions {
			if instruction.Op == OpDeferPush {
				pushes++
				if instruction.Slot != 0 || len(instruction.Args) != 1 {
					t.Fatalf("loop defer push has the wrong captured site: %+v", instruction)
				}
			}
			if instruction.Op == OpDeferRun {
				drains++
			}
		}
	}
	if pushes != 1 || drains != 1 {
		t.Fatalf("loop body must contain one dynamic push site and function exit one drain, got %d/%d", pushes, drains)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("loop defer MIR verification diagnostics: %+v", diagnostics)
	}
}

func TestLowerGenericInherentMethodSpecialization(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
struct Holder { value: i32 }
impl Holder { fn identity<T>(self: ref Holder, value: T) -> T { return value } }
fn run() -> i32 { let holder = Holder { value: 0 }; return holder.identity(41) }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("generic method lowering diagnostics: %+v", diagnostics)
	}
	specialized := ""
	for _, function := range module.Functions {
		if strings.Contains(function.Name, "__vex_method_6_Holder_8_identity$g$") {
			specialized = function.Name
		}
	}
	if specialized == "" {
		t.Fatalf("generic method specialization was not emitted: %+v", module.Functions)
	}
	foundCall := false
	for _, function := range module.Functions {
		if function.Name != "run" {
			continue
		}
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				foundCall = foundCall || instruction.Op == OpCall && instruction.Callee == specialized
			}
		}
	}
	if !foundCall {
		t.Fatalf("run did not call specialized method %q", specialized)
	}
}

func TestNeverCallTerminatesItsMIRBlock(t *testing.T) {
	module, diagnostics := lowerSource(t, `module test
fn stop() -> never { loop {} }
fn run() { stop() }
fn divergingReturn() -> i32 { return stop() }
fn divergingInitializer() -> i32 { let value: i32 = stop() }
fn take(value: i32) -> i32 { return value }
fn divergingArgument() -> i32 { return take(stop()) }
fn divergingBinary() -> i32 { return stop() + 1 }
fn choose(flag: bool) -> i32 { return if flag { stop() } else { 3 } }
fn chooseMatch(flag: bool) -> i32 { return match flag { true => stop(), false => 4 } }
fn divergingArray() -> [2]i32 { return [stop(), 5] }
struct Box { value: i32 }
enum Choice { Empty, Data(i32) }
fn divergingStruct() -> Box { return Box { value: stop() } }
fn divergingEnum() -> Choice { return Choice.Data(stop()) }
fn divergingCallCallee() -> i32 { return stop()() }
fn divergingCondition() -> i32 { if stop() { return 1 } else { return 2 } }
fn divergingMatchScrutinee() -> i32 { return match stop() { true => 1, false => 2 } }
fn divergingLoopCondition() -> i32 { while stop() {} }
fn divergingRangeBound() -> i32 { for item in 0..stop() {} }
fn divergingIterable() -> i32 { for item in stop() {} }
fn shortCircuitNever() -> bool { return false && stop() }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("never call lowering diagnostics: %+v", diagnostics)
	}
	if diagnostics := Verify(module); len(diagnostics) != 0 {
		t.Fatalf("never call MIR verification diagnostics: %+v", diagnostics)
	}
	for _, function := range module.Functions {
		if function.Name != "run" {
			continue
		}
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == OpCall && instruction.Callee == "stop" {
					if instruction.Type != "never" || instruction.Dest != -1 {
						t.Fatalf("never call unexpectedly defines a value: %+v", instruction)
					}
					if block.Terminator.Op != TermUnreachable {
						t.Fatalf("never call block does not end in unreachable: %+v", block.Terminator)
					}
					return
				}
			}
		}
		t.Fatal("never call was not lowered")
	}
	t.Fatal("run function is missing")
}
