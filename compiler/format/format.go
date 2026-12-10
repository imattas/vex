// Package format provides syntax-preserving canonical formatting for Vex source.
package format

import (
	"bytes"
	"reflect"
	"strings"

	"vex/compiler/lexer"
	"vex/compiler/parser"
	"vex/compiler/source"
)

// Diagnostic describes a lexical or syntactic error that prevents formatting.
type Diagnostic struct {
	Code, Message string
	Span          source.Span
}

// Format validates and canonically prints the supported Vex syntax. Token text
// is copied verbatim, so string and numeric spellings are not normalized.
func Format(file *source.File) ([]byte, []Diagnostic) {
	tokens, lexErrors := lexer.Lex(file)
	if len(lexErrors) != 0 {
		diagnostics := make([]Diagnostic, len(lexErrors))
		for i, diagnostic := range lexErrors {
			diagnostics[i] = Diagnostic{diagnostic.Code, diagnostic.Message, diagnostic.Span}
		}
		return nil, diagnostics
	}
	program, parseErrors := parser.Parse(tokens)
	if len(parseErrors) != 0 {
		diagnostics := make([]Diagnostic, len(parseErrors))
		for i, diagnostic := range parseErrors {
			diagnostics[i] = Diagnostic{diagnostic.Code, diagnostic.Message, diagnostic.Span}
		}
		return nil, diagnostics
	}
	formatted := printTokens(tokens, file.Text)
	checkTokens, lexErrors := lexer.Lex(source.New(file.Name, formatted))
	if len(lexErrors) != 0 {
		return nil, []Diagnostic{{Code: "VX-F001", Message: "formatter produced invalid lexical output", Span: file.Span(0, len(file.Text))}}
	}
	checkProgram, parseErrors := parser.Parse(checkTokens)
	if len(parseErrors) != 0 {
		return nil, []Diagnostic{{Code: "VX-F001", Message: "formatter output does not parse: " + parseErrors[0].Message, Span: file.Span(0, len(file.Text))}}
	}
	if !sameTokenSpellings(tokens, checkTokens) || !sameSyntax(program, checkProgram) {
		return nil, []Diagnostic{{Code: "VX-F003", Message: "formatter changed source tokens or parsed syntax", Span: file.Span(0, len(file.Text))}}
	}
	if !bytes.Equal(formatted, printTokens(checkTokens, formatted)) {
		return nil, []Diagnostic{{Code: "VX-F002", Message: "formatter output is not idempotent", Span: file.Span(0, len(file.Text))}}
	}
	return formatted, nil
}

func sameTokenSpellings(left, right []lexer.Token) bool {
	leftIndex, rightIndex := 0, 0
	for {
		for leftIndex < len(left) && (left[leftIndex].Kind == lexer.Semicolon || left[leftIndex].Kind == lexer.Comma) {
			leftIndex++
		}
		for rightIndex < len(right) && (right[rightIndex].Kind == lexer.Semicolon || right[rightIndex].Kind == lexer.Comma) {
			rightIndex++
		}
		if leftIndex == len(left) || rightIndex == len(right) {
			return leftIndex == len(left) && rightIndex == len(right)
		}
		if left[leftIndex].Kind != right[rightIndex].Kind || left[leftIndex].Text != right[rightIndex].Text {
			return false
		}
		leftIndex++
		rightIndex++
	}
}

func sameSyntax(left, right *parser.Program) bool {
	normalizeSpans(reflect.ValueOf(left))
	normalizeSpans(reflect.ValueOf(right))
	return reflect.DeepEqual(left, right)
}

var spanType = reflect.TypeOf(source.Span{})

func normalizeSpans(value reflect.Value) {
	if !value.IsValid() {
		return
	}
	if value.Type() == spanType {
		if value.CanSet() {
			value.Set(reflect.Zero(spanType))
		}
		return
	}
	switch value.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !value.IsNil() {
			normalizeSpans(value.Elem())
		}
	case reflect.Struct:
		for index := 0; index < value.NumField(); index++ {
			field := value.Field(index)
			if field.CanSet() {
				normalizeSpans(field)
			}
		}
	case reflect.Slice, reflect.Array:
		for index := 0; index < value.Len(); index++ {
			normalizeSpans(value.Index(index))
		}
	}
}

