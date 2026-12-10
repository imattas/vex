package sema

import (
	"strconv"

	"vex/compiler/lexer"
	"vex/compiler/parser"
)

const maxMatchCoverageSteps = 50000

type coveragePattern struct {
	constructor string
	arguments   []coveragePattern
	wildcard    bool
}

type coverageConstructor struct {
	key        string
	fieldTypes []string
}

type matchCoverageResult struct {
	unreachable []bool
	exhaustive  bool
}

// analyzeMatchCoverage uses constructor specialization instead of enumerating
// the Cartesian product of every finite leaf. A bounded search fails closed:
// exhausted work is treated as useful (not proven covered).
func (c *checker) analyzeMatchCoverage(typ string, patterns []parser.Expr, guarded []bool) matchCoverageResult {
	result := matchCoverageResult{unreachable: make([]bool, len(patterns))}
	matrix := make([][]coveragePattern, 0, len(patterns))
	steps := maxMatchCoverageSteps
	for index, expression := range patterns {
		alternatives, valid := c.coverageAlternatives(expression, typ, 0)
		if !valid || len(alternatives) == 0 {
			continue
		}
		useful := false
		for _, alternative := range alternatives {
			if c.coverageUseful(matrix, []coveragePattern{alternative}, []string{typ}, &steps) {
				useful = true
			}
		}
		result.unreachable[index] = !useful
		if index < len(guarded) && guarded[index] {
			continue
		}
		for _, alternative := range alternatives {
			matrix = append(matrix, []coveragePattern{alternative})
		}
	}
	steps = maxMatchCoverageSteps
	wildcard := coveragePattern{wildcard: true}
	result.exhaustive = !c.coverageUseful(matrix, []coveragePattern{wildcard}, []string{typ}, &steps)
	return result
}

func containsNestedEnumConstructor(pattern parser.Expr, insideConstructor bool) bool {
	switch node := pattern.(type) {
	case *parser.BinaryExpr:
		if node.Operator == lexer.Pipe {
			return true
		}
	case *parser.CallExpr:
		if insideConstructor {
			return true
		}
		for _, child := range node.Arguments {
			if containsNestedEnumConstructor(child, true) {
				return true
			}
		}
	case *parser.FieldExpr:
		return insideConstructor
	case *parser.TupleExpr:
		for _, child := range node.Elements {
			if containsNestedEnumConstructor(child, insideConstructor) {
				return true
			}
		}
	case *parser.StructLiteralExpr:
		for _, field := range node.Fields {
			if containsNestedEnumConstructor(field.Value, true) {
				return true
			}
		}
	}
	return false
}

func (c *checker) hasTopLevelEnumTag(patterns []parser.Expr, tag int) bool {
	for _, pattern := range patterns {
		if actual, ok := c.result.EnumTags[pattern]; ok && actual == tag {
			return true
		}
	}
	return false
}

