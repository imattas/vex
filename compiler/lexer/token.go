// Package lexer turns Vex source into a lossless token stream with byte spans.
package lexer

import "vex/compiler/source"

type Kind uint16

const (
	Invalid Kind = iota
	EOF
	Identifier
	Integer
	Float
	String
	RawString
	ByteString
	InterpolatedString
	Character

	Semicolon
	Comma
	Dot
	DotDot
	DotDotEqual
	Colon
	ColonColon
	Question
	Arrow
	FatArrow

	LParen
	RParen
	LBrace
	RBrace
	LBracket
	RBracket

	Plus
	Minus
	Star
	Slash
	Percent
	Ampersand
	Pipe
	Caret
	Tilde
	Bang
	Equal
	Less
	Greater
	PlusEqual
	MinusEqual
	StarEqual
	SlashEqual
	PercentEqual
	AmpersandEqual
	PipeEqual
	CaretEqual
	ShiftLeft
	ShiftRight
	ShiftLeftEqual
	ShiftRightEqual
	EqualEqual
	BangEqual
	LessEqual
	GreaterEqual
	AndAnd
	OrOr

	Module
	Import
	As
	Pub
	Fn
	Let
	Var
	Const
	Struct
	Enum
	Interface
	Impl
	Type
	If
	Else
	Match
	For
	In
	While
	Loop
	Break
	Continue
	Return
	Defer
	Spawn
	Scope
	Select
	Case
	Default
	Unsafe
	True
	False
	Mut
	Ref
)

type Token struct {
	Kind Kind
	Span source.Span
	Text string
	// LeadingTrivia preserves the exact source text between the previous token
	// and this token. Trivia before an inserted semicolon belongs to that token.
	LeadingTrivia []Trivia
	// Inserted distinguishes a semicolon synthesized from a source newline.
	Inserted bool
}

type TriviaKind uint8

const (
	WhitespaceTrivia TriviaKind = iota
	LineCommentTrivia
	DocCommentTrivia
	BlockCommentTrivia
)

type Trivia struct {
	Kind TriviaKind
	Span source.Span
	Text string
}

var kindNames = map[Kind]string{
	Invalid: "invalid", EOF: "end of file", Identifier: "identifier", Integer: "integer", Float: "float",
	String: "string", RawString: "raw string", ByteString: "byte string", InterpolatedString: "interpolated string", Character: "character",
	Semicolon: ";", Comma: ",", Dot: ".", DotDot: "..", DotDotEqual: "..=", Colon: ":", ColonColon: "::", Question: "?", Arrow: "->", FatArrow: "=>",
	LParen: "(", RParen: ")", LBrace: "{", RBrace: "}", LBracket: "[", RBracket: "]",
	Plus: "+", Minus: "-", Star: "*", Slash: "/", Percent: "%", Ampersand: "&", Pipe: "|", Caret: "^", Tilde: "~", Bang: "!", Equal: "=", Less: "<", Greater: ">",
	PlusEqual: "+=", MinusEqual: "-=", StarEqual: "*=", SlashEqual: "/=", PercentEqual: "%=", AmpersandEqual: "&=", PipeEqual: "|=", CaretEqual: "^=",
	ShiftLeft: "<<", ShiftRight: ">>", ShiftLeftEqual: "<<=", ShiftRightEqual: ">>=", EqualEqual: "==", BangEqual: "!=", LessEqual: "<=", GreaterEqual: ">=", AndAnd: "&&", OrOr: "||",
	Module: "module", Import: "import", As: "as", Pub: "pub", Fn: "fn", Let: "let", Var: "var", Const: "const", Struct: "struct", Enum: "enum", Interface: "interface", Impl: "impl", Type: "type",
	If: "if", Else: "else", Match: "match", For: "for", In: "in", While: "while", Loop: "loop", Break: "break", Continue: "continue", Return: "return", Defer: "defer", Spawn: "spawn", Scope: "scope", Select: "select", Case: "case", Default: "default", Unsafe: "unsafe", True: "true", False: "false", Mut: "mut", Ref: "ref",
}

func (k Kind) String() string {
	if name, ok := kindNames[k]; ok {
		return name
	}
	return "unknown token"
}
