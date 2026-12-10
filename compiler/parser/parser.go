package parser

import (
	"strings"

	"vex/compiler/lexer"
	"vex/compiler/source"
)

const maxExpressionChain = 512

type Diagnostic struct {
	Code, Message string
	Span          source.Span
}

type parser struct {
	tokens []lexer.Token
	// depth bounds total recursive parser calls; typeDepth applies the stricter
	// grammar-specific limit without treating ancestor blocks as nested types.
	pos, depth      int
	typeDepth       int
	sourceName      string
	moduleName      string
	noStructLiteral bool
	parenthesized   map[Expr]bool
	recoveringBlock bool
	diagnostics     []Diagnostic
}

func Parse(tokens []lexer.Token) (*Program, []Diagnostic) {
	// Nested generic type parsing may split a lexed `>>` token into two `>`
	// tokens. Keep that parser-only rewrite private to this invocation.
	tokens = append([]lexer.Token(nil), tokens...)
	p := &parser{tokens: tokens, parenthesized: make(map[Expr]bool)}
	if len(tokens) > 0 {
		p.sourceName = tokens[0].Span.File
	}
	program := p.file()
	return program, p.diagnostics
}

func (p *parser) file() *Program {
	start := p.current().Span.Start
	program := &Program{Span: p.span(start, start)}
	if _, ok := p.expect(lexer.Module, "expected 'module' declaration"); ok {
		name, _ := p.expect(lexer.Identifier, "expected module name")
		program.Module = name.Text
		p.moduleName = name.Text
		p.terminator()
	} else {
		p.synchronizeTop()
	}
	p.skipSemicolons()
	for p.at(lexer.Import) {
		program.Imports = append(program.Imports, p.importDecl())
		p.skipSemicolons()
	}
	for !p.at(lexer.EOF) {
		before := p.pos
		if decl := p.declaration(); decl != nil {
			program.Declarations = append(program.Declarations, decl)
		}
		if p.pos == before {
			p.advance()
		}
		p.skipSemicolons()
	}
	program.Span.End = p.current().Span.End
	return program
}

func (p *parser) importDecl() Import {
	start := p.advance().Span.Start
	path, ok := p.expect(lexer.String, "expected quoted import path")
	imp := Import{Span: p.span(start, path.Span.End)}
	if ok {
		imp.Path, _ = lexer.DecodeStringLiteral(path.Text)
	}
	if p.match(lexer.As) {
		name, _ := p.expect(lexer.Identifier, "expected import alias")
		imp.Alias = name.Text
		imp.Span.End = name.Span.End
	}
	p.terminator()
	return imp
}

func (p *parser) declaration() Decl {
	start := p.current().Span.Start
	public := p.match(lexer.Pub)
	if p.match(lexer.Interface) {
		name, _ := p.expect(lexer.Identifier, "expected interface name")
		decl := &InterfaceDecl{Public: public, Name: name.Text}
		p.rejectUnsupportedGenericParameters("generic interface declarations")
		p.expectHeaderBrace("expected '{' after interface name")
		p.skipSemicolons()
		for !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
			methodStart := p.current().Span.Start
			p.expect(lexer.Fn, "expected method signature")
			methodName, _ := p.expect(lexer.Identifier, "expected interface method name")
			method := InterfaceMethod{Name: methodName.Text}
			p.expect(lexer.LParen, "expected '(' after method name")
			if !p.at(lexer.RParen) {
				for {
					parameterStart := p.current().Span.Start
					parameterName, _ := p.expect(lexer.Identifier, "expected parameter name")
					p.expect(lexer.Colon, "expected ':' after parameter name")
					parameterType := p.parseType()
					method.Parameters = append(method.Parameters, Parameter{Name: parameterName.Text, Type: parameterType, Span: p.span(parameterStart, p.previous().Span.End)})
					if !p.match(lexer.Comma) || p.at(lexer.RParen) {
						break
					}
				}
			}
			p.expect(lexer.RParen, "expected ')' after interface method parameters")
			if p.match(lexer.Arrow) {
				method.Result = p.parseType()
			}
			method.Span = p.span(methodStart, p.previous().Span.End)
			decl.Methods = append(decl.Methods, method)
			p.terminator()
			p.skipSemicolons()
		}
		end, _ := p.expect(lexer.RBrace, "expected '}' after interface methods")
		decl.Span = p.span(start, end.Span.End)
		p.terminator()
		return decl
	}
	if p.match(lexer.Impl) {
		decl := &ImplDecl{Target: p.parseType(), ModulePath: p.moduleName}
		p.expectHeaderBrace("expected '{' after impl target")
		p.skipSemicolons()
		for !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
			methodStart := p.current().Span.Start
			methodPublic := p.match(lexer.Pub)
			if !p.match(lexer.Fn) {
				p.error("VX-P001", "expected method declaration in impl block", p.current().Span)
				p.synchronizeImplMethod()
				p.skipSemicolons()
				continue
			}
			decl.Methods = append(decl.Methods, p.functionDeclaration(methodStart, methodPublic))
			p.skipSemicolons()
		}
		end, _ := p.expect(lexer.RBrace, "expected '}' after impl methods")
		decl.Span = p.span(start, end.Span.End)
		p.terminator()
		return decl
	}
	if p.match(lexer.Type) {
		name, _ := p.expect(lexer.Identifier, "expected type alias name")
		p.expect(lexer.Equal, "expected '=' in type alias")
		decl := &TypeAlias{Public: public, Name: name.Text, Target: p.parseType()}
		p.typeTerminator()
		decl.Span = p.span(start, p.previous().Span.End)
		return decl
	}
	if p.match(lexer.Struct) {
		name, _ := p.expect(lexer.Identifier, "expected struct name")
		decl := &StructDecl{Public: public, Name: name.Text, ModulePath: p.moduleName}
		if p.match(lexer.Less) {
			seen := make(map[string]bool)
			for !p.at(lexer.Greater) && !p.at(lexer.EOF) {
				parameter, _ := p.genericTypeParameter(seen, "struct")
				if parameter != "" {
					decl.TypeParameters = append(decl.TypeParameters, parameter)
				}
				if !p.match(lexer.Comma) {
					break
				}
			}
			if len(decl.TypeParameters) == 0 {
				p.error("VX-P008", "generic struct declaration requires at least one type parameter", p.current().Span)
			}
			p.expectTypeGreater("expected '>' after struct type parameters")
		}
		p.expectHeaderBrace("expected '{' after struct name")
		p.skipSemicolons()
		for !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
			fieldStart := p.current().Span.Start
			fieldPublic := p.match(lexer.Pub)
			fieldName, _ := p.expect(lexer.Identifier, "expected struct field name")
			p.expect(lexer.Colon, "expected ':' after struct field name")
			fieldType := p.parseType()
			decl.Fields = append(decl.Fields, StructField{Public: fieldPublic, Name: fieldName.Text, Type: fieldType, Span: p.span(fieldStart, p.previous().Span.End)})
			if p.match(lexer.Comma) {
				p.skipSemicolons()
				continue
			}
			if p.match(lexer.Semicolon) {
				p.skipSemicolons()
				continue
			}
			if !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
				p.error("VX-P008", "expected a comma, newline or '}' after struct field", p.current().Span)
				for !p.at(lexer.Semicolon) && !p.at(lexer.Comma) && !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
					p.advance()
				}
				p.match(lexer.Comma)
				p.skipSemicolons()
			}
		}
		end, _ := p.expect(lexer.RBrace, "expected '}' after struct fields")
		decl.Span = p.span(start, end.Span.End)
		p.terminator()
		return decl
	}
	if p.match(lexer.Enum) {
		name, _ := p.expect(lexer.Identifier, "expected enum name")
		decl := &EnumDecl{Public: public, Name: name.Text, ModulePath: p.moduleName}
		if p.match(lexer.Less) {
			seen := make(map[string]bool)
			for !p.at(lexer.Greater) && !p.at(lexer.EOF) {
				parameter, _ := p.genericTypeParameter(seen, "enum")
				if parameter != "" {
					decl.TypeParameters = append(decl.TypeParameters, parameter)
				}
				if !p.match(lexer.Comma) {
					break
				}
			}
			p.expect(lexer.Greater, "expected '>' after enum type parameters")
		}
		p.expectHeaderBrace("expected '{' after enum name")
		p.skipSemicolons()
		for !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
			variantStart := p.current().Span.Start
			variantName, _ := p.expect(lexer.Identifier, "expected enum variant name")
			variant := EnumVariant{Name: variantName.Text}
			if p.match(lexer.LParen) {
				for !p.at(lexer.RParen) && !p.at(lexer.EOF) {
					fieldStart := p.current().Span.Start
					fieldType := p.parseType()
					variant.Fields = append(variant.Fields, EnumField{Type: fieldType, Span: p.span(fieldStart, p.previous().Span.End)})
					if !p.match(lexer.Comma) {
						break
					}
				}
				p.expect(lexer.RParen, "expected ')' after enum payload types")
			} else if p.match(lexer.LBrace) {
				p.skipSemicolons()
				for !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
					fieldStart := p.current().Span.Start
					fieldName, _ := p.expect(lexer.Identifier, "expected enum payload field name")
					p.expect(lexer.Colon, "expected ':' after enum payload field name")
					fieldType := p.parseType()
					variant.Fields = append(variant.Fields, EnumField{Name: fieldName.Text, Type: fieldType, Span: p.span(fieldStart, p.previous().Span.End)})
					if p.match(lexer.Comma) {
						p.skipSemicolons()
						continue
					}
					if p.match(lexer.Semicolon) {
						p.skipSemicolons()
						continue
					}
					break
				}
				p.expect(lexer.RBrace, "expected '}' after enum payload fields")
			}
			variant.Span = p.span(variantStart, p.previous().Span.End)
			decl.Variants = append(decl.Variants, variant)
			if p.match(lexer.Comma) {
				p.skipSemicolons()
				continue
			}
			if p.match(lexer.Semicolon) {
				p.skipSemicolons()
				continue
			}
			if !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
				p.error("VX-P008", "expected a comma, newline or '}' after enum variant", p.current().Span)
				for !p.at(lexer.Semicolon) && !p.at(lexer.Comma) && !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
					p.advance()
				}
				p.match(lexer.Comma)
				p.skipSemicolons()
			}
		}
		end, _ := p.expect(lexer.RBrace, "expected '}' after enum variants")
		decl.Span = p.span(start, end.Span.End)
		p.terminator()
		return decl
	}
	if p.match(lexer.Const) {
		name, _ := p.expect(lexer.Identifier, "expected constant name")
		decl := &Constant{Public: public, Name: name.Text}
		if p.match(lexer.Colon) {
			decl.Type = p.parseType()
		}
		p.expect(lexer.Equal, "expected '=' in constant declaration")
		decl.Value = p.expression(0)
		p.terminator()
		decl.Span = p.span(start, p.previous().Span.End)
		return decl
	}
	if !p.at(lexer.Fn) {
		p.error("VX-P001", "expected type alias, function or constant declaration", p.current().Span)
		p.synchronizeTop()
		return nil
	}
	p.advance()
	return p.functionDeclaration(start, public)
}

