package ast

import (
	"bufio"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/circuitome/circuitome/pkg/graph"
)

// LanguageAnalyzer extracts raw symbols, imports, and call sites from a single source file.
type LanguageAnalyzer interface {
	Extensions() []string
	ParseFile(filePath string, src []byte) (*FileSymbols, error)
}

// FileSymbols holds all static symbols and import declarations parsed from one file.
type FileSymbols struct {
	Path       string
	Lang       string
	Package    string
	LineCount  int
	Symbols    []RawSymbol
	Imports    []RawImport
	Implements []RawImplements
}

// RawImplements records an explicit trait, interface, or base-class implementation relationship.
type RawImplements struct {
	StructName string
	TraitName  string
	Line       int
}

// RawSymbol represents an unresolved symbol declaration extracted by a language analyzer.
type RawSymbol struct {
	Name       string
	ShortName  string
	Receiver   string
	Signature  string
	Kind       graph.SymbolKind
	StartLine  int
	EndLine    int
	LOC        int
	Complexity int
	Calls      []RawCall
	Methods    []string // method names declared on an interface (for EdgeImplements)
}

// RawCall represents a call expression or constructor invocation inside a symbol body.
type RawCall struct {
	Qualifier    string // package alias, object variable, or "this"
	Name         string // function or method name
	ReceiverHint string // optional resolved receiver type (e.g. "calc.Engine" or "Router")
	Line         int
	IsNew        bool
}

// RawImport represents an import or #include declaration in a source file.
type RawImport struct {
	Alias       string
	Path        string
	Names       []string
	NameAliases map[string]string // optional original symbol name -> local alias
	Line        int
}

var skippedDirs = map[string]struct{}{
	".git":         {},
	"node_modules": {},
	"dist":         {},
	"bin":          {},
	"vendor":       {},
	"__pycache__":  {},
	".venv":        {},
	"venv":         {},
	"target":       {},
}

// Engine coordinates multi-language static analysis, call-graph resolution, and spatial layout.
type Engine struct {
	analyzers map[string]LanguageAnalyzer
}

// NewEngine creates an Engine with the given language analyzers registered by extension.
func NewEngine(analyzers ...LanguageAnalyzer) *Engine {
	e := &Engine{
		analyzers: make(map[string]LanguageAnalyzer),
	}
	for _, a := range analyzers {
		if a == nil {
			continue
		}
		for _, ext := range a.Extensions() {
			norm := strings.ToLower(ext)
			if !strings.HasPrefix(norm, ".") {
				norm = "." + norm
			}
			e.analyzers[norm] = a
		}
	}
	return e
}

// DefaultEngine creates an Engine with Go and (when CGO is enabled) C, TypeScript, Python, and Rust analyzers.
func DefaultEngine() *Engine {
	analyzers := []LanguageAnalyzer{NewGoAnalyzer()}
	analyzers = append(analyzers, defaultExtraAnalyzers()...)
	return NewEngine(analyzers...)
}

// SupportedExtensions returns a sorted list of file extensions handled by the engine.
func (e *Engine) SupportedExtensions() []string {
	exts := make([]string, 0, len(e.analyzers))
	for ext := range e.analyzers {
		exts = append(exts, ext)
	}
	sort.Strings(exts)
	return exts
}

// AnalyzeRepo analyzes repoRoot using the default multi-language engine at revision 1.
func AnalyzeRepo(repoRoot string) (graph.TopologySnapshot, error) {
	return DefaultEngine().AnalyzeRepo(repoRoot, 1)
}

// AnalyzeRepo scans repoRoot, resolves cross-file call/import edges, and lays out the 3D city.
func (e *Engine) AnalyzeRepo(repoRoot string, revision uint64) (graph.TopologySnapshot, error) {
	return e.AnalyzeRepoAt(repoRoot, revision, time.Now().UTC())
}

