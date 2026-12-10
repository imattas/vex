// Package sema performs name resolution and type/flow checks on the parsed AST.
package sema

import (
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"

	"vex/compiler/lexer"
	"vex/compiler/parser"
	"vex/compiler/source"
	"vex/compiler/stdlib"
)

type Diagnostic struct {
	Code, Message string
	Severity      Severity
	Span          source.Span
}

type Severity string

const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
)

// CheckOptions sets per-check limits for generic expansion and opt-in lint
// diagnostics. A zero or negative limit selects its documented default;
// larger positive limits are capped at the compiler's hard safety ceiling.
type CheckOptions struct {
	MaxGenericEnumInstances           int
	MaxGenericStructInstances         int
	MaxGenericInstantiationDepth      int
	MaxGenericFunctionSpecializations int
	WarnUnusedLocals                  bool
}

const (
	defaultMaxGenericEnumInstances           = 1024
	defaultMaxGenericStructInstances         = 1024
	defaultMaxGenericInstantiationDepth      = 128
	defaultMaxGenericFunctionSpecializations = 256
	maxGenericEnumInstances                  = 16384
	maxGenericStructInstances                = 16384
	maxGenericInstantiationDepth             = 256
	maxGenericFunctionSpecializations        = 16384
	maxConstantExpressionDepth               = 256
	maxConstantExpressionNodes               = 100000
	maxConstantIntegerBits                   = 1 << 20
)

type Type struct{ Name string }
type FunctionType struct {
	Parameters           []Type
	Result               Type
	TypeParameters       []string
	TypeParameterBounds  map[string][]string
	SpecializationPrefix string
	Declaration          *parser.Function
}
type Result struct {
	ExprTypes           map[parser.Expr]Type
	Functions           map[string]FunctionType
	Constants           map[string]*parser.Constant
	Structs             map[string]*parser.StructDecl
	Enums               map[string]*parser.EnumDecl
	Interfaces          map[string]*parser.InterfaceDecl
	Methods             map[string]FunctionType
	FieldIndices        map[*parser.FieldExpr]int
	FieldDereferences   map[*parser.FieldExpr]bool
	BorrowedTemporaries map[*parser.UnaryExpr]bool
	BorrowedFields      map[*parser.UnaryExpr]bool
	EnumTags            map[parser.Expr]int
	MatchReturns        map[*parser.MatchStmt]bool
	Propagations        map[*parser.PropagateExpr]PropagationInfo
	CallTargets         map[*parser.CallExpr]string
	DisplayTargets      map[parser.Expr]string
	FunctionValues      map[*parser.NameExpr]string
	NameTargets         map[*parser.NameExpr]source.Span
	MethodCalls         map[*parser.CallExpr]MethodCallInfo
	ClosureCaptures     map[*parser.ClosureExpr][]ClosureCapture
	ClosureParameters   map[*parser.ClosureExpr][]Type
	EntryErrorType      string
	EntryErrorDisplay   string
}

// ClosureCapture is a by-value local copied into a closure environment.
type ClosureCapture struct {
	Name string
	Type Type
	Span source.Span
}

type MethodCallInfo struct {
	MethodKey string
	Receiver  parser.Expr
}

// MethodSymbol returns the stable internal symbol used for lowered methods.
func MethodSymbol(target, method string) string {
	return "__vex_method_" + strconv.Itoa(len(target)) + "_" + target + "_" + strconv.Itoa(len(method)) + "_" + method
}

// PropagationInfo records the concrete enum variants used by one postfix ?.
type PropagationInfo struct {
	SourceType, TargetType     string
	SuccessTag, FailureTag     int
	SuccessField, FailureField int
	PayloadType                string
}

type local struct {
	typ                  Type
	mutable, initialized bool
	constant             bool
	name                 string
	span                 source.Span
	used                 bool
}
type scope struct {
	parent *scope
	names  map[string]*local
}

type closureCheck struct {
	locals   map[*local]bool
	captures map[*local]bool
	values   map[*local]*local
	ordered  []ClosureCapture
}

func newScope(parent *scope) *scope { return &scope{parent: parent, names: make(map[string]*local)} }

func (c *checker) bindLocal(name string, typ Type, initialized bool, span source.Span) *local {
	item := &local{typ: typ, initialized: initialized, name: name, span: span}
	c.root.names[name] = item
	if len(c.closureChecks) != 0 {
		c.closureChecks[len(c.closureChecks)-1].locals[item] = true
	}
	if c.warnUnusedLocals {
		c.unusedLocals = append(c.unusedLocals, item)
	}
	return item
}

func (c *checker) closureLocal(name string, item *local) *local {
	if item == nil || item.constant || len(c.closureChecks) == 0 {
		return item
	}
	for _, closure := range c.closureChecks {
		if closure.locals[item] || closure.captures[item] {
			continue
		}
		closure.captures[item] = true
		closure.ordered = append(closure.ordered, ClosureCapture{Name: item.name, Type: item.typ, Span: item.span})
		closure.values[item] = &local{typ: item.typ, initialized: item.initialized, name: item.name, span: item.span}
	}
	current := c.closureChecks[len(c.closureChecks)-1]
	if current.locals[item] {
		return item
	}
	captured := current.values[item]
	if captured == nil {
		captured = &local{typ: item.typ, initialized: item.initialized, name: item.name, span: item.span}
		current.values[item] = captured
	}
	c.root.names[name] = captured
	current.locals[captured] = true
	return captured
}
func (s *scope) find(name string) *local {
	for at := s; at != nil; at = at.parent {
		if item := at.names[name]; item != nil {
			return item
		}
	}
	return nil
}

type checker struct {
	program                           *parser.Program
	result                            *Result
	diagnostics                       []Diagnostic
	functions                         map[string]FunctionType
	current                           *FunctionType
	root                              *scope
	loops                             []loopFlow
	ioAliases                         map[string]map[string]bool
	testingAliases                    map[string]map[string]bool
	mathAliases                       map[string]map[string]bool
	timeAliases                       map[string]map[string]bool
	cryptoAliases                     map[string]map[string]bool
	osAliases                         map[string]map[string]bool
	fsAliases                         map[string]map[string]bool
	textAliases                       map[string]map[string]bool
	ioImports                         map[string]map[string]parser.Import
	ioUsed                            map[string]map[string]bool
	allConstants                      map[string]bool
	constantDecls                     map[string]*parser.Constant
	constantState                     map[string]uint8
	structs                           map[string]*parser.StructDecl
	enums                             map[string]*parser.EnumDecl
	interfaces                        map[string]*parser.InterfaceDecl
	methodFunctions                   map[*parser.Function]FunctionType
	methods                           map[string]FunctionType
	instantiating                     map[string]bool
	instantiationStack                []string
	genericInstanceCount              int
	genericStructInstanceCount        int
	specializationCount               int
	maxGenericEnumInstances           int
	maxGenericStructInstances         int
	maxGenericInstantiationDepth      int
	maxGenericFunctionSpecializations int
	currentModule                     string
	currentSourceFile                 string
	unusedLocals                      []*local
	warnUnusedLocals                  bool
	lintedFunctions                   map[*parser.Function]bool
	closureChecks                     []*closureCheck
}

type loopFlow struct {
	hasBreak   bool
	breakState map[*local]bool
}

type statementFlow uint8

const (
	flowFallthrough statementFlow = iota
	flowReturn
	flowBreak
	flowContinue
)

func Check(program *parser.Program) (*Result, []Diagnostic) {
	return CheckWithOptions(program, CheckOptions{})
}

// CheckWithOptions performs semantic checking with caller-selected resource
// limits. Values at or below zero use the standard defaults, and values above
// the hard safety ceilings are capped.
func CheckWithOptions(program *parser.Program, options CheckOptions) (*Result, []Diagnostic) {
	if options.MaxGenericEnumInstances <= 0 {
		options.MaxGenericEnumInstances = defaultMaxGenericEnumInstances
	} else if options.MaxGenericEnumInstances > maxGenericEnumInstances {
		options.MaxGenericEnumInstances = maxGenericEnumInstances
	}
	if options.MaxGenericStructInstances <= 0 {
		options.MaxGenericStructInstances = defaultMaxGenericStructInstances
	} else if options.MaxGenericStructInstances > maxGenericStructInstances {
		options.MaxGenericStructInstances = maxGenericStructInstances
	}
	if options.MaxGenericInstantiationDepth <= 0 {
		options.MaxGenericInstantiationDepth = defaultMaxGenericInstantiationDepth
	} else if options.MaxGenericInstantiationDepth > maxGenericInstantiationDepth {
		options.MaxGenericInstantiationDepth = maxGenericInstantiationDepth
	}
	if options.MaxGenericFunctionSpecializations <= 0 {
		options.MaxGenericFunctionSpecializations = defaultMaxGenericFunctionSpecializations
	} else if options.MaxGenericFunctionSpecializations > maxGenericFunctionSpecializations {
		options.MaxGenericFunctionSpecializations = maxGenericFunctionSpecializations
	}
	c := &checker{program: program, result: &Result{ExprTypes: make(map[parser.Expr]Type), Functions: make(map[string]FunctionType), Methods: make(map[string]FunctionType), Constants: make(map[string]*parser.Constant), Structs: make(map[string]*parser.StructDecl), Enums: make(map[string]*parser.EnumDecl), Interfaces: make(map[string]*parser.InterfaceDecl), FieldIndices: make(map[*parser.FieldExpr]int), FieldDereferences: make(map[*parser.FieldExpr]bool), BorrowedTemporaries: make(map[*parser.UnaryExpr]bool), BorrowedFields: make(map[*parser.UnaryExpr]bool), EnumTags: make(map[parser.Expr]int), MatchReturns: make(map[*parser.MatchStmt]bool), Propagations: make(map[*parser.PropagateExpr]PropagationInfo), CallTargets: make(map[*parser.CallExpr]string), DisplayTargets: make(map[parser.Expr]string), FunctionValues: make(map[*parser.NameExpr]string), NameTargets: make(map[*parser.NameExpr]source.Span), MethodCalls: make(map[*parser.CallExpr]MethodCallInfo), ClosureCaptures: make(map[*parser.ClosureExpr][]ClosureCapture), ClosureParameters: make(map[*parser.ClosureExpr][]Type)}, functions: make(map[string]FunctionType), methodFunctions: make(map[*parser.Function]FunctionType), methods: make(map[string]FunctionType), root: newScope(nil), ioAliases: make(map[string]map[string]bool), testingAliases: make(map[string]map[string]bool), mathAliases: make(map[string]map[string]bool), timeAliases: make(map[string]map[string]bool), cryptoAliases: make(map[string]map[string]bool), osAliases: make(map[string]map[string]bool), fsAliases: make(map[string]map[string]bool), textAliases: make(map[string]map[string]bool), allConstants: make(map[string]bool), constantDecls: make(map[string]*parser.Constant), constantState: make(map[string]uint8), structs: make(map[string]*parser.StructDecl), enums: make(map[string]*parser.EnumDecl), interfaces: make(map[string]*parser.InterfaceDecl), instantiating: make(map[string]bool), maxGenericEnumInstances: options.MaxGenericEnumInstances, maxGenericStructInstances: options.MaxGenericStructInstances, maxGenericInstantiationDepth: options.MaxGenericInstantiationDepth, maxGenericFunctionSpecializations: options.MaxGenericFunctionSpecializations, warnUnusedLocals: options.WarnUnusedLocals, lintedFunctions: make(map[*parser.Function]bool)}
	for _, enum := range preludeEnums() {
		c.enums[enum.Name] = enum
		c.result.Enums[enum.Name] = enum
	}
	for _, decl := range program.Declarations {
		switch node := decl.(type) {
		case *parser.InterfaceDecl:
			if c.interfaces[node.Name] != nil || c.structs[node.Name] != nil || c.enums[node.Name] != nil {
				c.error("VX-T001", "duplicate top-level type '"+node.Name+"'", node.Span)
				continue
			}
			c.interfaces[node.Name] = node
			c.result.Interfaces[node.Name] = node
			seenMethods := make(map[string]bool)
			for _, method := range node.Methods {
				if seenMethods[method.Name] {
					c.error("VX-T082", "duplicate method '"+method.Name+"' in interface '"+node.Name+"'", method.Span)
				}
				seenMethods[method.Name] = true
				seenParams := make(map[string]bool)
				for _, parameter := range method.Parameters {
					if seenParams[parameter.Name] {
						c.error("VX-T083", "duplicate parameter '"+parameter.Name+"' in interface method", parameter.Span)
					}
					seenParams[parameter.Name] = true
					if !c.validInterfaceMethodType(parameter.Type) {
						c.error("VX-T003", "unknown or unsupported interface method parameter type '"+parameter.Type+"'", parameter.Span)
					}
				}
				if method.Result != "" && !c.validInterfaceMethodType(method.Result) {
					c.error("VX-T003", "unknown or unsupported interface method result type '"+method.Result+"'", method.Span)
				}
			}
		case *parser.StructDecl:
			if c.structs[node.Name] != nil || c.enums[node.Name] != nil || c.interfaces[node.Name] != nil {
				c.error("VX-T001", "duplicate top-level type '"+node.Name+"'", node.Span)
				continue
			}
			c.structs[node.Name] = node
			c.result.Structs[node.Name] = node
			seenFields := make(map[string]bool)
			for _, field := range node.Fields {
				if seenFields[field.Name] {
					c.error("VX-T050", "duplicate field '"+field.Name+"' in struct '"+node.Name+"'", field.Span)
				}
				seenFields[field.Name] = true
			}
		case *parser.EnumDecl:
			if c.enums[node.Name] != nil || c.structs[node.Name] != nil || c.interfaces[node.Name] != nil {
				c.error("VX-T001", "duplicate top-level type '"+node.Name+"'", node.Span)
				continue
			}
			c.enums[node.Name] = node
			c.result.Enums[node.Name] = node
			if len(node.Variants) == 0 {
				c.error("VX-T060", "enum '"+node.Name+"' must declare at least one variant", node.Span)
			}
			seen := make(map[string]bool)
			for _, variant := range node.Variants {
				if seen[variant.Name] {
					c.error("VX-T061", "duplicate variant '"+variant.Name+"' in enum '"+node.Name+"'", variant.Span)
				}
				seen[variant.Name] = true
			}
		}
	}
	for _, imp := range program.Imports {
		module, ok := stdlib.Lookup(imp.Path)
		if !ok {
			c.error("VX-T030", "module import is not implemented: '"+imp.Path+"'", imp.Span)
			continue
		}
		alias := imp.Alias
		if alias == "" {
			alias = module.DefaultAlias
		}
		aliasMap := c.ioAliases
		switch module.Kind {
		case stdlib.Testing:
			aliasMap = c.testingAliases
		case stdlib.Math:
			aliasMap = c.mathAliases
		case stdlib.Time:
			aliasMap = c.timeAliases
		case stdlib.Crypto:
			aliasMap = c.cryptoAliases
		case stdlib.OS:
			aliasMap = c.osAliases
		case stdlib.Filesystem:
			aliasMap = c.fsAliases
		case stdlib.Text:
			aliasMap = c.textAliases
		}
		aliases := aliasMap[imp.Span.File]
		if aliases == nil {
			aliases = make(map[string]bool)
			aliasMap[imp.Span.File] = aliases
		}
		if aliases[alias] {
			c.error("VX-T031", "duplicate import alias '"+alias+"'", imp.Span)
		}
		aliases[alias] = true
		if c.warnUnusedLocals {
			if c.ioImports == nil {
				c.ioImports = make(map[string]map[string]parser.Import)
			}
			imports := c.ioImports[imp.Span.File]
			if imports == nil {
				imports = make(map[string]parser.Import)
				c.ioImports[imp.Span.File] = imports
			}
			imports[alias] = imp
		}
	}
	c.prepareTypeAliases()
	c.prepareImplMethods()
	for _, decl := range program.Declarations {
		if constant, ok := decl.(*parser.Constant); ok {
			if c.structs[constant.Name] != nil {
				c.error("VX-T001", "duplicate top-level name '"+constant.Name+"'", constant.Span)
				continue
			}
			if c.enums[constant.Name] != nil {
				c.error("VX-T001", "duplicate top-level name '"+constant.Name+"'", constant.Span)
				continue
			}
			if c.interfaces[constant.Name] != nil {
				c.error("VX-T001", "duplicate top-level name '"+constant.Name+"'", constant.Span)
				continue
			}
			c.allConstants[constant.Name] = true
			if _, exists := c.constantDecls[constant.Name]; exists {
				c.error("VX-T001", "duplicate constant '"+constant.Name+"'", constant.Span)
				continue
			}
			c.constantDecls[constant.Name] = constant
		}
	}
	for _, decl := range program.Declarations {
		if constant, ok := decl.(*parser.Constant); ok {
			if c.constantDecls[constant.Name] == constant {
				c.resolveConstant(constant.Name)
			}
		}
	}
	for _, decl := range program.Declarations {
		fn, ok := decl.(*parser.Function)
		if !ok {
			continue
		}
		if _, exists := c.root.names[fn.Name]; exists {
			c.error("VX-T001", "duplicate top-level name '"+fn.Name+"'", fn.Span)
			continue
		}
		if c.structs[fn.Name] != nil {
			c.error("VX-T001", "duplicate top-level name '"+fn.Name+"'", fn.Span)
			continue
		}
		if c.enums[fn.Name] != nil {
			c.error("VX-T001", "duplicate top-level name '"+fn.Name+"'", fn.Span)
			continue
		}
		if c.interfaces[fn.Name] != nil {
			c.error("VX-T001", "duplicate top-level name '"+fn.Name+"'", fn.Span)
			continue
		}
		if _, exists := c.functions[fn.Name]; exists {
			c.error("VX-T001", "duplicate function '"+fn.Name+"'", fn.Span)
			continue
		}
		ft := FunctionType{Declaration: fn, TypeParameters: append([]string(nil), fn.TypeParameters...), TypeParameterBounds: cloneTypeParameterBounds(fn.TypeParameterBounds), Result: Type{Name: "void"}}
		if fn.Result != "" {
			ft.Result = Type{Name: fn.Result}
		}
		for _, param := range fn.Parameters {
			ft.Parameters = append(ft.Parameters, Type{Name: strings.TrimPrefix(param.Type, "mut ")})
		}
		c.functions[fn.Name] = ft
	}
	for _, fn := range c.functions {
		if len(fn.TypeParameters) != 0 {
			continue
		}
		previousFile := c.currentSourceFile
		if fn.Declaration != nil {
			c.currentSourceFile = fn.Declaration.Span.File
		}
		for _, parameter := range fn.Parameters {
			c.validType(parameter.Name)
		}
		c.validType(fn.Result.Name)
		c.currentSourceFile = previousFile
	}
	for index := 0; index < len(program.Declarations); index++ {
		if fn, ok := program.Declarations[index].(*parser.Function); ok {
			c.function(fn)
		}
	}
	for _, declaration := range program.Declarations {
		if impl, ok := declaration.(*parser.ImplDecl); ok {
			for _, method := range impl.Methods {
				c.function(method)
			}
		}
	}
	c.checkEntryPoint()
	c.warnUnusedIOImports()
	c.checkStructCycles()
	c.checkEnumFields()
	c.checkEnumCycles()
	c.result.Functions = c.functions
	c.result.Methods = c.methods
	return c.result, c.diagnostics
}

func (c *checker) checkEntryPoint() {
	entry, exists := c.functions["main"]
	if !exists || entry.Declaration == nil {
		return
	}
	declaration := entry.Declaration
	if len(declaration.TypeParameters) != 0 || len(entry.Parameters) != 0 {
		c.error("VX-T096", "entry function main must not have parameters or generic type parameters", declaration.Span)
		return
	}
	if entry.Result.Name == "void" || entry.Result.Name == "i32" {
		return
	}
	base, arguments, generic := genericTypeParts(entry.Result.Name)
	if !generic || base != "Result" || len(arguments) != 2 || arguments[0] != "void" {
		c.error("VX-T096", "entry function main must return void, i32, or Result<void, E>", declaration.Span)
		return
	}
	errorType := arguments[1]
	if errorType == "str" {
		c.result.EntryErrorType = errorType
		return
	}
	method, hasMethod := c.methods[errorType+".display"]
	if !hasMethod || method.Declaration == nil || len(method.TypeParameters) != 0 || len(method.Parameters) != 1 || method.Parameters[0].Name != "ref "+errorType || method.Result.Name != "str" {
		c.error("VX-T096", "entry error type '"+errorType+"' must provide display(self: ref "+errorType+") -> str", declaration.Span)
		return
	}
	targetModule := ""
	if structure := c.structs[errorType]; structure != nil {
		targetModule = structure.ModulePath
	} else if enumeration := c.enums[errorType]; enumeration != nil {
		targetModule = enumeration.ModulePath
	}
	if targetModule != "" && declaration.ModulePath != targetModule && !method.Declaration.Public {
		c.error("VX-T096", "entry error display method must be public when its type is imported", declaration.Span)
		return
	}
	c.result.EntryErrorType = errorType
	c.result.EntryErrorDisplay = MethodSymbol(errorType, "display")
}

func (c *checker) warnUnusedIOImports() {
	if !c.warnUnusedLocals {
		return
	}
	for file, imports := range c.ioImports {
		for alias, imp := range imports {
			if !c.ioUsed[file][alias] {
				c.warning("VX-T093", "unused import '"+alias+"'", imp.Span)
			}
		}
	}
}

func (c *checker) prepareTypeAliases() {
	aliases := make(map[string]*parser.TypeAlias)
	for _, decl := range c.program.Declarations {
		alias, ok := decl.(*parser.TypeAlias)
		if !ok {
			continue
		}
		if previous := aliases[alias.Name]; previous != nil {
			c.error("VX-T001", "duplicate type alias '"+alias.Name+"'", alias.Span)
			continue
		}
		aliases[alias.Name] = alias
	}
	for name, alias := range aliases {
		for _, decl := range c.program.Declarations {
			if decl == alias {
				continue
			}
			switch other := decl.(type) {
			case *parser.Function:
				if other.Name == name {
					c.error("VX-T001", "duplicate top-level name '"+name+"'", alias.Span)
				}
			case *parser.Constant:
				if other.Name == name {
					c.error("VX-T001", "duplicate top-level name '"+name+"'", alias.Span)
				}
			case *parser.StructDecl:
				if other.Name == name {
					c.error("VX-T001", "duplicate top-level name '"+name+"'", alias.Span)
				}
			case *parser.EnumDecl:
				if other.Name == name {
					c.error("VX-T001", "duplicate top-level name '"+name+"'", alias.Span)
				}
			case *parser.InterfaceDecl:
				if other.Name == name {
					c.error("VX-T001", "duplicate top-level name '"+name+"'", alias.Span)
				}
			}
		}
	}
	resolved := make(map[string]string)
	state := make(map[string]uint8)
	var activeTypeParameters map[string]bool
	activeTypeFile := ""
	var resolveAlias func(string) string
	var resolveType func(string) (string, bool)
	resolveAlias = func(name string) string {
		if state[name] == 2 {
			return resolved[name]
		}
		alias := aliases[name]
		if alias == nil {
			return ""
		}
		if state[name] == 1 {
			c.error("VX-T049", "cyclic type alias involving '"+name+"'", alias.Span)
			return "<error>"
		}
		state[name] = 1
		previousTypeFile := activeTypeFile
		previousCurrentSourceFile := c.currentSourceFile
		activeTypeFile = alias.Span.File
		c.currentSourceFile = alias.Span.File
		canonical, ok := resolveType(alias.Target)
		activeTypeFile = previousTypeFile
		c.currentSourceFile = previousCurrentSourceFile
		if !ok && canonical != "<error>" {
			c.error("VX-T003", "unknown or unsupported type alias target '"+alias.Target+"'", alias.Span)
			canonical = "<error>"
		}
		resolved[name] = canonical
		state[name] = 2
		return canonical
	}
	resolveType = func(name string) (string, bool) {
		if activeTypeParameters[name] {
			return name, true
		}
		if name == "time.Duration" {
			return name, len(c.timeAliases[activeTypeFile]) != 0
		}
		if moduleAlias, member, found := strings.Cut(name, "."); found && member == "Duration" {
			if c.timeAliases[activeTypeFile][moduleAlias] {
				return "time.Duration", true
			}
			return name, false
		}
		if name == "byte" {
			return "u8", true
		}
		if strings.HasPrefix(name, "ref mut ") {
			inner, ok := resolveType(strings.TrimPrefix(name, "ref mut "))
			return "ref mut " + inner, ok
		}
		if strings.HasPrefix(name, "ref ") {
			inner, ok := resolveType(strings.TrimPrefix(name, "ref "))
			return "ref " + inner, ok
		}
		if strings.HasPrefix(name, "[]mut ") {
			inner, ok := resolveType(strings.TrimPrefix(name, "[]mut "))
			return "[]mut " + inner, ok
		}
		if strings.HasPrefix(name, "[]") {
			inner, ok := resolveType(name[2:])
			return "[]" + inner, ok
		}
		if length, element, ok := arrayTypeParts(name); ok {
			inner, valid := resolveType(element)
			return "[" + strconv.Itoa(length) + "]" + inner, valid
		}
		if parts, ok := tupleTypeParts(name); ok {
			for i := range parts {
				resolved, valid := resolveType(parts[i])
				if !valid {
					return name, false
				}
				parts[i] = resolved
			}
			return formatTupleType(parts), true
		}
		if parameters, result, ok := FunctionTypeParts(name); ok {
			for index := range parameters {
				resolved, valid := resolveType(parameters[index])
				if !valid {
					return name, false
				}
				parameters[index] = resolved
			}
			resolvedResult, valid := resolveType(result)
			if !valid {
				return name, false
			}
			return "fn(" + strings.Join(parameters, ", ") + ")->" + resolvedResult, true
		}
		if base, arguments, generic := genericTypeParts(name); generic {
			var typeParameters []string
			if declaration := c.enums[base]; declaration != nil {
				typeParameters = declaration.TypeParameters
			}
			if declaration := c.structs[base]; declaration != nil {
				typeParameters = declaration.TypeParameters
			}
			if len(typeParameters) == 0 || len(typeParameters) != len(arguments) {
				return name, false
			}
			resolvedArguments := make([]string, len(arguments))
			for i, argument := range arguments {
				resolved, valid := resolveType(argument)
				if !valid {
					return name, false
				}
				resolvedArguments[i] = resolved
			}
			canonical := base + "<" + strings.Join(resolvedArguments, ", ") + ">"
			abstract := false
			for _, argument := range resolvedArguments {
				abstract = abstract || typeContainsParameters(argument, activeTypeParameters)
			}
			if !abstract && c.structs[base] != nil && !c.instantiateGenericStruct(canonical) {
				return name, false
			}
			if !abstract && c.enums[base] != nil && !c.instantiateGenericEnum(canonical) {
				return name, false
			}
			return canonical, true
		}
		if aliases[name] != nil {
			canonical := resolveAlias(name)
			return canonical, canonical != "<error>"
		}
		if c.structs[name] != nil {
			return name, true
		}
		if c.enums[name] != nil {
			return name, true
		}
		if c.interfaces[name] != nil {
			return name, true
		}
		return name, c.validType(name)
	}
	for name := range aliases {
		resolveAlias(name)
	}
	for name, alias := range aliases {
		alias.Target = resolved[name]
	}
	for _, decl := range c.program.Declarations {
		activeTypeFile = decl.SourceSpan().File
		previousCurrentSourceFile := c.currentSourceFile
		c.currentSourceFile = activeTypeFile
		switch node := decl.(type) {
		case *parser.ImplDecl:
			node.Target, _ = resolveType(node.Target)
			for _, method := range node.Methods {
				previous := activeTypeParameters
				activeTypeParameters = make(map[string]bool, len(method.TypeParameters))
				for _, parameter := range method.TypeParameters {
					if activeTypeParameters[parameter] {
						c.error("VX-T002", "duplicate method type parameter '"+parameter+"'", method.Span)
					}
					activeTypeParameters[parameter] = true
				}
				for _, parameter := range method.TypeParameters {
					bounds := method.TypeParameterBounds[parameter]
					seenBounds := make(map[string]bool, len(bounds))
					for index, bound := range bounds {
						resolved, valid := resolveType(bound)
						if !valid || c.interfaces[resolved] == nil {
							c.error("VX-T095", "generic bound '"+bound+"' for type parameter '"+parameter+"' must name a declared interface", method.Span)
							continue
						}
						if seenBounds[resolved] {
							c.error("VX-T095", "duplicate interface bound '"+resolved+"' for type parameter '"+parameter+"'", method.Span)
						}
						seenBounds[resolved] = true
						bounds[index] = resolved
					}
				}
				for i := range method.Parameters {
					if i == 0 && method.Parameters[i].Name == "self" && method.Parameters[i].Type == "" {
						method.Parameters[i].Type = node.Target
						continue
					}
					method.Parameters[i].Type, _ = resolveType(method.Parameters[i].Type)
				}
				if method.Result != "" {
					method.Result, _ = resolveType(method.Result)
				}
				c.rewriteBlockTypes(method.Body, resolveType)
				activeTypeParameters = previous
			}
		case *parser.Function:
			previous := activeTypeParameters
			activeTypeParameters = make(map[string]bool, len(node.TypeParameters))
			for _, parameter := range node.TypeParameters {
				if activeTypeParameters[parameter] {
					c.error("VX-T002", "duplicate function type parameter '"+parameter+"'", node.Span)
				}
				activeTypeParameters[parameter] = true
			}
			for _, parameter := range node.TypeParameters {
				bounds := node.TypeParameterBounds[parameter]
				seenBounds := make(map[string]bool, len(bounds))
				for index, bound := range bounds {
					resolved, valid := resolveType(bound)
					if !valid || c.interfaces[resolved] == nil {
						c.error("VX-T095", "generic bound '"+bound+"' for type parameter '"+parameter+"' must name a declared interface", node.Span)
						continue
					}
					if seenBounds[resolved] {
						c.error("VX-T095", "duplicate interface bound '"+resolved+"' for type parameter '"+parameter+"'", node.Span)
					}
					seenBounds[resolved] = true
					bounds[index] = resolved
				}
			}
			for i := range node.Parameters {
				if node.Parameters[i].Name == "self" && node.Parameters[i].Type == "" {
					c.error("VX-T086", "bare 'self' is only valid as the first parameter of an impl method", node.Parameters[i].Span)
					node.Parameters[i].Type = "<error>"
					continue
				}
				node.Parameters[i].Type, _ = resolveType(node.Parameters[i].Type)
			}
			if node.Result != "" {
				node.Result, _ = resolveType(node.Result)
			}
			c.rewriteBlockTypes(node.Body, resolveType)
			activeTypeParameters = previous
		case *parser.Constant:
			if node.Type != "" {
				node.Type, _ = resolveType(node.Type)
			}
		case *parser.StructDecl:
			previous := activeTypeParameters
			activeTypeParameters = make(map[string]bool, len(node.TypeParameters))
			for _, parameter := range node.TypeParameters {
				if activeTypeParameters[parameter] {
					c.error("VX-T002", "duplicate struct type parameter '"+parameter+"'", node.Span)
				}
				activeTypeParameters[parameter] = true
			}
			for i := range node.Fields {
				resolved, ok := resolveType(node.Fields[i].Type)
				node.Fields[i].Type = resolved
				if containsNeverStorageType(resolved) {
					c.error("VX-T003", "never cannot be stored in a field", node.Fields[i].Span)
				} else if !ok {
					c.error("VX-T003", "unknown or unsupported field type '"+node.Fields[i].Type+"'", node.Fields[i].Span)
				}
			}
			activeTypeParameters = previous
		case *parser.EnumDecl:
			previous := activeTypeParameters
			activeTypeParameters = make(map[string]bool, len(node.TypeParameters))
			for _, parameter := range node.TypeParameters {
				activeTypeParameters[parameter] = true
			}
			for variantIndex := range node.Variants {
				for fieldIndex := range node.Variants[variantIndex].Fields {
					field := &node.Variants[variantIndex].Fields[fieldIndex]
					resolved, ok := resolveType(field.Type)
					field.Type = resolved
					if !ok {
						c.error("VX-T003", "unknown or unsupported enum payload type '"+field.Type+"'", field.Span)
					}
				}
			}
			activeTypeParameters = previous
		}
		c.currentSourceFile = previousCurrentSourceFile
	}
	filtered := c.program.Declarations[:0]
	for _, decl := range c.program.Declarations {
		if _, isAlias := decl.(*parser.TypeAlias); !isAlias {
			filtered = append(filtered, decl)
		}
	}
	c.program.Declarations = filtered
}

