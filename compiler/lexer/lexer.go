package lexer

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"vex/compiler/source"
)

type Diagnostic struct {
	Code    string
	Message string
	Span    source.Span
}

var keywords = map[string]Kind{
	"module": Module, "import": Import, "as": As, "pub": Pub, "fn": Fn, "let": Let, "var": Var,
	"const": Const, "struct": Struct, "enum": Enum, "interface": Interface, "impl": Impl, "type": Type,
	"if": If, "else": Else, "match": Match, "for": For, "in": In, "while": While, "loop": Loop,
	"break": Break, "continue": Continue, "return": Return, "defer": Defer, "spawn": Spawn, "scope": Scope,
	"select": Select, "case": Case, "default": Default, "unsafe": Unsafe, "true": True, "false": False,
	"mut": Mut, "ref": Ref,
}

type scanner struct {
	file         *source.File
	text         []byte
	pos          int
	parenDepth   int
	bracketDepth int
	tokens       []Token
	diagnostics  []Diagnostic
}

func Lex(file *source.File) ([]Token, []Diagnostic) {
	s := &scanner{file: file, text: file.Text}
	if !utf8.Valid(s.text) {
		bad := firstInvalidUTF8(s.text)
		s.diagnostics = append(s.diagnostics, Diagnostic{Code: "VX-L001", Message: "source is not valid UTF-8", Span: file.Span(bad, min(bad+1, len(s.text)))})
		s.tokens = []Token{{Kind: EOF, Span: file.Span(len(s.text), len(s.text))}}
		return s.tokens, s.diagnostics
	}
	var previous Kind
	for {
		newline, trivia := s.skipTrivia()
		tok := s.nextToken()
		if newline && len(s.tokens) > 0 && s.canEndStatement(previous) && s.parenDepth == 0 && s.bracketDepth == 0 && tok.Kind != Else {
			at := s.tokens[len(s.tokens)-1].Span.End
			s.tokens = append(s.tokens, Token{Kind: Semicolon, Span: file.Span(at, at), LeadingTrivia: trivia, Inserted: true})
		} else {
			tok.LeadingTrivia = trivia
		}
		s.tokens = append(s.tokens, tok)
		previous = tok.Kind
		if tok.Kind == EOF {
			break
		}
		s.updateDepth(tok.Kind)
	}
	return s.tokens, s.diagnostics
}

func firstInvalidUTF8(b []byte) int {
	for i := 0; i < len(b); {
		_, n := utf8.DecodeRune(b[i:])
		if n == 1 && b[i] >= utf8.RuneSelf {
			return i
		}
		i += n
	}
	return len(b)
}

func (s *scanner) skipTrivia() (bool, []Trivia) {
	newline := false
	var trivia []Trivia
	for s.pos < len(s.text) {
		b := s.text[s.pos]
		if b == '\r' {
			start := s.pos
			s.consumeCarriageReturn()
			newline = true
			trivia = append(trivia, s.trivia(WhitespaceTrivia, start, s.pos))
			continue
		}
		if b == ' ' || b == '\t' || b == '\n' {
			start := s.pos
			for s.pos < len(s.text) {
				b = s.text[s.pos]
				if b != ' ' && b != '\t' && b != '\n' {
					break
				}
				if b == '\n' {
					newline = true
				}
				s.pos++
			}
			trivia = append(trivia, s.trivia(WhitespaceTrivia, start, s.pos))
			continue
		}
		if s.has("//") {
			start := s.pos
			s.pos += 2
			for s.pos < len(s.text) && s.text[s.pos] != '\n' && s.text[s.pos] != '\r' {
				s.pos++
			}
			kind := LineCommentTrivia
			if strings.HasPrefix(string(s.text[start:s.pos]), "///") {
				kind = DocCommentTrivia
			}
			trivia = append(trivia, s.trivia(kind, start, s.pos))
			continue
		}
		if s.has("/*") {
			start := s.pos
			doc := s.has("/**")
			s.pos += 2
			depth := 1
			for s.pos < len(s.text) && depth > 0 {
				switch {
				case s.has("/*"):
					depth++
					s.pos += 2
				case s.has("*/"):
					depth--
					s.pos += 2
				case s.text[s.pos] == '\r':
					s.consumeCarriageReturn()
					newline = true
				case s.text[s.pos] == '\n':
					newline = true
					s.pos++
				default:
					s.pos++
				}
			}
			if depth != 0 {
				s.error("VX-L002", "unterminated block comment", start, len(s.text))
			}
			kind := BlockCommentTrivia
			if doc {
				kind = DocCommentTrivia
			}
			trivia = append(trivia, s.trivia(kind, start, s.pos))
			continue
		}
		break
	}
	return newline, trivia
}

