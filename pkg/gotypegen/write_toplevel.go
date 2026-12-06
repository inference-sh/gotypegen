package gotypegen

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"sort"
	"strconv"
	"strings"

	"github.com/fatih/structtag"
)

type groupContext struct {
	isGroupedDeclaration bool
	doc                  *ast.CommentGroup
	groupValue           string
	groupType            string
	iotaValue            int
}

// isEmitVar returns true if dec is a string var with a gotypegen:emit directive.
func (g *PackageGenerator) isEmitVar(dec *ast.GenDecl) bool {
	if dec.Tok != token.VAR || dec.Doc == nil {
		return false
	}

	for _, c := range dec.Doc.List {
		if strings.HasPrefix(c.Text, "//gotypegen:emit") {
			// we know it's VAR so asserting *ast.ValueSpec is OK.
			v, ok := dec.Specs[0].(*ast.ValueSpec).Values[0].(*ast.BasicLit)
			if !ok {
				return false
			}
			return v.Kind == token.STRING
		}
	}
	return false
}

// emitVar emits the text associated with dec, which is assumed to be a string var with a
// gotypegen:emit directive, as tested by isEmitVar.
func (g *PackageGenerator) emitVar(s *strings.Builder, dec *ast.GenDecl) {
	v := dec.Specs[0].(*ast.ValueSpec).Values[0].(*ast.BasicLit).Value
	if len(v) < 2 {
		return
	}
	s.WriteString(v[1:len(v)-1] + "\n")
}
func (g *PackageGenerator) writeGroupDecl(s *strings.Builder, decl *ast.GenDecl) {
	// This checks whether the declaration is a group declaration like:
	// const (
	// 	  X = 3
	//    Y = "abc"
	// )
	isGroupedDeclaration := len(decl.Specs) > 1

	if !isGroupedDeclaration && g.PreserveTypeComments() {
		g.writeCommentGroupIfNotNil(s, decl.Doc, 0)
	}

	// We need a bit of state to handle syntax like
	// const (
	//   X SomeType = iota
	//   _
	//   Y
	//   Foo string = "Foo"
	//   _
	//   AlsoFoo
	// )
	group := &groupContext{
		isGroupedDeclaration: len(decl.Specs) > 1,
		doc:                  decl.Doc,
		groupType:            "",
		groupValue:           "",
		iotaValue:            -1,
	}

	for _, spec := range decl.Specs {
		g.writeSpec(s, spec, group)
	}
}

func (g *PackageGenerator) writeSpec(s *strings.Builder, spec ast.Spec, group *groupContext) {
	// e.g. "type Foo struct {}" or "type Bar = string"
	ts, ok := spec.(*ast.TypeSpec)
	if ok && ts.Name.IsExported() {
		g.writeTypeSpec(s, ts, group)
	}

	// e.g. "const Foo = 123"
	vs, ok := spec.(*ast.ValueSpec)
	if ok {
		g.writeValueSpec(s, vs, group)
	}
}

// Writing of type specs, which are expressions like
// `type X struct { ... }`
// or
// `type Bar = string`
func (g *PackageGenerator) writeTypeSpec(
	s *strings.Builder,
	ts *ast.TypeSpec,
	group *groupContext,
) {
	if ts.Doc != nil &&
		g.PreserveTypeComments() { // The spec has its own comment, which overrules the grouped comment.
		g.writeCommentGroup(s, ts.Doc, 0)
	} else if group.isGroupedDeclaration && g.PreserveTypeComments() {
		g.writeCommentGroupIfNotNil(s, group.doc, 0)
	}

	st, isStruct := ts.Type.(*ast.StructType)
	if isStruct {
		s.WriteString("export interface ")
		s.WriteString(ts.Name.Name)
		if g.conf.Extends != "" {
			s.WriteString(" extends ")
			s.WriteString(g.conf.Extends)
		}

		if ts.TypeParams != nil {
			g.writeTypeParamsFields(s, ts.TypeParams.List)
		}

		g.writeTypeInheritanceSpec(s, st.Fields.List)
		s.WriteString(" {\n")
		g.writeStructFields(s, st.Fields.List, 0)
		s.WriteString("}")
		g.writeTsFieldTags(s, ts.Name.Name, st.Fields.List)
	}

	id, isIdent := ts.Type.(*ast.Ident)
	if isIdent {
		s.WriteString("export type ")
		s.WriteString(ts.Name.Name)
		if values := g.stringEnumValues()[ts.Name.Name]; id.Name == "string" && !ts.Assign.IsValid() && len(values) > 0 {
			s.WriteString(" =")
			g.writeStringUnion(s, values)
		} else {
			s.WriteString(" = ")
			s.WriteString(getIdent(id.Name))
		}
		s.WriteString(";")
	}

	if !isStruct && !isIdent {
		s.WriteString("export type ")
		s.WriteString(ts.Name.Name)

		if ts.TypeParams != nil {
			g.writeTypeParamsFields(s, ts.TypeParams.List)
		}

		s.WriteString(" = ")
		g.writeType(s, ts.Type, nil, 0, true)
		s.WriteString(";")

	}

	if ts.Comment != nil && g.PreserveTypeComments() {
		g.writeSingleLineComment(s, ts.Comment)
	} else {
		s.WriteString("\n")
	}
}

