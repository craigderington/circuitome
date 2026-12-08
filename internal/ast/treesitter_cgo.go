//go:build cgo

package ast

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
	tree_sitter_c "github.com/tree-sitter/tree-sitter-c/bindings/go"
	tree_sitter_typescript "github.com/tree-sitter/tree-sitter-typescript/bindings/go"

	"github.com/cartograph/cartograph/pkg/graph"
)

func defaultExtraAnalyzers() []LanguageAnalyzer {
	return []LanguageAnalyzer{
		NewCAnalyzer(),
		NewTSAnalyzer(),
	}
}

// CAnalyzer parses C source and header files using Tree-sitter.
type CAnalyzer struct{}

// NewCAnalyzer returns a Tree-sitter powered C language analyzer.
func NewCAnalyzer() *CAnalyzer {
	return &CAnalyzer{}
}

// Extensions returns the file extensions handled by CAnalyzer.
func (a *CAnalyzer) Extensions() []string {
	return []string{".c", ".h"}
}

// ParseFile parses a C source or header file into FileSymbols.
func (a *CAnalyzer) ParseFile(filePath string, src []byte) (*FileSymbols, error) {
	parser := sitter.NewParser()
	defer parser.Close()

	lang := sitter.NewLanguage(tree_sitter_c.Language())
	if err := parser.SetLanguage(lang); err != nil {
		return nil, fmt.Errorf("set C language: %w", err)
	}

	tree := parser.Parse(src, nil)
	if tree == nil {
		return nil, fmt.Errorf("parse C file %s: nil syntax tree", filePath)
	}
	defer tree.Close()

	out := &FileSymbols{
		Path:      filepath.ToSlash(filePath),
		Lang:      "c",
		LineCount: countLines(src),
	}

	walkCNode(tree.RootNode(), src, out, false)
	return out, nil
}

func walkCNode(node *sitter.Node, src []byte, out *FileSymbols, inTypedef bool) {
	if node == nil {
		return
	}

	switch node.Kind() {
	case "preproc_include":
		if pathNode := node.ChildByFieldName("path"); pathNode != nil {
			raw := strings.TrimSpace(pathNode.Utf8Text(src))
			clean := strings.Trim(raw, `"<>`)
			if clean != "" {
				out.Imports = append(out.Imports, RawImport{
					Alias: strings.TrimSuffix(path.Base(clean), path.Ext(clean)),
					Path:  clean,
					Line:  int(node.StartPosition().Row) + 1,
				})
			}
		}
		return

	case "function_definition":
		if sym, ok := extractCFunction(node, src); ok {
			out.Symbols = append(out.Symbols, sym)
		}
		return

	case "type_definition":
		if sym, ok := extractCTypedefStruct(node, src); ok {
			out.Symbols = append(out.Symbols, sym)
			return
		}
		for i := uint(0); i < node.NamedChildCount(); i++ {
			walkCNode(node.NamedChild(i), src, out, true)
		}
		return

	case "struct_specifier":
		if !inTypedef {
			if sym, ok := extractCStruct(node, src); ok {
				out.Symbols = append(out.Symbols, sym)
			}
		}
		return
	}

	for i := uint(0); i < node.NamedChildCount(); i++ {
		walkCNode(node.NamedChild(i), src, out, inTypedef)
	}
}

func extractCFunction(node *sitter.Node, src []byte) (RawSymbol, bool) {
	decl := node.ChildByFieldName("declarator")
	name := findCDeclaratorName(decl, src)
	if name == "" {
		return RawSymbol{}, false
	}

	startLine := int(node.StartPosition().Row) + 1
	endLine := int(node.EndPosition().Row) + 1
	loc := endLine - startLine + 1
	if loc < 1 {
		loc = 1
	}

	body := node.ChildByFieldName("body")
	sigEnd := node.EndByte()
	if body != nil && body.StartByte() > node.StartByte() {
		sigEnd = body.StartByte()
	}
	sig := ""
	if node.StartByte() < sigEnd && sigEnd <= uint(len(src)) {
		sig = collapseWhitespace(string(src[node.StartByte():sigEnd]))
	}
	if sig == "" {
		sig = name + "()"
	}

	complexity := 1
	var calls []RawCall
	if body != nil {
		complexity += countCBranches(body, src)
		extractCCalls(body, src, &calls)
	}

	return RawSymbol{
		Name:       name,
		ShortName:  name,
		Signature:  sig,
		Kind:       graph.SymbolFunc,
		StartLine:  startLine,
		EndLine:    endLine,
		LOC:        loc,
		Complexity: complexity,
		Calls:      calls,
	}, true
}

