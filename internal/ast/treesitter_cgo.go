//go:build cgo

package ast

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
	tree_sitter_c "github.com/tree-sitter/tree-sitter-c/bindings/go"
	tree_sitter_python "github.com/tree-sitter/tree-sitter-python/bindings/go"
	tree_sitter_rust "github.com/tree-sitter/tree-sitter-rust/bindings/go"
	tree_sitter_typescript "github.com/tree-sitter/tree-sitter-typescript/bindings/go"

	"github.com/circuitome/circuitome/pkg/graph"
)

func defaultExtraAnalyzers() []LanguageAnalyzer {
	return []LanguageAnalyzer{
		NewCAnalyzer(),
		NewTSAnalyzer(),
		NewPythonAnalyzer(),
		NewRustAnalyzer(),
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

// PythonAnalyzer parses Python (.py) source files using Tree-sitter.
type PythonAnalyzer struct{}

// NewPythonAnalyzer returns a Tree-sitter powered Python language analyzer.
func NewPythonAnalyzer() *PythonAnalyzer {
	return &PythonAnalyzer{}
}

// Extensions returns the file extensions handled by PythonAnalyzer.
func (a *PythonAnalyzer) Extensions() []string {
	return []string{".py"}
}

// ParseFile parses a Python source file into FileSymbols.
func (a *PythonAnalyzer) ParseFile(filePath string, src []byte) (*FileSymbols, error) {
	parser := sitter.NewParser()
	defer parser.Close()

	lang := sitter.NewLanguage(tree_sitter_python.Language())
	if err := parser.SetLanguage(lang); err != nil {
		return nil, fmt.Errorf("set Python language: %w", err)
	}

	tree := parser.Parse(src, nil)
	if tree == nil {
		return nil, fmt.Errorf("parse Python file %s: nil syntax tree", filePath)
	}
	defer tree.Close()

	out := &FileSymbols{
		Path:      filepath.ToSlash(filePath),
		Lang:      "python",
		LineCount: countLines(src),
	}

	walkPythonTopLevel(tree.RootNode(), src, out)
	return out, nil
}

func walkPythonTopLevel(node *sitter.Node, src []byte, out *FileSymbols) {
	if node == nil {
		return
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		child := node.NamedChild(i)
		switch child.Kind() {
		case "import_statement":
			extractPythonImports(child, src, &out.Imports)
		case "import_from_statement":
			if imp, ok := extractPythonFromImport(child, src); ok {
				out.Imports = append(out.Imports, imp)
			}
		case "function_definition":
			if sym, ok := extractPythonFunction(child, src, int(child.StartPosition().Row)+1); ok {
				out.Symbols = append(out.Symbols, sym)
			}
		case "class_definition":
			extractPythonClass(child, src, int(child.StartPosition().Row)+1, out)
		case "decorated_definition":
			defNode := child.ChildByFieldName("definition")
			if defNode == nil {
				continue
			}
			startLine := int(child.StartPosition().Row) + 1
			switch defNode.Kind() {
			case "function_definition":
				if sym, ok := extractPythonFunction(defNode, src, startLine); ok {
					out.Symbols = append(out.Symbols, sym)
				}
			case "class_definition":
				extractPythonClass(defNode, src, startLine, out)
			}
		}
	}
}

func extractPythonImports(node *sitter.Node, src []byte, out *[]RawImport) {
	line := int(node.StartPosition().Row) + 1
	for i := uint(0); i < node.NamedChildCount(); i++ {
		child := node.NamedChild(i)
		switch child.Kind() {
		case "dotted_name":
			modPath := strings.TrimSpace(child.Utf8Text(src))
			if modPath != "" {
				*out = append(*out, RawImport{
					Alias: lastDotSegment(modPath),
					Path:  modPath,
					Line:  line,
				})
			}
		case "aliased_import":
			nameNode := child.ChildByFieldName("name")
			aliasNode := child.ChildByFieldName("alias")
			if nameNode == nil {
				continue
			}
			modPath := strings.TrimSpace(nameNode.Utf8Text(src))
			alias := lastDotSegment(modPath)
			if aliasNode != nil {
				if al := strings.TrimSpace(aliasNode.Utf8Text(src)); al != "" {
					alias = al
				}
			}
			if modPath != "" {
				*out = append(*out, RawImport{
					Alias: alias,
					Path:  modPath,
					Line:  line,
				})
			}
		}
	}
}

func extractPythonFromImport(node *sitter.Node, src []byte) (RawImport, bool) {
	modNode := node.ChildByFieldName("module_name")
	modPath := ""
	if modNode != nil {
		modPath = strings.TrimSpace(modNode.Utf8Text(src))
	}
	imp := RawImport{
		Path:  modPath,
		Alias: lastDotSegment(strings.TrimLeft(modPath, ".")),
		Line:  int(node.StartPosition().Row) + 1,
	}

	for i := uint(0); i < node.NamedChildCount(); i++ {
		child := node.NamedChild(i)
		if modNode != nil && child.StartByte() == modNode.StartByte() && child.EndByte() == modNode.EndByte() {
			continue
		}
		switch child.Kind() {
		case "dotted_name", "identifier":
			name := strings.TrimSpace(child.Utf8Text(src))
			if name != "" {
				imp.Names = append(imp.Names, name)
			}
		case "aliased_import":
			nameNode := child.ChildByFieldName("name")
			aliasNode := child.ChildByFieldName("alias")
			if nameNode == nil {
				continue
			}
			origName := strings.TrimSpace(nameNode.Utf8Text(src))
			if origName == "" {
				continue
			}
			imp.Names = append(imp.Names, origName)
			if aliasNode != nil {
				if al := strings.TrimSpace(aliasNode.Utf8Text(src)); al != "" {
					if imp.NameAliases == nil {
						imp.NameAliases = make(map[string]string)
					}
					imp.NameAliases[origName] = al
				}
			}
		}
	}

	if imp.Path == "" && len(imp.Names) == 0 {
		return RawImport{}, false
	}
	return imp, true
}

func extractPythonFunction(node *sitter.Node, src []byte, startLine int) (RawSymbol, bool) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return RawSymbol{}, false
	}
	name := strings.TrimSpace(nameNode.Utf8Text(src))
	if name == "" {
		return RawSymbol{}, false
	}

	endLine := int(node.EndPosition().Row) + 1
	loc := endLine - startLine + 1
	if loc < 1 {
		loc = 1
	}

	body := node.ChildByFieldName("body")
	sig := slicePythonSignature(node, body, src, "def "+name+"():")

	varTypes := make(map[string]string)
	collectPythonParamTypes(node.ChildByFieldName("parameters"), src, varTypes)

	complexity := 1
	var calls []RawCall
	if body != nil {
		collectPythonLocalVarTypes(body, src, varTypes)
		complexity += countPythonBranches(body, src)
		extractPythonCalls(body, src, "", varTypes, &calls)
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

func extractPythonClass(node *sitter.Node, src []byte, startLine int, out *FileSymbols) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return
	}
	className := strings.TrimSpace(nameNode.Utf8Text(src))
	if className == "" {
		return
	}

	endLine := int(node.EndPosition().Row) + 1
	loc := endLine - startLine + 1
	if loc < 1 {
		loc = 1
	}

	kind := graph.SymbolStruct
	bases := extractPythonBaseClasses(node.ChildByFieldName("superclasses"), src)
	for _, b := range bases {
		if b == "Protocol" || b == "ABC" || b == "ABCMeta" {
			kind = graph.SymbolInterface
			continue
		}
		if b == "object" || b == "Generic" {
			continue
		}
		out.Implements = append(out.Implements, RawImplements{
			StructName: className,
			TraitName:  b,
			Line:       startLine,
		})
	}

	body := node.ChildByFieldName("body")
	sig := slicePythonSignature(node, body, src, "class "+className+":")

	classIdx := len(out.Symbols)
	out.Symbols = append(out.Symbols, RawSymbol{
		Name:       className,
		ShortName:  className,
		Signature:  sig,
		Kind:       kind,
		StartLine:  startLine,
		EndLine:    endLine,
		LOC:        loc,
		Complexity: 1,
	})

	if body == nil {
		return
	}

	// Collect class field types from class-body annotations and __init__ self assignments.
	classFieldTypes := make(map[string]string)
	collectPythonClassFieldTypes(body, src, classFieldTypes)

	var ifaceMethods []string
	for i := uint(0); i < body.NamedChildCount(); i++ {
		member := body.NamedChild(i)
		var fnNode *sitter.Node
		mStartLine := int(member.StartPosition().Row) + 1
		switch member.Kind() {
		case "function_definition":
			fnNode = member
		case "decorated_definition":
			if def := member.ChildByFieldName("definition"); def != nil && def.Kind() == "function_definition" {
				fnNode = def
			}
		}
		if fnNode == nil {
			continue
		}
		if sym, ok := extractPythonMethod(className, fnNode, src, mStartLine, classFieldTypes); ok {
			out.Symbols = append(out.Symbols, sym)
			if kind == graph.SymbolInterface {
				ifaceMethods = append(ifaceMethods, sym.ShortName)
			}
		}
	}
	if kind == graph.SymbolInterface && len(ifaceMethods) > 0 {
		out.Symbols[classIdx].Methods = ifaceMethods
	}
}

