package lower

import (
	"strings"

	"vex/compiler/hir"
	"vex/compiler/lexer"
	"vex/compiler/mir"
	"vex/compiler/parser"
	"vex/compiler/sema"
	"vex/compiler/source"
)

func buildHIRBlockExpr(block *parser.BlockExpr, resultType string, types *sema.Result) (*hir.BlockExpr, bool) {
	if block == nil || block.Value == nil || resultType == "" {
		return nil, false
	}
	statements, ok := buildHIRBlock(&parser.BlockStmt{Statements: block.Statements, Span: block.Span}, types)
	if !ok {
		return nil, false
	}
	value, ok := buildHIRExpr(block.Value, types)
	if !ok {
		return nil, false
	}
	return &hir.BlockExpr{Type: resultType, Statements: statements.Statements, Value: value, Span: block.Span}, true
}

// buildHIRExpr converts only expressions with complete typed HIR forms. A
// false result leaves the caller free to use the existing AST lowering path.
func buildHIRExpr(expression parser.Expr, types *sema.Result) (hir.Expr, bool) {
	if expression == nil || types == nil {
		return nil, false
	}
	typ, typed := types.ExprTypes[expression]
	if !typed {
		return nil, false
	}
	switch node := expression.(type) {
	case *parser.UnitExpr:
		return &hir.UnitExpr{Span: node.Span}, true
	case *parser.LiteralExpr:
		return &hir.LiteralExpr{Type: typ.Name, Kind: node.Kind, Text: node.Text, Span: node.Span}, true
	case *parser.InterpolatedStringExpr:
		segments := make([]hir.StringSegment, 0, len(node.Segments))
		for _, segment := range node.Segments {
			var value hir.Expr
			displayTarget := ""
			if segment.Value != nil {
				var ok bool
				value, ok = buildHIRExpr(segment.Value, types)
				if !ok {
					return nil, false
				}
				displayTarget = types.DisplayTargets[segment.Value]
			}
			segments = append(segments, hir.StringSegment{Text: segment.Text, Value: value, DisplayTarget: displayTarget, Span: segment.Span})
		}
		return &hir.InterpolatedStringExpr{Type: typ.Name, Segments: segments, Span: node.Span}, true
	case *parser.NameExpr:
		resolved := &hir.NameExpr{Type: typ.Name, Name: node.Name, Span: node.Span}
		if symbol := types.FunctionValues[node]; symbol != "" {
			resolved.Function = symbol
		}
		if tag, ok := types.EnumTags[node]; ok {
			resolved.EnumTag, resolved.HasEnumTag = tag, true
		}
		return resolved, true
	case *parser.UnaryExpr:
		if node.Operator == lexer.Ampersand {
			if types.BorrowedFields[node] {
				operand, ok := buildHIRExpr(node.Operand, types)
				if !ok {
					return nil, false
				}
				return &hir.BorrowFieldExpr{Type: typ.Name, Operand: operand, Mutable: node.Mutable, Span: node.Span}, true
			}
			if types.BorrowedTemporaries[node] {
				operand, ok := buildHIRExpr(node.Operand, types)
				if !ok {
					return nil, false
				}
				return &hir.BorrowTemporaryExpr{Type: typ.Name, Operand: operand, Mutable: node.Mutable, Span: node.Span}, true
			}
			name, ok := node.Operand.(*parser.NameExpr)
			if !ok {
				return nil, false
			}
			return &hir.BorrowExpr{Type: typ.Name, Name: name.Name, Mutable: node.Mutable, Span: node.Span}, true
		}
		operand, ok := buildHIRExpr(node.Operand, types)
		if !ok {
			return nil, false
		}
		return &hir.UnaryExpr{Type: typ.Name, Operator: node.Operator, Operand: operand, Span: node.Span}, true
	case *parser.BinaryExpr:
		left, ok := buildHIRExpr(node.Left, types)
		if !ok {
			return nil, false
		}
		right, ok := buildHIRExpr(node.Right, types)
		if !ok {
			return nil, false
		}
		return &hir.BinaryExpr{Type: typ.Name, Operator: node.Operator, Left: left, Right: right, Span: node.Span}, true
	case *parser.CastExpr:
		value, ok := buildHIRExpr(node.Value, types)
		if !ok {
			return nil, false
		}
		return &hir.CastExpr{Type: typ.Name, From: value.ExprType(), Value: value, Span: node.Span}, true
	case *parser.ArrayExpr:
		elements, ok := buildHIRElements(node.Elements, types)
		if !ok {
			return nil, false
		}
		return &hir.AggregateExpr{Type: typ.Name, Kind: hir.Array, Elements: elements, Span: node.Span}, true
	case *parser.TupleExpr:
		elements, ok := buildHIRElements(node.Elements, types)
		if !ok {
			return nil, false
		}
		return &hir.AggregateExpr{Type: typ.Name, Kind: hir.Tuple, Elements: elements, Span: node.Span}, true
	case *parser.StructLiteralExpr:
		if typ.Name == "never" {
			return nil, false
		}
		if tag, isEnumVariant := types.EnumTags[node]; isEnumVariant {
			enum := types.Enums[typ.Name]
			if enum == nil || tag < 0 || tag >= len(enum.Variants) {
				return nil, false
			}
			fields := enum.Variants[tag].Fields
			elements := make([]hir.Expr, len(fields))
			for _, initializer := range node.Fields {
				index := -1
				for fieldIndex, field := range fields {
					if field.Name == initializer.Name {
						index = fieldIndex
						break
					}
				}
				if index < 0 {
					return nil, false
				}
				value, ok := buildHIRExpr(initializer.Value, types)
				if !ok {
					return nil, false
				}
				elements[index] = value
			}
			for _, element := range elements {
				if element == nil {
					return nil, false
				}
			}
			return &hir.AggregateExpr{Type: typ.Name, Kind: hir.EnumPayload, Tag: tag, Elements: elements, Span: node.Span}, true
		}
		structure := types.Structs[typ.Name]
		if structure == nil {
			return nil, false
		}
		elements := make([]hir.Expr, len(structure.Fields))
		for _, initializer := range node.Fields {
			index := -1
			for fieldIndex, field := range structure.Fields {
				if field.Name == initializer.Name {
					index = fieldIndex
					break
				}
			}
			if index < 0 {
				return nil, false
			}
			value, ok := buildHIRExpr(initializer.Value, types)
			if !ok {
				return nil, false
			}
			elements[index] = value
		}
		for _, element := range elements {
			if element == nil {
				return nil, false
			}
		}
		return &hir.AggregateExpr{Type: typ.Name, Kind: hir.Struct, Elements: elements, Span: node.Span}, true
	case *parser.FieldExpr:
		object, ok := buildHIRExpr(node.Object, types)
		if !ok {
			return nil, false
		}
		fieldIndex, hasFieldIndex := types.FieldIndices[node]
		enumTag, hasEnumTag := types.EnumTags[node]
		if !hasFieldIndex && !hasEnumTag {
			return nil, false
		}
		return &hir.FieldExpr{Type: typ.Name, Object: object, Name: node.Name, Index: fieldIndex, Dereference: types.FieldDereferences[node], EnumTag: enumTag, HasEnumTag: hasEnumTag, Span: node.Span}, true
	case *parser.IndexExpr:
		object, ok := buildHIRExpr(node.Object, types)
		if !ok {
			return nil, false
		}
		index, ok := buildHIRExpr(node.Index, types)
		if !ok {
			return nil, false
		}
		return &hir.IndexExpr{Type: typ.Name, Object: object, Index: index, Span: node.Span}, true
	case *parser.SliceExpr:
		object, ok := buildHIRExpr(node.Object, types)
		if !ok {
			return nil, false
		}
		var start, end hir.Expr
		if node.Start != nil {
			start, ok = buildHIRExpr(node.Start, types)
			if !ok {
				return nil, false
			}
		}
		if node.End != nil {
			end, ok = buildHIRExpr(node.End, types)
			if !ok {
				return nil, false
			}
		}
		return &hir.SliceExpr{Type: typ.Name, Object: object, Start: start, End: end, Span: node.Span}, true
	case *parser.PropagateExpr:
		info, exists := types.Propagations[node]
		if !exists {
			return nil, false
		}
		value, ok := buildHIRExpr(node.Value, types)
		if !ok {
			return nil, false
		}
		sourceEnum, targetEnum := types.Enums[info.SourceType], types.Enums[info.TargetType]
		if sourceEnum == nil || info.FailureTag < 0 || info.FailureTag >= len(sourceEnum.Variants) || targetEnum == nil || info.FailureTag >= len(targetEnum.Variants) {
			return nil, false
		}
		failurePayloadType := ""
		if info.FailureField >= 0 {
			fields := sourceEnum.Variants[info.FailureTag].Fields
			if info.FailureField >= len(fields) {
				return nil, false
			}
			failurePayloadType = fields[info.FailureField].Type
		}
		return &hir.PropagateExpr{Type: typ.Name, Value: value, SourceType: info.SourceType, TargetType: info.TargetType, SuccessTag: info.SuccessTag, FailureTag: info.FailureTag, SuccessField: info.SuccessField, FailureField: info.FailureField, PayloadType: info.PayloadType, FailurePayloadType: failurePayloadType, TargetFailureHasPayload: len(targetEnum.Variants[info.FailureTag].Fields) > 0, Span: node.Span}, true
	case *parser.IfExpr:
		if node.Then == nil || node.Else == nil {
			return nil, false
		}
		condition, ok := buildHIRExpr(node.Condition, types)
		if !ok {
			return nil, false
		}
		thenValue, ok := buildHIRBlockExpr(node.Then, typ.Name, types)
		if !ok {
			return nil, false
		}
		elseValue, ok := buildHIRBlockExpr(node.Else, typ.Name, types)
		if !ok {
			return nil, false
		}
		return &hir.IfExpr{Type: typ.Name, Condition: condition, Then: thenValue, Else: elseValue, Span: node.Span}, true
	case *parser.BlockExpr:
		return buildHIRBlockExpr(node, typ.Name, types)
	case *parser.MatchExpr:
		value, ok := buildHIRExpr(node.Value, types)
		if !ok || len(node.Arms) == 0 {
			return nil, false
		}
		valueType := types.ExprTypes[node.Value].Name
		payloadEnum := false
		if enum := types.Enums[valueType]; enum != nil {
			for _, variant := range enum.Variants {
				if len(variant.Fields) != 0 {
					payloadEnum = true
					break
				}
			}
		}
		arms := make([]hir.MatchArm, 0, len(node.Arms))
		nextGroup := 1
		for armIndex, arm := range node.Arms {
			group := 0
			if arm.OrGroup {
				if armIndex > 0 && node.Arms[armIndex-1].OrGroup && node.Arms[armIndex-1].Value == arm.Value {
					group = arms[len(arms)-1].Group
				} else {
					group = nextGroup
					nextGroup++
				}
				if group == 0 {
					return nil, false
				}
			}
			pattern := hir.MatchPattern{Span: arm.Pattern.SourceSpan()}
			if tag, isVariant := types.EnumTags[arm.Pattern]; isVariant {
				pattern, ok = buildHIREnumPattern(arm.Pattern, valueType, tag, types)
				if !ok {
					return nil, false
				}
			} else if name, isName := arm.Pattern.(*parser.NameExpr); isName {
				pattern.Kind = hir.MatchCatchAll
				if name.Name != "_" {
					pattern.Binding = name.Name
				}
			} else if _, literal := arm.Pattern.(*parser.LiteralExpr); literal {
				pattern.Kind = hir.MatchLiteral
				pattern.Literal, ok = buildHIRExpr(arm.Pattern, types)
				if !ok {
					return nil, false
				}
			} else if rangePattern, isRange := arm.Pattern.(*parser.RangePattern); isRange {
				pattern, ok = buildHIRRangePattern(rangePattern, valueType, types)
				if !ok {
					return nil, false
				}
			} else if structPattern, isStructPattern := arm.Pattern.(*parser.StructLiteralExpr); isStructPattern {
				resolvedType := types.ExprTypes[structPattern].Name
				pattern, ok = buildHIRStructPattern(structPattern, resolvedType, types)
				if !ok || resolvedType != valueType {
					return nil, false
				}
			} else if tuplePattern, isTuplePattern := arm.Pattern.(*parser.TupleExpr); isTuplePattern {
				pattern, ok = buildHIRTuplePattern(tuplePattern, valueType, types)
				if !ok {
					return nil, false
				}
			} else {
				return nil, false
			}
			var guard hir.Expr
			if arm.Guard != nil {
				guard, ok = buildHIRExpr(arm.Guard, types)
				if !ok || guard.ExprType() != "bool" {
					return nil, false
				}
			}
			armValue, ok := buildHIRExpr(arm.Value, types)
			if !ok {
				return nil, false
			}
			arms = append(arms, hir.MatchArm{Pattern: pattern, Guard: guard, Value: armValue, Group: group, Span: arm.Span})
		}
		return &hir.MatchExpr{Type: typ.Name, Value: value, ValueType: valueType, PayloadEnum: payloadEnum, Arms: arms, Span: node.Span}, true
	case *parser.ClosureExpr:
		parameterTypes, resultType, valid := sema.FunctionTypeParts(typ.Name)
		if !valid || len(parameterTypes) != len(node.Parameters) {
			return nil, false
		}
		resolvedParameters := types.ClosureParameters[node]
		parameters := make([]hir.ClosureParameter, len(node.Parameters))
		for index, parameter := range node.Parameters {
			parameterType := parameterTypes[index]
			if index < len(resolvedParameters) {
				parameterType = resolvedParameters[index].Name
			}
			if parameterType == "" || parameterType == "<error>" {
				return nil, false
			}
			parameters[index] = hir.ClosureParameter{Name: parameter.Name, Type: parameterType, Span: parameter.Span}
		}
		captures := make([]hir.ClosureCapture, len(types.ClosureCaptures[node]))
		for index, capture := range types.ClosureCaptures[node] {
			captures[index] = hir.ClosureCapture{Name: capture.Name, Type: capture.Type.Name, Span: capture.Span}
		}
		body, ok := buildHIRBlock(node.Body, types)
		if !ok {
			return nil, false
		}
		return &hir.ClosureExpr{Type: typ.Name, Result: resultType, Parameters: parameters, Captures: captures, Body: body, Span: node.Span}, true
	case *parser.CallExpr:
		if tag, ok := types.EnumTags[node]; ok {
			return buildHIREnumConstructor(typ.Name, tag, node.Arguments, node.Span, types)
		}
		if field, ok := node.Callee.(*parser.FieldExpr); ok {
			if tag, constructor := types.EnumTags[field]; constructor {
				return buildHIREnumConstructor(typ.Name, tag, node.Arguments, node.Span, types)
			}
		}
		target := types.CallTargets[node]
		if target == "text.byte_length" {
			if len(node.Arguments) != 1 {
				return nil, false
			}
			value, ok := buildHIRExpr(node.Arguments[0], types)
			if !ok {
				return nil, false
			}
			return &hir.StringLenExpr{Type: typ.Name, Value: value, Span: node.Span}, true
		}
		if target == "time.duration_ns" || target == "time.duration_as_ns" {
			// The AST lowerer retains the explicit nominal unit-boundary cast.
			return nil, false
		}
		if strings.HasPrefix(target, "math.") {
			arguments, ok := buildHIRElements(node.Arguments, types)
			if !ok {
				return nil, false
			}
			return &hir.MathExpr{Type: typ.Name, Operation: strings.TrimPrefix(target, "math."), Arguments: arguments, Span: node.Span}, true
		}
		if strings.HasPrefix(target, "checked_cast:") {
			if len(node.Arguments) != 1 {
				return nil, false
			}
			value, ok := buildHIRExpr(node.Arguments[0], types)
			if !ok {
				return nil, false
			}
			return &hir.CheckedCastExpr{Type: typ.Name, Target: strings.TrimPrefix(target, "checked_cast:"), Value: value, Span: node.Span}, true
		}
		method, isMethod := types.MethodCalls[node]
		var callee hir.Expr
		var ok bool
		if !isMethod && target == "" {
			callee, ok = buildHIRExpr(node.Callee, types)
			if !ok {
				return nil, false
			}
		}
		arguments, ok := buildHIRElements(node.Arguments, types)
		if !ok {
			return nil, false
		}
		call := &hir.CallExpr{Type: typ.Name, Callee: callee, Target: target, Arguments: arguments, Span: node.Span}
		if isMethod {
			call.Receiver, ok = buildHIRExpr(method.Receiver, types)
			if !ok || target == "" {
				return nil, false
			}
			call.HasReceiver = true
		}
		return call, true
	default:
		return nil, false
	}
}

