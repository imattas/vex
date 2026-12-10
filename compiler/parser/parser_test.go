package parser

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"vex/compiler/lexer"
	"vex/compiler/source"
)

func FuzzParseArbitraryBytes(f *testing.F) {
	for _, seed := range []string{
		"module main\nfn main() {}",
		"module m\nfn f(x: i32) -> i32 { if x > 0 { return x } else { return 0 } }",
		"module broken\nfn (",
		"module main\nfn f() { loop { break } }",
		"module main\nfn f() { for i in 0..=3 { continue } }",
		"/* incomplete comment",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, input []byte) {
		if len(input) > 64*1024 {
			t.Skip()
		}
		tokens, _ := lexer.Lex(source.New("fuzz.vx", input))
		_, _ = Parse(tokens)
	})
}

func parse(t *testing.T, text string) (*Program, []Diagnostic) {
	t.Helper()
	tokens, lexErrors := lexer.Lex(source.New("test.vx", []byte(text)))
	if len(lexErrors) != 0 {
		t.Fatalf("lexer errors: %+v", lexErrors)
	}
	return Parse(tokens)
}

func TestParsesForInIterableAndRangeLoops(t *testing.T) {
	program, diagnostics := parse(t, `module main
fn f(values: [2]i32) { for value in values { let copy = value }; for i in 0..2 { let copy = i }; for j in 0..=2 { let copy = j } }`)
	if len(diagnostics) != 0 {
		t.Fatalf("for-in parse diagnostics: %+v", diagnostics)
	}
	fn := program.Declarations[0].(*Function)
	if _, ok := fn.Body.Statements[0].(*ForEachStmt); !ok {
		t.Fatalf("first loop node = %T, want ForEachStmt", fn.Body.Statements[0])
	}
	if _, ok := fn.Body.Statements[1].(*ForRangeStmt); !ok {
		t.Fatalf("second loop node = %T, want ForRangeStmt", fn.Body.Statements[1])
	}
	inclusive, ok := fn.Body.Statements[2].(*ForRangeStmt)
	if !ok || !inclusive.Inclusive {
		t.Fatalf("inclusive loop node = %#v, want ForRangeStmt with Inclusive=true", fn.Body.Statements[2])
	}
}

func TestParsesIntegerRangeMatchPatterns(t *testing.T) {
	program, diagnostics := parse(t, `module main
fn classify(value: i32) -> i32 { return match value { 0..10 => 1, 10..=20 => 2, _ => 3 } }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("range pattern parse diagnostics: %+v", diagnostics)
	}
	match := program.Declarations[0].(*Function).Body.Statements[0].(*ReturnStmt).Value.(*MatchExpr)
	first, ok := match.Arms[0].Pattern.(*RangePattern)
	if !ok || first.Inclusive || first.Start == nil || first.End == nil {
		t.Fatalf("exclusive range pattern = %#v", match.Arms[0].Pattern)
	}
	second, ok := match.Arms[1].Pattern.(*RangePattern)
	if !ok || !second.Inclusive {
		t.Fatalf("inclusive range pattern = %#v", match.Arms[1].Pattern)
	}
}

func TestRangePatternMissingUpperBoundHasDiagnostic(t *testing.T) {
	program, diagnostics := parse(t, `module main
fn classify(value: i32) -> i32 { return match value { 0.. => 1, _ => 2 } }
`)
	if len(program.Declarations) == 0 || len(diagnostics) == 0 || diagnostics[0].Code != "VX-P025" {
		t.Fatalf("program=%#v diagnostics=%+v, want VX-P025", program, diagnostics)
	}
}

func TestParserRecoversAcrossDiagnosedBareCRLines(t *testing.T) {
	file := source.New("bare-cr.vx", []byte("module main\rfn first() {}\rfn second() {}"))
	tokens, lexDiagnostics := lexer.Lex(file)
	if len(lexDiagnostics) != 2 || lexDiagnostics[0].Code != "VX-L012" || lexDiagnostics[1].Code != "VX-L012" {
		t.Fatalf("bare-CR lexer diagnostics = %+v, want two VX-L012 errors", lexDiagnostics)
	}
	program, parseDiagnostics := Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("parser failed to recover at bare-CR boundaries: %+v", parseDiagnostics)
	}
	if len(program.Declarations) != 2 {
		t.Fatalf("recovered declarations = %d, want 2", len(program.Declarations))
	}
}

func TestRangeLoopRequiresEndExpressionAndRecovers(t *testing.T) {
	for _, operator := range []string{"..", "..="} {
		program, diagnostics := parse(t, "module main\nfn f() { for i in 0"+operator+" { let inside = 1 }; let after = 2 }\n")
		if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P021" || diagnostics[0].Message != "range loop requires an end expression after '..'" {
			t.Fatalf("missing end for %s diagnostics = %+v, want one VX-P021", operator, diagnostics)
		}
		function := program.Declarations[0].(*Function)
		loop, ok := function.Body.Statements[0].(*ForRangeStmt)
		if !ok || loop.End != nil || len(loop.Body.Statements) != 1 {
			t.Fatalf("malformed %s range did not recover at body: %#v", operator, function.Body.Statements[0])
		}
		if len(function.Body.Statements) != 2 || function.Body.Statements[1].(*LetStmt).Name != "after" {
			t.Fatalf("statement after malformed %s range was lost: %#v", operator, function.Body.Statements)
		}
	}
}

func TestParsesDeferCallStatement(t *testing.T) {
	program, diagnostics := parse(t, `module main
fn close(value: i32) {}
fn run() { defer close(1) }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("defer statement parse diagnostics: %+v", diagnostics)
	}
	function := program.Declarations[1].(*Function)
	statement, ok := function.Body.Statements[0].(*DeferStmt)
	if !ok {
		t.Fatalf("expected DeferStmt, got %T", function.Body.Statements[0])
	}
	call, ok := statement.Call.(*CallExpr)
	if !ok || len(call.Arguments) != 1 {
		t.Fatalf("defer call was not retained in AST: %#v", statement.Call)
	}
}

func TestParsesInterfaceMethodSignatures(t *testing.T) {
	program, diagnostics := parse(t, `module main
pub interface Display {
    fn display(self: ref Self) -> str
    fn reset(self: ref mut Self)
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("interface parse diagnostics: %+v", diagnostics)
	}
	declaration, ok := program.Declarations[0].(*InterfaceDecl)
	if !ok || !declaration.Public || declaration.Name != "Display" || len(declaration.Methods) != 2 {
		t.Fatalf("unexpected interface declaration: %#v", program.Declarations[0])
	}
	if declaration.Methods[0].Result != "str" || declaration.Methods[0].Parameters[0].Type != "ref Self" || declaration.Methods[1].Result != "" || declaration.Methods[1].Parameters[0].Type != "ref mut Self" {
		t.Fatalf("interface signatures not retained: %#v", declaration.Methods)
	}
}

func TestParsesInherentImplMethods(t *testing.T) {
	program, diagnostics := parse(t, `module main
struct Counter { value: i32 }
impl Counter {
    pub fn current(self: ref Counter) -> i32 { return 0 }
    fn clear(self: ref mut Counter) {}
}

`)
	if len(diagnostics) != 0 {
		t.Fatalf("impl parse diagnostics: %+v", diagnostics)
	}
	declaration, ok := program.Declarations[1].(*ImplDecl)
	if !ok || declaration.Target != "Counter" || len(declaration.Methods) != 2 {
		t.Fatalf("unexpected impl declaration: %#v", program.Declarations[1])
	}
	if !declaration.Methods[0].Public || declaration.Methods[0].Name != "current" || declaration.Methods[1].Name != "clear" {
		t.Fatalf("impl methods not retained: %#v", declaration.Methods)
	}
}

func TestParsesBareSelfReceiver(t *testing.T) {
	program, diagnostics := parse(t, "module main\nstruct Counter {}\nimpl Counter { fn current(self) -> i32 { return 1 } }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("bare self receiver diagnostics: %+v", diagnostics)
	}
	method := program.Declarations[1].(*ImplDecl).Methods[0]
	if len(method.Parameters) != 1 || method.Parameters[0].Name != "self" || method.Parameters[0].Type != "" {
		t.Fatalf("bare receiver parsed as %+v", method.Parameters)
	}
}

func TestRejectsUntypedNonReceiverParameter(t *testing.T) {
	_, diagnostics := parse(t, "module main\nfn invalid(value) {}\n")
	if len(diagnostics) == 0 || diagnostics[0].Code != "VX-P015" {
		t.Fatalf("untyped non-receiver parameter diagnostics: %+v", diagnostics)
	}
}

func TestParsesFunctionAndExpressionPrecedence(t *testing.T) {
	program, diagnostics := parse(t, "module main\nfn sum(n: i32) -> i32 {\n return n + 2 * 3\n}\n")
	if len(diagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", diagnostics)
	}
	if program.Module != "main" || len(program.Declarations) != 1 {
		t.Fatalf("unexpected program: %#v", program)
	}
	fn, ok := program.Declarations[0].(*Function)
	if !ok || fn.Name != "sum" || len(fn.Parameters) != 1 || fn.Result != "i32" {
		t.Fatalf("unexpected function: %#v", program.Declarations[0])
	}
	ret := fn.Body.Statements[0].(*ReturnStmt)
	add, ok := ret.Value.(*BinaryExpr)
	if !ok || add.Operator != lexer.Plus {
		t.Fatalf("root expression is not addition: %#v", ret.Value)
	}
	if mul, ok := add.Right.(*BinaryExpr); !ok || mul.Operator != lexer.Star {
		t.Fatalf("multiplication did not bind more tightly: %#v", add.Right)
	}
}

func TestParsesOperatorPrecedenceTiersAndAssociativity(t *testing.T) {
	program, diagnostics := parse(t, `module main
fn bits(a: i32, b: i32, c: i32, d: i32, e: i32, f: i32) -> i32 {
    return a + b << c & d ^ e | f
}
fn logic(a: i32, b: i32, c: i32, d: i32, e: i32, f: i32) -> bool {
    return a == b && c != d || e < f
}
fn left(a: i32, b: i32, c: i32) -> i32 { return a - b - c }
fn unaryCast(a: i32, b: i32) -> i32 { return -a as i32 * b }
fn complement(value: i32) -> i32 { return ~value }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("operator precedence parse diagnostics: %+v", diagnostics)
	}
	binary := func(expr Expr, operator lexer.Kind) *BinaryExpr {
		t.Helper()
		result, ok := expr.(*BinaryExpr)
		if !ok || result.Operator != operator {
			t.Fatalf("expression %#v has operator %v, want %v", expr, result, operator)
		}
		return result
	}
	returned := func(index int) Expr {
		return program.Declarations[index].(*Function).Body.Statements[0].(*ReturnStmt).Value
	}
	bitOr := binary(returned(0), lexer.Pipe)
	bitXor := binary(bitOr.Left, lexer.Caret)
	bitAnd := binary(bitXor.Left, lexer.Ampersand)
	shift := binary(bitAnd.Left, lexer.ShiftLeft)
	binary(shift.Left, lexer.Plus)
	logicalOr := binary(returned(1), lexer.OrOr)
	logicalAnd := binary(logicalOr.Left, lexer.AndAnd)
	binary(logicalAnd.Left, lexer.EqualEqual)
	binary(logicalAnd.Right, lexer.BangEqual)
	binary(logicalOr.Right, lexer.Less)
	leftAssoc := binary(returned(2), lexer.Minus)
	binary(leftAssoc.Left, lexer.Minus)
	multiply := binary(returned(3), lexer.Star)
	cast, ok := multiply.Left.(*CastExpr)
	if !ok {
		t.Fatalf("cast precedence expression = %#v, want cast on multiplication's left", multiply.Left)
	}
	if unary, ok := cast.Value.(*UnaryExpr); !ok || unary.Operator != lexer.Minus {
		t.Fatalf("unary precedence expression = %#v, want negation inside cast", cast.Value)
	}
	complement, ok := returned(4).(*UnaryExpr)
	if !ok || complement.Operator != lexer.Tilde {
		t.Fatalf("bitwise complement expression = %#v, want unary '~'", returned(4))
	}
}