func (c *checker) checkEnumFields() {
	names := make([]string, 0, len(c.enums))
	for name := range c.enums {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		enum := c.enums[name]
		if len(enum.TypeParameters) != 0 || strings.Contains(name, "<") {
			continue
		}
		for _, variant := range enum.Variants {
			seen := make(map[string]bool)
			for _, field := range variant.Fields {
				if field.Name != "" {
					if seen[field.Name] {
						c.error("VX-T068", "duplicate payload field '"+field.Name+"' in enum variant '"+variant.Name+"'", field.Span)
					}
					seen[field.Name] = true
				}
				if field.Type == "void" {
					c.error("VX-T003", "enum payload fields cannot have type void; use a unit variant", field.Span)
					continue
				}
				if containsNeverStorageType(field.Type) {
					c.error("VX-T003", "never cannot be stored in an enum payload", field.Span)
				} else if !c.validTypeInFile(field.Type, field.Span.File) {
					c.error("VX-T003", "unknown or unsupported enum payload type '"+field.Type+"'", field.Span)
				}
			}
		}
	}
}

func (c *checker) rewriteBlockTypes(block *parser.BlockStmt, resolve func(string) (string, bool)) {
	if block == nil {
		return
	}
	for _, stmt := range block.Statements {
		switch node := stmt.(type) {
		case *parser.BlockStmt:
			c.rewriteBlockTypes(node, resolve)
		case *parser.LetStmt:
			if node.Type != "" {
				node.Type, _ = resolve(node.Type)
			}
			c.rewriteExprTypes(node.Value, resolve)
		case *parser.ReturnStmt:
			c.rewriteExprTypes(node.Value, resolve)
		case *parser.ExprStmt:
			c.rewriteExprTypes(node.Value, resolve)
		case *parser.DeferStmt:
			c.rewriteExprTypes(node.Call, resolve)
		case *parser.AssignStmt:
			c.rewriteExprTypes(node.Target, resolve)
			c.rewriteExprTypes(node.Value, resolve)
		case *parser.IfStmt:
			c.rewriteIfTypes(node, resolve)
		case *parser.WhileStmt:
			c.rewriteExprTypes(node.Condition, resolve)
			c.rewriteBlockTypes(node.Body, resolve)
		case *parser.LoopStmt:
			c.rewriteBlockTypes(node.Body, resolve)
		case *parser.ForRangeStmt:
			c.rewriteExprTypes(node.Start, resolve)
			c.rewriteExprTypes(node.End, resolve)
			c.rewriteBlockTypes(node.Body, resolve)
		case *parser.MatchStmt:
			c.rewriteExprTypes(node.Value, resolve)
			for _, arm := range node.Arms {
				c.rewriteExprTypes(arm.Pattern, resolve)
				c.rewriteBlockTypes(arm.Body, resolve)
			}
		}
	}
}

func (c *checker) rewriteIfTypes(node *parser.IfStmt, resolve func(string) (string, bool)) {
	c.rewriteExprTypes(node.Condition, resolve)
	c.rewriteBlockTypes(node.Then, resolve)
	switch alternative := node.Else.(type) {
	case *parser.BlockStmt:
		c.rewriteBlockTypes(alternative, resolve)
	case *parser.IfStmt:
		c.rewriteIfTypes(alternative, resolve)
	}
}

func (c *checker) rewriteExprTypes(expr parser.Expr, resolve func(string) (string, bool)) {
	switch node := expr.(type) {
	case *parser.RangePattern:
		c.rewriteExprTypes(node.Start, resolve)
		c.rewriteExprTypes(node.End, resolve)
	case *parser.ClosureExpr:
		for index := range node.Parameters {
			if node.Parameters[index].Type != "" {
				node.Parameters[index].Type, _ = resolve(node.Parameters[index].Type)
			}
		}
		if node.Result != "" {
			node.Result, _ = resolve(node.Result)
		}
		c.rewriteBlockTypes(node.Body, resolve)
	case *parser.ArrayExpr:
		for _, element := range node.Elements {
			c.rewriteExprTypes(element, resolve)
		}
	case *parser.TupleExpr:
		for _, element := range node.Elements {
			c.rewriteExprTypes(element, resolve)
		}
	case *parser.StructLiteralExpr:
		exprType, _ := resolve(node.Type)
		node.Type = exprType
		for _, field := range node.Fields {
			c.rewriteExprTypes(field.Value, resolve)
		}
	case *parser.UnaryExpr:
		c.rewriteExprTypes(node.Operand, resolve)
	case *parser.BinaryExpr:
		c.rewriteExprTypes(node.Left, resolve)
		c.rewriteExprTypes(node.Right, resolve)
	case *parser.CallExpr:
		c.rewriteExprTypes(node.Callee, resolve)
		for i := range node.TypeArguments {
			node.TypeArguments[i], _ = resolve(node.TypeArguments[i])
		}
		for _, arg := range node.Arguments {
			c.rewriteExprTypes(arg, resolve)
		}
	case *parser.FieldExpr:
		c.rewriteExprTypes(node.Object, resolve)
	case *parser.IndexExpr:
		c.rewriteExprTypes(node.Object, resolve)
		c.rewriteExprTypes(node.Index, resolve)
	case *parser.SliceExpr:
		c.rewriteExprTypes(node.Object, resolve)
		c.rewriteExprTypes(node.Start, resolve)
		c.rewriteExprTypes(node.End, resolve)
	case *parser.PropagateExpr:
		c.rewriteExprTypes(node.Value, resolve)
	case *parser.CastExpr:
		c.rewriteExprTypes(node.Value, resolve)
		node.Type, _ = resolve(node.Type)
	}
}

func (c *checker) validType(name string) bool {
	if name == "time.Duration" {
		file := c.currentSourceFile
		if c.current != nil && c.current.Declaration != nil {
			file = c.current.Declaration.Span.File
		}
		return len(c.timeAliases[file]) != 0
	}
	if c.current != nil {
		for _, parameter := range c.current.TypeParameters {
			if name == parameter {
				return true
			}
		}
	}
	if parameters, result, ok := FunctionTypeParts(name); ok {
		for _, parameter := range parameters {
			if !c.validType(parameter) {
				return false
			}
		}
		return c.validType(result)
	}
	if structure := c.structs[name]; structure != nil {
		return len(structure.TypeParameters) == 0
	}
	if c.interfaces[name] != nil {
		return true
	}
	if enum := c.enums[name]; enum != nil {
		return len(enum.TypeParameters) == 0
	}
	if base, arguments, generic := genericTypeParts(name); generic {
		if c.current != nil {
			parameters := make(map[string]bool, len(c.current.TypeParameters))
			for _, parameter := range c.current.TypeParameters {
				parameters[parameter] = true
			}
			knownArity := false
			if structure := c.structs[base]; structure != nil {
				knownArity = len(structure.TypeParameters) == len(arguments)
			}
			if enumeration := c.enums[base]; enumeration != nil {
				knownArity = len(enumeration.TypeParameters) == len(arguments)
			}
			if knownArity && typeContainsParameters(strings.Join(arguments, ","), parameters) {
				return true
			}
		}
		if c.structs[base] != nil {
			return c.instantiateGenericStruct(name)
		}
		return c.instantiateGenericEnum(name)
	}
	if strings.HasPrefix(name, "ref mut ") {
		return c.validType(strings.TrimPrefix(name, "ref mut "))
	}
	if strings.HasPrefix(name, "ref ") {
		return c.validType(strings.TrimPrefix(name, "ref "))
	}
	if strings.HasPrefix(name, "[]mut ") {
		return c.validType(strings.TrimPrefix(name, "[]mut "))
	}
	if strings.HasPrefix(name, "[]") {
		return c.validType(name[2:])
	}
	if _, element, ok := arrayTypeParts(name); ok {
		return c.validType(element)
	}
	if parts, ok := tupleTypeParts(name); ok {
		for _, part := range parts {
			if !c.validType(part) {
				return false
			}
		}
		return true
	}
	return validType(name)
}

func (c *checker) validTypeInFile(name, file string) bool {
	previous := c.currentSourceFile
	c.currentSourceFile = file
	valid := c.validType(name)
	c.currentSourceFile = previous
	return valid
}

// Self is only meaningful inside an interface method signature. Keep its
// acceptance local to this validator so ordinary source code cannot name it.
func (c *checker) validInterfaceMethodType(name string) bool {
	if name == "Self" {
		return true
	}
	for _, prefix := range []string{"ref mut ", "ref ", "[]mut ", "[]"} {
		if strings.HasPrefix(name, prefix) {
			return c.validInterfaceMethodType(strings.TrimPrefix(name, prefix))
		}
	}
	if _, element, ok := arrayTypeParts(name); ok {
		return c.validInterfaceMethodType(element)
	}
	if parts, ok := tupleTypeParts(name); ok {
		for _, part := range parts {
			if !c.validInterfaceMethodType(part) {
				return false
			}
		}
		return true
	}
	return c.validType(name)
}

func sliceTypeParts(name string) (element string, mutable bool, ok bool) {
	if strings.HasPrefix(name, "[]mut ") {
		element = strings.TrimPrefix(name, "[]mut ")
		return element, true, element != ""
	}
	if strings.HasPrefix(name, "[]") {
		element = strings.TrimPrefix(name, "[]")
		return element, false, element != ""
	}
	return "", false, false
}

func (c *checker) requireExplicitSliceView(want, got Type, argument parser.Expr) bool {
	if _, _, isSlice := sliceTypeParts(want.Name); !isSlice {
		return false
	}
	if _, _, isArray := arrayTypeParts(got.Name); !isArray {
		return false
	}
	c.error("VX-T027", "fixed arrays are not implicitly converted to slices; add an explicit range view (for example, 'values[..]')", argument.SourceSpan())
	return true
}

func (c *checker) checkStructCycles() {
	state := make(map[string]uint8, len(c.structs))
	var stack []string
	var visit func(*parser.StructDecl)
	visit = func(structure *parser.StructDecl) {
		state[structure.Name] = 1
		stack = append(stack, structure.Name)
		for _, field := range structure.Fields {
			target, ok := c.byValueStruct(field.Type)
			if !ok {
				continue
			}
			if state[target] == 1 {
				start := 0
				for i, item := range stack {
					if item == target {
						start = i
						break
					}
				}
				cycle := append(append([]string(nil), stack[start:]...), target)
				c.error("VX-T051", "recursive by-value struct layout: "+strings.Join(cycle, " -> "), field.Span)
				continue
			}
			if state[target] == 0 {
				visit(c.structs[target])
			}
		}
		stack = stack[:len(stack)-1]
		state[structure.Name] = 2
	}
	names := make([]string, 0, len(c.structs))
	for name := range c.structs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if state[name] == 0 {
			visit(c.structs[name])
		}
	}
}

func (c *checker) byValueStruct(typ string) (string, bool) {
	if strings.HasPrefix(typ, "ref ") || strings.HasPrefix(typ, "[]") {
		return "", false
	}
	if _, element, ok := arrayTypeParts(typ); ok {
		return c.byValueStruct(element)
	}
	if c.structs[typ] != nil {
		return typ, true
	}
	return "", false
}

func (c *checker) checkEnumCycles() {
	type layoutField struct {
		typ  string
		span source.Span
	}
	fieldsFor := func(name string) []layoutField {
		var fields []layoutField
		if structure := c.structs[name]; structure != nil {
			for _, field := range structure.Fields {
				fields = append(fields, layoutField{typ: field.Type, span: field.Span})
			}
		} else if enum := c.enums[name]; enum != nil {
			for _, variant := range enum.Variants {
				for _, field := range variant.Fields {
					fields = append(fields, layoutField{typ: field.Type, span: field.Span})
				}
			}
		}
		return fields
	}
	var byValueType func(string, map[string]bool) string
	byValueType = func(typ string, aliases map[string]bool) string {
		if strings.HasPrefix(typ, "ref ") || strings.HasPrefix(typ, "ref mut ") || strings.HasPrefix(typ, "[]") {
			return ""
		}
		if _, element, ok := arrayTypeParts(typ); ok {
			return byValueType(element, aliases)
		}
		if c.structs[typ] != nil || c.enums[typ] != nil {
			return typ
		}
		if aliases[typ] {
			return ""
		}
		aliases[typ] = true
		defer delete(aliases, typ)
		for _, decl := range c.program.Declarations {
			if alias, ok := decl.(*parser.TypeAlias); ok && alias.Name == typ {
				return byValueType(alias.Target, aliases)
			}
		}
		return ""
	}
	state := make(map[string]uint8, len(c.enums)+len(c.structs))
	var stack []string
	var visit func(string)
	visit = func(name string) {
		state[name] = 1
		stack = append(stack, name)
		for _, field := range fieldsFor(name) {
			target := byValueType(field.typ, make(map[string]bool))
			if target == "" {
				continue
			}
			if state[target] == 1 {
				start := 0
				for index, item := range stack {
					if item == target {
						start = index
						break
					}
				}
				hasEnum := c.enums[target] != nil
				for _, item := range stack[start:] {
					hasEnum = hasEnum || c.enums[item] != nil
				}
				if hasEnum {
					cycle := append(append([]string(nil), stack[start:]...), target)
					c.error("VX-T067", "recursive by-value enum payload layout: "+strings.Join(cycle, " -> "), field.span)
				}
				continue
			}
			if state[target] == 0 {
				visit(target)
			}
		}
		stack = stack[:len(stack)-1]
		state[name] = 2
	}
	names := make([]string, 0, len(c.enums))
	for name := range c.enums {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if len(c.enums[name].TypeParameters) != 0 {
			continue
		}
		if state[name] == 0 {
			visit(name)
		}
	}
}

// resolveConstant uses a depth-first walk so declarations may refer to constants
// written later in the file while cycles still get a focused diagnostic.
func (c *checker) resolveConstant(name string) bool {
	if c.constantState[name] == 2 {
		return c.result.Constants[name] != nil
	}
	constant := c.constantDecls[name]
	if constant == nil {
		return false
	}
	previousFile := c.currentSourceFile
	c.currentSourceFile = constant.Span.File
	defer func() { c.currentSourceFile = previousFile }()
	if c.constantState[name] == 1 {
		c.error("VX-T042", "cyclic constant dependency involving '"+name+"'", constant.Span)
		return false
	}
	c.constantState[name] = 1
	if tooLarge, span := constantExpressionExceedsBudget(constant.Value); tooLarge {
		c.error("VX-T098", "constant expression exceeds compiler resource limits (depth 256, 100000 syntax nodes, or 1048576 integer bits)", span)
		c.constantState[name] = 2
		return false
	}
	var visit func(parser.Expr) bool
	visit = func(expr parser.Expr) bool {
		switch n := expr.(type) {
		case *parser.NameExpr:
			if c.constantDecls[n.Name] == nil {
				return true
			}
			return c.resolveConstant(n.Name)
		case *parser.UnaryExpr:
			return visit(n.Operand)
		case *parser.BinaryExpr:
			leftOK := visit(n.Left)
			rightOK := visit(n.Right)
			return leftOK && rightOK
		default:
			return true
		}
	}
	if !visit(constant.Value) {
		c.constantState[name] = 2
		return false
	}
	if !c.constantValueSyntax(constant.Value) {
		if c.hasUnresolvedConstant(constant.Value) {
			c.error("VX-T042", "constant dependency could not be resolved", constant.Value.SourceSpan())
		} else if name, ok := unknownConstantName(constant.Value, c.constantDecls); ok {
			c.error("VX-T008", "unknown name '"+name.Name+"'", name.Span)
		} else {
			c.error("VX-T040", "constant initializer must use integer literals and arithmetic operators in this compiler stage", constant.Value.SourceSpan())
		}
		c.constantState[name] = 2
		return false
	}
	typ := Type{Name: constant.Type}
	if constant.Type != "" && (!c.validType(constant.Type) || containsNeverStorageType(constant.Type)) {
		c.error("VX-T003", "unknown or unsupported constant type '"+constant.Type+"'", constant.Span)
	}
	actual := c.expression(constant.Value, typ)
	if typ.Name == "" {
		typ = actual
	} else {
		c.requireCompatible(typ, actual, constant.Value)
	}
	if isInteger(typ) {
		value, ok, divZero, tooLarge := evaluateIntegerConstantBounded(c.resolveConstantReferences(constant.Value))
		if divZero {
			c.error("VX-T041", "division by zero in constant expression", constant.Value.SourceSpan())
		} else if tooLarge {
			c.error("VX-T098", "constant integer exceeds the compiler's 1048576-bit resource limit", constant.Value.SourceSpan())
		} else if ok {
			if !integerValueFits(value, typ.Name) {
				c.error("VX-T024", "constant expression overflows "+typ.Name, constant.Value.SourceSpan())
			} else {
				folded := &parser.LiteralExpr{Kind: lexer.Integer, Text: value.String(), Span: constant.Value.SourceSpan()}
				constant.Value = folded
				c.result.ExprTypes[folded] = typ
			}
		}
	}
	c.root.names[name] = &local{typ: typ, initialized: true}
	c.result.Constants[name] = constant
	c.constantState[name] = 2
	return true
}

func (c *checker) prepareImplMethods() {
	for _, declaration := range c.program.Declarations {
		impl, ok := declaration.(*parser.ImplDecl)
		if !ok {
			continue
		}
		if !c.validType(impl.Target) || c.structs[impl.Target] == nil && c.enums[impl.Target] == nil {
			c.error("VX-T084", "impl target must be a declared nominal type", impl.Span)
			continue
		}
		targetModule := ""
		if structure := c.structs[impl.Target]; structure != nil {
			targetModule = structure.ModulePath
		} else if enumeration := c.enums[impl.Target]; enumeration != nil {
			targetModule = enumeration.ModulePath
		}
		if targetModule != "" && impl.ModulePath != targetModule {
			c.error("VX-T087", "inherent methods can only be added in the type's defining module", impl.Span)
			continue
		}
		for _, method := range impl.Methods {
			key := impl.Target + "." + method.Name
			if _, exists := c.methods[key]; exists {
				c.error("VX-T082", "duplicate method '"+method.Name+"' for type '"+impl.Target+"'", method.Span)
				continue
			}
			if len(method.Parameters) == 0 || method.Parameters[0].Name != "self" {
				c.error("VX-T086", "inherent method must declare 'self' as its first parameter", method.Span)
				continue
			}
			receiverType := method.Parameters[0].Type
			if receiverType != impl.Target && receiverType != "ref "+impl.Target && receiverType != "ref mut "+impl.Target {
				c.error("VX-T086", "method receiver must be the impl target, ref target, or ref mut target", method.Parameters[0].Span)
				continue
			}
			functionType := FunctionType{Declaration: method, TypeParameters: append([]string(nil), method.TypeParameters...), TypeParameterBounds: cloneTypeParameterBounds(method.TypeParameterBounds), SpecializationPrefix: MethodSymbol(impl.Target, method.Name), Result: Type{Name: "void"}}
			if method.Result != "" {
				functionType.Result = Type{Name: method.Result}
			}
			previous := c.current
			c.current = &functionType
			for _, parameter := range method.Parameters {
				functionType.Parameters = append(functionType.Parameters, Type{Name: parameter.Type})
				if containsNeverStorageType(parameter.Type) {
					c.error("VX-T003", "never cannot be passed as a method argument", parameter.Span)
				} else if !c.validType(parameter.Type) {
					c.error("VX-T003", "unknown or unsupported method parameter type '"+parameter.Type+"'", parameter.Span)
				}
			}
			if !c.validType(functionType.Result.Name) || functionType.Result.Name != "never" && containsNeverStorageType(functionType.Result.Name) {
				c.error("VX-T003", "unknown or unsupported method result type '"+functionType.Result.Name+"'", method.Span)
			}
			c.current = previous
			c.methods[key] = functionType
			c.methodFunctions[method] = functionType
		}
	}
}

func unknownConstantName(expr parser.Expr, declarations map[string]*parser.Constant) (*parser.NameExpr, bool) {
	switch n := expr.(type) {
	case *parser.NameExpr:
		_, exists := declarations[n.Name]
		return n, !exists
	case *parser.UnaryExpr:
		return unknownConstantName(n.Operand, declarations)
	case *parser.BinaryExpr:
		if name, ok := unknownConstantName(n.Left, declarations); ok {
			return name, true
		}
		return unknownConstantName(n.Right, declarations)
	default:
		return nil, false
	}
}

func (c *checker) function(fn *parser.Function) {
	ft, ok := c.functions[fn.Name]
	if !ok || ft.Declaration != fn {
		ft, ok = c.methodFunctions[fn]
		if !ok {
			return
		}
	}
	previous := c.current
	previousModule := c.currentModule
	previousSourceFile := c.currentSourceFile
	previousUnusedLocals := c.unusedLocals
	c.unusedLocals = nil
	c.current = &ft
	c.currentModule = fn.ModulePath
	c.currentSourceFile = fn.Span.File
	abstractParameters := abstractTypeParameterSet(fn.TypeParameters)
	oldRoot := c.root
	c.root = newScope(nil)
	for i, param := range fn.Parameters {
		if _, exists := c.root.names[param.Name]; exists {
			c.error("VX-T002", "duplicate parameter '"+param.Name+"'", param.Span)
			continue
		}
		if containsNeverStorageType(param.Type) {
			c.error("VX-T003", "never cannot be passed as a function argument", param.Span)
		} else if !c.validType(param.Type) {
			c.error("VX-T003", "unknown or unsupported type '"+param.Type+"'", param.Span)
		}
		item := c.bindLocal(param.Name, ft.Parameters[i], true, param.Span)
		item.mutable = param.Name == "self" && strings.HasPrefix(param.Type, "ref mut ")
	}
	for name, constant := range c.result.Constants {
		if _, shadowed := c.root.names[name]; !shadowed {
			typ := c.result.ExprTypes[constant.Value]
			c.root.names[name] = &local{typ: typ, initialized: true, constant: true}
		}
	}
	if !c.validType(ft.Result.Name) {
		c.error("VX-T003", "unknown or unsupported return type '"+ft.Result.Name+"'", fn.Span)
	}
	if fn.Body == nil {
		c.root = oldRoot
		c.current = previous
		c.currentModule = previousModule
		c.currentSourceFile = previousSourceFile
		c.unusedLocals = previousUnusedLocals
		return
	}
	returns := c.block(fn.Body, false) != flowFallthrough
	if c.warnUnusedLocals && !c.lintedFunctions[fn] {
		c.lintedFunctions[fn] = true
		for _, item := range c.unusedLocals {
			if !item.used && item.name != "_" {
				c.warning("VX-T092", "unused local '"+item.name+"'", item.span)
			}
		}
	}
	if ft.Result.Name != "void" && !returns {
		c.error("VX-T004", "not all paths in function '"+fn.Name+"' return a value", fn.Body.Span)
	}
	if len(abstractParameters) != 0 {
		c.discardAbstractGenericInstances(abstractParameters)
	}
	c.root = oldRoot
	c.current = previous
	c.currentModule = previousModule
	c.currentSourceFile = previousSourceFile
	c.unusedLocals = previousUnusedLocals
}

func (c *checker) constantValueSyntax(expr parser.Expr) bool {
	if _, ok := expr.(*parser.LiteralExpr); ok {
		return true
	}
	if name, ok := expr.(*parser.NameExpr); ok {
		return c.result.Constants[name.Name] != nil
	}
	if unary, ok := expr.(*parser.UnaryExpr); ok && unary.Operator == lexer.Minus {
		return c.constantValueSyntax(unary.Operand)
	}
	if binary, ok := expr.(*parser.BinaryExpr); ok {
		switch binary.Operator {
		case lexer.Plus, lexer.Minus, lexer.Star, lexer.Slash, lexer.Percent:
			return c.integerConstantSyntax(binary.Left) && c.integerConstantSyntax(binary.Right)
		}
	}
	return false
}

func (c *checker) integerConstantSyntax(expr parser.Expr) bool {
	switch n := expr.(type) {
	case *parser.LiteralExpr:
		return n.Kind == lexer.Integer
	case *parser.NameExpr:
		constant := c.result.Constants[n.Name]
		if constant == nil {
			return false
		}
		literal, ok := constant.Value.(*parser.LiteralExpr)
		return ok && literal.Kind == lexer.Integer
	case *parser.UnaryExpr:
		return n.Operator == lexer.Minus && c.integerConstantSyntax(n.Operand)
	case *parser.BinaryExpr:
		switch n.Operator {
		case lexer.Plus, lexer.Minus, lexer.Star, lexer.Slash, lexer.Percent:
			return c.integerConstantSyntax(n.Left) && c.integerConstantSyntax(n.Right)
		}
	}
	return false
}

func (c *checker) hasUnresolvedConstant(expr parser.Expr) bool {
	switch n := expr.(type) {
	case *parser.NameExpr:
		return c.allConstants[n.Name] && c.result.Constants[n.Name] == nil
	case *parser.UnaryExpr:
		return c.hasUnresolvedConstant(n.Operand)
	case *parser.BinaryExpr:
		return c.hasUnresolvedConstant(n.Left) || c.hasUnresolvedConstant(n.Right)
	default:
		return false
	}
}

func (c *checker) resolveConstantReferences(expr parser.Expr) parser.Expr {
	switch n := expr.(type) {
	case *parser.NameExpr:
		if constant := c.result.Constants[n.Name]; constant != nil {
			return constant.Value
		}
		return expr
	case *parser.UnaryExpr:
		copy := *n
		copy.Operand = c.resolveConstantReferences(n.Operand)
		return &copy
	case *parser.BinaryExpr:
		copy := *n
		copy.Left = c.resolveConstantReferences(n.Left)
		copy.Right = c.resolveConstantReferences(n.Right)
		return &copy
	default:
		return expr
	}
}

func evaluateIntegerConstant(expr parser.Expr) (*big.Int, bool, bool) {
	value, ok, divZero, _ := evaluateIntegerConstantBounded(expr)
	return value, ok, divZero
}

func evaluateIntegerConstantBounded(expr parser.Expr) (*big.Int, bool, bool, bool) {
	remaining := maxConstantExpressionNodes
	return evaluateIntegerConstantWithBudget(expr, 0, &remaining)
}

func evaluateIntegerConstantWithBudget(expr parser.Expr, depth int, remaining *int) (*big.Int, bool, bool, bool) {
	*remaining--
	if *remaining < 0 || depth > maxConstantExpressionDepth {
		return nil, false, false, true
	}
	switch n := expr.(type) {
	case *parser.LiteralExpr:
		if n.Kind != lexer.Integer {
			return nil, false, false, false
		}
		v, ok := integerMagnitude(n.Text)
		if ok && v.BitLen() > maxConstantIntegerBits {
			return nil, false, false, true
		}
		return v, ok, false, false
	case *parser.UnaryExpr:
		v, ok, divZero, tooLarge := evaluateIntegerConstantWithBudget(n.Operand, depth+1, remaining)
		if tooLarge {
			return nil, false, false, true
		}
		if !ok || divZero || (n.Operator != lexer.Minus && n.Operator != lexer.Plus) {
			return nil, false, divZero, false
		}
		if n.Operator == lexer.Minus {
			return new(big.Int).Neg(v), true, false, false
		}
		return v, true, false, false
	case *parser.BinaryExpr:
		a, ok, divZero, tooLarge := evaluateIntegerConstantWithBudget(n.Left, depth+1, remaining)
		if tooLarge {
			return nil, false, false, true
		}
		if !ok || divZero {
			return nil, false, divZero, false
		}
		b, ok, divZero, tooLarge := evaluateIntegerConstantWithBudget(n.Right, depth+1, remaining)
		if tooLarge {
			return nil, false, false, true
		}
		if !ok || divZero {
			return nil, false, divZero, false
		}
		r := new(big.Int)
		switch n.Operator {
		case lexer.Plus:
			r.Add(a, b)
		case lexer.Minus:
			r.Sub(a, b)
		case lexer.Star:
			r.Mul(a, b)
		case lexer.Slash:
			if b.Sign() == 0 {
				return nil, false, true, false
			}
			r.Quo(a, b)
		case lexer.Percent:
			if b.Sign() == 0 {
				return nil, false, true, false
			}
			r.Rem(a, b)
		default:
			return nil, false, false, false
		}
		if r.BitLen() > maxConstantIntegerBits {
			return nil, false, false, true
		}
		return r, true, false, false
	default:
		return nil, false, false, false
	}
}

func constantExpressionExceedsBudget(expr parser.Expr) (bool, source.Span) {
	remaining := maxConstantExpressionNodes
	var visit func(parser.Expr, int) (bool, source.Span)
	visit = func(current parser.Expr, depth int) (bool, source.Span) {
		if current == nil {
			return false, source.Span{}
		}
		remaining--
		if remaining < 0 || depth > maxConstantExpressionDepth {
			return true, current.SourceSpan()
		}
		switch node := current.(type) {
		case *parser.RangePattern:
			if tooLarge, span := visit(node.Start, depth+1); tooLarge {
				return true, span
			}
			return visit(node.End, depth+1)
		case *parser.LiteralExpr:
			if node.Kind == lexer.Integer {
				text := node.Text
				for _, suffix := range []string{"i128", "u128", "i64", "u64", "i32", "u32", "i16", "u16", "i8", "u8", "uint", "int", "byte"} {
					text = strings.TrimSuffix(text, suffix)
				}
				text = strings.ReplaceAll(text, "_", "")
				base := 10
				if len(text) > 2 && text[0] == '0' {
					switch text[1] {
					case 'b', 'B':
						base, text = 2, text[2:]
					case 'o', 'O':
						base, text = 8, text[2:]
					case 'x', 'X':
						base, text = 16, text[2:]
					}
				}
				if len(text) > maxConstantIntegerDigits(base) {
					return true, current.SourceSpan()
				}
			}
		case *parser.UnaryExpr:
			return visit(node.Operand, depth+1)
		case *parser.BinaryExpr:
			if tooLarge, span := visit(node.Left, depth+1); tooLarge {
				return true, span
			}
			return visit(node.Right, depth+1)
		}
		return false, source.Span{}
	}
	return visit(expr, 0)
}

