package sema

import (
	"encoding/hex"
	"strconv"
	"strings"

	"vex/compiler/parser"
)

func cloneTypeParameterBounds(bounds map[string][]string) map[string][]string {
	if len(bounds) == 0 {
		return nil
	}
	clone := make(map[string][]string, len(bounds))
	for parameter, interfaces := range bounds {
		clone[parameter] = append([]string(nil), interfaces...)
	}
	return clone
}

func abstractTypeParameterSet(parameters []string) map[string]bool {
	set := make(map[string]bool, len(parameters))
	for _, parameter := range parameters {
		set[parameter] = true
	}
	return set
}

func containsAbstractType(name string, parameters map[string]bool) bool {
	return typeContainsParameters(name, parameters)
}

func (c *checker) discardAbstractGenericInstances(parameters map[string]bool) {
	for name := range c.enums {
		_, arguments, generic := genericTypeParts(name)
		if !generic {
			continue
		}
		for _, argument := range arguments {
			if containsAbstractType(argument, parameters) {
				delete(c.enums, name)
				delete(c.result.Enums, name)
				break
			}
		}
	}
	for name := range c.structs {
		_, arguments, generic := genericTypeParts(name)
		if !generic {
			continue
		}
		for _, argument := range arguments {
			if containsAbstractType(argument, parameters) {
				delete(c.structs, name)
				delete(c.result.Structs, name)
				break
			}
		}
	}
}