func printTokens(tokens []lexer.Token, sourceText []byte) []byte {
	type braceContext struct {
		parens, brackets int
		list             bool
	}
	var out bytes.Buffer
	indent, parens, brackets := 0, 0, 0
	var braceContexts []braceContext
	lineStart := true
	previous := lexer.Invalid
	genericOpen, genericClose := genericAngleTokens(tokens)
	prefixOperators := prefixOperatorTokens(tokens)
	multilineLists := multilineExpressionListLayout(tokens, genericOpen, genericClose, sourceText)
	writeIndent := func() {
		if lineStart {
			out.WriteString(strings.Repeat("    ", max(0, indent)))
			lineStart = false
		}
	}

	for index, token := range tokens {
		if token.Kind == lexer.EOF {
			break
		}
		if multilineLists.closers[index] && previous != lexer.Comma {
			trimSpace(&out)
			out.WriteByte(',')
			previous = lexer.Comma
		}
		for _, trivia := range token.LeadingTrivia {
			if trivia.Kind == lexer.WhitespaceTrivia {
				continue
			}
			if !lineStart && !endsLine(&out) {
				out.WriteByte(' ')
			}
			writeIndent()
			out.WriteString(trivia.Text)
			if trivia.Kind == lexer.LineCommentTrivia || trivia.Kind == lexer.DocCommentTrivia && strings.HasPrefix(trivia.Text, "///") {
				out.WriteByte('\n')
				lineStart = true
			} else if strings.ContainsAny(trivia.Text, "\r\n") {
				out.WriteByte('\n')
				lineStart = true
			} else {
				out.WriteByte(' ')
			}
		}

		if token.Kind == lexer.Semicolon {
			if token.Inserted {
				if len(braceContexts) > 0 {
					context := &braceContexts[len(braceContexts)-1]
					if context.list && parens == context.parens && brackets == context.brackets {
						out.WriteByte(',')
						newline(&out, &lineStart)
						previous = lexer.Semicolon
						continue
					}
				}
				newline(&out, &lineStart)
			} else {
				writeIndent()
				out.WriteByte(';')
				newline(&out, &lineStart)
			}
			previous = lexer.Semicolon
			continue
		}

		if token.Kind == lexer.RBrace {
			if len(braceContexts) > 0 && braceContexts[len(braceContexts)-1].list && previous != lexer.Comma && previous != lexer.Semicolon && previous != lexer.LBrace {
				trimSpace(&out)
				out.WriteByte(',')
			}
			if previous != lexer.LBrace {
				newline(&out, &lineStart)
				indent--
			}
			if len(braceContexts) > 0 {
				braceContexts = braceContexts[:len(braceContexts)-1]
			}
		}
		if token.Kind == lexer.RParen {
			if multilineLists.closers[index] {
				indent--
				newline(&out, &lineStart)
			}
			parens--
		}
		if token.Kind == lexer.RBracket {
			if multilineLists.closers[index] {
				indent--
				newline(&out, &lineStart)
			}
			brackets--
		}
		if genericClose[index] && multilineLists.closers[index] {
			indent--
			newline(&out, &lineStart)
		}

		if token.Kind == lexer.Comma {
			bracedListComma := false
			if len(braceContexts) > 0 {
				context := &braceContexts[len(braceContexts)-1]
				if parens == context.parens && brackets == context.brackets && !multilineLists.genericCommas[index] {
					context.list = true
					bracedListComma = true
				}
			}
			trimSpace(&out)
			writeIndent()
			out.WriteByte(',')
			trailingDelimiter := index+1 < len(tokens) && (tokens[index+1].Kind == lexer.RParen || tokens[index+1].Kind == lexer.RBracket || genericClose[index+1])
			if bracedListComma || multilineLists.commas[index] && !trailingDelimiter {
				newline(&out, &lineStart)
			} else if !trailingDelimiter {
				out.WriteByte(' ')
				lineStart = false
			}
			previous = token.Kind
			continue
		}
		if token.Kind == lexer.Colon {
			trimSpace(&out)
			writeIndent()
			out.WriteString(": ")
			lineStart = false
			previous = token.Kind
			continue
		}

		space := needsSpace(previous, token.Kind)
		if token.Kind == lexer.DotDot || token.Kind == lexer.DotDotEqual {
			space = false
		}
		if token.Kind == lexer.Mut && previous == lexer.RBracket && index >= 2 && tokens[index-2].Kind == lexer.LBracket {
			space = false
		}
		if isOperator(token.Kind) && prefixOperators[index] && isOperator(previous) && !prefixOperators[index-1] {
			space = true
		}
		if (token.Kind == lexer.Ampersand || token.Kind == lexer.Star) && !prefixOperators[index] {
			space = true
		}
		if index > 0 && ((previous == lexer.Ampersand || previous == lexer.Star) && !prefixOperators[index-1]) {
			space = true
		}
		if index > 0 && prefixOperators[index-1] {
			space = false
		}
		if token.Kind == lexer.RParen && previous == lexer.Comma {
			space = false
		}
		if genericOpen[index] || genericOpen[index-1] || genericClose[index] {
			space = false
		}
		if index > 0 && genericClose[index-1] && (token.Kind == lexer.LParen || token.Kind == lexer.Dot || token.Kind == lexer.LBracket) {
			space = false
		}
		if space && !lineStart {
			out.WriteByte(' ')
		}
		writeIndent()
		out.WriteString(token.Text)

		switch token.Kind {
		case lexer.LBrace:
			parentList := len(braceContexts) > 0 && braceContexts[len(braceContexts)-1].list
			braceContexts = append(braceContexts, braceContext{parens: parens, brackets: brackets, list: isBracedList(tokens, index, parentList)})
			if index+1 < len(tokens) && tokens[index+1].Kind != lexer.RBrace {
				indent++
				newline(&out, &lineStart)
			}
		case lexer.RBrace:
			if index+1 < len(tokens) && tokens[index+1].Kind != lexer.Semicolon && tokens[index+1].Kind != lexer.Comma && tokens[index+1].Kind != lexer.Dot && tokens[index+1].Kind != lexer.LParen && tokens[index+1].Kind != lexer.RParen && tokens[index+1].Kind != lexer.Else && tokens[index+1].Kind != lexer.FatArrow && tokens[index+1].Kind != lexer.Pipe && tokens[index+1].Kind != lexer.Equal && tokens[index+1].Kind != lexer.EOF {
				newline(&out, &lineStart)
			}
		case lexer.LParen:
			parens++
			if multilineLists.opens[index] {
				indent++
				newline(&out, &lineStart)
			}
		case lexer.LBracket:
			brackets++
			if multilineLists.opens[index] {
				indent++
				newline(&out, &lineStart)
			}
		case lexer.Less:
			if genericOpen[index] && multilineLists.opens[index] {
				indent++
				newline(&out, &lineStart)
			}
		}
		previous = token.Kind
	}
	trimSpace(&out)
	if out.Len() > 0 && !bytes.HasSuffix(out.Bytes(), []byte("\n")) {
		out.WriteByte('\n')
	}
	return out.Bytes()
}

