package sema

import (
	"strings"
	"unicode"

	"vex/compiler/parser"
)

func preludeEnums() []*parser.EnumDecl {
	return []*parser.EnumDecl{
		{Name: "Option", TypeParameters: []string{"T"}, Variants: []parser.EnumVariant{
			{Name: "Some", Fields: []parser.EnumField{{Type: "T"}}}, {Name: "None"},
		}},
		{Name: "Result", TypeParameters: []string{"T", "E"}, Variants: []parser.EnumVariant{
			{Name: "Ok", Fields: []parser.EnumField{{Type: "T"}}}, {Name: "Err", Fields: []parser.EnumField{{Type: "E"}}},
		}},
	}
}

func genericTypeParts(name string) (base string, args []string, ok bool) {
	open := strings.IndexByte(name, '<')
	if open <= 0 || !strings.HasSuffix(name, ">") {
		return "", nil, false
	}
	base = name[:open]
	if strings.ContainsAny(base, "<> ") {
		return "", nil, false
	}
	start, depth := open+1, 0
	for i := open + 1; i < len(name)-1; i++ {
		switch name[i] {
		case '<':
			depth++
		case '>':
			depth--
		case ',':
			if depth == 0 {
				arg := strings.TrimSpace(name[start:i])
				if arg == "" {
					return "", nil, false
				}
				args = append(args, arg)
				start = i + 1
			}
		}
	}
	if depth != 0 {
		return "", nil, false
	}
	last := strings.TrimSpace(name[start : len(name)-1])
	if last == "" {
		return "", nil, false
	}
	args = append(args, last)
	return base, args, true
}

func substituteTypeParameters(name string, parameters map[string]string) string {
	var result strings.Builder
	for i := 0; i < len(name); {
		if unicode.IsLetter(rune(name[i])) || name[i] == '_' {
			start := i
			for i < len(name) && (unicode.IsLetter(rune(name[i])) || unicode.IsDigit(rune(name[i])) || name[i] == '_') {
				i++
			}
			word := name[start:i]
			if replacement, ok := parameters[word]; ok {
				result.WriteString(replacement)
			} else {
				result.WriteString(word)
			}
			continue
		}
		result.WriteByte(name[i])
		i++
	}
	return result.String()
}

func (c *checker) instantiateGenericEnum(name string) bool {
	base, args, ok := genericTypeParts(name)
	if !ok {
		return false
	}
	declaration := c.enums[base]
	if declaration == nil || len(declaration.TypeParameters) == 0 || len(args) != len(declaration.TypeParameters) {
		return false
	}
	if existing := c.enums[name]; existing != nil {
		return true
	}
	if c.instantiating[name] {
		return true
	}
	canonicalArgs := make([]string, len(args))
	for i, arg := range args {
		if !c.validType(arg) {
			return false
		}
		canonicalArgs[i] = arg
	}
	// A by-value generic enum can otherwise expand forever (for example,
	// Grow<T> { Next(Grow<[1]T>) }). Catch growth along the active
	// instantiation path and impose a total compiler resource bound.
	if c.genericInstanceCount >= c.maxGenericEnumInstances || len(c.instantiationStack) >= c.maxGenericInstantiationDepth {
		return false
	}
	for _, active := range c.instantiationStack {
		activeBase, _, activeGeneric := genericTypeParts(active)
		if activeGeneric && activeBase == base && len(name) > len(active) {
			return false
		}
	}
	c.instantiating[name] = true
	c.instantiationStack = append(c.instantiationStack, name)
	c.genericInstanceCount++
	defer func() {
		delete(c.instantiating, name)
		c.instantiationStack = c.instantiationStack[:len(c.instantiationStack)-1]
	}()
	parameters := make(map[string]string, len(args))
	for i, parameter := range declaration.TypeParameters {
		parameters[parameter] = canonicalArgs[i]
	}
	instance := &parser.EnumDecl{
		Public: declaration.Public, Name: name, ModulePath: declaration.ModulePath,
		Variants: make([]parser.EnumVariant, len(declaration.Variants)),
	}
	for variantIndex, variant := range declaration.Variants {
		instance.Variants[variantIndex] = parser.EnumVariant{Name: variant.Name, Span: variant.Span}
		for _, field := range variant.Fields {
			fieldType := substituteTypeParameters(field.Type, parameters)
			// void carries no runtime bits. Treat it like the unit payload used
			// by Result<void, E>, keeping the enum layout valid for LLVM.
			if fieldType == "void" {
				if declaration.ModulePath == "" && (base == "Option" || base == "Result") {
					continue
				}
				return false
			}
			instance.Variants[variantIndex].Fields = append(instance.Variants[variantIndex].Fields, parser.EnumField{
				Name: field.Name, Type: fieldType, Span: field.Span,
			})
		}
	}
	c.enums[name] = instance
	c.result.Enums[name] = instance
	for _, variant := range instance.Variants {
		for _, field := range variant.Fields {
			if !c.validType(field.Type) {
				delete(c.enums, name)
				delete(c.result.Enums, name)
				return false
			}
		}
	}
	return true
}