func TestComparisonChainsRequireExplicitGrouping(t *testing.T) {
	for _, expression := range []string{"a < b < c", "a < b == true", "a == b != c"} {
		_, diagnostics := parse(t, "module main\nfn f(a: i32, b: i32, c: i32) -> bool { return "+expression+" }\n")
		if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P018" || diagnostics[0].Message != "comparison operators cannot be chained; parenthesize the intended comparison" {
			t.Errorf("comparison expression %q diagnostics = %+v, want one targeted VX-P018", expression, diagnostics)
		}
	}
	if _, diagnostics := parse(t, "module main\nfn f(a: i32, b: i32) -> bool { return (a < b) == true }\n"); len(diagnostics) != 0 {
		t.Fatalf("explicitly grouped comparisons rejected: %+v", diagnostics)
	}
}

func TestParsesMutableAddressAndDereferenceAssignment(t *testing.T) {
	program, diagnostics := parse(t, "module main\nfn main() { var value: i32 = 0; let pointer = &mut value; *pointer += 1 }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", diagnostics)
	}
	fn := program.Declarations[0].(*Function)
	let := fn.Body.Statements[1].(*LetStmt)
	address := let.Value.(*UnaryExpr)
	if address.Operator != lexer.Ampersand || !address.Mutable {
		t.Fatalf("address expression = %+v, want mutable address-of", address)
	}
	assignment := fn.Body.Statements[2].(*AssignStmt)
	if unary, ok := assignment.Target.(*UnaryExpr); !ok || unary.Operator != lexer.Star {
		t.Fatalf("assignment target = %#v, want dereference", assignment.Target)
	}
}

func TestParsesTupleBindingPatterns(t *testing.T) {
	program, diagnostics := parse(t, "module main\nfn split(value: (i32, (bool, str))) { let (number, (enabled, _)) = value }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("tuple binding parse diagnostics: %+v", diagnostics)
	}
	fn := program.Declarations[0].(*Function)
	binding := fn.Body.Statements[0].(*LetStmt)
	if binding.Name != "" {
		t.Fatalf("destructured binding Name = %q, want empty compatibility field", binding.Name)
	}
	pattern, ok := binding.Pattern.(*TupleExpr)
	if !ok || len(pattern.Elements) != 2 {
		t.Fatalf("binding pattern = %#v, want two-element tuple", binding.Pattern)
	}
	nested, ok := pattern.Elements[1].(*TupleExpr)
	if !ok || len(nested.Elements) != 2 {
		t.Fatalf("nested binding pattern = %#v, want two-element tuple", pattern.Elements[1])
	}
}