// AnalyzeRepoAt is like AnalyzeRepo with an explicit GeneratedAt timestamp for deterministic snapshots.
func (e *Engine) AnalyzeRepoAt(repoRoot string, revision uint64, generatedAt time.Time) (graph.TopologySnapshot, error) {
	if repoRoot == "" {
		repoRoot = "."
	}
	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		return graph.TopologySnapshot{}, fmt.Errorf("resolve repo root: %w", err)
	}
	info, err := os.Stat(absRoot)
	if err != nil {
		return graph.TopologySnapshot{}, fmt.Errorf("stat repo root: %w", err)
	}
	if !info.IsDir() {
		return graph.TopologySnapshot{}, fmt.Errorf("repo root %q is not a directory", absRoot)
	}

	if revision == 0 {
		revision = 1
	}

	goModulePath := readGoModulePath(filepath.Join(absRoot, "go.mod"))

	// Collect all matching source files deterministically.
	var relFiles []string
	err = filepath.WalkDir(absRoot, func(curr string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if curr == absRoot {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if _, skip := skippedDirs[name]; skip {
				return filepath.SkipDir
			}
			if strings.HasPrefix(name, ".") && name != "." {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(name))
		if _, ok := e.analyzers[ext]; !ok {
			return nil
		}
		rel, err := filepath.Rel(absRoot, curr)
		if err != nil {
			return err
		}
		relFiles = append(relFiles, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return graph.TopologySnapshot{}, fmt.Errorf("walk repo %q: %w", absRoot, err)
	}
	sort.Strings(relFiles)

	parsedFiles := make([]*FileSymbols, 0, len(relFiles))
	for _, rel := range relFiles {
		ext := strings.ToLower(filepath.Ext(rel))
		analyzer := e.analyzers[ext]
		fullPath := filepath.Join(absRoot, filepath.FromSlash(rel))
		src, err := os.ReadFile(fullPath)
		if err != nil {
			return graph.TopologySnapshot{}, fmt.Errorf("read %s: %w", rel, err)
		}
		fsym, err := analyzer.ParseFile(rel, src)
		if err != nil {
			return graph.TopologySnapshot{}, fmt.Errorf("parse %s: %w", rel, err)
		}
		if fsym == nil {
			continue
		}
		fsym.Path = rel
		if fsym.LineCount <= 0 {
			fsym.LineCount = countLines(src)
		}
		sort.SliceStable(fsym.Symbols, func(i, j int) bool {
			if fsym.Symbols[i].StartLine != fsym.Symbols[j].StartLine {
				return fsym.Symbols[i].StartLine < fsym.Symbols[j].StartLine
			}
			return fsym.Symbols[i].Name < fsym.Symbols[j].Name
		})
		parsedFiles = append(parsedFiles, fsym)
	}

	snap := buildTopology(absRoot, goModulePath, revision, generatedAt, parsedFiles)
	LayoutTopology(&snap)

	if err := snap.Validate(); err != nil {
		return graph.TopologySnapshot{}, fmt.Errorf("invalid topology snapshot: %w", err)
	}
	return snap, nil
}

type nodeRecord struct {
	node *graph.SymbolNode
	raw  RawSymbol
	file *FileSymbols
}

type resolvedImports struct {
	goAliasToDistrict map[string]string
	goDistricts       []string
	tsFiles           []string
	tsNamedToNode     map[string]string
	cFiles            []string
	pyFiles           []string
	pyAliasToFile     map[string]string
	pyNamedToNode     map[string]string
	pyAliasToOrig     map[string]string
	rsFiles           []string
	rsAliasToFile     map[string]string
	rsNamedToNode     map[string]string
	rsAliasToOrig     map[string]string
}

func buildTopology(
	absRoot string,
	goModulePath string,
	revision uint64,
	generatedAt time.Time,
	files []*FileSymbols,
) graph.TopologySnapshot {
	districtSet := make(map[string]graph.District)
	rootName := filepath.Base(absRoot)
	if rootName == "" || rootName == "." || rootName == string(filepath.Separator) {
		rootName = "root"
	}

	// Register districts from parsed files.
	for _, f := range files {
		dID := districtForFile(f.Path)
		if _, exists := districtSet[dID]; !exists {
			name := path.Base(dID)
			if dID == "." {
				name = rootName
			}
			districtSet[dID] = graph.District{
				ID:   dID,
				Name: name,
				Path: dID,
			}
		}
	}

	districtIDs := make([]string, 0, len(districtSet))
	for id := range districtSet {
		districtIDs = append(districtIDs, id)
	}
	sort.Strings(districtIDs)

	districts := make([]graph.District, 0, len(districtIDs))
	for _, id := range districtIDs {
		districts = append(districts, districtSet[id])
	}

	// Build nodes and lookup tables.
	usedIDs := make(map[string]struct{})
	nodes := make([]graph.SymbolNode, 0, len(files)*4)
	records := make([]nodeRecord, 0, len(files)*4)

	byFile := make(map[string][]string, len(files))
	byDistrict := make(map[string][]string, len(districts))
	byFileAndName := make(map[string]map[string][]string, len(files))
	byDistrictAndName := make(map[string]map[string][]string, len(districts))
	byDistrictAndShort := make(map[string]map[string][]string, len(districts))
	byDistrictAndRecvMethod := make(map[string]map[string]map[string][]string, len(districts))
	byGlobalName := make(map[string][]string)
	byGlobalShort := make(map[string][]string)
	byGlobalRecvMethod := make(map[string]map[string][]string)
	byLangGlobalName := make(map[string]map[string][]string)
	goPkgToDistricts := make(map[string][]string)
	goPkgSeen := make(map[string]map[string]struct{})

	// First create nodes (without holding pointers into growing slice).
	type pendingNode struct {
		node graph.SymbolNode
		raw  RawSymbol
		file *FileSymbols
	}
	pending := make([]pendingNode, 0, len(files)*4)

	for _, f := range files {
		dID := districtForFile(f.Path)
		if f.Lang == "go" && f.Package != "" {
			if goPkgSeen[f.Package] == nil {
				goPkgSeen[f.Package] = make(map[string]struct{})
			}
			if _, ok := goPkgSeen[f.Package][dID]; !ok {
				goPkgSeen[f.Package][dID] = struct{}{}
				goPkgToDistricts[f.Package] = append(goPkgToDistricts[f.Package], dID)
			}
		}

		syms := f.Symbols
		if len(syms) == 0 {
			// Ensure files with no top-level declarations (e.g. barrel files) are still represented.
			loc := f.LineCount
			if loc < 1 {
				loc = 1
			}
			base := path.Base(f.Path)
			syms = []RawSymbol{{
				Name:       base,
				ShortName:  base,
				Signature:  base,
				Kind:       graph.SymbolFile,
				StartLine:  1,
				EndLine:    loc,
				LOC:        loc,
				Complexity: 1,
			}}
		}

		for _, raw := range syms {
			if raw.LOC < 1 {
				raw.LOC = 1
			}
			if raw.Complexity < 1 {
				raw.Complexity = 1
			}
			if raw.ShortName == "" {
				raw.ShortName = raw.Name
			}

			nodeID := allocateNodeID(dID, f, raw, usedIDs)
			node := graph.SymbolNode{
				ID:         nodeID,
				Name:       raw.Name,
				Signature:  raw.Signature,
				Kind:       raw.Kind,
				Lang:       f.Lang,
				File:       f.Path,
				StartLine:  raw.StartLine,
				EndLine:    raw.EndLine,
				DistrictID: dID,
				Metrics: graph.SymbolMetrics{
					LOC:        raw.LOC,
					Complexity: raw.Complexity,
				},
			}
			pending = append(pending, pendingNode{node: node, raw: raw, file: f})
		}
	}

	nodes = make([]graph.SymbolNode, len(pending))
	records = make([]nodeRecord, len(pending))
	nodeIdxByID := make(map[string]int, len(pending))

	for i, p := range pending {
		nodes[i] = p.node
		records[i] = nodeRecord{node: &nodes[i], raw: p.raw, file: p.file}
		nodeIdxByID[p.node.ID] = i

		id := p.node.ID
		fPath := p.file.Path
		dID := p.node.DistrictID

		byFile[fPath] = append(byFile[fPath], id)
		byDistrict[dID] = append(byDistrict[dID], id)

		if byFileAndName[fPath] == nil {
			byFileAndName[fPath] = make(map[string][]string)
		}
		byFileAndName[fPath][p.raw.Name] = append(byFileAndName[fPath][p.raw.Name], id)
		if p.raw.ShortName != p.raw.Name {
			byFileAndName[fPath][p.raw.ShortName] = append(byFileAndName[fPath][p.raw.ShortName], id)
		}

		if byDistrictAndName[dID] == nil {
			byDistrictAndName[dID] = make(map[string][]string)
		}
		byDistrictAndName[dID][p.raw.Name] = append(byDistrictAndName[dID][p.raw.Name], id)

		if byDistrictAndShort[dID] == nil {
			byDistrictAndShort[dID] = make(map[string][]string)
		}
		byDistrictAndShort[dID][p.raw.ShortName] = append(byDistrictAndShort[dID][p.raw.ShortName], id)

		if p.raw.Receiver != "" {
			if byDistrictAndRecvMethod[dID] == nil {
				byDistrictAndRecvMethod[dID] = make(map[string]map[string][]string)
			}
			if byDistrictAndRecvMethod[dID][p.raw.Receiver] == nil {
				byDistrictAndRecvMethod[dID][p.raw.Receiver] = make(map[string][]string)
			}
			byDistrictAndRecvMethod[dID][p.raw.Receiver][p.raw.ShortName] = append(
				byDistrictAndRecvMethod[dID][p.raw.Receiver][p.raw.ShortName], id,
			)

			if byGlobalRecvMethod[p.raw.Receiver] == nil {
				byGlobalRecvMethod[p.raw.Receiver] = make(map[string][]string)
			}
			byGlobalRecvMethod[p.raw.Receiver][p.raw.ShortName] = append(byGlobalRecvMethod[p.raw.Receiver][p.raw.ShortName], id)
		}

		byGlobalName[p.raw.Name] = append(byGlobalName[p.raw.Name], id)
		byGlobalShort[p.raw.ShortName] = append(byGlobalShort[p.raw.ShortName], id)

		if byLangGlobalName[p.file.Lang] == nil {
			byLangGlobalName[p.file.Lang] = make(map[string][]string)
		}
		byLangGlobalName[p.file.Lang][p.raw.Name] = append(byLangGlobalName[p.file.Lang][p.raw.Name], id)
	}

	fileSet := make(map[string]*FileSymbols, len(files))
	for _, f := range files {
		fileSet[f.Path] = f
	}

	// Edge accumulator deduplicated by (source, target, kind).
	type edgeKey struct {
		src  string
		dst  string
		kind graph.EdgeKind
	}
	edgeWeights := make(map[edgeKey]float64)
	addEdge := func(src, dst string, kind graph.EdgeKind) {
		if src == "" || dst == "" || src == dst {
			return
		}
		if _, ok := nodeIdxByID[src]; !ok {
			return
		}
		if _, ok := nodeIdxByID[dst]; !ok {
			return
		}
		edgeWeights[edgeKey{src: src, dst: dst, kind: kind}] += 1.0
	}

	// Helper to resolve Go import path to a district ID inside this repo.
	resolveGoImportDistrict := func(impPath string) string {
		if goModulePath != "" {
			if impPath == goModulePath {
				if _, ok := districtSet["."]; ok {
					return "."
				}
			}
			prefix := goModulePath + "/"
			if strings.HasPrefix(impPath, prefix) {
				rel := strings.TrimPrefix(impPath, prefix)
				if _, ok := districtSet[rel]; ok {
					return rel
				}
			}
		}
		// Fallback: longest matching district path suffix (handles sub-modules like testdata/mini-go).
		best := ""
		for _, dID := range districtIDs {
			if dID == "." {
				continue
			}
			if impPath == dID || strings.HasSuffix(impPath, "/"+dID) {
				if len(dID) > len(best) {
					best = dID
				}
			}
		}
		return best
	}

	// Helper to resolve TS/JS relative import path to file path(s) in repo.
	resolveTSImportFile := func(srcDir, impPath string) string {
		if !strings.HasPrefix(impPath, ".") {
			return ""
		}
		joined := path.Clean(path.Join(srcDir, impPath))
		candidates := []string{
			joined,
			joined + ".ts",
			joined + ".tsx",
			path.Join(joined, "index.ts"),
			path.Join(joined, "index.tsx"),
		}
		for _, c := range candidates {
			if _, ok := fileSet[c]; ok {
				return c
			}
		}
		return ""
	}

	// Helper to resolve C #include path to header and optional .c companion file.
	resolveCIncludeFiles := func(srcDir, impPath string) (header string, impl string) {
		candidates := []string{
			path.Clean(path.Join(srcDir, impPath)),
			path.Clean(impPath),
		}
		for _, c := range candidates {
			if _, ok := fileSet[c]; ok {
				header = c
				break
			}
		}
		if header != "" && strings.HasSuffix(header, ".h") {
			cFile := strings.TrimSuffix(header, ".h") + ".c"
			if _, ok := fileSet[cFile]; ok {
				impl = cFile
			}
		}
		return header, impl
	}

	// Helper to resolve Python module import path to a .py file in this repo.
	resolvePythonImportFile := func(srcDir, impPath string) string {
		if impPath == "" {
			return ""
		}
		var candidates []string
		if strings.HasPrefix(impPath, ".") {
			dots := 0
			for dots < len(impPath) && impPath[dots] == '.' {
				dots++
			}
			base := srcDir
			for i := 1; i < dots; i++ {
				if base == "." || base == "" {
					base = "."
					break
				}
				base = path.Dir(base)
			}
			rest := strings.ReplaceAll(impPath[dots:], ".", "/")
			if rest == "" {
				candidates = append(candidates, path.Clean(path.Join(base, "__init__.py")))
			} else {
				joined := path.Clean(path.Join(base, rest))
				candidates = append(candidates,
					joined+".py",
					path.Join(joined, "__init__.py"),
				)
			}
		} else {
			rel := strings.ReplaceAll(impPath, ".", "/")
			if srcDir != "." && srcDir != "" {
				joined := path.Clean(path.Join(srcDir, rel))
				candidates = append(candidates,
					joined+".py",
					path.Join(joined, "__init__.py"),
				)
			}
			cleanRel := path.Clean(rel)
			candidates = append(candidates,
				cleanRel+".py",
				path.Join(cleanRel, "__init__.py"),
				path.Join("src", cleanRel)+".py",
				path.Join("src", cleanRel, "__init__.py"),
			)
		}
		for _, c := range candidates {
			if _, ok := fileSet[c]; ok {
				return c
			}
		}
		return ""
	}

	// Helper to resolve Rust `mod` or `use` module path to a .rs file in this repo.
	resolveRustImportFile := func(srcDir, impPath string) string {
		if impPath == "" {
			return ""
		}
		raw := strings.TrimSpace(impPath)
		var bases []string
		switch {
		case raw == "crate":
			bases = []string{"src", "."}
			raw = ""
		case strings.HasPrefix(raw, "crate::"):
			raw = strings.TrimPrefix(raw, "crate::")
			bases = []string{"src", ".", srcDir}
		case strings.HasPrefix(raw, "self::"):
			raw = strings.TrimPrefix(raw, "self::")
			bases = []string{srcDir}
		case strings.HasPrefix(raw, "super::"):
			base := srcDir
			for strings.HasPrefix(raw, "super::") {
				raw = strings.TrimPrefix(raw, "super::")
				if base != "." && base != "" {
					base = path.Dir(base)
				}
			}
			bases = []string{base}
		default:
			bases = []string{srcDir, "src", "."}
		}

		rel := strings.ReplaceAll(raw, "::", "/")
		var candidates []string
		for _, base := range bases {
			if rel == "" {
				candidates = append(candidates,
					path.Clean(path.Join(base, "lib.rs")),
					path.Clean(path.Join(base, "main.rs")),
					path.Clean(path.Join(base, "mod.rs")),
				)
				continue
			}
			joined := path.Clean(path.Join(base, rel))
			candidates = append(candidates,
				joined+".rs",
				path.Join(joined, "mod.rs"),
			)
		}
		for _, c := range candidates {
			if _, ok := fileSet[c]; ok {
				return c
			}
		}
		return ""
	}

	// Pre-resolve imports per file for fast call resolution and import edge generation.
	fileImports := make(map[string]resolvedImports, len(files))

	for _, f := range files {
		srcDir := districtForFile(f.Path)
		ri := resolvedImports{
			goAliasToDistrict: make(map[string]string),
			tsNamedToNode:     make(map[string]string),
			pyAliasToFile:     make(map[string]string),
			pyNamedToNode:     make(map[string]string),
			pyAliasToOrig:     make(map[string]string),
			rsAliasToFile:     make(map[string]string),
			rsNamedToNode:     make(map[string]string),
			rsAliasToOrig:     make(map[string]string),
		}
		anchorID := ""
		if ids := byFile[f.Path]; len(ids) > 0 {
			anchorID = ids[0]
		}

		for _, imp := range f.Imports {
			switch f.Lang {
			case "go":
				dID := resolveGoImportDistrict(imp.Path)
				if dID == "" {
					continue
				}
				alias := imp.Alias
				if alias == "" {
					alias = deriveImportAlias(imp.Path)
				}
				if alias != "" && alias != "_" && alias != "." {
					ri.goAliasToDistrict[alias] = dID
				}
				ri.goDistricts = append(ri.goDistricts, dID)
				if anchorID != "" && dID != srcDir {
					if targetIDs := byDistrict[dID]; len(targetIDs) > 0 {
						addEdge(anchorID, targetIDs[0], graph.EdgeImport)
					}
				}
			case "ts", "tsx":
				targetFile := resolveTSImportFile(srcDir, imp.Path)
				if targetFile == "" {
					continue
				}
				ri.tsFiles = append(ri.tsFiles, targetFile)
				if len(imp.Names) > 0 {
					for _, name := range imp.Names {
						if ids := byFileAndName[targetFile][name]; len(ids) > 0 {
							ri.tsNamedToNode[name] = ids[0]
							if anchorID != "" && targetFile != f.Path {
								addEdge(anchorID, ids[0], graph.EdgeImport)
							}
						}
					}
				} else if anchorID != "" && targetFile != f.Path {
					if targetIDs := byFile[targetFile]; len(targetIDs) > 0 {
						addEdge(anchorID, targetIDs[0], graph.EdgeImport)
					}
				}
			case "c":
				hdr, impl := resolveCIncludeFiles(srcDir, imp.Path)
				if hdr != "" {
					ri.cFiles = append(ri.cFiles, hdr)
					if anchorID != "" && hdr != f.Path {
						if targetIDs := byFile[hdr]; len(targetIDs) > 0 {
							addEdge(anchorID, targetIDs[0], graph.EdgeImport)
						}
					}
				}
				if impl != "" {
					ri.cFiles = append(ri.cFiles, impl)
				}
			case "python":
				targetFile := resolvePythonImportFile(srcDir, imp.Path)
				if targetFile != "" {
					ri.pyFiles = appendUniqueString(ri.pyFiles, targetFile)
					if len(imp.Names) == 0 {
						if imp.Alias != "" {
							ri.pyAliasToFile[imp.Alias] = targetFile
						}
						if imp.Path != "" && imp.Path != imp.Alias {
							ri.pyAliasToFile[imp.Path] = targetFile
						}
						if anchorID != "" && targetFile != f.Path {
							if targetIDs := byFile[targetFile]; len(targetIDs) > 0 {
								addEdge(anchorID, targetIDs[0], graph.EdgeImport)
							}
						}
					}
				}
				if len(imp.Names) > 0 {
					linkedAny := false
					for _, name := range imp.Names {
						localName := name
						if al, ok := imp.NameAliases[name]; ok && al != "" {
							localName = al
						}
						if targetFile != "" {
							if ids := byFileAndName[targetFile][name]; len(ids) > 0 {
								ri.pyNamedToNode[localName] = ids[0]
								if localName != name {
									ri.pyAliasToOrig[localName] = name
								}
								linkedAny = true
								if anchorID != "" && targetFile != f.Path {
									addEdge(anchorID, ids[0], graph.EdgeImport)
								}
								continue
							}
						}
						// Handle `from . import router` or `from pkg import router` (submodule import).
						subPath := imp.Path + "." + name
						if strings.HasSuffix(imp.Path, ".") {
							subPath = imp.Path + name
						}
						if subFile := resolvePythonImportFile(srcDir, subPath); subFile != "" {
							ri.pyFiles = appendUniqueString(ri.pyFiles, subFile)
							ri.pyAliasToFile[localName] = subFile
							linkedAny = true
							if anchorID != "" && subFile != f.Path {
								if targetIDs := byFile[subFile]; len(targetIDs) > 0 {
									addEdge(anchorID, targetIDs[0], graph.EdgeImport)
								}
							}
						}
					}
					if !linkedAny && targetFile != "" && anchorID != "" && targetFile != f.Path {
						if targetIDs := byFile[targetFile]; len(targetIDs) > 0 {
							addEdge(anchorID, targetIDs[0], graph.EdgeImport)
						}
					}
				}
			case "rust":
				targetFile := resolveRustImportFile(srcDir, imp.Path)
				if targetFile != "" {
					ri.rsFiles = appendUniqueString(ri.rsFiles, targetFile)
					if len(imp.Names) == 0 {
						if imp.Alias != "" {
							ri.rsAliasToFile[imp.Alias] = targetFile
						}
						if anchorID != "" && targetFile != f.Path {
							if targetIDs := byFile[targetFile]; len(targetIDs) > 0 {
								addEdge(anchorID, targetIDs[0], graph.EdgeImport)
							}
						}
					}
				}
				if len(imp.Names) > 0 {
					linkedAny := false
					for _, name := range imp.Names {
						localName := name
						if al, ok := imp.NameAliases[name]; ok && al != "" {
							localName = al
						}
						if targetFile != "" {
							if ids := byFileAndName[targetFile][name]; len(ids) > 0 {
								ri.rsNamedToNode[localName] = ids[0]
								if localName != name {
									ri.rsAliasToOrig[localName] = name
								}
								linkedAny = true
								if anchorID != "" && targetFile != f.Path {
									addEdge(anchorID, ids[0], graph.EdgeImport)
								}
								continue
							}
						}
						// Handle `use crate::router;` where `router` is a submodule file.
						subPath := name
						if imp.Path != "" {
							subPath = imp.Path + "::" + name
						}
						if subFile := resolveRustImportFile(srcDir, subPath); subFile != "" {
							ri.rsFiles = appendUniqueString(ri.rsFiles, subFile)
							ri.rsAliasToFile[localName] = subFile
							linkedAny = true
							if anchorID != "" && subFile != f.Path {
								if targetIDs := byFile[subFile]; len(targetIDs) > 0 {
									addEdge(anchorID, targetIDs[0], graph.EdgeImport)
								}
							}
						}
					}
					if !linkedAny && targetFile != "" && anchorID != "" && targetFile != f.Path {
						if targetIDs := byFile[targetFile]; len(targetIDs) > 0 {
							addEdge(anchorID, targetIDs[0], graph.EdgeImport)
						}
					}
				}
			}
		}
		fileImports[f.Path] = ri
	}

	// Resolve call edges for each symbol.
	for _, rec := range records {
		srcID := rec.node.ID
		srcFile := rec.file.Path
		srcDir := rec.node.DistrictID
		srcLang := rec.file.Lang
		ri := fileImports[srcFile]

		for _, call := range rec.raw.Calls {
			targetID := resolveCallTarget(
				call, srcID, srcFile, srcDir, srcLang, ri,
				byFileAndName, byDistrictAndName, byDistrictAndShort,
				byDistrictAndRecvMethod, byGlobalRecvMethod, byLangGlobalName,
				byGlobalName, byGlobalShort,
			)
			if targetID != "" && targetID != srcID {
				addEdge(srcID, targetID, graph.EdgeCall)
			}
		}
	}

	// Resolve Go interface implementations (EdgeImplements).
	resolveGoImplements(records, fileImports, addEdge)

	// Resolve explicit trait/interface implementations (Rust `impl Trait for Type`, Python Protocol/ABC subclasses).
	resolveExplicitImplements(files, records, fileImports, byFileAndName, byDistrictAndName, byLangGlobalName, addEdge)

	// Materialize sorted edges and compute FanIn/FanOut.
	edges := make([]graph.CallEdge, 0, len(edgeWeights))
	for k, w := range edgeWeights {
		edges = append(edges, graph.CallEdge{
			ID:       fmt.Sprintf("%s->%s:%s", k.src, k.dst, k.kind),
			SourceID: k.src,
			TargetID: k.dst,
			Kind:     k.kind,
			Weight:   w,
		})
		nodes[nodeIdxByID[k.src]].Metrics.FanOut++
		nodes[nodeIdxByID[k.dst]].Metrics.FanIn++
	}

	sort.Slice(edges, func(i, j int) bool {
		return edges[i].ID < edges[j].ID
	})
	sort.Slice(nodes, func(i, j int) bool {
		return nodes[i].ID < nodes[j].ID
	})

	return graph.TopologySnapshot{
		SchemaVersion: graph.SchemaVersion,
		RepoRoot:      absRoot,
		GeneratedAt:   generatedAt.UTC(),
		Revision:      revision,
		Districts:     districts,
		Nodes:         nodes,
		Edges:         edges,
	}
}

func resolveCallTarget(
	call RawCall,
	srcID, srcFile, srcDir, srcLang string,
	ri resolvedImports,
	byFileAndName map[string]map[string][]string,
	byDistrictAndName map[string]map[string][]string,
	byDistrictAndShort map[string]map[string][]string,
	byDistrictAndRecvMethod map[string]map[string]map[string][]string,
	byGlobalRecvMethod map[string]map[string][]string,
	byLangGlobalName map[string]map[string][]string,
	byGlobalName map[string][]string,
	byGlobalShort map[string][]string,
) string {
	pickFirst := func(ids []string) string {
		for _, id := range ids {
			if id != srcID {
				return id
			}
		}
		return ""
	}

	// Constructor call (e.g. `new Router(4)` in TS).
	if call.IsNew {
		ctorName := call.Name + ".constructor"
		if id := pickFirst(byFileAndName[srcFile][ctorName]); id != "" {
			return id
		}
		for _, tf := range ri.tsFiles {
			if id := pickFirst(byFileAndName[tf][ctorName]); id != "" {
				return id
			}
		}
		if id := pickFirst(byDistrictAndName[srcDir][ctorName]); id != "" {
			return id
		}
		// Fallback to class symbol itself.
		if id := ri.tsNamedToNode[call.Name]; id != "" && id != srcID {
			return id
		}
		if id := pickFirst(byFileAndName[srcFile][call.Name]); id != "" {
			return id
		}
		for _, tf := range ri.tsFiles {
			if id := pickFirst(byFileAndName[tf][call.Name]); id != "" {
				return id
			}
		}
		if id := pickFirst(byDistrictAndName[srcDir][call.Name]); id != "" {
			return id
		}
		return ""
	}

	// Unqualified call: `computeBatch(...)`, `multiply(...)`, `signal_energy(...)`, `normalize(...)`.
	if call.Qualifier == "" {
		// In Python, instantiating a class `Router(...)` invokes `Router.__init__` when defined.
		if srcLang == "python" {
			origName := call.Name
			if orig, ok := ri.pyAliasToOrig[call.Name]; ok && orig != "" {
				origName = orig
			}
			initName := origName + ".__init__"
			if id := pickFirst(byFileAndName[srcFile][initName]); id != "" {
				return id
			}
			for _, pf := range ri.pyFiles {
				if id := pickFirst(byFileAndName[pf][initName]); id != "" {
					return id
				}
			}
			if id := pickFirst(byDistrictAndName[srcDir][initName]); id != "" {
				return id
			}
		}
		if id := pickFirst(byFileAndName[srcFile][call.Name]); id != "" {
			return id
		}
		if id := ri.tsNamedToNode[call.Name]; id != "" && id != srcID {
			return id
		}
		if id := ri.pyNamedToNode[call.Name]; id != "" && id != srcID {
			return id
		}
		if id := ri.rsNamedToNode[call.Name]; id != "" && id != srcID {
			return id
		}
		if id := pickFirst(byDistrictAndName[srcDir][call.Name]); id != "" {
			return id
		}
		for _, tf := range ri.tsFiles {
			if id := pickFirst(byFileAndName[tf][call.Name]); id != "" {
				return id
			}
		}
		for _, pf := range ri.pyFiles {
			if id := pickFirst(byFileAndName[pf][call.Name]); id != "" {
				return id
			}
		}
		for _, rf := range ri.rsFiles {
			if id := pickFirst(byFileAndName[rf][call.Name]); id != "" {
				return id
			}
		}
		for _, cf := range ri.cFiles {
			if id := pickFirst(byFileAndName[cf][call.Name]); id != "" {
				return id
			}
		}
		// In C, non-static functions have external linkage across translation units.
		if srcLang == "c" {
			if id := pickFirst(byLangGlobalName["c"][call.Name]); id != "" {
				return id
			}
		}
		return ""
	}

	// Qualified call with an explicit receiver type hint (e.g. `e.Scale` with hint `calc.Engine` or `router.score` with hint `Router`).
	if call.ReceiverHint != "" {
		recvPkg, recvType := splitReceiverHint(call.ReceiverHint)
		if recvPkg == "" {
			if srcLang == "python" {
				if orig, ok := ri.pyAliasToOrig[recvType]; ok && orig != "" {
					recvType = orig
				}
			} else if srcLang == "rust" {
				if orig, ok := ri.rsAliasToOrig[recvType]; ok && orig != "" {
					recvType = orig
				}
			}
		}
		if recvPkg != "" {
			if targetDist, ok := ri.goAliasToDistrict[recvPkg]; ok {
				if id := pickFirst(byDistrictAndRecvMethod[targetDist][recvType][call.Name]); id != "" {
					return id
				}
			}
			if targetFile, ok := ri.pyAliasToFile[recvPkg]; ok {
				if id := pickFirst(byFileAndName[targetFile][recvType+"."+call.Name]); id != "" {
					return id
				}
			}
			if targetFile, ok := ri.rsAliasToFile[recvPkg]; ok {
				if id := pickFirst(byFileAndName[targetFile][recvType+"."+call.Name]); id != "" {
					return id
				}
			}
		}
		fullName := recvType + "." + call.Name
		if id := pickFirst(byFileAndName[srcFile][fullName]); id != "" {
			return id
		}
		if id := pickFirst(byDistrictAndRecvMethod[srcDir][recvType][call.Name]); id != "" {
			return id
		}
		for _, tf := range ri.tsFiles {
			if id := pickFirst(byFileAndName[tf][fullName]); id != "" {
				return id
			}
		}
		for _, pf := range ri.pyFiles {
			if id := pickFirst(byFileAndName[pf][fullName]); id != "" {
				return id
			}
		}
		for _, rf := range ri.rsFiles {
			if id := pickFirst(byFileAndName[rf][fullName]); id != "" {
				return id
			}
		}
		for _, dID := range ri.goDistricts {
			if id := pickFirst(byDistrictAndRecvMethod[dID][recvType][call.Name]); id != "" {
				return id
			}
		}
		if id := pickFirst(byGlobalRecvMethod[recvType][call.Name]); id != "" {
			return id
		}
	}

	// Package-qualified Go call (e.g. `calc.NewEngine`).
	if targetDist, ok := ri.goAliasToDistrict[call.Qualifier]; ok {
		if id := pickFirst(byDistrictAndName[targetDist][call.Name]); id != "" {
			return id
		}
	}

	// Module-qualified Python call (e.g. `router.normalize(...)` or `router.Router(...)`).
	if targetFile, ok := ri.pyAliasToFile[call.Qualifier]; ok {
		if id := pickFirst(byFileAndName[targetFile][call.Name+".__init__"]); id != "" {
			return id
		}
		if id := pickFirst(byFileAndName[targetFile][call.Name]); id != "" {
			return id
		}
	}

	// Module-qualified Rust call (e.g. `router::normalize(...)`).
	if targetFile, ok := ri.rsAliasToFile[call.Qualifier]; ok {
		if id := pickFirst(byFileAndName[targetFile][call.Name]); id != "" {
			return id
		}
	}

	// Receiver / member method call without type hint (e.g. `e.Scale` or `obj.Method`).
	// Search imported districts / files first, then same district.
	for _, tf := range ri.tsFiles {
		if id := pickFirst(byFileAndName[tf][call.Name]); id != "" {
			return id
		}
	}
	for _, pf := range ri.pyFiles {
		if id := pickFirst(byFileAndName[pf][call.Name]); id != "" {
			return id
		}
	}
	for _, rf := range ri.rsFiles {
		if id := pickFirst(byFileAndName[rf][call.Name]); id != "" {
			return id
		}
	}
	for _, dID := range ri.goDistricts {
		if ids := byDistrictAndShort[dID][call.Name]; len(ids) == 1 {
			if id := pickFirst(ids); id != "" {
				return id
			}
		}
	}
	if ids := byDistrictAndShort[srcDir][call.Name]; len(ids) == 1 {
		if id := pickFirst(ids); id != "" {
			return id
		}
	}

	// Avoid false-positive matches against stdlib calls like `fmt.Println` when qualifier is unknown.
	_ = byGlobalName
	_ = byGlobalShort
	return ""
}

func resolveGoImplements(
	records []nodeRecord,
	fileImports map[string]resolvedImports,
	addEdge func(src, dst string, kind graph.EdgeKind),
) {
	type ifaceInfo struct {
		nodeID     string
		districtID string
		methods    []string
	}
	var ifaces []ifaceInfo

	// Collect method sets per (district, structName).
	type structKey struct {
		district string
		name     string
	}
	structNodeID := make(map[structKey]string)
	structMethods := make(map[structKey]map[string]struct{})
	structDistrictImports := make(map[string]map[string]struct{})

	for _, rec := range records {
		if rec.file.Lang != "go" {
			continue
		}
		dID := rec.node.DistrictID
		if structDistrictImports[dID] == nil {
			structDistrictImports[dID] = make(map[string]struct{})
		}
		for _, impDist := range fileImports[rec.file.Path].goDistricts {
			structDistrictImports[dID][impDist] = struct{}{}
		}

		switch rec.node.Kind {
		case graph.SymbolInterface:
			if len(rec.raw.Methods) > 0 {
				ifaces = append(ifaces, ifaceInfo{
					nodeID:     rec.node.ID,
					districtID: dID,
					methods:    rec.raw.Methods,
				})
			}
		case graph.SymbolStruct:
			structNodeID[structKey{district: dID, name: rec.raw.Name}] = rec.node.ID
		case graph.SymbolMethod:
			if rec.raw.Receiver != "" {
				k := structKey{district: dID, name: rec.raw.Receiver}
				if structMethods[k] == nil {
					structMethods[k] = make(map[string]struct{})
				}
				structMethods[k][rec.raw.ShortName] = struct{}{}
			}
		}
	}

	if len(ifaces) == 0 {
		return
	}

	// Deterministic order over structs.
	keys := make([]structKey, 0, len(structNodeID))
	for k := range structNodeID {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].district != keys[j].district {
			return keys[i].district < keys[j].district
		}
		return keys[i].name < keys[j].name
	})

	for _, sk := range keys {
		mset := structMethods[sk]
		if len(mset) == 0 {
			continue
		}
		sID := structNodeID[sk]
		for _, iface := range ifaces {
			if sk.district != iface.districtID {
				if _, imported := structDistrictImports[sk.district][iface.districtID]; !imported {
					continue
				}
			}
			implements := true
			for _, req := range iface.methods {
				if _, ok := mset[req]; !ok {
					implements = false
					break
				}
			}
			if implements {
				addEdge(sID, iface.nodeID, graph.EdgeImplements)
			}
		}
	}
}

