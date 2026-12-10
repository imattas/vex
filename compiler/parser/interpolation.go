package parser

import (
	"strings"

	"vex/compiler/lexer"
	"vex/compiler/source"
)

func (p *parser) interpolatedString(token lexer.Token) Expr {
	result := &InterpolatedStringExpr{Span: token.Span}
	text := token.Text
	if len(text) < 3 || text[:2] != `f"` || text[len(text)-1] != '"' {
		p.error("VX-P021", "malformed interpolated string token", token.Span)
		return result
	}
	content := text[2 : len(text)-1]
	contentStart := token.Span.Start + 2
	var literal strings.Builder
	literalStart := 0
	flushLiteral := func(end int) {
		if literal.Len() == 0 {
			literalStart = end
			return
		}
		decoded, err := lexer.DecodeStringLiteral(`"` + literal.String() + `"`)
		if err != nil {
			p.error("VX-P021", "invalid interpolated string text: "+err.Error(), p.span(contentStart+literalStart, contentStart+end))
			literal.Reset()
			literalStart = end
			return
		}
		result.Segments = append(result.Segments, InterpolatedStringSegment{Text: decoded, Span: p.span(contentStart+literalStart, contentStart+end)})
		literal.Reset()
		literalStart = end
	}
	for index := 0; index < len(content); {
		switch content[index] {
		case '{':
			if index+1 < len(content) && content[index+1] == '{' {
				literal.WriteByte('{')
				index += 2
				continue
			}
			flushLiteral(index)
			close := interpolationClose(content, index+1)
			if close < 0 {
				p.error("VX-P021", "missing '}' in interpolated string", p.span(contentStart+index, token.Span.End-1))
				return result
			}
			expressionStart := contentStart + index + 1
			expression, diagnostics := parseEmbeddedExpression(token.Span.File, []byte(content[index+1:close]), expressionStart, p.depth)
			p.diagnostics = append(p.diagnostics, diagnostics...)
			result.Segments = append(result.Segments, InterpolatedStringSegment{Value: expression, Span: p.span(contentStart+index, contentStart+close+1)})
			index = close + 1
			literalStart = index
		case '}':
			if index+1 < len(content) && content[index+1] == '}' {
				literal.WriteByte('}')
				index += 2
				continue
			}
			p.error("VX-P021", "single '}' in interpolated string must be escaped as '}}'", p.span(contentStart+index, contentStart+index+1))
			return result
		default:
			literal.WriteByte(content[index])
			index++
		}
	}
	flushLiteral(len(content))
	return result
}

func parseEmbeddedExpression(file string, text []byte, offset, parentDepth int) (Expr, []Diagnostic) {
	embeddedFile := source.New(file, text)
	tokens, lexicalDiagnostics := lexer.Lex(embeddedFile)
	for index := range tokens {
		tokens[index].Span.Start += offset
		tokens[index].Span.End += offset
		for triviaIndex := range tokens[index].LeadingTrivia {
			tokens[index].LeadingTrivia[triviaIndex].Span.Start += offset
			tokens[index].LeadingTrivia[triviaIndex].Span.End += offset
		}
	}
	p := &parser{tokens: tokens, pos: 0, depth: parentDepth, sourceName: file, parenthesized: make(map[Expr]bool)}
	expression := p.expression(0)
	if p.at(lexer.Semicolon) && p.current().Inserted && p.pos+1 < len(p.tokens) && p.tokens[p.pos+1].Kind == lexer.EOF {
		p.advance()
	}
	if !p.at(lexer.EOF) {
		p.error("VX-P021", "expected one expression inside interpolation braces", p.current().Span)
	}
	diagnostics := append([]Diagnostic(nil), p.diagnostics...)
	for _, diagnostic := range lexicalDiagnostics {
		span := diagnostic.Span
		span.Start += offset
		span.End += offset
		diagnostics = append(diagnostics, Diagnostic{Code: "VX-P021", Message: "invalid interpolated expression: " + diagnostic.Message, Span: span})
	}
	return expression, diagnostics
}

func interpolationClose(text string, start int) int {
	braceDepth := 0
	blockCommentDepth := 0
	var quote byte
	rawString := false
	lineComment := false
	for index := start; index < len(text); index++ {
		current := text[index]
		if lineComment {
			if current == '\n' || current == '\r' {
				lineComment = false
			}
			continue
		}
		if blockCommentDepth > 0 {
			if index+1 < len(text) && text[index:index+2] == "/*" {
				blockCommentDepth++
				index++
			} else if index+1 < len(text) && text[index:index+2] == "*/" {
				blockCommentDepth--
				index++
			}
			continue
		}
		if rawString {
			if current == '`' {
				rawString = false
			}
			continue
		}
		if quote != 0 {
			if current == '\\' {
				index++
				continue
			}
			if current == quote {
				quote = 0
			}
			continue
		}
		if index+1 < len(text) && text[index:index+2] == "//" {
			lineComment = true
			index++
			continue
		}
		if index+1 < len(text) && text[index:index+2] == "/*" {
			blockCommentDepth = 1
			index++
			continue
		}
		switch current {
		case '"', '\'':
			quote = current
		case '`':
			rawString = true
		case '{':
			braceDepth++
		case '}':
			if braceDepth == 0 {
				return index
			}
			braceDepth--
		}
	}
	return -1
}