func (c *checker) genericFunctionCall(call *parser.CallExpr, template FunctionType, expected Type) Type {
	declaration := template.Declaration
	if declaration == nil || declaration.Body == nil {
		c.error("VX-T080", "generic function has no body to specialize", call.Span)
		return Type{Name: "<error>"}
	}
	parameters := make(map[string]bool, len(template.TypeParameters))
	for _, parameter := range template.TypeParameters {
		parameters[parameter] = true
	}
	substitutions := make(map[string]string, len(parameters))
	if len(call.TypeArguments) != 0 {
		if len(call.TypeArguments) != len(template.TypeParameters) {
			c.error("VX-T023", "wrong number of generic function type arguments", call.Span)
			return Type{Name: "<error>"}
		}
		for index, name := range template.TypeParameters {
			argument := call.TypeArguments[index]
			if !c.validType(argument) {
				c.error("VX-T003", "unknown or unsupported type '"+argument+"'", call.Span)
				return Type{Name: "<error>"}
			}
			substitutions[name] = argument
		}
	} else if expected.Name != "" && template.Result.Name != "void" {
		if !unifyGenericType(template.Result.Name, expected.Name, parameters, substitutions) && typeContainsParameters(template.Result.Name, parameters) {
			c.error("VX-T027", "expected result type does not determine compatible generic arguments", call.Span)
		}
	}
	if len(call.Arguments) != len(template.Parameters) {
		c.error("VX-T023", "wrong number of function arguments", call.Span)
	}
	actuals := make([]Type, len(call.Arguments))
	diverges := false
	for index, argument := range call.Arguments {
		pattern := Type{}
		if index < len(template.Parameters) {
			pattern = template.Parameters[index]
		}
		if len(call.TypeArguments) != 0 {
			want := Type{}
			if index < len(template.Parameters) {
				want = Type{Name: substituteTypeParameters(pattern.Name, substitutions)}
			}
			if isClosureExpr(argument) && typeContainsParameters(pattern.Name, parameters) {
				actuals[index] = c.expression(argument, want)
				diverges = diverges || actuals[index].Name == "never"
				continue
			}
			if index < len(template.Parameters) && isSliceParameter(want.Name) && !isSliceViewExpression(argument) {
				actuals[index] = c.expression(argument, Type{})
			} else {
				actuals[index] = c.expression(argument, want)
			}
			diverges = diverges || actuals[index].Name == "never"
			continue
		}
		concretePattern := substituteTypeParameters(pattern.Name, substitutions)
		if isClosureExpr(argument) && index < len(template.Parameters) && concretePattern != pattern.Name {
			actuals[index] = c.expression(argument, Type{Name: concretePattern})
			diverges = diverges || actuals[index].Name == "never"
			continue
		}
		if index < len(template.Parameters) && !typeContainsParameters(concretePattern, parameters) && !isSliceParameter(concretePattern) {
			want := Type{Name: concretePattern}
			actuals[index] = c.expression(argument, want)
			diverges = diverges || actuals[index].Name == "never"
			continue
		}
		actuals[index] = c.expression(argument, Type{})
		diverges = diverges || actuals[index].Name == "never"
		if index < len(template.Parameters) && isSliceParameter(pattern.Name) {
			if _, _, actualArray := arrayTypeParts(actuals[index].Name); actualArray {
				// Defer the focused diagnostic until generic substitutions are known.
			} else if isSliceViewExpression(argument) {
				if element, mutable, isSlice := sliceTypeParts(actuals[index].Name); isSlice {
					wantElement, wantMutable, _ := sliceTypeParts(pattern.Name)
					if !unifyGenericType(wantElement, element, parameters, substitutions) {
						c.error("VX-T027", "generic function argument types do not agree with its type parameters", argument.SourceSpan())
					}
					if wantMutable && !mutable {
						c.error("VX-T009", "mutable slice requires a mutable source", argument.SourceSpan())
					}
				}
			} else {
				if !unifyGenericType(pattern.Name, actuals[index].Name, parameters, substitutions) {
					c.error("VX-T027", "generic function argument types do not agree with its type parameters", argument.SourceSpan())
				}
			}
		} else if index < len(template.Parameters) && !unifyGenericType(pattern.Name, actuals[index].Name, parameters, substitutions) {
			c.error("VX-T027", "generic function argument types do not agree with its type parameters", argument.SourceSpan())
		}
	}
	if diverges {
		return Type{Name: "never"}
	}
	for _, parameter := range template.TypeParameters {
		if substitutions[parameter] == "" {
			c.error("VX-T080", "cannot infer generic type parameter '"+parameter+"'; add explicit type arguments", call.Span)
			return Type{Name: "<error>"}
		}
		for _, bound := range template.TypeParameterBounds[parameter] {
			var reason string
			if c.current != nil && containsAbstractType(substitutions[parameter], abstractTypeParameterSet(c.current.TypeParameters)) {
				if !c.currentImpliesInterfaceBound(substitutions[parameter], bound) {
					reason = "the caller's generic constraints do not guarantee interface '" + bound + "'"
				}
			} else {
				reason = c.interfaceConformanceFailure(substitutions[parameter], bound)
			}
			if reason != "" {
				c.error("VX-T095", "type '"+substitutions[parameter]+"' does not satisfy interface '"+bound+"': "+reason, call.Span)
				return Type{Name: "<error>"}
			}
		}
	}
	abstractCall := false
	if c.current != nil {
		callerParameters := abstractTypeParameterSet(c.current.TypeParameters)
		for _, parameter := range template.TypeParameters {
			abstractCall = abstractCall || containsAbstractType(substitutions[parameter], callerParameters)
		}
	}
	for index, actual := range actuals {
		if index >= len(template.Parameters) {
			continue
		}
		want := Type{Name: substituteTypeParameters(template.Parameters[index].Name, substitutions)}
		if isSliceParameter(want.Name) {
			if _, _, actualArray := arrayTypeParts(actual.Name); actualArray {
				wantElement, _, _ := sliceTypeParts(want.Name)
				c.requireExplicitSliceView(Type{Name: "[]" + wantElement}, actual, call.Arguments[index])
				continue
			}
			if isSliceViewExpression(call.Arguments[index]) {
				continue
			}
		}
		c.checkKnownGenericArgument(want, actual, call.Arguments[index])
	}
	if abstractCall {
		return Type{Name: substituteTypeParameters(template.Result.Name, substitutions)}
	}
	argumentNames := make([]string, len(template.TypeParameters))
	for index, parameter := range template.TypeParameters {
		argumentNames[index] = substitutions[parameter]
	}
	key := strings.Join(argumentNames, "\x00")
	prefix := template.SpecializationPrefix
	if prefix == "" {
		prefix = declaration.Name
	}
	instanceName := prefix + "$g$" + hex.EncodeToString([]byte(key))
	instance, exists := c.functions[instanceName]
	if !exists {
		if c.specializationCount >= c.maxGenericFunctionSpecializations {
			c.error("VX-T080", "generic function specialization limit exceeded", call.Span)
			return Type{Name: "<error>"}
		}
		specialized := specializeFunction(declaration, instanceName, substitutions)
		instance = FunctionType{Declaration: specialized, Result: Type{Name: substituteTypeParameters(template.Result.Name, substitutions)}}
		for _, parameter := range specialized.Parameters {
			instance.Parameters = append(instance.Parameters, Type{Name: strings.TrimPrefix(parameter.Type, "mut ")})
		}
		c.functions[instanceName] = instance
		c.specializationCount++
		c.program.Declarations = append(c.program.Declarations, specialized)
		c.function(specialized)
	}
	c.result.CallTargets[call] = instanceName
	return instance.Result
}

