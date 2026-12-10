package format

import (
	"bytes"
	"strings"
	"testing"

	"vex/compiler/lexer"
	"vex/compiler/parser"
	"vex/compiler/sema"
	"vex/compiler/source"
)

func TestFormatIsIdempotentAndSyntaxPreserving(t *testing.T) {
	input := []byte("module demo\n/// docs\nfn main(){var n:i32=1\nif n>0{n+=2}else{n=0}\nlet p=Point{x:n,y:3}\nlet values=[p.x,p.y]\n}\nstruct Point{x:i32,y:i32}\n")
	formatted, diagnostics := Format(source.New("demo.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("format diagnostics: %+v", diagnostics)
	}
	tokens, lexErrors := lexer.Lex(source.New("formatted.vx", formatted))
	if len(lexErrors) != 0 {
		t.Fatalf("formatted source lexer diagnostics: %+v\n%s", lexErrors, formatted)
	}
	if _, parseErrors := parser.Parse(tokens); len(parseErrors) != 0 {
		t.Fatalf("formatted source parser diagnostics: %+v\n%s", parseErrors, formatted)
	}
	formattedAgain, diagnostics := Format(source.New("demo.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("formatter is not idempotent: diagnostics=%+v\nfirst:\n%s\nsecond:\n%s", diagnostics, formatted, formattedAgain)
	}
	if !bytes.Contains(formatted, []byte("/// docs")) || !bytes.Contains(formatted, []byte("Point {")) {
		t.Fatalf("comments or literals were lost:\n%s", formatted)
	}
}

func TestFormatPreservesNeverFunctionResult(t *testing.T) {
	input := []byte("module main\nfn stop()->never{loop{}}\nfn main(){stop()}\n")
	formatted, diagnostics := Format(source.New("never.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("never type formatting diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(formatted, []byte("fn stop() -> never {")) {
		t.Fatalf("formatter changed or lost the never result type:\n%s", formatted)
	}
	formattedAgain, diagnostics := Format(source.New("never.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("never function formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formattedAgain)
	}
}

func TestFormatPreservesTextByteLengthCall(t *testing.T) {
	input := []byte("module text_bytes\nimport \"std/text\" as text\nfn size(value:str)->u64{return text.byte_length(value)}\n")
	formatted, diagnostics := Format(source.New("text-bytes.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("text byte-length formatting diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(formatted, []byte("text.byte_length(value)")) {
		t.Fatalf("formatter changed std.text call:\n%s", formatted)
	}
}

func TestFormatPreservesUnaryBitwiseNot(t *testing.T) {
	input := []byte("module bitwise\nfn invert(value:i32)->i32{return ~value}\nfn masked(value:i32)->i32{return ~(value&3)}\nfn propagated(value:Option<i32>)->i32{return value?&3}\n")
	formatted, diagnostics := Format(source.New("bitwise-not.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("bitwise-not format diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(formatted, []byte("return ~value")) {
		t.Fatalf("formatter changed unary bitwise-not syntax:\n%s", formatted)
	}
	if !bytes.Contains(formatted, []byte("return ~(value & 3)")) {
		t.Fatalf("formatter did not space binary '&' inside unary '~':\n%s", formatted)
	}
	if !bytes.Contains(formatted, []byte("return value? & 3")) {
		t.Fatalf("formatter did not classify '&' as binary after postfix '?':\n%s", formatted)
	}
	formattedAgain, diagnostics := Format(source.New("bitwise-not.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("bitwise-not formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formattedAgain)
	}
}

func TestFormatDistinguishesPrefixDereferenceFromMultiplyAndNegationFromSubtract(t *testing.T) {
	input := []byte("module spacing\nfn multiply(left:i32,right:i32)->i32{return left*right}\nfn dereference(value:ref i32)->i32{return *value}\nfn negate(value:i32)->i32{return -value}\nfn subtract(left:i32,right:i32)->i32{return left-right}\nfn addNegated(left:i32,right:i32)->i32{return left+-right}\nfn addDereferenced(left:i32,right:ref i32)->i32{return left+*right}\nfn invert(value:bool)->bool{return !value}\nfn andNot(left:bool,right:bool)->bool{return left&&!right}\n")
	formatted, diagnostics := Format(source.New("operator-spacing.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("operator spacing diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{
		"return left * right",
		"return *value",
		"return -value",
		"return left - right",
		"return left + -right",
		"return left + *right",
		"return !value",
		"return left && !right",
	} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("operator spacing missing %q:\n%s", want, formatted)
		}
	}
	formattedAgain, diagnostics := Format(source.New("operator-spacing.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("operator spacing formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formattedAgain)
	}
}

func TestFormatMixedConstructorMatchPatterns(t *testing.T) {
	input := []byte("module main\nenum Shade{Day,Night}\nfn classify(value:(bool,Shade,Option<bool>))->i32{return match value{(false,Shade.Day,None)=>0,(false,Shade.Day,Some(false))=>1,(false,Shade.Day,Some(true))=>2,(false,Shade.Night,_)=>3,(true,_,_)=>4}}\n")
	formatted, diagnostics := Format(source.New("match.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("mixed constructor patterns format diagnostics: %+v", diagnostics)
	}
	tokens, lexErrors := lexer.Lex(source.New("formatted.vx", formatted))
	parsed, parseErrors := parser.Parse(tokens)
	if len(lexErrors) != 0 || len(parseErrors) != 0 {
		t.Fatalf("formatted match does not parse: lex=%+v parse=%+v\n%s", lexErrors, parseErrors, formatted)
	}
	_, semaDiagnostics := sema.Check(parsed)
	if len(semaDiagnostics) != 0 {
		t.Fatalf("formatted match changes semantic diagnostics: %+v\n%s", semaDiagnostics, formatted)
	}
	formattedAgain, diagnostics := Format(source.New("formatted.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("mixed constructor formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formattedAgain)
	}
}

func TestFormatPreservesEnumPayloadLiteralPatterns(t *testing.T) {
	input := []byte("module demo\nenum Maybe { None, Some(i32) }\nfn get(value: Maybe) -> i32 { return match value { Maybe.None => 0, Maybe.Some(7) => 7, Maybe.Some(other) => other } }\n")
	formatted, diagnostics := Format(source.New("payload-pattern.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("format diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(formatted, []byte("Maybe.Some(7)")) {
		t.Fatalf("formatted output lost positional payload literal:\n%s", formatted)
	}
	formattedAgain, diagnostics := Format(source.New("payload-pattern.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("formatter is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatPreservesQualifiedGenericEnumVariants(t *testing.T) {
	input := []byte("module generic_variant\nenum Box<T>{Value(T),Empty}\nfn make()->Box<i32>{return Box.Value(7)}\nfn read(value:Box<i32>)->i32{return match value{Box.Value(item)=>item,Box.Empty=>0}}\n")
	formatted, diagnostics := Format(source.New("generic-variant.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("generic enum formatting diagnostics: %+v", diagnostics)
	}
	tokens, lexErrors := lexer.Lex(source.New("formatted.vx", formatted))
	parsed, parseErrors := parser.Parse(tokens)
	if len(lexErrors) != 0 || len(parseErrors) != 0 {
		t.Fatalf("formatted generic enum does not parse: lex=%+v parse=%+v\n%s", lexErrors, parseErrors, formatted)
	}
	if _, diagnostics := sema.Check(parsed); len(diagnostics) != 0 {
		t.Fatalf("formatted generic enum changes semantic validity: %+v\n%s", diagnostics, formatted)
	}
	if !bytes.Contains(formatted, []byte("Box.Value(7)")) || !bytes.Contains(formatted, []byte("Box.Value(item)")) {
		t.Fatalf("formatter lost qualified generic enum variants:\n%s", formatted)
	}
	formattedAgain, diagnostics := Format(source.New("formatted.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("generic variant formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formattedAgain)
	}
}

func TestFormatPreservesMutableSliceReadCall(t *testing.T) {
	input := []byte("module reader\nimport \"std/io\" as input\nfn read(buffer:[] mut byte)->Result<u64,i32>{return input.read_some(buffer)}\n")
	formatted, diagnostics := Format(source.New("io-read-some.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("io.read_some formatting diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(formatted, []byte("buffer: []mut byte")) || !bytes.Contains(formatted, []byte("input.read_some(buffer)")) {
		t.Fatalf("formatter lost mutable slice capability or explicit input call:\n%s", formatted)
	}
	again, diagnostics := Format(source.New("formatted.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("io.read_some formatting is not idempotent: %+v\n%s", diagnostics, again)
	}
}

func TestFormatPreservesExplicitIOWriteAllCalls(t *testing.T) {
	input := []byte("module writer\nimport \"std/io\" as output\nfn write(text:str)->Result<void,i32>{return output.write_all(text)}\n")
	formatted, diagnostics := Format(source.New("io-write-all.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("io.write_all formatting diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(formatted, []byte("output.write_all(text)")) {
		t.Fatalf("formatter lost explicit output call:\n%s", formatted)
	}
	again, diagnostics := Format(source.New("formatted.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("io.write_all formatting is not idempotent: %+v\n%s", diagnostics, again)
	}
}

func TestFormatPreservesExplicitIOWriteAllStderrCalls(t *testing.T) {
	input := []byte("module writer\nimport \"std/io\" as output\nfn write(text:str)->Result<void,i32>{return output.write_all_stderr(text)}\n")
	formatted, diagnostics := Format(source.New("io-write-all-stderr.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("io.write_all_stderr formatting diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(formatted, []byte("output.write_all_stderr(text)")) {
		t.Fatalf("formatter lost explicit stderr destination:\n%s", formatted)
	}
	again, diagnostics := Format(source.New("formatted.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("io.write_all_stderr formatting is not idempotent: %+v\n%s", diagnostics, again)
	}
}

func TestFormatPreservesExplicitIOWriteAllBytesCall(t *testing.T) {
	input := []byte("module writer\nimport \"std/io\" as output\nfn write(bytes:[]byte)->Result<void,i32>{return output.write_all_bytes(bytes)}\n")
	formatted, diagnostics := Format(source.New("io-write-all-bytes.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("io.write_all_bytes formatting diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(formatted, []byte("output.write_all_bytes(bytes)")) || !bytes.Contains(formatted, []byte("bytes: [] byte")) {
		t.Fatalf("formatter lost explicit byte output call or slice type:\n%s", formatted)
	}
	again, diagnostics := Format(source.New("formatted.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("io.write_all_bytes formatting is not idempotent: %+v\n%s", diagnostics, again)
	}
}

func TestFormatPreservesExplicitFSRemoveFileCall(t *testing.T) {
	input := []byte("module filesystem\nimport \"std/fs\" as fs\nfn remove(path: []byte) -> Result<void, i32> { return fs.remove_file(path) }\n")
	formatted, diagnostics := Format(source.New("fs-remove-file.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("Format diagnostics: %+v", diagnostics)
	}
	want := "module filesystem\nimport \"std/fs\" as fs\nfn remove(path: [] byte) -> Result<void, i32> {\n    return fs.remove_file(path)\n}\n"
	if string(formatted) != want {
		t.Fatalf("Format = %q, want %q", formatted, want)
	}
	again, diagnostics := Format(source.New("fs-remove-file.vx", formatted))
	if len(diagnostics) != 0 || string(again) != want {
		t.Fatalf("second Format = %q, diagnostics=%+v", again, diagnostics)
	}
}

func TestFormatPreservesExplicitOSArgumentCalls(t *testing.T) {
	input := []byte("module os_demo\nimport \"std/os\" as process\nfn count()->u64{return process.argument_count()}\nfn get(index:u64)->Option<[]byte>{return process.argument(index)}\nfn env(name:[]byte)->Option<[]byte>{return process.environment(name)}\n")
	formatted, diagnostics := Format(source.New("os-arguments.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("std.os formatting diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"process.argument_count()", "process.argument(index)", "process.environment(name)", "Option<[] byte>"} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("formatter lost explicit std.os form %q:\n%s", want, formatted)
		}
	}
	again, diagnostics := Format(source.New("formatted.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("std.os formatting is not idempotent: %+v\n%s", diagnostics, again)
	}
}

func TestFormatPreservesExplicitTimeClockCalls(t *testing.T) {
	input := []byte("module clocks\nimport \"std/time\" as clock\nfn sample()->i64{return clock.monotonic_ns()+clock.wall_time_ns()}\nfn pause()->Result<void,i32>{return clock.sleep_ns(1000000u64)}\n")
	formatted, diagnostics := Format(source.New("time.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("time call formatting diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"clock.monotonic_ns()", "clock.wall_time_ns()", "clock.sleep_ns(1000000u64)"} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("formatted output lost explicit clock call %q:\n%s", want, formatted)
		}
	}
	formattedAgain, diagnostics := Format(source.New("formatted.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("time call formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formattedAgain)
	}
}

func TestFormatPreservesExplicitTimeDurationCalls(t *testing.T) {
	input := []byte("module time_api\nimport \"std/time\" as clock\nfn make(ns:u64)->clock.Duration{return clock.duration_ns(ns)}\nfn add(a:clock.Duration,b:clock.Duration)->Option<clock.Duration>{return clock.duration_add(a,b)}\nfn pause(d:clock.Duration)->Result<void,i32>{return clock.sleep(d)}\n")
	formatted, diagnostics := Format(source.New("time-duration.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("time Duration formatting diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"clock.Duration", "clock.duration_ns(ns)", "clock.duration_add(a, b)", "clock.sleep(d)"} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("formatted output lost %q:\n%s", want, formatted)
		}
	}
	again, diagnostics := Format(source.New("formatted.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("time Duration formatting is not idempotent: %+v\n%s", diagnostics, again)
	}
}

func TestFormatPreservesTupleBindingPatterns(t *testing.T) {
	input := []byte("module demo\nfn sum(pair:(i32,(i32,bool)))->i32{let(left,(right,_))=pair\nreturn left+right}\n")
	formatted, diagnostics := Format(source.New("tuple-binding.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("format diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(formatted, []byte("let (left, (right, _)) = pair")) {
		t.Fatalf("formatted tuple binding missing:\n%s", formatted)
	}
	formattedAgain, diagnostics := Format(source.New("tuple-binding.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("formatter is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatKeepsGenericAngleBracketsTight(t *testing.T) {
	input := []byte("module demo\ntype Nested=Option<Option<i32>>\nfn identity<T>(value:T)->T{return value}\nfn read(value:Result<i32,str>)->Option<i32>{return Some(1)}\nfn main(){let value=identity::<Option<i32>>(1)}\n")
	formatted, diagnostics := Format(source.New("generic.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("generic format diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"Option<Option<i32>>", "fn identity<T>(value: T) -> T", "identity::<Option<i32>>", "value: Result<i32, str>", "-> Option<i32>"} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("formatted generic syntax missing %q:\n%s", want, formatted)
		}
	}
}

func TestFormatPreservesBoundedFunctionGenericParameters(t *testing.T) {
	input := []byte("module demo\nfn render<T:Display+Debug,U:Printable>(value:T,other:U)->T{return value}\n")
	formatted, diagnostics := Format(source.New("bounded-generics.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("bounded generic formatting diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(formatted, []byte("fn render<T: Display + Debug, U: Printable>(value: T, other: U) -> T")) {
		t.Fatalf("formatter changed or dropped generic function bounds:\n%s", formatted)
	}
	formattedAgain, diagnostics := Format(source.New("bounded-generics.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("bounded generic formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formattedAgain)
	}
}

func TestFormatCheckedCastKeepsExplicitGenericCallSyntax(t *testing.T) {
	input := []byte("module main\nfn main(){let value:Option<i32> = checked_cast::<i32>(1i64)}\n")
	formatted, diagnostics := Format(source.New("checked-cast.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("checked_cast formatting diagnostics: %+v", diagnostics)
	}
	if !strings.Contains(string(formatted), "checked_cast::<i32>(1i64)") {
		t.Fatalf("formatter changed explicit checked_cast type arguments:\n%s", formatted)
	}
	formattedAgain, diagnostics := Format(source.New("checked-cast.vx", formatted))
	if len(diagnostics) != 0 || string(formattedAgain) != string(formatted) {
		t.Fatalf("checked_cast formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formattedAgain)
	}
}

func TestFormatRejectsGenericCallMissingTurbofishWithoutOutput(t *testing.T) {
	input := []byte("module main\nfn identity<T>(value: T) -> T { return value }\nfn use() -> i32 { return identity<i32>(42) }\n")
	formatted, diagnostics := Format(source.New("generic-call.vx", input))
	if len(formatted) != 0 || len(diagnostics) != 1 || diagnostics[0].Code != "VX-P023" {
		t.Fatalf("formatter result=%q diagnostics=%+v; want no output and targeted generic-call diagnostic", formatted, diagnostics)
	}
}

func TestFormatRejectsBareCRWithoutRewriting(t *testing.T) {
	input := []byte("module main\rfn main() {}\n")
	formatted, diagnostics := Format(source.New("bare-cr.vx", input))
	if formatted != nil || len(diagnostics) != 1 || diagnostics[0].Code != "VX-L012" {
		t.Fatalf("bare-CR formatter result=%q diagnostics=%+v; want no output and one VX-L012", formatted, diagnostics)
	}
}

func TestFormatPreservesGenericStructLiteralSyntax(t *testing.T) {
	input := []byte("module demo\nstruct Box<T>{value:T}\nfn make()->Box<i32>{return Box::<i32>{value:1}}\n")
	formatted, diagnostics := Format(source.New("generic-struct.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("format diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"struct Box<T>", "Box::<i32> {", "value: 1"} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("formatted generic struct syntax missing %q:\n%s", want, formatted)
		}
	}
	formattedAgain, diagnostics := Format(source.New("generic-struct.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("formatter is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatPreservesInterpolatedStringSyntax(t *testing.T) {
	input := []byte(`module demo
fn main(){let text=f"value={{ {42} }} and {"quoted"}"}
`)
	formatted, diagnostics := Format(source.New("interpolation.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("interpolation format diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{`f"value={{ {42} }} and {"quoted"}"`} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("formatted interpolation missing %q:\n%s", want, formatted)
		}
	}
	formattedAgain, diagnostics := Format(source.New("interpolation.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("interpolation formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatPreservesRecursiveNamedEnumPayloadPatterns(t *testing.T) {
	input := []byte(`module named_enum_pattern_format
struct Point{x:i32}
enum Status{Count(i32),Off}
enum Message{Record{enabled:bool,point:Point,sample:(bool,Status)}}
fn chooseValue(message:Message)->bool{return match message{Message.Record{enabled:false|true,point:Point{x:7},sample:(true,Status.Count(count))}=>count==3,_=>false}}
`)
	formatted, diagnostics := Format(source.New("named-enum-pattern.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("named enum pattern format diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"Message.Record {", "enabled: false | true", "point: Point {", "x: 7", "Status.Count(count)"} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("formatted recursive named enum pattern missing %q:\n%s", want, formatted)
		}
	}
	again, diagnostics := Format(source.New("named-enum-pattern.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("recursive named enum pattern formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, again)
	}
}

func TestFormatPreservesCustomDisplayInterpolation(t *testing.T) {
	input := []byte(`module display
interface Display { fn display(self: ref Self) -> str }
struct Point { x:i32 }
impl Point { fn display(self: ref Point) -> str { return "point" } }
fn render(point:Point)->str{return f"value={point}"}
`)
	formatted, diagnostics := Format(source.New("display.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("custom Display format diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"interface Display {", "fn display(self: ref Self) -> str", `return f"value={point}"`} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("formatted custom Display source missing %q:\n%s", want, formatted)
		}
	}
	formattedAgain, diagnostics := Format(source.New("display.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("custom Display formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formattedAgain)
	}
}

func TestFormatAddsTrailingCommasToMultilineGenericLists(t *testing.T) {
	input := []byte("module demo\nfn combine<A,\n B,>(left: A, right: B) -> (A, B) { return (left, right) }\nfn call() { combine::<i32,\n str>(1, \"value\") }\n")
	formatted, diagnostics := Format(source.New("multiline-generics.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("multiline generic formatting diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"fn combine<\n    A,\n    B,\n>", "combine::<\n        i32,\n        str,\n    >("} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("multiline generic formatting missing %q:\n%s", want, formatted)
		}
	}
	formattedAgain, diagnostics := Format(source.New("multiline-generics.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("multiline generic formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
	invalid := []byte("module demo\nfn call() { combine::<i32\n, str>(1, \"value\") }\n")
	if output, diagnostics := Format(source.New("invalid-multiline-generics.vx", invalid)); len(diagnostics) == 0 || output != nil {
		t.Fatalf("formatter must reject a newline before a generic-list comma, got output %q and diagnostics %+v", output, diagnostics)
	}
	invalid = []byte("module demo\nfn invalid<T,, U>(value: T) -> T { return value }\n")
	if output, diagnostics := Format(source.New("invalid-generic-parameters.vx", invalid)); len(diagnostics) == 0 || output != nil {
		t.Fatalf("formatter must reject duplicate generic parameter commas, got output %q and diagnostics %+v", output, diagnostics)
	}
}

func TestFormatPreservesIntegerRangePatterns(t *testing.T) {
	input := []byte("module demo\nfn classify(value:i32)->i32{return match value{0..10=>1,10..=20=>2,_=>3}}\n")
	formatted, diagnostics := Format(source.New("range-pattern.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("range pattern formatting diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"0..10 => 1", "10..=20 => 2"} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("formatted range pattern missing %q:\n%s", want, formatted)
		}
	}
	again, diagnostics := Format(source.New("range-pattern.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("range pattern formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, again)
	}
}

func TestFormatMultilineGenericTypeArguments(t *testing.T) {
	input := []byte("module demo\ntype Pair = Result<\n i32,\n str,\n>\n")
	formatted, diagnostics := Format(source.New("multiline-generic-type.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("multiline generic type formatting diagnostics: %+v", diagnostics)
	}
	want := "type Pair = Result<\n    i32,\n    str,\n>"
	if !bytes.Contains(formatted, []byte(want)) {
		t.Fatalf("multiline generic type arguments were not laid out with a trailing comma:\n%s", formatted)
	}
	formattedAgain, diagnostics := Format(source.New("multiline-generic-type.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("multiline generic type formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatMultilineInnerGenericWithSharedCloser(t *testing.T) {
	input := []byte("module demo\ntype Nested = Option<Result<\n i32,\n str,\n>>\n")
	formatted, diagnostics := Format(source.New("nested-generic-type.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("nested generic type formatting diagnostics: %+v", diagnostics)
	}
	want := "Option<Result<\n    i32,\n    str,\n>>"
	if !bytes.Contains(formatted, []byte(want)) {
		t.Fatalf("unique multiline generic list sharing `>>` was not laid out:\n%s", formatted)
	}
	formattedAgain, diagnostics := Format(source.New("nested-generic-type.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("nested generic formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
	ambiguous := []byte("module demo\ntype Nested = Pair<i32, Result<\n str,\n bool,\n>>\n")
	compact, diagnostics := Format(source.New("ambiguous-nested-generic-type.vx", ambiguous))
	if len(diagnostics) != 0 {
		t.Fatalf("shared generic closer formatting diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(compact, []byte("Pair<i32, Result<str, bool,>>")) {
		t.Fatalf("formatter should keep multiple lists sharing `>>` compact:\n%s", compact)
	}
}

func TestFormatMatchExpressionBlockArms(t *testing.T) {
	input := []byte("module demo\nenum State { Ready, Done }\nfn choose(state: State) -> i32 { return match state { State.Ready => { let selected: i32 = 1; selected }, State.Done => { 0 } } }\n")
	formatted, diagnostics := Format(source.New("match-blocks.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("match block format diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(formatted, []byte("State.Ready => {")) || !bytes.Contains(formatted, []byte("selected")) {
		t.Fatalf("formatted source lost block-valued match arm:\n%s", formatted)
	}
	formattedAgain, diagnostics := Format(source.New("match-blocks.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("match block formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
	invalid := []byte("module demo\nenum State { Ready, Done }\nfn choose(state: State) -> i32 { return match state { State.Ready => { 1; }, State.Done => 0 } }\n")
	if output, diagnostics := Format(source.New("invalid-match-block.vx", invalid)); output != nil || len(diagnostics) != 1 || diagnostics[0].Code != "VX-P013" {
		t.Fatalf("formatter should refuse a match block without a trailing value, output=%q diagnostics=%+v", output, diagnostics)
	}
}

func TestFormatPreservesFunctionPointerTypes(t *testing.T) {
	input := []byte("module demo\nfn invoke(f:fn(i32)->i32,value:i32)->i32{return f(value)}\n")
	formatted, diagnostics := Format(source.New("function-pointer.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("function pointer format diagnostics: %+v", diagnostics)
	}
	tokens, lexErrors := lexer.Lex(source.New("function-pointer-formatted.vx", formatted))
	if len(lexErrors) != 0 {
		t.Fatalf("formatted function pointer lexer diagnostics: %+v\n%s", lexErrors, formatted)
	}
	if _, parseErrors := parser.Parse(tokens); len(parseErrors) != 0 {
		t.Fatalf("formatted function pointer parser diagnostics: %+v\n%s", parseErrors, formatted)
	}
	formattedAgain, diagnostics := Format(source.New("function-pointer.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("function pointer formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatMultilineFunctionTypeParameters(t *testing.T) {
	input := []byte("module demo\ntype Callback = fn(\n i32,\n str,\n) -> bool\n")
	formatted, diagnostics := Format(source.New("multiline-function-type.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("multiline function type formatting diagnostics: %+v", diagnostics)
	}
	want := "type Callback = fn(\n    i32,\n    str,\n) -> bool"
	if !bytes.Contains(formatted, []byte(want)) {
		t.Fatalf("multiline function type parameters were not formatted:\n%s", formatted)
	}
	formattedAgain, diagnostics := Format(source.New("multiline-function-type.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("multiline function type formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatTupleTypesAndValues(t *testing.T) {
	input := []byte("module demo\ntype Pair=(i32,str)\ntype One=(i32,)\nfn pair()->Pair{return (1,\"x\")}\nfn one()->One{return (1,)}\nfn multiline(value: (i32,\nstr)) -> (i32,\nstr) { return value }\nfn read(pair:(i32,str))->str{return match pair{(number,text)=>text}}\n")
	formatted, diagnostics := Format(source.New("tuple.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("tuple format diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(formatted, []byte("(i32, str)")) || !bytes.Contains(formatted, []byte("(i32,)")) || !bytes.Contains(formatted, []byte("return (1, \"x\")")) || !bytes.Contains(formatted, []byte("return (1,)")) || !bytes.Contains(formatted, []byte("(number, text)")) {
		t.Fatalf("tuple syntax not formatted correctly:\n%s", formatted)
	}
	for _, want := range []string{"value: (\n    i32,\n    str,\n)", "-> (\n    i32,\n    str,\n)"} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("multiline tuple type was not formatted with a trailing comma, missing %q:\n%s", want, formatted)
		}
	}
	again, diagnostics := Format(source.New("tuple.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("tuple formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatInterfaceSignatures(t *testing.T) {
	input := []byte("module demo\ninterface Display{fn display(self:ref Self)->str\nfn reset(self:ref mut Self)}\n")
	formatted, diagnostics := Format(source.New("interface.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("interface formatting diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"interface Display {", "fn display(self: ref Self) -> str", "fn reset(self: ref mut Self)"} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("formatted interface missing %q:\n%s", want, formatted)
		}
	}
}

func TestFormatInherentImplMethods(t *testing.T) {
	input := []byte("module demo\nstruct Counter{}\nimpl Counter{pub fn current(self:ref Counter)->i32{return 7}}\n")
	formatted, diagnostics := Format(source.New("impl.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("impl formatting diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"impl Counter {", "pub fn current(self: ref Counter) -> i32", "return 7"} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("formatted impl missing %q:\n%s", want, formatted)
		}
	}
}

func TestFormatBareSelfReceiver(t *testing.T) {
	input := []byte("module demo\nstruct Counter{}\nimpl Counter{fn current(self)->i32{return 1}}\n")
	formatted, diagnostics := Format(source.New("bare-self.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("bare self formatting diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(formatted, []byte("fn current(self) -> i32")) {
		t.Fatalf("formatter changed the bare receiver spelling:\n%s", formatted)
	}
}

func TestFormatRefExpressionForms(t *testing.T) {
	input := []byte("module demo\nstruct Box{value:i32}\nfn refs(box:ref mut Box){let readOnly=ref box.value;let writable=ref mut box.value;let address=&box.value;let writableAddress=&mut box.value}\n")
	formatted, diagnostics := Format(source.New("refs.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("ref expression formatting diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"ref box.value", "ref mut box.value", "&box.value", "&mut box.value"} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("formatted output omitted %q:\n%s", want, formatted)
		}
	}
	formattedAgain, diagnostics := Format(source.New("refs.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("ref formatter is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatPreservesDraftStatementTerminatorBoundaries(t *testing.T) {
	input := []byte("module demo\nfn result() -> Result<i32, i32> { let value = Ok(42)?\nreturn value }\nfn loop_body() { loop { if true { break }\ncontinue } }\n")
	formatted, diagnostics := Format(source.New("terminators.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("statement terminator formatting diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"Ok(42)?\n", "break\n", "continue\n", "return value"} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("formatter lost terminator boundary %q:\n%s", want, formatted)
		}
	}
	tokens, lexDiagnostics := lexer.Lex(source.New("terminators.vx", formatted))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("formatted source lexer diagnostics: %+v\n%s", lexDiagnostics, formatted)
	}
	if _, parseDiagnostics := parser.Parse(tokens); len(parseDiagnostics) != 0 {
		t.Fatalf("formatted source parser diagnostics: %+v\n%s", parseDiagnostics, formatted)
	}
	formattedAgain, diagnostics := Format(source.New("terminators.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("terminator formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formattedAgain)
	}
}

func TestFormatClosureExpression(t *testing.T) {
	input := []byte("module demo\nfn main(){let add=fn(value:i32)->i32{value+1};let identity=fn(value){value}}\n")
	formatted, diagnostics := Format(source.New("closure.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("closure formatting diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"fn(value: i32) -> i32 {", "fn(value) {", "value + 1"} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("formatted closure omitted %q:\n%s", want, formatted)
		}
	}
	formattedAgain, diagnostics := Format(source.New("closure.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("closure formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatRejectsMalformedClosure(t *testing.T) {
	formatted, diagnostics := Format(source.New("bad-closure.vx", []byte("module demo\nfn main(){let f=fn(x:i32 -> i32{x}}\n")))
	if len(formatted) != 0 || len(diagnostics) == 0 {
		t.Fatalf("malformed closure formatting = %q, %+v; want no output and diagnostics", formatted, diagnostics)
	}
}

func TestFormatTestingAssertCall(t *testing.T) {
	input := []byte("module demo\nimport \"std/testing\"\nfn main(){testing.assert(1<2)}\n")
	formatted, diagnostics := Format(source.New("testing.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("testing.assert formatting diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(formatted, []byte("testing.assert(1 < 2)")) {
		t.Fatalf("testing.assert call formatted incorrectly:\n%s", formatted)
	}
	formattedAgain, diagnostics := Format(source.New("testing.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("testing.assert formatter is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatNestedStructPatterns(t *testing.T) {
	input := []byte("module demo\nstruct Inner{x:i32,flag:bool}\nstruct Outer{inner:Inner,label:str}\nfn value(item:Outer)->i32{return match item{Outer{inner:Inner{value:value,flag:_},label:_}=>value}}\n")
	formatted, diagnostics := Format(source.New("nested-pattern.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("nested struct pattern format diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"inner: Inner {", "value: value", "flag: _", "label: _"} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("formatted nested pattern missing %q:\n%s", want, formatted)
		}
	}
}

func TestFormatLocalStructBindingPatterns(t *testing.T) {
	input := []byte("module demo\nstruct Inner{coordinates:(i32,bool),active:bool}\nstruct Record{inner:Inner,label:str}\nfn value(record:Record)->i32{let Record{label:_,inner:Inner{active:_,coordinates:(code,_)}}=record;return code}\n")
	formatted, diagnostics := Format(source.New("struct-binding.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("local struct binding format diagnostics: %+v\n%s", diagnostics, formatted)
	}
	for _, want := range []string{"let Record {", "inner: Inner {", "coordinates: (code, _)", "label: _"} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("formatted local binding missing %q:\n%s", want, formatted)
		}
	}
	formattedAgain, diagnostics := Format(source.New("struct-binding.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("local struct binding formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatNestedOrPatternsInNamedStructFields(t *testing.T) {
	input := []byte(`module demo
struct Inner { value:i32, active:bool }
struct Outer { inner:Inner }
fn value(item:Outer)->i32{return match item{Outer{inner:Inner{value:number,active:false}|Inner{value:number,active:true}}=>number}}
`)
	formatted, diagnostics := Format(source.New("nested-struct-or.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("nested struct-field or-pattern format diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(formatted, []byte("} | Inner {")) || !bytes.Contains(formatted, []byte("active: false")) || !bytes.Contains(formatted, []byte("active: true")) {
		t.Fatalf("formatted output lost or-pattern inside named field:\n%s", formatted)
	}
	again, diagnostics := Format(source.New("nested-struct-or.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("nested struct-field or-pattern formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatNestedOrPatternsInNamedEnumFields(t *testing.T) {
	input := []byte(`module demo
enum Message { Record { active: bool, value: i32 } }
fn read(item: Message) -> i32 {
    return match item {
        Message.Record { active: false | true, value: 7 | 8 } => 1,
    }
}
`)
	formatted, diagnostics := Format(source.New("named-enum-or.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("named enum-field or-pattern format diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(formatted, []byte("active: false | true")) || !bytes.Contains(formatted, []byte("value: 7 | 8")) {
		t.Fatalf("formatted named enum-field or-pattern lost alternatives:\n%s", formatted)
	}
	again, diagnostics := Format(source.New("named-enum-or.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("named enum-field or-pattern formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatNestedTuplePatterns(t *testing.T) {
	input := []byte(`module demo
fn read(pair: (i32, (str, bool))) -> str {
    return match pair {
        (number, (text, _)) => text,
        (_, (_, _)) => "",
    }
}
`)
	formatted, diagnostics := Format(source.New("nested-tuple-pattern.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("nested tuple pattern format diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"(number, (text, _)) => text", "(_, (_, _)) => \"\""} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("formatted nested tuple pattern missing %q:\n%s", want, formatted)
		}
	}
	again, diagnostics := Format(source.New("nested-tuple-pattern.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("nested tuple pattern formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
	invalid := []byte("module demo\nfn bad(pair: (i32, (str, bool))) -> str { return match pair { (number, (text, _ ) => text } }\n")
	if output, diagnostics := Format(source.New("invalid-nested-tuple-pattern.vx", invalid)); len(diagnostics) == 0 || output != nil {
		t.Fatalf("malformed nested tuple pattern was formatted: output=%q diagnostics=%+v", output, diagnostics)
	}
}

func TestFormatMatchGuardsOrPatternsAndPayloads(t *testing.T) {
	input := []byte(`module demo
enum State { Count(i32), Other(i32), Off }
fn value(state: State) -> i32 {
    return match state {
        State.Count(count) | State.Other(count) if count > 0 => count,
        State.Count(_) | State.Other(_) => 0,
        State.Off => 0,
    }
}
`)
	formatted, diagnostics := Format(source.New("match-patterns.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("match pattern formatting diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{
		"State.Count(count) | State.Other(count) if count > 0 => count",
		"State.Count(_) | State.Other(_) => 0",
		"State.Off => 0",
	} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("formatted match omitted %q:\n%s", want, formatted)
		}
	}
	again, diagnostics := Format(source.New("match-patterns.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("match pattern formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatPreservesCommentsAroundMatchArms(t *testing.T) {
	input := []byte(`module demo
enum State { Count(i32), Other(i32), Off }
/// Returns the selected count.
fn value(state: State) -> i32 {
    return match state { // inspect each state
        // Positive counts use the guard.
        State.Count(count) if count > 0 => count,
        /// The other variant keeps its payload.
        State.Other(count) => count,
        State.Off => 0, // no count is present
    }
}
`)
	formatted, diagnostics := Format(source.New("match-comments.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("match comment formatting diagnostics: %+v", diagnostics)
	}
	for _, comment := range []string{
		"/// Returns the selected count.",
		"// inspect each state",
		"// Positive counts use the guard.",
		"/// The other variant keeps its payload.",
		"// no count is present",
	} {
		if !bytes.Contains(formatted, []byte(comment)) {
			t.Errorf("formatter dropped comment %q:\n%s", comment, formatted)
		}
	}
	again, diagnostics := Format(source.New("match-comments.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("commented match formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatAddsTrailingCommasToMultilineCallArrayAndTupleLists(t *testing.T) {
	input := []byte("module demo\nfn pair(left: i32, right: i32) -> i32 { return left + right }\nfn parameters(\n left: i32,\n right: i32\n) -> i32 { return left + right }\nfn values() -> [2]i32 { return [\n 1,\n 2\n] }\nfn call() -> i32 { return pair(\n 1,\n 2\n) }\nfn tuple() -> (i32, i32) { return (\n 1,\n 2\n) }\nfn nested() -> i32 { return pair(pair(1, 2),\n 3) }\nfn commented() -> i32 { return pair(\n 1, // first argument\n 2 // last argument\n) }\nfn grouped() -> i32 { return (\n 1\n) }\nfn index(items: [2]i32) -> i32 { return items[\n 0\n] }\n")
	formatted, diagnostics := Format(source.New("multiline-lists.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("multiline list formatting diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"1,\n        2,\n    ]", "1,\n        2,\n    )", "pair(\n        pair(1, 2),\n        3,\n    )", "fn parameters(\n    left: i32,\n    right: i32,\n)", "2, // last argument", "fn values() -> [2] i32", "return (1)", "return items[0]"} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("multiline list missing trailing comma pattern %q:\n%s", want, formatted)
		}
	}
	again, diagnostics := Format(source.New("multiline-lists.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("multiline list formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatWrapsWideCallArrayAndTupleLists(t *testing.T) {
	input := []byte("module demo\nfn combineWithALongFunctionName(first: i32, second: i32, third: i32) -> i32 { return first + second + third }\nfn wide(firstArgumentWithExtremelyLongIdentifierName: i32, secondArgumentWithExtremelyLongIdentifierName: i32, thirdArgumentWithExtremelyLongIdentifierName: i32) {\n let result = combineWithALongFunctionName(firstArgumentWithExtremelyLongIdentifierName, secondArgumentWithExtremelyLongIdentifierName, thirdArgumentWithExtremelyLongIdentifierName)\n let values = [firstArgumentWithExtremelyLongIdentifierName, secondArgumentWithExtremelyLongIdentifierName, thirdArgumentWithExtremelyLongIdentifierName]\n let tuple = (firstArgumentWithExtremelyLongIdentifierName, secondArgumentWithExtremelyLongIdentifierName, thirdArgumentWithExtremelyLongIdentifierName)\n let short = combineWithALongFunctionName(1, 2, 3)\n}\n")
	formatted, diagnostics := Format(source.New("wide-lists.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("wide-list formatting diagnostics: %+v", diagnostics)
	}
	tokens, lexDiagnostics := lexer.Lex(source.New("wide-lists.vx", formatted))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("formatted wide-list source has lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("formatted wide-list source has parser diagnostics: %+v", parseDiagnostics)
	}
	_, semanticDiagnostics := sema.Check(program)
	for _, diagnostic := range semanticDiagnostics {
		if diagnostic.Severity == sema.SeverityError {
			t.Fatalf("formatted wide-list source has semantic error: %+v", semanticDiagnostics)
		}
	}
	for _, want := range []string{
		"fn wide(\n    firstArgumentWithExtremelyLongIdentifierName: i32,\n    secondArgumentWithExtremelyLongIdentifierName: i32,\n    thirdArgumentWithExtremelyLongIdentifierName: i32,\n)",
		"combineWithALongFunctionName(\n        firstArgumentWithExtremelyLongIdentifierName,\n        secondArgumentWithExtremelyLongIdentifierName,\n        thirdArgumentWithExtremelyLongIdentifierName,\n    )",
		"[\n        firstArgumentWithExtremelyLongIdentifierName,\n        secondArgumentWithExtremelyLongIdentifierName,\n        thirdArgumentWithExtremelyLongIdentifierName,\n    ]",
		"(\n        firstArgumentWithExtremelyLongIdentifierName,\n        secondArgumentWithExtremelyLongIdentifierName,\n        thirdArgumentWithExtremelyLongIdentifierName,\n    )",
		"combineWithALongFunctionName(1, 2, 3)",
	} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("wide/short list layout missing %q:\n%s", want, formatted)
		}
	}
	again, diagnostics := Format(source.New("wide-lists.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("wide-list formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatPreservesLiteralSpellingsAndInlineComments(t *testing.T) {
	input := []byte("module demo\nfn value()->str{let text=f\"hello {name}\";let raw=`raw text`;let bytes=b\"A\\x00B\";let count=42byte // keep\nreturn text}\n")
	formatted, diagnostics := Format(source.New("demo.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("format diagnostics: %+v", diagnostics)
	}
	for _, preserved := range []string{`f"hello {name}"`, "`raw text`", `b"A\x00B"`, "42byte", "// keep"} {
		if !bytes.Contains(formatted, []byte(preserved)) {
			t.Errorf("formatted output lost %q:\n%s", preserved, formatted)
		}
	}
}

func TestFormatPreservesByteAliasSpelling(t *testing.T) {
	input := []byte("module main\nfn identity(value:byte)->byte{return value}\nfn literal()->byte{return 255byte}\n")
	formatted, diagnostics := Format(source.New("byte-alias.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("byte alias format diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"value: byte", "-> byte", "255byte"} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("formatter changed byte alias spelling %q:\n%s", want, formatted)
		}
	}
	formattedAgain, diagnostics := Format(source.New("byte-alias.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("byte alias formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formattedAgain)
	}
}

func TestFormatPreservesValidNumericSpellings(t *testing.T) {
	input := []byte("module demo\nconst count = 1_000i32\nconst mask = 0xFFu8\nconst scale = 1_2.5_0e+1_0f32\n")
	formatted, diagnostics := Format(source.New("numbers.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("numeric format diagnostics: %+v", diagnostics)
	}
	for _, spelling := range []string{"1_000i32", "0xFFu8", "1_2.5_0e+1_0f32"} {
		if !bytes.Contains(formatted, []byte(spelling)) {
			t.Errorf("formatter changed valid numeric spelling %q:\n%s", spelling, formatted)
		}
	}
}

func TestFormatPreservesUnsuffixedFloatDefaultSpelling(t *testing.T) {
	input := []byte("module main\nfn inferred() -> f64 { return 1.25 }\n")
	formatted, diagnostics := Format(source.New("float-default.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("unsuffixed float formatting diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(formatted, []byte("1.25")) || bytes.Contains(formatted, []byte("1.25f64")) {
		t.Fatalf("formatter changed the source spelling of the default-f64 literal:\n%s", formatted)
	}
	again, diagnostics := Format(source.New("float-default.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("unsuffixed float formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatPreservesUnderflowingFloatLiteral(t *testing.T) {
	input := []byte("module main\nfn tiny() -> f64 { return 1e-999 }\n")
	formatted, diagnostics := Format(source.New("float-underflow.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("underflow float formatting diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(formatted, []byte("1e-999")) {
		t.Fatalf("formatter changed the underflowing literal spelling:\n%s", formatted)
	}
	again, diagnostics := Format(source.New("float-underflow.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("underflow float formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatBreakContinueLoopControl(t *testing.T) {
	input := []byte("module main\nfn run(){loop{if done{break};continue}\n}\n")
	formatted, diagnostics := Format(source.New("loop-control.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("break/continue formatting diagnostics: %+v", diagnostics)
	}
	for _, spelling := range []string{"break", "continue"} {
		if !bytes.Contains(formatted, []byte(spelling)) {
			t.Fatalf("formatter lost %s:\n%s", spelling, formatted)
		}
	}
	again, diagnostics := Format(source.New("loop-control.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("break/continue formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatPreservesInsertedBlockResultTerminator(t *testing.T) {
	input := []byte("module main\nfn choose(flag: bool) -> i32 { return if flag { let value = 1; value\n} else { 2 } }\n")
	formatted, diagnostics := Format(source.New("if-value.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("if expression formatting diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(formatted, []byte("let value = 1;")) || !bytes.Contains(formatted, []byte("value\n")) {
		t.Fatalf("formatter changed statement/result boundary:\n%s", formatted)
	}
	again, diagnostics := Format(source.New("if-value.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("if expression formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatPreservesReturnNewlineBoundary(t *testing.T) {
	input := []byte("module main\nfn split() -> i32 { return\n 42 }\nfn wrapped() -> i32 { return (\n 42\n) }\n")
	formatted, diagnostics := Format(source.New("return-newline.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("return newline formatting diagnostics: %+v", diagnostics)
	}
	tokens, lexDiagnostics := lexer.Lex(source.New("formatted.vx", formatted))
	if len(lexDiagnostics) != 0 {
		t.Fatalf("formatted return source lexer diagnostics: %+v", lexDiagnostics)
	}
	program, parseDiagnostics := parser.Parse(tokens)
	if len(parseDiagnostics) != 0 {
		t.Fatalf("formatted return source parser diagnostics: %+v\n%s", parseDiagnostics, formatted)
	}
	split := program.Declarations[0].(*parser.Function).Body.Statements
	wrapped := program.Declarations[1].(*parser.Function).Body.Statements
	if len(split) != 2 || split[0].(*parser.ReturnStmt).Value != nil {
		t.Fatalf("formatter changed bare return newline boundary: %#v\n%s", split, formatted)
	}
	if len(wrapped) != 1 || wrapped[0].(*parser.ReturnStmt).Value == nil {
		t.Fatalf("formatter changed parenthesized return value: %#v\n%s", wrapped, formatted)
	}
	again, diagnostics := Format(source.New("return-newline.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, again) {
		t.Fatalf("return newline formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatRejectsInvalidNumericSpellings(t *testing.T) {
	for _, input := range []string{
		"module demo\nconst bad = 1__0\n",
		"module demo\nconst bad = 1.5i32\n",
		"module demo\nconst bad = 0x_FF\n",
	} {
		formatted, diagnostics := Format(source.New("bad-number.vx", []byte(input)))
		if len(diagnostics) == 0 || formatted != nil {
			t.Errorf("Format accepted invalid numeric source %q: output=%q diagnostics=%+v", input, formatted, diagnostics)
		}
	}
}

func TestFormatRejectsMalformedSource(t *testing.T) {
	input := []byte("module broken\nfn main( {\n")
	formatted, diagnostics := Format(source.New("broken.vx", input))
	if len(diagnostics) == 0 || formatted != nil {
		t.Fatalf("malformed source result = %q, diagnostics=%+v", formatted, diagnostics)
	}
}

func TestFormatRefusesMalformedTopLevelAfterParserRecovery(t *testing.T) {
	input := []byte("module demo\nlet malformed\nconst Kept: i32 = 1\nfn after() {}\n")
	formatted, diagnostics := Format(source.New("malformed-top-level.vx", input))
	if formatted != nil || len(diagnostics) != 1 || diagnostics[0].Code != "VX-P001" {
		t.Fatalf("formatter should refuse malformed top-level input after recovery, output=%q diagnostics=%+v", formatted, diagnostics)
	}
}

func TestFormatRefusesMissingBlockBeforeNextDeclaration(t *testing.T) {
	input := []byte("module demo\nfn broken() { if true { return\nfn after() {}\n")
	formatted, diagnostics := Format(source.New("missing-block.vx", input))
	if formatted != nil || len(diagnostics) != 1 || diagnostics[0].Code != "VX-P022" {
		t.Fatalf("formatter should refuse a missing block before the next declaration, output=%q diagnostics=%+v", formatted, diagnostics)
	}
}

func TestFormatRefusesMissingExpressionWithoutConsumingDelimiter(t *testing.T) {
	input := []byte("module demo\nfn broken() { let value: i32 = ; return 3 }\n")
	formatted, diagnostics := Format(source.New("missing-expression.vx", input))
	if formatted != nil || len(diagnostics) != 1 || diagnostics[0].Code != "VX-P006" {
		t.Fatalf("formatter should refuse a missing initializer expression, output=%q diagnostics=%+v", formatted, diagnostics)
	}
}

func TestFormatPreservesBlockHeaderLineRule(t *testing.T) {
	valid := []byte("module demo\nfn main() { if true { return } }\n")
	formatted, diagnostics := Format(source.New("block-header.vx", valid))
	if len(diagnostics) != 0 {
		t.Fatalf("same-line block header formatting diagnostics: %+v", diagnostics)
	}
	if !bytes.Contains(formatted, []byte("if true {")) {
		t.Fatalf("formatter did not preserve a valid same-line header:\n%s", formatted)
	}
	formattedAgain, diagnostics := Format(source.New("block-header.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("same-line header formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}

	invalid := []byte("module demo\nfn main() { if true\n{ return } }\n")
	if output, diagnostics := Format(source.New("split-block-header.vx", invalid)); output != nil || len(diagnostics) != 1 || diagnostics[0].Code != "VX-P020" {
		t.Fatalf("formatter must reject split block headers before rewriting, output=%q diagnostics=%+v", output, diagnostics)
	}
}

func TestFormatPreservesExplicitSliceViewsAtCalls(t *testing.T) {
	input := []byte("module demo\nfn first(items: []i32) -> i32 { return items[0] }\nfn set(items: []mut i32) { items[0] = 1 }\nfn call() { var values: [2]i32 = [1, 2]; let value = first(values[..]); set(values[0..1]) }\n")
	formatted, diagnostics := Format(source.New("slice-views.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("slice-view formatting diagnostics: %+v", diagnostics)
	}
	for _, want := range []string{"first(values[..])", "set(values[0..1])", "items: [] i32", "items: []mut i32"} {
		if !bytes.Contains(formatted, []byte(want)) {
			t.Errorf("formatted source missing %q:\n%s", want, formatted)
		}
	}
	formattedAgain, diagnostics := Format(source.New("slice-views.vx", formatted))
	if len(diagnostics) != 0 || !bytes.Equal(formatted, formattedAgain) {
		t.Fatalf("slice-view formatting is not idempotent: diagnostics=%+v\n%s", diagnostics, formatted)
	}
}

func TestFormatRejectsComparisonChains(t *testing.T) {
	input := []byte("module main\nfn invalid(a: i32, b: i32, c: i32) -> bool { return a < b < c }\n")
	formatted, diagnostics := Format(source.New("comparison.vx", input))
	if formatted != nil || len(diagnostics) != 1 || diagnostics[0].Code != "VX-P018" {
		t.Fatalf("comparison chain format result = %q, diagnostics=%+v; want one VX-P018 and no output", formatted, diagnostics)
	}
}

func TestFormatBracedListsGolden(t *testing.T) {
	input := []byte("module main\nfn main(){let values=Point{x:1,y:2}}\nstruct Point{x:i32\ny:i32}\n")
	want := "module main\nfn main() {\n    let values = Point {\n        x: 1,\n        y: 2,\n    }\n}\nstruct Point {\n    x: i32,\n    y: i32,\n}\n"
	got, diagnostics := Format(source.New("golden.vx", input))
	if len(diagnostics) != 0 {
		t.Fatalf("format diagnostics: %+v", diagnostics)
	}
	if string(got) != want {
		t.Fatalf("formatted output:\n%s\nwant:\n%s", got, want)
	}
}