type multilineListLayout struct {
	opens, closers, commas map[int]bool
	genericCommas          map[int]bool
}

func multilineExpressionListLayout(tokens []lexer.Token, genericOpen, genericClose map[int]bool, sourceText []byte) multilineListLayout {
	layout := multilineListLayout{opens: make(map[int]bool), closers: make(map[int]bool), commas: make(map[int]bool), genericCommas: make(map[int]bool)}
	type genericCandidate struct {
		open   int
		commas []int
	}
	sharedCloserCandidates := make(map[int][]genericCandidate)
	for open, token := range tokens {
		if token.Kind != lexer.LParen && token.Kind != lexer.LBracket {
			continue
		}
		close, multiline, commas := scanDelimitedList(tokens, open)
		if !multiline && close >= 0 && len(commas) > 0 && exceedsLineWidth(sourceText, tokens[close].Span.End) {
			multiline = true
		}
		if !multiline || close < 0 || token.Kind == lexer.LBracket && len(commas) == 0 {
			continue
		}
		if token.Kind == lexer.LParen && !isCallOrParameterList(tokens, open) && len(commas) == 0 {
			continue
		}
		layout.opens[open] = true
		layout.closers[close] = true
		for _, comma := range commas {
			layout.commas[comma] = true
		}
	}
	for open := range genericOpen {
		close, multiline, commas := scanGenericList(tokens, open, genericOpen, genericClose)
		for _, comma := range commas {
			layout.genericCommas[comma] = true
		}
		if !multiline || close < 0 || len(commas) == 0 {
			continue
		}
		if tokens[close].Kind == lexer.ShiftRight {
			sharedCloserCandidates[close] = append(sharedCloserCandidates[close], genericCandidate{open: open, commas: commas})
			continue
		}
		layout.opens[open] = true
		layout.closers[close] = true
		for _, comma := range commas {
			layout.commas[comma] = true
		}
	}
	// A shared `>>` can safely receive a trailing comma when exactly one
	// multiline generic list closes there: the comma belongs to that inner
	// list, and the parser splits `>>` while consuming nested type closers. If
	// multiple lists at that token need trailing commas, leave them compact;
	// inserting both commas would require rewriting the shared token.
	for close, candidates := range sharedCloserCandidates {
		if len(candidates) != 1 {
			continue
		}
		candidate := candidates[0]
		layout.opens[candidate.open] = true
		layout.closers[close] = true
		for _, comma := range candidate.commas {
			layout.commas[comma] = true
		}
	}
	return layout
}

