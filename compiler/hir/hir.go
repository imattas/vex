// Package hir contains typed, source-mapped expression nodes between semantic
// analysis and MIR lowering. It has no dependency on the parser or sema.
package hir

import (
	"vex/compiler/lexer"
	"vex/compiler/source"
)

type Expr interface {
	hirExpr()
	ExprType() string
	SourceSpan() source.Span
}

type LiteralExpr struct {
	Type string
	Kind lexer.Kind
	Text string
	Span source.Span
}

func (*LiteralExpr) hirExpr()                  {}
func (e *LiteralExpr) ExprType() string        { return e.Type }
func (e *LiteralExpr) SourceSpan() source.Span { return e.Span }

type UnitExpr struct{ Span source.Span }

func (*UnitExpr) hirExpr()                  {}
func (e *UnitExpr) ExprType() string        { return "void" }
func (e *UnitExpr) SourceSpan() source.Span { return e.Span }

type InterpolatedStringExpr struct {
	Type     string
	Segments []StringSegment
	Span     source.Span
}

type StringSegment struct {
	Text          string
	Value         Expr
	DisplayTarget string
	Span          source.Span
}

func (*InterpolatedStringExpr) hirExpr()                  {}
func (e *InterpolatedStringExpr) ExprType() string        { return e.Type }
func (e *InterpolatedStringExpr) SourceSpan() source.Span { return e.Span }

// NameExpr records semantic resolution separately from its source spelling.
type NameExpr struct {
	Type       string
	Name       string
	Function   string
	EnumTag    int
	HasEnumTag bool
	Span       source.Span
}

func (*NameExpr) hirExpr()                  {}
func (e *NameExpr) ExprType() string        { return e.Type }
func (e *NameExpr) SourceSpan() source.Span { return e.Span }

type UnaryExpr struct {
	Type     string
	Operator lexer.Kind
	Operand  Expr
	Span     source.Span
}

func (*UnaryExpr) hirExpr()                  {}
func (e *UnaryExpr) ExprType() string        { return e.Type }
func (e *UnaryExpr) SourceSpan() source.Span { return e.Span }

// BorrowExpr takes the address of a resolved local binding. Field borrows and
// temporary borrows carry owner/lifetime behavior and remain outside this HIR
// form until those policies have explicit nodes.
type BorrowExpr struct {
	Type    string
	Name    string
	Mutable bool
	Span    source.Span
}

func (*BorrowExpr) hirExpr()                  {}
func (e *BorrowExpr) ExprType() string        { return e.Type }
func (e *BorrowExpr) SourceSpan() source.Span { return e.Span }

// BorrowFieldExpr creates an interior reference while retaining the HIR path
// used to find its managed owner.
type BorrowFieldExpr struct {
	Type    string
	Operand Expr
	Mutable bool
	Span    source.Span
}

func (*BorrowFieldExpr) hirExpr()                  {}
func (e *BorrowFieldExpr) ExprType() string        { return e.Type }
func (e *BorrowFieldExpr) SourceSpan() source.Span { return e.Span }

// BorrowTemporaryExpr makes the explicit spill required to borrow a temporary
// receiver visible to lowering.
type BorrowTemporaryExpr struct {
	Type    string
	Operand Expr
	Mutable bool
	Span    source.Span
}

func (*BorrowTemporaryExpr) hirExpr()                  {}
func (e *BorrowTemporaryExpr) ExprType() string        { return e.Type }
func (e *BorrowTemporaryExpr) SourceSpan() source.Span { return e.Span }

type BinaryExpr struct {
	Type     string
	Operator lexer.Kind
	Left     Expr
	Right    Expr
	Span     source.Span
}

func (*BinaryExpr) hirExpr()                  {}
func (e *BinaryExpr) ExprType() string        { return e.Type }
func (e *BinaryExpr) SourceSpan() source.Span { return e.Span }

type CastExpr struct {
	Type  string
	From  string
	Value Expr
	Span  source.Span
}

func (*CastExpr) hirExpr()                  {}
func (e *CastExpr) ExprType() string        { return e.Type }
func (e *CastExpr) SourceSpan() source.Span { return e.Span }

// MathExpr preserves the selected std.math operation as an explicit typed node.
type MathExpr struct {
	Type      string
	Operation string
	Arguments []Expr
	Span      source.Span
}

func (*MathExpr) hirExpr()                  {}
func (e *MathExpr) ExprType() string        { return e.Type }
func (e *MathExpr) SourceSpan() source.Span { return e.Span }

// CheckedCastExpr represents the explicit checked_cast::<T> operation.
type CheckedCastExpr struct {
	Type   string
	Target string
	Value  Expr
	Span   source.Span
}

func (*CheckedCastExpr) hirExpr()                  {}
func (e *CheckedCastExpr) ExprType() string        { return e.Type }
func (e *CheckedCastExpr) SourceSpan() source.Span { return e.Span }