// functionDeclaration parses a function after its `fn` token has been read.
func (p *parser) functionDeclaration(start int, public bool) *Function {
	name, ok := p.expect(lexer.Identifier, "expected function name")
	fn := &Function{Public: public, Name: name.Text, ModulePath: p.moduleName}
	if !ok {
		fn.Name = "<error>"
	}
	if p.match(lexer.Less) {
		seen := make(map[string]bool)
		for !p.at(lexer.Greater) && !p.at(lexer.ShiftRight) && !p.at(lexer.EOF) {
			parameter, bounds := p.genericTypeParameter(seen, "function")
			if parameter != "" {
				fn.TypeParameters = append(fn.TypeParameters, parameter)
				if len(bounds) != 0 {
					if fn.TypeParameterBounds == nil {
						fn.TypeParameterBounds = make(map[string][]string)
					}
					fn.TypeParameterBounds[parameter] = bounds
				}
			}
			if !p.match(lexer.Comma) {
				break
			}
		}
		p.expectTypeGreater("expected '>' after function type parameters")
	}
	p.expect(lexer.LParen, "expected '(' after function name")
	if !p.at(lexer.RParen) && !p.at(lexer.EOF) {
		for {
			paramStart := p.current().Span.Start
			paramName, _ := p.expect(lexer.Identifier, "expected parameter name")
			typ := ""
			if p.match(lexer.Colon) {
				typ = p.parseType()
			} else if paramName.Text != "self" || !p.at(lexer.Comma) && !p.at(lexer.RParen) {
				p.error("VX-P015", "expected ':' and parameter type (only an impl receiver may use bare 'self')", p.current().Span)
			}
			fn.Parameters = append(fn.Parameters, Parameter{Name: paramName.Text, Type: typ, Span: p.span(paramStart, p.previous().Span.End)})
			if !p.match(lexer.Comma) {
				break
			}
			if p.at(lexer.RParen) {
				break
			}
		}
	}
	p.expect(lexer.RParen, "expected ')' after parameters")
	if p.match(lexer.Arrow) {
		fn.Result = p.parseType()
	}
	previousRecovery := p.recoveringBlock
	p.recoveringBlock = false
	fn.Body = p.headerBlock()
	p.recoveringBlock = previousRecovery
	fn.Span = p.span(start, fn.Body.Span.End)
	return fn
}

func (p *parser) genericTypeParameter(seen map[string]bool, owner string) (string, []string) {
	parameter, ok := p.expect(lexer.Identifier, "expected "+owner+" type parameter")
	if !ok {
		return "", nil
	}
	if seen[parameter.Text] {
		p.error("VX-P014", "duplicate "+owner+" type parameter '"+parameter.Text+"'", parameter.Span)
	}
	seen[parameter.Text] = true
	var bounds []string
	if p.match(lexer.Colon) {
		bounds = append(bounds, p.parseType())
		for p.match(lexer.Plus) {
			bounds = append(bounds, p.parseType())
		}
		if owner != "function" {
			p.error("VX-P016", "generic type constraints are not supported yet", source.Span{Start: parameter.Span.Start, End: p.previous().Span.End, File: parameter.Span.File})
		}
	}
	return parameter.Text, bounds
}

