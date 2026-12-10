// Package parser defines the surface AST and parses Vex source tokens.
package parser

import (
	"vex/compiler/lexer"
	"vex/compiler/source"
)

type Program struct {
	Module       string
	Imports      []Import
	Declarations []Decl
	Span         source.Span
}

type Import struct {
	Path, Alias string
	Span        source.Span
}

type Decl interface {
	declNode()
	SourceSpan() source.Span
}
type Function struct {
	Public              bool
	Name                string
	TypeParameters      []string
	TypeParameterBounds map[string][]string
	ModulePath          string
	Parameters          []Parameter
	Result              string
	Body                *BlockStmt
	Span                source.Span
}

func (*Function) declNode()                 {}
func (n *Function) SourceSpan() source.Span { return n.Span }

type Constant struct {
	Public     bool
	Name, Type string
	Value      Expr
	Span       source.Span
}

func (*Constant) declNode()                 {}
func (n *Constant) SourceSpan() source.Span { return n.Span }

type TypeAlias struct {
	Public       bool
	Name, Target string
	Span         source.Span
}

func (*TypeAlias) declNode()                 {}
func (n *TypeAlias) SourceSpan() source.Span { return n.Span }

type StructDecl struct {
	Public         bool
	Name           string
	TypeParameters []string
	ModulePath     string
	Fields         []StructField
	Span           source.Span
}

func (*StructDecl) declNode()                 {}
func (n *StructDecl) SourceSpan() source.Span { return n.Span }

type StructField struct {
	Public bool
	Name   string
	Type   string
	Span   source.Span
}

type EnumDecl struct {
	Public         bool
	Name           string
	TypeParameters []string
	ModulePath     string
	Variants       []EnumVariant
	Span           source.Span
}

func (*EnumDecl) declNode()                 {}
func (n *EnumDecl) SourceSpan() source.Span { return n.Span }

// InterfaceDecl declares a structural method set. Interface methods are
// signatures only; implementations and dynamic dispatch are checked/lowered
// by later compiler passes.
type InterfaceDecl struct {
	Public  bool
	Name    string
	Methods []InterfaceMethod
	Span    source.Span
}

func (*InterfaceDecl) declNode()                 {}
func (n *InterfaceDecl) SourceSpan() source.Span { return n.Span }

type InterfaceMethod struct {
	Name       string
	Parameters []Parameter
	Result     string
	Span       source.Span
}

// ImplDecl groups inherent methods for one nominal type.
type ImplDecl struct {
	Target     string
	ModulePath string
	Methods    []*Function
	Span       source.Span
}

func (*ImplDecl) declNode()                 {}
func (n *ImplDecl) SourceSpan() source.Span { return n.Span }

type EnumVariant struct {
	Name   string
	Fields []EnumField
	Span   source.Span
}

type EnumField struct {
	Name, Type string
	Span       source.Span
}

type Parameter struct {
	Name, Type string
	Span       source.Span
}

type Stmt interface {
	stmtNode()
	SourceSpan() source.Span
}
type BlockStmt struct {
	Statements []Stmt
	Span       source.Span
}

func (*BlockStmt) stmtNode()                 {}
func (n *BlockStmt) SourceSpan() source.Span { return n.Span }

type LetStmt struct {
	Mutable    bool
	Name, Type string
	Pattern    Expr
	Value      Expr
	Span       source.Span
}

// BindingNames returns identifier patterns in the name/tuple subset used by
// local binding declarations. Wildcard discards are omitted.
func BindingNames(pattern Expr) []*NameExpr {
	var names []*NameExpr
	var visit func(Expr)
	visit = func(expression Expr) {
		switch node := expression.(type) {
		case *NameExpr:
			if node.Name != "_" {
				names = append(names, node)
			}
		case *TupleExpr:
			for _, element := range node.Elements {
				visit(element)
			}
		}
	}
	visit(pattern)
	return names
}

func (*LetStmt) stmtNode()                 {}
func (n *LetStmt) SourceSpan() source.Span { return n.Span }

type ReturnStmt struct {
	Value Expr
	Span  source.Span
}

func (*ReturnStmt) stmtNode()                 {}
func (n *ReturnStmt) SourceSpan() source.Span { return n.Span }