func TestParsesNamedStructBindingPatterns(t *testing.T) {
	program, diagnostics := parse(t, `module main
struct Point { x: i32, y: i32 }
fn split(point: Point) {
    let Point { x: horizontal, y: _ } = point
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("named struct binding parse diagnostics: %+v", diagnostics)
	}
	function := program.Declarations[1].(*Function)
	binding := function.Body.Statements[0].(*LetStmt)
	pattern, ok := binding.Pattern.(*StructLiteralExpr)
	if !ok || len(pattern.Fields) != 2 || pattern.Fields[0].Name != "x" || pattern.Fields[1].Name != "y" {
		t.Fatalf("named struct binding pattern = %#v", binding.Pattern)
	}
}

func TestAddressOfAndBitwiseAndAreContextualOperators(t *testing.T) {
	program, diagnostics := parse(t, "module main\nfn combine(value: i32, mask: i32) -> i32 { return value & mask + *&value }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("address-of/bitwise-and parse diagnostics: %+v", diagnostics)
	}
	expression := program.Declarations[0].(*Function).Body.Statements[0].(*ReturnStmt).Value
	bitwiseAnd, ok := expression.(*BinaryExpr)
	if !ok || bitwiseAnd.Operator != lexer.Ampersand {
		t.Fatalf("root expression = %#v, want binary bitwise-and", expression)
	}
	plus, ok := bitwiseAnd.Right.(*BinaryExpr)
	if !ok || plus.Operator != lexer.Plus {
		t.Fatalf("bitwise-and right operand = %#v, want addition by precedence", bitwiseAnd.Right)
	}
	dereference, ok := plus.Right.(*UnaryExpr)
	if !ok || dereference.Operator != lexer.Star {
		t.Fatalf("addition right operand = %#v, want dereference", plus.Right)
	}
	address, ok := dereference.Operand.(*UnaryExpr)
	if !ok || address.Operator != lexer.Ampersand {
		t.Fatalf("dereference operand = %#v, want unary address-of", dereference.Operand)
	}
}

func TestParsesRefAndRefMutExpressions(t *testing.T) {
	program, diagnostics := parse(t, "module main\nfn main() { var value: i32 = 0; let readOnly = ref value; let writable = ref mut value }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("ref expression diagnostics: %+v", diagnostics)
	}
	fn := program.Declarations[0].(*Function)
	readOnly := fn.Body.Statements[1].(*LetStmt).Value.(*UnaryExpr)
	writable := fn.Body.Statements[2].(*LetStmt).Value.(*UnaryExpr)
	if readOnly.Operator != lexer.Ampersand || readOnly.Mutable || writable.Operator != lexer.Ampersand || !writable.Mutable {
		t.Fatalf("reference expressions = %#v and %#v", readOnly, writable)
	}
}

func TestRefExpressionsBindToPostfixOperandBeforeBinaryOperators(t *testing.T) {
	program, diagnostics := parse(t, `module main
struct Box { value: i32 }
fn refs(box: Box, amount: i32) {
    let readOnly = ref box.value + amount
    let writable = ref mut box.value * amount
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("reference precedence diagnostics: %+v", diagnostics)
	}
	function := program.Declarations[1].(*Function)
	readOnly := function.Body.Statements[0].(*LetStmt).Value.(*BinaryExpr)
	readBorrow, ok := readOnly.Left.(*UnaryExpr)
	if !ok || readBorrow.Operator != lexer.Ampersand || readBorrow.Mutable {
		t.Fatalf("ref operand did not bind before addition: %#v", readOnly)
	}
	if _, ok := readBorrow.Operand.(*FieldExpr); !ok {
		t.Fatalf("ref did not include its postfix field operand: %#v", readBorrow.Operand)
	}
	writable := function.Body.Statements[1].(*LetStmt).Value.(*BinaryExpr)
	writeBorrow, ok := writable.Left.(*UnaryExpr)
	if !ok || writeBorrow.Operator != lexer.Ampersand || !writeBorrow.Mutable {
		t.Fatalf("ref mut operand did not bind before multiplication: %#v", writable)
	}
	if _, ok := writeBorrow.Operand.(*FieldExpr); !ok {
		t.Fatalf("ref mut did not include its postfix field operand: %#v", writeBorrow.Operand)
	}
}

func TestRefExpressionRequiresOperand(t *testing.T) {
	for _, expression := range []string{"ref", "ref mut"} {
		_, diagnostics := parse(t, "module main\nfn main() { let missing = "+expression+" }\n")
		found := false
		for _, diagnostic := range diagnostics {
			if diagnostic.Code == "VX-P006" {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing operand for %q was not diagnosed: %+v", expression, diagnostics)
		}
	}
}

func TestParsesInterpolatedStringIntoTextAndExpressions(t *testing.T) {
	program, diagnostics := parse(t, `module main
fn render(name: str) -> str { return f"Hello {{world}}, {name}!" }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("interpolated string parse diagnostics: %+v", diagnostics)
	}
	fn := program.Declarations[0].(*Function)
	expression := fn.Body.Statements[0].(*ReturnStmt).Value
	if got := fmt.Sprintf("%T", expression); got != "*parser.InterpolatedStringExpr" {
		t.Fatalf("interpolated expression AST = %s, want *parser.InterpolatedStringExpr", got)
	}
}

func TestRejectsMalformedInterpolatedStringBraces(t *testing.T) {
	for _, literal := range []string{`f"missing {value"`, `f"extra }"`} {
		tokens, lexicalDiagnostics := lexer.Lex(source.New("test.vx", []byte("module main\nfn render(value: str) -> str { return "+literal+" }\n")))
		_, parseDiagnostics := Parse(tokens)
		if len(lexicalDiagnostics)+len(parseDiagnostics) == 0 {
			t.Errorf("malformed interpolation %s was accepted", literal)
		}
	}
}

func TestInterpolatedExpressionCanContainQuotedString(t *testing.T) {
	program, diagnostics := parse(t, `module main
fn choose(value: str) -> str { return value }
fn render() -> str { return f"{choose("}")}" }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("quoted interpolation expression diagnostics: %+v", diagnostics)
	}
	expression := program.Declarations[1].(*Function).Body.Statements[0].(*ReturnStmt).Value
	if got := fmt.Sprintf("%T", expression); got != "*parser.InterpolatedStringExpr" {
		t.Fatalf("quoted interpolation expression AST = %s", got)
	}
}

func TestNestedInterpolatedExpressionsShareDepthWithoutRejectingValidInput(t *testing.T) {
	_, diagnostics := parse(t, `module main
fn render() -> str { return f"{f"{f"{1}"}"}" }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("valid nested interpolation diagnostics: %+v", diagnostics)
	}
}

func TestImportPathDecodesVexStringEscapes(t *testing.T) {
	program, diagnostics := parse(t, `module main
import "std\u{2f}io"
fn main() {}`)
	if len(diagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", diagnostics)
	}
	if len(program.Imports) != 1 || program.Imports[0].Path != "std/io" {
		t.Fatalf("decoded import path = %#v, want std/io", program.Imports)
	}
}

func TestParsesArrayLiteralAndIndex(t *testing.T) {
	program, diagnostics := parse(t, "module main\nfn f() -> int { let values = [4, 5, 6]; return values[1] }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", diagnostics)
	}
	fn := program.Declarations[0].(*Function)
	array := fn.Body.Statements[0].(*LetStmt).Value
	if expr, ok := array.(*ArrayExpr); !ok || len(expr.Elements) != 3 {
		t.Fatalf("expected three element array literal, got %#v", array)
	}
	index := fn.Body.Statements[1].(*ReturnStmt).Value
	if _, ok := index.(*IndexExpr); !ok {
		t.Fatalf("expected index expression, got %#v", index)
	}
}

func TestParsesExclusiveSliceRangesAndOpenBounds(t *testing.T) {
	program, diagnostics := parse(t, `module main
fn f(values: []i32) -> []i32 {
    let middle = values[1..3]
    let prefix = values[..2]
    let suffix = values[2..]
    return values[..]
}`)
	if len(diagnostics) != 0 {
		t.Fatalf("slice range parse diagnostics: %+v", diagnostics)
	}
	function := program.Declarations[0].(*Function)
	middle := function.Body.Statements[0].(*LetStmt).Value.(*SliceExpr)
	if middle.Start == nil || middle.End == nil {
		t.Fatalf("expected both bounds in middle slice: %#v", middle)
	}
	prefix := function.Body.Statements[1].(*LetStmt).Value.(*SliceExpr)
	if prefix.Start != nil || prefix.End == nil {
		t.Fatalf("unexpected prefix slice bounds: %#v", prefix)
	}
	suffix := function.Body.Statements[2].(*LetStmt).Value.(*SliceExpr)
	if suffix.Start == nil || suffix.End != nil {
		t.Fatalf("unexpected suffix slice bounds: %#v", suffix)
	}
	whole := function.Body.Statements[3].(*ReturnStmt).Value.(*SliceExpr)
	if whole.Start != nil || whole.End != nil {
		t.Fatalf("unexpected whole-slice bounds: %#v", whole)
	}
}

func TestRejectsInclusiveSliceRangeSyntax(t *testing.T) {
	_, diagnostics := parse(t, `module main
fn f(values: []i32) { let part = values[0..=1] }`)
	if len(diagnostics) == 0 || diagnostics[0].Code != "VX-P012" {
		t.Fatalf("inclusive slice range should have a targeted parse error, got %+v", diagnostics)
	}
}

func TestParsesPublicTypeAlias(t *testing.T) {
	program, diagnostics := parse(t, "module main\npub type Count = i32\nfn identity(value: Count) -> Count { return value }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", diagnostics)
	}
	if len(program.Declarations) != 2 {
		t.Fatalf("declaration count = %d, want 2", len(program.Declarations))
	}
	alias, ok := program.Declarations[0].(*TypeAlias)
	if !ok || !alias.Public || alias.Name != "Count" || alias.Target != "i32" {
		t.Fatalf("unexpected alias: %#v", program.Declarations[0])
	}
}

func TestParsesNestedGenericTypesAndUnit(t *testing.T) {
	program, diagnostics := parse(t, "module main\ntype Nested = Option<Option<i32>>\nfn unit() -> Result<(), str> { return Ok(()) }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("generic/unit parser diagnostics: %+v", diagnostics)
	}
	if len(program.Declarations) != 2 || program.Declarations[0].(*TypeAlias).Target != "Option<Option<i32>>" || program.Declarations[1].(*Function).Result != "Result<void, str>" {
		t.Fatalf("unexpected parsed generic/unit declarations: %#v", program.Declarations)
	}
}

func TestParsesCanonicalMutableSliceType(t *testing.T) {
	program, diagnostics := parse(t, "module main\nfn write(values: []mut i32) {}\n")
	if len(diagnostics) != 0 {
		t.Fatalf("mutable slice type parse diagnostics: %+v", diagnostics)
	}
	function := program.Declarations[0].(*Function)
	if got := function.Parameters[0].Type; got != "[]mut i32" {
		t.Fatalf("mutable slice type = %q, want []mut i32", got)
	}
}

func TestRejectsMutableSliceWithoutElementType(t *testing.T) {
	_, diagnostics := parse(t, "module main\nfn write(values: []mut) {}\n")
	if len(diagnostics) == 0 {
		t.Fatal("mutable slice type without an element type was accepted")
	}
}

func TestParseDoesNotMutateLexedTokensWhenSplittingGenericClosers(t *testing.T) {
	tokens, lexDiagnostics := lexer.Lex(source.New("nested-generic.vx", []byte("module main\ntype Nested = Option<Result<i32, str>>\n")))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("lex diagnostics: %+v", lexDiagnostics)
	}
	original := append([]lexer.Token(nil), tokens...)
	if _, diagnostics := Parse(tokens); len(diagnostics) != 0 {
		t.Fatalf("nested generic parse diagnostics: %+v", diagnostics)
	}
	if !reflect.DeepEqual(tokens, original) {
		t.Fatalf("Parse mutated its lexer token input:\nbefore: %#v\nafter:  %#v", original, tokens)
	}
}

func TestParsesTrailingCommaInGenericTypeArguments(t *testing.T) {
	program, diagnostics := parse(t, "module main\ntype Pair = Result<\n i32,\n str,\n>\n")
	if len(diagnostics) != 0 {
		t.Fatalf("trailing generic type argument comma diagnostics: %+v", diagnostics)
	}
	if got := program.Declarations[0].(*TypeAlias).Target; got != "Result<i32, str>" {
		t.Fatalf("generic type with trailing comma = %q", got)
	}
	program, diagnostics = parse(t, "module main\ntype Invalid = Result<i32,, str>\nfn after() {}\n")
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P008" || diagnostics[0].Message != "expected type" {
		t.Fatalf("duplicate comma diagnostic = %+v, want one actionable VX-P008", diagnostics)
	}
	if len(program.Declarations) != 2 || program.Declarations[1].(*Function).Name != "after" {
		t.Fatalf("parser did not preserve the declaration after a malformed type: %#v", program.Declarations)
	}
}

func TestParsesTrailingCommaInGenericCallArguments(t *testing.T) {
	program, diagnostics := parse(t, "module main\nfn pair<T, U>(left: T, right: U) -> (T, U) { return (left, right) }\nfn use() -> (i32, str) { return pair::<i32, str,>(1, \"x\") }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("trailing generic call argument comma diagnostics: %+v", diagnostics)
	}
	use := program.Declarations[1].(*Function)
	call := use.Body.Statements[0].(*ReturnStmt).Value.(*CallExpr)
	if len(call.TypeArguments) != 2 || call.TypeArguments[0] != "i32" || call.TypeArguments[1] != "str" {
		t.Fatalf("generic call type arguments = %#v, want [i32 str]", call.TypeArguments)
	}
	program, diagnostics = parse(t, "module main\nfn identity<T>(value: T) -> T { return value }\nfn use() -> i32 { return identity::<i32,,>(1) }\nfn after() {}\n")
	if len(diagnostics) == 0 || diagnostics[0].Code != "VX-P008" {
		t.Fatalf("duplicate generic call type argument comma diagnostics = %+v, want parser error VX-P008", diagnostics)
	}
	if len(program.Declarations) != 3 || program.Declarations[2].(*Function).Name != "after" {
		t.Fatalf("parser did not preserve the declaration after malformed generic call arguments: %#v", program.Declarations)
	}
}

func TestParsesTrailingCommaInGenericTypeParameters(t *testing.T) {
	program, diagnostics := parse(t, "module main\nfn identity<T,>(value: T) -> T { return value }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("trailing generic parameter comma diagnostics: %+v", diagnostics)
	}
	function := program.Declarations[0].(*Function)
	if len(function.TypeParameters) != 1 || function.TypeParameters[0] != "T" {
		t.Fatalf("generic type parameters = %v, want [T]", function.TypeParameters)
	}
	_, diagnostics = parse(t, "module main\nfn invalid<T,, U>(value: T) -> T { return value }\n")
	found := false
	for _, diagnostic := range diagnostics {
		if diagnostic.Code == "VX-P008" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("duplicate generic parameter comma diagnostics = %+v, want VX-P008", diagnostics)
	}
}

func TestParsesTupleTypesAndExpressions(t *testing.T) {
	program, diagnostics := parse(t, "module main\ntype Pair = (i32, str)\ntype Single = (i32,)\nfn make() -> Pair { return (1, \"x\") }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("tuple parser diagnostics: %+v", diagnostics)
	}
	if got := program.Declarations[0].(*TypeAlias).Target; got != "(i32, str)" {
		t.Fatalf("tuple type = %q", got)
	}
	if got := program.Declarations[1].(*TypeAlias).Target; got != "(i32,)" {
		t.Fatalf("single tuple type = %q", got)
	}
	expr := program.Declarations[2].(*Function).Body.Statements[0].(*ReturnStmt).Value
	tuple, ok := expr.(*TupleExpr)
	if !ok || len(tuple.Elements) != 2 {
		t.Fatalf("tuple expr = %#v", expr)
	}
}

func TestParsesClosureLiteral(t *testing.T) {
	program, diagnostics := parse(t, "module main\nfn use() { let add = fn(value: i32) -> i32 { value + 1 }; let inferred = fn(value) { value } }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("closure parser diagnostics: %+v", diagnostics)
	}
	body := program.Declarations[0].(*Function).Body
	first := body.Statements[0].(*LetStmt).Value
	closure, ok := first.(*ClosureExpr)
	if !ok || len(closure.Parameters) != 1 || closure.Parameters[0].Type != "i32" || closure.Result != "i32" {
		t.Fatalf("typed closure AST = %#v", first)
	}
	second := body.Statements[1].(*LetStmt).Value
	inferred, ok := second.(*ClosureExpr)
	if !ok || len(inferred.Parameters) != 1 || inferred.Parameters[0].Type != "" {
		t.Fatalf("inferred closure AST = %#v", second)
	}
}

func TestClosureParserReportsDuplicateParameters(t *testing.T) {
	_, diagnostics := parse(t, "module main\nfn use() { let f = fn(value: i32, value: i32) { value } }\n")
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P014" || diagnostics[0].Message != "duplicate closure parameter 'value'" {
		t.Fatalf("duplicate closure parameter diagnostics = %+v", diagnostics)
	}
}

func TestParsesMultilineFunctionTypeWithTrailingComma(t *testing.T) {
	program, diagnostics := parse(t, "module main\ntype Callback = fn(\n i32,\n str,\n) -> bool\n")
	if len(diagnostics) != 0 {
		t.Fatalf("multiline function type diagnostics: %+v", diagnostics)
	}
	if got := program.Declarations[0].(*TypeAlias).Target; got != "fn(i32, str)->bool" {
		t.Fatalf("function type = %q", got)
	}
	program, diagnostics = parse(t, "module main\ntype Invalid = fn(i32,, str) -> bool\nfn after() {}\n")
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P008" || diagnostics[0].Message != "expected type" {
		t.Fatalf("duplicate function type parameter comma diagnostic = %+v, want one actionable VX-P008", diagnostics)
	}
	if len(program.Declarations) != 2 || program.Declarations[1].(*Function).Name != "after" {
		t.Fatalf("parser did not preserve the declaration after a malformed function type: %#v", program.Declarations)
	}
}

func TestSingletonTupleRequiresTrailingComma(t *testing.T) {
	program, diagnostics := parse(t, "module main\nfn grouped() -> i32 { return (1) }\nfn singleton() -> (i32,) { return (1,) }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("grouped expression or singleton tuple parse diagnostics: %+v", diagnostics)
	}
	grouped := program.Declarations[0].(*Function).Body.Statements[0].(*ReturnStmt).Value
	if _, ok := grouped.(*LiteralExpr); !ok {
		t.Fatalf("(1) parsed as %T, want grouped literal expression", grouped)
	}
	singleton := program.Declarations[1].(*Function).Body.Statements[0].(*ReturnStmt).Value
	if tuple, ok := singleton.(*TupleExpr); !ok || len(tuple.Elements) != 1 {
		t.Fatalf("(1,) parsed as %#v, want one-element tuple", singleton)
	}
}

func TestParsesGenericFunctionAndExplicitTypeArguments(t *testing.T) {
	program, diagnostics := parse(t, "module main\nfn identity<T>(value: T) -> T { return value }\nfn use() -> i32 { return identity::<i32>(42) }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("generic function parser diagnostics: %+v", diagnostics)
	}
	identity := program.Declarations[0].(*Function)
	use := program.Declarations[1].(*Function)
	ret := use.Body.Statements[0].(*ReturnStmt)
	call := ret.Value.(*CallExpr)
	if len(identity.TypeParameters) != 1 || identity.TypeParameters[0] != "T" || len(call.TypeArguments) != 1 || call.TypeArguments[0] != "i32" {
		t.Fatalf("generic function AST = %#v, call = %#v", identity, call)
	}
}

func TestGenericFunctionCallWithoutTurbofishGetsTargetedDiagnostic(t *testing.T) {
	_, diagnostics := parse(t, "module main\nfn identity<T>(value: T) -> T { return value }\nfn use() -> i32 { return identity<i32>(42) }\n")
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P023" || !strings.Contains(diagnostics[0].Message, "::<") {
		t.Fatalf("generic call without turbofish diagnostics = %+v, want targeted VX-P023 suggesting '::<'", diagnostics)
	}
}

func TestParsesGenericFunctionInterfaceBounds(t *testing.T) {
	program, diagnostics := parse(t, "module main\nfn render<T: Display + Debug, U: Printable>(value: T, other: U) -> T { return value }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("bounded generic function parser diagnostics: %+v", diagnostics)
	}
	render := program.Declarations[0].(*Function)
	if len(render.TypeParameters) != 2 || render.TypeParameters[0] != "T" || render.TypeParameters[1] != "U" {
		t.Fatalf("bounded generic function parameters = %#v", render.TypeParameters)
	}
	want := map[string][]string{"T": {"Display", "Debug"}, "U": {"Printable"}}
	if !reflect.DeepEqual(render.TypeParameterBounds, want) {
		t.Fatalf("generic function bounds = %#v, want %#v", render.TypeParameterBounds, want)
	}
}

func TestMalformedGenericFunctionBoundIsRejected(t *testing.T) {
	_, diagnostics := parse(t, "module main\nfn render<T: + Display>(value: T) -> T { return value }\n")
	if len(diagnostics) == 0 {
		t.Fatal("generic function bound without an initial type should be rejected")
	}
}

func TestGenericBoundsReportOneUnsupportedFeatureDiagnostic(t *testing.T) {
	for _, input := range []string{
		"module main\nenum Box<T: Display> { Empty }\n",
	} {
		_, diagnostics := parse(t, input)
		if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P016" || diagnostics[0].Message != "generic type constraints are not supported yet" {
			t.Errorf("generic bound diagnostics for %q = %+v, want one VX-P016", input, diagnostics)
		}
	}
	_, diagnostics := parse(t, "module main\nstruct Box<T: Display> { value: T }\n")
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P016" || diagnostics[0].Message != "generic type constraints are not supported yet" {
		t.Errorf("generic struct bound diagnostics = %+v, want one VX-P016", diagnostics)
	}
}

func TestDeferredKeywordsReportTargetedUnsupportedSyntaxAndRecover(t *testing.T) {
	for _, keyword := range []string{"spawn", "scope", "select", "unsafe"} {
		source := "module main\nfn use() {\n    " + keyword + " { let inside = 1 }\n    let after = 2\n}\n"
		program, diagnostics := parse(t, source)
		if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P017" || !strings.Contains(diagnostics[0].Message, "'"+keyword+"'") {
			t.Errorf("%s diagnostics = %+v, want one targeted VX-P017", keyword, diagnostics)
		}
		fn := program.Declarations[0].(*Function)
		if len(fn.Body.Statements) != 2 {
			t.Errorf("%s recovery retained %d outer statements, want rejected construct and following binding", keyword, len(fn.Body.Statements))
		}
	}
}

func TestGenericStructAndInterfaceParsing(t *testing.T) {
	program, diagnostics := parse(t, "module main\nstruct Box<T> { value: T }\nfn make() -> Box<i32> { return Box::<i32> { value: 1 } }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("generic struct parse diagnostics = %+v", diagnostics)
	}
	structure := program.Declarations[0].(*StructDecl)
	if len(structure.TypeParameters) != 1 || structure.TypeParameters[0] != "T" {
		t.Fatalf("generic parameters = %#v", structure.TypeParameters)
	}
	literal := program.Declarations[1].(*Function).Body.Statements[0].(*ReturnStmt).Value.(*StructLiteralExpr)
	if literal.Type != "Box<i32>" {
		t.Fatalf("generic literal type = %q", literal.Type)
	}
	_, diagnostics = parse(t, "module main\nstruct Box<T: Display> { value: T }\n")
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P016" {
		t.Fatalf("generic struct bound diagnostics = %+v", diagnostics)
	}
	_, diagnostics = parse(t, "module main\ninterface Readable<T> { fn read(self: ref Self) -> T }\n")
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P017" {
		t.Errorf("generic interface diagnostics = %+v, want one VX-P017", diagnostics)
	}
}

func TestGenericStructLiteralUsesExplicitTypeArguments(t *testing.T) {
	program, diagnostics := parse(t, "module main\nstruct Box<T> { value: T }\nfn make() -> Box<i32> { return Box::<i32> { value: 1 } }\nfn compare(a: i32, b: i32) -> bool { return a < b }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", diagnostics)
	}
	compare := program.Declarations[2].(*Function)
	if _, ok := compare.Body.Statements[0].(*ReturnStmt).Value.(*BinaryExpr); !ok {
		t.Fatalf("comparison was not preserved: %#v", compare.Body.Statements[0])
	}
}

func TestGenericStructRequiresAtLeastOneTypeParameter(t *testing.T) {
	_, diagnostics := parse(t, "module main\nstruct Empty<> {}\n")
	if len(diagnostics) == 0 || diagnostics[0].Code != "VX-P008" || diagnostics[0].Message != "generic struct declaration requires at least one type parameter" {
		t.Fatalf("empty generic parameter list diagnostics = %+v", diagnostics)
	}
}

func TestParsesStructDeclarationAndLiteral(t *testing.T) {
	program, diagnostics := parse(t, "module geometry\npub struct Point { pub x: i32, y: i32 }\nfn make() -> Point { return Point { x: 1, y: 2 } }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", diagnostics)
	}
	structure, ok := program.Declarations[0].(*StructDecl)
	if !ok || !structure.Public || structure.Name != "Point" || structure.ModulePath != "geometry" || len(structure.Fields) != 2 {
		t.Fatalf("unexpected struct declaration: %#v", program.Declarations[0])
	}
	if !structure.Fields[0].Public || structure.Fields[0].Name != "x" || structure.Fields[1].Public || structure.Fields[1].Name != "y" {
		t.Fatalf("unexpected struct fields: %#v", structure.Fields)
	}
	fn := program.Declarations[1].(*Function)
	literal, ok := fn.Body.Statements[0].(*ReturnStmt).Value.(*StructLiteralExpr)
	if !ok || literal.Type != "Point" || len(literal.Fields) != 2 || literal.Fields[0].Name != "x" || literal.Fields[1].Name != "y" {
		t.Fatalf("unexpected struct literal: %#v", fn.Body.Statements[0])
	}
}

func TestDeclarationSeparatorsAndTrailingCommas(t *testing.T) {
	program, diagnostics := parse(t, `module main
struct Record {
    first: i32
    second: bool,
    third: str;
}
enum State {
    Ready
    Waiting,
    Done;
    Payload(i32, str,)
    Named { value: i32
        flag: bool,
    }
}
fn use(value: i32, enabled: bool,) {}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("valid declaration separators rejected: %+v", diagnostics)
	}
	record, ok := program.Declarations[0].(*StructDecl)
	if !ok || len(record.Fields) != 3 {
		t.Fatalf("struct fields parsed incorrectly: %#v", program.Declarations[0])
	}
	state, ok := program.Declarations[1].(*EnumDecl)
	if !ok || len(state.Variants) != 5 || len(state.Variants[3].Fields) != 2 || len(state.Variants[4].Fields) != 2 {
		t.Fatalf("enum separators or trailing payload commas parsed incorrectly: %#v", program.Declarations[1])
	}
	fn, ok := program.Declarations[2].(*Function)
	if !ok || len(fn.Parameters) != 2 {
		t.Fatalf("function trailing parameter comma parsed incorrectly: %#v", program.Declarations[2])
	}
}

func TestStructFieldRequiresSeparator(t *testing.T) {
	_, diagnostics := parse(t, "module main\nstruct Record { first: i32 second: bool }\n")
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P008" || diagnostics[0].Message != "expected a comma, newline or '}' after struct field" {
		t.Fatalf("missing struct field separator diagnostics = %+v, want one targeted VX-P008", diagnostics)
	}
}