func integerValueFits(value *big.Int, typ string) bool {
	bits := integerBits(typ)
	if strings.HasPrefix(typ, "u") || typ == "uint" || typ == "byte" {
		return value.Sign() >= 0 && value.BitLen() <= bits
	}
	limit := new(big.Int).Lsh(big.NewInt(1), uint(bits-1))
	min := new(big.Int).Neg(new(big.Int).Set(limit))
	max := new(big.Int).Sub(limit, big.NewInt(1))
	return value.Cmp(min) >= 0 && value.Cmp(max) <= 0
}

func (c *checker) block(block *parser.BlockStmt, child bool) statementFlow {
	old := c.root
	if child {
		c.root = newScope(old)
	}
	flow := flowFallthrough
	for _, stmt := range block.Statements {
		if flow != flowFallthrough {
			c.error("VX-T005", "unreachable statement", stmt.SourceSpan())
		}
		before := c.initializationState()
		next := c.statement(stmt)
		if flow != flowFallthrough {
			c.restoreInitialization(before)
		} else {
			flow = next
		}
	}
	c.root = old
	return flow
}

func (c *checker) statement(stmt parser.Stmt) statementFlow {
	switch n := stmt.(type) {
	case *parser.BlockStmt:
		return c.block(n, true)
	case *parser.LetStmt:
		pattern := n.Pattern
		if pattern == nil {
			pattern = &parser.NameExpr{Name: n.Name, Span: n.Span}
		}
		var typ Type
		initialized := n.Value != nil
		if n.Type != "" {
			typ = Type{Name: n.Type}
			if containsNeverStorageType(n.Type) {
				c.error("VX-T003", "never cannot be stored in a local binding", n.Span)
			} else if !c.validType(n.Type) {
				c.error("VX-T003", "unknown or unsupported type '"+n.Type+"'", n.Span)
			}
		}
		_, tupleBinding := pattern.(*parser.TupleExpr)
		_, structBinding := pattern.(*parser.StructLiteralExpr)
		if (tupleBinding || structBinding) && n.Value == nil {
			c.error("VX-T028", "destructuring binding requires an initializer", n.Span)
		} else if !n.Mutable && n.Value == nil {
			c.error("VX-T028", "immutable binding requires an initializer", n.Span)
		}
		if n.Value != nil {
			actual := c.expression(n.Value, typ)
			if actual.Name == "never" {
				if typ.Name == "" {
					c.error("VX-T003", "a diverging expression needs an explicit value context", n.Value.SourceSpan())
				}
				return flowReturn
			}
			if typ.Name == "" {
				typ = actual
			} else {
				c.requireCompatible(typ, actual, n.Value)
			}
		}
		if typ.Name == "" {
			typ = Type{Name: "<error>"}
		}
		switch binding := pattern.(type) {
		case *parser.NameExpr:
			if _, exists := c.root.names[binding.Name]; exists {
				c.error("VX-T006", "name '"+binding.Name+"' is already declared in this scope", n.Span)
				return flowFallthrough
			}
			item := c.bindLocal(binding.Name, typ, initialized, n.Span)
			item.mutable = n.Mutable
			c.result.ExprTypes[binding] = typ
			c.result.NameTargets[binding] = binding.Span
		case *parser.TupleExpr:
			if n.Value == nil {
				return flowFallthrough
			}
			if !c.bindTuplePattern(binding, typ, n.Mutable) {
				c.error("VX-T069", "local binding pattern must be irrefutable; use match for refutable patterns", binding.Span)
			}
			c.result.ExprTypes[binding] = typ
			setPatternBindingMutability(binding, n.Mutable, c.root)
		case *parser.StructLiteralExpr:
			if c.structs[binding.Type] == nil || !c.bindStructPattern(binding, typ) {
				c.error("VX-T069", "local binding pattern must be an irrefutable struct pattern", binding.Span)
				return flowFallthrough
			}
			if !structPatternIrrefutable(binding) {
				c.error("VX-T069", "local binding pattern must be irrefutable; use match for refutable patterns", binding.Span)
			}
			setPatternBindingMutability(binding, n.Mutable, c.root)
		default:
			c.error("VX-T069", "local binding pattern must be a name or an irrefutable tuple or struct pattern", pattern.SourceSpan())
		}
		return flowFallthrough
	case *parser.AssignStmt:
		if target, ok := n.Target.(*parser.UnaryExpr); ok && target.Operator == lexer.Star {
			reference := c.expression(target.Operand, Type{})
			if reference.Name == "never" {
				return flowReturn
			}
			var targetType Type
			if strings.HasPrefix(reference.Name, "ref mut ") {
				targetType = Type{Name: strings.TrimPrefix(reference.Name, "ref mut ")}
			} else if reference.Name != "<error>" {
				if strings.HasPrefix(reference.Name, "ref ") {
					c.error("VX-T009", "cannot assign through an immutable reference", target.Span)
				} else {
					c.error("VX-T015", "dereference assignment requires a mutable reference", target.Span)
				}
			}
			actual := c.expression(n.Value, targetType)
			if actual.Name == "never" {
				return flowReturn
			}
			c.requireCompatible(targetType, actual, n.Value)
			if n.Operator != lexer.Equal {
				c.requireCompoundType(n.Operator, targetType, n.Span)
			}
			c.result.ExprTypes[target] = targetType
			return flowFallthrough
		}
		if target, ok := n.Target.(*parser.FieldExpr); ok {
			owner := parser.Expr(target)
			fieldPath := make([]*parser.FieldExpr, 0)
			for {
				field, ok := owner.(*parser.FieldExpr)
				if !ok {
					break
				}
				fieldPath = append(fieldPath, field)
				owner = field.Object
			}
			base, named := owner.(*parser.NameExpr)
			if !named {
				c.error("VX-T007", "field assignment requires a mutable local struct value", target.Object.SourceSpan())
				c.expression(n.Value, Type{})
				return flowFallthrough
			}
			item := c.root.find(base.Name)
			if item == nil {
				c.error("VX-T008", "unknown name '"+base.Name+"'", base.Span)
				c.expression(n.Value, Type{})
				return flowFallthrough
			}
			item = c.closureLocal(base.Name, item)
			if !item.initialized {
				c.error("VX-T014", "binding '"+base.Name+"' may be uninitialized", base.Span)
			}
			baseType := item.typ.Name
			throughReference := strings.HasPrefix(baseType, "ref mut ") || strings.HasPrefix(baseType, "ref ")
			if throughReference {
				baseType = strings.TrimPrefix(strings.TrimPrefix(baseType, "ref mut "), "ref ")
			}
			if c.structs[baseType] == nil {
				c.error("VX-T016", "field assignment requires a struct value", target.Span)
				c.expression(n.Value, Type{})
				return flowFallthrough
			}
			fieldType := c.expression(target, Type{})
			if fieldType.Name == "never" {
				return flowReturn
			}
			writeCapability := ""
			if throughReference {
				writeCapability = item.typ.Name
			}
			for index := len(fieldPath) - 1; index >= 1; index-- {
				prefixType := c.result.ExprTypes[fieldPath[index]]
				if strings.HasPrefix(prefixType.Name, "ref mut ") || strings.HasPrefix(prefixType.Name, "ref ") {
					writeCapability = prefixType.Name
				}
			}
			if writeCapability != "" {
				if !strings.HasPrefix(writeCapability, "ref mut ") {
					c.error("VX-T009", "cannot mutate a field through an immutable reference", target.Span)
				}
			} else if !item.mutable {
				c.error("VX-T009", "cannot mutate a field of immutable binding '"+base.Name+"'", base.Span)
			}
			actual := c.expression(n.Value, fieldType)
			if actual.Name == "never" {
				return flowReturn
			}
			c.requireCompatible(fieldType, actual, n.Value)
			if n.Operator != lexer.Equal {
				c.requireCompoundType(n.Operator, fieldType, n.Span)
			}
			return flowFallthrough
		}
		if target, ok := n.Target.(*parser.IndexExpr); ok {
			objectType := c.expression(target.Object, Type{})
			if objectType.Name == "never" {
				return flowReturn
			}
			length, elementName, isArray := arrayTypeParts(objectType.Name)
			sliceElement, mutableSlice, isSlice := sliceTypeParts(objectType.Name)
			var item *local
			var base *parser.NameExpr
			if isArray {
				var named bool
				base, named = target.Object.(*parser.NameExpr)
				if !named {
					c.error("VX-T007", "array element assignment requires a mutable local array", target.Object.SourceSpan())
				} else {
					item = c.root.find(base.Name)
					if item == nil {
						c.error("VX-T008", "unknown name '"+base.Name+"'", base.Span)
					} else {
						item = c.closureLocal(base.Name, item)
						if !item.initialized {
							c.error("VX-T014", "binding '"+base.Name+"' may be uninitialized", base.Span)
						}
						if !item.mutable {
							c.error("VX-T009", "cannot mutate an element of immutable binding '"+base.Name+"'", base.Span)
						}
					}
				}
			}
			if !isArray && (!isSlice || !mutableSlice) {
				c.error("VX-T017", "indexed assignment requires a mutable array or mutable slice", target.Span)
				c.expression(target.Index, Type{})
				c.expression(n.Value, Type{})
				return flowFallthrough
			}
			if isSlice {
				elementName = sliceElement
			}
			indexType := c.expression(target.Index, Type{})
			if indexType.Name == "never" {
				return flowReturn
			}
			if !isInteger(indexType) && indexType.Name != "<error>" {
				c.error("VX-T045", "array index must be an integer", target.Index.SourceSpan())
			}
			if isArray {
				if value, valid, divZero := evaluateIntegerConstant(target.Index); valid && !divZero && (value.Sign() < 0 || value.Cmp(big.NewInt(int64(length))) >= 0) {
					c.error("VX-T046", "constant array index is out of bounds", target.Index.SourceSpan())
				}
			}
			elementType := Type{Name: elementName}
			actual := c.expression(n.Value, elementType)
			if actual.Name == "never" {
				return flowReturn
			}
			c.requireCompatible(elementType, actual, n.Value)
			if n.Operator != lexer.Equal {
				c.requireCompoundType(n.Operator, elementType, n.Span)
			}
			return flowFallthrough
		}
		name, ok := n.Target.(*parser.NameExpr)
		if !ok {
			c.error("VX-T007", "assignment target must be a mutable local in this language subset", n.Target.SourceSpan())
			c.expression(n.Value, Type{})
			return flowFallthrough
		}
		item := c.root.find(name.Name)
		if item == nil {
			c.error("VX-T008", "unknown name '"+name.Name+"'", name.Span)
			c.expression(n.Value, Type{})
			return flowFallthrough
		}
		item = c.closureLocal(name.Name, item)
		c.result.NameTargets[name] = item.span
		if !item.mutable {
			c.error("VX-T009", "cannot assign to immutable binding '"+name.Name+"'", name.Span)
		}
		if n.Operator != lexer.Equal && !item.initialized {
			c.error("VX-T014", "binding '"+name.Name+"' may be uninitialized", name.Span)
		}
		if n.Operator != lexer.Equal {
			item.used = true
		}
		actual := c.expression(n.Value, item.typ)
		if actual.Name == "never" {
			return flowReturn
		}
		c.requireCompatible(item.typ, actual, n.Value)
		item.initialized = true
		if n.Operator != lexer.Equal {
			c.requireCompoundType(n.Operator, item.typ, n.Span)
		}
		return flowFallthrough
	case *parser.ReturnStmt:
		if c.current == nil {
			return flowReturn
		}
		want := c.current.Result
		if n.Value == nil {
			if want.Name != "void" {
				c.error("VX-T010", "return value required", n.Span)
			}
		} else {
			got := c.expression(n.Value, want)
			if got.Name == "never" {
				// A diverging expression produces no value and therefore does not
				// complete the return, regardless of the declared result type.
			} else if want.Name == "void" {
				c.error("VX-T011", "void function cannot return a value", n.Span)
			} else {
				c.requireCompatible(want, got, n.Value)
			}
		}
		return flowReturn
	case *parser.ExprStmt:
		typ := c.expression(n.Value, Type{})
		if base, _, generic := genericTypeParts(typ.Name); generic && base == "Result" {
			c.warning("VX-T076", "discarded Result value; handle the error or use 'let _ =' to discard it explicitly", n.Value.SourceSpan())
		}
		if typ.Name == "never" {
			return flowReturn
		}
		return flowFallthrough
	case *parser.DeferStmt:
		call, isCall := n.Call.(*parser.CallExpr)
		if !isCall {
			c.error("VX-T078", "defer requires a direct function call", n.Span)
			c.expression(n.Call, Type{})
			return flowFallthrough
		}
		if _, direct := call.Callee.(*parser.NameExpr); !direct {
			c.error("VX-T078", "defer currently requires a named function or function-pointer local", call.Callee.SourceSpan())
		}
		result := c.expression(call, Type{})
		if result.Name == "never" {
			return flowReturn
		}
		if result.Name != "void" && result.Name != "<error>" {
			c.error("VX-T078", "deferred function must return void", n.Span)
		}
		return flowFallthrough
	case *parser.IfStmt:
		condition := c.expression(n.Condition, Type{Name: "bool"})
		if condition.Name == "never" {
			c.block(n.Then, true)
			if n.Else != nil {
				c.statement(n.Else)
			}
			return flowReturn
		}
		c.requireCompatible(Type{Name: "bool"}, condition, n.Condition)
		before := c.initializationState()
		thenReturns := c.block(n.Then, true)
		thenState := c.initializationState()
		c.restoreInitialization(before)
		elseReturns := flowFallthrough
		if n.Else != nil {
			elseReturns = c.statement(n.Else)
		}
		elseState := c.initializationState()
		switch {
		case thenReturns != flowFallthrough && elseReturns == flowFallthrough:
			c.restoreInitialization(elseState)
		case elseReturns != flowFallthrough && thenReturns == flowFallthrough:
			c.restoreInitialization(thenState)
		case thenReturns == flowFallthrough && elseReturns == flowFallthrough:
			for item := range before {
				item.initialized = thenState[item] && elseState[item]
			}
		}
		if n.Else != nil && thenReturns != flowFallthrough && elseReturns != flowFallthrough {
			return flowReturn
		}
		return flowFallthrough
	case *parser.WhileStmt:
		condition := c.expression(n.Condition, Type{Name: "bool"})
		if condition.Name == "never" {
			c.loops = append(c.loops, loopFlow{})
			c.block(n.Body, true)
			c.loops = c.loops[:len(c.loops)-1]
			return flowReturn
		}
		c.loops = append(c.loops, loopFlow{})
		c.requireCompatible(Type{Name: "bool"}, condition, n.Condition)
		before := c.initializationState()
		c.block(n.Body, true)
		c.loops = c.loops[:len(c.loops)-1]
		c.restoreInitialization(before)
		return flowFallthrough
	case *parser.LoopStmt:
		c.loops = append(c.loops, loopFlow{})
		c.block(n.Body, true)
		flow := c.loops[len(c.loops)-1]
		c.loops = c.loops[:len(c.loops)-1]
		if !flow.hasBreak {
			return flowReturn
		}
		c.restoreInitialization(flow.breakState)
		return flowFallthrough
	case *parser.ForRangeStmt:
		var startType, endType Type
		if contextualIntegerExpression(n.Start) {
			endType = c.expression(n.End, Type{})
			if endType.Name == "never" {
				c.expression(n.Start, Type{Name: "i32"})
				c.block(n.Body, true)
				return flowReturn
			}
			want := endType
			if !isInteger(want) {
				want = explicitIntegerLiteralType(n.Start)
			}
			startType = c.expression(n.Start, want)
		} else {
			startType = c.expression(n.Start, Type{})
			if startType.Name == "never" {
				c.block(n.Body, true)
				return flowReturn
			}
			want := startType
			if !isInteger(want) {
				want = explicitIntegerLiteralType(n.End)
			}
			endType = c.expression(n.End, want)
		}
		if endType.Name == "never" {
			c.block(n.Body, true)
			return flowReturn
		}
		if !isInteger(startType) && startType.Name != "<error>" {
			c.error("VX-T026", "range loop bounds must be integers", n.Start.SourceSpan())
		}
		if !isInteger(endType) && endType.Name != "<error>" {
			c.error("VX-T026", "range loop bounds must be integers", n.End.SourceSpan())
		} else if isInteger(startType) && isInteger(endType) && startType.Name != endType.Name {
			c.error("VX-T027", "range endpoints must have the same integer type", n.End.SourceSpan())
		}
		c.loops = append(c.loops, loopFlow{})
		before := c.initializationState()
		old := c.root
		c.root = newScope(old)
		c.bindLocal(n.Name, startType, true, n.Span)
		c.block(n.Body, true)
		c.root = old
		c.restoreInitialization(before)
		c.loops = c.loops[:len(c.loops)-1]
		return flowFallthrough
	case *parser.ForEachStmt:
		iterable := c.expression(n.Iterable, Type{})
		if iterable.Name == "never" {
			c.block(n.Body, true)
			return flowReturn
		}
		elementType := ""
		if _, element, isArray := arrayTypeParts(iterable.Name); isArray {
			elementType = element
		} else if element, _, isSlice := sliceTypeParts(iterable.Name); isSlice {
			elementType = element
		} else if iterable.Name != "<error>" {
			c.error("VX-T026", "for-in iteration requires an array or slice", n.Iterable.SourceSpan())
		}
		c.loops = append(c.loops, loopFlow{})
		before := c.initializationState()
		old := c.root
		c.root = newScope(old)
		if elementType != "" {
			c.bindLocal(n.Name, Type{Name: elementType}, true, n.Span)
		}
		c.block(n.Body, true)
		c.root = old
		c.restoreInitialization(before)
		c.loops = c.loops[:len(c.loops)-1]
		return flowFallthrough
	case *parser.MatchStmt:
		if c.matchStatement(n) {
			return flowReturn
		}
		return flowFallthrough
	case *parser.BreakStmt:
		if len(c.loops) == 0 {
			c.error("VX-T012", "break is only valid inside a loop", n.Span)
			return flowFallthrough
		} else {
			flow := &c.loops[len(c.loops)-1]
			state := c.initializationState()
			if !flow.hasBreak {
				flow.breakState = state
			} else {
				for item := range flow.breakState {
					flow.breakState[item] = flow.breakState[item] && state[item]
				}
			}
			flow.hasBreak = true
		}
		return flowBreak
	case *parser.ContinueStmt:
		if len(c.loops) == 0 {
			c.error("VX-T013", "continue is only valid inside a loop", n.Span)
			return flowFallthrough
		}
		return flowContinue
	}
	return flowFallthrough
}

func supportsLiteralMatch(typ Type) bool {
	return typ.Name == "bool" || typ.Name == "char" || typ.Name == "str" || isInteger(typ) || typ.Name == "f32" || typ.Name == "f64"
}

func isLiteralPattern(expr parser.Expr) bool {
	switch n := expr.(type) {
	case *parser.LiteralExpr:
		return n.Kind == lexer.Integer || n.Kind == lexer.Float || n.Kind == lexer.Character || n.Kind == lexer.True || n.Kind == lexer.False || n.Kind == lexer.String || n.Kind == lexer.RawString
	case *parser.UnaryExpr:
		return (n.Operator == lexer.Minus || n.Operator == lexer.Plus) && isLiteralPattern(n.Operand)
	}
	return false
}

func literalPatternKey(expr parser.Expr, target Type) (string, bool) {
	if lit, ok := expr.(*parser.LiteralExpr); ok {
		if lit.Kind == lexer.True || lit.Kind == lexer.False {
			return "bool:" + lit.Text, true
		}
		if lit.Kind == lexer.String || lit.Kind == lexer.RawString {
			value, err := lexer.DecodeStringLiteral(lit.Text)
			if err == nil {
				return "string:" + value, true
			}
		}
		if lit.Kind == lexer.Character {
			value, err := lexer.DecodeCharacterLiteral(lit.Text)
			if err == nil {
				return "char:" + strconv.Itoa(int(value)), true
			}
		}
	}
	if value, ok, divZero := evaluateIntegerConstant(expr); ok && !divZero {
		return "int:" + value.String(), true
	}
	if value, ok := evaluateFloatPattern(expr); ok {
		if math.IsNaN(value) {
			// IEEE NaN compares unequal to every value, including itself, so it
			// cannot make a later literal arm unreachable.
			return "", false
		}
		bits := floatPatternBits(expr)
		if target.Name == "f32" {
			bits = 32
		} else if target.Name == "f64" {
			bits = 64
		}
		if bits == 32 {
			value = float64(float32(value))
		}
		if value == 0 {
			value = 0 // IEEE positive and negative zero compare equal.
		}
		return "float:" + strconv.FormatFloat(value, 'g', -1, bits), true
	}
	return "", false
}

type enumPayloadPatternInfo struct {
	Irrefutable  bool
	Key          string
	LiteralCount int
	BoolField    int
	BoolKey      string
}

func (c *checker) bindPositionalEnumPayloadPattern(pattern *parser.CallExpr, variant *parser.EnumVariant) enumPayloadPatternInfo {
	return c.bindPositionalEnumPayloadPatternWithSeen(pattern, variant, make(map[string]bool))
}

func (c *checker) bindPositionalEnumPayloadPatternWithSeen(pattern *parser.CallExpr, variant *parser.EnumVariant, seenBindings map[string]bool) enumPayloadPatternInfo {
	info := enumPayloadPatternInfo{Irrefutable: true, BoolField: -1}
	if len(pattern.Arguments) != len(variant.Fields) {
		c.error("VX-T069", "enum payload pattern must provide one binding, '_', or literal per field", pattern.Span)
	}
	parts := make([]string, len(variant.Fields))
	for index, field := range variant.Fields {
		if index >= len(pattern.Arguments) {
			parts[index] = "*"
			continue
		}
		entry := pattern.Arguments[index]
		fieldType := Type{Name: field.Type}
		if name, ok := entry.(*parser.NameExpr); ok {
			if name.Name == "_" {
				parts[index] = "*"
				c.result.ExprTypes[name] = fieldType
				continue
			}
			matchedVariant := false
			if enum := c.enums[field.Type]; enum != nil {
				for tag, nestedVariant := range enum.Variants {
					if nestedVariant.Name == name.Name && len(nestedVariant.Fields) == 0 {
						c.requireQualifiedEnumVariant(field.Type, name.Name, name.Span)
						c.result.EnumTags[name] = tag
						c.result.ExprTypes[name] = Type{Name: field.Type}
						parts[index] = "variant:" + strconv.Itoa(tag)
						info.Irrefutable = false
						matchedVariant = true
						break
					}
				}
			}
			if matchedVariant {
				continue
			}
			if seenBindings[name.Name] || c.root.names[name.Name] != nil {
				c.error("VX-T070", "duplicate payload binding '"+name.Name+"'", name.Span)
				continue
			}
			seenBindings[name.Name] = true
			c.bindLocal(name.Name, fieldType, true, name.Span)
			c.result.ExprTypes[name] = fieldType
			parts[index] = "*"
			continue
		}
		if nestedPattern, ok := entry.(*parser.CallExpr); ok {
			enum := c.enums[field.Type]
			if enum == nil {
				if _, _, generic := genericTypeParts(field.Type); generic {
					c.instantiateGenericEnum(field.Type)
					enum = c.enums[field.Type]
				}
			}
			variantName := ""
			qualified := false
			matchedVariant := false
			if field, ok := nestedPattern.Callee.(*parser.FieldExpr); ok {
				if base, ok := field.Object.(*parser.NameExpr); ok {
					variantName = field.Name
					qualified = true
					if enumName, tag, nestedVariant, valid := c.enumVariantForPathExpected(base.Name+"."+field.Name, fieldType.Name); valid && enumName == fieldType.Name {
						if len(nestedVariant.Fields) == 0 {
							c.error("VX-T069", "unit enum pattern must not have payload bindings", nestedPattern.Span)
						} else {
							c.result.EnumTags[nestedPattern] = tag
							c.result.ExprTypes[nestedPattern] = fieldType
							nestedInfo := c.bindPositionalEnumPayloadPatternWithSeen(nestedPattern, nestedVariant, seenBindings)
							info.Irrefutable = false
							parts[index] = "variant:" + strconv.Itoa(tag) + ":" + nestedInfo.Key
							matchedVariant = true
						}
					}
				}
			} else if name, ok := nestedPattern.Callee.(*parser.NameExpr); ok {
				variantName = name.Name
			}
			if matchedVariant {
				continue
			}
			if enum != nil {
				for tag, nestedVariant := range enum.Variants {
					if nestedVariant.Name != variantName {
						continue
					}
					if !qualified {
						c.requireQualifiedEnumVariant(fieldType.Name, nestedVariant.Name, nestedPattern.Callee.SourceSpan())
					}
					if len(nestedVariant.Fields) == 0 {
						c.error("VX-T069", "unit enum pattern must not have payload bindings", nestedPattern.Span)
						break
					}
					c.result.EnumTags[nestedPattern] = tag
					c.result.ExprTypes[nestedPattern] = fieldType
					nestedInfo := c.bindPositionalEnumPayloadPatternWithSeen(nestedPattern, &nestedVariant, seenBindings)
					info.Irrefutable = false
					parts[index] = "variant:" + strconv.Itoa(tag) + ":" + nestedInfo.Key
					matchedVariant = true
					break
				}
			}
			if matchedVariant {
				continue
			}
			c.error("VX-T069", "nested enum pattern must name a variant of the payload type", entry.SourceSpan())
			parts[index] = "?"
			info.Irrefutable = false
			continue
		}
		if nestedUnit, ok := entry.(*parser.FieldExpr); ok {
			if base, ok := nestedUnit.Object.(*parser.NameExpr); ok {
				if enumName, tag, nestedVariant, valid := c.enumVariantForPathExpected(base.Name+"."+nestedUnit.Name, fieldType.Name); valid && enumName == fieldType.Name && len(nestedVariant.Fields) == 0 {
					c.result.EnumTags[nestedUnit] = tag
					c.result.ExprTypes[nestedUnit] = fieldType
					parts[index] = "variant:" + strconv.Itoa(tag)
					info.Irrefutable = false
					continue
				}
			}
			c.error("VX-T069", "nested enum pattern must name a unit variant of the payload type", entry.SourceSpan())
			parts[index] = "?"
			info.Irrefutable = false
			continue
		}
		if nestedTuple, ok := entry.(*parser.TupleExpr); ok {
			c.bindTuplePattern(nestedTuple, fieldType, false)
			parts[index] = "?"
			info.Irrefutable = false
			continue
		}
		if alternative, ok := entry.(*parser.BinaryExpr); ok && alternative.Operator == lexer.Pipe {
			parts[index] = "?"
			info.Irrefutable = false
			if !c.bindLiteralOrPattern(alternative, fieldType) {
				c.error("VX-T069", "nested or-pattern alternatives must be supported literals without bindings", entry.SourceSpan())
			}
			continue
		}
		if !isLiteralPattern(entry) || !supportsLiteralMatch(fieldType) {
			c.error("VX-T069", "enum payload pattern entries must be names, '_', or supported literals", entry.SourceSpan())
			parts[index] = "?"
			info.Irrefutable = false
			continue
		}
		info.Irrefutable = false
		info.LiteralCount++
		actual := c.expression(entry, fieldType)
		c.requireCompatible(fieldType, actual, entry)
		key, hasKey := literalPatternKey(entry, fieldType)
		if !hasKey {
			parts[index] = "?"
			continue
		}
		parts[index] = key
		if info.LiteralCount == 1 && fieldType.Name == "bool" {
			info.BoolField = index
			info.BoolKey = key
		} else if info.LiteralCount > 1 {
			info.BoolField = -1
			info.BoolKey = ""
		}
	}
	if info.LiteralCount != 0 {
		info.Key = strings.Join(parts, "|")
	}
	return info
}

func recordEnumPayloadCoverage(tag int, info enumPayloadPatternInfo, patterns map[int]map[string]bool, bools map[int]map[int]map[string]bool) (complete, duplicate bool) {
	if info.Irrefutable {
		return false, false
	}
	if info.Key != "" {
		if patterns[tag] == nil {
			patterns[tag] = make(map[string]bool)
		}
		if patterns[tag][info.Key] {
			return false, true
		}
		patterns[tag][info.Key] = true
	}
	if info.LiteralCount != 1 || info.BoolField < 0 || (info.BoolKey != "bool:true" && info.BoolKey != "bool:false") {
		return false, false
	}
	if bools[tag] == nil {
		bools[tag] = make(map[int]map[string]bool)
	}
	if bools[tag][info.BoolField] == nil {
		bools[tag][info.BoolField] = make(map[string]bool)
	}
	fieldCoverage := bools[tag][info.BoolField]
	fieldCoverage[info.BoolKey] = true
	return fieldCoverage["bool:true"] && fieldCoverage["bool:false"], false
}

func (c *checker) bindLiteralOrPattern(pattern parser.Expr, expected Type) bool {
	c.result.ExprTypes[pattern] = expected
	if alternative, ok := pattern.(*parser.BinaryExpr); ok && alternative.Operator == lexer.Pipe {
		return c.bindLiteralOrPattern(alternative.Left, expected) && c.bindLiteralOrPattern(alternative.Right, expected)
	}
	if !isLiteralPattern(pattern) || !supportsLiteralMatch(expected) {
		return false
	}
	diagnosticsBefore := len(c.diagnostics)
	actual := c.expression(pattern, expected)
	if len(c.diagnostics) == diagnosticsBefore {
		c.requireCompatible(expected, actual, pattern)
	}
	return true
}

func (c *checker) checkIntegerRangePattern(pattern *parser.RangePattern, expected Type) Type {
	invalid := Type{Name: "<error>"}
	if !isInteger(expected) {
		c.error("VX-T063", "range patterns currently require an integer scrutinee", pattern.Span)
		return invalid
	}
	if pattern.Start == nil || pattern.End == nil {
		return invalid
	}
	startType := c.expression(pattern.Start, expected)
	endType := c.expression(pattern.End, expected)
	if startType.Name != expected.Name || endType.Name != expected.Name {
		return invalid
	}
	start, startOK, startDivZero := evaluateIntegerConstant(c.resolveConstantReferences(pattern.Start))
	end, endOK, endDivZero := evaluateIntegerConstant(c.resolveConstantReferences(pattern.End))
	if !startOK || !endOK || startDivZero || endDivZero {
		c.error("VX-T063", "range pattern endpoints must be compile-time integer constants", pattern.Span)
		return invalid
	}
	if !integerValueFits(start, expected.Name) || !integerValueFits(end, expected.Name) {
		c.error("VX-T024", "range pattern endpoint is outside the range of "+expected.Name, pattern.Span)
		return invalid
	}
	if start.Cmp(end) > 0 || start.Cmp(end) == 0 && !pattern.Inclusive {
		c.error("VX-T063", "range pattern lower endpoint must be less than its upper endpoint", pattern.Span)
		return invalid
	}
	c.result.ExprTypes[pattern] = expected
	return expected
}

func hasIntegerRangePatternsStmt(arms []parser.MatchArm) bool {
	for _, arm := range arms {
		if containsIntegerRangePattern(arm.Pattern) {
			return true
		}
	}
	return false
}

func hasIntegerRangePatternsExpr(arms []parser.MatchExprArm) bool {
	for _, arm := range arms {
		if containsIntegerRangePattern(arm.Pattern) {
			return true
		}
	}
	return false
}