type AggregateKind uint8

const (
	Array AggregateKind = iota + 1
	Tuple
	Struct
	EnumPayload
)

type AggregateExpr struct {
	Type     string
	Kind     AggregateKind
	Tag      int
	Elements []Expr
	Span     source.Span
}

func (*AggregateExpr) hirExpr()                  {}
func (e *AggregateExpr) ExprType() string        { return e.Type }
func (e *AggregateExpr) SourceSpan() source.Span { return e.Span }

type FieldExpr struct {
	Type        string
	Object      Expr
	Name        string
	Index       int
	Dereference bool
	EnumTag     int
	HasEnumTag  bool
	Span        source.Span
}

func (*FieldExpr) hirExpr()                  {}
func (e *FieldExpr) ExprType() string        { return e.Type }
func (e *FieldExpr) SourceSpan() source.Span { return e.Span }

type IndexExpr struct {
	Type   string
	Object Expr
	Index  Expr
	Span   source.Span
}

func (*IndexExpr) hirExpr()                  {}
func (e *IndexExpr) ExprType() string        { return e.Type }
func (e *IndexExpr) SourceSpan() source.Span { return e.Span }

// SliceExpr is a typed, exclusive-end view operation. Nil bounds remain
// explicit so lowering can select the documented zero/length defaults.
type SliceExpr struct {
	Type   string
	Object Expr
	Start  Expr
	End    Expr
	Span   source.Span
}

type StringLenExpr struct {
	Type  string
	Value Expr
	Span  source.Span
}

func (*StringLenExpr) hirExpr()                  {}
func (e *StringLenExpr) ExprType() string        { return e.Type }
func (e *StringLenExpr) SourceSpan() source.Span { return e.Span }

func (*SliceExpr) hirExpr()                  {}
func (e *SliceExpr) ExprType() string        { return e.Type }
func (e *SliceExpr) SourceSpan() source.Span { return e.Span }

// PropagateExpr makes the checked success/failure edge and payload extraction
// explicit instead of requiring downstream passes to revisit type checking.
type PropagateExpr struct {
	Type                       string
	Value                      Expr
	SourceType, TargetType     string
	SuccessTag, FailureTag     int
	SuccessField, FailureField int
	PayloadType                string
	FailurePayloadType         string
	TargetFailureHasPayload    bool
	Span                       source.Span
}

func (*PropagateExpr) hirExpr()                  {}
func (e *PropagateExpr) ExprType() string        { return e.Type }
func (e *PropagateExpr) SourceSpan() source.Span { return e.Span }

// IfExpr is a typed value join whose result arms contain no statements.
type IfExpr struct {
	Type      string
	Condition Expr
	Then      Expr
	Else      Expr
	Span      source.Span
}

func (*IfExpr) hirExpr()                  {}
func (e *IfExpr) ExprType() string        { return e.Type }
func (e *IfExpr) SourceSpan() source.Span { return e.Span }

// BlockExpr retains the statements and trailing value in a value-producing
// branch, including the lexical scope needed by local bindings.
type BlockExpr struct {
	Type       string
	Statements []Stmt
	Value      Expr
	Span       source.Span
}

func (*BlockExpr) hirExpr()                  {}
func (e *BlockExpr) ExprType() string        { return e.Type }
func (e *BlockExpr) SourceSpan() source.Span { return e.Span }

type MatchPatternKind uint8

const (
	MatchLiteral MatchPatternKind = iota + 1
	MatchEnumVariant
	MatchCatchAll
	MatchStruct
	MatchTuple
	MatchRange
)

type MatchPattern struct {
	Kind       MatchPatternKind
	Literal    Expr
	RangeStart Expr
	RangeEnd   Expr
	Inclusive  bool
	Tag        int
	Binding    string
	Payload    []BindingPattern
	Type       string
	Fields     []MatchStructField
	Refutable  bool
	Span       source.Span
}

type MatchStructField struct {
	Index   int
	Type    string
	Binding string
	Literal Expr
	Nested  *MatchPattern
	Span    source.Span
}

type MatchArm struct {
	Pattern MatchPattern
	Guard   Expr
	Value   Expr
	Group   int
	Span    source.Span
}

// MatchExpr is the initial HIR form for unguarded simple patterns.
type MatchExpr struct {
	Type        string
	Value       Expr
	ValueType   string
	PayloadEnum bool
	Arms        []MatchArm
	Span        source.Span
}

func (*MatchExpr) hirExpr()                  {}
func (e *MatchExpr) ExprType() string        { return e.Type }
func (e *MatchExpr) SourceSpan() source.Span { return e.Span }

type MatchStmtArm struct {
	Pattern MatchPattern
	Guard   Expr
	Body    *BlockStmt
	Group   int
	Span    source.Span
}