func (p *parser) rejectUnsupportedGenericParameters(feature string) {
	if !p.at(lexer.Less) {
		return
	}
	start := p.advance().Span.Start
	for !p.at(lexer.Greater) && !p.at(lexer.ShiftRight) && !p.at(lexer.EOF) {
		if _, ok := p.expect(lexer.Identifier, "expected type parameter name"); !ok {
			break
		}
		if p.match(lexer.Colon) {
			p.parseType()
			for p.match(lexer.Plus) {
				p.parseType()
			}
		}
		if !p.match(lexer.Comma) {
			break
		}
	}
	p.expectTypeGreater("expected '>' after type parameters")
	p.error("VX-P017", feature+" are not supported yet", source.Span{Start: start, End: p.previous().Span.End, File: p.previous().Span.File})
}

func (p *parser) parseType() string {
	if p.depth >= 512 {
		p.error("VX-P002", "parser recursion limit exceeded", p.current().Span)
		return "<error>"
	}
	if p.typeDepth >= 256 {
		p.error("VX-P002", "type nesting limit exceeded", p.current().Span)
		return "<error>"
	}
	p.depth++
	p.typeDepth++
	defer func() {
		p.depth--
		p.typeDepth--
	}()
	var b strings.Builder
	if p.match(lexer.Fn) {
		b.WriteString("fn(")
		p.expect(lexer.LParen, "expected '(' after 'fn' in function type")
		for index := 0; !p.at(lexer.RParen) && !p.at(lexer.EOF); index++ {
			if index > 0 {
				b.WriteString(", ")
			}
			b.WriteString(p.parseType())
			if !p.match(lexer.Comma) {
				break
			}
		}
		p.expect(lexer.RParen, "expected ')' after function type parameters")
		b.WriteString(")")
		if p.match(lexer.Arrow) {
			b.WriteString("->")
			b.WriteString(p.parseType())
		} else {
			b.WriteString("->void")
		}
		return b.String()
	}
	if p.match(lexer.LParen) {
		if p.match(lexer.RParen) {
			return "void"
		}
		first := p.parseType()
		if !p.match(lexer.Comma) {
			p.expect(lexer.RParen, "expected ')' after type")
			return first
		}
		parts := []string{first}
		singleton := p.at(lexer.RParen)
		for !p.at(lexer.RParen) && !p.at(lexer.EOF) {
			parts = append(parts, p.parseType())
			if !p.match(lexer.Comma) {
				break
			}
		}
		p.expect(lexer.RParen, "expected ')' after tuple type")
		joined := strings.Join(parts, ", ")
		if singleton {
			joined += ","
		}
		return "(" + joined + ")"
	}
	if p.match(lexer.Ref) {
		b.WriteString("ref ")
		if p.match(lexer.Mut) {
			b.WriteString("mut ")
		}
		b.WriteString(p.parseType())
		return b.String()
	}
	if p.match(lexer.LBracket) {
		if p.match(lexer.RBracket) {
			b.WriteString("[]")
			if p.match(lexer.Mut) {
				b.WriteString("mut ")
			}
			b.WriteString(p.parseType())
			return b.String()
		}
		length, ok := p.expect(lexer.Integer, "expected array length or ']' in type")
		if ok {
			b.WriteByte('[')
			b.WriteString(length.Text)
			b.WriteByte(']')
		}
		p.expect(lexer.RBracket, "expected ']' in array type")
		b.WriteString(p.parseType())
		return b.String()
	}
	name, ok := p.expect(lexer.Identifier, "expected type")
	if !ok {
		return "<error>"
	}
	b.WriteString(name.Text)
	for p.match(lexer.Dot) {
		part, ok := p.expect(lexer.Identifier, "expected name after '.' in type")
		if !ok {
			break
		}
		b.WriteByte('.')
		b.WriteString(part.Text)
	}
	if p.match(lexer.Less) {
		b.WriteByte('<')
		for {
			b.WriteString(p.parseType())
			if !p.match(lexer.Comma) {
				break
			}
			if p.at(lexer.Greater) || p.at(lexer.ShiftRight) {
				break // A trailing comma is valid in a generic type argument list.
			}
			b.WriteString(", ")
		}
		p.expectTypeGreater("expected '>' after type arguments")
		b.WriteByte('>')
	}
	return b.String()
}

// expectTypeGreater splits a lexer `>>` token only while parsing nested type
// arguments. In expression context the same token remains a right-shift.
func (p *parser) expectTypeGreater(message string) {
	if p.at(lexer.Greater) {
		p.advance()
		return
	}
	if p.at(lexer.ShiftRight) {
		original := p.current()
		mid := original.Span.Start + 1
		first := lexer.Token{Kind: lexer.Greater, Text: ">", Span: source.Span{Start: original.Span.Start, End: mid, File: original.Span.File}, LeadingTrivia: original.LeadingTrivia}
		second := lexer.Token{Kind: lexer.Greater, Text: ">", Span: source.Span{Start: mid, End: original.Span.End, File: original.Span.File}}
		p.tokens = append(p.tokens, lexer.Token{})
		copy(p.tokens[p.pos+2:], p.tokens[p.pos+1:len(p.tokens)-1])
		p.tokens[p.pos], p.tokens[p.pos+1] = first, second
		p.advance()
		return
	}
	p.expect(lexer.Greater, message)
}

func (p *parser) block() *BlockStmt {
	start := p.current().Span.Start
	_, opened := p.expect(lexer.LBrace, "expected '{' to begin block")
	b := &BlockStmt{Span: p.span(start, start)}
	if !opened {
		return b
	}
	p.depth++
	if p.depth > 512 {
		p.error("VX-P003", "block nesting limit exceeded", p.current().Span)
		p.depth--
		p.synchronizeBlock()
		b.Span.End = p.previous().Span.End
		return b
	}
	for !p.at(lexer.RBrace) && !p.at(lexer.EOF) && !p.recoveringBlock {
		if startsTopLevelDeclaration(p.current().Kind) {
			p.error("VX-P022", "expected '}' before next top-level declaration", p.current().Span)
			p.recoveringBlock = true
			break
		}
		before := p.pos
		b.Statements = append(b.Statements, p.statement())
		if p.pos == before {
			p.advance()
		}
		p.skipSemicolons()
	}
	if p.recoveringBlock {
		b.Span.End = p.previous().Span.End
		p.depth--
		return b
	}
	end, _ := p.expect(lexer.RBrace, "expected '}' to close block")
	b.Span.End = end.Span.End
	p.depth--
	return b
}

func (p *parser) headerBlock() *BlockStmt {
	p.prepareHeaderBrace()
	return p.block()
}

func (p *parser) prepareHeaderBrace() {
	if p.at(lexer.Semicolon) && p.pos+1 < len(p.tokens) && p.tokens[p.pos+1].Kind == lexer.LBrace {
		p.error("VX-P020", "opening brace must be on the same logical line as its header", p.current().Span)
		p.advance()
		return
	}
	if !p.at(lexer.LBrace) {
		return
	}
	for _, trivia := range p.current().LeadingTrivia {
		if strings.ContainsAny(trivia.Text, "\r\n") {
			p.error("VX-P020", "opening brace must be on the same logical line as its header", p.current().Span)
			return
		}
	}
}