func (s *scanner) consumeCarriageReturn() {
	if s.pos+1 < len(s.text) && s.text[s.pos+1] == '\n' {
		s.pos += 2
		return
	}
	s.error("VX-L012", "bare carriage return is not a valid line ending; use LF or CRLF", s.pos, s.pos+1)
	s.pos++
}

func (s *scanner) trivia(kind TriviaKind, start, end int) Trivia {
	return Trivia{Kind: kind, Span: s.file.Span(start, end), Text: string(s.text[start:end])}
}

func (s *scanner) nextToken() Token {
	start := s.pos
	if start >= len(s.text) {
		return Token{Kind: EOF, Span: s.file.Span(start, start)}
	}
	b := s.text[s.pos]
	if (b == 'b' || b == 'f') && s.pos+1 < len(s.text) && s.text[s.pos+1] == '"' {
		s.pos++
		kind := ByteString
		if b == 'f' {
			kind = InterpolatedString
			s.scanInterpolatedQuoted(start)
		} else {
			s.scanQuoted('"', false, true)
		}
		return s.token(kind, start)
	}
	if isIdentStart(b) {
		s.pos++
		for s.pos < len(s.text) && isIdentContinue(s.text[s.pos]) {
			s.pos++
		}
		text := string(s.text[start:s.pos])
		kind := Identifier
		if k, ok := keywords[text]; ok {
			kind = k
		}
		if strings.HasPrefix(text, "__") {
			s.error("VX-L003", "identifiers beginning with '__' are reserved", start, s.pos)
		}
		return s.token(kind, start)
	}
	if isDigit(b) {
		return s.number()
	}
	switch b {
	case '"':
		s.scanQuoted('"', false, false)
		return s.token(String, start)
	case '`':
		s.pos++
		for s.pos < len(s.text) && s.text[s.pos] != '`' {
			s.pos++
		}
		if s.pos == len(s.text) {
			s.error("VX-L004", "unterminated raw string", start, s.pos)
		} else {
			s.pos++
		}
		return s.token(RawString, start)
	case '\'':
		s.scanQuoted('\'', true, false)
		return s.token(Character, start)
	}
	for _, op := range operators {
		if s.has(op.text) {
			s.pos += len(op.text)
			return s.token(op.kind, start)
		}
	}
	s.pos++
	s.error("VX-L005", fmt.Sprintf("unexpected character %q", b), start, s.pos)
	return s.token(Invalid, start)
}

type operator struct {
	text string
	kind Kind
}

var operators = []operator{
	{"<<=", ShiftLeftEqual}, {">>=", ShiftRightEqual}, {"..=", DotDotEqual}, {"::", ColonColon}, {"->", Arrow}, {"=>", FatArrow}, {"..", DotDot},
	{"+=", PlusEqual}, {"-=", MinusEqual}, {"*=", StarEqual}, {"/=", SlashEqual}, {"%=", PercentEqual}, {"&=", AmpersandEqual}, {"|=", PipeEqual}, {"^=", CaretEqual},
	{"<<", ShiftLeft}, {">>", ShiftRight}, {"==", EqualEqual}, {"!=", BangEqual}, {"<=", LessEqual}, {">=", GreaterEqual}, {"&&", AndAnd}, {"||", OrOr},
	{";", Semicolon}, {",", Comma}, {".", Dot}, {":", Colon}, {"?", Question}, {"(", LParen}, {")", RParen}, {"{", LBrace}, {"}", RBrace}, {"[", LBracket}, {"]", RBracket},
	{"+", Plus}, {"-", Minus}, {"*", Star}, {"/", Slash}, {"%", Percent}, {"&", Ampersand}, {"|", Pipe}, {"^", Caret}, {"~", Tilde}, {"!", Bang}, {"=", Equal}, {"<", Less}, {">", Greater},
}