func findCDeclaratorName(node *sitter.Node, src []byte) string {
	if node == nil {
		return ""
	}
	switch node.Kind() {
	case "identifier":
		return node.Utf8Text(src)
	case "function_declarator":
		return findCDeclaratorName(node.ChildByFieldName("declarator"), src)
	case "pointer_declarator", "parenthesized_declarator", "array_declarator":
		if inner := node.ChildByFieldName("declarator"); inner != nil {
			return findCDeclaratorName(inner, src)
		}
		for i := uint(0); i < node.NamedChildCount(); i++ {
			if name := findCDeclaratorName(node.NamedChild(i), src); name != "" {
				return name
			}
		}
	default:
		for i := uint(0); i < node.NamedChildCount(); i++ {
			if name := findCDeclaratorName(node.NamedChild(i), src); name != "" {
				return name
			}
		}
	}
	return ""
}

func extractCTypedefStruct(node *sitter.Node, src []byte) (RawSymbol, bool) {
	hasStruct := false
	for i := uint(0); i < node.NamedChildCount(); i++ {
		c := node.NamedChild(i)
		if c.Kind() == "struct_specifier" || c.Kind() == "union_specifier" {
			hasStruct = true
			break
		}
	}
	if !hasStruct {
		return RawSymbol{}, false
	}

	decl := node.ChildByFieldName("declarator")
	name := findCTypeName(decl, src)
	if name == "" {
		return RawSymbol{}, false
	}

	startLine := int(node.StartPosition().Row) + 1
	endLine := int(node.EndPosition().Row) + 1
	loc := endLine - startLine + 1
	if loc < 1 {
		loc = 1
	}

	return RawSymbol{
		Name:       name,
		ShortName:  name,
		Signature:  "typedef struct " + name,
		Kind:       graph.SymbolStruct,
		StartLine:  startLine,
		EndLine:    endLine,
		LOC:        loc,
		Complexity: 1,
	}, true
}

func extractCStruct(node *sitter.Node, src []byte) (RawSymbol, bool) {
	// Require a field_declaration_list so forward declarations / type refs (`const Signal *s`) are ignored.
	if node.ChildByFieldName("body") == nil {
		return RawSymbol{}, false
	}
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return RawSymbol{}, false
	}
	name := strings.TrimSpace(nameNode.Utf8Text(src))
	if name == "" {
		return RawSymbol{}, false
	}

	startLine := int(node.StartPosition().Row) + 1
	endLine := int(node.EndPosition().Row) + 1
	loc := endLine - startLine + 1
	if loc < 1 {
		loc = 1
	}

	return RawSymbol{
		Name:       name,
		ShortName:  name,
		Signature:  "struct " + name,
		Kind:       graph.SymbolStruct,
		StartLine:  startLine,
		EndLine:    endLine,
		LOC:        loc,
		Complexity: 1,
	}, true
}

func findCTypeName(node *sitter.Node, src []byte) string {
	if node == nil {
		return ""
	}
	if node.Kind() == "type_identifier" || node.Kind() == "identifier" {
		return strings.TrimSpace(node.Utf8Text(src))
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		if name := findCTypeName(node.NamedChild(i), src); name != "" {
			return name
		}
	}
	return ""
}

func countCBranches(node *sitter.Node, src []byte) int {
	if node == nil {
		return 0
	}
	count := 0
	switch node.Kind() {
	case "if_statement", "for_statement", "while_statement", "do_statement", "conditional_expression":
		count++
	case "case_statement":
		if node.ChildByFieldName("value") != nil {
			count++
		}
	case "binary_expression":
		if op := node.ChildByFieldName("operator"); op != nil {
			opText := op.Utf8Text(src)
			if opText == "&&" || opText == "||" {
				count++
			}
		}
	}
	for i := uint(0); i < node.ChildCount(); i++ {
		count += countCBranches(node.Child(i), src)
	}
	return count
}