func (c *checker) currentImpliesInterfaceBound(typeName, interfaceName string) bool {
	if c.current == nil {
		return false
	}
	for _, parameter := range c.current.TypeParameters {
		if typeName != parameter {
			continue
		}
		for _, bound := range c.current.TypeParameterBounds[parameter] {
			if bound == interfaceName {
				return true
			}
		}
	}
	return false
}

func (c *checker) interfaceConformanceFailure(concrete, interfaceName string) string {
	iface := c.interfaces[interfaceName]
	if iface == nil {
		return "bound does not name a declared interface"
	}
	for _, required := range iface.Methods {
		implementation, exists := c.methods[concrete+"."+required.Name]
		if !exists {
			return "missing method '" + required.Name + "'"
		}
		if len(implementation.TypeParameters) != 0 {
			return "method '" + required.Name + "' has generic type parameters"
		}
		if len(implementation.Parameters) != len(required.Parameters) {
			return "method '" + required.Name + "' has a different parameter count"
		}
		self := map[string]string{"Self": concrete}
		for index, parameter := range required.Parameters {
			want := substituteTypeParameters(parameter.Type, self)
			got := implementation.Parameters[index].Name
			if got != want {
				return "method '" + required.Name + "' parameter " + strconv.Itoa(index+1) + " has type " + got + "; expected " + want
			}
		}
		wantResult := "void"
		if required.Result != "" {
			wantResult = substituteTypeParameters(required.Result, self)
		}
		if implementation.Result.Name != wantResult {
			return "method '" + required.Name + "' returns " + implementation.Result.Name + "; expected " + wantResult
		}
	}
	return ""
}

func isClosureExpr(expression parser.Expr) bool {
	_, ok := expression.(*parser.ClosureExpr)
	return ok
}

func (c *checker) checkKnownGenericArgument(want, got Type, argument parser.Expr) {
	if c.requireExplicitSliceView(want, got, argument) {
		return
	}
	c.requireCompatible(want, got, argument)
}

func isSliceParameter(name string) bool {
	_, _, isSlice := sliceTypeParts(name)
	return isSlice
}

func typeContainsParameters(name string, parameters map[string]bool) bool {
	for parameter := range parameters {
		if substituteTypeParameters(name, map[string]string{parameter: "__generic_parameter_marker__"}) != name {
			return true
		}
	}
	return false
}

func unifyGenericType(pattern, actual string, parameters map[string]bool, substitutions map[string]string) bool {
	if parameters[pattern] {
		if existing := substitutions[pattern]; existing != "" {
			return existing == actual
		}
		substitutions[pattern] = actual
		return true
	}
	for _, prefix := range []string{"ref mut ", "ref ", "[]mut ", "[]"} {
		if strings.HasPrefix(pattern, prefix) {
			if strings.HasPrefix(prefix, "[]") && !strings.HasPrefix(actual, prefix) {
				return false
			}
			if !strings.HasPrefix(actual, prefix) {
				return false
			}
			return unifyGenericType(strings.TrimPrefix(pattern, prefix), strings.TrimPrefix(actual, prefix), parameters, substitutions)
		}
	}
	if patternLength, patternElement, patternArray := arrayTypeParts(pattern); patternArray {
		actualLength, actualElement, actualArray := arrayTypeParts(actual)
		if !actualArray || patternLength != actualLength {
			return false
		}
		return unifyGenericType(patternElement, actualElement, parameters, substitutions)
	}
	if base, patternArgs, generic := genericTypeParts(pattern); generic {
		actualBase, actualArgs, actualGeneric := genericTypeParts(actual)
		if !actualGeneric || base != actualBase || len(patternArgs) != len(actualArgs) {
			return false
		}
		for index := range patternArgs {
			if !unifyGenericType(patternArgs[index], actualArgs[index], parameters, substitutions) {
				return false
			}
		}
		return true
	}
	return pattern == actual
}

func specializeFunction(template *parser.Function, name string, substitutions map[string]string) *parser.Function {
	function := *template
	function.Name = name
	function.TypeParameters = nil
	function.Parameters = append([]parser.Parameter(nil), template.Parameters...)
	for index := range function.Parameters {
		function.Parameters[index].Type = substituteTypeParameters(function.Parameters[index].Type, substitutions)
	}
	function.Result = substituteTypeParameters(template.Result, substitutions)
	function.Body = specializeBlock(template.Body, substitutions)
	return &function
}