func TestParsesUnitEnumAndExhaustiveMatchSyntax(t *testing.T) {
	program, diagnostics := parse(t, "module main\nenum State { Ready, Done }\nfn code(state: State) -> i32 { match state { State.Ready => { return 1 }, State.Done => { return 0 }, } }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("enum and match syntax diagnostics: %+v", diagnostics)
	}
	if len(program.Declarations) != 2 {
		t.Fatalf("declaration count = %d, want enum and function", len(program.Declarations))
	}
}

func TestParsesMatchExpressionWithNestedCommaExpressions(t *testing.T) {
	program, diagnostics := parse(t, "module main\nfn describe(value: State) -> str { return match value { State.Ready => format(\"ready\", value), State.Done => match value { State.Ready => \"done\", State.Done => \"done\" }, } }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("match expression parse diagnostics: %+v", diagnostics)
	}
	fn := program.Declarations[0].(*Function)
	match, ok := fn.Body.Statements[0].(*ReturnStmt).Value.(*MatchExpr)
	if !ok {
		t.Fatalf("return value type = %T, want *MatchExpr", fn.Body.Statements[0].(*ReturnStmt).Value)
	}
	if len(match.Arms) != 2 {
		t.Fatalf("match arm count = %d, want 2", len(match.Arms))
	}
	firstCall, ok := match.Arms[0].Value.(*CallExpr)
	if !ok || len(firstCall.Arguments) != 2 {
		t.Fatalf("first arm value should retain both call arguments, got %#v", match.Arms[0].Value)
	}
	inner, ok := match.Arms[1].Value.(*MatchExpr)
	if !ok || len(inner.Arms) != 2 {
		t.Fatalf("second arm should contain nested match expression, got %#v", match.Arms[1].Value)
	}
	if match.Span.Start >= match.Span.End || match.Arms[0].Span.Start >= match.Arms[0].Span.End {
		t.Fatalf("expected nonempty match and arm spans: match=%+v arm=%+v", match.Span, match.Arms[0].Span)
	}
}