func (p *parser) expectHeaderBrace(message string) {
	p.prepareHeaderBrace()
	p.expect(lexer.LBrace, message)
}

func (p *parser) statement() Stmt {
	start := p.current().Span.Start
	switch p.current().Kind {
	case lexer.LBrace:
		return p.block()
	case lexer.Let, lexer.Var:
		mutable := p.advance().Kind == lexer.Var
		var pattern Expr
		if p.at(lexer.Identifier) || p.at(lexer.LParen) {
			pattern = p.expression(0)
		} else {
			name, _ := p.expect(lexer.Identifier, "expected binding name")
			pattern = &NameExpr{Name: name.Text, Span: name.Span}
		}
		stmt := &LetStmt{Mutable: mutable, Pattern: pattern}
		if name, ok := pattern.(*NameExpr); ok {
			stmt.Name = name.Name
		}
		if p.match(lexer.Colon) {
			stmt.Type = p.parseType()
		}
		if p.match(lexer.Equal) {
			stmt.Value = p.expression(0)
		}
		if stmt.Value == nil && stmt.Type == "" {
			p.error("VX-P004", "binding needs a type or initializer", p.current().Span)
		}
		stmt.Span = p.span(start, p.previous().Span.End)
		p.terminator()
		return stmt
	case lexer.Return:
		p.advance()
		stmt := &ReturnStmt{}
		if !p.at(lexer.Semicolon) && !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
			stmt.Value = p.expression(0)
		}
		stmt.Span = p.span(start, p.previous().Span.End)
		p.terminator()
		return stmt
	case lexer.Defer:
		p.advance()
		call := p.expression(0)
		stmt := &DeferStmt{Call: call}
		stmt.Span = p.span(start, p.previous().Span.End)
		p.terminator()
		return stmt
	case lexer.If:
		p.advance()
		cond := p.conditionExpression()
		then := p.headerBlock()
		stmt := &IfStmt{Condition: cond, Then: then}
		if p.match(lexer.Else) {
			if p.at(lexer.If) {
				stmt.Else = p.statement()
			} else {
				stmt.Else = p.headerBlock()
			}
		}
		stmt.Span = p.span(start, p.previous().Span.End)
		return stmt
	case lexer.Match:
		p.advance()
		value := p.conditionExpression()
		stmt := &MatchStmt{Value: value}
		p.expectHeaderBrace("expected '{' after match value")
		p.skipSemicolons()
		for !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
			armStart := p.current().Span.Start
			pattern := p.matchPatternExpression()
			patterns, overflow := splitOrPattern(pattern)
			if overflow {
				p.error("VX-P024", "or-pattern expands beyond the limit of 256 alternatives", pattern.SourceSpan())
			}
			var guard Expr
			if p.match(lexer.If) {
				guard = p.conditionExpression()
			}
			p.expect(lexer.FatArrow, "expected '=>' after match pattern")
			body := p.headerBlock()
			for _, alternative := range patterns {
				stmt.Arms = append(stmt.Arms, MatchArm{Pattern: alternative, Guard: guard, OrGroup: len(patterns) > 1, Body: body, Span: p.span(armStart, body.Span.End)})
			}
			if p.match(lexer.Comma) {
				p.skipSemicolons()
				continue
			}
			if p.match(lexer.Semicolon) {
				p.skipSemicolons()
				continue
			}
			if !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
				p.error("VX-P011", "expected a comma, newline or '}' after match arm", p.current().Span)
				for !p.at(lexer.Semicolon) && !p.at(lexer.Comma) && !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
					p.advance()
				}
				p.match(lexer.Comma)
				p.skipSemicolons()
			}
		}
		end, _ := p.expect(lexer.RBrace, "expected '}' after match arms")
		stmt.Span = p.span(start, end.Span.End)
		return stmt
	case lexer.While:
		p.advance()
		cond := p.conditionExpression()
		body := p.headerBlock()
		return &WhileStmt{Condition: cond, Body: body, Span: p.span(start, body.Span.End)}
	case lexer.Loop:
		p.advance()
		body := p.headerBlock()
		return &LoopStmt{Body: body, Span: p.span(start, body.Span.End)}
	case lexer.For:
		p.advance()
		name, _ := p.expect(lexer.Identifier, "expected loop variable after 'for'")
		p.expect(lexer.In, "expected 'in' after loop variable")
		first := p.conditionExpression()
		inclusive := false
		if p.match(lexer.DotDotEqual) {
			inclusive = true
		} else if p.match(lexer.DotDot) {
			// Range loop.
		} else {
			body := p.headerBlock()
			return &ForEachStmt{Name: name.Text, Iterable: first, Body: body, Span: p.span(start, body.Span.End)}
		}
		var last Expr
		if p.at(lexer.LBrace) || p.at(lexer.Semicolon) || p.at(lexer.RBrace) || p.at(lexer.EOF) {
			p.error("VX-P021", "range loop requires an end expression after '..'", p.current().Span)
		} else {
			last = p.conditionExpression()
		}
		body := p.headerBlock()
		return &ForRangeStmt{Name: name.Text, Start: first, End: last, Inclusive: inclusive, Body: body, Span: p.span(start, body.Span.End)}
	case lexer.Break:
		p.advance()
		p.terminator()
		return &BreakStmt{Span: p.span(start, p.previous().Span.End)}
	case lexer.Continue:
		p.advance()
		p.terminator()
		return &ContinueStmt{Span: p.span(start, p.previous().Span.End)}
	}
	expr := p.expression(0)
	if isAssignment(p.current().Kind) {
		op := p.advance().Kind
		value := p.expression(0)
		stmt := &AssignStmt{Target: expr, Operator: op, Value: value, Span: p.span(start, value.SourceSpan().End)}
		p.terminator()
		return stmt
	}
	stmt := &ExprStmt{Value: expr, Span: p.span(start, expr.SourceSpan().End)}
	p.terminator()
	return stmt
}

func (p *parser) expression(minPrec int) Expr {
	if p.depth >= 512 {
		p.error("VX-P005", "expression nesting limit exceeded", p.current().Span)
		return &LiteralExpr{Kind: lexer.Invalid, Span: p.current().Span}
	}
	p.depth++
	defer func() { p.depth-- }()
	return p.expressionTail(p.prefix(), minPrec)
}