func extractCCalls(node *sitter.Node, src []byte, calls *[]RawCall) {
	if node == nil {
		return
	}
	if node.Kind() == "call_expression" {
		fn := node.ChildByFieldName("function")
		line := int(node.StartPosition().Row) + 1
		if fn != nil {
			switch fn.Kind() {
			case "identifier":
				*calls = append(*calls, RawCall{
					Name: strings.TrimSpace(fn.Utf8Text(src)),
					Line: line,
				})
			case "field_expression":
				arg := fn.ChildByFieldName("argument")
				field := fn.ChildByFieldName("field")
				if field != nil {
					qual := ""
					if arg != nil {
						qual = strings.TrimSpace(arg.Utf8Text(src))
					}
					*calls = append(*calls, RawCall{
						Qualifier: qual,
						Name:      strings.TrimSpace(field.Utf8Text(src)),
						Line:      line,
					})
				}
			}
		}
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		extractCCalls(node.NamedChild(i), src, calls)
	}
}

// TSAnalyzer parses TypeScript (.ts) and TSX (.tsx) files using Tree-sitter.
type TSAnalyzer struct{}

// NewTSAnalyzer returns a Tree-sitter powered TypeScript/TSX analyzer.
func NewTSAnalyzer() *TSAnalyzer {
	return &TSAnalyzer{}
}

// Extensions returns the file extensions handled by TSAnalyzer.
func (a *TSAnalyzer) Extensions() []string {
	return []string{".ts", ".tsx"}
}

// ParseFile parses a TypeScript or TSX file into FileSymbols.
func (a *TSAnalyzer) ParseFile(filePath string, src []byte) (*FileSymbols, error) {
	parser := sitter.NewParser()
	defer parser.Close()

	ext := strings.ToLower(filepath.Ext(filePath))
	langName := "ts"
	var lang *sitter.Language
	if ext == ".tsx" {
		langName = "tsx"
		lang = sitter.NewLanguage(tree_sitter_typescript.LanguageTSX())
	} else {
		lang = sitter.NewLanguage(tree_sitter_typescript.LanguageTypescript())
	}

	if err := parser.SetLanguage(lang); err != nil {
		return nil, fmt.Errorf("set %s language: %w", langName, err)
	}

	tree := parser.Parse(src, nil)
	if tree == nil {
		return nil, fmt.Errorf("parse %s file %s: nil syntax tree", langName, filePath)
	}
	defer tree.Close()

	out := &FileSymbols{
		Path:      filepath.ToSlash(filePath),
		Lang:      langName,
		LineCount: countLines(src),
	}

	walkTSTopLevel(tree.RootNode(), src, out)
	return out, nil
}

func walkTSTopLevel(node *sitter.Node, src []byte, out *FileSymbols) {
	if node == nil {
		return
	}

	switch node.Kind() {
	case "import_statement":
		if imp, ok := extractTSImport(node, src); ok {
			out.Imports = append(out.Imports, imp)
		}
		return

	case "export_statement":
		for i := uint(0); i < node.NamedChildCount(); i++ {
			walkTSTopLevel(node.NamedChild(i), src, out)
		}
		return

	case "function_declaration":
		if sym, ok := extractTSFunction(node, src); ok {
			out.Symbols = append(out.Symbols, sym)
		}
		return

	case "lexical_declaration", "variable_declaration":
		for i := uint(0); i < node.NamedChildCount(); i++ {
			child := node.NamedChild(i)
			if child.Kind() == "variable_declarator" {
				if sym, ok := extractTSArrowVar(node, child, src); ok {
					out.Symbols = append(out.Symbols, sym)
				}
			}
		}
		return

	case "class_declaration", "abstract_class_declaration":
		extractTSClass(node, src, out)
		return

	case "interface_declaration":
		if sym, ok := extractTSInterface(node, src); ok {
			out.Symbols = append(out.Symbols, sym)
		}
		return
	}

	for i := uint(0); i < node.NamedChildCount(); i++ {
		walkTSTopLevel(node.NamedChild(i), src, out)
	}
}