func resolveExplicitImplements(
	files []*FileSymbols,
	records []nodeRecord,
	fileImports map[string]resolvedImports,
	byFileAndName map[string]map[string][]string,
	byDistrictAndName map[string]map[string][]string,
	byLangGlobalName map[string]map[string][]string,
	addEdge func(src, dst string, kind graph.EdgeKind),
) {
	nodeKindByID := make(map[string]graph.SymbolKind, len(records))
	for _, rec := range records {
		nodeKindByID[rec.node.ID] = rec.node.Kind
	}

	pickKind := func(ids []string, want graph.SymbolKind) string {
		for _, id := range ids {
			if nodeKindByID[id] == want {
				return id
			}
		}
		return ""
	}

	findSymbol := func(f *FileSymbols, name string, want graph.SymbolKind) string {
		srcDir := districtForFile(f.Path)
		ri := fileImports[f.Path]
		if id := pickKind(byFileAndName[f.Path][name], want); id != "" {
			return id
		}
		if f.Lang == "rust" {
			if id := ri.rsNamedToNode[name]; id != "" && nodeKindByID[id] == want {
				return id
			}
			for _, rf := range ri.rsFiles {
				if id := pickKind(byFileAndName[rf][name], want); id != "" {
					return id
				}
			}
		}
		if f.Lang == "python" {
			if id := ri.pyNamedToNode[name]; id != "" && nodeKindByID[id] == want {
				return id
			}
			for _, pf := range ri.pyFiles {
				if id := pickKind(byFileAndName[pf][name], want); id != "" {
					return id
				}
			}
		}
		if id := pickKind(byDistrictAndName[srcDir][name], want); id != "" {
			return id
		}
		if ids := byLangGlobalName[f.Lang][name]; len(ids) == 1 && nodeKindByID[ids[0]] == want {
			return ids[0]
		}
		return ""
	}

	for _, f := range files {
		for _, imp := range f.Implements {
			if imp.StructName == "" || imp.TraitName == "" {
				continue
			}
			structID := findSymbol(f, imp.StructName, graph.SymbolStruct)
			if structID == "" {
				continue
			}
			traitID := findSymbol(f, imp.TraitName, graph.SymbolInterface)
			if traitID != "" && structID != traitID {
				addEdge(structID, traitID, graph.EdgeImplements)
			}
		}
	}
}