func (p *parser) expressionTail(left Expr, minPrec int) Expr {
	comparisonChainReported := false
	chainDepth := 0
	chainLimitReported := false
	checkChainDepth := func(span source.Span) {
		chainDepth++
		if chainDepth > maxExpressionChain && !chainLimitReported {
			p.error("VX-P005", "expression tree nesting limit exceeded", span)
			chainLimitReported = true
		}
	}
	for {
		genericCall := p.at(lexer.ColonColon) && p.pos+1 < len(p.tokens) && p.tokens[p.pos+1].Kind == lexer.Less
		if p.at(lexer.LParen) || p.at(lexer.Dot) || p.at(lexer.LBracket) || p.at(lexer.Question) || genericCall || (!p.noStructLiteral && p.at(lexer.LBrace) && isStructTypeExpr(left)) {
			if 12 < minPrec {
				break
			}
			checkChainDepth(p.current().Span)
			left = p.postfix(left)
			continue
		}
		op := p.current().Kind
		prec := precedence(op)
		if prec < minPrec || prec == 0 {
			break
		}
		checkChainDepth(p.current().Span)
		p.advance()
		if op == lexer.As {
			typ := p.parseType()
			left = &CastExpr{Value: left, Type: typ, Span: p.span(left.SourceSpan().Start, p.previous().Span.End)}
			continue
		}
		if isComparisonOperator(op) {
			if prior, ok := left.(*BinaryExpr); ok && isComparisonOperator(prior.Operator) && !p.parenthesized[left] && !comparisonChainReported {
				if op == lexer.Greater && prior.Operator == lexer.Less && isNameExpr(prior.Left) && p.at(lexer.LParen) {
					p.error("VX-P023", "generic function calls require '::<...>' before type arguments", p.current().Span)
				} else {
					p.error("VX-P018", "comparison operators cannot be chained; parenthesize the intended comparison", p.current().Span)
				}
				comparisonChainReported = true
			}
		}
		right := p.expression(prec + 1)
		left = &BinaryExpr{Left: left, Operator: op, Right: right, Span: p.span(left.SourceSpan().Start, right.SourceSpan().End)}
	}
	return left
}

func isNameExpr(expr Expr) bool {
	_, ok := expr.(*NameExpr)
	return ok
}

func (p *parser) prefix() Expr {
	tok := p.current()
	switch tok.Kind {
	case lexer.Spawn, lexer.Scope, lexer.Select, lexer.Unsafe:
		return p.unsupportedReservedSyntax(tok)
	case lexer.Fn:
		return p.closureExpression()
	case lexer.Identifier:
		p.advance()
		return &NameExpr{Name: tok.Text, Span: tok.Span}
	case lexer.InterpolatedString:
		p.advance()
		return p.interpolatedString(tok)
	case lexer.Integer, lexer.Float, lexer.String, lexer.RawString, lexer.ByteString, lexer.Character, lexer.True, lexer.False:
		p.advance()
		return &LiteralExpr{Kind: tok.Kind, Text: tok.Text, Span: tok.Span}
	case lexer.LParen:
		start := p.advance().Span.Start
		if p.at(lexer.RParen) {
			end := p.advance()
			return &UnitExpr{Span: p.span(start, end.Span.End)}
		}
		expr := p.nestedExpression()
		if p.match(lexer.Comma) {
			elements := []Expr{expr}
			for !p.at(lexer.RParen) && !p.at(lexer.EOF) {
				elements = append(elements, p.nestedExpression())
				if !p.match(lexer.Comma) {
					break
				}
			}
			end, _ := p.expect(lexer.RParen, "expected ')' after tuple elements")
			return &TupleExpr{Elements: elements, Span: p.span(start, end.Span.End)}
		}
		p.expect(lexer.RParen, "expected ')' after expression")
		p.parenthesized[expr] = true
		return expr
	case lexer.LBracket:
		start := p.advance().Span.Start
		elements := []Expr{}
		if !p.at(lexer.RBracket) {
			for {
				elements = append(elements, p.nestedExpression())
				if !p.match(lexer.Comma) {
					break
				}
				if p.at(lexer.RBracket) {
					break
				}
			}
		}
		end, _ := p.expect(lexer.RBracket, "expected ']' after array elements")
		return &ArrayExpr{Elements: elements, Span: p.span(start, end.Span.End)}
	case lexer.Match:
		return p.matchExpression()
	case lexer.If:
		return p.ifExpression()
	case lexer.Plus, lexer.Minus, lexer.Bang, lexer.Tilde, lexer.Ampersand, lexer.Ref, lexer.Star:
		p.advance()
		mutable := (tok.Kind == lexer.Ampersand || tok.Kind == lexer.Ref) && p.match(lexer.Mut)
		operand := p.expression(11)
		operator := tok.Kind
		if tok.Kind == lexer.Ref {
			operator = lexer.Ampersand
		}
		return &UnaryExpr{Operator: operator, Mutable: mutable, Operand: operand, Span: p.span(tok.Span.Start, operand.SourceSpan().End)}
	default:
		p.error("VX-P006", "expected expression", tok.Span)
		if !isExpressionRecoveryBoundary(tok.Kind) {
			p.advance()
		}
		return &LiteralExpr{Kind: lexer.Invalid, Span: tok.Span}
	}
}

func (p *parser) unsupportedReservedSyntax(tok lexer.Token) Expr {
	p.error("VX-P017", "'"+tok.Text+"' syntax is reserved but not supported yet", tok.Span)
	start := tok.Span.Start
	end := tok.Span.End
	p.advance()
	parenDepth, bracketDepth, braceDepth := 0, 0, 0
	for !p.at(lexer.EOF) {
		kind := p.current().Kind
		if parenDepth == 0 && bracketDepth == 0 && braceDepth == 0 && (kind == lexer.Semicolon || kind == lexer.RBrace) {
			break
		}
		token := p.advance()
		end = token.Span.End
		switch token.Kind {
		case lexer.LParen:
			parenDepth++
		case lexer.RParen:
			if parenDepth > 0 {
				parenDepth--
			}
		case lexer.LBracket:
			bracketDepth++
		case lexer.RBracket:
			if bracketDepth > 0 {
				bracketDepth--
			}
		case lexer.LBrace:
			braceDepth++
		case lexer.RBrace:
			if braceDepth > 0 {
				braceDepth--
			}
		}
	}
	return &LiteralExpr{Kind: lexer.Invalid, Span: p.span(start, end)}
}

func (p *parser) closureExpression() Expr {
	start := p.advance().Span.Start
	p.expect(lexer.LParen, "expected '(' after 'fn' in closure")
	var parameters []Parameter
	seen := make(map[string]bool)
	for !p.at(lexer.RParen) && !p.at(lexer.EOF) {
		parameterStart := p.current().Span.Start
		name, ok := p.expect(lexer.Identifier, "expected closure parameter name")
		if !ok {
			break
		}
		if seen[name.Text] {
			p.error("VX-P014", "duplicate closure parameter '"+name.Text+"'", name.Span)
		}
		seen[name.Text] = true
		typ := ""
		if p.match(lexer.Colon) {
			typ = p.parseType()
		}
		parameters = append(parameters, Parameter{Name: name.Text, Type: typ, Span: p.span(parameterStart, p.previous().Span.End)})
		if !p.match(lexer.Comma) {
			break
		}
		if p.at(lexer.RParen) {
			break
		}
	}
	p.expect(lexer.RParen, "expected ')' after closure parameters")
	result := ""
	if p.match(lexer.Arrow) {
		result = p.parseType()
	}
	body := p.headerBlock()
	return &ClosureExpr{Parameters: parameters, Result: result, Body: body, Span: p.span(start, body.Span.End)}
}

func isExpressionRecoveryBoundary(kind lexer.Kind) bool {
	switch kind {
	case lexer.EOF, lexer.Semicolon, lexer.RBrace, lexer.RParen, lexer.RBracket, lexer.Comma, lexer.FatArrow:
		return true
	default:
		return false
	}
}