type ExprStmt struct {
	Value Expr
	Span  source.Span
}

func (*ExprStmt) stmtNode()                 {}
func (n *ExprStmt) SourceSpan() source.Span { return n.Span }

type DeferStmt struct {
	Call Expr
	Span source.Span
}

func (*DeferStmt) stmtNode()                 {}
func (n *DeferStmt) SourceSpan() source.Span { return n.Span }

type AssignStmt struct {
	Target   Expr
	Operator lexer.Kind
	Value    Expr
	Span     source.Span
}

func (*AssignStmt) stmtNode()                 {}
func (n *AssignStmt) SourceSpan() source.Span { return n.Span }

type IfStmt struct {
	Condition Expr
	Then      *BlockStmt
	Else      Stmt
	Span      source.Span
}

func (*IfStmt) stmtNode()                 {}
func (n *IfStmt) SourceSpan() source.Span { return n.Span }

type WhileStmt struct {
	Condition Expr
	Body      *BlockStmt
	Span      source.Span
}

func (*WhileStmt) stmtNode()                 {}
func (n *WhileStmt) SourceSpan() source.Span { return n.Span }

type LoopStmt struct {
	Body *BlockStmt
	Span source.Span
}

func (*LoopStmt) stmtNode()                 {}
func (n *LoopStmt) SourceSpan() source.Span { return n.Span }

type ForRangeStmt struct {
	Name      string
	Start     Expr
	End       Expr
	Inclusive bool
	Body      *BlockStmt
	Span      source.Span
}

func (*ForRangeStmt) stmtNode()                 {}
func (n *ForRangeStmt) SourceSpan() source.Span { return n.Span }

type ForEachStmt struct {
	Name     string
	Iterable Expr
	Body     *BlockStmt
	Span     source.Span
}

func (*ForEachStmt) stmtNode()                 {}
func (n *ForEachStmt) SourceSpan() source.Span { return n.Span }

type BreakStmt struct{ Span source.Span }

func (*BreakStmt) stmtNode()                 {}
func (n *BreakStmt) SourceSpan() source.Span { return n.Span }

type ContinueStmt struct{ Span source.Span }

func (*ContinueStmt) stmtNode()                 {}
func (n *ContinueStmt) SourceSpan() source.Span { return n.Span }

type MatchArm struct {
	Pattern Expr
	Guard   Expr
	OrGroup bool
	Body    *BlockStmt
	Span    source.Span
}

// RangePattern is an inclusive or exclusive constant range used only in match arms.
type RangePattern struct {
	Start, End Expr
	Inclusive  bool
	Span       source.Span
}

func (*RangePattern) exprNode()                 {}
func (n *RangePattern) SourceSpan() source.Span { return n.Span }

type MatchStmt struct {
	Value Expr
	Arms  []MatchArm
	Span  source.Span
}

func (*MatchStmt) stmtNode()                 {}
func (n *MatchStmt) SourceSpan() source.Span { return n.Span }

// MatchExprArm is one pattern and resulting expression in an expression-valued match.
type MatchExprArm struct {
	Pattern Expr
	Guard   Expr
	OrGroup bool
	Value   Expr
	Span    source.Span
}

// MatchExpr selects the value of the arm whose pattern matches Value.
type MatchExpr struct {
	Value Expr
	Arms  []MatchExprArm
	Span  source.Span
}

func (*MatchExpr) exprNode()                 {}
func (n *MatchExpr) SourceSpan() source.Span { return n.Span }

// BlockExpr contains statements followed by the expression that determines its value.
type BlockExpr struct {
	Statements []Stmt
	Value      Expr
	Span       source.Span
}

func (*BlockExpr) exprNode()                 {}
func (n *BlockExpr) SourceSpan() source.Span { return n.Span }

// IfExpr evaluates one of its result-valued branches based on Condition.
type IfExpr struct {
	Condition Expr
	Then      *BlockExpr
	Else      *BlockExpr
	Span      source.Span
}

func (*IfExpr) exprNode()                 {}
func (n *IfExpr) SourceSpan() source.Span { return n.Span }

// ClosureExpr is an anonymous function literal. Parameter types may be omitted
// when an expected function type supplies them.
type ClosureExpr struct {
	Parameters []Parameter
	Result     string
	Body       *BlockStmt
	Span       source.Span
}