func specializeBlock(block *parser.BlockStmt, substitutions map[string]string) *parser.BlockStmt {
	if block == nil {
		return nil
	}
	copyBlock := &parser.BlockStmt{Span: block.Span, Statements: make([]parser.Stmt, len(block.Statements))}
	for index, statement := range block.Statements {
		copyBlock.Statements[index] = specializeStmt(statement, substitutions)
	}
	return copyBlock
}

func specializeStmt(statement parser.Stmt, substitutions map[string]string) parser.Stmt {
	switch node := statement.(type) {
	case *parser.BlockStmt:
		return specializeBlock(node, substitutions)
	case *parser.LetStmt:
		copy := *node
		copy.Type = substituteTypeParameters(node.Type, substitutions)
		copy.Pattern = specializeExpr(node.Pattern, substitutions)
		copy.Value = specializeExpr(node.Value, substitutions)
		return &copy
	case *parser.ReturnStmt:
		copy := *node
		copy.Value = specializeExpr(node.Value, substitutions)
		return &copy
	case *parser.ExprStmt:
		copy := *node
		copy.Value = specializeExpr(node.Value, substitutions)
		return &copy
	case *parser.DeferStmt:
		copy := *node
		copy.Call = specializeExpr(node.Call, substitutions)
		return &copy
	case *parser.AssignStmt:
		copy := *node
		copy.Target = specializeExpr(node.Target, substitutions)
		copy.Value = specializeExpr(node.Value, substitutions)
		return &copy
	case *parser.IfStmt:
		copy := *node
		copy.Condition = specializeExpr(node.Condition, substitutions)
		copy.Then = specializeBlock(node.Then, substitutions)
		copy.Else = specializeStmt(node.Else, substitutions)
		return &copy
	case *parser.WhileStmt:
		copy := *node
		copy.Condition = specializeExpr(node.Condition, substitutions)
		copy.Body = specializeBlock(node.Body, substitutions)
		return &copy
	case *parser.LoopStmt:
		copy := *node
		copy.Body = specializeBlock(node.Body, substitutions)
		return &copy
	case *parser.ForRangeStmt:
		copy := *node
		copy.Start = specializeExpr(node.Start, substitutions)
		copy.End = specializeExpr(node.End, substitutions)
		copy.Body = specializeBlock(node.Body, substitutions)
		return &copy
	case *parser.ForEachStmt:
		copy := *node
		copy.Iterable = specializeExpr(node.Iterable, substitutions)
		copy.Body = specializeBlock(node.Body, substitutions)
		return &copy
	case *parser.MatchStmt:
		copy := &parser.MatchStmt{Value: specializeExpr(node.Value, substitutions), Span: node.Span, Arms: make([]parser.MatchArm, len(node.Arms))}
		for index, arm := range node.Arms {
			copy.Arms[index] = parser.MatchArm{Pattern: specializeExpr(arm.Pattern, substitutions), Guard: specializeExpr(arm.Guard, substitutions), OrGroup: arm.OrGroup, Body: specializeBlock(arm.Body, substitutions), Span: arm.Span}
		}
		return copy
	case *parser.BreakStmt:
		copy := *node
		return &copy
	case *parser.ContinueStmt:
		copy := *node
		return &copy
	default:
		return statement
	}
}