func buildHIRRangePattern(pattern *parser.RangePattern, typ string, types *sema.Result) (hir.MatchPattern, bool) {
	start, startOK := buildHIRExpr(pattern.Start, types)
	end, endOK := buildHIRExpr(pattern.End, types)
	if !startOK || !endOK || start.ExprType() != typ || end.ExprType() != typ || types.ExprTypes[pattern].Name != typ {
		return hir.MatchPattern{}, false
	}
	return hir.MatchPattern{Kind: hir.MatchRange, Type: typ, RangeStart: start, RangeEnd: end, Inclusive: pattern.Inclusive, Refutable: true, Span: pattern.Span}, true
}

func buildHIREnumConstructor(enumType string, tag int, arguments []parser.Expr, span source.Span, types *sema.Result) (hir.Expr, bool) {
	if enumType == "" || enumType == "never" || enumType == "<error>" {
		return nil, false
	}
	enum := types.Enums[enumType]
	if enum == nil || tag < 0 || tag >= len(enum.Variants) {
		return nil, false
	}
	fields := enum.Variants[tag].Fields
	if len(fields) == 0 && len(arguments) == 1 {
		if _, unit := arguments[0].(*parser.UnitExpr); unit {
			arguments = nil
		}
	}
	if len(arguments) != len(fields) {
		return nil, false
	}
	elements, ok := buildHIRElements(arguments, types)
	if !ok {
		return nil, false
	}
	return &hir.AggregateExpr{Type: enumType, Kind: hir.EnumPayload, Tag: tag, Elements: elements, Span: span}, true
}