func TestParsesGuardsOnStatementAndExpressionMatchArms(t *testing.T) {
	program, diagnostics := parse(t, `module main
enum State { Count(i32), Off }
fn statement(value: State) {
    match value { State.Count(count) if count > 0 => {}, State.Count(_) => {}, State.Off => {} }
}
fn expression(value: State) -> i32 {
    return match value { State.Count(count) if count > 0 => count, State.Count(_) => 0, State.Off => 0 }
}
`)
	if len(diagnostics) != 0 {
		t.Fatalf("guarded match parse diagnostics: %+v", diagnostics)
	}
	statement := program.Declarations[1].(*Function).Body.Statements[0].(*MatchStmt)
	if statement.Arms[0].Guard == nil {
		t.Fatal("statement match guard was not retained")
	}
	expression := program.Declarations[2].(*Function).Body.Statements[0].(*ReturnStmt).Value.(*MatchExpr)
	if expression.Arms[0].Guard == nil {
		t.Fatal("expression match guard was not retained")
	}
}

func TestParsesIfExpressionWithBlockExprTrailingValueAfterStatements(t *testing.T) {
	program, diagnostics := parse(t, "module main\nfn choose(flag: bool, other: bool) -> i32 { return if flag { let selected = pick(1, 2); selected } else { (if other { 3 } else { 4 }) } }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("if expression parse diagnostics: %+v", diagnostics)
	}
	fn := program.Declarations[0].(*Function)
	conditional, ok := fn.Body.Statements[0].(*ReturnStmt).Value.(*IfExpr)
	if !ok {
		t.Fatalf("return value type = %T, want *IfExpr", fn.Body.Statements[0].(*ReturnStmt).Value)
	}
	if len(conditional.Then.Statements) != 1 || conditional.Then.Value == nil {
		t.Fatalf("then branch should keep its preceding statement and trailing value: %#v", conditional.Then)
	}
	if _, ok := conditional.Then.Statements[0].(*LetStmt); !ok {
		t.Fatalf("then statement type = %T, want *LetStmt", conditional.Then.Statements[0])
	}
	call, ok := conditional.Then.Statements[0].(*LetStmt).Value.(*CallExpr)
	if !ok || len(call.Arguments) != 2 {
		t.Fatalf("parenthesized/call argument structure not preserved: %#v", conditional.Then.Statements[0])
	}
	if _, ok := conditional.Then.Value.(*NameExpr); !ok {
		t.Fatalf("then result type = %T, want *NameExpr", conditional.Then.Value)
	}
	nested, ok := conditional.Else.Value.(*IfExpr)
	if !ok || nested.Then == nil || nested.Else == nil {
		t.Fatalf("else result should be nested if expression: %#v", conditional.Else.Value)
	}
}