func extractTSImport(node *sitter.Node, src []byte) (RawImport, bool) {
	sourceNode := node.ChildByFieldName("source")
	if sourceNode == nil {
		return RawImport{}, false
	}
	impPath := strings.Trim(strings.TrimSpace(sourceNode.Utf8Text(src)), `"'`)
	if impPath == "" {
		return RawImport{}, false
	}

	imp := RawImport{
		Path:  impPath,
		Alias: strings.TrimSuffix(path.Base(impPath), path.Ext(impPath)),
		Line:  int(node.StartPosition().Row) + 1,
	}

	collectTSImportNames(node, src, &imp)
	return imp, true
}

func collectTSImportNames(node *sitter.Node, src []byte, imp *RawImport) {
	if node == nil {
		return
	}
	switch node.Kind() {
	case "import_specifier":
		nameNode := node.ChildByFieldName("name")
		if nameNode != nil {
			imp.Names = append(imp.Names, strings.TrimSpace(nameNode.Utf8Text(src)))
		}
		return
	case "namespace_import":
		for i := uint(0); i < node.NamedChildCount(); i++ {
			c := node.NamedChild(i)
			if c.Kind() == "identifier" {
				imp.Alias = strings.TrimSpace(c.Utf8Text(src))
			}
		}
		return
	case "import_clause":
		for i := uint(0); i < node.NamedChildCount(); i++ {
			c := node.NamedChild(i)
			if c.Kind() == "identifier" {
				name := strings.TrimSpace(c.Utf8Text(src))
				imp.Alias = name
				imp.Names = append(imp.Names, name)
			} else {
				collectTSImportNames(c, src, imp)
			}
		}
		return
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		collectTSImportNames(node.NamedChild(i), src, imp)
	}
}

func extractTSFunction(node *sitter.Node, src []byte) (RawSymbol, bool) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return RawSymbol{}, false
	}
	name := strings.TrimSpace(nameNode.Utf8Text(src))
	if name == "" {
		return RawSymbol{}, false
	}

	startLine := int(node.StartPosition().Row) + 1
	endLine := int(node.EndPosition().Row) + 1
	loc := endLine - startLine + 1
	if loc < 1 {
		loc = 1
	}

	body := node.ChildByFieldName("body")
	sig := sliceTSSignature(node, body, src, "function "+name+"()")

	varTypes := make(map[string]string)
	collectTSParamTypes(node.ChildByFieldName("parameters"), src, varTypes)

	complexity := 1
	var calls []RawCall
	if body != nil {
		collectTSLocalVarTypes(body, src, varTypes)
		complexity += countTSBranches(body, src)
		extractTSCalls(body, src, "", varTypes, &calls)
	}

	return RawSymbol{
		Name:       name,
		ShortName:  name,
		Signature:  sig,
		Kind:       graph.SymbolFunc,
		StartLine:  startLine,
		EndLine:    endLine,
		LOC:        loc,
		Complexity: complexity,
		Calls:      calls,
	}, true
}

func extractTSArrowVar(declNode, declarator *sitter.Node, src []byte) (RawSymbol, bool) {
	nameNode := declarator.ChildByFieldName("name")
	valNode := declarator.ChildByFieldName("value")
	if nameNode == nil || valNode == nil {
		return RawSymbol{}, false
	}
	if nameNode.Kind() != "identifier" {
		return RawSymbol{}, false
	}
	if valNode.Kind() != "arrow_function" && valNode.Kind() != "function_expression" {
		return RawSymbol{}, false
	}

	name := strings.TrimSpace(nameNode.Utf8Text(src))
	if name == "" {
		return RawSymbol{}, false
	}

	startLine := int(declNode.StartPosition().Row) + 1
	endLine := int(valNode.EndPosition().Row) + 1
	loc := endLine - startLine + 1
	if loc < 1 {
		loc = 1
	}

	body := valNode.ChildByFieldName("body")
	sig := sliceTSSignature(declarator, body, src, "const "+name+" = () =>")

	varTypes := make(map[string]string)
	collectTSParamTypes(valNode.ChildByFieldName("parameters"), src, varTypes)

	complexity := 1
	var calls []RawCall
	if body != nil {
		collectTSLocalVarTypes(body, src, varTypes)
		complexity += countTSBranches(body, src)
		extractTSCalls(body, src, "", varTypes, &calls)
	}

	return RawSymbol{
		Name:       name,
		ShortName:  name,
		Signature:  sig,
		Kind:       graph.SymbolFunc,
		StartLine:  startLine,
		EndLine:    endLine,
		LOC:        loc,
		Complexity: complexity,
		Calls:      calls,
	}, true
}