func containsIntegerRangePattern(pattern parser.Expr) bool {
	switch node := pattern.(type) {
	case *parser.RangePattern:
		return true
	case *parser.BinaryExpr:
		return containsIntegerRangePattern(node.Left) || containsIntegerRangePattern(node.Right)
	case *parser.TupleExpr:
		for _, element := range node.Elements {
			if containsIntegerRangePattern(element) {
				return true
			}
		}
	case *parser.CallExpr:
		for _, argument := range node.Arguments {
			if containsIntegerRangePattern(argument) {
				return true
			}
		}
	case *parser.StructLiteralExpr:
		for _, field := range node.Fields {
			if containsIntegerRangePattern(field.Value) {
				return true
			}
		}
	}
	return false
}

type constantIntegerRange struct {
	start, end *big.Int
	inclusive  bool
}

func checkRangeOverlapWarnings(c *checker, arms []parser.MatchArm) {
	var ranges []constantIntegerRange
	for _, arm := range arms {
		if arm.Guard != nil {
			continue
		}
		pattern, ok := arm.Pattern.(*parser.RangePattern)
		if !ok || pattern.Start == nil || pattern.End == nil {
			continue
		}
		start, startOK, startDivZero := evaluateIntegerConstant(c.resolveConstantReferences(pattern.Start))
		end, endOK, endDivZero := evaluateIntegerConstant(c.resolveConstantReferences(pattern.End))
		if !startOK || !endOK || startDivZero || endDivZero {
			continue
		}
		current := constantIntegerRange{start: start, end: end, inclusive: pattern.Inclusive}
		for _, prior := range ranges {
			if current.start.Cmp(prior.end) <= 0 && (prior.inclusive || current.start.Cmp(prior.end) < 0) && prior.start.Cmp(current.end) <= 0 && (current.inclusive || prior.start.Cmp(current.end) < 0) {
				c.warning("VX-T071", "range pattern overlaps an earlier unguarded range", pattern.Span)
				break
			}
		}
		ranges = append(ranges, current)
	}
}

func checkRangeOverlapWarningsExpr(c *checker, arms []parser.MatchExprArm) {
	converted := make([]parser.MatchArm, 0, len(arms))
	for _, arm := range arms {
		converted = append(converted, parser.MatchArm{Pattern: arm.Pattern, Guard: arm.Guard})
	}
	checkRangeOverlapWarnings(c, converted)
}

func floatPatternBits(expr parser.Expr) int {
	switch n := expr.(type) {
	case *parser.LiteralExpr:
		if n.Kind == lexer.Float && strings.HasSuffix(n.Text, "f32") {
			return 32
		}
	case *parser.UnaryExpr:
		return floatPatternBits(n.Operand)
	}
	return 64
}

func evaluateFloatPattern(expr parser.Expr) (float64, bool) {
	switch n := expr.(type) {
	case *parser.LiteralExpr:
		if n.Kind != lexer.Float {
			return 0, false
		}
		value, err := parseFloatLiteral(n.Text)
		return value, err == nil
	case *parser.UnaryExpr:
		value, ok := evaluateFloatPattern(n.Operand)
		if !ok {
			return 0, false
		}
		switch n.Operator {
		case lexer.Minus:
			return -value, true
		case lexer.Plus:
			return value, true
		}
	}
	return 0, false
}

func parseFloatLiteral(text string) (float64, error) {
	return lexer.ParseFloatLiteral(text)
}

func (c *checker) matchStatement(node *parser.MatchStmt) bool {
	valueType := c.expression(node.Value, Type{})
	if valueType.Name == "never" {
		for _, arm := range node.Arms {
			c.block(arm.Body, true)
		}
		return true
	}
	if valueType.Name == "never" {
		for _, arm := range node.Arms {
			c.block(arm.Body, true)
		}
		return true
	}
	if _, _, generic := genericTypeParts(valueType.Name); generic {
		c.instantiateGenericEnum(valueType.Name)
	}
	enum := c.enums[valueType.Name]
	literalMatch := supportsLiteralMatch(valueType)
	before := c.initializationState()
	seen := make(map[int]bool)
	finiteEnumAssignments, finiteEnum := finiteEnumStates(enum)
	finiteEnumCoverage := make([]bool, len(finiteEnumAssignments))
	seenPayloadPatterns := make(map[int]map[string]bool)
	payloadBoolCoverage := make(map[int]map[int]map[string]bool)
	seenLiterals := make(map[string]bool)
	seenBools := make(map[string]bool)
	var fallthroughStates []map[*local]bool
	hasCatchAll := false
	coveragePatterns := make([]parser.Expr, len(node.Arms))
	coverageGuards := make([]bool, len(node.Arms))
	for index, arm := range node.Arms {
		coveragePatterns[index], coverageGuards[index] = arm.Pattern, arm.Guard != nil
	}
	coverage := c.analyzeMatchCoverage(valueType.Name, coveragePatterns, coverageGuards)
	checkRangeOverlapWarnings(c, node.Arms)
	_, tupleMatch := tupleTypeParts(valueType.Name)
	integerMatch := integerBits(valueType.Name) != 0
	allReturn := (enum != nil || literalMatch || c.structs[valueType.Name] != nil || tupleMatch || integerMatch) && len(node.Arms) > 0
	orBindingSets := make(map[*parser.BlockStmt]string)
	for armIndex, arm := range node.Arms {
		c.restoreInitialization(before)
		diagnosticsBeforeArm := len(c.diagnostics)
		coverageUnreachable := coverage.unreachable[armIndex]
		if _, isRange := arm.Pattern.(*parser.RangePattern); isRange {
			coverageUnreachable = false
		}
		unreachableArm := coverageUnreachable
		oldScope := c.root
		c.root = newScope(oldScope)
		patternType := Type{}
		tag := -1
		var variant *parser.EnumVariant
		var enumName string
		payloadInfo := enumPayloadPatternInfo{Irrefutable: true, BoolField: -1}
		catchAll := false
		switch pattern := arm.Pattern.(type) {
		case *parser.NameExpr:
			if enum != nil && pattern.Name != "_" {
				enumName = valueType.Name
				for index := range enum.Variants {
					if enum.Variants[index].Name == pattern.Name {
						tag, variant = index, &enum.Variants[index]
						break
					}
				}
			}
			if variant == nil {
				catchAll = true
				patternType = valueType
				if pattern.Name != "_" {
					c.bindLocal(pattern.Name, valueType, true, pattern.Span)
				}
			} else if len(variant.Fields) != 0 {
				c.error("VX-T069", "payload variant pattern must bind its fields or use '_'", pattern.Span)
			}
		case *parser.FieldExpr:
			if base, named := pattern.Object.(*parser.NameExpr); named {
				if resolvedName, resolvedTag, resolvedVariant, valid := c.enumVariantForPathExpected(base.Name+"."+pattern.Name, valueType.Name); valid {
					enumName, tag, variant = resolvedName, resolvedTag, resolvedVariant
				}
			}
		case *parser.CallExpr:
			if field, ok := pattern.Callee.(*parser.FieldExpr); ok {
				if base, named := field.Object.(*parser.NameExpr); named {
					if resolvedName, resolvedTag, resolvedVariant, valid := c.enumVariantForPathExpected(base.Name+"."+field.Name, valueType.Name); valid {
						enumName, tag, variant = resolvedName, resolvedTag, resolvedVariant
					}
					if variant != nil && len(variant.Fields) == 0 {
						c.error("VX-T069", "unit enum pattern must not have payload bindings", pattern.Span)
					} else if variant != nil {
						payloadInfo = c.bindPositionalEnumPayloadPattern(pattern, variant)
					}
				}
			} else if name, ok := pattern.Callee.(*parser.NameExpr); ok && enum != nil {
				enumName = valueType.Name
				for index := range enum.Variants {
					if enum.Variants[index].Name == name.Name {
						tag, variant = index, &enum.Variants[index]
						break
					}
				}
				if variant != nil && len(variant.Fields) == 0 {
					c.error("VX-T069", "unit enum pattern must not have payload bindings", pattern.Span)
				} else if variant != nil {
					payloadInfo = c.bindPositionalEnumPayloadPattern(pattern, variant)
				}
			}
		case *parser.StructLiteralExpr:
			var isEnumVariant bool
			enumName, tag, variant, isEnumVariant = c.bindNamedEnumPattern(pattern, valueType)
			if !isEnumVariant && c.bindStructPattern(pattern, valueType) {
				catchAll = structPatternIrrefutable(pattern)
				patternType = valueType
				c.result.ExprTypes[pattern] = valueType
			}
		case *parser.TupleExpr:
			catchAll = c.bindTuplePattern(pattern, valueType, false)
			patternType = valueType
			c.result.ExprTypes[pattern] = valueType
		}
		if variant != nil {
			if _, unqualified := arm.Pattern.(*parser.NameExpr); unqualified {
				c.requireQualifiedEnumVariant(enumName, variant.Name, arm.Pattern.SourceSpan())
			} else if call, isCall := arm.Pattern.(*parser.CallExpr); isCall {
				if _, unqualified := call.Callee.(*parser.NameExpr); unqualified {
					c.requireQualifiedEnumVariant(enumName, variant.Name, call.Callee.SourceSpan())
				}
			}
		}
		if arm.OrGroup {
			signature := c.orBindingSignature()
			if previous, exists := orBindingSets[arm.Body]; exists && previous != signature {
				c.error("VX-T075", "or-pattern alternatives must bind the same names with the same types", arm.Pattern.SourceSpan())
				allReturn = false
			} else {
				orBindingSets[arm.Body] = signature
			}
		}
		if arm.Guard != nil {
			guard := c.expression(arm.Guard, Type{Name: "bool"})
			c.requireCompatible(Type{Name: "bool"}, guard, arm.Guard)
		}
		if variant != nil {
			patternType = Type{Name: enumName}
			c.result.EnumTags[arm.Pattern] = tag
			c.result.ExprTypes[arm.Pattern] = patternType
		} else if rangePattern, isRange := arm.Pattern.(*parser.RangePattern); isRange {
			patternType = c.checkIntegerRangePattern(rangePattern, valueType)
		} else if _, tuple := arm.Pattern.(*parser.TupleExpr); tuple {
			patternType = valueType
		} else if _, structPattern := arm.Pattern.(*parser.StructLiteralExpr); structPattern && c.structs[arm.Pattern.(*parser.StructLiteralExpr).Type] != nil {
			patternType = valueType
		} else if !catchAll {
			patternType = c.expression(arm.Pattern, valueType)
			if isLiteralPattern(arm.Pattern) && literalMatch && patternType.Name == valueType.Name {
				if arm.Guard == nil {
					if key, ok := literalPatternKey(arm.Pattern, valueType); ok {
						if seenLiterals[key] {
							c.warning("VX-T064", "duplicate literal match arm", arm.Pattern.SourceSpan())
							unreachableArm = true
						}
						seenLiterals[key] = true
						if valueType.Name == "bool" {
							seenBools[key] = true
						}
					}
				}
			} else if _, structPattern := arm.Pattern.(*parser.StructLiteralExpr); structPattern {
				// Named struct patterns are checked by bindStructPattern above.
			} else if patternType.Name != "<error>" {
				c.error("VX-T063", "match arm must be an enum variant, supported literal or binding", arm.Pattern.SourceSpan())
				allReturn = false
			} else {
				allReturn = false
			}
		}
		_, rangeArm := arm.Pattern.(*parser.RangePattern)
		_, tupleArm := arm.Pattern.(*parser.TupleExpr)
		_, structArm := arm.Pattern.(*parser.StructLiteralExpr)
		if variant == nil && !catchAll && !rangeArm && !tupleArm && !structArm && !isLiteralPattern(arm.Pattern) {
			c.error("VX-T063", "enum match arm must name a qualified variant", arm.Pattern.SourceSpan())
			allReturn = false
		} else if enum != nil && patternType.Name != enum.Name {
			c.error("VX-T063", "match arm variant belongs to a different enum", arm.Pattern.SourceSpan())
			allReturn = false
		} else if variant != nil && enum != nil {
			_, payloadCall := arm.Pattern.(*parser.CallExpr)
			if coverageUnreachable && seen[tag] && arm.Guard == nil && (!payloadCall || payloadInfo.LiteralCount == 0) {
				c.warning("VX-T064", "duplicate enum match arm", arm.Pattern.SourceSpan())
				unreachableArm = true
			}
			if arm.Guard == nil {
				if finiteEnum {
					recordFiniteEnumPatternCoverage(c, arm.Pattern, valueType.Name, false, finiteEnumAssignments, finiteEnumCoverage)
					for coveredTag := range enum.Variants {
						if finiteEnumVariantCovered(coveredTag, finiteEnumAssignments, finiteEnumCoverage) {
							seen[coveredTag] = true
						}
					}
				}
				if pattern, ok := arm.Pattern.(*parser.CallExpr); ok && len(variant.Fields) != 0 {
					complete, duplicate := recordEnumPayloadCoverage(tag, payloadInfo, seenPayloadPatterns, payloadBoolCoverage)
					if duplicate {
						c.warning("VX-T064", "duplicate payload literal match arm", pattern.Span)
						unreachableArm = true
					}
					if complete {
						seen[tag] = true
					}
				} else if pattern, named := arm.Pattern.(*parser.StructLiteralExpr); named {
					if !finiteEnum && namedEnumPatternIrrefutable(pattern) {
						seen[tag] = true
					}
				} else {
					seen[tag] = true
				}
			}
		}
		specificCoverageWarning := false
		for _, diagnostic := range c.diagnostics[diagnosticsBeforeArm:] {
			specificCoverageWarning = specificCoverageWarning || diagnostic.Code == "VX-T064"
		}
		wildcardArm, isNamePattern := arm.Pattern.(*parser.NameExpr)
		if coverageUnreachable && (!catchAll || (isNamePattern && wildcardArm.Name == "_")) && !specificCoverageWarning {
			c.warning("VX-T071", "match arm is unreachable because earlier unguarded patterns cover it", arm.Pattern.SourceSpan())
		}
		returns := c.block(arm.Body, false) != flowFallthrough
		c.root = oldScope
		if !unreachableArm {
			if !returns {
				fallthroughStates = append(fallthroughStates, c.initializationState())
			}
			allReturn = allReturn && returns
		}
	}
	hasCatchAll = coverage.exhaustive
	if tupleMatch && !hasCatchAll {
		c.error("VX-T065", "non-exhaustive tuple match; add an irrefutable tuple binding or wildcard", node.Span)
		allReturn = false
	} else if enum != nil && !hasCatchAll {
		hasNestedConstructor := false
		for _, arm := range node.Arms {
			hasNestedConstructor = hasNestedConstructor || containsNestedEnumConstructor(arm.Pattern, false)
		}
		reportedMissing, missingNestedCase := false, false
		for tag, variant := range enum.Variants {
			if !seen[tag] {
				if hasNestedConstructor && c.hasTopLevelEnumTag(coveragePatterns, tag) {
					missingNestedCase = true
					continue
				}
				c.error("VX-T065", "non-exhaustive match; missing '"+enum.Name+"."+variant.Name+"'", node.Span)
				reportedMissing = true
				allReturn = false
			}
		}
		if missingNestedCase || (!reportedMissing && hasNestedConstructor) {
			c.error("VX-T065", "non-exhaustive match; add a missing nested payload case or wildcard", node.Span)
			allReturn = false
		}
	} else if enum == nil && integerMatch && !hasCatchAll && hasIntegerRangePatternsStmt(node.Arms) {
		c.error("VX-T065", "non-exhaustive integer match; add a wildcard or binding arm", node.Span)
		allReturn = false
	} else if enum == nil && literalMatch && !hasCatchAll {
		if valueType.Name == "bool" {
			for _, key := range []string{"bool:false", "bool:true"} {
				if !seenBools[key] {
					c.error("VX-T065", "non-exhaustive match; missing '"+strings.TrimPrefix(key, "bool:")+"'", node.Span)
					allReturn = false
				}
			}
		} else {
			c.error("VX-T065", "non-exhaustive match; add a wildcard or binding arm", node.Span)
			allReturn = false
		}
	} else if enum == nil && c.structs[valueType.Name] != nil && !hasCatchAll {
		c.error("VX-T065", "non-exhaustive match; add a wildcard or unguarded struct pattern", node.Span)
		allReturn = false
	}
	if allReturn {
		c.restoreInitialization(before)
		c.result.MatchReturns[node] = true
		return true
	}
	if len(fallthroughStates) == 0 {
		c.restoreInitialization(before)
		return false
	}
	for item := range before {
		initialized := true
		for _, state := range fallthroughStates {
			initialized = initialized && state[item]
		}
		item.initialized = initialized
	}
	return false
}

func explicitIntegerLiteralType(expr parser.Expr) Type {
	switch n := expr.(type) {
	case *parser.LiteralExpr:
		if n.Kind == lexer.Integer {
			return intSuffix(n.Text)
		}
	case *parser.UnaryExpr:
		if n.Operator == lexer.Minus {
			return explicitIntegerLiteralType(n.Operand)
		}
	}
	return Type{}
}

func contextualIntegerExpression(expr parser.Expr) bool {
	switch n := expr.(type) {
	case *parser.LiteralExpr:
		return n.Kind == lexer.Integer && intSuffix(n.Text).Name == ""
	case *parser.UnaryExpr:
		return (n.Operator == lexer.Plus || n.Operator == lexer.Minus || n.Operator == lexer.Tilde) && contextualIntegerExpression(n.Operand)
	case *parser.BinaryExpr:
		switch n.Operator {
		case lexer.Plus, lexer.Minus, lexer.Star, lexer.Slash, lexer.Percent, lexer.ShiftLeft, lexer.ShiftRight, lexer.Ampersand, lexer.Pipe, lexer.Caret:
			return contextualIntegerExpression(n.Left) && contextualIntegerExpression(n.Right)
		}
	}
	return false
}

func (c *checker) interpolationDisplayTarget(typ Type, expression parser.Expr) (string, bool) {
	span := expression.SourceSpan()
	iface := c.interfaces["Display"]
	if iface == nil {
		c.error("VX-T032", "custom interpolation requires a declared Display interface", span)
		return "", false
	}
	var display *parser.InterfaceMethod
	for index := range iface.Methods {
		if iface.Methods[index].Name == "display" {
			display = &iface.Methods[index]
			break
		}
	}
	if display == nil || len(display.Parameters) != 1 || display.Parameters[0].Type != "ref Self" || display.Result != "str" {
		c.error("VX-T032", "Display must declare display(self: ref Self) -> str for interpolation", iface.Span)
		return "", false
	}
	if c.current != nil && containsTypeParameter(c.current.TypeParameters, typ.Name) {
		if !c.currentImpliesInterfaceBound(typ.Name, "Display") {
			c.error("VX-T032", "type parameter '"+typ.Name+"' requires a Display bound for interpolation", span)
			return "", false
		}
		return MethodSymbol(typ.Name, "display"), true
	}
	if c.structs[typ.Name] == nil && c.enums[typ.Name] == nil {
		c.error("VX-T032", "type '"+typ.Name+"' does not have a concrete Display implementation for interpolation", span)
		return "", false
	}
	if failure := c.interfaceConformanceFailure(typ.Name, "Display"); failure != "" {
		c.error("VX-T032", "type '"+typ.Name+"' does not satisfy Display: "+failure, span)
		return "", false
	}
	method := c.methods[typ.Name+".display"]
	if method.Declaration != nil && method.Declaration.ModulePath != c.currentModule && !method.Declaration.Public {
		c.error("VX-T089", "method 'display' is private", span)
		return "", false
	}
	return MethodSymbol(typ.Name, "display"), true
}