func specializeExpr(expression parser.Expr, substitutions map[string]string) parser.Expr {
	if expression == nil {
		return nil
	}
	switch node := expression.(type) {
	case *parser.RangePattern:
		copy := *node
		copy.Start = specializeExpr(node.Start, substitutions)
		copy.End = specializeExpr(node.End, substitutions)
		return &copy
	case *parser.NameExpr:
		copy := *node
		return &copy
	case *parser.UnitExpr:
		copy := *node
		return &copy
	case *parser.LiteralExpr:
		copy := *node
		return &copy
	case *parser.InterpolatedStringExpr:
		copy := &parser.InterpolatedStringExpr{Span: node.Span, Segments: make([]parser.InterpolatedStringSegment, len(node.Segments))}
		for index, segment := range node.Segments {
			copy.Segments[index] = parser.InterpolatedStringSegment{Text: segment.Text, Value: specializeExpr(segment.Value, substitutions), Span: segment.Span}
		}
		return copy
	case *parser.ArrayExpr:
		copy := &parser.ArrayExpr{Span: node.Span, Elements: make([]parser.Expr, len(node.Elements))}
		for i, element := range node.Elements {
			copy.Elements[i] = specializeExpr(element, substitutions)
		}
		return copy
	case *parser.UnaryExpr:
		copy := *node
		copy.Operand = specializeExpr(node.Operand, substitutions)
		return &copy
	case *parser.BinaryExpr:
		copy := *node
		copy.Left = specializeExpr(node.Left, substitutions)
		copy.Right = specializeExpr(node.Right, substitutions)
		return &copy
	case *parser.CallExpr:
		copy := &parser.CallExpr{Callee: specializeExpr(node.Callee, substitutions), Span: node.Span, TypeArguments: make([]string, len(node.TypeArguments)), Arguments: make([]parser.Expr, len(node.Arguments))}
		for i, argument := range node.TypeArguments {
			copy.TypeArguments[i] = substituteTypeParameters(argument, substitutions)
		}
		for i, argument := range node.Arguments {
			copy.Arguments[i] = specializeExpr(argument, substitutions)
		}
		return copy
	case *parser.FieldExpr:
		copy := *node
		copy.Object = specializeExpr(node.Object, substitutions)
		return &copy
	case *parser.StructLiteralExpr:
		copy := &parser.StructLiteralExpr{Type: substituteTypeParameters(node.Type, substitutions), Span: node.Span, Fields: make([]parser.StructLiteralField, len(node.Fields))}
		for i, field := range node.Fields {
			copy.Fields[i] = parser.StructLiteralField{Name: field.Name, Value: specializeExpr(field.Value, substitutions), Span: field.Span}
		}
		return copy
	case *parser.IndexExpr:
		copy := *node
		copy.Object = specializeExpr(node.Object, substitutions)
		copy.Index = specializeExpr(node.Index, substitutions)
		return &copy
	case *parser.SliceExpr:
		copy := *node
		copy.Object = specializeExpr(node.Object, substitutions)
		copy.Start = specializeExpr(node.Start, substitutions)
		copy.End = specializeExpr(node.End, substitutions)
		return &copy
	case *parser.PropagateExpr:
		copy := *node
		copy.Value = specializeExpr(node.Value, substitutions)
		return &copy
	case *parser.CastExpr:
		copy := *node
		copy.Value = specializeExpr(node.Value, substitutions)
		copy.Type = substituteTypeParameters(node.Type, substitutions)
		return &copy
	case *parser.MatchExpr:
		copy := &parser.MatchExpr{Value: specializeExpr(node.Value, substitutions), Span: node.Span, Arms: make([]parser.MatchExprArm, len(node.Arms))}
		for i, arm := range node.Arms {
			copy.Arms[i] = parser.MatchExprArm{Pattern: specializeExpr(arm.Pattern, substitutions), Guard: specializeExpr(arm.Guard, substitutions), OrGroup: arm.OrGroup, Value: specializeExpr(arm.Value, substitutions), Span: arm.Span}
		}
		return copy
	case *parser.BlockExpr:
		return specializeBlockExpr(node, substitutions)
	case *parser.IfExpr:
		copy := *node
		copy.Condition = specializeExpr(node.Condition, substitutions)
		copy.Then = specializeBlockExpr(node.Then, substitutions)
		copy.Else = specializeBlockExpr(node.Else, substitutions)
		return &copy
	case *parser.ClosureExpr:
		copy := &parser.ClosureExpr{Parameters: make([]parser.Parameter, len(node.Parameters)), Result: substituteTypeParameters(node.Result, substitutions), Body: specializeBlock(node.Body, substitutions), Span: node.Span}
		for i, parameter := range node.Parameters {
			copy.Parameters[i] = parameter
			copy.Parameters[i].Type = substituteTypeParameters(parameter.Type, substitutions)
		}
		return copy
	default:
		return expression
	}
}

func specializeBlockExpr(block *parser.BlockExpr, substitutions map[string]string) *parser.BlockExpr {
	if block == nil {
		return nil
	}
	copy := &parser.BlockExpr{Span: block.Span, Statements: make([]parser.Stmt, len(block.Statements)), Value: specializeExpr(block.Value, substitutions)}
	for i, statement := range block.Statements {
		copy.Statements[i] = specializeStmt(statement, substitutions)
	}
	return copy
}