func extractTSClass(node *sitter.Node, src []byte, out *FileSymbols) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	className := strings.TrimSpace(nameNode.Utf8Text(src))
	if className == "" {
		return
	}

	startLine := int(node.StartPosition().Row) + 1
	endLine := int(node.EndPosition().Row) + 1
	loc := endLine - startLine + 1
	if loc < 1 {
		loc = 1
	}

	out.Symbols = append(out.Symbols, RawSymbol{
		Name:       className,
		ShortName:  className,
		Signature:  "class " + className,
		Kind:       graph.SymbolStruct,
		StartLine:  startLine,
		EndLine:    endLine,
		LOC:        loc,
		Complexity: 1,
	})

	body := node.ChildByFieldName("body")
	if body == nil {
		return
	}

	// Collect class field types (e.g. `private readonly router: Router;`) for `this.field.method()`.
	classFieldTypes := make(map[string]string)
	for i := uint(0); i < body.NamedChildCount(); i++ {
		member := body.NamedChild(i)
		if member.Kind() == "public_field_definition" || member.Kind() == "property_signature" {
			fName := member.ChildByFieldName("name")
			fType := member.ChildByFieldName("type")
			if fName != nil && fType != nil {
				if tName := extractTSTypeIdentifier(fType, src); tName != "" {
					classFieldTypes[strings.TrimSpace(fName.Utf8Text(src))] = tName
				}
			}
		}
	}

	for i := uint(0); i < body.NamedChildCount(); i++ {
		member := body.NamedChild(i)
		switch member.Kind() {
		case "method_definition":
			if sym, ok := extractTSMethod(className, member, src, classFieldTypes); ok {
				out.Symbols = append(out.Symbols, sym)
			}
		case "public_field_definition":
			val := member.ChildByFieldName("value")
			mName := member.ChildByFieldName("name")
			if mName != nil && val != nil && (val.Kind() == "arrow_function" || val.Kind() == "function_expression") {
				if sym, ok := extractTSFieldMethod(className, member, mName, val, src, classFieldTypes); ok {
					out.Symbols = append(out.Symbols, sym)
				}
			}
		}
	}
}

func extractTSMethod(className string, node *sitter.Node, src []byte, fieldTypes map[string]string) (RawSymbol, bool) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return RawSymbol{}, false
	}
	shortName := strings.TrimSpace(nameNode.Utf8Text(src))
	if shortName == "" {
		return RawSymbol{}, false
	}

	startLine := int(node.StartPosition().Row) + 1
	endLine := int(node.EndPosition().Row) + 1
	loc := endLine - startLine + 1
	if loc < 1 {
		loc = 1
	}

	body := node.ChildByFieldName("body")
	sig := sliceTSSignature(node, body, src, className+"."+shortName+"()")

	varTypes := make(map[string]string, len(fieldTypes)+4)
	for k, v := range fieldTypes {
		varTypes["this."+k] = v
	}
	collectTSParamTypes(node.ChildByFieldName("parameters"), src, varTypes)

	complexity := 1
	var calls []RawCall
	if body != nil {
		collectTSLocalVarTypes(body, src, varTypes)
		complexity += countTSBranches(body, src)
		extractTSCalls(body, src, className, varTypes, &calls)
	}

	return RawSymbol{
		Name:       className + "." + shortName,
		ShortName:  shortName,
		Receiver:   className,
		Signature:  sig,
		Kind:       graph.SymbolMethod,
		StartLine:  startLine,
		EndLine:    endLine,
		LOC:        loc,
		Complexity: complexity,
		Calls:      calls,
	}, true
}