func TestIfExpressionRequiresElse(t *testing.T) {
	_, diagnostics := parse(t, "module main\nfn choose(flag: bool) -> i32 { return if flag { 1 } }\n")
	if len(diagnostics) == 0 {
		t.Fatal("if expression without else should produce a parser diagnostic")
	}
}

func TestIfExpressionBlockRequiresTrailingValue(t *testing.T) {
	_, diagnostics := parse(t, "module main\nfn choose(flag: bool) -> i32 { return if flag { 1; } else { 2 } }\n")
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P013" || diagnostics[0].Message != "expression block requires a trailing value" {
		t.Fatalf("explicitly terminated result expression diagnostics = %+v, want one VX-P013", diagnostics)
	}
}

func TestMatchExpressionAcceptsBlockArmsWithTrailingValues(t *testing.T) {
	program, diagnostics := parse(t, "module main\nenum State { Ready, Done }\nfn choose(state: State) -> i32 { return match state { State.Ready => { let selected = 1; selected }, State.Done => { 2 } } }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("match expression block diagnostics: %+v", diagnostics)
	}
	match := program.Declarations[1].(*Function).Body.Statements[0].(*ReturnStmt).Value.(*MatchExpr)
	first, ok := match.Arms[0].Value.(*BlockExpr)
	if !ok || len(first.Statements) != 1 || first.Value == nil {
		t.Fatalf("first match arm should retain its statement and trailing value: %#v", match.Arms[0].Value)
	}
	if _, ok := first.Statements[0].(*LetStmt); !ok {
		t.Fatalf("first arm statement type = %T, want *LetStmt", first.Statements[0])
	}
	if _, ok := first.Value.(*NameExpr); !ok {
		t.Fatalf("first arm result type = %T, want *NameExpr", first.Value)
	}
	if second, ok := match.Arms[1].Value.(*BlockExpr); !ok || second.Value == nil {
		t.Fatalf("second arm should retain its trailing value block: %#v", match.Arms[1].Value)
	}
}

func TestMatchExpressionBlockArmRequiresTrailingValue(t *testing.T) {
	_, diagnostics := parse(t, "module main\nenum State { Ready, Done }\nfn choose(state: State) -> i32 { return match state { State.Ready => { 1; }, State.Done => 2 } }\n")
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P013" || diagnostics[0].Message != "expression block requires a trailing value" {
		t.Fatalf("terminated match expression block diagnostics = %+v, want one VX-P013", diagnostics)
	}
}

func TestIfExpressionBlockUsesValueBeforeInsertedSemicolon(t *testing.T) {
	program, diagnostics := parse(t, "module main\nfn choose(flag: bool) -> i32 { return if flag {\n let value = 1\n value\n} else {\n 2\n} }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("newline-terminated trailing values should parse: %+v", diagnostics)
	}
	conditional := program.Declarations[0].(*Function).Body.Statements[0].(*ReturnStmt).Value.(*IfExpr)
	if len(conditional.Then.Statements) != 1 || conditional.Then.Value == nil {
		t.Fatalf("inserted semicolon should terminate the result expression, not discard it: %#v", conditional.Then)
	}
}

func TestIfExpressionBlockExplicitSemicolonDiscardsExpressionValue(t *testing.T) {
	_, diagnostics := parse(t, "module main\nfn choose(flag: bool) -> i32 { return if flag { 1; } else { 2 } }\n")
	if len(diagnostics) == 0 {
		t.Fatal("an explicitly terminated expression should not be a block result")
	}
}

func TestIfExpressionBlockCanContainIfStatementBeforeTrailingValue(t *testing.T) {
	program, diagnostics := parse(t, "module main\nfn choose(flag: bool, other: bool) -> i32 { return if flag { if other { let left = 1 } else { let right = 2 }; 3 } else { 4 } }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("statement if before the block result should parse: %+v", diagnostics)
	}
	conditional := program.Declarations[0].(*Function).Body.Statements[0].(*ReturnStmt).Value.(*IfExpr)
	if len(conditional.Then.Statements) != 1 {
		t.Fatalf("then block should retain the preceding if statement: %#v", conditional.Then.Statements)
	}
	if _, ok := conditional.Then.Statements[0].(*IfStmt); !ok {
		t.Fatalf("preceding statement type = %T, want *IfStmt", conditional.Then.Statements[0])
	}
	if lit, ok := conditional.Then.Value.(*LiteralExpr); !ok || lit.Text != "3" {
		t.Fatalf("then result = %#v, want literal 3", conditional.Then.Value)
	}
}

func TestParsesEnumPayloadForms(t *testing.T) {
	program, diagnostics := parse(t, "module main\nenum Message { Empty, Text(str), Pair { left: i32, right: bool } }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("enum payload parse diagnostics: %+v", diagnostics)
	}
	enum := program.Declarations[0].(*EnumDecl)
	if len(enum.Variants) != 3 || len(enum.Variants[0].Fields) != 0 || len(enum.Variants[1].Fields) != 1 ||
		enum.Variants[1].Fields[0].Type != "str" || len(enum.Variants[2].Fields) != 2 ||
		enum.Variants[2].Fields[0].Name != "left" || enum.Variants[2].Fields[0].Type != "i32" ||
		enum.Variants[2].Fields[1].Name != "right" || enum.Variants[2].Fields[1].Type != "bool" {
		t.Fatalf("unexpected enum payload AST: %#v", enum.Variants)
	}
}

func TestStructLiteralConditionRequiresParentheses(t *testing.T) {
	cases := []struct {
		name          string
		bare          string
		parenthesized string
	}{
		{"if", "if Flag { value: true }.value { return }", "if (Flag { value: true }).value { return }"},
		{"while", "while Flag { value: true }.value { break }", "while (Flag { value: true }).value { break }"},
		{"for", "for item in Flag { value: true } { break }", "for item in (Flag { value: true }) { break }"},
		{"match", "match Flag { value: true } { _ => {} }", "match (Flag { value: true }) { _ => {} }"},
		{"empty if", "if Empty {} == other { return }", "if (Empty {}) == other { return }"},
		{"empty while", "while Empty {} == other { break }", "while (Empty {}) == other { break }"},
		{"empty for", "for item in Empty {} { break }", "for item in (Empty {}) { break }"},
		{"empty match", "match Empty {} { _ => {} }", "match (Empty {}) { _ => {} }"},
		{"binary if", "if other == Flag { value: true }.value { return }", "if other == (Flag { value: true }).value { return }"},
		{"binary empty if", "if other == Empty {} { return }", "if other == (Empty {}) { return }"},
	}
	for _, test := range cases {
		prefix := "module main\nstruct Flag { value: bool }\nstruct Empty {}\nfn check() { "
		if _, diagnostics := parse(t, prefix+test.bare+" }\n"); len(diagnostics) != 1 || diagnostics[0].Code != "VX-P019" || diagnostics[0].Message != "struct literals in condition headers must be parenthesized" {
			t.Errorf("bare struct literal in %s header diagnostics = %+v, want one targeted VX-P019", test.name, diagnostics)
		}
		if _, diagnostics := parse(t, prefix+test.parenthesized+" }\n"); len(diagnostics) != 0 {
			t.Errorf("parenthesized struct literal in %s header failed: %+v", test.name, diagnostics)
		}
	}
	if _, diagnostics := parse(t, "module main\nstruct Empty {}\nfn check() { if (Empty) {} }\n"); len(diagnostics) != 0 {
		t.Fatalf("parenthesized type expression with an empty block was mistaken for an empty struct literal: %+v", diagnostics)
	}
}