// writeStringUnion writes a string enum's values as a literal union, one per
// line when the union is long.
func (g *PackageGenerator) writeStringUnion(s *strings.Builder, values []string) {
	members := make([]string, 0, len(values)+1)
	for _, v := range values {
		members = append(members, strconv.Quote(v))
	}
	if g.conf.StringEnums == "open" {
		members = append(members, "(string & {})")
	}
	if len(members) <= 4 {
		s.WriteString(" ")
		s.WriteString(strings.Join(members, " | "))
		return
	}
	for _, m := range members {
		s.WriteString("\n")
		s.WriteString(g.conf.Indent)
		s.WriteString("| ")
		s.WriteString(m)
	}
}

// stringEnumValues maps each named string type of the package to the values
// of its consts, in declaration order. Consts in ignored files are skipped.
func (g *PackageGenerator) stringEnumValues() map[string][]string {
	if g.stringEnums != nil {
		return g.stringEnums
	}
	g.stringEnums = make(map[string][]string)
	if g.pkg.Types == nil {
		return g.stringEnums
	}

	scope := g.pkg.Types.Scope()
	var consts []*types.Const
	for _, name := range scope.Names() {
		c, ok := scope.Lookup(name).(*types.Const)
		if !ok || c.Val().Kind() != constant.String {
			continue
		}
		named, ok := c.Type().(*types.Named)
		if !ok || named.Obj().Pkg() != g.pkg.Types {
			continue
		}
		if g.conf.IsFileIgnored(g.pkg.Fset.Position(c.Pos()).Filename) {
			continue
		}
		consts = append(consts, c)
	}
	sort.Slice(consts, func(i, j int) bool { return consts[i].Pos() < consts[j].Pos() })

	seen := make(map[string]bool)
	for _, c := range consts {
		typeName := c.Type().(*types.Named).Obj().Name()
		v := constant.StringVal(c.Val())
		if seen[typeName+"\x00"+v] {
			continue
		}
		seen[typeName+"\x00"+v] = true
		g.stringEnums[typeName] = append(g.stringEnums[typeName], v)
	}
	return g.stringEnums
}

// Writing of type inheritance specs, which are expressions like
// `type X struct {  }`
// `type Y struct { X `tstype:",extends"` }`
// `export interface Y extends X { }`
func (g *PackageGenerator) writeTypeInheritanceSpec(s *strings.Builder, fields []*ast.Field) {
	inheritances := make([]string, 0)
	for _, f := range fields {
		if f.Type != nil && f.Tag != nil {
			tags, err := structtag.Parse(f.Tag.Value[1 : len(f.Tag.Value)-1])
			if err != nil {
				panic(err)
			}

			tstypeTag, err := tags.Get("tstype")
			if err != nil || !tstypeTag.HasOption("extends") {
				continue
			}

			longType, valid := getInheritedType(f.Type, tstypeTag)
			if valid {
				mappedTsType, ok := g.conf.TypeMappings[longType]
				if ok {
					inheritances = append(inheritances, mappedTsType)
				} else {
					// We can't use the fallback type because TypeScript doesn't allow extending "any".
					inheritances = append(inheritances, longType)
				}

			}
		}
	}
	if len(inheritances) > 0 {
		s.WriteString(" extends ")
		s.WriteString(strings.Join(inheritances, ", "))
	}
}

// Writing of value specs, which are exported const expressions like
// const SomeValue = 3
func (g *PackageGenerator) writeValueSpec(
	s *strings.Builder,
	vs *ast.ValueSpec,
	group *groupContext,
) {
	for i, name := range vs.Names {
		group.iotaValue = group.iotaValue + 1
		if name.Name == "_" {
			continue
		}
		if !name.IsExported() {
			continue
		}

		if vs.Doc != nil &&
			g.PreserveTypeComments() { // The spec has its own comment, which overrules the grouped comment.
			g.writeCommentGroup(s, vs.Doc, 0)
		} else if group.isGroupedDeclaration && g.PreserveTypeComments() {
			g.writeCommentGroupIfNotNil(s, group.doc, 0)
		}

		hasExplicitValue := len(vs.Values) > i
		if hasExplicitValue {
			group.groupType = ""
		}

		s.WriteString("export const ")
		s.WriteString(name.Name)
		if vs.Type != nil {
			s.WriteString(": ")

			tempSB := &strings.Builder{}
			g.writeType(tempSB, vs.Type, nil, 0, true)
			typeString := tempSB.String()

			s.WriteString(typeString)
			group.groupType = typeString
		} else if group.groupType != "" && !hasExplicitValue {
			s.WriteString(": ")
			s.WriteString(group.groupType)
		}

		s.WriteString(" = ")

		if hasExplicitValue {
			val := vs.Values[i]
			tempSB := &strings.Builder{}
			g.writeType(tempSB, val, nil, 0, false)
			group.groupValue = tempSB.String()
		}

		valueString := group.groupValue
		if isProbablyIotaType(valueString) {
			valueString = replaceIotaValue(valueString, group.iotaValue)
		}
		s.WriteString(valueString)

		s.WriteByte(';')

		if g.PreserveDocComments() && vs.Comment != nil {
			g.writeSingleLineComment(s, vs.Comment)
		} else {
			s.WriteByte('\n')
		}

	}
}

