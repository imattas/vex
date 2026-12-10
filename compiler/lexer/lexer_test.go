package lexer

import (
	"bytes"
	"strings"
	"testing"

	"vex/compiler/source"
)

func TestDecodeByteStringLiteral(t *testing.T) {
	cases := []struct {
		literal string
		want    []byte
	}{
		{literal: `b"text"`, want: []byte("text")},
		{literal: `b"A\x00B"`, want: []byte{'A', 0, 'B'}},
		{literal: `b"\n\r\t\\\""`, want: []byte{'\n', '\r', '\t', '\\', '"'}},
		{literal: `b""`, want: []byte{}},
	}
	for _, test := range cases {
		got, err := DecodeByteStringLiteral(test.literal)
		if err != nil || !bytes.Equal(got, test.want) {
			t.Errorf("DecodeByteStringLiteral(%q) = %v, %v; want %v", test.literal, got, err, test.want)
		}
	}
	for _, literal := range []string{`b"\x0"`, `b"é"`, `"text"`} {
		if _, err := DecodeByteStringLiteral(literal); err == nil {
			t.Errorf("DecodeByteStringLiteral(%q) unexpectedly succeeded", literal)
		}
	}
	for _, literal := range []string{"b\"first\nsecond\"", "b\"first\rsecond\""} {
		if _, err := DecodeByteStringLiteral(literal); err == nil {
			t.Errorf("DecodeByteStringLiteral(%q) unexpectedly accepted a raw newline", literal)
		}
	}
}

func TestParseFloatLiteralAcceptsFiniteUnderflowAndRejectsOverflow(t *testing.T) {
	for _, text := range []string{"1e-999f64", "1e-320f64", "1e-999f32"} {
		if _, err := ParseFloatLiteral(text); err != nil {
			t.Errorf("ParseFloatLiteral(%q) rejected finite IEEE underflow: %v", text, err)
		}
	}
	for _, text := range []string{"1e999f64", "1e999f32", "not-a-float"} {
		if _, err := ParseFloatLiteral(text); err == nil {
			t.Errorf("ParseFloatLiteral(%q) accepted overflow or invalid syntax", text)
		}
	}
}

func TestDecodeStringLiteralRejectsRawNewlines(t *testing.T) {
	for _, literal := range []string{"\"first\nsecond\"", "\"first\rsecond\""} {
		if _, err := DecodeStringLiteral(literal); err == nil {
			t.Errorf("DecodeStringLiteral(%q) unexpectedly accepted a raw newline", literal)
		}
	}
	if got, err := DecodeStringLiteral("`first\nsecond`"); err != nil || got != "first\nsecond" {
		t.Errorf("DecodeStringLiteral(raw multiline) = %q, %v; want multiline raw string", got, err)
	}
}

func TestUnicodeScalarEscapeBoundaries(t *testing.T) {
	if got, err := DecodeStringLiteral(`"\u{10ffff}"`); err != nil || got != string(rune(0x10ffff)) {
		t.Fatalf("maximum Unicode scalar decode = %q, %v", got, err)
	}
	for _, literal := range []string{`"\u{110000}"`, `"\u{d800}"`, `"\u{ffffffffffffffff}"`, `"\u{g}"`, `"\u{}"`} {
		if _, err := DecodeStringLiteral(literal); err == nil {
			t.Errorf("DecodeStringLiteral(%q) unexpectedly accepted an invalid scalar escape", literal)
		}
	}
	if _, diagnostics := Lex(source.New("scalar.vx", []byte(`"\u{10ffff}"`))); len(diagnostics) != 0 {
		t.Fatalf("lexer rejected maximum Unicode scalar: %+v", diagnostics)
	}
	for _, literal := range []string{`"\u{110000}"`, `"\u{d800}"`, `"\u{ffffffffffffffff}"`, `"\u{g}"`, `"\u{}"`} {
		_, diagnostics := Lex(source.New("scalar.vx", []byte(literal)))
		if len(diagnostics) != 1 || diagnostics[0].Code != "VX-L009" {
			t.Errorf("Lex(%q) diagnostics = %+v, want one VX-L009", literal, diagnostics)
		}
	}
}