func TestReturnNewlineEndsStatementUnlessParenthesized(t *testing.T) {
	program, diagnostics := parse(t, "module main\nfn split() -> i32 { return\n 42 }\nfn wrapped() -> i32 { return (\n 42\n) }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("return newline parsing diagnostics: %+v", diagnostics)
	}
	split := program.Declarations[0].(*Function).Body.Statements
	if len(split) != 2 {
		t.Fatalf("newline after return should start a second statement, got %#v", split)
	}
	ret, ok := split[0].(*ReturnStmt)
	if !ok || ret.Value != nil {
		t.Fatalf("bare return before newline = %#v, want return without a value", split[0])
	}
	wrapped := program.Declarations[1].(*Function).Body.Statements
	if len(wrapped) != 1 {
		t.Fatalf("parenthesized multiline return should remain one statement, got %#v", wrapped)
	}
	ret, ok = wrapped[0].(*ReturnStmt)
	if !ok || ret.Value == nil {
		t.Fatalf("parenthesized multiline return = %#v, want a return value", wrapped[0])
	}
}

func TestBlockOpeningBraceMustShareHeaderLine(t *testing.T) {
	cases := []struct{ name, source string }{
		{"function", "module main\nfn main()\n{}\n"},
		{"if", "module main\nfn main() { if true\n{} }\n"},
		{"else", "module main\nfn main() { if true {} else\n{} }\n"},
		{"while", "module main\nfn main() { while true\n{} }\n"},
		{"loop", "module main\nfn main() { loop\n{} }\n"},
		{"for", "module main\nfn main() { for value in [1]\n{} }\n"},
		{"match statement", "module main\nfn main() { match true\n{ true => {}, false => {} } }\n"},
		{"match arm", "module main\nfn main() { match true { true =>\n{}, false => {} } }\n"},
		{"if expression", "module main\nfn main() -> i32 { return if true\n{ 1 } else { 2 } }\n"},
		{"match expression", "module main\nfn main() -> i32 { return match true\n{ true => 1, false => 0 } }\n"},
		{"struct declaration", "module main\nstruct Item\n{}\n"},
		{"enum declaration", "module main\nenum Item\n{}\n"},
		{"interface declaration", "module main\ninterface Item\n{}\n"},
		{"impl declaration", "module main\nstruct Item {}\nimpl Item\n{}\n"},
	}
	for _, test := range cases {
		_, diagnostics := parse(t, test.source)
		if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P020" {
			t.Errorf("%s header diagnostics = %+v, want only one VX-P020", test.name, diagnostics)
		}
	}
}

func TestParserCarriesSourceIdentityIntoASTSpans(t *testing.T) {
	program, diagnostics := parse(t, "module main\nfn f() { missing }\n")
	if len(diagnostics) != 0 {
		t.Fatalf("parse diagnostics: %+v", diagnostics)
	}
	fn := program.Declarations[0].(*Function)
	if fn.Span.File != "test.vx" || fn.Body.Span.File != "test.vx" {
		t.Fatalf("source identity missing from AST spans: fn=%+v body=%+v", fn.Span, fn.Body.Span)
	}
}

func TestParserRecoversAfterMalformedStatement(t *testing.T) {
	program, diagnostics := parse(t, "module main\nfn f() {\n let = 1\n return 2\n}\n")
	if len(diagnostics) == 0 {
		t.Fatal("expected a syntax diagnostic")
	}
	if diagnostics[0].Code != "VX-P008" || diagnostics[0].Message != "expected binding name" {
		t.Fatalf("malformed binding diagnostic = %+v, want VX-P008 expected binding name", diagnostics[0])
	}
	if program == nil || len(program.Declarations) != 1 {
		t.Fatalf("parser failed to recover at declaration boundary: %#v", program)
	}
	fn, ok := program.Declarations[0].(*Function)
	if !ok || fn.Body == nil || len(fn.Body.Statements) != 2 {
		t.Fatalf("parser did not retain both statements around the error: %#v", program.Declarations[0])
	}
	ret, ok := fn.Body.Statements[1].(*ReturnStmt)
	if !ok {
		t.Fatalf("parser did not recover to the following return statement: %#v", fn.Body.Statements[1])
	}
	literal, ok := ret.Value.(*LiteralExpr)
	if !ok || literal.Text != "2" {
		t.Fatalf("recovered return value = %#v, want literal 2", ret.Value)
	}
}

func TestParserMissingExpressionPreservesStatementAndBlockBoundaries(t *testing.T) {
	cases := []struct {
		name, source string
		statements   int
	}{
		{"semicolon", "module main\nfn broken() { let value: i32 = ; return 3 }\nfn after() {}\n", 2},
		{"closing brace", "module main\nfn broken() { let value: i32 = }\nfn after() {}\n", 1},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			program, diagnostics := parse(t, test.source)
			if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P006" || diagnostics[0].Message != "expected expression" {
				t.Fatalf("missing expression diagnostics = %+v, want one VX-P006", diagnostics)
			}
			if len(program.Declarations) != 2 {
				t.Fatalf("following function was lost: %#v", program.Declarations)
			}
			broken, ok := program.Declarations[0].(*Function)
			if !ok || len(broken.Body.Statements) != test.statements {
				t.Fatalf("recovered function statements = %#v, want %d", program.Declarations[0], test.statements)
			}
			if function, ok := program.Declarations[1].(*Function); !ok || function.Name != "after" {
				t.Fatalf("declaration after malformed expression was lost: %#v", program.Declarations[1])
			}
		})
	}
}

func TestParserTopLevelRecoveryPreservesDeclarationKinds(t *testing.T) {
	program, diagnostics := parse(t, `module main
let malformed
const Kept: i32 = 1
type Alias = i32
struct Item {}
enum State { Ready }
interface Display {}
impl Item { fn value(self: Item) -> i32 { return 1 } }
fn after() {}
pub fn exported() {}
`)
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P001" {
		t.Fatalf("top-level recovery diagnostics = %+v, want one VX-P001", diagnostics)
	}
	if len(program.Declarations) != 8 {
		t.Fatalf("top-level recovery retained %d declarations, want 8: %#v", len(program.Declarations), program.Declarations)
	}
	if declaration, ok := program.Declarations[0].(*Constant); !ok || declaration.Name != "Kept" {
		t.Fatalf("recovery skipped the constant declaration: %#v", program.Declarations[0])
	}
	if _, ok := program.Declarations[1].(*TypeAlias); !ok {
		t.Fatalf("recovery skipped the type alias: %#v", program.Declarations[1])
	}
	if declaration, ok := program.Declarations[6].(*Function); !ok || declaration.Name != "after" {
		t.Fatalf("recovery did not retain the function after impl: %#v", program.Declarations[6])
	}
	if declaration, ok := program.Declarations[7].(*Function); !ok || !declaration.Public || declaration.Name != "exported" {
		t.Fatalf("recovery did not retain the public function: %#v", program.Declarations[7])
	}
}

func TestImplRecoveryStopsAtClosingBrace(t *testing.T) {
	program, diagnostics := parse(t, `module main
struct Item {}
impl Item {
    let malformed
}
const Kept: i32 = 1
fn after() {}
`)
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P001" {
		t.Fatalf("impl recovery diagnostics = %+v, want one VX-P001", diagnostics)
	}
	if len(program.Declarations) != 4 {
		t.Fatalf("impl recovery retained %d declarations, want 4: %#v", len(program.Declarations), program.Declarations)
	}
	if _, ok := program.Declarations[2].(*Constant); !ok {
		t.Fatalf("impl recovery consumed its close brace or following constant: %#v", program.Declarations)
	}
	if declaration, ok := program.Declarations[3].(*Function); !ok || declaration.Name != "after" {
		t.Fatalf("impl recovery did not retain following function: %#v", program.Declarations[3])
	}
}

func TestMissingFunctionBodyBraceRecoversAtNextDeclaration(t *testing.T) {
	program, diagnostics := parse(t, `module main
fn before() {}
fn broken() {
    if true {
        let value: i32 = 1
fn after() {}
const Kept: i32 = 2
`)
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P022" || diagnostics[0].Message != "expected '}' before next top-level declaration" {
		t.Fatalf("missing function brace diagnostics = %+v, want one VX-P022", diagnostics)
	}
	if len(program.Declarations) != 4 {
		t.Fatalf("missing-brace recovery retained %d declarations, want 4: %#v", len(program.Declarations), program.Declarations)
	}
	broken, ok := program.Declarations[1].(*Function)
	if !ok || broken.Name != "broken" || len(broken.Body.Statements) != 1 {
		t.Fatalf("malformed function body was not retained up to the boundary: %#v", program.Declarations[1])
	}
	conditional, ok := broken.Body.Statements[0].(*IfStmt)
	if !ok || len(conditional.Then.Statements) != 1 {
		t.Fatalf("nested block contents were not retained before recovery: %#v", broken.Body.Statements[0])
	}
	if after, ok := program.Declarations[2].(*Function); !ok || after.Name != "after" {
		t.Fatalf("following function was lost: %#v", program.Declarations[2])
	}
	if kept, ok := program.Declarations[3].(*Constant); !ok || kept.Name != "Kept" {
		t.Fatalf("following constant was lost: %#v", program.Declarations[3])
	}
}