func buildHIRStructPattern(pattern *parser.StructLiteralExpr, typ string, types *sema.Result) (hir.MatchPattern, bool) {
	structure := types.Structs[typ]
	if pattern == nil || structure == nil || typ == "" || typ == "<error>" {
		return hir.MatchPattern{}, false
	}
	result := hir.MatchPattern{Kind: hir.MatchStruct, Type: typ, Span: pattern.Span}
	seen := make([]bool, len(structure.Fields))
	for _, initializer := range pattern.Fields {
		index := -1
		for fieldIndex, field := range structure.Fields {
			if field.Name == initializer.Name {
				index = fieldIndex
				break
			}
		}
		if index < 0 || seen[index] {
			return hir.MatchPattern{}, false
		}
		seen[index] = true
		fieldType := structure.Fields[index].Type
		field := hir.MatchStructField{Index: index, Type: fieldType, Span: initializer.Span}
		switch value := initializer.Value.(type) {
		case *parser.NameExpr:
			if value.Name != "_" {
				field.Binding = value.Name
			}
		case *parser.LiteralExpr, *parser.UnaryExpr:
			if !tuplePatternLiteral(initializer.Value) {
				return hir.MatchPattern{}, false
			}
			literal, ok := buildHIRExpr(value, types)
			if !ok {
				return hir.MatchPattern{}, false
			}
			field.Literal = literal
			result.Refutable = true
		case *parser.StructLiteralExpr:
			nested, ok := buildHIRStructPattern(value, fieldType, types)
			if !ok {
				return hir.MatchPattern{}, false
			}
			field.Nested = &nested
			result.Refutable = result.Refutable || nested.Refutable
		default:
			return hir.MatchPattern{}, false
		}
		result.Fields = append(result.Fields, field)
	}
	for _, exists := range seen {
		if !exists {
			return hir.MatchPattern{}, false
		}
	}
	return result, true
}