const formatterLineWidth = 100

func exceedsLineWidth(text []byte, end int) bool {
	if end < 0 || end > len(text) {
		return false
	}
	lineStart := bytes.LastIndexByte(text[:end], '\n') + 1
	return end-lineStart > formatterLineWidth
}

func scanGenericList(tokens []lexer.Token, open int, genericOpen, genericClose map[int]bool) (int, bool, []int) {
	depth, multiline := 1, false
	var commas []int
	for index := open + 1; index < len(tokens); index++ {
		for _, trivia := range tokens[index].LeadingTrivia {
			if strings.ContainsAny(trivia.Text, "\r\n") {
				multiline = true
			}
		}
		if genericOpen[index] {
			depth++
		}
		if genericClose[index] {
			if tokens[index].Kind == lexer.ShiftRight {
				depth -= 2
			} else {
				depth--
			}
			if depth <= 0 {
				return index, multiline, commas
			}
			continue
		}
		if depth == 1 && tokens[index].Kind == lexer.Comma {
			commas = append(commas, index)
		}
		if tokens[index].Kind == lexer.Semicolon || tokens[index].Kind == lexer.Equal || tokens[index].Kind == lexer.FatArrow || tokens[index].Kind == lexer.LBrace || tokens[index].Kind == lexer.RBrace {
			return -1, multiline, commas
		}
	}
	return -1, multiline, commas
}

func isCallOrParameterList(tokens []lexer.Token, open int) bool {
	if open == 0 {
		return false
	}
	switch tokens[open-1].Kind {
	case lexer.Identifier, lexer.RParen, lexer.RBracket, lexer.Question, lexer.Greater, lexer.ShiftRight, lexer.Fn:
		return true
	default:
		return false
	}
}