func (c *checker) coverageAlternatives(expression parser.Expr, typ string, depth int) ([]coveragePattern, bool) {
	if depth > 128 {
		return nil, false
	}
	if binary, ok := expression.(*parser.BinaryExpr); ok && binary.Operator == lexer.Pipe {
		left, leftOK := c.coverageAlternatives(binary.Left, typ, depth+1)
		right, rightOK := c.coverageAlternatives(binary.Right, typ, depth+1)
		return append(left, right...), leftOK && rightOK
	}
	wild := func() ([]coveragePattern, bool) {
		return []coveragePattern{{wildcard: true}}, true
	}
	nameVariant := func(name string) (coverageConstructor, bool) {
		enumeration := c.coverageEnum(typ)
		if enumeration == nil {
			return coverageConstructor{}, false
		}
		for tag, variant := range enumeration.Variants {
			if variant.Name == name {
				return coverageConstructor{key: enumCoverageKey(typ, tag), fieldTypes: coverageFieldTypes(variant.Fields)}, true
			}
		}
		return coverageConstructor{}, false
	}
	constructorWithChildren := func(spec coverageConstructor, children []parser.Expr) ([]coveragePattern, bool) {
		if len(children) != len(spec.fieldTypes) {
			return nil, false
		}
		choices := make([][]coveragePattern, len(children))
		for index, child := range children {
			alternatives, ok := c.coverageAlternatives(child, spec.fieldTypes[index], depth+1)
			if !ok || len(alternatives) == 0 {
				return nil, false
			}
			choices[index] = alternatives
		}
		result := []coveragePattern{{constructor: spec.key, arguments: make([]coveragePattern, len(children))}}
		for index, alternatives := range choices {
			next := make([]coveragePattern, 0, len(result)*len(alternatives))
			for _, prefix := range result {
				for _, alternative := range alternatives {
					copy := coveragePattern{constructor: prefix.constructor, arguments: append([]coveragePattern(nil), prefix.arguments...)}
					copy.arguments[index] = alternative
					next = append(next, copy)
				}
			}
			if len(next) > 1024 {
				return nil, false
			}
			result = next
		}
		return result, true
	}

	switch node := expression.(type) {
	case *parser.RangePattern:
		// Integer domains are open-ended. Range patterns are checked by sema,
		// but do not make the match exhaustive or prove later ranges unreachable.
		return nil, false
	case *parser.NameExpr:
		if node.Name != "_" {
			if spec, ok := nameVariant(node.Name); ok {
				children := make([]parser.Expr, len(spec.fieldTypes))
				for index := range children {
					children[index] = &parser.NameExpr{Name: "_", Span: node.Span}
				}
				return constructorWithChildren(spec, children)
			}
		}
		return wild()
	case *parser.UnitExpr:
		if typ == "void" {
			return []coveragePattern{{constructor: "unit"}}, true
		}
	case *parser.LiteralExpr, *parser.UnaryExpr:
		if isLiteralPattern(expression) {
			key, ok := literalPatternKey(expression, Type{Name: typ})
			if !ok {
				return nil, false
			}
			if typ == "bool" {
				return []coveragePattern{{constructor: key}}, true
			}
			return []coveragePattern{{constructor: "literal:" + typ + ":" + key}}, true
		}
	case *parser.TupleExpr:
		parts, ok := tupleTypeParts(typ)
		if !ok || len(parts) != len(node.Elements) {
			return nil, false
		}
		return constructorWithChildren(coverageConstructor{key: tupleCoverageKey(len(parts)), fieldTypes: parts}, node.Elements)
	case *parser.FieldExpr:
		if base, ok := node.Object.(*parser.NameExpr); ok {
			if enumName, tag, variant, found := c.enumVariantForPath(base.Name + "." + node.Name); found && enumName == typ {
				children := make([]parser.Expr, len(variant.Fields))
				for index := range children {
					children[index] = &parser.NameExpr{Name: "_", Span: node.Span}
				}
				return constructorWithChildren(coverageConstructor{key: enumCoverageKey(typ, tag), fieldTypes: coverageFieldTypes(variant.Fields)}, children)
			}
		}
	case *parser.CallExpr:
		name := ""
		switch callee := node.Callee.(type) {
		case *parser.NameExpr:
			name = callee.Name
		case *parser.FieldExpr:
			if base, ok := callee.Object.(*parser.NameExpr); ok {
				name = base.Name + "." + callee.Name
			}
		}
		if enumName, tag, variant, found := c.enumVariantForPath(name); found && enumName == typ {
			return constructorWithChildren(coverageConstructor{key: enumCoverageKey(typ, tag), fieldTypes: coverageFieldTypes(variant.Fields)}, node.Arguments)
		}
		if enumeration := c.coverageEnum(typ); enumeration != nil {
			for tag, variant := range enumeration.Variants {
				if variant.Name == name {
					return constructorWithChildren(coverageConstructor{key: enumCoverageKey(typ, tag), fieldTypes: coverageFieldTypes(variant.Fields)}, node.Arguments)
				}
			}
		}
	case *parser.StructLiteralExpr:
		if enumName, tag, variant, isVariant := c.enumVariantForPath(node.Type); isVariant && enumName == typ {
			values := make(map[string]parser.Expr, len(node.Fields))
			for _, field := range node.Fields {
				values[field.Name] = field.Value
			}
			children := make([]parser.Expr, len(variant.Fields))
			for index, field := range variant.Fields {
				value := values[field.Name]
				if value == nil {
					return nil, false
				}
				children[index] = value
			}
			return constructorWithChildren(coverageConstructor{key: enumCoverageKey(typ, tag), fieldTypes: coverageFieldTypes(variant.Fields)}, children)
		}
		structure := c.structs[typ]
		if structure != nil && node.Type == typ {
			values := make(map[string]parser.Expr, len(node.Fields))
			for _, field := range node.Fields {
				values[field.Name] = field.Value
			}
			children := make([]parser.Expr, len(structure.Fields))
			fieldTypes := make([]string, len(structure.Fields))
			for index, field := range structure.Fields {
				value := values[field.Name]
				if value == nil {
					return nil, false
				}
				children[index], fieldTypes[index] = value, field.Type
			}
			return constructorWithChildren(coverageConstructor{key: "struct:" + typ, fieldTypes: fieldTypes}, children)
		}
	}
	return nil, false
}

func (c *checker) coverageEnum(typ string) *parser.EnumDecl {
	enumeration := c.enums[typ]
	if enumeration == nil {
		if _, _, generic := genericTypeParts(typ); generic {
			c.instantiateGenericEnum(typ)
			enumeration = c.enums[typ]
		}
	}
	return enumeration
}