func (p *parser) ifExpression() Expr {
	start := p.advance().Span.Start
	condition := p.conditionExpression()
	then := p.blockExpression()
	if !p.match(lexer.Else) {
		p.error("VX-P012", "if expression requires an else branch", p.current().Span)
		return &IfExpr{Condition: condition, Then: then, Span: p.span(start, then.Span.End)}
	}
	elseBlock := p.blockExpression()
	return &IfExpr{Condition: condition, Then: then, Else: elseBlock, Span: p.span(start, elseBlock.Span.End)}
}

func (p *parser) blockExpression() *BlockExpr {
	start := p.current().Span.Start
	p.expectHeaderBrace("expected '{' to begin expression block")
	block := &BlockExpr{Span: p.span(start, start)}
	p.skipSemicolons()
	for !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
		before := p.pos
		if p.startsBlockExprStatement() {
			block.Statements = append(block.Statements, p.statement())
			p.skipSemicolons()
		} else {
			value := p.nestedExpression()
			if isAssignment(p.current().Kind) {
				op := p.advance().Kind
				rhs := p.expression(0)
				stmt := &AssignStmt{Target: value, Operator: op, Value: rhs, Span: p.span(value.SourceSpan().Start, rhs.SourceSpan().End)}
				block.Statements = append(block.Statements, stmt)
				p.terminator()
				p.skipSemicolons()
			} else if p.at(lexer.Semicolon) {
				terminator := p.advance()
				if terminator.Inserted && p.at(lexer.RBrace) {
					block.Value = value
					break
				}
				block.Statements = append(block.Statements, &ExprStmt{Value: value, Span: p.span(value.SourceSpan().Start, value.SourceSpan().End)})
				p.skipSemicolons()
			} else if p.at(lexer.RBrace) {
				block.Value = value
				break
			} else {
				block.Statements = append(block.Statements, &ExprStmt{Value: value, Span: p.span(value.SourceSpan().Start, value.SourceSpan().End)})
				p.terminator()
				p.skipSemicolons()
			}
		}
		if p.pos == before {
			p.advance()
		}
	}
	if block.Value == nil {
		p.error("VX-P013", "expression block requires a trailing value", p.current().Span)
	}
	end, _ := p.expect(lexer.RBrace, "expected '}' after expression block")
	block.Span = p.span(start, end.Span.End)
	return block
}

func (p *parser) startsBlockExprStatement() bool {
	switch p.current().Kind {
	case lexer.LBrace, lexer.Let, lexer.Var, lexer.Return, lexer.While, lexer.Loop, lexer.For, lexer.Break, lexer.Continue:
		return true
	case lexer.If:
		return !p.ifHasValueBranches()
	}
	return false
}

func (p *parser) ifHasValueBranches() bool {
	lookahead := *p
	lookahead.diagnostics = nil
	expr, ok := lookahead.ifExpression().(*IfExpr)
	if !ok || expr.Else == nil || expr.Then.Value == nil || expr.Else.Value == nil {
		return false
	}
	return len(lookahead.diagnostics) == 0
}

func (p *parser) matchExpression() Expr {
	start := p.advance().Span.Start
	value := p.conditionExpression()
	expr := &MatchExpr{Value: value}
	p.expectHeaderBrace("expected '{' after match value")
	p.skipSemicolons()
	for !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
		armStart := p.current().Span.Start
		pattern := p.matchPatternExpression()
		patterns, overflow := splitOrPattern(pattern)
		if overflow {
			p.error("VX-P024", "or-pattern expands beyond the limit of 256 alternatives", pattern.SourceSpan())
		}
		var guard Expr
		if p.match(lexer.If) {
			guard = p.conditionExpression()
		}
		p.expect(lexer.FatArrow, "expected '=>' after match pattern")
		var armValue Expr
		if p.at(lexer.LBrace) {
			armValue = p.blockExpression()
		} else {
			armValue = p.nestedExpression()
		}
		for _, alternative := range patterns {
			expr.Arms = append(expr.Arms, MatchExprArm{Pattern: alternative, Guard: guard, OrGroup: len(patterns) > 1, Value: armValue, Span: p.span(armStart, armValue.SourceSpan().End)})
		}
		if p.match(lexer.Comma) {
			p.skipSemicolons()
			continue
		}
		if p.match(lexer.Semicolon) {
			p.skipSemicolons()
			continue
		}
		if !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
			p.error("VX-P011", "expected a comma, newline or '}' after match arm", p.current().Span)
			for !p.at(lexer.Semicolon) && !p.at(lexer.Comma) && !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
				p.advance()
			}
			p.match(lexer.Comma)
			p.skipSemicolons()
		}
	}
	end, _ := p.expect(lexer.RBrace, "expected '}' after match arms")
	expr.Span = p.span(start, end.Span.End)
	return expr
}

const maxExpandedPatternAlternatives = 256

func splitOrPattern(expr Expr) ([]Expr, bool) {
	if binary, ok := expr.(*BinaryExpr); ok && binary.Operator == lexer.Pipe {
		left, leftOverflow := splitOrPattern(binary.Left)
		right, rightOverflow := splitOrPattern(binary.Right)
		if leftOverflow || rightOverflow {
			return []Expr{expr}, true
		}
		if len(left)+len(right) > maxExpandedPatternAlternatives {
			return []Expr{expr}, true
		}
		return append(left, right...), false
	}
	switch node := expr.(type) {
	case *TupleExpr:
		choices := make([][]Expr, len(node.Elements))
		for index, child := range node.Elements {
			var overflow bool
			choices[index], overflow = splitOrPattern(child)
			if overflow {
				return []Expr{expr}, true
			}
		}
		expanded := combinePatternAlternatives(choices, func(children []Expr) Expr {
			return &TupleExpr{Elements: children, Span: node.Span}
		})
		if len(expanded) == 0 {
			return []Expr{expr}, true
		}
		return expanded, false
	case *CallExpr:
		choices := make([][]Expr, len(node.Arguments))
		for index, child := range node.Arguments {
			var overflow bool
			choices[index], overflow = splitOrPattern(child)
			if overflow {
				return []Expr{expr}, true
			}
		}
		expanded := combinePatternAlternatives(choices, func(children []Expr) Expr {
			return &CallExpr{Callee: node.Callee, TypeArguments: node.TypeArguments, Arguments: children, Span: node.Span}
		})
		if len(expanded) == 0 {
			return []Expr{expr}, true
		}
		return expanded, false
	case *StructLiteralExpr:
		choices := make([][]Expr, len(node.Fields))
		for index, field := range node.Fields {
			var overflow bool
			choices[index], overflow = splitOrPattern(field.Value)
			if overflow {
				return []Expr{expr}, true
			}
		}
		expanded := combinePatternAlternatives(choices, func(children []Expr) Expr {
			fields := make([]StructLiteralField, len(node.Fields))
			for index, field := range node.Fields {
				fields[index] = StructLiteralField{Name: field.Name, Value: children[index], Span: field.Span}
			}
			return &StructLiteralExpr{Type: node.Type, Fields: fields, Span: node.Span}
		})
		if len(expanded) == 0 {
			return []Expr{expr}, true
		}
		return expanded, false
	default:
		return []Expr{expr}, false
	}
}