func TestMissingFunctionBodyOpenerPreservesNextDeclaration(t *testing.T) {
	program, diagnostics := parse(t, `module main
fn broken()
fn after() {}
`)
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P008" || diagnostics[0].Message != "expected '{' to begin block" {
		t.Fatalf("missing function opener diagnostics = %+v, want one VX-P008", diagnostics)
	}
	if len(program.Declarations) != 2 {
		t.Fatalf("missing-opener recovery retained %d declarations, want 2: %#v", len(program.Declarations), program.Declarations)
	}
	if function, ok := program.Declarations[1].(*Function); !ok || function.Name != "after" {
		t.Fatalf("declaration after missing opener was lost: %#v", program.Declarations[1])
	}
}

func TestParsesOrPatternAlternativesForBothMatchForms(t *testing.T) {
	program, diagnostics := parse(t, `module main
enum State { Ready, Done, Other }
fn statement(value: State) { match value { State.Ready | State.Done => {}, State.Other => {} } }
fn expression(value: bool) -> i32 { return match value { true | false => 1 } }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("or-pattern parse diagnostics: %+v", diagnostics)
	}
	statement := program.Declarations[1].(*Function).Body.Statements[0].(*MatchStmt)
	if len(statement.Arms) != 3 || !statement.Arms[0].OrGroup || !statement.Arms[1].OrGroup {
		t.Fatalf("statement alternatives were not expanded as one group: %#v", statement.Arms)
	}
	expression := program.Declarations[2].(*Function).Body.Statements[0].(*ReturnStmt).Value.(*MatchExpr)
	if len(expression.Arms) != 2 || !expression.Arms[0].OrGroup || !expression.Arms[1].OrGroup {
		t.Fatalf("expression alternatives were not expanded as one group: %#v", expression.Arms)
	}
}

func TestNestedOrPatternAlternativesExpandAcrossTupleFields(t *testing.T) {
	program, diagnostics := parse(t, `module main
fn f(value: (bool, bool)) -> i32 { return match value { (false | true, false | true) => 1 } }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("nested or-pattern parse diagnostics: %+v", diagnostics)
	}
	function := program.Declarations[0].(*Function)
	match := function.Body.Statements[0].(*ReturnStmt).Value.(*MatchExpr)
	if len(match.Arms) != 4 {
		t.Fatalf("nested tuple alternatives expanded to %d arms, want 4", len(match.Arms))
	}
	for _, arm := range match.Arms {
		if !arm.OrGroup {
			t.Fatalf("expanded arm is missing its group marker: %+v", arm)
		}
	}
}

func TestNestedOrPatternAlternativesExpandAcrossNamedStructFields(t *testing.T) {
	program, diagnostics := parse(t, `module main
struct Inner { left: bool, right: bool }
struct Outer { inner: Inner }
fn f(value: Outer) -> i32 { return match value { Outer { inner: Inner { left: false | true, right: false | true } } => 1 } }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("nested struct-field or-pattern diagnostics: %+v", diagnostics)
	}
	function := program.Declarations[2].(*Function)
	match := function.Body.Statements[0].(*ReturnStmt).Value.(*MatchExpr)
	if len(match.Arms) != 4 {
		t.Fatalf("nested struct-field alternatives expanded to %d arms, want 4", len(match.Arms))
	}
	for _, arm := range match.Arms {
		if !arm.OrGroup {
			t.Fatalf("expanded struct-field arm is missing its group marker: %+v", arm)
		}
	}
}

func TestNestedOrPatternAlternativesExpandAcrossNamedEnumFields(t *testing.T) {
	program, diagnostics := parse(t, `module main
enum Message { Record { active: bool, code: i32 } }
fn f(value: Message) -> i32 { return match value { Message.Record { active: false | true, code: 7 | 8 } => 1 } }
`)
	if len(diagnostics) != 0 {
		t.Fatalf("named enum-field or-pattern diagnostics: %+v", diagnostics)
	}
	function := program.Declarations[1].(*Function)
	match := function.Body.Statements[0].(*ReturnStmt).Value.(*MatchExpr)
	if len(match.Arms) != 4 {
		t.Fatalf("named enum-field alternatives expanded to %d arms, want 4", len(match.Arms))
	}
	for _, arm := range match.Arms {
		pattern := arm.Pattern.(*StructLiteralExpr)
		if !arm.OrGroup || pattern.Fields[0].Name != "active" || pattern.Fields[1].Name != "code" {
			t.Fatalf("expanded named enum-field arm lost grouping or field names: %+v", arm)
		}
	}
}

func TestNestedOrPatternExpansionLimitHasTargetedDiagnostic(t *testing.T) {
	tupleType := strings.TrimSuffix(strings.Repeat("bool, ", 9), ", ")
	pattern := strings.TrimSuffix(strings.Repeat("false | true, ", 9), ", ")
	source := "module main\nfn f(value: (" + tupleType + ")) -> i32 { return match value { (" + pattern + ") => 0 } }\n"
	_, diagnostics := parse(t, source)
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P024" {
		t.Fatalf("over-limit nested or-pattern diagnostics = %+v, want targeted VX-P024", diagnostics)
	}
}

func TestNestedOrPatternExpansionLimitAppliesToNamedStructFields(t *testing.T) {
	var fields, patterns []string
	for index := 0; index < 9; index++ {
		name := fmt.Sprintf("field%d", index)
		fields = append(fields, name+": bool")
		patterns = append(patterns, name+": false | true")
	}
	source := "module main\nstruct Record { " + strings.Join(fields, ", ") + " }\n" +
		"fn f(value: Record) -> i32 { return match value { Record { " + strings.Join(patterns, ", ") + " } => 0 } }\n"
	_, diagnostics := parse(t, source)
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-P024" {
		t.Fatalf("over-limit named struct-field alternatives = %+v, want targeted VX-P024", diagnostics)
	}
}

func TestDeeplyNestedSourceHitsParserRecursionLimits(t *testing.T) {
	depth := 1024
	nestedInterpolationDepth := 520
	tests := []struct {
		name string
		src  string
		code string
	}{
		{
			name: "type",
			src:  "module main\nstruct Deep { value: " + strings.Repeat("[]", depth) + "i32 }\n",
			code: "VX-P002",
		},
		{
			name: "expression",
			src:  "module main\nfn f() { let value = " + strings.Repeat("(", depth) + "0" + strings.Repeat(")", depth) + " }\n",
			code: "VX-P005",
		},
		{
			name: "block",
			src:  "module main\nfn f() { " + strings.Repeat("if true { ", depth) + "0" + strings.Repeat(" }", depth) + " }\n",
			code: "VX-P003",
		},
		{
			name: "interpolation expression",
			src:  "module main\nfn f() { let value = f\"{ " + strings.Repeat("(", depth) + "0" + strings.Repeat(")", depth) + " }\" }\n",
			code: "VX-P005",
		},
		{
			name: "nested interpolation expressions",
			src:  "module main\nfn f() { let value = " + strings.Repeat(`f"{`, nestedInterpolationDepth) + "0" + strings.Repeat(`}"`, nestedInterpolationDepth) + " }\n",
			code: "VX-P005",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			file := source.New("deep.vx", []byte(test.src))
			tokens, lexicalDiagnostics := lexer.Lex(file)
			if len(lexicalDiagnostics) != 0 {
				t.Fatalf("unexpected lexer diagnostics: %+v", lexicalDiagnostics)
			}
			_, diagnostics := Parse(tokens)
			for _, diagnostic := range diagnostics {
				if diagnostic.Code == test.code {
					return
				}
			}
			t.Fatalf("deep nesting did not report %s: %+v", test.code, diagnostics)
		})
	}
}

func TestTypeNestingLimitDoesNotCountAncestorBlockDepth(t *testing.T) {
	depth := 300
	sourceText := "module main\nfn f() { " + strings.Repeat("if true { ", depth) + "let value: i32 = 0" + strings.Repeat(" }", depth) + " }\n"
	file := source.New("deep-block-type.vx", []byte(sourceText))
	tokens, lexicalDiagnostics := lexer.Lex(file)
	if len(lexicalDiagnostics) != 0 {
		t.Fatalf("unexpected lexer diagnostics: %+v", lexicalDiagnostics)
	}
	_, diagnostics := Parse(tokens)
	if len(diagnostics) != 0 {
		t.Fatalf("a shallow type inside nested blocks exceeded the type nesting limit: %+v", diagnostics)
	}
}

func TestExpressionTreeChainLimit(t *testing.T) {
	parseSource := func(expression string) []Diagnostic {
		file := source.New("expression-chain.vx", []byte("module main\nfn f() { let value = "+expression+" }\n"))
		tokens, lexicalDiagnostics := lexer.Lex(file)
		if len(lexicalDiagnostics) != 0 {
			t.Fatalf("unexpected lexer diagnostics: %+v", lexicalDiagnostics)
		}
		_, diagnostics := Parse(tokens)
		return diagnostics
	}
	if diagnostics := parseSource("0" + strings.Repeat(" + 0", maxExpressionChain)); len(diagnostics) != 0 {
		t.Fatalf("expression chain at the supported limit was rejected: %+v", diagnostics)
	}
	for _, expression := range []string{
		"0" + strings.Repeat(" + 0", maxExpressionChain+1),
		"root" + strings.Repeat(".field", maxExpressionChain+1),
	} {
		diagnostics := parseSource(expression)
		found := false
		for _, diagnostic := range diagnostics {
			if diagnostic.Code == "VX-P005" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("over-limit expression chain did not report VX-P005: %+v", diagnostics)
		}
	}
}