func buildHIRTuplePattern(pattern *parser.TupleExpr, typ string, types *sema.Result) (hir.MatchPattern, bool) {
	parts, ok := mir.TupleTypeParts(typ)
	if pattern == nil || !ok || len(parts) != len(pattern.Elements) || typ == "" || typ == "<error>" {
		return hir.MatchPattern{}, false
	}
	result := hir.MatchPattern{Kind: hir.MatchTuple, Type: typ, Span: pattern.Span}
	for index, element := range pattern.Elements {
		nested, ok := buildHIRPattern(element, parts[index], types)
		if !ok {
			return hir.MatchPattern{}, false
		}
		field := hir.MatchStructField{Index: index, Type: parts[index], Span: element.SourceSpan()}
		switch nested.Kind {
		case hir.MatchCatchAll:
			field.Binding = nested.Binding
		case hir.MatchLiteral:
			field.Literal = nested.Literal
			result.Refutable = true
		default:
			field.Nested = &nested
			result.Refutable = result.Refutable || nested.Refutable
		}
		result.Fields = append(result.Fields, field)
	}
	return result, true
}

func buildHIRPattern(pattern parser.Expr, typ string, types *sema.Result) (hir.MatchPattern, bool) {
	if pattern == nil || types == nil || typ == "" || typ == "<error>" {
		return hir.MatchPattern{}, false
	}
	if tag, ok := types.EnumTags[pattern]; ok {
		return buildHIREnumPattern(pattern, typ, tag, types)
	}
	switch node := pattern.(type) {
	case *parser.NameExpr:
		result := hir.MatchPattern{Kind: hir.MatchCatchAll, Type: typ, Span: node.Span}
		if node.Name != "_" {
			result.Binding = node.Name
		}
		return result, true
	case *parser.LiteralExpr, *parser.UnaryExpr:
		if !tuplePatternLiteral(pattern) {
			return hir.MatchPattern{}, false
		}
		literal, ok := buildHIRExpr(pattern, types)
		if !ok {
			return hir.MatchPattern{}, false
		}
		return hir.MatchPattern{Kind: hir.MatchLiteral, Type: typ, Literal: literal, Refutable: true, Span: pattern.SourceSpan()}, true
	case *parser.TupleExpr:
		return buildHIRTuplePattern(node, typ, types)
	case *parser.StructLiteralExpr:
		if tag, ok := types.EnumTags[pattern]; ok {
			return buildHIREnumPattern(pattern, typ, tag, types)
		}
		return buildHIRStructPattern(node, typ, types)
	default:
		return hir.MatchPattern{}, false
	}
}