func scanDelimitedList(tokens []lexer.Token, open int) (int, bool, []int) {
	if open < 0 || open >= len(tokens) {
		return -1, false, nil
	}
	stack := []lexer.Kind{tokens[open].Kind}
	multiline := false
	var commas []int
	for index := open + 1; index < len(tokens); index++ {
		if len(stack) == 1 {
			for _, trivia := range tokens[index].LeadingTrivia {
				if strings.ContainsAny(trivia.Text, "\r\n") {
					multiline = true
				}
			}
		}
		switch tokens[index].Kind {
		case lexer.LParen, lexer.LBracket, lexer.LBrace:
			stack = append(stack, tokens[index].Kind)
		case lexer.Comma:
			if len(stack) == 1 {
				commas = append(commas, index)
			}
		case lexer.RParen, lexer.RBracket, lexer.RBrace:
			if len(stack) == 0 {
				return -1, multiline, commas
			}
			expected := matchingOpen(tokens[index].Kind)
			if stack[len(stack)-1] != expected {
				return -1, multiline, commas
			}
			stack = stack[:len(stack)-1]
			if len(stack) == 0 {
				return index, multiline, commas
			}
		}
	}
	return -1, multiline, commas
}

func matchingOpen(close lexer.Kind) lexer.Kind {
	switch close {
	case lexer.RParen:
		return lexer.LParen
	case lexer.RBracket:
		return lexer.LBracket
	case lexer.RBrace:
		return lexer.LBrace
	default:
		return lexer.Invalid
	}
}

// genericAngleTokens identifies angle brackets in type arguments and the
// explicit `::<T>` call form, so the formatter doesn't space them like
// comparison operators. Generic syntax is recognized only in type positions
// or inside an already recognized generic argument list.
func genericAngleTokens(tokens []lexer.Token) (map[int]bool, map[int]bool) {
	opens, closes := make(map[int]bool), make(map[int]bool)
	for index, token := range tokens {
		if token.Kind != lexer.Less || !genericAngleStart(tokens, index, opens) {
			continue
		}
		depth := 1
		for at := index + 1; at < len(tokens); at++ {
			switch tokens[at].Kind {
			case lexer.Less:
				depth++
			case lexer.Greater:
				depth--
				if depth == 0 {
					opens[index], closes[at] = true, true
					at = len(tokens)
				}
			case lexer.ShiftRight:
				depth -= 2
				if depth <= 0 {
					opens[index], closes[at] = true, true
					at = len(tokens)
				}
			case lexer.Semicolon, lexer.Equal, lexer.FatArrow, lexer.LBrace, lexer.RBrace:
				depth = -1
				at = len(tokens)
			}
		}
	}
	return opens, closes
}

func genericAngleStart(tokens []lexer.Token, index int, knownOpens map[int]bool) bool {
	if index > 0 && tokens[index-1].Kind == lexer.ColonColon {
		return true
	}
	if index == 0 || tokens[index-1].Kind != lexer.Identifier {
		return false
	}
	nameStart := index - 1
	for nameStart >= 2 && tokens[nameStart-1].Kind == lexer.Dot && tokens[nameStart-2].Kind == lexer.Identifier {
		nameStart -= 2
	}
	if nameStart == 0 {
		return false
	}
	context := tokens[nameStart-1].Kind
	switch context {
	case lexer.Colon, lexer.Arrow, lexer.Equal, lexer.Ref, lexer.Mut, lexer.RBracket, lexer.Fn, lexer.Struct, lexer.Enum, lexer.Interface:
		return true
	case lexer.Less:
		return knownOpens[nameStart-1]
	case lexer.Comma:
		for at := nameStart - 1; at >= 0; at-- {
			if knownOpens[at] {
				return true
			}
			if tokens[at].Kind == lexer.Semicolon || tokens[at].Kind == lexer.LBrace || tokens[at].Kind == lexer.RBrace {
				break
			}
		}
	}
	return false
}

func isBracedList(tokens []lexer.Token, index int, parentList bool) bool {
	if index >= 2 && (tokens[index-2].Kind == lexer.Struct || tokens[index-2].Kind == lexer.Enum) || index >= 3 && tokens[index-3].Kind == lexer.Pub && (tokens[index-2].Kind == lexer.Struct || tokens[index-2].Kind == lexer.Enum) {
		return true
	}
	if index > 0 && tokens[index-1].Kind == lexer.FatArrow {
		return false
	}
	if index == 0 || tokens[index-1].Kind != lexer.Identifier {
		return false
	}
	if parentList {
		return true
	}
	if index >= 2 {
		switch tokens[index-2].Kind {
		case lexer.Equal, lexer.Return, lexer.Comma, lexer.LParen, lexer.FatArrow:
			return true
		}
	}
	return false
}