func TestDecodeCharacterLiteral(t *testing.T) {
	cases := []struct {
		literal string
		want    rune
	}{
		{literal: `'x'`, want: 'x'},
		{literal: ` '"' `, want: '"'},
		{literal: `'é'`, want: 'é'},
		{literal: ` '\'' `, want: '\''},
		{literal: `'\u{1f600}'`, want: '😀'},
		{literal: `'\n'`, want: '\n'},
	}
	for _, test := range cases {
		got, err := DecodeCharacterLiteral(strings.TrimSpace(test.literal))
		if err != nil || got != test.want {
			t.Errorf("DecodeCharacterLiteral(%q) = %U, %v; want %U", test.literal, got, err, test.want)
		}
	}
	for _, literal := range []string{`''`, `'ab'`, `'\u{d800}'`, `'\u{110000}'`, `'\"'`, `"x"`} {
		if _, err := DecodeCharacterLiteral(literal); err == nil {
			t.Errorf("DecodeCharacterLiteral(%q) unexpectedly succeeded", literal)
		}
	}
}

func kinds(t *testing.T, input string) []Kind {
	t.Helper()
	src := source.New("test.vx", []byte(input))
	tokens, diagnostics := Lex(src)
	if len(diagnostics) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", diagnostics)
	}
	out := make([]Kind, len(tokens))
	for i, tok := range tokens {
		out[i] = tok.Kind
	}
	return out
}

func TestTriviaIsLosslessAndSemicolonSafe(t *testing.T) {
	input := "/// docs\r\nmodule main /* header */\nfn main() { // body\n return /* tail */ 0\n}\n"
	tokens, diagnostics := Lex(source.New("trivia.vx", []byte(input)))
	if len(diagnostics) != 0 {
		t.Fatalf("unexpected diagnostics: %+v", diagnostics)
	}
	var reconstructed strings.Builder
	var docs, comments int
	for _, token := range tokens {
		if token.Span.File != "trivia.vx" {
			t.Fatalf("token source identity = %q", token.Span.File)
		}
		for _, trivia := range token.LeadingTrivia {
			reconstructed.WriteString(trivia.Text)
			if trivia.Kind == DocCommentTrivia {
				docs++
			}
			if trivia.Kind == LineCommentTrivia || trivia.Kind == BlockCommentTrivia {
				comments++
			}
		}
		if token.Kind != EOF && !token.Inserted {
			reconstructed.WriteString(token.Text)
		}
	}
	if got := reconstructed.String(); got != input {
		t.Fatalf("token/trivia reconstruction = %q, want %q", got, input)
	}
	if docs != 1 || comments != 3 {
		t.Fatalf("trivia classes: doc=%d comments=%d", docs, comments)
	}
	for _, token := range tokens {
		if token.Inserted && token.Kind != Semicolon {
			t.Fatalf("unexpected inserted token: %+v", token)
		}
	}
}

func TestIdentifiersKeywordsAndNewlineSemicolons(t *testing.T) {
	got := kinds(t, "module main\nfn main() {\n let answer = 42\n return answer\n}\n")
	want := []Kind{Module, Identifier, Semicolon, Fn, Identifier, LParen, RParen, LBrace,
		Let, Identifier, Equal, Integer, Semicolon, Return, Identifier, Semicolon, RBrace, Semicolon, EOF}
	if len(got) != len(want) {
		t.Fatalf("token count = %d, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("token %d = %v, want %v (all: %v)", i, got[i], want[i], got)
		}
	}
}