func extractPythonMethod(className string, node *sitter.Node, src []byte, startLine int, fieldTypes map[string]string) (RawSymbol, bool) {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return RawSymbol{}, false
	}
	shortName := strings.TrimSpace(nameNode.Utf8Text(src))
	if shortName == "" {
		return RawSymbol{}, false
	}

	endLine := int(node.EndPosition().Row) + 1
	loc := endLine - startLine + 1
	if loc < 1 {
		loc = 1
	}

	body := node.ChildByFieldName("body")
	sig := slicePythonSignature(node, body, src, "def "+shortName+"(self):")

	varTypes := make(map[string]string, len(fieldTypes)+6)
	varTypes["self"] = className
	varTypes["cls"] = className
	for k, v := range fieldTypes {
		varTypes["self."+k] = v
	}
	collectPythonParamTypes(node.ChildByFieldName("parameters"), src, varTypes)

	complexity := 1
	var calls []RawCall
	if body != nil {
		collectPythonLocalVarTypes(body, src, varTypes)
		complexity += countPythonBranches(body, src)
		extractPythonCalls(body, src, className, varTypes, &calls)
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

func extractPythonBaseClasses(argList *sitter.Node, src []byte) []string {
	if argList == nil {
		return nil
	}
	var bases []string
	for i := uint(0); i < argList.NamedChildCount(); i++ {
		c := argList.NamedChild(i)
		switch c.Kind() {
		case "identifier":
			if name := strings.TrimSpace(c.Utf8Text(src)); name != "" {
				bases = append(bases, name)
			}
		case "attribute":
			if attr := c.ChildByFieldName("attribute"); attr != nil {
				if name := strings.TrimSpace(attr.Utf8Text(src)); name != "" {
					bases = append(bases, name)
				}
			}
		case "subscript":
			if val := c.ChildByFieldName("value"); val != nil {
				if name := extractPythonTypeName(val, src); name != "" {
					bases = append(bases, name)
				}
			}
		case "keyword_argument":
			// e.g. `metaclass=ABCMeta`
			if val := c.ChildByFieldName("value"); val != nil {
				if name := extractPythonTypeName(val, src); name != "" {
					bases = append(bases, name)
				}
			}
		}
	}
	return bases
}

func slicePythonSignature(node, body *sitter.Node, src []byte, fallback string) string {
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

func collectPythonClassFieldTypes(body *sitter.Node, src []byte, fieldTypes map[string]string) {
	if body == nil {
		return
	}
	for i := uint(0); i < body.NamedChildCount(); i++ {
		stmt := body.NamedChild(i)
		switch stmt.Kind() {
		case "expression_statement":
			if stmt.NamedChildCount() > 0 && stmt.NamedChild(0).Kind() == "assignment" {
				a := stmt.NamedChild(0)
				left := a.ChildByFieldName("left")
				if left != nil && left.Kind() == "identifier" {
					fName := strings.TrimSpace(left.Utf8Text(src))
					if t := extractPythonTypeName(a.ChildByFieldName("type"), src); t != "" {
						fieldTypes[fName] = t
					} else if t := inferPythonCallType(a.ChildByFieldName("right"), src); t != "" {
						fieldTypes[fName] = t
					}
				}
			}
		case "function_definition":
			if nameNode := stmt.ChildByFieldName("name"); nameNode != nil && strings.TrimSpace(nameNode.Utf8Text(src)) == "__init__" {
				tmp := make(map[string]string)
				collectPythonParamTypes(stmt.ChildByFieldName("parameters"), src, tmp)
				if initBody := stmt.ChildByFieldName("body"); initBody != nil {
					collectPythonSelfFieldTypes(initBody, src, tmp, fieldTypes)
				}
			}
		}
	}
}

func collectPythonSelfFieldTypes(node *sitter.Node, src []byte, paramTypes, fieldTypes map[string]string) {
	if node == nil {
		return
	}
	if node.Kind() == "assignment" {
		left := node.ChildByFieldName("left")
		if left != nil && left.Kind() == "attribute" {
			obj := left.ChildByFieldName("object")
			attr := left.ChildByFieldName("attribute")
			if obj != nil && attr != nil && strings.TrimSpace(obj.Utf8Text(src)) == "self" {
				fName := strings.TrimSpace(attr.Utf8Text(src))
				if t := extractPythonTypeName(node.ChildByFieldName("type"), src); t != "" {
					fieldTypes[fName] = t
				} else if right := node.ChildByFieldName("right"); right != nil {
					if t := inferPythonCallType(right, src); t != "" {
						fieldTypes[fName] = t
					} else if right.Kind() == "identifier" {
						if pt, ok := paramTypes[strings.TrimSpace(right.Utf8Text(src))]; ok {
							fieldTypes[fName] = pt
						}
					}
				}
			}
		}
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		collectPythonSelfFieldTypes(node.NamedChild(i), src, paramTypes, fieldTypes)
	}
}

func collectPythonParamTypes(params *sitter.Node, src []byte, varTypes map[string]string) {
	if params == nil {
		return
	}
	for i := uint(0); i < params.NamedChildCount(); i++ {
		p := params.NamedChild(i)
		switch p.Kind() {
		case "typed_parameter":
			typ := p.ChildByFieldName("type")
			var pName string
			for j := uint(0); j < p.NamedChildCount(); j++ {
				c := p.NamedChild(j)
				if c.Kind() == "identifier" {
					pName = strings.TrimSpace(c.Utf8Text(src))
					break
				}
			}
			if pName != "" && typ != nil {
				if t := extractPythonTypeName(typ, src); t != "" {
					varTypes[pName] = t
				}
			}
		case "typed_default_parameter":
			nameNode := p.ChildByFieldName("name")
			typ := p.ChildByFieldName("type")
			if nameNode != nil && typ != nil {
				pName := strings.TrimSpace(nameNode.Utf8Text(src))
				if t := extractPythonTypeName(typ, src); t != "" {
					varTypes[pName] = t
				}
			}
		}
	}
}

func collectPythonLocalVarTypes(node *sitter.Node, src []byte, varTypes map[string]string) {
	if node == nil {
		return
	}
	if node.Kind() == "assignment" {
		left := node.ChildByFieldName("left")
		if left != nil && (left.Kind() == "identifier" || left.Kind() == "attribute") {
			varName := collapseWhitespace(left.Utf8Text(src))
			if t := extractPythonTypeName(node.ChildByFieldName("type"), src); t != "" {
				varTypes[varName] = t
			} else if t := inferPythonCallType(node.ChildByFieldName("right"), src); t != "" {
				varTypes[varName] = t
			}
		}
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		collectPythonLocalVarTypes(node.NamedChild(i), src, varTypes)
	}
}

func extractPythonTypeName(node *sitter.Node, src []byte) string {
	if node == nil {
		return ""
	}
	switch node.Kind() {
	case "identifier":
		t := strings.TrimSpace(node.Utf8Text(src))
		if isPythonBuiltinType(t) {
			return ""
		}
		return t
	case "attribute":
		if attr := node.ChildByFieldName("attribute"); attr != nil {
			t := strings.TrimSpace(attr.Utf8Text(src))
			if isPythonBuiltinType(t) {
				return ""
			}
			return t
		}
	case "generic_type", "subscript":
		// Handle Optional[Router], list[Packet], etc.
		for i := uint(0); i < node.NamedChildCount(); i++ {
			c := node.NamedChild(i)
			if t := extractPythonTypeName(c, src); t != "" {
				return t
			}
		}
	default:
		for i := uint(0); i < node.NamedChildCount(); i++ {
			if t := extractPythonTypeName(node.NamedChild(i), src); t != "" {
				return t
			}
		}
	}
	return ""
}

func isPythonBuiltinType(name string) bool {
	switch name {
	case "", "int", "str", "float", "bool", "bytes", "list", "dict", "set", "tuple",
		"None", "Any", "Optional", "Union", "List", "Dict", "Set", "Tuple", "Sequence",
		"Iterable", "Callable", "Mapping", "object", "type":
		return true
	}
	return false
}

func inferPythonCallType(node *sitter.Node, src []byte) string {
	if node == nil || node.Kind() != "call" {
		return ""
	}
	fn := node.ChildByFieldName("function")
	if fn == nil {
		return ""
	}
	switch fn.Kind() {
	case "identifier":
		name := strings.TrimSpace(fn.Utf8Text(src))
		if isUpperInitial(name) {
			return name
		}
	case "attribute":
		attr := fn.ChildByFieldName("attribute")
		if attr != nil {
			name := strings.TrimSpace(attr.Utf8Text(src))
			if isUpperInitial(name) {
				return name
			}
		}
	}
	return ""
}

func countPythonBranches(node *sitter.Node, src []byte) int {
	if node == nil {
		return 0
	}
	count := 0
	switch node.Kind() {
	case "if_statement", "elif_clause", "for_statement", "while_statement",
		"except_clause", "conditional_expression", "boolean_operator",
		"for_in_clause", "if_clause", "case_clause":
		count++
	}
	for i := uint(0); i < node.ChildCount(); i++ {
		count += countPythonBranches(node.Child(i), src)
	}
	return count
}

func extractPythonCalls(node *sitter.Node, src []byte, currentClass string, varTypes map[string]string, calls *[]RawCall) {
	if node == nil {
		return
	}
	if node.Kind() == "call" {
		fn := node.ChildByFieldName("function")
		line := int(node.StartPosition().Row) + 1
		if fn != nil {
			switch fn.Kind() {
			case "identifier":
				*calls = append(*calls, RawCall{
					Name: strings.TrimSpace(fn.Utf8Text(src)),
					Line: line,
				})
			case "attribute":
				obj := fn.ChildByFieldName("object")
				attr := fn.ChildByFieldName("attribute")
				if attr != nil {
					attrName := strings.TrimSpace(attr.Utf8Text(src))
					qual := ""
					hint := ""
					if obj != nil {
						switch obj.Kind() {
						case "identifier":
							qual = strings.TrimSpace(obj.Utf8Text(src))
							if qual == "self" || qual == "cls" {
								hint = currentClass
							} else if t, ok := varTypes[qual]; ok {
								hint = t
							} else if isUpperInitial(qual) {
								hint = qual
							}
						case "attribute":
							objText := collapseWhitespace(obj.Utf8Text(src))
							if t, ok := varTypes[objText]; ok {
								hint = t
							}
							qual = objText
							if subAttr := obj.ChildByFieldName("attribute"); subAttr != nil && hint != "" {
								qual = strings.TrimSpace(subAttr.Utf8Text(src))
							}
						case "call":
							if t := inferPythonCallType(obj, src); t != "" {
								hint = t
								qual = t
							}
						}
					}
					*calls = append(*calls, RawCall{
						Qualifier:    qual,
						Name:         attrName,
						ReceiverHint: hint,
						Line:         line,
					})
				}
			}
		}
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		extractPythonCalls(node.NamedChild(i), src, currentClass, varTypes, calls)
	}
}

// RustAnalyzer parses Rust (.rs) source files using Tree-sitter.
type RustAnalyzer struct{}

// NewRustAnalyzer returns a Tree-sitter powered Rust language analyzer.
func NewRustAnalyzer() *RustAnalyzer {
	return &RustAnalyzer{}
}

// Extensions returns the file extensions handled by RustAnalyzer.
func (a *RustAnalyzer) Extensions() []string {
	return []string{".rs"}
}

// ParseFile parses a Rust source file into FileSymbols.
func (a *RustAnalyzer) ParseFile(filePath string, src []byte) (*FileSymbols, error) {
	parser := sitter.NewParser()
	defer parser.Close()

	lang := sitter.NewLanguage(tree_sitter_rust.Language())
	if err := parser.SetLanguage(lang); err != nil {
		return nil, fmt.Errorf("set Rust language: %w", err)
	}

	tree := parser.Parse(src, nil)
	if tree == nil {
		return nil, fmt.Errorf("parse Rust file %s: nil syntax tree", filePath)
	}
	defer tree.Close()

	out := &FileSymbols{
		Path:      filepath.ToSlash(filePath),
		Lang:      "rust",
		LineCount: countLines(src),
	}

	structFieldTypes := make(map[string]map[string]string)
	collectRustStructFieldTypes(tree.RootNode(), src, structFieldTypes)
	walkRustItems(tree.RootNode(), src, structFieldTypes, out)
	return out, nil
}

func collectRustStructFieldTypes(node *sitter.Node, src []byte, out map[string]map[string]string) {
	if node == nil {
		return
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		child := node.NamedChild(i)
		switch child.Kind() {
		case "struct_item":
			nameNode := child.ChildByFieldName("name")
			body := child.ChildByFieldName("body")
			if nameNode == nil || body == nil {
				continue
			}
			sName := strings.TrimSpace(nameNode.Utf8Text(src))
			if sName == "" {
				continue
			}
			for j := uint(0); j < body.NamedChildCount(); j++ {
				field := body.NamedChild(j)
				if field.Kind() != "field_declaration" {
					continue
				}
				fNameNode := field.ChildByFieldName("name")
				fTypeNode := field.ChildByFieldName("type")
				if fNameNode != nil && fTypeNode != nil {
					if tName := extractRustBaseTypeName(fTypeNode, src); tName != "" && !isRustPrimitiveType(tName) {
						if out[sName] == nil {
							out[sName] = make(map[string]string)
						}
						out[sName][strings.TrimSpace(fNameNode.Utf8Text(src))] = tName
					}
				}
			}
		case "mod_item":
			if body := child.ChildByFieldName("body"); body != nil {
				collectRustStructFieldTypes(body, src, out)
			}
		}
	}
}

func walkRustItems(node *sitter.Node, src []byte, structFieldTypes map[string]map[string]string, out *FileSymbols) {
	if node == nil {
		return
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		child := node.NamedChild(i)
		switch child.Kind() {
		case "use_declaration":
			if arg := child.ChildByFieldName("argument"); arg != nil {
				collectRustUseTree(arg, "", src, int(child.StartPosition().Row)+1, &out.Imports)
			}
		case "mod_item":
			nameNode := child.ChildByFieldName("name")
			body := child.ChildByFieldName("body")
			if body == nil {
				if nameNode != nil {
					modName := strings.TrimSpace(nameNode.Utf8Text(src))
					if modName != "" {
						out.Imports = append(out.Imports, RawImport{
							Alias: modName,
							Path:  modName,
							Line:  int(child.StartPosition().Row) + 1,
						})
					}
				}
			} else {
				walkRustItems(body, src, structFieldTypes, out)
			}
		case "function_item":
			if sym, ok := extractRustFunction(child, "", src, nil); ok {
				out.Symbols = append(out.Symbols, sym)
			}
		case "struct_item":
			if sym, ok := extractRustTypeItem(child, "struct", graph.SymbolStruct, src); ok {
				out.Symbols = append(out.Symbols, sym)
			}
		case "enum_item":
			if sym, ok := extractRustTypeItem(child, "enum", graph.SymbolStruct, src); ok {
				out.Symbols = append(out.Symbols, sym)
			}
		case "trait_item":
			if sym, ok := extractRustTrait(child, src); ok {
				out.Symbols = append(out.Symbols, sym)
			}
		case "impl_item":
			extractRustImpl(child, src, structFieldTypes, out)
		}
	}
}

func collectRustUseTree(node *sitter.Node, prefix string, src []byte, line int, out *[]RawImport) {
	if node == nil {
		return
	}
	switch node.Kind() {
	case "identifier":
		name := strings.TrimSpace(node.Utf8Text(src))
		if name == "" {
			return
		}
		if prefix == "" {
			*out = append(*out, RawImport{
				Alias: name,
				Path:  name,
				Line:  line,
			})
		} else if name == "self" {
			*out = append(*out, RawImport{
				Alias: lastRustSegment(prefix),
				Path:  prefix,
				Line:  line,
			})
		} else {
			*out = append(*out, RawImport{
				Alias: lastRustSegment(prefix),
				Path:  prefix,
				Names: []string{name},
				Line:  line,
			})
		}
	case "self", "crate", "super":
		if prefix != "" {
			*out = append(*out, RawImport{
				Alias: lastRustSegment(prefix),
				Path:  prefix,
				Line:  line,
			})
		}
	case "scoped_identifier":
		pathNode := node.ChildByFieldName("path")
		nameNode := node.ChildByFieldName("name")
		if nameNode == nil {
			return
		}
		segPath := ""
		if pathNode != nil {
			segPath = strings.TrimSpace(pathNode.Utf8Text(src))
		}
		fullPrefix := joinRustPath(prefix, segPath)
		name := strings.TrimSpace(nameNode.Utf8Text(src))
		if name == "" {
			return
		}
		if name == "self" {
			*out = append(*out, RawImport{
				Alias: lastRustSegment(fullPrefix),
				Path:  fullPrefix,
				Line:  line,
			})
			return
		}
		*out = append(*out, RawImport{
			Alias: lastRustSegment(fullPrefix),
			Path:  fullPrefix,
			Names: []string{name},
			Line:  line,
		})
	case "use_as_clause":
		pathNode := node.ChildByFieldName("path")
		aliasNode := node.ChildByFieldName("alias")
		if pathNode == nil {
			return
		}
		fullPath := joinRustPath(prefix, strings.TrimSpace(pathNode.Utf8Text(src)))
		alias := ""
		if aliasNode != nil {
			alias = strings.TrimSpace(aliasNode.Utf8Text(src))
		}
		modPath, symName := splitRustLastSegment(fullPath)
		if modPath == "" {
			if alias == "" {
				alias = symName
			}
			*out = append(*out, RawImport{
				Alias: alias,
				Path:  symName,
				Line:  line,
			})
		} else if symName == "self" {
			if alias == "" {
				alias = lastRustSegment(modPath)
			}
			*out = append(*out, RawImport{
				Alias: alias,
				Path:  modPath,
				Line:  line,
			})
		} else {
			imp := RawImport{
				Alias: lastRustSegment(modPath),
				Path:  modPath,
				Names: []string{symName},
				Line:  line,
			}
			if alias != "" && alias != symName {
				imp.NameAliases = map[string]string{symName: alias}
			}
			*out = append(*out, imp)
		}
	case "scoped_use_list":
		pathNode := node.ChildByFieldName("path")
		listNode := node.ChildByFieldName("list")
		newPrefix := prefix
		if pathNode != nil {
			newPrefix = joinRustPath(prefix, strings.TrimSpace(pathNode.Utf8Text(src)))
		}
		if listNode != nil {
			for i := uint(0); i < listNode.NamedChildCount(); i++ {
				collectRustUseTree(listNode.NamedChild(i), newPrefix, src, line, out)
			}
		}
	case "use_list":
		for i := uint(0); i < node.NamedChildCount(); i++ {
			collectRustUseTree(node.NamedChild(i), prefix, src, line, out)
		}
	case "use_wildcard":
		fullPrefix := prefix
		for i := uint(0); i < node.NamedChildCount(); i++ {
			c := node.NamedChild(i)
			txt := strings.TrimSpace(c.Utf8Text(src))
			if txt != "" {
				fullPrefix = joinRustPath(prefix, txt)
				break
			}
		}
		if fullPrefix != "" {
			*out = append(*out, RawImport{
				Alias: lastRustSegment(fullPrefix),
				Path:  fullPrefix,
				Line:  line,
			})
		}
	}
}

func extractRustTypeItem(node *sitter.Node, keyword string, kind graph.SymbolKind, src []byte) (RawSymbol, bool) {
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
		Signature:  keyword + " " + name,
		Kind:       kind,
		StartLine:  startLine,
		EndLine:    endLine,
		LOC:        loc,
		Complexity: 1,
	}, true
}

func extractRustTrait(node *sitter.Node, src []byte) (RawSymbol, bool) {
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

	var methods []string
	if body := node.ChildByFieldName("body"); body != nil {
		for i := uint(0); i < body.NamedChildCount(); i++ {
			item := body.NamedChild(i)
			if item.Kind() == "function_signature_item" || item.Kind() == "function_item" {
				if mName := item.ChildByFieldName("name"); mName != nil {
					if s := strings.TrimSpace(mName.Utf8Text(src)); s != "" {
						methods = append(methods, s)
					}
				}
			}
		}
	}

	return RawSymbol{
		Name:       name,
		ShortName:  name,
		Signature:  "trait " + name,
		Kind:       graph.SymbolInterface,
		StartLine:  startLine,
		EndLine:    endLine,
		LOC:        loc,
		Complexity: 1,
		Methods:    methods,
	}, true
}

func extractRustImpl(node *sitter.Node, src []byte, structFieldTypes map[string]map[string]string, out *FileSymbols) {
	typeNode := node.ChildByFieldName("type")
	typeName := extractRustBaseTypeName(typeNode, src)
	if typeName == "" {
		return
	}

	startLine := int(node.StartPosition().Row) + 1
	if traitNode := node.ChildByFieldName("trait"); traitNode != nil {
		if traitName := extractRustBaseTypeName(traitNode, src); traitName != "" {
			out.Implements = append(out.Implements, RawImplements{
				StructName: typeName,
				TraitName:  traitName,
				Line:       startLine,
			})
		}
	}

	body := node.ChildByFieldName("body")
	if body == nil {
		return
	}
	fieldTypes := structFieldTypes[typeName]
	for i := uint(0); i < body.NamedChildCount(); i++ {
		member := body.NamedChild(i)
		if member.Kind() == "function_item" {
			if sym, ok := extractRustFunction(member, typeName, src, fieldTypes); ok {
				out.Symbols = append(out.Symbols, sym)
			}
		}
	}
}

func extractRustFunction(node *sitter.Node, implType string, src []byte, fieldTypes map[string]string) (RawSymbol, bool) {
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
	sig := sliceTSSignature(node, body, src, "fn "+shortName+"()")

	varTypes := make(map[string]string, len(fieldTypes)+6)
	if implType != "" {
		varTypes["self"] = implType
		for k, v := range fieldTypes {
			varTypes["self."+k] = v
		}
	}
	collectRustParamTypes(node.ChildByFieldName("parameters"), src, varTypes)

	complexity := 1
	var calls []RawCall
	if body != nil {
		collectRustLocalVarTypes(body, src, implType, varTypes)
		complexity += countRustBranches(body, src)
		extractRustCalls(body, src, implType, varTypes, &calls)
	}

	kind := graph.SymbolFunc
	fullName := shortName
	if implType != "" {
		kind = graph.SymbolMethod
		fullName = implType + "." + shortName
	}

	return RawSymbol{
		Name:       fullName,
		ShortName:  shortName,
		Receiver:   implType,
		Signature:  sig,
		Kind:       kind,
		StartLine:  startLine,
		EndLine:    endLine,
		LOC:        loc,
		Complexity: complexity,
		Calls:      calls,
	}, true
}

func collectRustParamTypes(params *sitter.Node, src []byte, varTypes map[string]string) {
	if params == nil {
		return
	}
	for i := uint(0); i < params.NamedChildCount(); i++ {
		p := params.NamedChild(i)
		if p.Kind() != "parameter" {
			continue
		}
		pat := p.ChildByFieldName("pattern")
		typ := p.ChildByFieldName("type")
		if pat == nil || typ == nil {
			continue
		}
		pName := extractRustPatternIdent(pat, src)
		if pName == "" {
			continue
		}
		if tName := extractRustBaseTypeName(typ, src); tName != "" && !isRustPrimitiveType(tName) {
			varTypes[pName] = tName
		}
	}
}

func collectRustLocalVarTypes(node *sitter.Node, src []byte, currentType string, varTypes map[string]string) {
	if node == nil {
		return
	}
	if node.Kind() == "let_declaration" {
		pat := node.ChildByFieldName("pattern")
		varName := extractRustPatternIdent(pat, src)
		if varName != "" {
			if typ := node.ChildByFieldName("type"); typ != nil {
				if tName := extractRustBaseTypeName(typ, src); tName != "" && !isRustPrimitiveType(tName) {
					varTypes[varName] = tName
				}
			} else if val := node.ChildByFieldName("value"); val != nil {
				if tName := inferRustExprType(val, src, currentType); tName != "" {
					varTypes[varName] = tName
				}
			}
		}
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		collectRustLocalVarTypes(node.NamedChild(i), src, currentType, varTypes)
	}
}

func extractRustPatternIdent(node *sitter.Node, src []byte) string {
	if node == nil {
		return ""
	}
	switch node.Kind() {
	case "identifier":
		return strings.TrimSpace(node.Utf8Text(src))
	case "mutable_specifier":
		return ""
	default:
		for i := uint(0); i < node.NamedChildCount(); i++ {
			if name := extractRustPatternIdent(node.NamedChild(i), src); name != "" {
				return name
			}
		}
	}
	return ""
}

func extractRustBaseTypeName(node *sitter.Node, src []byte) string {
	if node == nil {
		return ""
	}
	switch node.Kind() {
	case "type_identifier":
		return strings.TrimSpace(node.Utf8Text(src))
	case "scoped_type_identifier":
		if name := node.ChildByFieldName("name"); name != nil {
			return strings.TrimSpace(name.Utf8Text(src))
		}
	case "generic_type":
		if typ := node.ChildByFieldName("type"); typ != nil {
			return extractRustBaseTypeName(typ, src)
		}
	case "reference_type", "pointer_type", "bounded_type":
		if typ := node.ChildByFieldName("type"); typ != nil {
			return extractRustBaseTypeName(typ, src)
		}
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		if t := extractRustBaseTypeName(node.NamedChild(i), src); t != "" {
			return t
		}
	}
	return ""
}

func inferRustExprType(node *sitter.Node, src []byte, currentType string) string {
	if node == nil {
		return ""
	}
	switch node.Kind() {
	case "struct_expression":
		if name := node.ChildByFieldName("name"); name != nil {
			t := extractRustBaseTypeName(name, src)
			if t == "Self" {
				return currentType
			}
			if t != "" {
				return t
			}
			return lastRustSegment(strings.TrimSpace(name.Utf8Text(src)))
		}
	case "call_expression":
		fn := node.ChildByFieldName("function")
		if fn != nil && fn.Kind() == "generic_function" {
			fn = fn.ChildByFieldName("function")
		}
		if fn != nil && fn.Kind() == "scoped_identifier" {
			if pathNode := fn.ChildByFieldName("path"); pathNode != nil {
				seg := lastRustSegment(strings.TrimSpace(pathNode.Utf8Text(src)))
				if seg == "Self" {
					return currentType
				}
				if isUpperInitial(seg) {
					return seg
				}
			}
		}
	case "reference_expression":
		if val := node.ChildByFieldName("value"); val != nil {
			return inferRustExprType(val, src, currentType)
		}
	}
	return ""
}

func isRustPrimitiveType(name string) bool {
	switch name {
	case "", "i8", "i16", "i32", "i64", "i128", "isize",
		"u8", "u16", "u32", "u64", "u128", "usize",
		"f32", "f64", "bool", "char", "str", "String",
		"Vec", "Option", "Result", "Box", "Rc", "Arc":
		return true
	}
	return false
}

func countRustBranches(node *sitter.Node, src []byte) int {
	if node == nil {
		return 0
	}
	count := 0
	switch node.Kind() {
	case "if_expression", "for_expression", "while_expression", "loop_expression", "match_arm":
		count++
	case "binary_expression":
		if op := node.ChildByFieldName("operator"); op != nil {
			opText := op.Utf8Text(src)
			if opText == "&&" || opText == "||" {
				count++
			}
		}
	}
	for i := uint(0); i < node.ChildCount(); i++ {
		count += countRustBranches(node.Child(i), src)
	}
	return count
}

func extractRustCalls(node *sitter.Node, src []byte, currentType string, varTypes map[string]string, calls *[]RawCall) {
	if node == nil {
		return
	}
	if node.Kind() == "call_expression" {
		fn := node.ChildByFieldName("function")
		line := int(node.StartPosition().Row) + 1
		if fn != nil && fn.Kind() == "generic_function" {
			fn = fn.ChildByFieldName("function")
		}
		if fn != nil {
			switch fn.Kind() {
			case "identifier":
				*calls = append(*calls, RawCall{
					Name: strings.TrimSpace(fn.Utf8Text(src)),
					Line: line,
				})
			case "scoped_identifier":
				pathNode := fn.ChildByFieldName("path")
				nameNode := fn.ChildByFieldName("name")
				if nameNode != nil {
					fnName := strings.TrimSpace(nameNode.Utf8Text(src))
					pathText := ""
					if pathNode != nil {
						pathText = strings.TrimSpace(pathNode.Utf8Text(src))
					}
					lastSeg := lastRustSegment(pathText)
					hint := ""
					if lastSeg == "Self" {
						hint = currentType
					} else if isUpperInitial(lastSeg) {
						hint = lastSeg
					}
					*calls = append(*calls, RawCall{
						Qualifier:    lastSeg,
						Name:         fnName,
						ReceiverHint: hint,
						Line:         line,
					})
				}
			case "field_expression":
				val := fn.ChildByFieldName("value")
				field := fn.ChildByFieldName("field")
				if field != nil {
					methodName := strings.TrimSpace(field.Utf8Text(src))
					qual := ""
					hint := ""
					if val != nil {
						switch val.Kind() {
						case "self":
							qual = "self"
							hint = currentType
						case "identifier":
							qual = strings.TrimSpace(val.Utf8Text(src))
							if t, ok := varTypes[qual]; ok {
								hint = t
							}
						case "field_expression":
							valText := collapseWhitespace(val.Utf8Text(src))
							if t, ok := varTypes[valText]; ok {
								hint = t
							}
							if subField := val.ChildByFieldName("field"); subField != nil {
								qual = strings.TrimSpace(subField.Utf8Text(src))
							}
						case "call_expression", "struct_expression":
							if t := inferRustExprType(val, src, currentType); t != "" {
								hint = t
								qual = t
							}
						}
					}
					*calls = append(*calls, RawCall{
						Qualifier:    qual,
						Name:         methodName,
						ReceiverHint: hint,
						Line:         line,
					})
				}
			}
		}
	}
	for i := uint(0); i < node.NamedChildCount(); i++ {
		extractRustCalls(node.NamedChild(i), src, currentType, varTypes, calls)
	}
}

func lastDotSegment(s string) string {
	if idx := strings.LastIndex(s, "."); idx >= 0 {
		return s[idx+1:]
	}
	return s
}

func lastRustSegment(s string) string {
	if idx := strings.LastIndex(s, "::"); idx >= 0 {
		return s[idx+2:]
	}
	return s
}

func splitRustLastSegment(s string) (prefix, last string) {
	if idx := strings.LastIndex(s, "::"); idx >= 0 {
		return s[:idx], s[idx+2:]
	}
	return "", s
}

func joinRustPath(prefix, seg string) string {
	if prefix == "" {
		return seg
	}
	if seg == "" {
		return prefix
	}
	return prefix + "::" + seg
}

func isUpperInitial(s string) bool {
	if s == "" {
		return false
	}
	return s[0] >= 'A' && s[0] <= 'Z'
}