func (s *scanner) number() Token {
	start := s.pos
	base := 10
	if s.pos+1 < len(s.text) && s.text[s.pos] == '0' {
		switch s.text[s.pos+1] {
		case 'x', 'X':
			base = 16
			s.pos += 2
		case 'b', 'B':
			base = 2
			s.pos += 2
		case 'o', 'O':
			base = 8
			s.pos += 2
		}
	}
	digits := s.scanDigitRun(base, false)
	if !digits {
		s.error("VX-L006", "malformed integer literal", start, s.pos)
	}
	kind := Integer
	if base == 10 && s.pos < len(s.text) && s.text[s.pos] == '.' && !s.has("..") {
		kind = Float
		s.pos++
		s.scanDigitRun(10, true)
	}
	if base == 10 && s.pos < len(s.text) && (s.text[s.pos] == 'e' || s.text[s.pos] == 'E') {
		kind = Float
		s.pos++
		if s.pos < len(s.text) && (s.text[s.pos] == '+' || s.text[s.pos] == '-') {
			s.pos++
		}
		if !s.scanDigitRun(10, false) {
			s.error("VX-L006", "malformed floating literal", start, s.pos)
		}
	}
	suffixStart := s.pos
	for s.pos < len(s.text) && isIdentContinue(s.text[s.pos]) {
		s.pos++
	}
	if suffixStart != s.pos {
		suffix := string(s.text[suffixStart:s.pos])
		valid := map[string]bool{"i8": true, "i16": true, "i32": true, "i64": true, "i128": true, "u8": true, "u16": true, "u32": true, "u64": true, "u128": true, "int": true, "uint": true, "byte": true, "f32": true, "f64": true}
		if !valid[suffix] {
			s.error("VX-L007", "invalid numeric suffix "+strconv.Quote(suffix), suffixStart, s.pos)
		}
		floatSuffix := suffix == "f32" || suffix == "f64"
		if floatSuffix && base != 10 {
			s.error("VX-L007", "floating suffix is not valid on a non-decimal literal", suffixStart, s.pos)
		}
		if kind == Float && !floatSuffix {
			s.error("VX-L007", "integer suffix is not valid on a floating literal", suffixStart, s.pos)
		}
		if floatSuffix {
			kind = Float
		}
	}
	return s.token(kind, start)
}

func (s *scanner) scanDigitRun(base int, allowEmpty bool) bool {
	start := s.pos
	previousDigit := false
	for s.pos < len(s.text) {
		if digitForBase(s.text[s.pos], base) {
			previousDigit = true
			s.pos++
			continue
		}
		if s.text[s.pos] == '_' {
			nextIsDigit := s.pos+1 < len(s.text) && digitForBase(s.text[s.pos+1], base)
			if !previousDigit || !nextIsDigit {
				s.error("VX-L006", "numeric separators must appear between digits", s.pos, s.pos+1)
			}
			previousDigit = false
			s.pos++
			continue
		}
		break
	}
	if s.pos == start {
		return allowEmpty
	}
	return previousDigit
}