func TestDraftKeywordsAndReservedIdentifiers(t *testing.T) {
	keywords := []string{
		"module", "import", "as", "pub", "fn", "let", "var", "const", "struct", "enum", "interface", "impl", "type",
		"if", "else", "match", "for", "in", "while", "loop", "break", "continue", "return", "defer", "spawn", "scope",
		"select", "case", "default", "unsafe", "true", "false", "mut", "ref",
	}
	tokens, diagnostics := Lex(source.New("keywords.vx", []byte(strings.Join(keywords, " "))))
	if len(diagnostics) != 0 || len(tokens) != len(keywords)+1 {
		t.Fatalf("keyword lex result has diagnostics or wrong token count: tokens=%+v diagnostics=%+v", tokens, diagnostics)
	}
	for index, keyword := range keywords {
		if tokens[index].Kind == Identifier || tokens[index].Text != keyword {
			t.Errorf("keyword %q was not classified as reserved: %+v", keyword, tokens[index])
		}
	}
	preludeAndContextual := []string{"Ok", "Err", "Some", "None", "Result", "Option", "self", "_"}
	tokens, diagnostics = Lex(source.New("names.vx", []byte(strings.Join(preludeAndContextual, " "))))
	if len(diagnostics) != 0 {
		t.Fatalf("prelude/contextual names produced diagnostics: %+v", diagnostics)
	}
	for index, name := range preludeAndContextual {
		if tokens[index].Kind != Identifier || tokens[index].Text != name {
			t.Errorf("prelude/contextual name %q should remain an identifier: %+v", name, tokens[index])
		}
	}
	_, diagnostics = Lex(source.New("reserved.vx", []byte("__compiler_name")))
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-L003" {
		t.Fatalf("reserved implementation identifier diagnostics = %+v, want one VX-L003", diagnostics)
	}
}

func TestDraftNumericLiteralFormsAndMalformedExponents(t *testing.T) {
	valid := "0 42 0xF_F 0b10_01 0o7_1 1.5 1e-3 1.5e+4f32 42f64 42byte"
	if _, diagnostics := Lex(source.New("numbers.vx", []byte(valid))); len(diagnostics) != 0 {
		t.Fatalf("valid draft numeric forms produced diagnostics: %+v", diagnostics)
	}
	for _, malformed := range []string{"0x", "0b2", "1e", "1e+", "1__0", "0x_FF", "4.2i32"} {
		if _, diagnostics := Lex(source.New("bad-number.vx", []byte(malformed))); len(diagnostics) == 0 {
			t.Errorf("malformed numeric literal %q was accepted", malformed)
		}
	}
}

func TestFatArrowToken(t *testing.T) {
	got := kinds(t, "=> ->")
	want := []Kind{FatArrow, Arrow, EOF}
	if len(got) != len(want) {
		t.Fatalf("tokens = %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("token %d = %v, want %v", index, got[index], want[index])
		}
	}
}

func TestNestedCommentsAndDelimiterContinuation(t *testing.T) {
	got := kinds(t, "foo(\n 1, /* outer\n /* inner */ end */\n 2\n)\nbar")
	semis := 0
	for _, k := range got {
		if k == Semicolon {
			semis++
		}
	}
	if semis != 1 {
		t.Fatalf("got %d semicolons, want only the one after the call: %v", semis, got)
	}
}

func TestElseContinuesIfAcrossNewline(t *testing.T) {
	got := kinds(t, "if ok {\n work()\n}\nelse {\n stop()\n}")
	for i, k := range got {
		if k == Else && (i == 0 || got[i-1] == Semicolon) {
			t.Fatalf("inserted semicolon before else: %v", got)
		}
	}
}