func (c *checker) expression(expr parser.Expr, expected Type) Type {
	if expr == nil {
		return Type{Name: "<error>"}
	}
	var typ Type
	switch n := expr.(type) {
	case *parser.InterpolatedStringExpr:
		diverges := false
		for _, segment := range n.Segments {
			if segment.Value == nil {
				continue
			}
			valueType := c.expression(segment.Value, Type{})
			if valueType.Name == "never" {
				diverges = true
				continue
			}
			if valueType.Name == "<error>" {
				continue
			}
			if valueType.Name != "str" && valueType.Name != "char" && valueType.Name != "bool" && !isInteger(valueType) && valueType.Name != "f32" && valueType.Name != "f64" {
				if target, supported := c.interpolationDisplayTarget(valueType, segment.Value); supported {
					c.result.DisplayTargets[segment.Value] = target
				}
			}
		}
		typ = Type{Name: "str"}
		if diverges {
			typ = Type{Name: "never"}
		}
		if expected.Name != "" {
			c.requireCompatible(expected, typ, n)
		}
	case *parser.LiteralExpr:
		switch n.Kind {
		case lexer.Integer:
			typ = c.integerType(n, expected)
		case lexer.Float:
			typ = floatSuffix(n.Text)
			if typ.Name == "" {
				typ = Type{Name: "f64"}
			}
			value, parseErr := parseFloatLiteral(n.Text)
			outOfRange := parseErr != nil
			if !outOfRange && typ.Name == "f32" && math.IsInf(float64(float32(value)), 0) {
				outOfRange = true
			}
			if outOfRange {
				c.error("VX-T091", "floating literal is outside the finite range of "+typ.Name, n.Span)
				typ = Type{Name: "<error>"}
			}
			if expected.Name != "" {
				c.requireCompatible(expected, typ, n)
				typ = expected
			}
		case lexer.True, lexer.False:
			typ = Type{Name: "bool"}
		case lexer.String, lexer.RawString:
			typ = Type{Name: "str"}
		case lexer.InterpolatedString:
			c.error("VX-T032", "interpolated string token was not parsed into expression segments", n.Span)
			typ = Type{Name: "<error>"}
		case lexer.ByteString:
			typ = Type{Name: "[]u8"}
		case lexer.Character:
			typ = Type{Name: "char"}
		default:
			typ = Type{Name: "<error>"}
		}
		if expected.Name != "" && n.Kind != lexer.Integer && n.Kind != lexer.Float {
			c.requireCompatible(expected, typ, n)
		}
	case *parser.ArrayExpr:
		length := len(n.Elements)
		elementType := Type{}
		if expectedLength, expectedElement, ok := arrayTypeParts(expected.Name); ok {
			if expectedLength != length {
				c.error("VX-T043", "array literal length does not match expected type", n.Span)
			}
			elementType = Type{Name: expectedElement}
		} else if element, _, slice := sliceTypeParts(expected.Name); slice {
			elementType = Type{Name: element}
		}
		if length == 0 && elementType.Name == "" {
			c.error("VX-T044", "cannot infer the element type of an empty array", n.Span)
			typ = Type{Name: "<error>"}
			break
		}
		for _, element := range n.Elements {
			actual := c.expression(element, elementType)
			if actual.Name == "never" {
				typ = Type{Name: "never"}
				continue
			}
			if contextualIntegerExpression(element) && isInteger(elementType) {
				actual = elementType
			}
			if elementType.Name == "" {
				elementType = actual
			} else {
				c.requireCompatible(elementType, actual, element)
			}
		}
		if typ.Name == "never" {
			break
		} else if elementType.Name == "" || elementType.Name == "<error>" {
			typ = Type{Name: "<error>"}
		} else {
			typ = Type{Name: "[" + strconv.Itoa(length) + "]" + elementType.Name}
		}
	case *parser.TupleExpr:
		parts, expectedTuple := tupleTypeParts(expected.Name)
		if expectedTuple && len(parts) != len(n.Elements) {
			c.error("VX-T027", fmt.Sprintf("expected tuple with %d elements, found %d", len(parts), len(n.Elements)), n.Span)
			expectedTuple = false
		}
		types := make([]string, len(n.Elements))
		diverges := false
		for i, element := range n.Elements {
			want := Type{}
			if expectedTuple {
				want = Type{Name: parts[i]}
			}
			actual := c.expression(element, want)
			if actual.Name == "never" {
				diverges = true
				types[i] = "<diverge>"
				continue
			}
			if contextualIntegerExpression(element) && isInteger(want) {
				actual = want
			}
			if want.Name != "" {
				c.requireCompatible(want, actual, element)
			}
			types[i] = actual.Name
		}
		if diverges {
			typ = Type{Name: "never"}
		} else if len(types) == 1 {
			typ = Type{Name: "(" + types[0] + ",)"}
		} else {
			typ = Type{Name: formatTupleType(types)}
		}
	case *parser.StructLiteralExpr:
		if enumName, tag, variant, ok := c.enumVariantForPathExpected(n.Type, expected.Name); ok {
			if c.genericVariantNeedsExpectedType(enumName, expected.Name) {
				c.error("VX-T097", "generic enum variant requires a concrete expected enum type", n.Span)
				for _, field := range n.Fields {
					c.expression(field.Value, Type{})
				}
				typ = Type{Name: "<error>"}
				break
			}
			typ = Type{Name: enumName}
			if expected.Name != "" {
				c.requireCompatible(expected, typ, n)
			}
			seen := make(map[string]bool, len(n.Fields))
			for _, initializer := range n.Fields {
				if seen[initializer.Name] {
					c.error("VX-T068", "duplicate initializer for enum field '"+initializer.Name+"'", initializer.Span)
					c.expression(initializer.Value, Type{})
					continue
				}
				seen[initializer.Name] = true
				field := enumFieldByName(variant, initializer.Name)
				if field == nil {
					c.error("VX-T068", "enum variant '"+n.Type+"' has no named field '"+initializer.Name+"'", initializer.Span)
					c.expression(initializer.Value, Type{})
					continue
				}
				actual := c.expression(initializer.Value, Type{Name: field.Type})
				c.requireCompatible(Type{Name: field.Type}, actual, initializer.Value)
				if actual.Name == "never" {
					typ = Type{Name: "never"}
				}
			}
			for _, field := range variant.Fields {
				if field.Name == "" {
					c.error("VX-T068", "positional enum variant '"+n.Type+"' cannot use named construction", n.Span)
					break
				}
				if !seen[field.Name] {
					c.error("VX-T068", "missing initializer for enum field '"+field.Name+"'", n.Span)
				}
			}
			c.result.EnumTags[n] = tag
			break
		}
		structure := c.structs[n.Type]
		if structure == nil {
			structure = c.genericStructLiteralShape(n.Type)
		}
		if structure == nil {
			c.error("VX-T052", "unknown struct type '"+n.Type+"'", n.Span)
			for _, field := range n.Fields {
				c.expression(field.Value, Type{})
			}
			typ = Type{Name: "<error>"}
			break
		}
		typ = Type{Name: structure.Name}
		if expected.Name != "" {
			c.requireCompatible(expected, typ, n)
		}
		fieldIndices := make(map[string]int, len(structure.Fields))
		for i, field := range structure.Fields {
			fieldIndices[field.Name] = i
		}
		seen := make(map[string]bool, len(n.Fields))
		for _, initializer := range n.Fields {
			if seen[initializer.Name] {
				c.error("VX-T053", "duplicate initializer for field '"+initializer.Name+"'", initializer.Span)
				c.expression(initializer.Value, Type{})
				continue
			}
			seen[initializer.Name] = true
			index, exists := fieldIndices[initializer.Name]
			if !exists {
				c.error("VX-T054", "struct '"+structure.Name+"' has no field '"+initializer.Name+"'", initializer.Span)
				c.expression(initializer.Value, Type{})
				continue
			}
			field := structure.Fields[index]
			if c.currentModule != structure.ModulePath && !field.Public {
				c.error("VX-T055", "field '"+field.Name+"' is private in struct '"+structure.Name+"'", initializer.Span)
			}
			actual := c.expression(initializer.Value, Type{Name: field.Type})
			c.requireCompatible(Type{Name: field.Type}, actual, initializer.Value)
			if actual.Name == "never" {
				typ = Type{Name: "never"}
			}
		}
		for _, field := range structure.Fields {
			if !seen[field.Name] {
				c.error("VX-T056", "missing initializer for field '"+field.Name+"'", n.Span)
			}
		}
	case *parser.NameExpr:
		if item := c.root.find(n.Name); item != nil {
			item = c.closureLocal(n.Name, item)
			c.result.NameTargets[n] = item.span
			item.used = true
			if !item.initialized {
				c.error("VX-T014", "binding '"+n.Name+"' may be uninitialized", n.Span)
			}
			typ = item.typ
			if expected.Name != "" && !isSliceViewExpression(expr) {
				c.requireCompatible(expected, typ, n)
			}
		} else if function, exists := c.functions[n.Name]; exists && len(function.TypeParameters) == 0 {
			typ = Type{Name: functionValueType(function)}
			c.result.FunctionValues[n] = n.Name
			c.requireCompatible(expected, typ, n)
		} else if enum := c.enums[expected.Name]; enum != nil {
			found := false
			for tag, variant := range enum.Variants {
				if variant.Name == n.Name && len(variant.Fields) == 0 {
					c.result.EnumTags[n] = tag
					c.requireQualifiedEnumVariant(expected.Name, variant.Name, n.Span)
					typ = expected
					found = true
					break
				}
			}
			if !found {
				c.error("VX-T008", "unknown name '"+n.Name+"'", n.Span)
				typ = Type{Name: "<error>"}
			}
		} else {
			c.error("VX-T008", "unknown name '"+n.Name+"'", n.Span)
			typ = Type{Name: "<error>"}
		}
	case *parser.UnitExpr:
		typ = Type{Name: "void"}
		if expected.Name != "" {
			c.requireCompatible(expected, typ, n)
		}
	case *parser.UnaryExpr:
		if n.Operator == lexer.Ampersand {
			if field, isField := n.Operand.(*parser.FieldExpr); isField {
				fieldType := c.expression(field, Type{})
				root, path, addressable := addressableFieldRoot(field)
				if !addressable {
					c.error("VX-T015", "field references require an addressable managed owner", n.Span)
					typ = Type{Name: "<error>"}
					break
				}
				item := c.root.find(root.Name)
				if item == nil {
					c.error("VX-T008", "unknown name '"+root.Name+"'", root.Span)
					typ = Type{Name: "<error>"}
					break
				}
				if item.constant {
					c.error("VX-T015", "cannot take a reference into a constant", n.Span)
				}
				if n.Mutable {
					capability, hasCapability := item.typ.Name, false
					if strings.HasPrefix(capability, "ref mut ") || strings.HasPrefix(capability, "ref ") {
						hasCapability = true
					}
					for index := len(path) - 1; index >= 1; index-- {
						prefixType := c.result.ExprTypes[path[index]].Name
						if strings.HasPrefix(prefixType, "ref mut ") || strings.HasPrefix(prefixType, "ref ") {
							capability, hasCapability = prefixType, true
						}
					}
					if hasCapability && !strings.HasPrefix(capability, "ref mut ") {
						c.error("VX-T009", "cannot create a mutable field reference through an immutable reference", n.Span)
					} else if !hasCapability && !item.mutable {
						c.error("VX-T009", "mutable field reference requires a mutable owner binding", root.Span)
					}
				}
				c.result.BorrowedFields[n] = true
				if n.Mutable {
					typ = Type{Name: "ref mut " + fieldType.Name}
				} else {
					typ = Type{Name: "ref " + fieldType.Name}
				}
				break
			}
			name, ok := n.Operand.(*parser.NameExpr)
			if !ok {
				message := "reference operator requires a local binding"
				if _, isField := n.Operand.(*parser.FieldExpr); isField {
					message = "field references require owner retention, which is not supported for reference values yet"
				}
				c.error("VX-T015", message, n.Span)
				c.expression(n.Operand, Type{})
				typ = Type{Name: "<error>"}
				break
			}
			item := c.root.find(name.Name)
			if item == nil {
				c.error("VX-T008", "unknown name '"+name.Name+"'", name.Span)
				typ = Type{Name: "<error>"}
				break
			}
			item = c.closureLocal(name.Name, item)
			c.result.NameTargets[name] = item.span
			item.used = true
			if item.constant {
				c.error("VX-T015", "cannot take a reference to a constant", n.Span)
			}
			if n.Mutable && !item.mutable {
				c.error("VX-T009", "cannot take a mutable reference to immutable binding '"+name.Name+"'", name.Span)
			}
			if !item.initialized {
				c.error("VX-T014", "cannot take a reference to an uninitialized binding", n.Span)
			}
			c.result.ExprTypes[name] = item.typ
			if n.Mutable {
				typ = Type{Name: "ref mut " + item.typ.Name}
			} else {
				typ = Type{Name: "ref " + item.typ.Name}
			}
			break
		}
		if n.Operator == lexer.Star {
			operand := c.expression(n.Operand, Type{})
			if operand.Name == "never" {
				typ = Type{Name: "never"}
			} else if strings.HasPrefix(operand.Name, "ref mut ") {
				typ = Type{Name: strings.TrimPrefix(operand.Name, "ref mut ")}
			} else if strings.HasPrefix(operand.Name, "ref ") {
				typ = Type{Name: strings.TrimPrefix(operand.Name, "ref ")}
			} else if operand.Name != "<error>" {
				c.error("VX-T015", "dereference requires a reference", n.Span)
				typ = Type{Name: "<error>"}
			}
			break
		}
		var operand Type
		if n.Operator == lexer.Minus {
			if literal, ok := n.Operand.(*parser.LiteralExpr); ok && literal.Kind == lexer.Integer {
				operand = intSuffix(literal.Text)
				if expected.Name != "" {
					if operand.Name != "" && operand.Name != expected.Name {
						c.error("VX-T027", "expected "+expected.Name+", found "+operand.Name, literal.Span)
						operand = Type{Name: "<error>"}
					} else if operand.Name == "" {
						operand = expected
					}
				}
				if operand.Name == "" {
					operand = Type{Name: "int"}
				}
				if !isInteger(operand) {
					c.error("VX-T026", "unary minus requires an integer value", n.Span)
					operand = Type{Name: "<error>"}
				} else if !integerFitsNegative(literal.Text, operand.Name) {
					c.error("VX-T024", "negative integer literal is out of range for "+operand.Name, n.Span)
				}
				c.result.ExprTypes[literal] = operand
			} else {
				operand = c.expression(n.Operand, expected)
			}
		} else {
			operand = c.expression(n.Operand, expected)
		}
		if operand.Name == "never" {
			typ = Type{Name: "never"}
			break
		}
		switch n.Operator {
		case lexer.Bang:
			c.requireCompatible(Type{Name: "bool"}, operand, n.Operand)
			typ = Type{Name: "bool"}
		case lexer.Plus, lexer.Minus:
			c.requireNumeric(operand, n.Span)
			typ = operand
		case lexer.Tilde:
			c.requireInteger(operand, n.Span)
			typ = operand
		default:
			c.error("VX-T015", "unsupported unary operator", n.Span)
			typ = Type{Name: "<error>"}
		}
	case *parser.BinaryExpr:
		leftExpected := Type{}
		if isNumeric(expected) {
			leftExpected = expected
		}
		left := c.expression(n.Left, leftExpected)
		rightExpected := left
		if left.Name == "never" {
			rightExpected = Type{}
		}
		right := c.expression(n.Right, rightExpected)
		if left.Name == "never" || right.Name == "never" && n.Operator != lexer.AndAnd && n.Operator != lexer.OrOr {
			typ = Type{Name: "never"}
			break
		}
		switch n.Operator {
		case lexer.Plus, lexer.Minus, lexer.Star, lexer.Slash, lexer.Percent:
			c.requireNumeric(left, n.Left.SourceSpan())
			c.requireCompatible(left, right, n.Right)
			typ = left
		case lexer.ShiftLeft, lexer.ShiftRight, lexer.Ampersand, lexer.Pipe, lexer.Caret:
			c.requireInteger(left, n.Left.SourceSpan())
			c.requireCompatible(left, right, n.Right)
			typ = left
		case lexer.AndAnd, lexer.OrOr:
			c.requireCompatible(Type{Name: "bool"}, left, n.Left)
			c.requireCompatible(Type{Name: "bool"}, right, n.Right)
			typ = Type{Name: "bool"}
		case lexer.EqualEqual, lexer.BangEqual:
			c.requireCompatible(left, right, n.Right)
			if left.Name != "<error>" && !c.equalityComparable(left.Name, make(map[string]bool)) {
				c.error("VX-T076", "equality is not defined for type '"+left.Name+"'", n.Span)
			}
			typ = Type{Name: "bool"}
		case lexer.Less, lexer.LessEqual, lexer.Greater, lexer.GreaterEqual:
			c.requireCompatible(left, right, n.Right)
			if !isNumeric(left) && left.Name != "char" && left.Name != "<error>" {
				c.error("VX-T029", "ordered comparison requires numeric or char operands", n.Span)
			}
			typ = Type{Name: "bool"}
		default:
			typ = Type{Name: "<error>"}
		}
	case *parser.CallExpr:
		typ = c.call(n, expected)
	case *parser.FieldExpr:
		if base, ok := n.Object.(*parser.NameExpr); ok {
			if enumName, tag, variant, found := c.enumVariantForPathExpected(base.Name+"."+n.Name, expected.Name); found {
				if c.genericVariantNeedsExpectedType(enumName, expected.Name) {
					c.error("VX-T097", "generic enum variant requires a concrete expected enum type", n.Span)
					typ = Type{Name: "<error>"}
					break
				}
				enum := c.enums[enumName]
				c.result.EnumTags[n] = tag
				if len(variant.Fields) != 0 {
					c.error("VX-T067", "enum payload variant '"+enum.Name+"."+variant.Name+"' requires constructor arguments", n.Span)
					typ = Type{Name: "<error>"}
				} else {
					typ = Type{Name: enumName}
				}
				break
			}
			if enum := c.enums[base.Name]; enum != nil {
				for tag, variant := range enum.Variants {
					if variant.Name == n.Name {
						c.result.EnumTags[n] = tag
						if len(variant.Fields) != 0 {
							c.error("VX-T067", "enum payload variant '"+enum.Name+"."+variant.Name+"' requires constructor arguments", n.Span)
							typ = Type{Name: "<error>"}
						} else {
							typ = Type{Name: enum.Name}
						}
						break
					}
				}
				if typ.Name == "" {
					c.error("VX-T066", "enum '"+enum.Name+"' has no variant '"+n.Name+"'", n.Span)
					typ = Type{Name: "<error>"}
				}
				break
			}
		}
		objectType := c.expression(n.Object, Type{})
		if strings.HasPrefix(objectType.Name, "ref mut ") {
			objectType.Name = strings.TrimPrefix(objectType.Name, "ref mut ")
			c.result.FieldDereferences[n] = true
		} else if strings.HasPrefix(objectType.Name, "ref ") {
			objectType.Name = strings.TrimPrefix(objectType.Name, "ref ")
			c.result.FieldDereferences[n] = true
		}
		if objectType.Name == "never" {
			typ = Type{Name: "never"}
			break
		}
		if parts, tuple := tupleTypeParts(objectType.Name); tuple {
			index, err := strconv.Atoi(n.Name)
			if err != nil || index < 0 || index >= len(parts) {
				c.error("VX-T016", "tuple index is outside its element range", n.Span)
				typ = Type{Name: "<error>"}
				break
			}
			c.result.FieldIndices[n] = index
			typ = Type{Name: parts[index]}
			break
		}
		structure := c.structs[objectType.Name]
		if structure == nil {
			if _, _, generic := genericTypeParts(objectType.Name); generic {
				c.instantiateGenericStruct(objectType.Name)
				structure = c.structs[objectType.Name]
			}
		}
		if structure == nil {
			if objectType.Name != "<error>" {
				c.error("VX-T016", "field access requires a struct value", n.Span)
			}
			typ = Type{Name: "<error>"}
			break
		}
		found := false
		for index, field := range structure.Fields {
			if field.Name != n.Name {
				continue
			}
			found = true
			c.result.FieldIndices[n] = index
			if c.currentModule != structure.ModulePath && !field.Public {
				c.error("VX-T055", "field '"+field.Name+"' is private in struct '"+structure.Name+"'", n.Span)
			}
			typ = Type{Name: field.Type}
			break
		}
		if !found {
			c.error("VX-T054", "struct '"+structure.Name+"' has no field '"+n.Name+"'", n.Span)
			typ = Type{Name: "<error>"}
		}
	case *parser.IndexExpr:
		objectType := c.expression(n.Object, Type{})
		indexType := c.expression(n.Index, Type{})
		if objectType.Name == "never" || indexType.Name == "never" {
			typ = Type{Name: "never"}
			break
		}
		if !isInteger(indexType) && indexType.Name != "<error>" {
			c.error("VX-T045", "array index must be an integer", n.Index.SourceSpan())
		}
		if _, elementType, ok := arrayTypeParts(objectType.Name); ok {
			typ = Type{Name: elementType}
			if value, valid, divZero := evaluateIntegerConstant(n.Index); valid && !divZero {
				arrayLength, _, _ := arrayTypeParts(objectType.Name)
				if value.Sign() < 0 || value.Cmp(big.NewInt(int64(arrayLength))) >= 0 {
					c.error("VX-T046", "constant array index is out of bounds", n.Index.SourceSpan())
				}
			}
		} else if element, _, slice := sliceTypeParts(objectType.Name); slice {
			typ = Type{Name: element}
		} else if objectType.Name == "str" {
			c.error("VX-T099", "strings cannot be indexed by integer; str is validated UTF-8 text, not a byte slice", n.Span)
			typ = Type{Name: "<error>"}
		} else if objectType.Name != "<error>" {
			c.error("VX-T017", "indexing requires a fixed-size array in this compiler stage", n.Object.SourceSpan())
			typ = Type{Name: "<error>"}
		}
	case *parser.SliceExpr:
		objectType := c.expression(n.Object, Type{})
		if objectType.Name == "never" {
			if n.Start != nil {
				c.expression(n.Start, Type{})
			}
			if n.End != nil {
				c.expression(n.End, Type{})
			}
			typ = Type{Name: "never"}
			break
		}
		elementType := ""
		arrayLength, _, isArray := arrayTypeParts(objectType.Name)
		sourceMutable := false
		if isArray {
			_, arrayElementType, _ := arrayTypeParts(objectType.Name)
			elementType = arrayElementType
			if name, named := n.Object.(*parser.NameExpr); named {
				if local := c.root.find(name.Name); local != nil {
					sourceMutable = local.mutable
				}
			}
		} else if element, mutable, slice := sliceTypeParts(objectType.Name); slice {
			elementType, sourceMutable = element, mutable
		} else if objectType.Name == "str" {
			c.error("VX-T100", "string slicing is not implemented in this compiler stage", n.Object.SourceSpan())
		} else if objectType.Name != "<error>" {
			c.error("VX-T017", "slicing requires a fixed-size array or slice", n.Object.SourceSpan())
		}
		desiredElement, desiredMutable, hasDesiredSliceType := sliceTypeParts(expected.Name)
		if isArray && hasDesiredSliceType && desiredElement == elementType {
			if desiredMutable && !sourceMutable {
				c.error("VX-T009", "mutable slice requires a mutable source", n.Object.SourceSpan())
				typ = Type{Name: "<error>"}
			} else {
				typ = expected
			}
		} else if hasDesiredSliceType && desiredElement == elementType {
			if desiredMutable && !sourceMutable {
				c.error("VX-T009", "mutable slice requires a mutable source", n.Object.SourceSpan())
				typ = Type{Name: "<error>"}
			} else {
				typ = expected
			}
		} else if sourceMutable {
			// Mutable sources produce mutable views unless an expected read-only type weakens them.
			typ = Type{Name: "[]mut " + elementType}
		}
		startType, endType := Type{Name: "int"}, Type{Name: "int"}
		if n.Start != nil {
			startType = c.expression(n.Start, Type{})
			if !isInteger(startType) && startType.Name != "<error>" {
				c.error("VX-T045", "slice start must be an integer", n.Start.SourceSpan())
			}
		}
		if n.End != nil {
			endType = c.expression(n.End, Type{})
			if !isInteger(endType) && endType.Name != "<error>" {
				c.error("VX-T045", "slice end must be an integer", n.End.SourceSpan())
			}
		}
		if isArray {
			start, startOK, startDivZero := evaluateIntegerConstant(n.Start)
			end, endOK, endDivZero := evaluateIntegerConstant(n.End)
			if n.Start == nil {
				start, startOK = big.NewInt(0), true
			}
			if n.End == nil {
				end, endOK = big.NewInt(int64(arrayLength)), true
			}
			if startOK && endOK && !startDivZero && !endDivZero && (start.Sign() < 0 || end.Sign() < 0 || start.Cmp(end) > 0 || end.Cmp(big.NewInt(int64(arrayLength))) > 0) {
				c.error("VX-T046", "constant slice range is out of bounds", n.Span)
			}
		}
		if typ.Name == "<error>" {
			// Preserve the capability diagnostic.
		} else if elementType != "" && typ.Name == "" {
			typ = Type{Name: "[]" + elementType}
		} else if elementType == "" {
			typ = Type{Name: "<error>"}
		}
	case *parser.PropagateExpr:
		source := c.expression(n.Value, Type{})
		if source.Name == "never" {
			typ = Type{Name: "never"}
			break
		}
		if c.current == nil {
			c.error("VX-T018", "error propagation is only supported inside a function", n.Span)
			typ = Type{Name: "<error>"}
			break
		}
		sourceBase, sourceArgs, sourceGeneric := genericTypeParts(source.Name)
		targetBase, targetArgs, targetGeneric := genericTypeParts(c.current.Result.Name)
		if !sourceGeneric || !targetGeneric || sourceBase != targetBase || (sourceBase != "Option" && sourceBase != "Result") {
			c.error("VX-T018", "'?' requires matching Option or Result types in the expression and function result", n.Span)
			typ = Type{Name: "<error>"}
			break
		}
		if sourceBase == "Option" && (len(sourceArgs) != 1 || len(targetArgs) != 1) {
			c.error("VX-T018", "Option propagation requires Option return type", n.Span)
			typ = Type{Name: "<error>"}
			break
		}
		if sourceBase == "Result" && (len(sourceArgs) != 2 || len(targetArgs) != 2 || sourceArgs[1] != targetArgs[1]) {
			c.error("VX-T018", "Result propagation requires the same error type as the function result", n.Span)
			typ = Type{Name: "<error>"}
			break
		}
		sourceEnum := c.enums[source.Name]
		if sourceEnum == nil {
			c.error("VX-T018", "could not resolve the propagated enum type", n.Span)
			typ = Type{Name: "<error>"}
			break
		}
		payloadType := sourceArgs[0]
		if sourceBase == "Result" && payloadType == "void" {
			// Ok(void) carries no runtime payload.
		}
		successField, failureField := 0, 0
		if len(sourceEnum.Variants[0].Fields) == 0 {
			successField = -1
		}
		if len(sourceEnum.Variants[1].Fields) == 0 {
			failureField = -1
		}
		typ = Type{Name: payloadType}
		c.result.Propagations[n] = PropagationInfo{SourceType: source.Name, TargetType: c.current.Result.Name, SuccessTag: 0, FailureTag: 1, SuccessField: successField, FailureField: failureField, PayloadType: payloadType}
		if c.validType(source.Name) && c.validType(c.current.Result.Name) {
			_ = sourceEnum
		} else {
			typ = Type{Name: "<error>"}
		}
	case *parser.CastExpr:
		from := c.expression(n.Value, Type{})
		if from.Name == "never" {
			typ = Type{Name: "never"}
			break
		}
		to := Type{Name: n.Type}
		if from.Name == "<error>" {
			typ = Type{Name: "<error>"}
			break
		}
		if !c.validType(to.Name) {
			c.error("VX-T003", "unknown or unsupported cast target type '"+to.Name+"'", n.Span)
			typ = Type{Name: "<error>"}
			break
		}
		if !isNumeric(from) || !isNumeric(to) {
			c.error("VX-T090", "numeric cast requires numeric source and target; found "+from.Name+" as "+to.Name, n.Span)
			typ = Type{Name: "<error>"}
			break
		}
		typ = to
	case *parser.MatchExpr:
		typ = c.matchExpression(n, expected)
	case *parser.BlockExpr:
		typ = c.blockExpression(n, expected)
	case *parser.IfExpr:
		typ = c.ifExpression(n, expected)
	case *parser.ClosureExpr:
		typ = c.closureExpression(n, expected)
	default:
		typ = Type{Name: "<error>"}
	}
	c.result.ExprTypes[expr] = typ
	return typ
}

func (c *checker) closureExpression(node *parser.ClosureExpr, expected Type) Type {
	diagnosticStart := len(c.diagnostics)
	expectedParameters, expectedResult, hasExpected := FunctionTypeParts(expected.Name)
	if expected.Name != "" && !hasExpected {
		c.error("VX-T027", "closure requires a function type context, found "+expected.Name, node.Span)
	}
	if hasExpected && len(expectedParameters) != len(node.Parameters) {
		c.error("VX-T020", "closure parameter count does not match its expected function type", node.Span)
	}
	parameters := make([]Type, len(node.Parameters))
	for index, parameter := range node.Parameters {
		name := parameter.Type
		if name == "" {
			if hasExpected && index < len(expectedParameters) {
				name = expectedParameters[index]
			} else {
				c.error("VX-T094", "closure parameter '"+parameter.Name+"' needs a type annotation or an expected function type", parameter.Span)
				name = "<error>"
			}
		} else if hasExpected && index < len(expectedParameters) && name != expectedParameters[index] {
			c.error("VX-T027", "closure parameter type "+name+" does not match expected type "+expectedParameters[index], parameter.Span)
		}
		if name != "<error>" && (!c.validType(name) || containsNeverStorageType(name)) {
			c.error("VX-T003", "unknown or unsupported closure parameter type '"+name+"'", parameter.Span)
		}
		parameters[index] = Type{Name: name}
	}
	c.result.ClosureParameters[node] = append([]Type(nil), parameters...)
	resultName := node.Result
	if resultName == "" {
		if hasExpected {
			resultName = expectedResult
		} else {
			resultName = "void"
		}
	} else if hasExpected && resultName != expectedResult {
		c.error("VX-T027", "closure result type "+resultName+" does not match expected type "+expectedResult, node.Span)
	}
	result := Type{Name: resultName}
	if !c.validType(resultName) || resultName != "never" && containsNeverStorageType(resultName) {
		c.error("VX-T003", "unknown or unsupported closure result type '"+resultName+"'", node.Span)
	}

	previous, previousRoot, previousLoops := c.current, c.root, c.loops
	check := &closureCheck{locals: make(map[*local]bool), captures: make(map[*local]bool), values: make(map[*local]*local)}
	c.closureChecks = append(c.closureChecks, check)
	c.current = &FunctionType{Parameters: parameters, Result: result}
	c.root = newScope(previousRoot)
	c.loops = nil
	for index, parameter := range node.Parameters {
		if _, exists := c.root.names[parameter.Name]; exists {
			c.error("VX-T002", "duplicate closure parameter '"+parameter.Name+"'", parameter.Span)
			continue
		}
		c.bindLocal(parameter.Name, parameters[index], true, parameter.Span)
	}
	returns := c.block(node.Body, false) != flowFallthrough
	if result.Name != "void" && !returns {
		c.error("VX-T004", "not all paths in closure return a value", node.Body.Span)
	}
	c.result.ClosureCaptures[node] = append([]ClosureCapture(nil), check.ordered...)
	c.root, c.current, c.loops = previousRoot, previous, previousLoops
	c.closureChecks = c.closureChecks[:len(c.closureChecks)-1]
	parametersText := make([]string, len(parameters))
	for index, parameter := range parameters {
		parametersText[index] = parameter.Name
	}
	typ := Type{Name: "fn(" + strings.Join(parametersText, ", ") + ")->" + result.Name}
	for _, diagnostic := range c.diagnostics[diagnosticStart:] {
		if diagnostic.Severity == SeverityError {
			return Type{Name: "<error>"}
		}
	}
	return typ
}

func isSliceViewExpression(expr parser.Expr) bool {
	_, ok := expr.(*parser.SliceExpr)
	return ok
}

func (c *checker) equalityComparable(name string, visiting map[string]bool) bool {
	if isInteger(Type{Name: name}) || name == "f32" || name == "f64" || name == "bool" || name == "char" || name == "str" || strings.HasPrefix(name, "ref ") || strings.HasPrefix(name, "ref mut ") {
		return true
	}
	if _, element, ok := arrayTypeParts(name); ok {
		return c.equalityComparable(element, visiting)
	}
	if parts, ok := tupleTypeParts(name); ok {
		for _, part := range parts {
			if !c.equalityComparable(part, visiting) {
				return false
			}
		}
		return true
	}
	if visiting[name] {
		return true
	}
	if structure := c.structs[name]; structure != nil {
		visiting[name] = true
		defer delete(visiting, name)
		for _, field := range structure.Fields {
			if !c.equalityComparable(field.Type, visiting) {
				return false
			}
		}
		return true
	}
	if enum := c.enums[name]; enum != nil {
		visiting[name] = true
		defer delete(visiting, name)
		for _, variant := range enum.Variants {
			for _, field := range variant.Fields {
				if !c.equalityComparable(field.Type, visiting) {
					return false
				}
			}
		}
		return true
	}
	return false
}

func (c *checker) orBindingSignature() string {
	names := make([]string, 0, len(c.root.names))
	for name := range c.root.names {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, name+":"+c.root.names[name].typ.Name)
	}
	return strings.Join(parts, ";")
}

func enumFieldByName(variant *parser.EnumVariant, name string) *parser.EnumField {
	if variant == nil {
		return nil
	}
	for i := range variant.Fields {
		if variant.Fields[i].Name == name {
			return &variant.Fields[i]
		}
	}
	return nil
}

func enumFieldIndex(variant parser.EnumVariant, name string) int {
	for index, field := range variant.Fields {
		if field.Name == name {
			return index
		}
	}
	return -1
}

func (c *checker) enumVariantForPath(path string) (string, int, *parser.EnumVariant, bool) {
	separator := strings.LastIndexByte(path, '.')
	if separator <= 0 || separator == len(path)-1 {
		return "", -1, nil, false
	}
	enumName, variantName := path[:separator], path[separator+1:]
	if base, args, generic := genericTypeParts(enumName); generic {
		if !c.instantiateGenericEnum(enumName) {
			return "", -1, nil, false
		}
		_ = base
		_ = args
	}
	enum := c.enums[enumName]
	if enum == nil {
		return "", -1, nil, false
	}
	for index := range enum.Variants {
		if enum.Variants[index].Name == variantName {
			return enumName, index, &enum.Variants[index], true
		}
	}
	return "", -1, nil, false
}

func (c *checker) enumVariantForPathExpected(path, expectedName string) (string, int, *parser.EnumVariant, bool) {
	enumName, variantName, valid := splitEnumVariantPath(path)
	if !valid {
		return "", -1, nil, false
	}
	if expectedBase, _, expectedGeneric := genericTypeParts(expectedName); expectedGeneric && expectedBase == enumName {
		if !c.instantiateGenericEnum(expectedName) {
			return "", -1, nil, false
		}
		if enum := c.enums[expectedName]; enum != nil {
			for index := range enum.Variants {
				if enum.Variants[index].Name == variantName {
					return expectedName, index, &enum.Variants[index], true
				}
			}
		}
		return "", -1, nil, false
	}
	return c.enumVariantForPath(path)
}

func (c *checker) genericVariantNeedsExpectedType(enumName, expectedName string) bool {
	enum := c.enums[enumName]
	if enum == nil || len(enum.TypeParameters) == 0 {
		return false
	}
	expectedBase, _, expectedGeneric := genericTypeParts(expectedName)
	return !expectedGeneric || expectedBase != enumName
}

func splitEnumVariantPath(path string) (enumName, variantName string, ok bool) {
	separator := strings.LastIndexByte(path, '.')
	if separator <= 0 || separator == len(path)-1 {
		return "", "", false
	}
	return path[:separator], path[separator+1:], true
}

func isPreludeEnumType(name string) bool {
	if name == "Option" || name == "Result" {
		return true
	}
	base, _, generic := genericTypeParts(name)
	return generic && (base == "Option" || base == "Result")
}

func (c *checker) requireQualifiedEnumVariant(enumName, variantName string, span source.Span) {
	if isPreludeEnumType(enumName) {
		return
	}
	qualifier := enumName
	if base, _, generic := genericTypeParts(enumName); generic {
		qualifier = base
	}
	c.error("VX-T079", "user-defined enum variant must be qualified as '"+qualifier+"."+variantName+"'", span)
}

func (c *checker) bindNamedEnumPattern(pattern *parser.StructLiteralExpr, expected Type) (string, int, *parser.EnumVariant, bool) {
	enumName, tag, variant, ok := c.enumVariantForPathExpected(pattern.Type, expected.Name)
	if !ok {
		return "", -1, nil, false
	}
	if len(variant.Fields) == 0 {
		c.error("VX-T069", "unit enum variant cannot use a named payload pattern", pattern.Span)
		return enumName, tag, variant, true
	}
	seenFields := make(map[string]bool, len(pattern.Fields))
	seenBindings := make(map[string]bool, len(pattern.Fields))
	for _, entry := range pattern.Fields {
		if seenFields[entry.Name] {
			c.error("VX-T068", "duplicate enum pattern field '"+entry.Name+"'", entry.Span)
			continue
		}
		seenFields[entry.Name] = true
		field := enumFieldByName(variant, entry.Name)
		if field == nil {
			c.error("VX-T068", "enum variant '"+pattern.Type+"' has no named field '"+entry.Name+"'", entry.Span)
			continue
		}
		fieldType := Type{Name: field.Type}
		switch value := entry.Value.(type) {
		case *parser.NameExpr:
			if value.Name == "_" {
				c.result.ExprTypes[value] = fieldType
				continue
			}
			if seenBindings[value.Name] || c.root.names[value.Name] != nil {
				c.error("VX-T070", "duplicate payload binding '"+value.Name+"'", value.Span)
				continue
			}
			seenBindings[value.Name] = true
			c.bindLocal(value.Name, fieldType, true, value.Span)
			c.result.ExprTypes[value] = fieldType
		case *parser.StructLiteralExpr:
			if enumName, tag, _, isEnum := c.enumVariantForPathExpected(value.Type, fieldType.Name); isEnum {
				if enumName != fieldType.Name {
					c.error("VX-T063", "nested enum pattern type does not match named payload field", value.Span)
					continue
				}
				c.bindNamedEnumPattern(value, fieldType)
				c.result.EnumTags[value] = tag
				c.result.ExprTypes[value] = fieldType
			} else if c.structs[value.Type] == nil || !c.bindStructPattern(value, fieldType) {
				c.error("VX-T069", "nested named payload pattern requires a struct or enum-typed field", value.Span)
			}
		case *parser.TupleExpr:
			c.bindTuplePattern(value, fieldType, false)
		case *parser.CallExpr:
			enum := c.enums[fieldType.Name]
			if enum == nil {
				if _, _, generic := genericTypeParts(fieldType.Name); generic {
					c.instantiateGenericEnum(fieldType.Name)
					enum = c.enums[fieldType.Name]
				}
			}
			variantName, qualified := "", false
			if callee, ok := value.Callee.(*parser.FieldExpr); ok {
				if base, ok := callee.Object.(*parser.NameExpr); ok {
					variantName, qualified = callee.Name, true
					_, tag, variant, valid := c.enumVariantForPathExpected(base.Name+"."+callee.Name, fieldType.Name)
					if valid && enum != nil {
						if len(variant.Fields) == 0 {
							c.error("VX-T069", "unit enum pattern must not have payload bindings", value.Span)
							continue
						}
						c.result.EnumTags[value] = tag
						c.result.ExprTypes[value] = fieldType
						c.bindPositionalEnumPayloadPatternWithSeen(value, variant, seenBindings)
						continue
					}
				}
			} else if callee, ok := value.Callee.(*parser.NameExpr); ok {
				variantName = callee.Name
			}
			matched := false
			if enum != nil {
				for tag, variant := range enum.Variants {
					if variant.Name != variantName {
						continue
					}
					if len(variant.Fields) == 0 {
						c.error("VX-T069", "unit enum pattern must not have payload bindings", value.Span)
						matched = true
						break
					}
					if !qualified {
						c.requireQualifiedEnumVariant(fieldType.Name, variant.Name, value.Callee.SourceSpan())
					}
					c.result.EnumTags[value] = tag
					c.result.ExprTypes[value] = fieldType
					c.bindPositionalEnumPayloadPatternWithSeen(value, &variant, seenBindings)
					matched = true
					break
				}
			}
			if !matched {
				c.error("VX-T069", "nested enum payload pattern must name a variant of its field type", value.Span)
			}
		case *parser.FieldExpr:
			if base, ok := value.Object.(*parser.NameExpr); ok {
				if enumName, tag, variant, valid := c.enumVariantForPathExpected(base.Name+"."+value.Name, fieldType.Name); valid && enumName == fieldType.Name && len(variant.Fields) == 0 {
					c.result.EnumTags[value] = tag
					c.result.ExprTypes[value] = fieldType
					continue
				}
			}
			c.error("VX-T069", "nested enum payload pattern must name a unit variant of its field type", value.Span)
		case *parser.LiteralExpr, *parser.UnaryExpr:
			if !isLiteralPattern(entry.Value) {
				c.error("VX-T069", "named enum payload fields must use a supported recursive pattern", entry.Value.SourceSpan())
				continue
			}
			diagnosticsBefore := len(c.diagnostics)
			actual := c.expression(entry.Value, fieldType)
			if len(c.diagnostics) == diagnosticsBefore {
				c.requireCompatible(fieldType, actual, entry.Value)
			}
		default:
			c.error("VX-T069", "named enum payload fields must use a supported recursive pattern", entry.Value.SourceSpan())
		}
	}
	for _, field := range variant.Fields {
		if field.Name == "" {
			c.error("VX-T069", "positional enum variant cannot use a named-field pattern", pattern.Span)
			break
		}
		if !seenFields[field.Name] {
			c.error("VX-T069", "missing enum pattern field '"+field.Name+"'", pattern.Span)
		}
	}
	return enumName, tag, variant, true
}

func namedEnumPatternIrrefutable(pattern *parser.StructLiteralExpr) bool {
	if pattern == nil {
		return false
	}
	for _, field := range pattern.Fields {
		switch value := field.Value.(type) {
		case *parser.NameExpr:
			continue
		case *parser.StructLiteralExpr:
			if structPatternIrrefutable(value) {
				continue
			}
		case *parser.TupleExpr:
			if tuplePatternIrrefutable(value) {
				continue
			}
		}
		return false
	}
	return true
}