func (s *scanner) scanQuoted(quote byte, character bool, byteMode bool) {
	start := s.pos
	s.pos++
	units := 0
	for s.pos < len(s.text) && s.text[s.pos] != quote {
		if s.text[s.pos] == '\n' || s.text[s.pos] == '\r' {
			s.error("VX-L008", "newline in quoted literal", start, s.pos)
			return
		}
		if s.text[s.pos] == '\\' {
			s.pos++
			if s.pos >= len(s.text) {
				break
			}
			switch s.text[s.pos] {
			case '\\', 'n', 'r', 't', '0':
				s.pos++
			case '"', '\'':
				if s.text[s.pos] != quote {
					s.error("VX-L009", "escape does not match the quoted literal", s.pos-1, s.pos+1)
				}
				s.pos++
			case 'x':
				s.pos++
				if !byteMode {
					s.error("VX-L009", "\\x escapes are only valid in byte strings", s.pos-1, s.pos)
				}
				if s.pos+2 > len(s.text) || !isHex(s.text[s.pos]) || !isHex(s.text[s.pos+1]) {
					s.error("VX-L009", "expected two hexadecimal digits after \\x", start, min(s.pos+2, len(s.text)))
				} else {
					s.pos += 2
				}
			case 'u':
				s.pos++
				if byteMode {
					s.error("VX-L009", "Unicode escapes are not valid in byte strings", s.pos-2, s.pos)
				}
				if s.pos >= len(s.text) || s.text[s.pos] != '{' {
					s.error("VX-L009", "expected '{' after \\u", start, s.pos)
					continue
				}
				s.pos++
				digits := s.pos
				for s.pos < len(s.text) && isHex(s.text[s.pos]) {
					s.pos++
				}
				if digits == s.pos || s.pos >= len(s.text) || s.text[s.pos] != '}' {
					s.error("VX-L009", "malformed Unicode escape", digits, s.pos)
				} else {
					value, err := strconv.ParseUint(string(s.text[digits:s.pos]), 16, 32)
					if err != nil || value > utf8.MaxRune || value >= 0xD800 && value <= 0xDFFF {
						s.error("VX-L009", "escape is not a Unicode scalar value", digits, s.pos)
					}
					s.pos++
				}
			default:
				s.error("VX-L009", "invalid escape sequence", s.pos-1, s.pos+1)
				s.pos++
			}
			units++
			continue
		}
		r, n := utf8.DecodeRune(s.text[s.pos:])
		if byteMode && r > 0x7f {
			s.error("VX-L009", "byte strings may contain only ASCII literal characters", s.pos, s.pos+n)
		}
		s.pos += n
		units++
	}
	if s.pos >= len(s.text) {
		s.error("VX-L010", "unterminated quoted literal", start, s.pos)
		return
	}
	s.pos++
	if character && units != 1 {
		s.error("VX-L011", "character literal must contain exactly one Unicode scalar", start, s.pos)
	}
}

func (s *scanner) scanInterpolatedQuoted(start int) {
	s.pos++ // opening quote after the f prefix
	for s.pos < len(s.text) {
		current := s.text[s.pos]
		if current == '"' {
			s.pos++
			return
		}
		if current == '\n' || current == '\r' {
			s.error("VX-L008", "newline in quoted literal", start, s.pos)
			return
		}
		if current == '\\' {
			s.pos++
			if s.pos < len(s.text) {
				if s.text[s.pos] == 'u' && s.pos+1 < len(s.text) && s.text[s.pos+1] == '{' {
					s.pos += 2
					for s.pos < len(s.text) && s.text[s.pos] != '}' && s.text[s.pos] != '\n' && s.text[s.pos] != '\r' {
						s.pos++
					}
					if s.pos < len(s.text) && s.text[s.pos] == '}' {
						s.pos++
					}
				} else {
					s.pos++
				}
			}
			continue
		}
		if current == '{' {
			if s.pos+1 < len(s.text) && s.text[s.pos+1] == '{' {
				s.pos += 2
				continue
			}
			s.pos++
			if !s.skipInterpolationExpression(start) {
				return
			}
			continue
		}
		if current == '}' && s.pos+1 < len(s.text) && s.text[s.pos+1] == '}' {
			s.pos += 2
			continue
		}
		s.pos++
	}
	s.error("VX-L010", "unterminated quoted literal", start, len(s.text))
}

func (s *scanner) skipInterpolationExpression(start int) bool {
	braceDepth := 0
	for s.pos < len(s.text) {
		current := s.text[s.pos]
		switch {
		case current == '"' || current == '\'':
			if !s.skipInterpolationQuoted(current, start) {
				return false
			}
		case current == '`':
			s.pos++
			for s.pos < len(s.text) && s.text[s.pos] != '`' {
				s.pos++
			}
			if s.pos >= len(s.text) {
				s.error("VX-L010", "unterminated raw string in interpolation", start, len(s.text))
				return false
			}
			s.pos++
		case s.has("//"):
			s.pos += 2
			for s.pos < len(s.text) && s.text[s.pos] != '\n' && s.text[s.pos] != '\r' {
				s.pos++
			}
		case current == '\r':
			s.consumeCarriageReturn()
		case s.has("/*"):
			s.pos += 2
			depth := 1
			for s.pos < len(s.text) && depth > 0 {
				switch {
				case s.has("/*"):
					depth++
					s.pos += 2
				case s.has("*/"):
					depth--
					s.pos += 2
				case s.text[s.pos] == '\r':
					s.consumeCarriageReturn()
				default:
					s.pos++
				}
			}
			if depth != 0 {
				s.error("VX-L002", "unterminated block comment", start, len(s.text))
				return false
			}
		case current == '{':
			braceDepth++
			s.pos++
		case current == '}':
			if braceDepth == 0 {
				s.pos++
				return true
			}
			braceDepth--
			s.pos++
		default:
			s.pos++
		}
	}
	s.error("VX-L010", "unterminated interpolation expression", start, len(s.text))
	return false
}