func TestDraftNewlineSemicolonRules(t *testing.T) {
	cases := []struct {
		name  string
		input string
		count int
	}{
		{name: "return ends at newline", input: "return\nvalue", count: 1},
		{name: "break ends at newline", input: "break\nvalue", count: 1},
		{name: "continue ends at newline", input: "continue\nvalue", count: 1},
		{name: "postfix propagation ends at newline", input: "result?\nnext", count: 1},
		{name: "closing delimiter ends at newline", input: "call()\nnext", count: 1},
		{name: "leading operator does not continue", input: "left\n+ right", count: 1},
		{name: "operator continues", input: "left +\nright", count: 0},
		{name: "parentheses suppress insertion", input: "call(\nvalue\n)", count: 0},
		{name: "question mark inside parentheses continues", input: "call(result?\n, fallback)", count: 0},
		{name: "else continues block", input: "if ready {}\nelse {}", count: 0},
		{name: "block opener stays with header", input: "if ready\n{}", count: 1},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			tokens, diagnostics := Lex(source.New("semicolons.vx", []byte(test.input)))
			if len(diagnostics) != 0 {
				t.Fatalf("unexpected diagnostics: %+v", diagnostics)
			}
			count := 0
			for _, token := range tokens {
				if !token.Inserted {
					continue
				}
				count++
				if token.Kind != Semicolon || token.Span.Start != token.Span.End {
					t.Errorf("inserted terminator is not a zero-width semicolon: %+v", token)
				}
			}
			if count != test.count {
				t.Fatalf("inserted semicolon count = %d, want %d (tokens: %+v)", count, test.count, tokens)
			}
		})
	}
}

func TestBareCRIsDiagnosedAndStillActsAsRecoveryBoundary(t *testing.T) {
	file := source.New("bare-cr.vx", []byte("left\rright\r\nend"))
	tokens, diagnostics := Lex(file)
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-L012" || diagnostics[0].Span.Start != 4 || diagnostics[0].Span.End != 5 {
		t.Fatalf("bare-CR diagnostics = %+v, want one VX-L012 on byte [4,5)", diagnostics)
	}
	want := []Kind{Identifier, Semicolon, Identifier, Semicolon, Identifier, EOF}
	if len(tokens) != len(want) {
		t.Fatalf("bare-CR recovery tokens = %+v, want kinds %v", tokens, want)
	}
	for index, kind := range want {
		if tokens[index].Kind != kind {
			t.Errorf("token %d = %+v, want kind %v", index, tokens[index], kind)
		}
	}
	for _, tokenIndex := range []int{1, 3} {
		if !tokens[tokenIndex].Inserted || tokens[tokenIndex].Span.Start != tokens[tokenIndex].Span.End {
			t.Errorf("line boundary token is not a zero-width inserted semicolon: %+v", tokens[tokenIndex])
		}
	}
}

func TestBareCRInsideBlockCommentIsDiagnosed(t *testing.T) {
	_, diagnostics := Lex(source.New("comment-cr.vx", []byte("left/* comment\rcontinued */right")))
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-L012" {
		t.Fatalf("bare CR in block comment diagnostics = %+v, want one VX-L012", diagnostics)
	}
	_, diagnostics = Lex(source.New("interpolation-cr.vx", []byte("f\"{1 /* comment\rcontinued */ + 2}\"")))
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-L012" {
		t.Fatalf("bare CR in interpolation comment diagnostics = %+v, want one VX-L012", diagnostics)
	}
}

func TestInvalidUTF8ProducesDiagnostic(t *testing.T) {
	src := source.New("bad.vx", []byte{'a', 0xff})
	_, diagnostics := Lex(src)
	if len(diagnostics) == 0 {
		t.Fatal("expected invalid UTF-8 diagnostic")
	}
}

func TestCharacterAndEscapeSpansUseHalfOpenByteOffsets(t *testing.T) {
	characterSource := source.New("unicode.vx", []byte("'é'"))
	tokens, diagnostics := Lex(characterSource)
	if len(diagnostics) != 0 {
		t.Fatalf("character lexer diagnostics: %+v", diagnostics)
	}
	if len(tokens) < 2 || tokens[0].Kind != Character || tokens[0].Span.Start != 0 || tokens[0].Span.End != 4 || tokens[1].Span.Start != 4 || tokens[1].Span.End != 4 {
		t.Fatalf("UTF-8 character token/EOF byte spans = %+v, want character [0,4) and EOF [4,4)", tokens)
	}
	escapeSource := source.New("escape.vx", []byte(`'\u{d800}'`))
	_, diagnostics = Lex(escapeSource)
	if len(diagnostics) != 1 || diagnostics[0].Code != "VX-L009" {
		t.Fatalf("invalid Unicode scalar diagnostics = %+v, want one VX-L009", diagnostics)
	}
	span := diagnostics[0].Span
	if span.Start < 0 || span.End > len(escapeSource.Text) || string(escapeSource.Text[span.Start:span.End]) != "d800" {
		t.Fatalf("invalid scalar diagnostic span = %+v selects %q, want only the invalid hex digits", span, escapeSource.Text[span.Start:span.End])
	}
}