func combinePatternAlternatives(choices [][]Expr, build func([]Expr) Expr) []Expr {
	count := 1
	for _, alternatives := range choices {
		if len(alternatives) == 0 || count > maxExpandedPatternAlternatives/len(alternatives) {
			return nil
		}
		count *= len(alternatives)
	}
	results := make([]Expr, 0, count)
	selected := make([]Expr, len(choices))
	var expand func(int)
	expand = func(index int) {
		if index == len(choices) {
			results = append(results, build(append([]Expr(nil), selected...)))
			return
		}
		for _, alternative := range choices[index] {
			selected[index] = alternative
			expand(index + 1)
		}
	}
	expand(0)
	return results
}

func (p *parser) postfix(left Expr) Expr {
	switch p.current().Kind {
	case lexer.ColonColon:
		p.advance()
		p.expect(lexer.Less, "expected '<' after '::'")
		var typeArguments []string
		for !p.at(lexer.Greater) && !p.at(lexer.ShiftRight) && !p.at(lexer.EOF) {
			typeArguments = append(typeArguments, p.parseType())
			if !p.match(lexer.Comma) {
				break
			}
		}
		p.expectTypeGreater("expected '>' after generic call arguments")
		if p.at(lexer.LBrace) {
			base, ok := structTypeExprName(left)
			if !ok {
				p.error("VX-P012", "generic struct literal requires a named type", left.SourceSpan())
				return left
			}
			return p.structLiteral(base+"<"+strings.Join(typeArguments, ", ")+">", left.SourceSpan().Start)
		}
		p.expect(lexer.LParen, "expected '(' after generic call arguments")
		var arguments []Expr
		if !p.at(lexer.RParen) {
			for {
				arguments = append(arguments, p.nestedExpression())
				if !p.match(lexer.Comma) {
					break
				}
				if p.at(lexer.RParen) {
					break
				}
			}
		}
		end, _ := p.expect(lexer.RParen, "expected ')' after arguments")
		return &CallExpr{Callee: left, TypeArguments: typeArguments, Arguments: arguments, Span: p.span(left.SourceSpan().Start, end.Span.End)}
	case lexer.LParen:
		p.advance()
		args := []Expr{}
		if !p.at(lexer.RParen) {
			for {
				args = append(args, p.nestedExpression())
				if !p.match(lexer.Comma) {
					break
				}
				if p.at(lexer.RParen) {
					break
				}
			}
		}
		end, _ := p.expect(lexer.RParen, "expected ')' after arguments")
		return &CallExpr{Callee: left, Arguments: args, Span: p.span(left.SourceSpan().Start, end.Span.End)}
	case lexer.Dot:
		p.advance()
		name := p.current()
		if name.Kind != lexer.Identifier && name.Kind != lexer.Integer {
			p.error("VX-P008", "expected field name or tuple index after '.'", name.Span)
		} else {
			p.advance()
		}
		return &FieldExpr{Object: left, Name: name.Text, Span: p.span(left.SourceSpan().Start, name.Span.End)}
	case lexer.LBracket:
		p.advance()
		var first Expr
		if !p.at(lexer.DotDot) && !p.at(lexer.DotDotEqual) && !p.at(lexer.RBracket) {
			first = p.nestedExpression()
		}
		if p.match(lexer.DotDot) {
			var endExpr Expr
			if !p.at(lexer.RBracket) {
				endExpr = p.nestedExpression()
			}
			end, _ := p.expect(lexer.RBracket, "expected ']' after slice range")
			return &SliceExpr{Object: left, Start: first, End: endExpr, Span: p.span(left.SourceSpan().Start, end.Span.End)}
		}
		if p.at(lexer.DotDotEqual) {
			p.error("VX-P012", "slice ranges use an exclusive '..' end", p.current().Span)
			p.advance()
			if !p.at(lexer.RBracket) {
				p.nestedExpression()
			}
			end, _ := p.expect(lexer.RBracket, "expected ']' after slice range")
			return &SliceExpr{Object: left, Start: first, Span: p.span(left.SourceSpan().Start, end.Span.End)}
		}
		if first == nil {
			p.error("VX-P012", "expected an index or slice range inside brackets", p.current().Span)
			first = &LiteralExpr{Kind: lexer.Invalid, Span: p.current().Span}
		}
		end, _ := p.expect(lexer.RBracket, "expected ']' after index")
		return &IndexExpr{Object: left, Index: first, Span: p.span(left.SourceSpan().Start, end.Span.End)}
	case lexer.Question:
		end := p.advance()
		return &PropagateExpr{Value: left, Span: p.span(left.SourceSpan().Start, end.Span.End)}
	case lexer.LBrace:
		start := left.SourceSpan().Start
		typ, _ := structTypeExprName(left)
		return p.structLiteral(typ, start)
	}
	return left
}

func (p *parser) structLiteral(typ string, start int) Expr {
	p.advance()
	fields := make([]StructLiteralField, 0)
	p.skipSemicolons()
	for !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
		fieldStart := p.current().Span.Start
		name, _ := p.expect(lexer.Identifier, "expected struct initializer field name")
		p.expect(lexer.Colon, "expected ':' after struct initializer field name")
		value := p.nestedExpression()
		fields = append(fields, StructLiteralField{Name: name.Text, Value: value, Span: p.span(fieldStart, value.SourceSpan().End)})
		if p.match(lexer.Comma) {
			p.skipSemicolons()
			continue
		}
		if p.match(lexer.Semicolon) {
			p.skipSemicolons()
			continue
		}
		if !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
			p.error("VX-P009", "expected a comma, newline or '}' after struct initializer field", p.current().Span)
			for !p.at(lexer.Semicolon) && !p.at(lexer.Comma) && !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
				p.advance()
			}
			p.match(lexer.Comma)
			p.skipSemicolons()
		}
	}
	end, _ := p.expect(lexer.RBrace, "expected '}' after struct initializer")
	return &StructLiteralExpr{Type: typ, Fields: fields, Span: p.span(start, end.Span.End)}
}

func isStructTypeExpr(expr Expr) bool {
	_, ok := structTypeExprName(expr)
	return ok
}

func structTypeExprName(expr Expr) (string, bool) {
	switch node := expr.(type) {
	case *NameExpr:
		return node.Name, true
	case *FieldExpr:
		base, ok := structTypeExprName(node.Object)
		if ok {
			return base + "." + node.Name, true
		}
	}
	return "", false
}

func (p *parser) conditionExpression() Expr {
	previous := p.noStructLiteral
	p.noStructLiteral = true
	expr := p.expression(0)
	tail, replaceTail := conditionStructTypeTail(expr)
	if tail != nil && !p.parenthesized[tail] && p.at(lexer.LBrace) && p.isStructLiteralStartInCondition() {
		p.error("VX-P019", "struct literals in condition headers must be parenthesized", tail.SourceSpan())
		p.noStructLiteral = false
		tail = p.expressionTail(p.postfix(tail), 12)
		p.noStructLiteral = true
		expr = replaceTail(tail)
		expr = p.expressionTail(expr, 0)
	}
	p.noStructLiteral = previous
	return expr
}

