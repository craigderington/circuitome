package ast

import (
	goast "go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/cartograph/cartograph/pkg/graph"
)

// GoAnalyzer parses Go source files using the Go standard library (zero CGO).
type GoAnalyzer struct{}

// NewGoAnalyzer returns a new Go language analyzer.
func NewGoAnalyzer() *GoAnalyzer {
	return &GoAnalyzer{}
}

// Extensions returns the file extensions handled by GoAnalyzer.
func (a *GoAnalyzer) Extensions() []string {
	return []string{".go"}
}

// ParseFile parses a single Go file and extracts functions, methods, structs, interfaces, imports, and calls.
func (a *GoAnalyzer) ParseFile(filePath string, src []byte) (*FileSymbols, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filePath, src, 0)
	if err != nil {
		return nil, err
	}

	out := &FileSymbols{
		Path:      filepath.ToSlash(filePath),
		Lang:      "go",
		Package:   file.Name.Name,
		LineCount: countLines(src),
	}

	for _, imp := range file.Imports {
		rawPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		alias := ""
		if imp.Name != nil {
			alias = imp.Name.Name
		} else {
			alias = deriveImportAlias(rawPath)
		}
		out.Imports = append(out.Imports, RawImport{
			Alias: alias,
			Path:  rawPath,
			Line:  fset.Position(imp.Pos()).Line,
		})
	}

	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *goast.FuncDecl:
			out.Symbols = append(out.Symbols, extractGoFunc(fset, src, d))
		case *goast.GenDecl:
			if d.Tok != token.TYPE {
				continue
			}
			for _, spec := range d.Specs {
				ts, ok := spec.(*goast.TypeSpec)
				if !ok {
					continue
				}
				if sym, ok := extractGoType(fset, ts); ok {
					out.Symbols = append(out.Symbols, sym)
				}
			}
		}
	}

	return out, nil
}

func extractGoFunc(fset *token.FileSet, src []byte, fn *goast.FuncDecl) RawSymbol {
	startPos := fset.Position(fn.Pos())
	endPos := fset.Position(fn.End())
	loc := endPos.Line - startPos.Line + 1
	if loc < 1 {
		loc = 1
	}

	kind := graph.SymbolFunc
	shortName := fn.Name.Name
	fullName := shortName
	recvType := ""

	varTypes := make(map[string]string)

	if fn.Recv != nil && len(fn.Recv.List) > 0 {
		kind = graph.SymbolMethod
		recvType = extractGoTypeName(fn.Recv.List[0].Type)
		if recvType != "" {
			fullName = recvType + "." + shortName
			for _, ident := range fn.Recv.List[0].Names {
				varTypes[ident.Name] = recvType
			}
		}
	}

	if fn.Type != nil && fn.Type.Params != nil {
		for _, field := range fn.Type.Params.List {
			tName := extractGoQualifiedTypeName(field.Type)
			if tName == "" {
				continue
			}
			for _, ident := range field.Names {
				varTypes[ident.Name] = tName
			}
		}
	}

	// Collect simple local variable assignments (e.g. `engine := calc.NewEngine(2)` or `e := &Engine{}`).
	if fn.Body != nil {
		collectGoLocalVarTypes(fn.Body, varTypes)
	}

	sig := extractGoFuncSignature(fset, src, fn)
	complexity := 1
	var calls []RawCall
	if fn.Body != nil {
		complexity += countGoBranches(fn.Body)
		calls = extractGoCalls(fset, fn.Body, varTypes)
	}

	return RawSymbol{
		Name:       fullName,
		ShortName:  shortName,
		Receiver:   recvType,
		Signature:  sig,
		Kind:       kind,
		StartLine:  startPos.Line,
		EndLine:    endPos.Line,
		LOC:        loc,
		Complexity: complexity,
		Calls:      calls,
	}
}

func extractGoType(fset *token.FileSet, ts *goast.TypeSpec) (RawSymbol, bool) {
	startPos := fset.Position(ts.Pos())
	endPos := fset.Position(ts.End())
	loc := endPos.Line - startPos.Line + 1
	if loc < 1 {
		loc = 1
	}

	switch t := ts.Type.(type) {
	case *goast.StructType:
		return RawSymbol{
			Name:       ts.Name.Name,
			ShortName:  ts.Name.Name,
			Signature:  "type " + ts.Name.Name + " struct",
			Kind:       graph.SymbolStruct,
			StartLine:  startPos.Line,
			EndLine:    endPos.Line,
			LOC:        loc,
			Complexity: 1,
		}, true
	case *goast.InterfaceType:
		var methods []string
		if t.Methods != nil {
			for _, field := range t.Methods.List {
				if _, isFunc := field.Type.(*goast.FuncType); isFunc {
					for _, name := range field.Names {
						methods = append(methods, name.Name)
					}
				}
			}
		}
		return RawSymbol{
			Name:       ts.Name.Name,
			ShortName:  ts.Name.Name,
			Signature:  "type " + ts.Name.Name + " interface",
			Kind:       graph.SymbolInterface,
			StartLine:  startPos.Line,
			EndLine:    endPos.Line,
			LOC:        loc,
			Complexity: 1,
			Methods:    methods,
		}, true
	default:
		return RawSymbol{}, false
	}
}

func extractGoFuncSignature(fset *token.FileSet, src []byte, fn *goast.FuncDecl) string {
	startOff := fset.Position(fn.Pos()).Offset
	endOff := fset.Position(fn.Type.End()).Offset
	if startOff >= 0 && endOff > startOff && endOff <= len(src) {
		return collapseWhitespace(string(src[startOff:endOff]))
	}
	return "func " + fn.Name.Name + "()"
}