func (c *checker) coverageConstructors(typ string) ([]coverageConstructor, bool) {
	if typ == "bool" {
		return []coverageConstructor{{key: "bool:false"}, {key: "bool:true"}}, true
	}
	if typ == "void" {
		return []coverageConstructor{{key: "unit"}}, true
	}
	if parts, tuple := tupleTypeParts(typ); tuple {
		return []coverageConstructor{{key: tupleCoverageKey(len(parts)), fieldTypes: parts}}, true
	}
	if enumeration := c.coverageEnum(typ); enumeration != nil && len(enumeration.Variants) != 0 {
		constructors := make([]coverageConstructor, len(enumeration.Variants))
		for tag, variant := range enumeration.Variants {
			constructors[tag] = coverageConstructor{key: enumCoverageKey(typ, tag), fieldTypes: coverageFieldTypes(variant.Fields)}
		}
		return constructors, true
	}
	if structure := c.structs[typ]; structure != nil {
		fieldTypes := make([]string, len(structure.Fields))
		for index, field := range structure.Fields {
			fieldTypes[index] = field.Type
		}
		return []coverageConstructor{{key: "struct:" + typ, fieldTypes: fieldTypes}}, true
	}
	return nil, false
}

func coverageFieldTypes(fields []parser.EnumField) []string {
	types := make([]string, len(fields))
	for index, field := range fields {
		types[index] = field.Type
	}
	return types
}

func enumCoverageKey(typ string, tag int) string { return "enum:" + typ + ":" + strconv.Itoa(tag) }
func tupleCoverageKey(size int) string           { return "tuple:" + strconv.Itoa(size) }

func specializeCoverageMatrix(matrix [][]coveragePattern, constructor coverageConstructor) [][]coveragePattern {
	result := make([][]coveragePattern, 0, len(matrix))
	for _, row := range matrix {
		if len(row) == 0 {
			continue
		}
		head := row[0]
		var prefix []coveragePattern
		if head.wildcard {
			prefix = make([]coveragePattern, len(constructor.fieldTypes))
			for index := range prefix {
				prefix[index].wildcard = true
			}
		} else if head.constructor == constructor.key && len(head.arguments) == len(constructor.fieldTypes) {
			prefix = head.arguments
		} else {
			continue
		}
		result = append(result, append(append([]coveragePattern(nil), prefix...), row[1:]...))
	}
	return result
}

func defaultCoverageMatrix(matrix [][]coveragePattern) [][]coveragePattern {
	result := make([][]coveragePattern, 0, len(matrix))
	for _, row := range matrix {
		if len(row) != 0 && row[0].wildcard {
			result = append(result, append([]coveragePattern(nil), row[1:]...))
		}
	}
	return result
}

func (c *checker) coverageUseful(matrix [][]coveragePattern, vector []coveragePattern, types []string, steps *int) bool {
	*steps--
	if *steps < 0 || len(vector) != len(types) {
		return true
	}
	if len(vector) == 0 {
		return len(matrix) == 0
	}
	for _, row := range matrix {
		if len(row) != len(vector) {
			continue
		}
		coversEveryValue := true
		for _, item := range row {
			coversEveryValue = coversEveryValue && item.wildcard
		}
		if coversEveryValue {
			return false
		}
	}
	pattern := vector[0]
	if !pattern.wildcard {
		constructors, _ := c.coverageConstructors(types[0])
		var constructor coverageConstructor
		found := false
		for _, candidate := range constructors {
			if candidate.key == pattern.constructor {
				constructor, found = candidate, true
				break
			}
		}
		if !found {
			constructor = coverageConstructor{key: pattern.constructor}
		}
		return c.coverageUseful(specializeCoverageMatrix(matrix, constructor), append(append([]coveragePattern(nil), pattern.arguments...), vector[1:]...), append(append([]string(nil), constructor.fieldTypes...), types[1:]...), steps)
	}
	constructors, complete := c.coverageConstructors(types[0])
	if complete {
		for _, constructor := range constructors {
			wildcards := make([]coveragePattern, len(constructor.fieldTypes))
			for index := range wildcards {
				wildcards[index].wildcard = true
			}
			specializedVector := append(append(wildcards, vector[1:]...), coveragePattern{})
			specializedVector = specializedVector[:len(wildcards)+len(vector)-1]
			specializedTypes := append(append([]string(nil), constructor.fieldTypes...), types[1:]...)
			if c.coverageUseful(specializeCoverageMatrix(matrix, constructor), specializedVector, specializedTypes, steps) {
				return true
			}
		}
		return false
	}
	return c.coverageUseful(defaultCoverageMatrix(matrix), vector[1:], types[1:], steps)
}