func appendUniqueString(slice []string, val string) []string {
	for _, s := range slice {
		if s == val {
			return slice
		}
	}
	return append(slice, val)
}

func allocateNodeID(districtID string, f *FileSymbols, raw RawSymbol, used map[string]struct{}) string {
	prefix := districtID
	if prefix == "." {
		if f.Package != "" {
			prefix = f.Package
		} else {
			prefix = strings.TrimSuffix(path.Base(f.Path), path.Ext(f.Path))
		}
	}

	baseID := prefix + "." + raw.Name
	if _, exists := used[baseID]; !exists {
		used[baseID] = struct{}{}
		return baseID
	}

	fileStem := strings.TrimSuffix(path.Base(f.Path), path.Ext(f.Path))
	fileScoped := prefix + "/" + fileStem + "." + raw.Name
	if _, exists := used[fileScoped]; !exists {
		used[fileScoped] = struct{}{}
		return fileScoped
	}

	lineScoped := fmt.Sprintf("%s#L%d", fileScoped, raw.StartLine)
	if _, exists := used[lineScoped]; !exists {
		used[lineScoped] = struct{}{}
		return lineScoped
	}

	for n := 2; ; n++ {
		cand := fmt.Sprintf("%s#%d", lineScoped, n)
		if _, exists := used[cand]; !exists {
			used[cand] = struct{}{}
			return cand
		}
	}
}

func districtForFile(relSlashPath string) string {
	dir := path.Dir(relSlashPath)
	if dir == "" || dir == "/" {
		return "."
	}
	return dir
}

func deriveImportAlias(impPath string) string {
	parts := strings.Split(strings.Trim(impPath, "/"), "/")
	if len(parts) == 0 {
		return ""
	}
	last := parts[len(parts)-1]
	// Handle Go major-version suffixes like /v2, /v3.
	if len(parts) >= 2 && len(last) >= 2 && last[0] == 'v' && isAllDigits(last[1:]) {
		return parts[len(parts)-2]
	}
	return last
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func splitReceiverHint(hint string) (pkg, typ string) {
	if idx := strings.LastIndex(hint, "."); idx >= 0 {
		return hint[:idx], hint[idx+1:]
	}
	return "", hint
}

func readGoModulePath(goModPath string) string {
	f, err := os.Open(goModPath)
	if err != nil {
		return ""
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "module ") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				return strings.Trim(fields[1], `"`)
			}
		}
	}
	return ""
}

func countLines(src []byte) int {
	if len(src) == 0 {
		return 1
	}
	lines := 1
	for i, b := range src {
		if b == '\n' && i < len(src)-1 {
			lines++
		}
	}
	return lines
}