func buildHIREnumPattern(pattern parser.Expr, typ string, tag int, types *sema.Result) (hir.MatchPattern, bool) {
	enum := types.Enums[typ]
	if enum == nil || tag < 0 || tag >= len(enum.Variants) {
		return hir.MatchPattern{}, false
	}
	variant := enum.Variants[tag]
	result := hir.MatchPattern{Kind: hir.MatchEnumVariant, Type: typ, Tag: tag, Refutable: true, Span: pattern.SourceSpan()}
	var children []parser.Expr
	if call, ok := pattern.(*parser.CallExpr); ok {
		if len(variant.Fields) == 0 || len(call.Arguments) != len(variant.Fields) {
			return hir.MatchPattern{}, false
		}
		children = call.Arguments
	} else if named, ok := pattern.(*parser.StructLiteralExpr); ok {
		if len(variant.Fields) == 0 || len(named.Fields) != len(variant.Fields) {
			return hir.MatchPattern{}, false
		}
		children = make([]parser.Expr, len(variant.Fields))
		seen := make([]bool, len(variant.Fields))
		for _, initializer := range named.Fields {
			index := -1
			for fieldIndex, field := range variant.Fields {
				if field.Name == initializer.Name {
					index = fieldIndex
					break
				}
			}
			if index < 0 || seen[index] {
				return hir.MatchPattern{}, false
			}
			seen[index] = true
			children[index] = initializer.Value
		}
		for _, exists := range seen {
			if !exists {
				return hir.MatchPattern{}, false
			}
		}
	} else if len(variant.Fields) != 0 {
		return hir.MatchPattern{}, false
	}
	fields := make([]hir.MatchStructField, 0, len(children))
	payloadBindings := make([]hir.BindingPattern, 0, len(children))
	simpleBindings := true
	for index, child := range children {
		fieldType := variant.Fields[index].Type
		nested, ok := buildHIRPattern(child, fieldType, types)
		if !ok || nested.Kind == hir.MatchEnumVariant && nested.Type != fieldType {
			return hir.MatchPattern{}, false
		}
		field := hir.MatchStructField{Index: index, Type: fieldType, Span: child.SourceSpan()}
		switch nested.Kind {
		case hir.MatchCatchAll:
			field.Binding = nested.Binding
			payloadBindings = append(payloadBindings, hir.BindingPattern{Name: bindingName(nested.Binding), Type: fieldType, Span: child.SourceSpan()})
		case hir.MatchLiteral:
			field.Literal = nested.Literal
			simpleBindings = false
		default:
			field.Nested = &nested
			simpleBindings = false
		}
		fields = append(fields, field)
	}
	if simpleBindings {
		result.Payload = payloadBindings
	} else {
		result.Fields = fields
	}
	return result, true
}