func (s *scanner) skipInterpolationQuoted(quote byte, start int) bool {
	s.pos++
	for s.pos < len(s.text) {
		current := s.text[s.pos]
		if current == quote {
			s.pos++
			return true
		}
		if current == '\n' || current == '\r' {
			s.error("VX-L008", "newline in quoted literal", start, s.pos)
			return false
		}
		if current == '\\' {
			s.pos++
			if s.pos < len(s.text) {
				s.pos++
			}
			continue
		}
		s.pos++
	}
	s.error("VX-L010", "unterminated quoted literal in interpolation", start, len(s.text))
	return false
}

func (s *scanner) canEndStatement(k Kind) bool {
	switch k {
	case Identifier, Integer, Float, String, RawString, ByteString, InterpolatedString, Character, True, False,
		RParen, RBracket, RBrace, Question, Return, Break, Continue:
		return true
	case Greater, ShiftRight:
		return s.genericTypeCloser()
	}
	return false
}

// genericTypeCloser distinguishes a type-argument close from a comparison
// operator for newline semicolon insertion. Angle brackets are only treated
// as type delimiters when the matching opener follows a type-introducing token.
func (s *scanner) genericTypeCloser() bool {
	if len(s.tokens) == 0 {
		return false
	}
	depth := 1
	if s.tokens[len(s.tokens)-1].Kind == ShiftRight {
		depth = 2
	}
	open := -1
	for index := len(s.tokens) - 2; index >= 0; index-- {
		switch s.tokens[index].Kind {
		case Greater:
			depth++
		case ShiftRight:
			depth += 2
		case Less:
			depth--
			if depth <= 0 {
				open = index
				index = -1
			}
		}
	}
	if open < 1 || s.tokens[open-1].Kind != Identifier {
		return false
	}
	nameStart := open - 1
	for nameStart >= 2 && s.tokens[nameStart-1].Kind == Dot && s.tokens[nameStart-2].Kind == Identifier {
		nameStart -= 2
	}
	if nameStart == 0 {
		return false
	}
	switch s.tokens[nameStart-1].Kind {
	case Colon, Arrow, Equal, Ref, Mut, RBracket, Fn, Struct, Enum, Interface:
		return true
	}
	return false
}

func (s *scanner) updateDepth(k Kind) {
	switch k {
	case LParen:
		s.parenDepth++
	case RParen:
		if s.parenDepth > 0 {
			s.parenDepth--
		}
	case LBracket:
		s.bracketDepth++
	case RBracket:
		if s.bracketDepth > 0 {
			s.bracketDepth--
		}
	}
}

func (s *scanner) token(kind Kind, start int) Token {
	return Token{Kind: kind, Span: s.file.Span(start, s.pos), Text: string(s.text[start:s.pos])}
}
func (s *scanner) error(code, message string, start, end int) {
	if start < 0 {
		start = 0
	}
	if end < start {
		end = start
	}
	if end > len(s.text) {
		end = len(s.text)
	}
	s.diagnostics = append(s.diagnostics, Diagnostic{Code: code, Message: message, Span: s.file.Span(start, end)})
}
func (s *scanner) has(text string) bool { return strings.HasPrefix(string(s.text[s.pos:]), text) }
func isIdentStart(b byte) bool          { return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' }
func isIdentContinue(b byte) bool       { return isIdentStart(b) || isDigit(b) }
func isDigit(b byte) bool               { return b >= '0' && b <= '9' }
func isHex(b byte) bool                 { return isDigit(b) || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F' }
func digitForBase(b byte, base int) bool {
	if base == 16 {
		return isHex(b)
	}
	if base == 10 {
		return isDigit(b)
	}
	if base == 8 {
		return b >= '0' && b <= '7'
	}
	return b == '0' || b == '1'
}