func extractTSFieldMethod(className string, fieldNode, nameNode, fnNode *sitter.Node, src []byte, fieldTypes map[string]string) (RawSymbol, bool) {
	shortName := strings.TrimSpace(nameNode.Utf8Text(src))
	if shortName == "" {
		return RawSymbol{}, false
	}

	startLine := int(fieldNode.StartPosition().Row) + 1
	endLine := int(fnNode.EndPosition().Row) + 1
	loc := endLine - startLine + 1
	if loc < 1 {
		loc = 1
	}

	body := fnNode.ChildByFieldName("body")
	sig := sliceTSSignature(fieldNode, body, src, className+"."+shortName+" = () =>")

	varTypes := make(map[string]string, len(fieldTypes)+4)
	for k, v := range fieldTypes {
		varTypes["this."+k] = v
	}
	collectTSParamTypes(fnNode.ChildByFieldName("parameters"), src, varTypes)

	complexity := 1
	var calls []RawCall
	if body != nil {
		collectTSLocalVarTypes(body, src, varTypes)
		complexity += countTSBranches(body, src)
		extractTSCalls(body, src, className, varTypes, &calls)
	}

	return RawSymbol{
		Name:       className + "." + shortName,
		ShortName:  shortName,
		Receiver:   className,
		Signature:  sig,
		Kind:       graph.SymbolMethod,
		StartLine:  startLine,
		EndLine:    endLine,
		LOC:        loc,
		Complexity: complexity,
		Calls:      calls,
	}, true
}

func extractTSInterface(node *sitter.Node, src []byte) (RawSymbol, bool) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return RawSymbol{}, false
	}
	name := strings.TrimSpace(nameNode.Utf8Text(src))
	if name == "" {
		return RawSymbol{}, false
	}

	startLine := int(node.StartPosition().Row) + 1
	endLine := int(node.EndPosition().Row) + 1
	loc := endLine - startLine + 1
	if loc < 1 {
		loc = 1
	}

	return RawSymbol{
		Name:       name,
		ShortName:  name,
		Signature:  "interface " + name,
		Kind:       graph.SymbolInterface,
		StartLine:  startLine,
		EndLine:    endLine,
		LOC:        loc,
		Complexity: 1,
	}, true
}

func sliceTSSignature(node, body *sitter.Node, src []byte, fallback string) string {
	start := node.StartByte()
	end := node.EndByte()
	if body != nil && body.StartByte() > start {
		end = body.StartByte()
	}
	if start < end && end <= uint(len(src)) {
		sig := collapseWhitespace(string(src[start:end]))
		if sig != "" {
			return sig
		}
	}
	return fallback
}

func collectTSParamTypes(params *sitter.Node, src []byte, varTypes map[string]string) {
	if params == nil {
		return
	}
	for i := uint(0); i < params.NamedChildCount(); i++ {
		p := params.NamedChild(i)
		if p.Kind() == "required_parameter" || p.Kind() == "optional_parameter" {
			pat := p.ChildByFieldName("pattern")
			typ := p.ChildByFieldName("type")
			if pat != nil && typ != nil && pat.Kind() == "identifier" {
				if tName := extractTSTypeIdentifier(typ, src); tName != "" {
					varTypes[strings.TrimSpace(pat.Utf8Text(src))] = tName
				}
			}
		}
	}
}

func collectTSLocalVarTypes(node *sitter.Node, src []byte, varTypes map[string]string) {
	if node == nil {
		return
	}
	if node.Kind() == "variable_declarator" {
		nameNode := node.ChildByFieldName("name")
		if nameNode != nil && nameNode.Kind() == "identifier" {
			varName := strings.TrimSpace(nameNode.Utf8Text(src))
			if typ := node.ChildByFieldName("type"); typ != nil {
				if tName := extractTSTypeIdentifier(typ, src); tName != "" {
					varTypes[varName] = tName
				}
			}
			if val := node.ChildByFieldName("value"); val != nil && val.Kind() == "new_expression" {
				if ctor := val.ChildByFieldName("constructor"); ctor != nil {
					if ctor.Kind() == "identifier" {
						varTypes[varName] = strings.TrimSpace(ctor.Utf8Text(src))
					} else if ctor.Kind() == "member_expression" {
						if prop := ctor.ChildByFieldName("property"); prop != nil {
							varTypes[varName] = strings.TrimSpace(prop.Utf8Text(src))
						}
					}
				}
			}
		}
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		collectTSLocalVarTypes(node.NamedChild(i), src, varTypes)
	}
}