func (c *checker) bindStructPattern(pattern *parser.StructLiteralExpr, valueType Type) bool {
	structure := c.structs[pattern.Type]
	if structure == nil {
		return false
	}
	c.result.ExprTypes[pattern] = valueType
	if structure.Name != valueType.Name {
		c.error("VX-T063", "struct pattern type '"+structure.Name+"' does not match scrutinee type '"+valueType.Name+"'", pattern.Span)
		return true
	}
	seenFields := make(map[string]bool, len(pattern.Fields))
	seenBindings := make(map[string]bool, len(pattern.Fields))
	for _, entry := range pattern.Fields {
		if seenFields[entry.Name] {
			c.error("VX-T053", "duplicate struct pattern field '"+entry.Name+"'", entry.Span)
			continue
		}
		seenFields[entry.Name] = true
		var field *parser.StructField
		for index := range structure.Fields {
			if structure.Fields[index].Name == entry.Name {
				field = &structure.Fields[index]
				break
			}
		}
		if field == nil {
			c.error("VX-T054", "struct '"+structure.Name+"' has no field '"+entry.Name+"'", entry.Span)
			continue
		}
		if c.currentModule != structure.ModulePath && !field.Public {
			c.error("VX-T055", "field '"+field.Name+"' is private in struct '"+structure.Name+"'", entry.Span)
		}
		if nested, isNestedPattern := entry.Value.(*parser.StructLiteralExpr); isNestedPattern {
			if !c.bindStructPattern(nested, Type{Name: field.Type}) {
				c.error("VX-T069", "nested struct pattern requires a struct-typed field", nested.Span)
			}
			continue
		}
		if nested, isTuplePattern := entry.Value.(*parser.TupleExpr); isTuplePattern {
			c.bindTuplePattern(nested, Type{Name: field.Type}, false)
			c.result.ExprTypes[nested] = Type{Name: field.Type}
			continue
		}
		if isLiteralPattern(entry.Value) {
			expected := Type{Name: field.Type}
			diagnosticsBefore := len(c.diagnostics)
			actual := c.expression(entry.Value, expected)
			if len(c.diagnostics) == diagnosticsBefore {
				c.requireCompatible(expected, actual, entry.Value)
			}
			continue
		}
		binding, isName := entry.Value.(*parser.NameExpr)
		if !isName {
			c.error("VX-T069", "struct pattern fields must bind a name, '_', or a nested struct pattern", entry.Value.SourceSpan())
			continue
		}
		if binding.Name == "_" {
			c.result.ExprTypes[binding] = Type{Name: field.Type}
			continue
		}
		if seenBindings[binding.Name] || c.root.names[binding.Name] != nil {
			c.error("VX-T070", "duplicate struct pattern binding '"+binding.Name+"'", binding.Span)
			continue
		}
		seenBindings[binding.Name] = true
		c.bindLocal(binding.Name, Type{Name: field.Type}, true, binding.Span)
		c.result.ExprTypes[binding] = Type{Name: field.Type}
		c.result.NameTargets[binding] = binding.Span
	}
	for _, field := range structure.Fields {
		if !seenFields[field.Name] {
			c.error("VX-T069", "missing struct pattern field '"+field.Name+"'", pattern.Span)
		}
	}
	return true
}

func setPatternBindingMutability(pattern parser.Expr, mutable bool, current *scope) {
	var visit func(parser.Expr)
	visit = func(item parser.Expr) {
		switch node := item.(type) {
		case *parser.NameExpr:
			if node.Name != "_" {
				if local := current.names[node.Name]; local != nil {
					local.mutable = mutable
				}
			}
		case *parser.StructLiteralExpr:
			for _, field := range node.Fields {
				visit(field.Value)
			}
		case *parser.TupleExpr:
			for _, element := range node.Elements {
				visit(element)
			}
		}
	}
	visit(pattern)
}