func countGoBranches(body *goast.BlockStmt) int {
	branches := 0
	goast.Inspect(body, func(n goast.Node) bool {
		switch node := n.(type) {
		case *goast.IfStmt:
			branches++
		case *goast.ForStmt:
			branches++
		case *goast.RangeStmt:
			branches++
		case *goast.CaseClause:
			if len(node.List) > 0 {
				branches++
			}
		case *goast.CommClause:
			if node.Comm != nil {
				branches++
			}
		case *goast.BinaryExpr:
			if node.Op == token.LAND || node.Op == token.LOR {
				branches++
			}
		}
		return true
	})
	return branches
}

func extractGoCalls(fset *token.FileSet, body *goast.BlockStmt, varTypes map[string]string) []RawCall {
	var calls []RawCall
	goast.Inspect(body, func(n goast.Node) bool {
		ce, ok := n.(*goast.CallExpr)
		if !ok {
			return true
		}
		line := fset.Position(ce.Pos()).Line
		fun := unwrapGoIndexExpr(ce.Fun)
		switch f := fun.(type) {
		case *goast.Ident:
			calls = append(calls, RawCall{
				Name: f.Name,
				Line: line,
			})
		case *goast.SelectorExpr:
			qual := ""
			hint := ""
			switch x := unwrapGoIndexExpr(f.X).(type) {
			case *goast.Ident:
				qual = x.Name
				if t, ok := varTypes[x.Name]; ok {
					hint = t
				}
			case *goast.SelectorExpr:
				qual = x.Sel.Name
			}
			calls = append(calls, RawCall{
				Qualifier:    qual,
				Name:         f.Sel.Name,
				ReceiverHint: hint,
				Line:         line,
			})
		}
		return true
	})
	return calls
}

func collectGoLocalVarTypes(body *goast.BlockStmt, varTypes map[string]string) {
	goast.Inspect(body, func(n goast.Node) bool {
		switch stmt := n.(type) {
		case *goast.AssignStmt:
			if stmt.Tok != token.DEFINE && stmt.Tok != token.ASSIGN {
				return true
			}
			if len(stmt.Lhs) == len(stmt.Rhs) {
				for i := range stmt.Lhs {
					ident, ok := stmt.Lhs[i].(*goast.Ident)
					if !ok || ident.Name == "_" {
						continue
					}
					if t := inferGoExprType(stmt.Rhs[i]); t != "" {
						varTypes[ident.Name] = t
					}
				}
			}
		case *goast.ValueSpec:
			tName := ""
			if stmt.Type != nil {
				tName = extractGoQualifiedTypeName(stmt.Type)
			}
			for i, ident := range stmt.Names {
				if ident.Name == "_" {
					continue
				}
				if tName != "" {
					varTypes[ident.Name] = tName
				} else if i < len(stmt.Values) {
					if t := inferGoExprType(stmt.Values[i]); t != "" {
						varTypes[ident.Name] = t
					}
				}
			}
		}
		return true
	})
}

func inferGoExprType(expr goast.Expr) string {
	switch e := expr.(type) {
	case *goast.UnaryExpr:
		if e.Op == token.AND {
			return inferGoExprType(e.X)
		}
	case *goast.CompositeLit:
		return extractGoQualifiedTypeName(e.Type)
	case *goast.CallExpr:
		// Recognize Go constructor convention: `NewFoo(...)` or `pkg.NewFoo(...)`.
		fun := unwrapGoIndexExpr(e.Fun)
		switch f := fun.(type) {
		case *goast.Ident:
			if strings.HasPrefix(f.Name, "New") && len(f.Name) > 3 {
				return f.Name[3:]
			}
		case *goast.SelectorExpr:
			if x, ok := f.X.(*goast.Ident); ok && strings.HasPrefix(f.Sel.Name, "New") && len(f.Sel.Name) > 3 {
				return x.Name + "." + f.Sel.Name[3:]
			}
		}
	}
	return ""
}

func unwrapGoIndexExpr(expr goast.Expr) goast.Expr {
	switch e := expr.(type) {
	case *goast.IndexExpr:
		return e.X
	case *goast.IndexListExpr:
		return e.X
	default:
		return expr
	}
}

func extractGoTypeName(expr goast.Expr) string {
	switch t := expr.(type) {
	case *goast.StarExpr:
		return extractGoTypeName(t.X)
	case *goast.IndexExpr:
		return extractGoTypeName(t.X)
	case *goast.IndexListExpr:
		return extractGoTypeName(t.X)
	case *goast.Ident:
		return t.Name
	case *goast.SelectorExpr:
		return t.Sel.Name
	default:
		return ""
	}
}

func extractGoQualifiedTypeName(expr goast.Expr) string {
	switch t := expr.(type) {
	case *goast.StarExpr:
		return extractGoQualifiedTypeName(t.X)
	case *goast.IndexExpr:
		return extractGoQualifiedTypeName(t.X)
	case *goast.IndexListExpr:
		return extractGoQualifiedTypeName(t.X)
	case *goast.Ident:
		return t.Name
	case *goast.SelectorExpr:
		if x, ok := t.X.(*goast.Ident); ok {
			return x.Name + "." + t.Sel.Name
		}
		return t.Sel.Name
	default:
		return ""
	}
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