func needsSpace(previous, current lexer.Kind) bool {
	if previous == lexer.Invalid || current == lexer.Dot || current == lexer.DotDot || current == lexer.DotDotEqual || current == lexer.ColonColon || current == lexer.Question || current == lexer.Comma || current == lexer.Semicolon || current == lexer.RParen || current == lexer.RBracket || current == lexer.RBrace || current == lexer.LParen && (previous == lexer.Identifier || previous == lexer.RParen || previous == lexer.RBracket || previous == lexer.Fn) || current == lexer.LBracket && (previous == lexer.Identifier || previous == lexer.RParen || previous == lexer.RBracket) {
		return false
	}
	if previous == lexer.Dot || previous == lexer.DotDot || previous == lexer.DotDotEqual || previous == lexer.ColonColon || previous == lexer.Question || previous == lexer.LParen || previous == lexer.LBracket || previous == lexer.LBrace || previous == lexer.Colon || previous == lexer.Comma {
		return false
	}
	if isOperator(previous) || isOperator(current) {
		if current == lexer.Ampersand || current == lexer.Star || current == lexer.Bang || current == lexer.Tilde && !isExpressionEnd(previous) {
			return isExpressionEnd(previous) || previous >= lexer.Module && previous <= lexer.Mut
		}
		if previous == lexer.Ampersand || previous == lexer.Star || previous == lexer.Bang || previous == lexer.Tilde {
			return false
		}
		return true
	}
	return true
}

func prefixOperatorTokens(tokens []lexer.Token) map[int]bool {
	result := make(map[int]bool)
	for index, token := range tokens {
		switch token.Kind {
		case lexer.Ampersand, lexer.Star, lexer.Plus, lexer.Minus, lexer.Bang, lexer.Tilde:
		default:
			continue
		}
		if index == 0 || !isExpressionEnd(tokens[index-1].Kind) {
			result[index] = true
		}
	}
	return result
}

func isOperator(kind lexer.Kind) bool {
	switch kind {
	case lexer.Plus, lexer.Minus, lexer.Star, lexer.Slash, lexer.Percent, lexer.Ampersand, lexer.Pipe, lexer.Caret, lexer.Tilde, lexer.Bang, lexer.Equal, lexer.EqualEqual, lexer.BangEqual, lexer.Less, lexer.Greater, lexer.LessEqual, lexer.GreaterEqual, lexer.AndAnd, lexer.OrOr, lexer.ShiftLeft, lexer.ShiftRight, lexer.PlusEqual, lexer.MinusEqual, lexer.StarEqual, lexer.SlashEqual, lexer.PercentEqual, lexer.AmpersandEqual, lexer.PipeEqual, lexer.CaretEqual, lexer.Arrow, lexer.FatArrow:
		return true
	default:
		return false
	}
}

func isExpressionEnd(kind lexer.Kind) bool {
	switch kind {
	case lexer.Identifier, lexer.Integer, lexer.Float, lexer.String, lexer.RawString, lexer.ByteString, lexer.InterpolatedString, lexer.Character, lexer.True, lexer.False, lexer.RParen, lexer.RBracket, lexer.RBrace, lexer.Question:
		return true
	default:
		return false
	}
}

func newline(out *bytes.Buffer, lineStart *bool) {
	trimSpace(out)
	if out.Len() > 0 && !bytes.HasSuffix(out.Bytes(), []byte("\n")) {
		out.WriteByte('\n')
	}
	*lineStart = true
}

func trimSpace(out *bytes.Buffer) {
	for out.Len() > 0 {
		b := out.Bytes()[out.Len()-1]
		if b != ' ' && b != '\t' && b != '\r' && b != '\n' {
			return
		}
		out.Truncate(out.Len() - 1)
	}
}

func endsLine(text *bytes.Buffer) bool { return bytes.HasSuffix(text.Bytes(), []byte("\n")) }