// writeTsFieldTags emits a companion const with configured struct tag values.
// Only emitted when at least one field has a tag from the field_tags config.
func (g *PackageGenerator) writeTsFieldTags(s *strings.Builder, typeName string, fields []*ast.Field) {
	if len(g.conf.FieldTags) == 0 {
		return
	}

	type fieldTagEntry struct {
		jsonName string
		tags     map[string]string
	}

	var entries []fieldTagEntry
	for _, f := range g.expandInlineFields(fields) {
		if f.Tag == nil || len(f.Names) == 0 {
			continue
		}
		tags, err := structtag.Parse(f.Tag.Value[1 : len(f.Tag.Value)-1])
		if err != nil {
			continue
		}
		jsonTag, err := tags.Get("json")
		if err != nil || jsonTag.Name == "-" {
			continue
		}
		fieldTags := make(map[string]string)
		for _, tagKey := range g.conf.FieldTags {
			if tag, err := tags.Get(tagKey); err == nil {
				fieldTags[tagKey] = tag.Name
			}
		}
		if len(fieldTags) > 0 {
			entries = append(entries, fieldTagEntry{jsonName: jsonTag.Name, tags: fieldTags})
		}
	}

	if len(entries) == 0 {
		return
	}

	s.WriteString("\nexport const ")
	s.WriteString(typeName)
	s.WriteString("_fieldTags = {\n")
	for _, e := range entries {
		s.WriteString(g.conf.Indent)
		s.WriteString(tsKey(e.jsonName))
		s.WriteString(": {")
		first := true
		for _, tagKey := range g.conf.FieldTags {
			val, ok := e.tags[tagKey]
			if !ok {
				continue
			}
			if !first {
				s.WriteString(", ")
			}
			s.WriteString(tsKey(tagKey))
			s.WriteString(": ")
			s.WriteString(quoteString(val, '"'))
			first = false
		}
		s.WriteString("},\n")
	}
	s.WriteString("} as const;\n")
}

func getInheritedType(f ast.Expr, tag *structtag.Tag) (name string, valid bool) {
	switch ft := f.(type) {
	case *ast.Ident:
		if ft.Obj != nil && ft.Obj.Decl != nil {
			dcl, ok := ft.Obj.Decl.(*ast.TypeSpec)
			if ok {
				_, isStruct := dcl.Type.(*ast.StructType)
				valid = isStruct && dcl.Name.IsExported()
				name = dcl.Name.Name
			}
		} else {
			// Types defined in the Go file after the parsed file in the same package
			valid = token.IsExported(ft.Name)
			name = ft.Name
		}
	case *ast.IndexExpr:
		name, valid = getInheritedType(ft.X, tag)
		if valid {
			generic := getIdent(ft.Index.(*ast.Ident).Name)
			name += fmt.Sprintf("<%s>", generic)
		}
	case *ast.IndexListExpr:
		name, valid = getInheritedType(ft.X, tag)
		if valid {
			generic := ""
			for _, index := range ft.Indices {
				generic += fmt.Sprintf("%s, ", getIdent(index.(*ast.Ident).Name))
			}
			name += fmt.Sprintf("<%s>", generic[:len(generic)-2])
		}
	case *ast.SelectorExpr:
		valid = ft.Sel.IsExported()
		name = fmt.Sprintf("%s.%s", ft.X, ft.Sel)
	case *ast.StarExpr:
		name, valid = getInheritedType(ft.X, tag)
		if valid {
			// If the type is not required, mark as optional inheritance
			if !tag.HasOption("required") {
				name = fmt.Sprintf("Partial<%s>", name)
			}
		}

	}
	return
}

func getAnonymousFieldName(f ast.Expr) (name string, valid bool) {
	switch ft := f.(type) {
	case *ast.Ident:
		name = ft.Name
		if ft.Obj != nil && ft.Obj.Decl != nil {
			dcl, ok := ft.Obj.Decl.(*ast.TypeSpec)
			if ok {
				valid = dcl.Name.IsExported()
			}
		} else {
			// Types defined in the Go file after the parsed file in the same package
			valid = token.IsExported(name)
		}
	case *ast.IndexExpr:
		return getAnonymousFieldName(ft.X)
	case *ast.IndexListExpr:
		return getAnonymousFieldName(ft.X)
	case *ast.SelectorExpr:
		valid = ft.Sel.IsExported()
		name = ft.Sel.String()
	case *ast.StarExpr:
		return getAnonymousFieldName(ft.X)
	}

	return
}