type MatchStmt struct {
	Value       Expr
	ValueType   string
	PayloadEnum bool
	Returns     bool
	Arms        []MatchStmtArm
	Span        source.Span
}

func (*MatchStmt) hirStmt()                  {}
func (s *MatchStmt) SourceSpan() source.Span { return s.Span }

type ClosureParameter struct {
	Name, Type string
	Span       source.Span
}

type ClosureCapture struct {
	Name, Type string
	Span       source.Span
}

type ClosureExpr struct {
	Type       string
	Result     string
	Parameters []ClosureParameter
	Captures   []ClosureCapture
	Body       *BlockStmt
	Span       source.Span
}

func (*ClosureExpr) hirExpr()                  {}
func (e *ClosureExpr) ExprType() string        { return e.Type }
func (e *ClosureExpr) SourceSpan() source.Span { return e.Span }

type Stmt interface {
	hirStmt()
	SourceSpan() source.Span
}

type BlockStmt struct {
	Statements []Stmt
	Span       source.Span
}

func (*BlockStmt) hirStmt()                  {}
func (s *BlockStmt) SourceSpan() source.Span { return s.Span }

type LetStmt struct {
	Name    string
	Type    string
	Mutable bool
	Pattern *BindingPattern
	Value   Expr
	Span    source.Span
}

// BindingPattern represents supported irrefutable local destructuring. Its
// type is the value type at this pattern node, so lowering can extract fields
// without consulting the AST.
type BindingPattern struct {
	Name     string
	Type     string
	Elements []BindingPattern
	Fields   []BindingField
	Struct   bool
	Span     source.Span
}

type BindingField struct {
	Index   int
	Pattern BindingPattern
	Span    source.Span
}

func (*LetStmt) hirStmt()                  {}
func (s *LetStmt) SourceSpan() source.Span { return s.Span }

type ReturnStmt struct {
	Value Expr
	Span  source.Span
}

func (*ReturnStmt) hirStmt()                  {}
func (s *ReturnStmt) SourceSpan() source.Span { return s.Span }

type ExprStmt struct {
	Value Expr
	Span  source.Span
}

func (*ExprStmt) hirStmt()                  {}
func (s *ExprStmt) SourceSpan() source.Span { return s.Span }

type AssignStmt struct {
	Target   Expr
	Type     string
	Operator lexer.Kind
	Value    Expr
	Span     source.Span
}

func (*AssignStmt) hirStmt()                  {}
func (s *AssignStmt) SourceSpan() source.Span { return s.Span }

type IfStmt struct {
	Condition Expr
	Then      *BlockStmt
	Else      Stmt
	Span      source.Span
}

func (*IfStmt) hirStmt()                  {}
func (s *IfStmt) SourceSpan() source.Span { return s.Span }

type BreakStmt struct{ Span source.Span }

func (*BreakStmt) hirStmt()                  {}
func (s *BreakStmt) SourceSpan() source.Span { return s.Span }

type ContinueStmt struct{ Span source.Span }

func (*ContinueStmt) hirStmt()                  {}
func (s *ContinueStmt) SourceSpan() source.Span { return s.Span }

type WhileStmt struct {
	Condition Expr
	Body      *BlockStmt
	Span      source.Span
}

func (*WhileStmt) hirStmt()                  {}
func (s *WhileStmt) SourceSpan() source.Span { return s.Span }

type LoopStmt struct {
	Body *BlockStmt
	Span source.Span
}

func (*LoopStmt) hirStmt()                  {}
func (s *LoopStmt) SourceSpan() source.Span { return s.Span }

type ForRangeStmt struct {
	Name      string
	Type      string
	Start     Expr
	End       Expr
	Inclusive bool
	Body      *BlockStmt
	Span      source.Span
}

func (*ForRangeStmt) hirStmt()                  {}
func (s *ForRangeStmt) SourceSpan() source.Span { return s.Span }

type ForEachStmt struct {
	Name         string
	IterableType string
	Iterable     Expr
	Body         *BlockStmt
	Span         source.Span
}

func (*ForEachStmt) hirStmt()                  {}
func (s *ForEachStmt) SourceSpan() source.Span { return s.Span }

type DeferStmt struct {
	Call *CallExpr
	Span source.Span
}

func (*DeferStmt) hirStmt()                  {}
func (s *DeferStmt) SourceSpan() source.Span { return s.Span }

type CallExpr struct {
	Type        string
	Callee      Expr
	Target      string
	Receiver    Expr
	HasReceiver bool
	Arguments   []Expr
	Span        source.Span
}

func (*CallExpr) hirExpr()                  {}
func (e *CallExpr) ExprType() string        { return e.Type }
func (e *CallExpr) SourceSpan() source.Span { return e.Span }