func bindingName(name string) string {
	if name == "" {
		return "_"
	}
	return name
}

func buildHIRElements(elements []parser.Expr, types *sema.Result) ([]hir.Expr, bool) {
	lowered := make([]hir.Expr, 0, len(elements))
	for _, element := range elements {
		expression, ok := buildHIRExpr(element, types)
		if !ok {
			return nil, false
		}
		lowered = append(lowered, expression)
	}
	return lowered, true
}

func buildHIRBlock(block *parser.BlockStmt, types *sema.Result) (*hir.BlockStmt, bool) {
	if block == nil || types == nil {
		return nil, false
	}
	result := &hir.BlockStmt{Span: block.Span, Statements: make([]hir.Stmt, 0, len(block.Statements))}
	for _, statement := range block.Statements {
		converted, ok := buildHIRStmt(statement, types)
		if !ok {
			return nil, false
		}
		result.Statements = append(result.Statements, converted)
	}
	return result, true
}

func buildHIRBindingPattern(pattern parser.Expr, types *sema.Result) (*hir.BindingPattern, bool) {
	if pattern == nil || types == nil {
		return nil, false
	}
	typ, ok := types.ExprTypes[pattern]
	if !ok || typ.Name == "" {
		return nil, false
	}
	result := &hir.BindingPattern{Type: typ.Name, Span: pattern.SourceSpan()}
	switch node := pattern.(type) {
	case *parser.NameExpr:
		result.Name = node.Name
	case *parser.TupleExpr:
		result.Elements = make([]hir.BindingPattern, 0, len(node.Elements))
		for _, element := range node.Elements {
			child, supported := buildHIRBindingPattern(element, types)
			if !supported {
				return nil, false
			}
			result.Elements = append(result.Elements, *child)
		}
	case *parser.StructLiteralExpr:
		structure := types.Structs[typ.Name]
		if structure == nil || len(structure.Fields) != len(node.Fields) {
			return nil, false
		}
		result.Struct = true
		result.Fields = make([]hir.BindingField, len(node.Fields))
		seen := make([]bool, len(structure.Fields))
		for _, field := range node.Fields {
			index := -1
			for fieldIndex, declaration := range structure.Fields {
				if declaration.Name == field.Name {
					index = fieldIndex
					break
				}
			}
			if index < 0 || seen[index] {
				return nil, false
			}
			seen[index] = true
			child, supported := buildHIRBindingPattern(field.Value, types)
			if !supported || child.Type != structure.Fields[index].Type {
				return nil, false
			}
			result.Fields[index] = hir.BindingField{Index: index, Pattern: *child, Span: field.Span}
		}
		for _, present := range seen {
			if !present {
				return nil, false
			}
		}
	default:
		return nil, false
	}
	return result, true
}