func conditionStructTypeTail(expr Expr) (Expr, func(Expr) Expr) {
	switch node := expr.(type) {
	case *BinaryExpr:
		tail, replace := conditionStructTypeTail(node.Right)
		if tail == nil {
			return nil, nil
		}
		return tail, func(updated Expr) Expr {
			node.Right = replace(updated)
			node.Span.End = node.Right.SourceSpan().End
			return node
		}
	case *UnaryExpr:
		tail, replace := conditionStructTypeTail(node.Operand)
		if tail == nil {
			return nil, nil
		}
		return tail, func(updated Expr) Expr {
			node.Operand = replace(updated)
			node.Span.End = node.Operand.SourceSpan().End
			return node
		}
	default:
		if isStructTypeExpr(expr) {
			return expr, func(updated Expr) Expr { return updated }
		}
		return nil, nil
	}
}

func (p *parser) isStructLiteralStartInCondition() bool {
	if p.pos+1 < len(p.tokens) && p.tokens[p.pos+1].Kind == lexer.RBrace {
		return true
	}
	return p.pos+2 < len(p.tokens) && p.tokens[p.pos+1].Kind == lexer.Identifier && p.tokens[p.pos+2].Kind == lexer.Colon
}

func (p *parser) matchPatternExpression() Expr {
	start := p.current().Span.Start
	previous := p.noStructLiteral
	p.noStructLiteral = false
	expr := p.expression(0)
	p.noStructLiteral = previous
	if !p.at(lexer.DotDot) && !p.at(lexer.DotDotEqual) {
		return expr
	}
	inclusive := p.match(lexer.DotDotEqual)
	if !inclusive {
		p.advance()
	}
	if !startsPatternEndpoint(p.current().Kind) {
		p.error("VX-P025", "range pattern requires an upper endpoint", p.current().Span)
		return &RangePattern{Start: expr, Inclusive: inclusive, Span: p.span(start, p.previous().Span.End)}
	}
	endStart := p.pos
	end := p.expression(1)
	if p.pos == endStart {
		p.error("VX-P025", "range pattern requires an upper endpoint", p.current().Span)
	}
	return &RangePattern{Start: expr, End: end, Inclusive: inclusive, Span: p.span(start, end.SourceSpan().End)}
}

func startsPatternEndpoint(kind lexer.Kind) bool {
	switch kind {
	case lexer.Integer, lexer.Identifier, lexer.Plus, lexer.Minus, lexer.LParen:
		return true
	default:
		return false
	}
}

func (p *parser) nestedExpression() Expr {
	previous := p.noStructLiteral
	p.noStructLiteral = false
	expr := p.expression(0)
	p.noStructLiteral = previous
	return expr
}

func precedence(k lexer.Kind) int {
	switch k {
	case lexer.As:
		return 10
	case lexer.Star, lexer.Slash, lexer.Percent:
		return 9
	case lexer.Plus, lexer.Minus:
		return 8
	case lexer.ShiftLeft, lexer.ShiftRight:
		return 7
	case lexer.Ampersand:
		return 6
	case lexer.Caret:
		return 5
	case lexer.Pipe:
		return 4
	case lexer.EqualEqual, lexer.BangEqual, lexer.Less, lexer.LessEqual, lexer.Greater, lexer.GreaterEqual:
		return 3
	case lexer.AndAnd:
		return 2
	case lexer.OrOr:
		return 1
	}
	return 0
}

func isComparisonOperator(k lexer.Kind) bool {
	switch k {
	case lexer.EqualEqual, lexer.BangEqual, lexer.Less, lexer.LessEqual, lexer.Greater, lexer.GreaterEqual:
		return true
	default:
		return false
	}
}

func isAssignment(k lexer.Kind) bool {
	switch k {
	case lexer.Equal, lexer.PlusEqual, lexer.MinusEqual, lexer.StarEqual, lexer.SlashEqual, lexer.PercentEqual,
		lexer.AmpersandEqual, lexer.PipeEqual, lexer.CaretEqual, lexer.ShiftLeftEqual, lexer.ShiftRightEqual:
		return true
	}
	return false
}
func (p *parser) terminator() {
	if p.match(lexer.Semicolon) {
		return
	}
	if !p.at(lexer.RBrace) && !p.at(lexer.EOF) {
		p.error("VX-P007", "expected statement terminator", p.current().Span)
	}
}
func (p *parser) typeTerminator() {
	if p.match(lexer.Semicolon) || p.at(lexer.RBrace) || p.at(lexer.EOF) {
		return
	}
	previous, next := p.previous().Kind, p.current().Kind
	if previous == lexer.Greater || previous == lexer.ShiftRight {
		startsDeclaration := next == lexer.Fn || next == lexer.Struct || next == lexer.Enum || next == lexer.Type || next == lexer.Const || next == lexer.Pub
		if startsDeclaration {
			for _, trivia := range p.current().LeadingTrivia {
				if trivia.Kind == lexer.WhitespaceTrivia && strings.ContainsAny(trivia.Text, "\r\n") {
					return
				}
			}
		}
	}
	p.terminator()
}
func (p *parser) skipSemicolons() {
	for p.match(lexer.Semicolon) {
	}
}
func (p *parser) synchronizeTop() {
	for !p.at(lexer.EOF) && !startsTopLevelDeclaration(p.current().Kind) {
		p.advance()
	}
}

func startsTopLevelDeclaration(kind lexer.Kind) bool {
	switch kind {
	case lexer.Pub, lexer.Fn, lexer.Struct, lexer.Enum, lexer.Interface, lexer.Impl, lexer.Const, lexer.Type:
		return true
	default:
		return false
	}
}

func (p *parser) synchronizeImplMethod() {
	for !p.at(lexer.EOF) && !p.at(lexer.RBrace) && !p.at(lexer.Fn) && !p.at(lexer.Pub) {
		p.advance()
	}
}
func (p *parser) synchronizeBlock() {
	for !p.at(lexer.EOF) && !p.at(lexer.RBrace) {
		p.advance()
	}
	p.match(lexer.RBrace)
}
func (p *parser) current() lexer.Token {
	if len(p.tokens) == 0 {
		return lexer.Token{Kind: lexer.EOF}
	}
	if p.pos >= len(p.tokens) {
		return p.tokens[len(p.tokens)-1]
	}
	return p.tokens[p.pos]
}
func (p *parser) previous() lexer.Token {
	if p.pos <= 0 {
		return p.current()
	}
	return p.tokens[p.pos-1]
}
func (p *parser) at(k lexer.Kind) bool { return p.current().Kind == k }
func (p *parser) advance() lexer.Token {
	tok := p.current()
	if p.pos < len(p.tokens)-1 {
		p.pos++
	}
	return tok
}
func (p *parser) match(k lexer.Kind) bool {
	if p.at(k) {
		p.advance()
		return true
	}
	return false
}
func (p *parser) expect(k lexer.Kind, message string) (lexer.Token, bool) {
	if p.at(k) {
		return p.advance(), true
	}
	p.error("VX-P008", message, p.current().Span)
	return lexer.Token{Kind: k, Span: p.current().Span}, false
}
func (p *parser) error(code, message string, span source.Span) {
	p.diagnostics = append(p.diagnostics, Diagnostic{Code: code, Message: message, Span: span})
}
func (p *parser) span(start, end int) source.Span {
	return source.Span{Start: start, End: end, File: p.sourceName}
}