func TestRejectsMisplacedNumericSeparators(t *testing.T) {
	for _, input := range []string{"1__2", "0x_FF", "1_"} {
		_, diagnostics := Lex(source.New("bad.vx", []byte(input)))
		if len(diagnostics) == 0 {
			t.Errorf("%q: expected malformed separator diagnostic", input)
		}
	}
}

func TestNumericLiteralSuffixesIncludeByteAlias(t *testing.T) {
	tokens, diagnostics := Lex(source.New("suffixes.vx", []byte("42byte 42u64 1.5f32")))
	if len(diagnostics) != 0 {
		t.Fatalf("numeric suffix diagnostics: %+v", diagnostics)
	}
	want := []Kind{Integer, Integer, Float, EOF}
	if len(tokens) != len(want) {
		t.Fatalf("numeric suffix tokens = %+v", tokens)
	}
	for index := range want {
		if tokens[index].Kind != want[index] {
			t.Errorf("token %d kind = %v, want %v", index, tokens[index].Kind, want[index])
		}
	}
}

func TestNumericLiteralSuffixMustMatchLiteralKind(t *testing.T) {
	for _, input := range []string{"1.5i32", "1e3u64"} {
		_, diagnostics := Lex(source.New("bad-suffix.vx", []byte(input)))
		if len(diagnostics) != 1 || diagnostics[0].Code != "VX-L007" {
			t.Errorf("%q: diagnostics = %+v, want one VX-L007", input, diagnostics)
		}
	}
	for _, input := range []string{"1.5f32", "1e3f64", "42f32", "42byte"} {
		_, diagnostics := Lex(source.New("good-suffix.vx", []byte(input)))
		if len(diagnostics) != 0 {
			t.Errorf("%q: unexpected diagnostics: %+v", input, diagnostics)
		}
	}
}

func TestLiteralEscapeModes(t *testing.T) {
	for _, input := range []string{`"\x41"`, `'\x41'`, `b"\u{41}"`, "b\"é\"", `"\'"`, `'\"'`, `''`, `'ab'`, `'\u{d800}'`, `'\u{110000}'`} {
		_, diagnostics := Lex(source.New("bad.vx", []byte(input)))
		if len(diagnostics) == 0 {
			t.Errorf("%q: expected literal-mode diagnostic", input)
		}
	}
	for _, input := range []string{`"\u{41}"`, `b"\x41"`, `'\u{41}'`, ` '"' `} {
		_, diagnostics := Lex(source.New("good.vx", []byte(input)))
		if len(diagnostics) != 0 {
			t.Errorf("%q: unexpected diagnostics: %+v", input, diagnostics)
		}
	}
}

func TestTruncatedEscapesDoNotPanic(t *testing.T) {
	for _, input := range []string{`"\x`, `"\x0`, `"\u`, `"\u{`, `"\`} {
		_, _ = Lex(source.New("bad.vx", []byte(input)))
	}
}

func FuzzLexArbitraryBytes(f *testing.F) {
	for _, seed := range [][]byte{
		[]byte("module main\nfn main() {}"),
		[]byte("/* nested /* comment */"),
		[]byte(`"\\u{110000}"`),
		{0xff, 0x00, '\n'},
		[]byte(`b"\\x0"`),
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input []byte) {
		_, _ = Lex(source.New("fuzz.vx", input))
	})
}