func buildHIRStmt(statement parser.Stmt, types *sema.Result) (hir.Stmt, bool) {
	if statement == nil || types == nil {
		return nil, false
	}
	switch node := statement.(type) {
	case *parser.BlockStmt:
		return buildHIRBlock(node, types)
	case *parser.LetStmt:
		name := node.Name
		var bindingPattern *hir.BindingPattern
		if node.Pattern != nil {
			switch pattern := node.Pattern.(type) {
			case *parser.NameExpr:
				name = pattern.Name
			case *parser.TupleExpr:
				var ok bool
				bindingPattern, ok = buildHIRBindingPattern(pattern, types)
				if !ok {
					return nil, false
				}
			case *parser.StructLiteralExpr:
				var ok bool
				bindingPattern, ok = buildHIRBindingPattern(pattern, types)
				if !ok {
					return nil, false
				}
			default:
				return nil, false
			}
		}
		var value hir.Expr
		var ok bool
		if node.Value != nil {
			value, ok = buildHIRExpr(node.Value, types)
			if !ok {
				return nil, false
			}
		}
		valueType := node.Type
		if valueType == "" && value != nil {
			valueType = value.ExprType()
		}
		if (name == "" && bindingPattern == nil) || valueType == "" {
			return nil, false
		}
		return &hir.LetStmt{Name: name, Type: valueType, Mutable: node.Mutable, Pattern: bindingPattern, Value: value, Span: node.Span}, true
	case *parser.ReturnStmt:
		var value hir.Expr
		var ok bool
		if node.Value != nil {
			value, ok = buildHIRExpr(node.Value, types)
			if !ok {
				return nil, false
			}
		}
		return &hir.ReturnStmt{Value: value, Span: node.Span}, true
	case *parser.ExprStmt:
		value, ok := buildHIRExpr(node.Value, types)
		if !ok {
			return nil, false
		}
		return &hir.ExprStmt{Value: value, Span: node.Span}, true
	case *parser.AssignStmt:
		var supportedTarget bool
		switch target := node.Target.(type) {
		case *parser.NameExpr:
			supportedTarget = true
		case *parser.UnaryExpr:
			supportedTarget = target.Operator == lexer.Star
		case *parser.FieldExpr:
			supportedTarget = hirFieldAssignmentTarget(target, types)
		case *parser.IndexExpr:
			objectType := types.ExprTypes[target.Object].Name
			if _, mutable, isSlice := lowerSliceTypeParts(objectType); isSlice {
				supportedTarget = mutable
			} else if _, _, isArray := lowerArrayParts(objectType); isArray {
				_, supportedTarget = target.Object.(*parser.NameExpr)
			}
		}
		if !supportedTarget {
			return nil, false
		}
		target, ok := buildHIRExpr(node.Target, types)
		if !ok {
			return nil, false
		}
		value, ok := buildHIRExpr(node.Value, types)
		if !ok {
			return nil, false
		}
		typ := target.ExprType()
		if typ == "" {
			return nil, false
		}
		return &hir.AssignStmt{Target: target, Type: typ, Operator: node.Operator, Value: value, Span: node.Span}, true
	case *parser.IfStmt:
		condition, ok := buildHIRExpr(node.Condition, types)
		if !ok || node.Then == nil {
			return nil, false
		}
		thenBlock, ok := buildHIRBlock(node.Then, types)
		if !ok {
			return nil, false
		}
		var elseStmt hir.Stmt
		if node.Else != nil {
			elseStmt, ok = buildHIRStmt(node.Else, types)
			if !ok {
				return nil, false
			}
		}
		return &hir.IfStmt{Condition: condition, Then: thenBlock, Else: elseStmt, Span: node.Span}, true
	case *parser.BreakStmt:
		return &hir.BreakStmt{Span: node.Span}, true
	case *parser.ContinueStmt:
		return &hir.ContinueStmt{Span: node.Span}, true
	case *parser.MatchStmt:
		value, ok := buildHIRExpr(node.Value, types)
		if !ok || len(node.Arms) == 0 {
			return nil, false
		}
		valueType := value.ExprType()
		payloadEnum := false
		if enum := types.Enums[valueType]; enum != nil {
			for _, variant := range enum.Variants {
				if len(variant.Fields) > 0 {
					payloadEnum = true
					break
				}
			}
		}
		arms := make([]hir.MatchStmtArm, 0, len(node.Arms))
		nextGroup := 1
		for armIndex, arm := range node.Arms {
			group := 0
			if arm.OrGroup {
				if armIndex > 0 && node.Arms[armIndex-1].OrGroup && node.Arms[armIndex-1].Body == arm.Body {
					group = arms[len(arms)-1].Group
				} else {
					group = nextGroup
					nextGroup++
				}
				if group == 0 {
					return nil, false
				}
			}
			pattern := hir.MatchPattern{Span: arm.Pattern.SourceSpan()}
			if tag, isVariant := types.EnumTags[arm.Pattern]; isVariant {
				pattern, ok = buildHIREnumPattern(arm.Pattern, valueType, tag, types)
				if !ok {
					return nil, false
				}
			} else if name, isName := arm.Pattern.(*parser.NameExpr); isName {
				pattern.Kind = hir.MatchCatchAll
				if name.Name != "_" {
					pattern.Binding = name.Name
				}
			} else if _, literal := arm.Pattern.(*parser.LiteralExpr); literal {
				pattern.Kind = hir.MatchLiteral
				pattern.Literal, ok = buildHIRExpr(arm.Pattern, types)
				if !ok {
					return nil, false
				}
			} else if rangePattern, isRange := arm.Pattern.(*parser.RangePattern); isRange {
				pattern, ok = buildHIRRangePattern(rangePattern, valueType, types)
				if !ok {
					return nil, false
				}
			} else if structPattern, isStructPattern := arm.Pattern.(*parser.StructLiteralExpr); isStructPattern {
				pattern, ok = buildHIRStructPattern(structPattern, valueType, types)
				if !ok {
					return nil, false
				}
			} else if tuplePattern, isTuplePattern := arm.Pattern.(*parser.TupleExpr); isTuplePattern {
				pattern, ok = buildHIRTuplePattern(tuplePattern, valueType, types)
				if !ok {
					return nil, false
				}
			} else {
				return nil, false
			}
			var guard hir.Expr
			if arm.Guard != nil {
				guard, ok = buildHIRExpr(arm.Guard, types)
				if !ok {
					return nil, false
				}
			}
			body, ok := buildHIRBlock(arm.Body, types)
			if !ok {
				return nil, false
			}
			arms = append(arms, hir.MatchStmtArm{Pattern: pattern, Guard: guard, Body: body, Group: group, Span: arm.Span})
		}
		return &hir.MatchStmt{Value: value, ValueType: valueType, PayloadEnum: payloadEnum, Returns: types.MatchReturns[node], Arms: arms, Span: node.Span}, true
	case *parser.WhileStmt:
		condition, ok := buildHIRExpr(node.Condition, types)
		if !ok {
			return nil, false
		}
		body, ok := buildHIRBlock(node.Body, types)
		if !ok {
			return nil, false
		}
		return &hir.WhileStmt{Condition: condition, Body: body, Span: node.Span}, true
	case *parser.LoopStmt:
		body, ok := buildHIRBlock(node.Body, types)
		if !ok {
			return nil, false
		}
		return &hir.LoopStmt{Body: body, Span: node.Span}, true
	case *parser.ForRangeStmt:
		start, ok := buildHIRExpr(node.Start, types)
		if !ok {
			return nil, false
		}
		end, ok := buildHIRExpr(node.End, types)
		if !ok || start.ExprType() != end.ExprType() {
			return nil, false
		}
		body, ok := buildHIRBlock(node.Body, types)
		if !ok {
			return nil, false
		}
		return &hir.ForRangeStmt{Name: node.Name, Type: start.ExprType(), Start: start, End: end, Inclusive: node.Inclusive, Body: body, Span: node.Span}, true
	case *parser.ForEachStmt:
		iterable, ok := buildHIRExpr(node.Iterable, types)
		if !ok {
			return nil, false
		}
		body, ok := buildHIRBlock(node.Body, types)
		if !ok {
			return nil, false
		}
		return &hir.ForEachStmt{Name: node.Name, IterableType: iterable.ExprType(), Iterable: iterable, Body: body, Span: node.Span}, true
	case *parser.DeferStmt:
		call, ok := node.Call.(*parser.CallExpr)
		if !ok {
			return nil, false
		}
		if _, named := call.Callee.(*parser.NameExpr); !named {
			return nil, false
		}
		expression, ok := buildHIRExpr(call, types)
		if !ok {
			return nil, false
		}
		hirCall, ok := expression.(*hir.CallExpr)
		if !ok || hirCall.HasReceiver {
			return nil, false
		}
		return &hir.DeferStmt{Call: hirCall, Span: node.Span}, true
	default:
		return nil, false
	}
}

// hirFieldAssignmentTarget represents field paths rooted in a local binding.
// The resolved HIR field nodes retain dereference and index metadata needed to
// form an address through either value or reference fields.
func hirFieldAssignmentTarget(target *parser.FieldExpr, types *sema.Result) bool {
	if target == nil || types == nil {
		return false
	}
	for current := parser.Expr(target); ; {
		field, ok := current.(*parser.FieldExpr)
		if !ok {
			name, isName := current.(*parser.NameExpr)
			if !isName {
				return false
			}
			rootType := types.ExprTypes[name].Name
			return rootType != ""
		}
		if types.ExprTypes[field].Name == "" {
			return false
		}
		if _, resolved := types.FieldIndices[field]; !resolved {
			return false
		}
		current = field.Object
	}
}