func extractTSTypeIdentifier(node *sitter.Node, src []byte) string {
	if node == nil {
		return ""
	}
	if node.Kind() == "type_identifier" {
		return strings.TrimSpace(node.Utf8Text(src))
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		if t := extractTSTypeIdentifier(node.NamedChild(i), src); t != "" {
			return t
		}
	}
	return ""
}

func countTSBranches(node *sitter.Node, src []byte) int {
	if node == nil {
		return 0
	}
	count := 0
	switch node.Kind() {
	case "if_statement", "for_statement", "for_in_statement", "while_statement",
		"do_statement", "switch_case", "catch_clause", "ternary_expression":
		count++
	case "binary_expression":
		if op := node.ChildByFieldName("operator"); op != nil {
			opText := op.Utf8Text(src)
			if opText == "&&" || opText == "||" || opText == "??" {
				count++
			}
		}
	}
	for i := uint(0); i < node.ChildCount(); i++ {
		count += countTSBranches(node.Child(i), src)
	}
	return count
}

func extractTSCalls(node *sitter.Node, src []byte, currentClass string, varTypes map[string]string, calls *[]RawCall) {
	if node == nil {
		return
	}
	switch node.Kind() {
	case "call_expression":
		fn := node.ChildByFieldName("function")
		line := int(node.StartPosition().Row) + 1
		if fn != nil {
			switch fn.Kind() {
			case "identifier":
				*calls = append(*calls, RawCall{
					Name: strings.TrimSpace(fn.Utf8Text(src)),
					Line: line,
				})
			case "member_expression":
				obj := fn.ChildByFieldName("object")
				prop := fn.ChildByFieldName("property")
				if prop != nil {
					propName := strings.TrimSpace(prop.Utf8Text(src))
					qual := ""
					hint := ""
					if obj != nil {
						switch obj.Kind() {
						case "this":
							qual = "this"
							hint = currentClass
						case "identifier":
							qual = strings.TrimSpace(obj.Utf8Text(src))
							if t, ok := varTypes[qual]; ok {
								hint = t
							}
						case "member_expression":
							objText := collapseWhitespace(obj.Utf8Text(src))
							if t, ok := varTypes[objText]; ok {
								hint = t
							}
							if subProp := obj.ChildByFieldName("property"); subProp != nil {
								qual = strings.TrimSpace(subProp.Utf8Text(src))
							}
						}
					}
					*calls = append(*calls, RawCall{
						Qualifier:    qual,
						Name:         propName,
						ReceiverHint: hint,
						Line:         line,
					})
				}
			}
		}

	case "new_expression":
		ctor := node.ChildByFieldName("constructor")
		line := int(node.StartPosition().Row) + 1
		if ctor != nil {
			switch ctor.Kind() {
			case "identifier":
				*calls = append(*calls, RawCall{
					Name:  strings.TrimSpace(ctor.Utf8Text(src)),
					Line:  line,
					IsNew: true,
				})
			case "member_expression":
				obj := ctor.ChildByFieldName("object")
				prop := ctor.ChildByFieldName("property")
				if prop != nil {
					qual := ""
					if obj != nil {
						qual = strings.TrimSpace(obj.Utf8Text(src))
					}
					*calls = append(*calls, RawCall{
						Qualifier: qual,
						Name:      strings.TrimSpace(prop.Utf8Text(src)),
						Line:      line,
						IsNew:     true,
					})
				}
			}
		}
	}

	for i := uint(0); i < node.NamedChildCount(); i++ {
		extractTSCalls(node.NamedChild(i), src, currentClass, varTypes, calls)
	}
}