func tuplePatternIrrefutable(pattern *parser.TupleExpr) bool {
	for _, item := range pattern.Elements {
		switch node := item.(type) {
		case *parser.NameExpr:
		case *parser.TupleExpr:
			if !tuplePatternIrrefutable(node) {
				return false
			}
		case *parser.StructLiteralExpr:
			if !structPatternIrrefutable(node) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func structPatternIrrefutable(pattern *parser.StructLiteralExpr) bool {
	for _, field := range pattern.Fields {
		switch child := field.Value.(type) {
		case *parser.NameExpr:
		case *parser.StructLiteralExpr:
			if !structPatternIrrefutable(child) {
				return false
			}
		case *parser.TupleExpr:
			if !tuplePatternIrrefutable(child) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (c *checker) bindTuplePattern(pattern *parser.TupleExpr, valueType Type, mutable bool) bool {
	irrefutable := true
	var bind func(parser.Expr, Type)
	bind = func(item parser.Expr, typ Type) {
		switch node := item.(type) {
		case *parser.NameExpr:
			if node.Name == "_" {
				c.result.ExprTypes[node] = typ
				return
			}
			if enum := c.enums[typ.Name]; enum != nil {
				for tag, variant := range enum.Variants {
					if variant.Name == node.Name && len(variant.Fields) == 0 {
						c.requireQualifiedEnumVariant(typ.Name, variant.Name, node.Span)
						c.result.EnumTags[node] = tag
						c.result.ExprTypes[node] = typ
						irrefutable = false
						return
					}
				}
			}
			if c.root.names[node.Name] != nil {
				c.error("VX-T070", "duplicate tuple binding '"+node.Name+"'", node.Span)
				return
			}
			item := c.bindLocal(node.Name, typ, true, node.Span)
			item.mutable = mutable
			c.result.ExprTypes[node] = typ
			c.result.NameTargets[node] = node.Span
		case *parser.TupleExpr:
			parts, ok := tupleTypeParts(typ.Name)
			if !ok {
				c.error("VX-T069", "nested tuple pattern requires a tuple value", node.Span)
				return
			}
			if len(parts) != len(node.Elements) {
				c.error("VX-T069", "tuple pattern element count does not match tuple type", node.Span)
			}
			for index, child := range node.Elements {
				if index < len(parts) {
					bind(child, Type{Name: parts[index]})
				}
			}
			c.result.ExprTypes[node] = typ
		case *parser.LiteralExpr, *parser.UnaryExpr:
			if !isLiteralPattern(node) {
				c.error("VX-T069", "tuple pattern entries must use supported literals", item.SourceSpan())
				irrefutable = false
				return
			}
			diagnosticsBefore := len(c.diagnostics)
			actual := c.expression(item, typ)
			if len(c.diagnostics) == diagnosticsBefore {
				c.requireCompatible(typ, actual, item)
			}
			irrefutable = false
		case *parser.BinaryExpr:
			if node.Operator != lexer.Pipe || !c.bindLiteralOrPattern(node, typ) {
				c.error("VX-T069", "nested or-pattern alternatives must be supported literals without bindings", item.SourceSpan())
			}
			irrefutable = false
		case *parser.FieldExpr:
			if base, ok := node.Object.(*parser.NameExpr); ok {
				if enumName, tag, variant, valid := c.enumVariantForPathExpected(base.Name+"."+node.Name, typ.Name); valid && enumName == typ.Name && len(variant.Fields) == 0 {
					c.result.EnumTags[node] = tag
					c.result.ExprTypes[node] = typ
					irrefutable = false
					return
				}
			}
			c.error("VX-T069", "tuple enum pattern must name a unit variant of the element type", item.SourceSpan())
			irrefutable = false
		case *parser.CallExpr:
			enum := c.enums[typ.Name]
			variantName := ""
			if field, ok := node.Callee.(*parser.FieldExpr); ok {
				if base, ok := field.Object.(*parser.NameExpr); ok {
					if enumName, _, _, valid := c.enumVariantForPathExpected(base.Name+"."+field.Name, typ.Name); valid && enumName == typ.Name {
						variantName = field.Name
					}
				}
			} else if name, ok := node.Callee.(*parser.NameExpr); ok {
				variantName = name.Name
			}
			if enum == nil {
				if _, _, generic := genericTypeParts(typ.Name); generic {
					c.instantiateGenericEnum(typ.Name)
					enum = c.enums[typ.Name]
				}
			}
			variantIndex := -1
			if enum != nil {
				for index, variant := range enum.Variants {
					if variant.Name == variantName {
						variantIndex = index
						break
					}
				}
			}
			if variantIndex < 0 {
				c.error("VX-T069", "tuple payload pattern must name a variant of the element type", item.SourceSpan())
				irrefutable = false
				return
			}
			variant := enum.Variants[variantIndex]
			if _, unqualified := node.Callee.(*parser.NameExpr); unqualified {
				c.requireQualifiedEnumVariant(typ.Name, variant.Name, node.Callee.SourceSpan())
			}
			if len(variant.Fields) != len(node.Arguments) {
				c.error("VX-T069", "enum tuple pattern payload count does not match variant", node.Span)
			}
			for index, binding := range node.Arguments {
				if index >= len(variant.Fields) {
					continue
				}
				fieldType := Type{Name: variant.Fields[index].Type}
				bind(binding, fieldType)
			}
			c.result.EnumTags[node] = variantIndex
			c.result.ExprTypes[node] = typ
			irrefutable = false
		case *parser.StructLiteralExpr:
			if enumName, tag, _, isEnum := c.enumVariantForPathExpected(node.Type, typ.Name); isEnum {
				if enumName != typ.Name {
					c.error("VX-T063", "tuple enum pattern type does not match element type", node.Span)
					irrefutable = false
					return
				}
				c.bindNamedEnumPattern(node, typ)
				c.result.EnumTags[node] = tag
				c.result.ExprTypes[node] = typ
				irrefutable = false
				return
			}
			if !c.bindStructPattern(node, typ) {
				c.error("VX-T069", "tuple aggregate pattern type does not match element type", node.Span)
				irrefutable = false
			}
		default:
			c.error("VX-T069", "tuple binding pattern entries must be names, '_' or nested tuple patterns", item.SourceSpan())
			irrefutable = false
		}
	}
	parts, ok := tupleTypeParts(valueType.Name)
	if !ok {
		c.error("VX-T069", "tuple pattern requires a tuple value", pattern.Span)
		return false
	}
	if len(parts) != len(pattern.Elements) {
		c.error("VX-T069", "tuple pattern element count does not match tuple type", pattern.Span)
	}
	for index, item := range pattern.Elements {
		if index < len(parts) {
			bind(item, Type{Name: parts[index]})
		}
	}
	return irrefutable
}

type finiteTupleLeaf struct {
	typ     string
	choices int
}

const maxFiniteTupleAssignments = 1024

type finiteEnumState struct {
	tag          int
	boolPayloads []int // aligned with fields; -1 marks a value outside this finite domain
}

func finiteEnumStates(enum *parser.EnumDecl) ([]finiteEnumState, bool) {
	if enum == nil {
		return nil, false
	}
	states := []finiteEnumState{}
	for tag, variant := range enum.Variants {
		boolFields := 0
		for _, field := range variant.Fields {
			if field.Type == "bool" {
				boolFields++
			}
		}
		if boolFields > 10 {
			return nil, false
		}
		for combination := 0; combination < 1<<boolFields; combination++ {
			payload := make([]int, len(variant.Fields))
			boolIndex := 0
			for index, field := range variant.Fields {
				payload[index] = -1
				if field.Type == "bool" {
					payload[index] = (combination >> boolIndex) & 1
					boolIndex++
				}
			}
			states = append(states, finiteEnumState{tag: tag, boolPayloads: payload})
			if len(states) > 1024 {
				return nil, false
			}
		}
	}
	return states, len(states) != 0
}

func recordFiniteEnumPatternCoverage(c *checker, pattern parser.Expr, typ string, guarded bool, states []finiteEnumState, covered []bool) {
	if guarded || !finiteTuplePatternCoverageSupported(c, pattern, typ) {
		return
	}
	for index := range states {
		if covered[index] {
			continue
		}
		if finiteTuplePatternMatches(c, pattern, typ, []int{index}, new(int)) {
			covered[index] = true
		}
	}
}

func finiteEnumVariantCovered(tag int, states []finiteEnumState, covered []bool) bool {
	found := false
	for index, state := range states {
		if state.tag != tag {
			continue
		}
		found = true
		if index >= len(covered) || !covered[index] {
			return false
		}
	}
	return found
}

func finiteTupleAssignments(c *checker, typ string) ([][]int, bool) {
	if _, ok := tupleTypeParts(typ); !ok {
		return nil, false
	}
	leaves := []finiteTupleLeaf{}
	var flatten func(string) bool
	flatten = func(current string) bool {
		if current == "bool" {
			leaves = append(leaves, finiteTupleLeaf{typ: current, choices: 2})
			return true
		}
		parts, tuple := tupleTypeParts(current)
		if tuple {
			for _, part := range parts {
				if !flatten(part) {
					return false
				}
			}
			return true
		}
		enum := c.enums[current]
		if enum == nil {
			if _, _, generic := genericTypeParts(current); generic {
				c.instantiateGenericEnum(current)
				enum = c.enums[current]
			}
		}
		if enum == nil {
			// Non-finite leaves contribute one opaque value. Exhaustiveness can
			// still be proven when a pattern binds or ignores that value.
			leaves = append(leaves, finiteTupleLeaf{typ: current, choices: 1})
			return true
		}
		if len(enum.Variants) == 0 {
			return false
		}
		states, finite := finiteEnumStates(enum)
		if !finite {
			return false
		}
		leaves = append(leaves, finiteTupleLeaf{typ: current, choices: len(states)})
		return true
	}
	parts, _ := tupleTypeParts(typ)
	for _, part := range parts {
		if !flatten(part) {
			return nil, false
		}
	}
	count := 1
	for _, leaf := range leaves {
		if leaf.choices <= 0 || count > maxFiniteTupleAssignments/leaf.choices {
			return nil, false
		}
		count *= leaf.choices
	}
	assignments := make([][]int, 1, count)
	assignments[0] = []int{}
	for _, leaf := range leaves {
		next := make([][]int, 0, len(assignments)*leaf.choices)
		for _, prefix := range assignments {
			for choice := 0; choice < leaf.choices; choice++ {
				row := append(append([]int(nil), prefix...), choice)
				next = append(next, row)
			}
		}
		assignments = next
	}
	return assignments, true
}

func finiteTuplePatternMatches(c *checker, pattern parser.Expr, typ string, assignment []int, offset *int) bool {
	if typ == "bool" {
		choice := assignment[*offset]
		*offset++
		switch node := pattern.(type) {
		case *parser.NameExpr:
			return true
		case *parser.LiteralExpr:
			if node.Kind == lexer.True {
				return choice == 1
			}
			if node.Kind == lexer.False {
				return choice == 0
			}
		}
		return false
	}
	parts, tuple := tupleTypeParts(typ)
	if !tuple {
		enum := c.enums[typ]
		if _, _, generic := genericTypeParts(typ); generic && enum == nil {
			c.instantiateGenericEnum(typ)
			enum = c.enums[typ]
		}
		if enum == nil {
			choice := assignment[*offset]
			*offset = *offset + 1
			if choice != 0 {
				return false
			}
			switch node := pattern.(type) {
			case *parser.NameExpr:
				return true
			case *parser.StructLiteralExpr:
				return c.structs[typ] != nil && node.Type == typ
			default:
				return false
			}
		}
		tag, hasTag := c.result.EnumTags[pattern]
		if !hasTag {
			if _, binding := pattern.(*parser.NameExpr); binding {
				*offset = *offset + 1
				return true
			}
			return false
		}
		choice := assignment[*offset]
		*offset = *offset + 1
		states, finite := finiteEnumStates(enum)
		if !finite || choice < 0 || choice >= len(states) {
			return false
		}
		state := states[choice]
		matches := state.tag == tag
		if call, ok := pattern.(*parser.CallExpr); ok {
			for index, field := range call.Arguments {
				if _, binding := field.(*parser.NameExpr); binding {
					continue
				}
				literal, isLiteral := field.(*parser.LiteralExpr)
				if !isLiteral || index >= len(state.boolPayloads) || state.boolPayloads[index] < 0 {
					return false
				}
				if literal.Kind == lexer.True {
					matches = matches && state.boolPayloads[index] == 1
				} else if literal.Kind == lexer.False {
					matches = matches && state.boolPayloads[index] == 0
				} else {
					return false
				}
			}
		} else if named, ok := pattern.(*parser.StructLiteralExpr); ok {
			for _, entry := range named.Fields {
				fieldIndex := enumFieldIndex(enum.Variants[tag], entry.Name)
				if fieldIndex < 0 {
					return false
				}
				if _, binding := entry.Value.(*parser.NameExpr); binding {
					continue
				}
				literal, isLiteral := entry.Value.(*parser.LiteralExpr)
				if !isLiteral || fieldIndex >= len(state.boolPayloads) || state.boolPayloads[fieldIndex] < 0 {
					return false
				}
				if literal.Kind == lexer.True {
					matches = matches && state.boolPayloads[fieldIndex] == 1
				} else if literal.Kind == lexer.False {
					matches = matches && state.boolPayloads[fieldIndex] == 0
				} else {
					return false
				}
			}
		}
		return matches
	}
	if _, wildcard := pattern.(*parser.NameExpr); wildcard {
		width, finite := finiteTupleLeafCount(c, typ)
		if !finite {
			return false
		}
		*offset += width
		return true
	}
	node, ok := pattern.(*parser.TupleExpr)
	if !ok || len(node.Elements) != len(parts) {
		return false
	}
	for index, part := range parts {
		if !finiteTuplePatternMatches(c, node.Elements[index], part, assignment, offset) {
			return false
		}
	}
	return true
}

func finiteTupleLeafCount(c *checker, typ string) (int, bool) {
	parts, tuple := tupleTypeParts(typ)
	if !tuple {
		return 0, false
	}
	count := 0
	var visit func(string) bool
	visit = func(current string) bool {
		if current == "bool" {
			count++
			return true
		}
		children, nested := tupleTypeParts(current)
		if nested {
			for _, child := range children {
				if !visit(child) {
					return false
				}
			}
			return true
		}
		enum := c.enums[current]
		if enum == nil {
			if _, _, generic := genericTypeParts(current); generic {
				c.instantiateGenericEnum(current)
				enum = c.enums[current]
			}
		}
		if enum == nil {
			count++
			return true
		}
		if len(enum.Variants) == 0 {
			return false
		}
		count++
		return true
	}
	for _, part := range parts {
		if !visit(part) {
			return 0, false
		}
	}
	return count, true
}

func recordFiniteTupleCoverage(c *checker, pattern parser.Expr, typ string, guarded bool, assignments [][]int, covered []bool) bool {
	if guarded {
		return true
	}
	if !finiteTuplePatternCoverageSupported(c, pattern, typ) {
		return true // this pattern constrains values outside the finite constructor domain
	}
	changed := false
	for index, assignment := range assignments {
		offset := 0
		if finiteTuplePatternMatches(c, pattern, typ, assignment, &offset) {
			if covered[index] {
				continue
			}
			covered[index], changed = true, true
		}
	}
	if !changed {
		c.warning("VX-T071", "tuple pattern is unreachable because earlier arms already cover it", pattern.SourceSpan())
	}
	return changed
}

func finiteTuplePatternCoverageSupported(c *checker, pattern parser.Expr, typ string) bool {
	switch node := pattern.(type) {
	case *parser.TupleExpr:
		parts, tuple := tupleTypeParts(typ)
		if !tuple || len(parts) != len(node.Elements) {
			return false
		}
		for index, element := range node.Elements {
			if !finiteTuplePatternCoverageSupported(c, element, parts[index]) {
				return false
			}
		}
	case *parser.CallExpr:
		enum := c.enums[typ]
		if enum == nil {
			if _, _, generic := genericTypeParts(typ); generic {
				c.instantiateGenericEnum(typ)
				enum = c.enums[typ]
			}
		}
		tag, tagged := c.result.EnumTags[pattern]
		if enum == nil || !tagged || tag < 0 || tag >= len(enum.Variants) || len(node.Arguments) != len(enum.Variants[tag].Fields) {
			return false
		}
		for index, field := range node.Arguments {
			if _, binding := field.(*parser.NameExpr); binding {
				continue
			}
			literal, isLiteral := field.(*parser.LiteralExpr)
			if !isLiteral || enum.Variants[tag].Fields[index].Type != "bool" || (literal.Kind != lexer.True && literal.Kind != lexer.False) {
				return false
			}
		}
	case *parser.NameExpr:
		return true
	case *parser.LiteralExpr:
		return typ == "bool" && (node.Kind == lexer.True || node.Kind == lexer.False)
	case *parser.FieldExpr:
		_, tagged := c.result.EnumTags[pattern]
		return c.enums[typ] != nil && tagged
	case *parser.StructLiteralExpr:
		if c.enums[typ] != nil {
			tag, tagged := c.result.EnumTags[pattern]
			enum := c.enums[typ]
			if !tagged || tag < 0 || tag >= len(enum.Variants) {
				return false
			}
			for _, entry := range node.Fields {
				fieldIndex := enumFieldIndex(enum.Variants[tag], entry.Name)
				if fieldIndex < 0 {
					return false
				}
				field := enum.Variants[tag].Fields[fieldIndex]
				if _, binding := entry.Value.(*parser.NameExpr); binding {
					continue
				}
				literal, isLiteral := entry.Value.(*parser.LiteralExpr)
				if !isLiteral || field.Type != "bool" || (literal.Kind != lexer.True && literal.Kind != lexer.False) {
					return false
				}
			}
			return len(node.Fields) == len(enum.Variants[tag].Fields)
		}
		return c.structs[typ] != nil && node.Type == typ
	default:
		return false
	}
	return true
}

func tupleCoverageComplete(covered []bool) bool {
	if len(covered) == 0 {
		return false
	}
	for _, matched := range covered {
		if !matched {
			return false
		}
	}
	return true
}

func (c *checker) blockExpression(block *parser.BlockExpr, expected Type) Type {
	if block == nil {
		return Type{Name: "<error>"}
	}
	diagnosticStart := len(c.diagnostics)
	oldScope := c.root
	c.root = newScope(oldScope)
	returns := false
	for _, stmt := range block.Statements {
		if returns {
			c.error("VX-T005", "unreachable statement in expression block", stmt.SourceSpan())
		}
		if _, isBreak := stmt.(*parser.BreakStmt); isBreak {
			c.error("VX-T073", "break cannot leave a conditional expression block", stmt.SourceSpan())
		}
		if _, isContinue := stmt.(*parser.ContinueStmt); isContinue {
			c.error("VX-T073", "continue cannot leave a conditional expression block", stmt.SourceSpan())
		}
		if c.statement(stmt) != flowFallthrough {
			returns = true
		}
	}
	result := Type{Name: "<error>"}
	if block.Value == nil {
		c.error("VX-T073", "expression block requires a trailing value", block.Span)
	} else if returns {
		c.error("VX-T005", "expression block value is unreachable", block.Value.SourceSpan())
		c.expression(block.Value, Type{})
	} else {
		result = c.expression(block.Value, expected)
		if result.Name == "void" {
			c.error("VX-T073", "conditional expression block must produce a value", block.Value.SourceSpan())
			result = Type{Name: "<error>"}
		}
	}
	c.root = oldScope
	for _, diagnostic := range c.diagnostics[diagnosticStart:] {
		if diagnostic.Severity == SeverityError {
			result = Type{Name: "<error>"}
			break
		}
	}
	return result
}

func (c *checker) ifExpression(node *parser.IfExpr, expected Type) Type {
	condition := c.expression(node.Condition, Type{Name: "bool"})
	if condition.Name == "never" {
		c.blockExpression(node.Then, Type{})
		c.blockExpression(node.Else, Type{})
		return Type{Name: "never"}
	}
	c.requireCompatible(Type{Name: "bool"}, condition, node.Condition)
	before := c.initializationState()
	thenType := c.blockExpression(node.Then, expected)
	thenState := c.initializationState()
	c.restoreInitialization(before)
	elseExpected := expected
	if elseExpected.Name == "" && thenType.Name != "<error>" && thenType.Name != "never" {
		elseExpected = thenType
	}
	elseType := c.blockExpression(node.Else, elseExpected)
	elseState := c.initializationState()
	for item := range before {
		item.initialized = thenState[item] && elseState[item]
	}
	result := thenType
	switch {
	case thenType.Name == "<error>" || elseType.Name == "<error>":
		result = Type{Name: "<error>"}
	case thenType.Name == "never":
		result = elseType
	case elseType.Name == "never":
		result = thenType
	case expected.Name != "":
		result = expected
	case expected.Name == "" && thenType.Name != "":
		c.requireCompatible(thenType, elseType, node.Else.Value)
	case thenType.Name == "" && elseType.Name != "":
		result = elseType
	}
	if result.Name == "" {
		result = Type{Name: "<error>"}
	}
	return result
}

func (c *checker) matchExpression(node *parser.MatchExpr, expected Type) Type {
	valueType := c.expression(node.Value, Type{})
	if valueType.Name == "never" {
		for _, arm := range node.Arms {
			if arm.Guard != nil {
				c.expression(arm.Guard, Type{Name: "bool"})
			}
			c.expression(arm.Value, Type{})
		}
		return Type{Name: "never"}
	}
	if _, _, generic := genericTypeParts(valueType.Name); generic {
		c.instantiateGenericEnum(valueType.Name)
	}
	enum := c.enums[valueType.Name]
	literalMatch := supportsLiteralMatch(valueType)
	seen := make(map[int]bool)
	finiteEnumAssignments, finiteEnum := finiteEnumStates(enum)
	finiteEnumCoverage := make([]bool, len(finiteEnumAssignments))
	seenPayloadPatterns := make(map[int]map[string]bool)
	payloadBoolCoverage := make(map[int]map[int]map[string]bool)
	seenLiterals := make(map[string]bool)
	seenBools := make(map[string]bool)
	hasCatchAll := false
	resultType := expected
	hasCompletingArm := false
	coveragePatterns := make([]parser.Expr, len(node.Arms))
	coverageGuards := make([]bool, len(node.Arms))
	for index, arm := range node.Arms {
		coveragePatterns[index], coverageGuards[index] = arm.Pattern, arm.Guard != nil
	}
	coverage := c.analyzeMatchCoverage(valueType.Name, coveragePatterns, coverageGuards)
	checkRangeOverlapWarningsExpr(c, node.Arms)
	orBindingSets := make(map[parser.Expr]string)
	beforeArms := c.initializationState()
	armStates := make([]map[*local]bool, 0, len(node.Arms))
	if len(node.Arms) == 0 {
		c.error("VX-T065", "match expression must have at least one arm", node.Span)
		resultType = Type{Name: "<error>"}
	}
	for armIndex, arm := range node.Arms {
		// Every arm starts from the state that was established before the
		// match. A write on one alternative must not leak into the next.
		c.restoreInitialization(beforeArms)
		diagnosticsBeforeArm := len(c.diagnostics)
		oldScope := c.root
		c.root = newScope(oldScope)
		patternType := Type{}
		tag := -1
		var variant *parser.EnumVariant
		enumName := ""
		payloadInfo := enumPayloadPatternInfo{Irrefutable: true, BoolField: -1}
		catchAll := false
		findVariant := func(name string) {
			if enum == nil {
				return
			}
			enumName = valueType.Name
			for index := range enum.Variants {
				if enum.Variants[index].Name == name {
					tag, variant = index, &enum.Variants[index]
					return
				}
			}
		}
		bindPayloads := func(pattern *parser.CallExpr) {
			if variant == nil {
				return
			}
			if len(variant.Fields) == 0 {
				c.error("VX-T069", "unit enum pattern must not have payload bindings", pattern.Span)
				return
			}
			payloadInfo = c.bindPositionalEnumPayloadPattern(pattern, variant)
		}
		switch pattern := arm.Pattern.(type) {
		case *parser.NameExpr:
			if pattern.Name != "_" {
				findVariant(pattern.Name)
			}
			if variant == nil {
				catchAll = true
				if pattern.Name != "_" {
					c.bindLocal(pattern.Name, valueType, true, pattern.Span)
				}
			} else if len(variant.Fields) != 0 {
				c.error("VX-T069", "payload variant pattern must bind its fields or use '_'", pattern.Span)
			}
		case *parser.FieldExpr:
			if base, ok := pattern.Object.(*parser.NameExpr); ok {
				if resolvedName, resolvedTag, resolvedVariant, valid := c.enumVariantForPathExpected(base.Name+"."+pattern.Name, valueType.Name); valid {
					enumName, tag, variant = resolvedName, resolvedTag, resolvedVariant
				}
			}
		case *parser.CallExpr:
			if field, ok := pattern.Callee.(*parser.FieldExpr); ok {
				if base, named := field.Object.(*parser.NameExpr); named {
					if resolvedName, resolvedTag, resolvedVariant, valid := c.enumVariantForPathExpected(base.Name+"."+field.Name, valueType.Name); valid {
						enumName, tag, variant = resolvedName, resolvedTag, resolvedVariant
					}
				}
			} else if name, ok := pattern.Callee.(*parser.NameExpr); ok {
				findVariant(name.Name)
			}
			bindPayloads(pattern)
		case *parser.StructLiteralExpr:
			var isEnumVariant bool
			enumName, tag, variant, isEnumVariant = c.bindNamedEnumPattern(pattern, valueType)
			if !isEnumVariant && c.bindStructPattern(pattern, valueType) {
				catchAll = structPatternIrrefutable(pattern)
				patternType = valueType
				c.result.ExprTypes[pattern] = valueType
			}
		case *parser.TupleExpr:
			catchAll = c.bindTuplePattern(pattern, valueType, false)
			patternType = valueType
			c.result.ExprTypes[pattern] = valueType
		}
		if variant != nil {
			if _, unqualified := arm.Pattern.(*parser.NameExpr); unqualified {
				c.requireQualifiedEnumVariant(enumName, variant.Name, arm.Pattern.SourceSpan())
			} else if call, isCall := arm.Pattern.(*parser.CallExpr); isCall {
				if _, unqualified := call.Callee.(*parser.NameExpr); unqualified {
					c.requireQualifiedEnumVariant(enumName, variant.Name, call.Callee.SourceSpan())
				}
			}
		}
		coverageUnreachable := coverage.unreachable[armIndex]
		if _, isRange := arm.Pattern.(*parser.RangePattern); isRange {
			coverageUnreachable = false
		}
		if arm.OrGroup {
			signature := c.orBindingSignature()
			if previous, exists := orBindingSets[arm.Value]; exists && previous != signature {
				c.error("VX-T075", "or-pattern alternatives must bind the same names with the same types", arm.Pattern.SourceSpan())
				resultType = Type{Name: "<error>"}
			} else {
				orBindingSets[arm.Value] = signature
			}
		}
		if arm.Guard != nil {
			guard := c.expression(arm.Guard, Type{Name: "bool"})
			c.requireCompatible(Type{Name: "bool"}, guard, arm.Guard)
		}
		if variant != nil {
			patternType = Type{Name: enumName}
			c.result.EnumTags[arm.Pattern] = tag
			c.result.ExprTypes[arm.Pattern] = patternType
		} else if rangePattern, isRange := arm.Pattern.(*parser.RangePattern); isRange {
			patternType = c.checkIntegerRangePattern(rangePattern, valueType)
		} else if _, tuple := arm.Pattern.(*parser.TupleExpr); tuple {
			patternType = valueType
		} else if _, structPattern := arm.Pattern.(*parser.StructLiteralExpr); structPattern && c.structs[arm.Pattern.(*parser.StructLiteralExpr).Type] != nil {
			patternType = valueType
		} else if !catchAll {
			patternType = c.expression(arm.Pattern, valueType)
			if isLiteralPattern(arm.Pattern) && literalMatch && patternType.Name == valueType.Name {
				if arm.Guard == nil {
					if key, ok := literalPatternKey(arm.Pattern, valueType); ok {
						if seenLiterals[key] {
							c.warning("VX-T064", "duplicate literal match arm", arm.Pattern.SourceSpan())
							resultType = Type{Name: "<error>"}
						}
						seenLiterals[key] = true
						if valueType.Name == "bool" {
							seenBools[key] = true
						}
					}
				}
			} else if _, structPattern := arm.Pattern.(*parser.StructLiteralExpr); structPattern {
				// Named struct patterns are checked by bindStructPattern above.
			} else if patternType.Name != "<error>" {
				c.error("VX-T063", "match arm must be a supported literal, enum variant or binding", arm.Pattern.SourceSpan())
				resultType = Type{Name: "<error>"}
			} else {
				resultType = Type{Name: "<error>"}
			}
		}
		if variant != nil {
			if enum != nil && patternType.Name != enum.Name {
				c.error("VX-T063", "match arm variant belongs to a different enum", arm.Pattern.SourceSpan())
				resultType = Type{Name: "<error>"}
			}
			_, payloadCall := arm.Pattern.(*parser.CallExpr)
			if coverageUnreachable && seen[tag] && arm.Guard == nil && (!payloadCall || payloadInfo.LiteralCount == 0) {
				c.warning("VX-T064", "duplicate enum match arm", arm.Pattern.SourceSpan())
			}
			if arm.Guard == nil {
				if finiteEnum {
					recordFiniteEnumPatternCoverage(c, arm.Pattern, valueType.Name, false, finiteEnumAssignments, finiteEnumCoverage)
					for coveredTag := range enum.Variants {
						if finiteEnumVariantCovered(coveredTag, finiteEnumAssignments, finiteEnumCoverage) {
							seen[coveredTag] = true
						}
					}
				}
				if pattern, ok := arm.Pattern.(*parser.CallExpr); ok && len(variant.Fields) != 0 {
					complete, duplicate := recordEnumPayloadCoverage(tag, payloadInfo, seenPayloadPatterns, payloadBoolCoverage)
					if duplicate {
						c.warning("VX-T064", "duplicate payload literal match arm", pattern.Span)
					}
					if complete {
						seen[tag] = true
					}
				} else if pattern, named := arm.Pattern.(*parser.StructLiteralExpr); named {
					if !finiteEnum && namedEnumPatternIrrefutable(pattern) {
						seen[tag] = true
					}
				} else {
					seen[tag] = true
				}
			}
		}
		specificCoverageWarning := false
		for _, diagnostic := range c.diagnostics[diagnosticsBeforeArm:] {
			specificCoverageWarning = specificCoverageWarning || diagnostic.Code == "VX-T064"
		}
		wildcardArm, isNamePattern := arm.Pattern.(*parser.NameExpr)
		if coverageUnreachable && (!catchAll || (isNamePattern && wildcardArm.Name == "_")) && !specificCoverageWarning {
			c.warning("VX-T071", "match arm is unreachable because earlier unguarded patterns cover it", arm.Pattern.SourceSpan())
		}
		if catchAll && arm.Guard == nil {
			hasCatchAll = true
		}
		want := resultType
		if want.Name == "<error>" {
			want = Type{}
		}
		actual := c.expression(arm.Value, want)
		if actual.Name == "void" {
			c.error("VX-T072", "match expression arms must produce a value", arm.Value.SourceSpan())
			actual = Type{Name: "<error>"}
		}
		if actual.Name != "never" {
			if actual.Name != "<error>" {
				hasCompletingArm = true
			}
			if resultType.Name == "" {
				resultType = actual
			} else {
				c.requireCompatible(resultType, actual, arm.Value)
				if actual.Name == "<error>" {
					resultType = Type{Name: "<error>"}
				}
			}
		}
		if !coverageUnreachable && actual.Name != "never" {
			armStates = append(armStates, c.initializationState())
		}
		c.root = oldScope
	}
	// A value after the match is definitely initialized only when every arm
	// that can complete establishes it. Only locals that existed before the
	// match can be visible after the arm scopes are removed.
	for item := range beforeArms {
		initialized := len(armStates) != 0
		for _, state := range armStates {
			initialized = initialized && state[item]
		}
		item.initialized = initialized
	}
	_, tupleMatch := tupleTypeParts(valueType.Name)
	integerMatch := integerBits(valueType.Name) != 0
	hasCatchAll = coverage.exhaustive
	if tupleMatch && !hasCatchAll {
		c.error("VX-T065", "non-exhaustive tuple match; add an irrefutable tuple binding or wildcard", node.Span)
		resultType = Type{Name: "<error>"}
	} else if enum != nil && !hasCatchAll {
		hasNestedConstructor := false
		for _, arm := range node.Arms {
			hasNestedConstructor = hasNestedConstructor || containsNestedEnumConstructor(arm.Pattern, false)
		}
		reportedMissing, missingNestedCase := false, false
		for tag, variant := range enum.Variants {
			if !seen[tag] {
				if hasNestedConstructor && c.hasTopLevelEnumTag(coveragePatterns, tag) {
					missingNestedCase = true
					continue
				}
				c.error("VX-T065", "non-exhaustive match; missing '"+enum.Name+"."+variant.Name+"'", node.Span)
				reportedMissing = true
				resultType = Type{Name: "<error>"}
			}
		}
		if missingNestedCase || (!reportedMissing && hasNestedConstructor) {
			c.error("VX-T065", "non-exhaustive match; add a missing nested payload case or wildcard", node.Span)
			resultType = Type{Name: "<error>"}
		}
	} else if enum == nil && integerMatch && !hasCatchAll && hasIntegerRangePatternsExpr(node.Arms) {
		c.error("VX-T065", "non-exhaustive integer match; add a wildcard or binding arm", node.Span)
		resultType = Type{Name: "<error>"}
	} else if enum == nil && literalMatch && !hasCatchAll {
		if valueType.Name == "bool" {
			for _, key := range []string{"bool:false", "bool:true"} {
				if !seenBools[key] {
					c.error("VX-T065", "non-exhaustive match; missing '"+strings.TrimPrefix(key, "bool:")+"'", node.Span)
					resultType = Type{Name: "<error>"}
				}
			}
		} else {
			c.error("VX-T065", "non-exhaustive match; add a wildcard or binding arm", node.Span)
			resultType = Type{Name: "<error>"}
		}
	} else if enum == nil && c.structs[valueType.Name] != nil && !hasCatchAll {
		c.error("VX-T065", "non-exhaustive match; add a wildcard or unguarded struct pattern", node.Span)
		resultType = Type{Name: "<error>"}
	}
	if resultType.Name == "" && hasCompletingArm {
		resultType = Type{Name: "<error>"}
	} else if resultType.Name == "" || !hasCompletingArm && resultType.Name != "<error>" {
		resultType = Type{Name: "never"}
	}
	return resultType
}

// containsManagedReference reports whether a value contains a GC-visible handle.
func (c *checker) containsManagedReference(name string, seen map[string]bool) bool {
	if strings.HasPrefix(name, "ref ") || strings.HasPrefix(name, "[]") || name == "str" {
		return true
	}
	if _, element, ok := arrayTypeParts(name); ok {
		return c.containsManagedReference(element, seen)
	}
	structure := c.structs[name]
	if structure == nil || seen[name] {
		return false
	}
	seen[name] = true
	for _, field := range structure.Fields {
		if c.containsManagedReference(field.Type, seen) {
			return true
		}
	}
	return false
}

func (c *checker) call(call *parser.CallExpr, expected Type) Type {
	if name, ok := call.Callee.(*parser.NameExpr); ok {
		enum := c.enums[expected.Name]
		if enum == nil {
			if _, _, generic := genericTypeParts(expected.Name); generic {
				c.instantiateGenericEnum(expected.Name)
				enum = c.enums[expected.Name]
			}
		}
		if enum != nil {
			for tag, variant := range enum.Variants {
				if variant.Name != name.Name {
					continue
				}
				c.requireQualifiedEnumVariant(expected.Name, variant.Name, name.Span)
				c.result.EnumTags[call] = tag
				unitVoid := false
				if base, args, generic := genericTypeParts(expected.Name); generic && len(call.Arguments) == 1 && ((base == "Result" && len(args) == 2 && (args[0] == "void" && variant.Name == "Ok" || args[1] == "void" && variant.Name == "Err")) || (base == "Option" && len(args) == 1 && args[0] == "void" && variant.Name == "Some")) {
					_, unitVoid = call.Arguments[0].(*parser.UnitExpr)
				}
				if !unitVoid && len(call.Arguments) != len(variant.Fields) {
					c.error("VX-T067", "enum variant '"+enum.Name+"."+variant.Name+"' expects a different number of payload values", call.Span)
				}
				diverges := false
				for i, arg := range call.Arguments {
					if unitVoid && i == 0 {
						c.expression(arg, Type{Name: "void"})
						continue
					}
					want := Type{}
					if i < len(variant.Fields) {
						want = Type{Name: variant.Fields[i].Type}
					}
					got := c.expression(arg, want)
					c.requireCompatible(want, got, arg)
					diverges = diverges || got.Name == "never"
				}
				if diverges {
					return Type{Name: "never"}
				}
				return expected
			}
		}
		if local := c.root.find(name.Name); local != nil {
			local = c.closureLocal(name.Name, local)
			c.result.NameTargets[name] = local.span
			if !local.initialized {
				c.error("VX-T014", "binding '"+name.Name+"' may be uninitialized", name.Span)
			}
			c.result.ExprTypes[name] = local.typ
			return c.indirectCall(call, local.typ)
		}
		fn, exists := c.functions[name.Name]
		if !exists {
			if name.Name == "checked_cast" {
				return c.checkedCastCall(call, expected)
			}
			c.error("VX-T019", "unknown function '"+name.Name+"'", name.Span)
			for _, arg := range call.Arguments {
				c.expression(arg, Type{})
			}
			return Type{Name: "<error>"}
		}
		if len(fn.TypeParameters) != 0 {
			result := c.genericFunctionCall(call, fn, expected)
			return result
		}
		if len(call.TypeArguments) != 0 {
			c.error("VX-T023", "explicit type arguments require a generic function", call.Span)
		}
		if c.checkArguments(call.Arguments, fn.Parameters, call.Span) {
			return Type{Name: "never"}
		}
		c.result.CallTargets[call] = name.Name
		return fn.Result
	}
	if field, ok := call.Callee.(*parser.FieldExpr); ok {
		if base, ok := field.Object.(*parser.NameExpr); ok {
			if enumName, _, _, ok := c.enumVariantForPathExpected(base.Name+"."+field.Name, expected.Name); ok {
				if c.genericVariantNeedsExpectedType(enumName, expected.Name) {
					c.error("VX-T097", "generic enum variant requires a concrete expected enum type", field.Span)
					for _, argument := range call.Arguments {
						c.expression(argument, Type{})
					}
					return Type{Name: "<error>"}
				}
				enum := c.enums[enumName]
				for tag, variant := range enum.Variants {
					if variant.Name != field.Name {
						continue
					}
					c.result.EnumTags[field] = tag
					if len(call.Arguments) != len(variant.Fields) {
						c.error("VX-T067", "enum variant '"+enum.Name+"."+variant.Name+"' expects a different number of payload values", call.Span)
					}
					diverges := false
					for index, argument := range call.Arguments {
						want := Type{}
						if index < len(variant.Fields) {
							want = Type{Name: variant.Fields[index].Type}
						}
						got := c.expression(argument, want)
						c.requireCompatible(want, got, argument)
						diverges = diverges || got.Name == "never"
					}
					if diverges {
						return Type{Name: "never"}
					}
					return Type{Name: enumName}
				}
				c.error("VX-T066", "enum '"+enum.Name+"' has no variant '"+field.Name+"'", field.Span)
				for _, argument := range call.Arguments {
					c.expression(argument, Type{})
				}
				return Type{Name: "<error>"}
			}
		}
		if base, ok := field.Object.(*parser.NameExpr); ok && c.cryptoAliases[base.Span.File][base.Name] {
			if c.ioUsed == nil {
				c.ioUsed = make(map[string]map[string]bool)
			}
			used := c.ioUsed[base.Span.File]
			if used == nil {
				used = make(map[string]bool)
				c.ioUsed[base.Span.File] = used
			}
			used[base.Name] = true
			if field.Name != "random_bytes" {
				c.error("VX-T024", "unsupported std.crypto operation '"+field.Name+"'", field.Span)
				for _, argument := range call.Arguments {
					c.expression(argument, Type{})
				}
				return Type{Name: "<error>"}
			}
			if len(call.Arguments) != 1 {
				c.error("VX-T020", "crypto.random_bytes expects one mutable byte slice argument", call.Span)
				for _, argument := range call.Arguments {
					c.expression(argument, Type{})
				}
				return Type{Name: "<error>"}
			}
			actual := c.expression(call.Arguments[0], Type{})
			if actual.Name == "never" {
				return Type{Name: "never"}
			}
			if actual.Name != "[]mut u8" && actual.Name != "<error>" {
				c.error("VX-T021", "crypto.random_bytes requires an explicit mutable byte slice (for example, buffer[..])", call.Arguments[0].SourceSpan())
				return Type{Name: "<error>"}
			}
			resultType := "Result<void, i32>"
			if !c.instantiateGenericEnum(resultType) {
				c.error("VX-T080", "could not instantiate std.crypto random result type", call.Span)
				return Type{Name: "<error>"}
			}
			c.result.CallTargets[call] = "crypto.random_bytes"
			return Type{Name: resultType}
		}
		if base, ok := field.Object.(*parser.NameExpr); ok && c.fsAliases[base.Span.File][base.Name] {
			if c.ioUsed == nil {
				c.ioUsed = make(map[string]map[string]bool)
			}
			used := c.ioUsed[base.Span.File]
			if used == nil {
				used = make(map[string]bool)
				c.ioUsed[base.Span.File] = used
			}
			used[base.Name] = true
			if field.Name == "remove_file" {
				if len(call.Arguments) != 1 {
					c.error("VX-T020", "fs.remove_file expects one byte path", call.Span)
					for _, argument := range call.Arguments {
						c.expression(argument, Type{})
					}
					return Type{Name: "<error>"}
				}
				pathType := c.expression(call.Arguments[0], Type{})
				if pathType.Name == "never" {
					return Type{Name: "never"}
				}
				c.requireCompatible(Type{Name: "[]u8"}, pathType, call.Arguments[0])
				resultType := "Result<void, i32>"
				if !c.instantiateGenericEnum(resultType) {
					c.error("VX-T080", "could not instantiate std.fs remove result type", call.Span)
					return Type{Name: "<error>"}
				}
				c.result.CallTargets[call] = "fs.remove_file"
				return Type{Name: resultType}
			}
			if field.Name == "write_file" {
				if len(call.Arguments) != 2 {
					c.error("VX-T020", "fs.write_file expects a byte path and byte contents", call.Span)
					for _, argument := range call.Arguments {
						c.expression(argument, Type{})
					}
					return Type{Name: "<error>"}
				}
				for _, argument := range call.Arguments {
					argumentType := c.expression(argument, Type{})
					if argumentType.Name == "never" {
						return Type{Name: "never"}
					}
					c.requireCompatible(Type{Name: "[]u8"}, argumentType, argument)
				}
				resultType := "Result<void, i32>"
				if !c.instantiateGenericEnum(resultType) {
					c.error("VX-T080", "could not instantiate std.fs write result type", call.Span)
					return Type{Name: "<error>"}
				}
				c.result.CallTargets[call] = "fs.write_file"
				return Type{Name: resultType}
			}
			if field.Name != "read_file" {
				c.error("VX-T024", "unsupported std.fs operation '"+field.Name+"'", field.Span)
				for _, argument := range call.Arguments {
					c.expression(argument, Type{})
				}
				return Type{Name: "<error>"}
			}
			if len(call.Arguments) != 2 {
				c.error("VX-T020", "fs.read_file expects a byte path and a u64 size limit", call.Span)
				for _, argument := range call.Arguments {
					c.expression(argument, Type{})
				}
				return Type{Name: "<error>"}
			}
			pathType := c.expression(call.Arguments[0], Type{})
			if pathType.Name == "never" {
				return Type{Name: "never"}
			}
			c.requireCompatible(Type{Name: "[]u8"}, pathType, call.Arguments[0])
			limitType := c.expression(call.Arguments[1], Type{Name: "u64"})
			if limitType.Name == "never" {
				return Type{Name: "never"}
			}
			c.requireCompatible(Type{Name: "u64"}, limitType, call.Arguments[1])
			resultType := "Result<[]u8, i32>"
			if !c.instantiateGenericEnum(resultType) {
				c.error("VX-T080", "could not instantiate std.fs read result type", call.Span)
				return Type{Name: "<error>"}
			}
			c.result.CallTargets[call] = "fs.read_file"
			return Type{Name: resultType}
		}
		if base, ok := field.Object.(*parser.NameExpr); ok && c.osAliases[base.Span.File][base.Name] {
			if c.ioUsed == nil {
				c.ioUsed = make(map[string]map[string]bool)
			}
			used := c.ioUsed[base.Span.File]
			if used == nil {
				used = make(map[string]bool)
				c.ioUsed[base.Span.File] = used
			}
			used[base.Name] = true
			switch field.Name {
			case "argument_count":
				if len(call.Arguments) != 0 {
					c.error("VX-T020", "std.os.argument_count expects no arguments", call.Span)
					for _, argument := range call.Arguments {
						c.expression(argument, Type{})
					}
					return Type{Name: "<error>"}
				}
				c.result.CallTargets[call] = "os.argument_count"
				return Type{Name: "u64"}
			case "argument":
				if len(call.Arguments) != 1 {
					c.error("VX-T020", "std.os.argument expects one u64 index", call.Span)
					for _, argument := range call.Arguments {
						c.expression(argument, Type{})
					}
					return Type{Name: "<error>"}
				}
				actual := c.expression(call.Arguments[0], Type{Name: "u64"})
				if actual.Name == "never" {
					return Type{Name: "never"}
				}
				c.requireCompatible(Type{Name: "u64"}, actual, call.Arguments[0])
				resultType := "Option<[]u8>"
				if !c.instantiateGenericEnum(resultType) {
					c.error("VX-T080", "could not instantiate std.os argument option type", call.Span)
					return Type{Name: "<error>"}
				}
				c.result.CallTargets[call] = "os.argument"
				return Type{Name: resultType}
			case "environment":
				if len(call.Arguments) != 1 {
					c.error("VX-T020", "std.os.environment expects one byte slice name", call.Span)
					for _, argument := range call.Arguments {
						c.expression(argument, Type{})
					}
					return Type{Name: "<error>"}
				}
				actual := c.expression(call.Arguments[0], Type{Name: "[]u8"})
				if actual.Name == "never" {
					return Type{Name: "never"}
				}
				c.requireCompatible(Type{Name: "[]u8"}, actual, call.Arguments[0])
				resultType := "Option<[]u8>"
				if !c.instantiateGenericEnum(resultType) {
					c.error("VX-T080", "could not instantiate std.os environment option type", call.Span)
					return Type{Name: "<error>"}
				}
				c.result.CallTargets[call] = "os.environment"
				return Type{Name: resultType}
			default:
				c.error("VX-T024", "unsupported std.os operation '"+field.Name+"'", field.Span)
				for _, argument := range call.Arguments {
					c.expression(argument, Type{})
				}
				return Type{Name: "<error>"}
			}
		}
		if base, ok := field.Object.(*parser.NameExpr); ok && c.ioAliases[base.Span.File][base.Name] && field.Name == "read_some" {
			if c.ioUsed == nil {
				c.ioUsed = make(map[string]map[string]bool)
			}
			used := c.ioUsed[base.Span.File]
			if used == nil {
				used = make(map[string]bool)
				c.ioUsed[base.Span.File] = used
			}
			used[base.Name] = true
			if len(call.Arguments) != 1 {
				c.error("VX-T020", "io.read_some expects one mutable byte slice argument", call.Span)
				for _, argument := range call.Arguments {
					c.expression(argument, Type{})
				}
				return Type{Name: "<error>"}
			}
			actual := c.expression(call.Arguments[0], Type{})
			if actual.Name == "never" {
				return Type{Name: "never"}
			}
			if actual.Name != "[]mut u8" && actual.Name != "<error>" {
				c.error("VX-T021", "io.read_some requires an explicit mutable byte slice (for example, buffer[..])", call.Arguments[0].SourceSpan())
				return Type{Name: "<error>"}
			}
			resultType := "Result<u64, i32>"
			if !c.instantiateGenericEnum(resultType) {
				c.error("VX-T080", "could not instantiate std.io read result type", call.Span)
				return Type{Name: "<error>"}
			}
			c.result.CallTargets[call] = "io.read_some"
			return Type{Name: resultType}
		}
		if base, ok := field.Object.(*parser.NameExpr); ok && c.ioAliases[base.Span.File][base.Name] && (field.Name == "write_all" || field.Name == "write_all_stderr" || field.Name == "write_all_bytes") {
			if c.ioUsed == nil {
				c.ioUsed = make(map[string]map[string]bool)
			}
			used := c.ioUsed[base.Span.File]
			if used == nil {
				used = make(map[string]bool)
				c.ioUsed[base.Span.File] = used
			}
			used[base.Name] = true
			if len(call.Arguments) != 1 {
				argumentDescription := "byte slice"
				if field.Name != "write_all_bytes" {
					argumentDescription = "string"
				}
				c.error("VX-T020", "io."+field.Name+" expects one "+argumentDescription+" argument", call.Span)
			}
			for _, arg := range call.Arguments {
				want := "str"
				expected := Type{}
				if field.Name == "write_all_bytes" {
					want = "[]u8"
					if _, isExplicitRange := arg.(*parser.SliceExpr); isExplicitRange {
						expected = Type{Name: want}
					}
				}
				actual := c.expression(arg, expected)
				if actual.Name == "never" {
					return Type{Name: "never"}
				}
				if actual.Name != want && actual.Name != "<error>" {
					c.error("VX-T021", "io."+field.Name+" requires a "+want+" argument", arg.SourceSpan())
				}
			}
			c.result.CallTargets[call] = "io." + field.Name
			return Type{Name: "Result<void, i32>"}
		}
		if base, ok := field.Object.(*parser.NameExpr); ok && c.ioAliases[base.Span.File][base.Name] && field.Name == "println" {
			if c.ioUsed == nil {
				c.ioUsed = make(map[string]map[string]bool)
			}
			used := c.ioUsed[base.Span.File]
			if used == nil {
				used = make(map[string]bool)
				c.ioUsed[base.Span.File] = used
			}
			used[base.Name] = true
			if len(call.Arguments) != 1 {
				c.error("VX-T020", "io.println expects one argument", call.Span)
			}
			for _, arg := range call.Arguments {
				t := c.expression(arg, Type{})
				if t.Name == "never" {
					return Type{Name: "never"}
				}
				if t.Name != "str" && t.Name != "bool" && t.Name != "char" && !isInteger(t) && t.Name != "f32" && t.Name != "f64" {
					c.error("VX-T021", "io.println supports str and primitive numeric, boolean, and character values", arg.SourceSpan())
				}
			}
			return Type{Name: "void"}
		}
		if base, ok := field.Object.(*parser.NameExpr); ok && c.mathAliases[base.Span.File][base.Name] {
			if c.ioUsed == nil {
				c.ioUsed = make(map[string]map[string]bool)
			}
			used := c.ioUsed[base.Span.File]
			if used == nil {
				used = make(map[string]bool)
				c.ioUsed[base.Span.File] = used
			}
			used[base.Name] = true
			mode, supported := stdMathOperation(field.Name)
			if !supported {
				c.error("VX-T024", "unsupported std.math operation '"+field.Name+"'", field.Span)
				for _, argument := range call.Arguments {
					c.expression(argument, Type{})
				}
				return Type{Name: "<error>"}
			}
			if len(call.Arguments) != 2 {
				c.error("VX-T020", "std.math."+field.Name+" expects two integer arguments of the same type", call.Span)
			}
			leftType := Type{Name: "<error>"}
			if len(call.Arguments) > 0 {
				leftType = c.expression(call.Arguments[0], Type{})
			}
			if leftType.Name == "never" {
				return Type{Name: "never"}
			}
			if !isInteger(leftType) && leftType.Name != "<error>" {
				c.error("VX-T021", "std.math."+field.Name+" requires integer operands", call.Arguments[0].SourceSpan())
			}
			for index := 1; index < len(call.Arguments); index++ {
				want := Type{}
				if leftType.Name != "<error>" {
					want = leftType
				}
				got := c.expression(call.Arguments[index], want)
				if got.Name == "never" {
					return Type{Name: "never"}
				}
				if leftType.Name != "<error>" {
					c.requireCompatible(leftType, got, call.Arguments[index])
				}
				if !isInteger(got) && got.Name != "<error>" {
					c.error("VX-T021", "std.math."+field.Name+" requires integer operands", call.Arguments[index].SourceSpan())
				}
			}
			if !isInteger(leftType) {
				return Type{Name: "<error>"}
			}
			if mode == "checked" {
				optionType := "Option<" + leftType.Name + ">"
				if !c.instantiateGenericEnum(optionType) {
					c.error("VX-T080", "could not instantiate checked arithmetic result type '"+optionType+"'", call.Span)
					return Type{Name: "<error>"}
				}
				c.result.CallTargets[call] = "math." + field.Name
				return Type{Name: optionType}
			}
			c.result.CallTargets[call] = "math." + field.Name
			return leftType
		}

		if base, ok := field.Object.(*parser.NameExpr); ok && c.textAliases[base.Span.File][base.Name] {
			if c.ioUsed == nil {
				c.ioUsed = make(map[string]map[string]bool)
			}
			used := c.ioUsed[base.Span.File]
			if used == nil {
				used = make(map[string]bool)
				c.ioUsed[base.Span.File] = used
			}
			used[base.Name] = true
			if field.Name != "byte_length" {
				c.error("VX-T024", "unsupported std.text operation '"+field.Name+"'", field.Span)
				for _, argument := range call.Arguments {
					c.expression(argument, Type{})
				}
				return Type{Name: "<error>"}
			}
			if len(call.Arguments) != 1 {
				c.error("VX-T020", "std.text.byte_length expects one str argument", call.Span)
				for _, argument := range call.Arguments {
					c.expression(argument, Type{})
				}
				return Type{Name: "<error>"}
			}
			actual := c.expression(call.Arguments[0], Type{Name: "str"})
			if actual.Name == "never" {
				return actual
			}
			c.requireCompatible(Type{Name: "str"}, actual, call.Arguments[0])
			c.result.CallTargets[call] = "text.byte_length"
			return Type{Name: "u64"}
		}
		if base, ok := field.Object.(*parser.NameExpr); ok && c.timeAliases[base.Span.File][base.Name] {
			if c.ioUsed == nil {
				c.ioUsed = make(map[string]map[string]bool)
			}
			used := c.ioUsed[base.Span.File]
			if used == nil {
				used = make(map[string]bool)
				c.ioUsed[base.Span.File] = used
			}
			used[base.Name] = true
			if field.Name == "duration_ns" {
				if len(call.Arguments) != 1 {
					c.error("VX-T020", "std.time.duration_ns expects one u64 nanosecond argument", call.Span)
					for _, argument := range call.Arguments {
						c.expression(argument, Type{})
					}
					return Type{Name: "<error>"}
				}
				actual := c.expression(call.Arguments[0], Type{Name: "u64"})
				c.requireCompatible(Type{Name: "u64"}, actual, call.Arguments[0])
				c.result.CallTargets[call] = "time.duration_ns"
				return Type{Name: "time.Duration"}
			}
			if field.Name == "duration_as_ns" {
				if len(call.Arguments) != 1 {
					c.error("VX-T020", "std.time.duration_as_ns expects one Duration argument", call.Span)
					for _, argument := range call.Arguments {
						c.expression(argument, Type{})
					}
					return Type{Name: "<error>"}
				}
				actual := c.expression(call.Arguments[0], Type{Name: "time.Duration"})
				c.requireCompatible(Type{Name: "time.Duration"}, actual, call.Arguments[0])
				c.result.CallTargets[call] = "time.duration_as_ns"
				return Type{Name: "u64"}
			}
			if field.Name == "duration_add" || field.Name == "duration_sub" {
				if len(call.Arguments) != 2 {
					c.error("VX-T020", "std.time."+field.Name+" expects two Duration arguments", call.Span)
					for _, argument := range call.Arguments {
						c.expression(argument, Type{})
					}
					return Type{Name: "<error>"}
				}
				for _, argument := range call.Arguments {
					actual := c.expression(argument, Type{Name: "time.Duration"})
					c.requireCompatible(Type{Name: "time.Duration"}, actual, argument)
				}
				resultType := "Option<time.Duration>"
				if !c.instantiateGenericEnum(resultType) {
					c.error("VX-T080", "could not instantiate duration arithmetic result type '"+resultType+"'", call.Span)
					return Type{Name: "<error>"}
				}
				operation := "add"
				if field.Name == "duration_sub" {
					operation = "sub"
				}
				c.result.CallTargets[call] = "math.checked_" + operation
				return Type{Name: resultType}
			}
			if field.Name == "sleep" {
				if len(call.Arguments) != 1 {
					c.error("VX-T020", "std.time.sleep expects one Duration argument", call.Span)
					for _, argument := range call.Arguments {
						c.expression(argument, Type{})
					}
					return Type{Name: "<error>"}
				}
				actual := c.expression(call.Arguments[0], Type{Name: "time.Duration"})
				c.requireCompatible(Type{Name: "time.Duration"}, actual, call.Arguments[0])
				resultType := "Result<void, i32>"
				if !c.instantiateGenericEnum(resultType) {
					c.error("VX-T080", "could not instantiate sleep result type '"+resultType+"'", call.Span)
					return Type{Name: "<error>"}
				}
				c.result.CallTargets[call] = "time.sleep"
				return Type{Name: resultType}
			}
			if field.Name == "sleep_ns" {
				if len(call.Arguments) != 1 {
					c.error("VX-T020", "std.time.sleep_ns expects one u64 nanosecond argument", call.Span)
					for _, argument := range call.Arguments {
						c.expression(argument, Type{})
					}
					return Type{Name: "<error>"}
				}
				actual := c.expression(call.Arguments[0], Type{Name: "u64"})
				c.requireCompatible(Type{Name: "u64"}, actual, call.Arguments[0])
				resultType := "Result<void, i32>"
				if !c.instantiateGenericEnum(resultType) {
					c.error("VX-T080", "could not instantiate sleep result type '"+resultType+"'", call.Span)
					return Type{Name: "<error>"}
				}
				c.result.CallTargets[call] = "time.sleep_ns"
				return Type{Name: resultType}
			}
			if field.Name != "monotonic_ns" && field.Name != "wall_time_ns" {
				c.error("VX-T024", "unsupported std.time operation '"+field.Name+"'", field.Span)
				for _, argument := range call.Arguments {
					c.expression(argument, Type{})
				}
				return Type{Name: "<error>"}
			}
			if len(call.Arguments) != 0 {
				c.error("VX-T020", "std.time."+field.Name+" expects no arguments", call.Span)
				for _, argument := range call.Arguments {
					c.expression(argument, Type{})
				}
				return Type{Name: "<error>"}
			}
			c.result.CallTargets[call] = "time." + field.Name
			return Type{Name: "i64"}
		}
		if base, ok := field.Object.(*parser.NameExpr); ok && c.testingAliases[base.Span.File][base.Name] && field.Name == "assert" {
			if c.ioUsed == nil {
				c.ioUsed = make(map[string]map[string]bool)
			}
			used := c.ioUsed[base.Span.File]
			if used == nil {
				used = make(map[string]bool)
				c.ioUsed[base.Span.File] = used
			}
			used[base.Name] = true
			if len(call.Arguments) != 1 {
				c.error("VX-T020", "testing.assert expects one boolean argument", call.Span)
			}
			for _, argument := range call.Arguments {
				actual := c.expression(argument, Type{})
				if actual.Name == "never" {
					return Type{Name: "never"}
				}
				c.requireCompatible(Type{Name: "bool"}, actual, argument)
			}
			c.result.CallTargets[call] = base.Name + ".assert"
			return Type{Name: "void"}
		}
		if typ, handled := c.methodCall(call, field, expected); handled {
			return typ
		}
	}
	calleeType := c.expression(call.Callee, Type{})
	if calleeType.Name == "never" {
		return Type{Name: "never"}
	}
	return c.indirectCall(call, calleeType)
}

func (c *checker) checkedCastCall(call *parser.CallExpr, expected Type) Type {
	target := ""
	if len(call.TypeArguments) == 1 {
		target = call.TypeArguments[0]
	} else if len(call.TypeArguments) == 0 {
		if base, arguments, ok := genericTypeParts(expected.Name); ok && base == "Option" && len(arguments) == 1 {
			target = arguments[0]
		} else {
			c.error("VX-T080", "cannot infer checked_cast target type; write checked_cast::<T>(value)", call.Span)
		}
	} else {
		c.error("VX-T023", "checked_cast expects one target type argument", call.Span)
	}
	if len(call.Arguments) != 1 {
		c.error("VX-T020", "checked_cast expects one value argument", call.Span)
	}
	var source Type
	if len(call.Arguments) > 0 {
		source = c.expression(call.Arguments[0], Type{})
		if source.Name == "never" {
			return Type{Name: "never"}
		}
	}
	if len(call.Arguments) > 1 {
		for _, extra := range call.Arguments[1:] {
			c.expression(extra, Type{})
		}
	}
	if target == "" {
		return Type{Name: "<error>"}
	}
	if !c.validType(target) || !isNumeric(Type{Name: target}) {
		c.error("VX-T090", "checked_cast requires a numeric target type; found "+target, call.Span)
		return Type{Name: "<error>"}
	}
	if source.Name != "" && source.Name != "<error>" && !isNumeric(source) {
		span := call.Span
		if len(call.Arguments) > 0 {
			span = call.Arguments[0].SourceSpan()
		}
		c.error("VX-T090", "checked_cast requires a numeric source type; found "+source.Name, span)
		return Type{Name: "<error>"}
	}
	resultName := "Option<" + target + ">"
	if !c.instantiateGenericEnum(resultName) {
		c.error("VX-T080", "could not instantiate checked_cast result type '"+resultName+"'", call.Span)
		return Type{Name: "<error>"}
	}
	c.result.CallTargets[call] = "checked_cast:" + target
	result := Type{Name: resultName}
	if expected.Name != "" {
		c.requireCompatible(expected, result, call)
	}
	return result
}

func (c *checker) indirectCall(call *parser.CallExpr, calleeType Type) Type {
	parameters, result, functionType := FunctionTypeParts(calleeType.Name)
	if functionType {
		if len(parameters) != len(call.Arguments) {
			c.error("VX-T020", "function value expects a different number of arguments", call.Span)
		}
		diverges := false
		for index, argument := range call.Arguments {
			want := Type{}
			if index < len(parameters) {
				want = Type{Name: parameters[index]}
			}
			got := c.expression(argument, want)
			c.requireCompatible(want, got, argument)
			diverges = diverges || got.Name == "never"
		}
		if diverges {
			return Type{Name: "never"}
		}
		return Type{Name: result}
	}
	c.error("VX-T022", "called value is not a function", call.Callee.SourceSpan())
	for _, arg := range call.Arguments {
		c.expression(arg, Type{})
	}
	return Type{Name: "<error>"}
}

func stdMathOperation(name string) (mode string, ok bool) {
	for _, operation := range []string{"add", "sub", "mul"} {
		for _, candidate := range []string{"wrapping", "checked", "saturating"} {
			if name == candidate+"_"+operation {
				return candidate, true
			}
		}
	}
	return "", false
}

func functionValueType(function FunctionType) string {
	parameters := make([]string, len(function.Parameters))
	for index, parameter := range function.Parameters {
		parameters[index] = parameter.Name
	}
	result := function.Result.Name
	if result == "" {
		result = "void"
	}
	return "fn(" + strings.Join(parameters, ", ") + ")->" + result
}

func FunctionTypeParts(name string) ([]string, string, bool) {
	if !strings.HasPrefix(name, "fn(") {
		return nil, "", false
	}
	depth, close := 0, -1
	for index := 2; index < len(name); index++ {
		if name[index] == '(' {
			depth++
		} else if name[index] == ')' {
			depth--
			if depth == 0 {
				close = index
				break
			}
		}
	}
	if close < 0 || !strings.HasPrefix(name[close+1:], "->") {
		return nil, "", false
	}
	body := strings.TrimSpace(name[3:close])
	parameters := []string{}
	if body != "" {
		start, nested := 0, 0
		for index, r := range body {
			switch r {
			case '(', '[', '<':
				nested++
			case ')', ']', '>':
				nested--
			case ',':
				if nested == 0 {
					parameters = append(parameters, strings.TrimSpace(body[start:index]))
					start = index + 1
				}
			}
		}
		parameters = append(parameters, strings.TrimSpace(body[start:]))
	}
	result := name[close+3:]
	if result == "" {
		return nil, "", false
	}
	return parameters, result, true
}

func (c *checker) methodCall(call *parser.CallExpr, field *parser.FieldExpr, expected Type) (Type, bool) {
	receiverType := c.expression(field.Object, Type{})
	if receiverType.Name == "never" {
		for _, argument := range call.Arguments {
			c.expression(argument, Type{})
		}
		return Type{Name: "never"}, true
	}
	target := receiverType.Name
	if strings.HasPrefix(target, "ref mut ") {
		target = strings.TrimPrefix(target, "ref mut ")
	} else if strings.HasPrefix(target, "ref ") {
		target = strings.TrimPrefix(target, "ref ")
	}
	key := target + "." + field.Name
	method, exists := c.methods[key]
	if !exists {
		if c.current != nil && containsTypeParameter(c.current.TypeParameters, target) {
			return c.constrainedMethodCall(call, field, target, expected)
		}
		if c.structs[target] != nil || c.enums[target] != nil {
			c.error("VX-T088", "type '"+target+"' has no method '"+field.Name+"'", field.Span)
			for _, argument := range call.Arguments {
				c.expression(argument, Type{})
			}
			return Type{Name: "<error>"}, true
		}
		return Type{}, false
	}
	declaration := method.Declaration
	if !declaration.Public && c.currentModule != declaration.ModulePath {
		c.error("VX-T089", "method '"+field.Name+"' is private", field.Span)
	}
	if len(method.Parameters) == 0 {
		c.error("VX-T086", "method is missing its receiver parameter", field.Span)
		return Type{Name: "<error>"}, true
	}
	wantReceiver := method.Parameters[0]
	receiver := field.Object
	actualReceiver := receiverType
	if actualReceiver.Name != wantReceiver.Name &&
		(actualReceiver.Name == target && (wantReceiver.Name == "ref "+target || wantReceiver.Name == "ref mut "+target)) {
		name, addressable := receiver.(*parser.NameExpr)
		local := (*local)(nil)
		if addressable {
			local = c.root.find(name.Name)
		}
		if !addressable {
			if root, path, fieldAddressable := addressableFieldRoot(receiver); fieldAddressable {
				local := c.root.find(root.Name)
				if local == nil || local.constant {
					c.error("VX-T086", "automatic field borrowing requires an addressable local", receiver.SourceSpan())
				} else if !local.initialized {
					c.error("VX-T014", "cannot borrow a field of an uninitialized receiver", receiver.SourceSpan())
				} else {
					capability := local.typ.Name
					for index := len(path) - 1; index >= 1; index-- {
						prefixType := c.result.ExprTypes[path[index]]
						if strings.HasPrefix(prefixType.Name, "ref mut ") || strings.HasPrefix(prefixType.Name, "ref ") {
							capability = prefixType.Name
						}
					}
					rootIsReference := strings.HasPrefix(capability, "ref mut ") || strings.HasPrefix(capability, "ref ")
					mutableCapability := strings.HasPrefix(capability, "ref mut ")
					if wantReceiver.Name == "ref mut "+target && rootIsReference && !mutableCapability {
						c.error("VX-T009", "mutable method receiver requires a mutable reference capability", receiver.SourceSpan())
					} else if wantReceiver.Name == "ref mut "+target && !rootIsReference && !local.mutable {
						c.error("VX-T009", "mutable method receiver requires a mutable local", receiver.SourceSpan())
					} else if c.typeContainsReference(method.Result.Name, make(map[string]bool)) {
						c.error("VX-T086", "a field receiver cannot produce a reference result", receiver.SourceSpan())
					} else if c.temporaryReceiverMayEscape(method) {
						c.error("VX-T086", "a field receiver may escape through a mutable reference parameter", receiver.SourceSpan())
					} else {
						borrow := &parser.UnaryExpr{Operator: lexer.Ampersand, Mutable: wantReceiver.Name == "ref mut "+target, Operand: receiver, Span: receiver.SourceSpan()}
						c.result.ExprTypes[borrow] = wantReceiver
						c.result.BorrowedFields[borrow] = true
						receiver = borrow
						actualReceiver = wantReceiver
					}
				}
			} else if !temporaryMethodReceiver(receiver) {
				c.error("VX-T086", "automatic borrowing is only supported for addressable locals or temporary receiver values", receiver.SourceSpan())
			} else if c.temporaryReceiverMayEscape(method) {
				c.error("VX-T086", "a temporary method receiver may escape through a mutable reference parameter", receiver.SourceSpan())
			} else if c.typeContainsReference(method.Result.Name, make(map[string]bool)) {
				c.error("VX-T086", "a temporary method receiver cannot produce a reference result", receiver.SourceSpan())
			} else {
				borrow := &parser.UnaryExpr{Operator: lexer.Ampersand, Mutable: wantReceiver.Name == "ref mut "+target, Operand: receiver, Span: receiver.SourceSpan()}
				c.result.ExprTypes[borrow] = wantReceiver
				c.result.BorrowedTemporaries[borrow] = true
				receiver = borrow
				actualReceiver = wantReceiver
			}
		} else if local == nil || local.constant {
			c.error("VX-T086", "automatic method borrowing requires an addressable local", receiver.SourceSpan())
		} else if !local.initialized {
			c.error("VX-T014", "cannot borrow an uninitialized receiver", receiver.SourceSpan())
		} else if wantReceiver.Name == "ref mut "+target && !local.mutable {
			c.error("VX-T009", "mutable method receiver requires a mutable local", receiver.SourceSpan())
		} else {
			borrow := &parser.UnaryExpr{Operator: lexer.Ampersand, Mutable: wantReceiver.Name == "ref mut "+target, Operand: receiver, Span: receiver.SourceSpan()}
			c.result.ExprTypes[borrow] = wantReceiver
			receiver = borrow
			actualReceiver = wantReceiver
		}
	}
	if actualReceiver.Name == "ref mut "+target && wantReceiver.Name == "ref "+target {
		// A mutable reference can supply a read-only receiver capability.
	} else {
		c.requireCompatible(wantReceiver, actualReceiver, field.Object)
	}
	if len(method.TypeParameters) != 0 {
		template := method
		template.Parameters = append([]Type(nil), method.Parameters[1:]...)
		specializationCall := &parser.CallExpr{TypeArguments: append([]string(nil), call.TypeArguments...), Arguments: call.Arguments, Span: call.Span}
		result := c.genericFunctionCall(specializationCall, template, expected)
		if target := c.result.CallTargets[specializationCall]; target != "" {
			c.result.CallTargets[call] = target
		}
		c.result.MethodCalls[call] = MethodCallInfo{MethodKey: key, Receiver: receiver}
		if expected.Name != "" {
			c.requireCompatible(expected, result, call)
		}
		return result, true
	}
	if len(call.TypeArguments) != 0 {
		c.error("VX-T023", "explicit type arguments require a generic method", call.Span)
	}
	argumentsDiverge := c.checkArguments(call.Arguments, method.Parameters[1:], call.Span)
	c.result.MethodCalls[call] = MethodCallInfo{MethodKey: key, Receiver: receiver}
	c.result.CallTargets[call] = MethodSymbol(target, field.Name)
	if argumentsDiverge {
		return Type{Name: "never"}, true
	}
	result := method.Result
	if expected.Name != "" {
		c.requireCompatible(expected, result, call)
	}
	return result, true
}

func containsTypeParameter(parameters []string, name string) bool {
	for _, parameter := range parameters {
		if parameter == name {
			return true
		}
	}
	return false
}

func (c *checker) constrainedMethodCall(call *parser.CallExpr, field *parser.FieldExpr, parameter string, expected Type) (Type, bool) {
	var selected *parser.InterfaceMethod
	for _, bound := range c.current.TypeParameterBounds[parameter] {
		iface := c.interfaces[bound]
		if iface == nil {
			continue
		}
		for index := range iface.Methods {
			method := &iface.Methods[index]
			if method.Name != field.Name {
				continue
			}
			if selected != nil && !sameInterfaceMethodSignature(*selected, *method) {
				c.error("VX-T095", "generic bounds provide conflicting signatures for method '"+field.Name+"'", field.Span)
				for _, argument := range call.Arguments {
					c.expression(argument, Type{})
				}
				return Type{Name: "<error>"}, true
			}
			selected = method
		}
	}
	if selected == nil {
		c.error("VX-T095", "type parameter '"+parameter+"' has no interface bound that provides method '"+field.Name+"'", field.Span)
		for _, argument := range call.Arguments {
			c.expression(argument, Type{})
		}
		return Type{Name: "<error>"}, true
	}
	if len(selected.Parameters) == 0 {
		c.error("VX-T095", "interface method '"+field.Name+"' must declare a receiver", field.Span)
		return Type{Name: "<error>"}, true
	}
	self := map[string]string{"Self": parameter}
	wantReceiver := Type{Name: substituteTypeParameters(selected.Parameters[0].Type, self)}
	actualReceiver := c.result.ExprTypes[field.Object]
	if actualReceiver.Name == "" {
		actualReceiver = c.expression(field.Object, Type{})
	}
	if actualReceiver.Name == "never" {
		for _, argument := range call.Arguments {
			c.expression(argument, Type{})
		}
		return Type{Name: "never"}, true
	}
	if actualReceiver.Name == parameter && (wantReceiver.Name == "ref "+parameter || wantReceiver.Name == "ref mut "+parameter) {
		if wantReceiver.Name == "ref mut "+parameter {
			name, ok := field.Object.(*parser.NameExpr)
			local := (*local)(nil)
			if ok {
				local = c.root.find(name.Name)
			}
			if local == nil || !local.mutable {
				c.error("VX-T009", "mutable method receiver requires a mutable local", field.Object.SourceSpan())
			}
		}
	} else if actualReceiver.Name == "ref mut "+parameter && wantReceiver.Name == "ref "+parameter {
		// Mutable references provide read-only receiver capability.
	} else {
		c.requireCompatible(wantReceiver, actualReceiver, field.Object)
	}
	if len(call.Arguments) != len(selected.Parameters)-1 {
		c.error("VX-T023", "interface method '"+field.Name+"' expects a different number of arguments", call.Span)
	}
	diverges := false
	for index, argument := range call.Arguments {
		want := Type{}
		if index+1 < len(selected.Parameters) {
			want = Type{Name: substituteTypeParameters(selected.Parameters[index+1].Type, self)}
		}
		got := c.expression(argument, want)
		c.requireCompatible(want, got, argument)
		diverges = diverges || got.Name == "never"
	}
	if diverges {
		return Type{Name: "never"}, true
	}
	result := "void"
	if selected.Result != "" {
		result = substituteTypeParameters(selected.Result, self)
	}
	actual := Type{Name: result}
	if expected.Name != "" {
		c.requireCompatible(expected, actual, call)
	}
	return actual, true
}

func sameInterfaceMethodSignature(left, right parser.InterfaceMethod) bool {
	if left.Result != right.Result || len(left.Parameters) != len(right.Parameters) {
		return false
	}
	for index := range left.Parameters {
		if left.Parameters[index].Type != right.Parameters[index].Type {
			return false
		}
	}
	return true
}

func temporaryMethodReceiver(expr parser.Expr) bool {
	switch expr.(type) {
	case *parser.CallExpr, *parser.StructLiteralExpr, *parser.IfExpr, *parser.MatchExpr, *parser.PropagateExpr:
		return true
	default:
		return false
	}
}

func addressableFieldRoot(expr parser.Expr) (*parser.NameExpr, []*parser.FieldExpr, bool) {
	field, isField := expr.(*parser.FieldExpr)
	if !isField {
		return nil, nil, false
	}
	path := make([]*parser.FieldExpr, 0)
	var owner parser.Expr = field
	for {
		part, ok := owner.(*parser.FieldExpr)
		if !ok {
			break
		}
		path = append(path, part)
		owner = part.Object
	}
	root, ok := owner.(*parser.NameExpr)
	if !ok {
		if dereference, isDereference := owner.(*parser.UnaryExpr); isDereference && dereference.Operator == lexer.Star {
			root, ok = dereference.Operand.(*parser.NameExpr)
		}
	}
	return root, path, ok
}

func (c *checker) typeContainsReference(name string, visiting map[string]bool) bool {
	if strings.Contains(name, "ref ") {
		return true
	}
	if visiting[name] {
		return false
	}
	visiting[name] = true
	if parts, tuple := tupleTypeParts(name); tuple {
		for _, part := range parts {
			if c.typeContainsReference(part, visiting) {
				return true
			}
		}
	}
	if _, element, array := arrayTypeParts(name); array && c.typeContainsReference(element, visiting) {
		return true
	}
	if element, _, slice := sliceTypeParts(name); slice && c.typeContainsReference(element, visiting) {
		return true
	}
	if structure := c.structs[name]; structure != nil {
		for _, field := range structure.Fields {
			if c.typeContainsReference(field.Type, visiting) {
				return true
			}
		}
	}
	if enumeration := c.enums[name]; enumeration != nil {
		for _, variant := range enumeration.Variants {
			for _, field := range variant.Fields {
				if c.typeContainsReference(field.Type, visiting) {
					return true
				}
			}
		}
	}
	return false
}

func (c *checker) temporaryReceiverMayEscape(method FunctionType) bool {
	for _, parameter := range method.Parameters[1:] {
		name := parameter.Name
		var target string
		switch {
		case strings.HasPrefix(name, "ref mut "):
			target = strings.TrimPrefix(name, "ref mut ")
		case strings.HasPrefix(name, "[]mut "):
			target = strings.TrimPrefix(name, "[]mut ")
		default:
			continue
		}
		if c.typeContainsReference(target, make(map[string]bool)) {
			return true
		}
	}
	return false
}

func (c *checker) checkArguments(args []parser.Expr, want []Type, span source.Span) bool {
	if len(args) != len(want) {
		c.error("VX-T023", "wrong number of function arguments", span)
	}
	diverges := false
	for i, arg := range args {
		expected := Type{}
		if i < len(want) {
			expected = want[i]
		}
		expressionExpected := expected
		if _, _, expectedSlice := sliceTypeParts(expected.Name); expectedSlice && !isSliceViewExpression(arg) {
			expressionExpected = Type{}
		}
		actual := c.expression(arg, expressionExpected)
		diverges = diverges || actual.Name == "never"
		if i < len(want) {
			if !c.requireExplicitSliceView(expected, actual, arg) {
				c.requireCompatible(expected, actual, arg)
			}
		}
	}
	return diverges
}

func (c *checker) integerType(lit *parser.LiteralExpr, expected Type) Type {
	typ := intSuffix(lit.Text)
	if expected.Name != "" {
		if typ.Name != "" && typ.Name != expected.Name {
			c.error("VX-T027", "expected "+expected.Name+", found "+typ.Name, lit.Span)
			return Type{Name: "<error>"}
		}
		if typ.Name == "" {
			typ = expected
		}
		if isInteger(typ) {
			if !integerFits(lit.Text, typ.Name) {
				c.error("VX-T024", "integer literal is out of range for "+typ.Name, lit.Span)
			}
			return typ
		}
		c.error("VX-T025", "integer literal cannot have type "+typ.Name, lit.Span)
		return Type{Name: "<error>"}
	}
	if typ.Name == "" {
		typ = Type{Name: "int"}
	}
	if !integerFits(lit.Text, typ.Name) {
		c.error("VX-T024", "integer literal is out of range for "+typ.Name, lit.Span)
	}
	return typ
}

func (c *checker) requireNumeric(typ Type, span source.Span) {
	if !isInteger(typ) && typ.Name != "f32" && typ.Name != "f64" && typ.Name != "<error>" {
		c.error("VX-T026", "numeric operator requires a numeric value", span)
	}
}
func (c *checker) requireInteger(typ Type, span source.Span) {
	if !isInteger(typ) && typ.Name != "<error>" {
		c.error("VX-T048", "bitwise and shift operators require an integer value", span)
	}
}
func (c *checker) requireCompoundType(operator lexer.Kind, typ Type, span source.Span) {
	switch operator {
	case lexer.AmpersandEqual, lexer.PipeEqual, lexer.CaretEqual, lexer.ShiftLeftEqual, lexer.ShiftRightEqual:
		c.requireInteger(typ, span)
	default:
		c.requireNumeric(typ, span)
	}
}
func isNumeric(typ Type) bool { return isInteger(typ) || typ.Name == "f32" || typ.Name == "f64" }
func (c *checker) requireCompatible(want, got Type, expr parser.Expr) {
	if want.Name == "" || got.Name == "<error>" || want.Name == "<error>" {
		return
	}
	if got.Name == "never" {
		return
	}
	if want.Name == got.Name {
		return
	}
	if lit, ok := expr.(*parser.LiteralExpr); ok && lit.Kind == lexer.Integer && isInteger(want) && integerFits(lit.Text, want.Name) {
		c.result.ExprTypes[expr] = want
		return
	}
	c.error("VX-T027", "expected "+want.Name+", found "+got.Name, expr.SourceSpan())
}
func (c *checker) error(code, message string, span source.Span) {
	c.diagnostics = append(c.diagnostics, Diagnostic{Code: code, Message: message, Severity: SeverityError, Span: span})
}
func (c *checker) warning(code, message string, span source.Span) {
	c.diagnostics = append(c.diagnostics, Diagnostic{Code: code, Message: message, Severity: SeverityWarning, Span: span})
}

func validType(name string) bool {
	if name == "<error>" {
		return true
	}
	if name == "time.Duration" {
		return true
	}
	if parameters, result, ok := FunctionTypeParts(name); ok {
		for _, parameter := range parameters {
			if !validType(parameter) {
				return false
			}
		}
		return validType(result)
	}
	if strings.HasPrefix(name, "ref ") {
		return validType(strings.TrimPrefix(strings.TrimPrefix(name, "ref "), "mut "))
	}
	if strings.HasPrefix(name, "[]") {
		return validType(name[2:])
	}
	if strings.HasPrefix(name, "[") {
		_, element, ok := arrayTypeParts(name)
		return ok && validType(element)
	}
	if name == "byte" {
		return true
	}
	switch name {
	case "i8", "i16", "i32", "i64", "i128", "u8", "u16", "u32", "u64", "u128", "int", "uint", "f32", "f64", "bool", "char", "str", "void", "never":
		return true
	case "time.Duration":
		return true
	}
	return false
}

// containsNeverStorageType reports whether a type needs storage for the
// uninhabited never value. Function values are represented by a code and
// environment pair, so a never result in a function signature is representable.
func containsNeverStorageType(name string) bool {
	if name == "never" {
		return true
	}
	if parameters, result, ok := FunctionTypeParts(name); ok {
		for _, parameter := range parameters {
			if containsNeverStorageType(parameter) {
				return true
			}
		}
		return result != "never" && containsNeverStorageType(result)
	}
	for _, prefix := range []string{"ref mut ", "ref ", "[]mut ", "[]"} {
		if strings.HasPrefix(name, prefix) {
			return containsNeverStorageType(strings.TrimPrefix(name, prefix))
		}
	}
	if _, element, ok := arrayTypeParts(name); ok {
		return containsNeverStorageType(element)
	}
	if parts, ok := tupleTypeParts(name); ok {
		for _, part := range parts {
			if containsNeverStorageType(part) {
				return true
			}
		}
	}
	if _, arguments, generic := genericTypeParts(name); generic {
		for _, argument := range arguments {
			if containsNeverStorageType(argument) {
				return true
			}
		}
	}
	return false
}

func arrayTypeParts(name string) (length int, element string, ok bool) {
	if !strings.HasPrefix(name, "[") {
		return 0, "", false
	}
	close := strings.IndexByte(name, ']')
	if close <= 1 || close == len(name)-1 {
		return 0, "", false
	}
	n, err := strconv.ParseUint(name[1:close], 10, strconv.IntSize)
	if err != nil {
		return 0, "", false
	}
	return int(n), name[close+1:], true
}

func tupleTypeParts(name string) ([]string, bool) {
	if len(name) < 4 || name[0] != '(' || name[len(name)-1] != ')' {
		return nil, false
	}
	body := name[1 : len(name)-1]
	depth, start := 0, 0
	parts := []string{}
	for i, r := range body {
		switch r {
		case '(', '[', '<':
			depth++
		case ')', ']', '>':
			depth--
		case ',':
			if depth == 0 {
				part := strings.TrimSpace(body[start:i])
				if part == "" {
					return nil, false
				}
				parts = append(parts, part)
				start = i + 1
			}
		}
	}
	if depth != 0 {
		return nil, false
	}
	last := strings.TrimSpace(body[start:])
	if last != "" {
		parts = append(parts, last)
	}
	if len(parts) == 0 || len(parts) == 1 && !strings.HasSuffix(strings.TrimSpace(body), ",") {
		return nil, false
	}
	return parts, true
}

func formatTupleType(parts []string) string {
	joined := strings.Join(parts, ", ")
	if len(parts) == 1 {
		joined += ","
	}
	return "(" + joined + ")"
}

func (c *checker) initializationState() map[*local]bool {
	state := make(map[*local]bool)
	for at := c.root; at != nil; at = at.parent {
		for _, item := range at.names {
			state[item] = item.initialized
		}
	}
	return state
}

func (c *checker) restoreInitialization(state map[*local]bool) {
	for item, initialized := range state {
		item.initialized = initialized
	}
}
func isInteger(t Type) bool {
	switch t.Name {
	case "i8", "i16", "i32", "i64", "i128", "u8", "u16", "u32", "u64", "u128", "int", "uint", "byte":
		return true
	}
	return false
}
func intSuffix(text string) Type {
	for _, s := range []string{"i128", "u128", "i64", "u64", "i32", "u32", "i16", "u16", "i8", "u8", "uint", "int", "byte"} {
		if strings.HasSuffix(text, s) {
			if s == "byte" {
				return Type{Name: "u8"}
			}
			return Type{Name: s}
		}
	}
	return Type{}
}
func floatSuffix(text string) Type {
	if strings.HasSuffix(text, "f32") {
		return Type{Name: "f32"}
	}
	if strings.HasSuffix(text, "f64") {
		return Type{Name: "f64"}
	}
	return Type{}
}
func integerFits(text, typ string) bool {
	n, ok := integerMagnitude(text)
	if !ok {
		return false
	}
	bits := 64
	signed := true
	switch typ {
	case "i8":
		bits = 8
	case "i16":
		bits = 16
	case "i32":
		bits = 32
	case "i64", "int":
		bits = 64
	case "i128":
		bits = 128
	case "u8", "byte":
		bits = 8
		signed = false
	case "u16":
		bits = 16
		signed = false
	case "u32":
		bits = 32
		signed = false
	case "u64", "uint":
		bits = 64
		signed = false
	case "u128":
		bits = 128
		signed = false
	default:
		return false
	}
	if !signed {
		return n.Sign() >= 0 && n.BitLen() <= bits
	}
	max := new(big.Int).Lsh(big.NewInt(1), uint(bits-1))
	max.Sub(max, big.NewInt(1))
	min := new(big.Int).Neg(new(big.Int).Lsh(big.NewInt(1), uint(bits-1)))
	return n.Cmp(min) >= 0 && n.Cmp(max) <= 0
}

func integerFitsNegative(text, typ string) bool {
	n, ok := integerMagnitude(text)
	if !ok {
		return false
	}
	if strings.HasPrefix(typ, "u") || typ == "uint" || typ == "byte" {
		return n.Sign() >= 0 && n.BitLen() <= integerBits(typ)
	}
	bits := integerBits(typ)
	limit := new(big.Int).Lsh(big.NewInt(1), uint(bits-1))
	return n.Sign() >= 0 && n.Cmp(limit) <= 0
}

func integerBits(typ string) int {
	switch typ {
	case "i8", "u8", "byte":
		return 8
	case "i16", "u16":
		return 16
	case "i32", "u32":
		return 32
	case "i128", "u128":
		return 128
	default:
		return 64
	}
}

func integerMagnitude(text string) (*big.Int, bool) {
	base := 10
	digits := text
	if len(digits) > 2 && digits[0] == '0' {
		switch digits[1] {
		case 'x', 'X':
			base = 16
			digits = digits[2:]
		case 'b', 'B':
			base = 2
			digits = digits[2:]
		case 'o', 'O':
			base = 8
			digits = digits[2:]
		}
	}
	for _, suffix := range []string{"i128", "u128", "i64", "u64", "i32", "u32", "i16", "u16", "i8", "u8", "uint", "int", "byte", "f32", "f64"} {
		if strings.HasSuffix(digits, suffix) {
			digits = strings.TrimSuffix(digits, suffix)
			break
		}
	}
	digits = strings.ReplaceAll(digits, "_", "")
	if len(digits) > maxConstantIntegerDigits(base) {
		return nil, false
	}
	n, ok := new(big.Int).SetString(digits, base)
	return n, ok
}

func maxConstantIntegerDigits(base int) int {
	// Leave room for the leading digit and rounding at non-power-of-two bases.
	// This check runs before SetString, so hostile literals cannot force an
	// arbitrarily large temporary big.Int allocation.
	switch base {
	case 2:
		return maxConstantIntegerBits + 1
	case 8:
		return maxConstantIntegerBits/3 + 2
	case 16:
		return maxConstantIntegerBits/4 + 1
	default:
		return maxConstantIntegerBits/3 + 2
	}
}