func (c *checker) instantiateGenericStruct(name string) bool {
	base, args, ok := genericTypeParts(name)
	if !ok {
		return false
	}
	declaration := c.structs[base]
	if declaration == nil || len(declaration.TypeParameters) == 0 || len(args) != len(declaration.TypeParameters) {
		return false
	}
	if c.structs[name] != nil || c.instantiating[name] {
		return true
	}
	canonicalArgs := make([]string, len(args))
	for index, argument := range args {
		if !c.validType(argument) {
			return false
		}
		canonicalArgs[index] = argument
	}
	if c.genericStructInstanceCount >= c.maxGenericStructInstances || len(c.instantiationStack) >= c.maxGenericInstantiationDepth {
		return false
	}
	for _, active := range c.instantiationStack {
		activeBase, _, activeGeneric := genericTypeParts(active)
		if activeGeneric && activeBase == base && len(name) > len(active) {
			return false
		}
	}
	c.instantiating[name] = true
	c.instantiationStack = append(c.instantiationStack, name)
	c.genericStructInstanceCount++
	defer func() {
		delete(c.instantiating, name)
		c.instantiationStack = c.instantiationStack[:len(c.instantiationStack)-1]
	}()
	parameters := make(map[string]string, len(args))
	for index, parameter := range declaration.TypeParameters {
		parameters[parameter] = canonicalArgs[index]
	}
	instance := &parser.StructDecl{Public: declaration.Public, Name: name, ModulePath: declaration.ModulePath, Fields: make([]parser.StructField, len(declaration.Fields))}
	for index, field := range declaration.Fields {
		instance.Fields[index] = field
		instance.Fields[index].Type = substituteTypeParameters(field.Type, parameters)
	}
	c.structs[name] = instance
	c.result.Structs[name] = instance
	for _, field := range instance.Fields {
		if !c.validType(field.Type) {
			delete(c.structs, name)
			delete(c.result.Structs, name)
			return false
		}
	}
	return true
}

// genericStructLiteralShape returns the substituted field types for a struct
// literal whose type arguments still contain the current generic function's
// type parameters. Abstract instances are temporary checker views; concrete
// instances continue to use instantiateGenericStruct and the shared layout.
func (c *checker) genericStructLiteralShape(name string) *parser.StructDecl {
	base, arguments, generic := genericTypeParts(name)
	template := c.structs[base]
	if !generic || template == nil || len(arguments) != len(template.TypeParameters) || !c.validType(name) {
		return nil
	}
	if concrete := c.structs[name]; concrete != nil {
		return concrete
	}
	substitutions := make(map[string]string, len(arguments))
	for index, parameter := range template.TypeParameters {
		substitutions[parameter] = arguments[index]
	}
	view := &parser.StructDecl{
		Public: template.Public, Name: name, ModulePath: template.ModulePath,
		Fields: make([]parser.StructField, len(template.Fields)),
	}
	for index, field := range template.Fields {
		view.Fields[index] = field
		view.Fields[index].Type = substituteTypeParameters(field.Type, substitutions)
	}
	return view
}