func (*ClosureExpr) exprNode()                 {}
func (n *ClosureExpr) SourceSpan() source.Span { return n.Span }

type Expr interface {
	exprNode()
	SourceSpan() source.Span
}
type NameExpr struct {
	Name string
	Span source.Span
}

func (*NameExpr) exprNode()                 {}
func (n *NameExpr) SourceSpan() source.Span { return n.Span }

// UnitExpr is the sole value of the void type, written ().
type UnitExpr struct{ Span source.Span }

func (*UnitExpr) exprNode()                 {}
func (n *UnitExpr) SourceSpan() source.Span { return n.Span }

// TupleExpr is a positional aggregate value. A trailing comma distinguishes a one-element tuple from grouping.
type TupleExpr struct {
	Elements []Expr
	Span     source.Span
}

func (*TupleExpr) exprNode()                 {}
func (n *TupleExpr) SourceSpan() source.Span { return n.Span }

type LiteralExpr struct {
	Kind lexer.Kind
	Text string
	Span source.Span
}

func (*LiteralExpr) exprNode()                 {}
func (n *LiteralExpr) SourceSpan() source.Span { return n.Span }

// InterpolatedStringExpr contains decoded literal text and parsed expression
// segments in source order. A non-nil Value marks an expression segment.
type InterpolatedStringExpr struct {
	Segments []InterpolatedStringSegment
	Span     source.Span
}

func (*InterpolatedStringExpr) exprNode()                 {}
func (n *InterpolatedStringExpr) SourceSpan() source.Span { return n.Span }

type InterpolatedStringSegment struct {
	Text  string
	Value Expr
	Span  source.Span
}

type ArrayExpr struct {
	Elements []Expr
	Span     source.Span
}

func (*ArrayExpr) exprNode()                 {}
func (n *ArrayExpr) SourceSpan() source.Span { return n.Span }

type UnaryExpr struct {
	Operator lexer.Kind
	Mutable  bool // only meaningful for address-of expressions (&mut value)
	Operand  Expr
	Span     source.Span
}

func (*UnaryExpr) exprNode()                 {}
func (n *UnaryExpr) SourceSpan() source.Span { return n.Span }

type BinaryExpr struct {
	Left     Expr
	Operator lexer.Kind
	Right    Expr
	Span     source.Span
}

func (*BinaryExpr) exprNode()                 {}
func (n *BinaryExpr) SourceSpan() source.Span { return n.Span }

type CallExpr struct {
	Callee        Expr
	TypeArguments []string
	Arguments     []Expr
	Span          source.Span
}

func (*CallExpr) exprNode()                 {}
func (n *CallExpr) SourceSpan() source.Span { return n.Span }

type FieldExpr struct {
	Object Expr
	Name   string
	Span   source.Span
}

func (*FieldExpr) exprNode()                 {}
func (n *FieldExpr) SourceSpan() source.Span { return n.Span }

type StructLiteralField struct {
	Name  string
	Value Expr
	Span  source.Span
}

type StructLiteralExpr struct {
	Type   string
	Fields []StructLiteralField
	Span   source.Span
}

func (*StructLiteralExpr) exprNode()                 {}
func (n *StructLiteralExpr) SourceSpan() source.Span { return n.Span }

type IndexExpr struct {
	Object, Index Expr
	Span          source.Span
}

func (*IndexExpr) exprNode()                 {}
func (n *IndexExpr) SourceSpan() source.Span { return n.Span }

// SliceExpr creates a view over a fixed array or an existing slice. Missing
// bounds mean zero and the source length respectively; the end is exclusive.
type SliceExpr struct {
	Object Expr
	Start  Expr
	End    Expr
	Span   source.Span
}

func (*SliceExpr) exprNode()                 {}
func (n *SliceExpr) SourceSpan() source.Span { return n.Span }

type PropagateExpr struct {
	Value Expr
	Span  source.Span
}

func (*PropagateExpr) exprNode()                 {}
func (n *PropagateExpr) SourceSpan() source.Span { return n.Span }

type CastExpr struct {
	Value Expr
	Type  string
	Span  source.Span
}

func (*CastExpr) exprNode()                 {}
func (n *CastExpr) SourceSpan() source.Span { return n.Span }
