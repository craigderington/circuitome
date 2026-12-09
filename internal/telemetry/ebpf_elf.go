package telemetry

import (
	"debug/elf"
	"debug/gosym"
	"errors"
	"fmt"
	"math"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/circuitome/circuitome/pkg/graph"
)

const (
	// DefaultEBPFHz is the default polling and RuntimePulseBatch emission rate for EBPFCollector.
	DefaultEBPFHz = 20
	// DefaultEBPFMaxProbes caps attached uprobes to keep startup fast and kernel limits safe.
	DefaultEBPFMaxProbes = 128
)

var (
	// ErrEBPFUnsupported is returned by EBPFCollector.Start on non-Linux platforms
	// where kernel uprobe instrumentation is unavailable.
	ErrEBPFUnsupported = errors.New("ebpf collector requires Linux uprobe support")

	// ErrEBPFPermission is returned by EBPFCollector.Start when the process lacks
	// kernel capabilities (CAP_BPF + CAP_PERFMON) required to load eBPF maps/programs
	// or attach uprobes.
	ErrEBPFPermission = errors.New("ebpf collector lacks required kernel capabilities (CAP_BPF + CAP_PERFMON)")
)

// EBPFOptions configures Linux eBPF uprobe telemetry collection.
type EBPFOptions struct {
	// BinaryPath is the path to the target ELF executable (Go, C, or Rust binary).
	BinaryPath string
	// PID optionally filters uprobe events to a single process ID (0 = all processes running BinaryPath).
	PID int
	// Hz controls the polling and emission frequency in ticks per second (default 20 Hz).
	Hz int
	// MaxProbes caps the number of attached uprobes, prioritizing high-FanIn/high-Complexity
	// functions from TopologySnapshot (default 128).
	MaxProbes int
}

func (o EBPFOptions) normalized() EBPFOptions {
	if o.Hz <= 0 {
		o.Hz = DefaultEBPFHz
	}
	if o.MaxProbes <= 0 {
		o.MaxProbes = DefaultEBPFMaxProbes
	}
	return o
}

// ResolvedProbe links an AST SymbolNode ID to a concrete ELF function symbol and
// uprobe attachment address inside a target executable.
type ResolvedProbe struct {
	NodeID    string
	ELFSymbol string
	Address   uint64
	Size      uint64
}

type probeCandidate struct {
	probe   ResolvedProbe
	quality int
}

// ResolveELFSymbols inspects the ELF symbol tables (.symtab with .dynsym fallback)
// of binaryPath, maps function symbols onto SymbolNodes in topo (supporting Go, C,
// and Rust binaries), deduplicates by NodeID, and truncates deterministically to
// maxProbes prioritizing nodes with the highest FanIn + FanOut + Complexity.
func ResolveELFSymbols(binaryPath string, topo graph.TopologySnapshot, maxProbes int) ([]ResolvedProbe, error) {
	if strings.TrimSpace(binaryPath) == "" {
		return nil, errors.New("ebpf: target binary path must not be empty")
	}
	if maxProbes <= 0 {
		maxProbes = DefaultEBPFMaxProbes
	}

	f, err := elf.Open(binaryPath)
	if err != nil {
		return nil, fmt.Errorf("ebpf: open ELF binary %q: %w", binaryPath, err)
	}
	defer f.Close()

	if len(topo.Nodes) == 0 {
		return []ResolvedProbe{}, nil
	}

	syms, err := loadELFFunctionSymbols(f)
	if err != nil {
		return nil, fmt.Errorf("ebpf: read ELF symbols from %q: %w", binaryPath, err)
	}
	if len(syms) == 0 {
		return []ResolvedProbe{}, nil
	}

	execProgs := executableLoadSegments(f)
	resolved := resolveSymbolsAgainstTopology(syms, execProgs, topo, maxProbes)
	return resolved, nil
}

func loadELFFunctionSymbols(f *elf.File) ([]elf.Symbol, error) {
	var all []elf.Symbol

	symtab, symErr := f.Symbols()
	if symErr != nil && !errors.Is(symErr, elf.ErrNoSymbols) {
		return nil, symErr
	}
	all = append(all, symtab...)

	dynsym, dynErr := f.DynamicSymbols()
	if dynErr != nil && !errors.Is(dynErr, elf.ErrNoSymbols) {
		return nil, dynErr
	}
	all = append(all, dynsym...)

	out := make([]elf.Symbol, 0, len(all))
	for _, s := range all {
		if elf.ST_TYPE(s.Info) != elf.STT_FUNC {
			continue
		}
		if s.Value == 0 || s.Section == elf.SHN_UNDEF || s.Name == "" {
			continue
		}
		out = append(out, s)
	}

	// Fallback for stripped Go binaries (e.g. `go build -ldflags="-s -w"` or
	// Go 1.22+ `go test` binaries whose .symtab is stripped): decode Go function
	// names and entry PCs from the embedded .gopclntab section via debug/gosym.
	if len(symtab) == 0 {
		out = append(out, loadGoPclntabSymbols(f)...)
	}

	return out, nil
}

func loadGoPclntabSymbols(f *elf.File) []elf.Symbol {
	pclnSect := f.Section(".gopclntab")
	if pclnSect == nil {
		return nil
	}
	pclnData, err := pclnSect.Data()
	if err != nil || len(pclnData) == 0 {
		return nil
	}

	var textStart uint64
	if textSect := f.Section(".text"); textSect != nil {
		textStart = textSect.Addr
	}

	lineTable := gosym.NewLineTable(pclnData, textStart)
	tab, err := gosym.NewTable(nil, lineTable)
	if err != nil || tab == nil {
		return nil
	}

	out := make([]elf.Symbol, 0, len(tab.Funcs))
	for _, fn := range tab.Funcs {
		if fn.Name == "" || fn.Entry == 0 {
			continue
		}
		var size uint64
		if fn.End > fn.Entry {
			size = fn.End - fn.Entry
		}
		out = append(out, elf.Symbol{
			Name:    fn.Name,
			Info:    elf.ST_INFO(elf.STB_GLOBAL, elf.STT_FUNC),
			Section: 1,
			Value:   fn.Entry,
			Size:    size,
		})
	}
	return out
}

type loadSegment struct {
	vaddr uint64
	memsz uint64
	off   uint64
}

func executableLoadSegments(f *elf.File) []loadSegment {
	segs := make([]loadSegment, 0, len(f.Progs))
	for _, prog := range f.Progs {
		if prog.Type != elf.PT_LOAD || (prog.Flags&elf.PF_X) == 0 {
			continue
		}
		segs = append(segs, loadSegment{
			vaddr: prog.Vaddr,
			memsz: prog.Memsz,
			off:   prog.Off,
		})
	}
	return segs
}

func symbolFileOffset(vaddr uint64, segs []loadSegment) uint64 {
	for _, seg := range segs {
		if seg.vaddr <= vaddr && vaddr < seg.vaddr+seg.memsz {
			return vaddr - seg.vaddr + seg.off
		}
	}
	return vaddr
}

func resolveSymbolsAgainstTopology(
	syms []elf.Symbol,
	execSegs []loadSegment,
	topo graph.TopologySnapshot,
	maxProbes int,
) []ResolvedProbe {
	callableNodes := make([]graph.SymbolNode, 0, len(topo.Nodes))
	nodeByID := make(map[string]graph.SymbolNode, len(topo.Nodes))
	for _, n := range topo.Nodes {
		if n.Kind != "" && n.Kind != graph.SymbolFunc && n.Kind != graph.SymbolMethod {
			continue
		}
		callableNodes = append(callableNodes, n)
		nodeByID[n.ID] = n
	}
	if len(callableNodes) == 0 {
		return []ResolvedProbe{}
	}

	nodes := sortedNodeCopy(callableNodes)

	// Build a fast lookup index of candidate symbol base names so binaries with
	// tens of thousands of runtime/stdlib symbols skip non-matching names in O(1).
	knownNames := make(map[string]struct{}, len(nodes)*2)
	for _, n := range nodes {
		if n.Name != "" {
			knownNames[n.Name] = struct{}{}
			knownNames[baseSymbolName(n.Name)] = struct{}{}
		}
		if n.ID != "" {
			knownNames[baseSymbolName(n.ID)] = struct{}{}
			if idx := strings.LastIndex(n.ID, "::"); idx >= 0 && idx+2 < len(n.ID) {
				knownNames[n.ID[idx+2:]] = struct{}{}
			}
		}
	}

	bestByNode := make(map[string]probeCandidate)
	for _, s := range syms {
		if isIgnoredELFSymbol(s.Name) {
			continue
		}
		nodeID, quality := matchELFSymbolToNode(s.Name, nodes, knownNames)
		if nodeID == "" {
			continue
		}

		cand := probeCandidate{
			probe: ResolvedProbe{
				NodeID:    nodeID,
				ELFSymbol: s.Name,
				Address:   symbolFileOffset(s.Value, execSegs),
				Size:      s.Size,
			},
			quality: quality,
		}

		if existing, ok := bestByNode[nodeID]; !ok || isBetterProbeCandidate(cand, existing) {
			bestByNode[nodeID] = cand
		}
	}

	if len(bestByNode) == 0 {
		return []ResolvedProbe{}
	}

	probes := make([]ResolvedProbe, 0, len(bestByNode))
	for _, cand := range bestByNode {
		probes = append(probes, cand.probe)
	}

	// Prioritize high FanIn + FanOut + Complexity functions when truncating to maxProbes.
	sort.Slice(probes, func(i, j int) bool {
		pi := probePriority(nodeByID[probes[i].NodeID])
		pj := probePriority(nodeByID[probes[j].NodeID])
		if pi != pj {
			return pi > pj
		}
		return probes[i].NodeID < probes[j].NodeID
	})

	if len(probes) > maxProbes {
		probes = probes[:maxProbes]
	}

	// Keep final output in deterministic NodeID-sorted order.
	sort.Slice(probes, func(i, j int) bool {
		return probes[i].NodeID < probes[j].NodeID
	})
	return probes
}

func probePriority(n graph.SymbolNode) int {
	return n.Metrics.FanIn + n.Metrics.FanOut + n.Metrics.Complexity
}

func isIgnoredELFSymbol(name string) bool {
	if name == "" {
		return true
	}
	if strings.HasPrefix(name, "type:") || strings.HasPrefix(name, "go:") {
		return true
	}
	if strings.HasSuffix(name, "-fm") || strings.HasSuffix(name, ".abi0") || strings.HasSuffix(name, ".abiinternal") {
		return true
	}
	return false
}

func isGoClosureSymbol(name string) bool {
	idx := strings.LastIndex(name, ".func")
	if idx <= 0 {
		return false
	}
	return isDigitsAndDots(name[idx+5:])
}

func isBetterProbeCandidate(a, b probeCandidate) bool {
	if a.quality != b.quality {
		return a.quality > b.quality
	}
	if a.probe.ELFSymbol != b.probe.ELFSymbol {
		return a.probe.ELFSymbol < b.probe.ELFSymbol
	}
	return a.probe.Address < b.probe.Address
}

func matchELFSymbolToNode(symName string, nodes []graph.SymbolNode, knownNames map[string]struct{}) (string, int) {
	// 1. Rust mangled symbols (legacy _ZN...E or v0 _R...).
	if segs, ok := demangleRustSymbol(symName); ok && len(segs) > 0 {
		funcName := segs[len(segs)-1]
		if _, exists := knownNames[funcName]; exists {
			if nodeID, score := matchRustSymbol(segs, nodes); nodeID != "" {
				return nodeID, 10 + score
			}
		}
	}

	// 2. Plain C function symbols (no package/module punctuation).
	if !strings.ContainsAny(symName, "./:") {
		if _, exists := knownNames[symName]; exists {
			if nodeID := matchCSymbol(symName, nodes); nodeID != "" {
				return nodeID, 12
			}
		}
		return "", 0
	}

	// 3. Go symbols (reusing matchGoPprofSymbol from gorunner.go).
	parsed := parseGoPprofSymbol(symName)
	if parsed.funcName != "" {
		if _, exists := knownNames[parsed.funcName]; exists {
			if nodeID := matchGoPprofSymbol(symName, nodes); nodeID != "" {
				if isGoClosureSymbol(symName) {
					return nodeID, 2
				}
				return nodeID, 10
			}
		}
	}

	return "", 0
}

func matchCSymbol(symName string, nodes []graph.SymbolNode) string {
	// Prefer explicit C/C++ function nodes first.
	for _, n := range nodes {
		if n.Kind == graph.SymbolFunc && n.Name == symName {
			lang := strings.ToLower(n.Lang)
			if lang == "c" || lang == "cpp" || lang == "c++" {
				return n.ID
			}
		}
	}
	// Fallback to any SymbolFunc with exact name match when language is unspecified.
	for _, n := range nodes {
		if n.Kind == graph.SymbolFunc && n.Name == symName && n.Lang == "" {
			return n.ID
		}
	}
	return ""
}

func matchRustSymbol(segs []string, nodes []graph.SymbolNode) (string, int) {
	if len(segs) == 0 {
		return "", 0
	}

	funcName := segs[len(segs)-1]
	typeName := ""
	if len(segs) >= 2 {
		typeName = normalizeRustTypeSegment(segs[len(segs)-2])
	}

	joinedColon := strings.Join(segs, "::")
	joinedDot := strings.Join(segs, ".")

	// Collect module/crate hint segments prior to the function name.
	modHints := make(map[string]bool, len(segs))
	for i := 0; i < len(segs)-1; i++ {
		h := strings.ToLower(normalizeRustTypeSegment(segs[i]))
		if h != "" {
			modHints[h] = true
		}
	}

	bestID := ""
	bestScore := 0

	for _, n := range nodes {
		lang := strings.ToLower(n.Lang)
		if lang != "" && lang != "rust" && lang != "rs" {
			continue
		}
		if n.Kind != "" && n.Kind != graph.SymbolFunc && n.Kind != graph.SymbolMethod {
			continue
		}

		score := 0
		if n.ID == joinedColon || n.ID == joinedDot ||
			strings.HasSuffix(n.ID, "::"+joinedColon) ||
			strings.HasSuffix(n.ID, "."+joinedDot) ||
			strings.HasSuffix(n.ID, "/"+joinedDot) {
			score = 6
		} else if typeName != "" {
			qualDot := typeName + "." + funcName
			qualColon := typeName + "::" + funcName
			if n.Name == qualDot || n.Name == qualColon ||
				strings.HasSuffix(n.ID, "."+qualDot) ||
				strings.HasSuffix(n.ID, "::"+qualColon) ||
				strings.HasSuffix(n.ID, "/"+qualDot) {
				score = 4
				if rustNodeMatchesModuleHint(n, modHints) {
					score = 5
				}
			}
		}

		if score == 0 {
			if n.Name == funcName || strings.HasSuffix(n.ID, "::"+funcName) || strings.HasSuffix(n.ID, "."+funcName) {
				if rustNodeMatchesModuleHint(n, modHints) {
					score = 3
				} else if typeName == "" || lang == "rust" || lang == "rs" {
					score = 2
				}
			}
		}

		if score > bestScore {
			bestScore = score
			bestID = n.ID
		}
	}

	return bestID, bestScore
}

func rustNodeMatchesModuleHint(n graph.SymbolNode, modHints map[string]bool) bool {
	if len(modHints) == 0 {
		return false
	}
	if n.DistrictID != "" {
		dist := strings.ToLower(normalizePath(n.DistrictID))
		for _, part := range strings.Split(dist, "/") {
			if modHints[part] {
				return true
			}
		}
	}
	if n.File != "" {
		norm := strings.ToLower(normalizePath(n.File))
		base := strings.TrimSuffix(path.Base(norm), path.Ext(norm))
		if modHints[base] {
			return true
		}
		dir := path.Dir(norm)
		for _, part := range strings.Split(dir, "/") {
			if modHints[part] {
				return true
			}
		}
	}
	return false
}

func normalizeRustTypeSegment(seg string) string {
	seg = strings.TrimSpace(seg)
	seg = strings.TrimPrefix(seg, "_")
	// Handle trait impl segments such as "<router::Router as router::Scorer>".
	if strings.HasPrefix(seg, "<") && strings.HasSuffix(seg, ">") {
		inner := strings.TrimSpace(seg[1 : len(seg)-1])
		if asIdx := strings.Index(inner, " as "); asIdx > 0 {
			inner = strings.TrimSpace(inner[:asIdx])
		}
		if idx := strings.LastIndex(inner, "::"); idx >= 0 && idx+2 < len(inner) {
			inner = inner[idx+2:]
		}
		seg = inner
	}
	// Strip generic parameters like "Router<T>".
	if lt := strings.IndexByte(seg, '<'); lt > 0 {
		seg = seg[:lt]
	}
	return strings.TrimSpace(seg)
}

// demangleRustSymbol decodes Rust legacy (_ZN...E) and basic v0 (_R...) mangled
// symbol names into path segments (e.g. ["router", "Router", "score"]).
func demangleRustSymbol(sym string) ([]string, bool) {
	if strings.HasPrefix(sym, "_ZN") || strings.HasPrefix(sym, "__ZN") || strings.HasPrefix(sym, "ZN") {
		return demangleRustLegacy(sym)
	}
	if strings.HasPrefix(sym, "_R") || strings.HasPrefix(sym, "__R") {
		return demangleRustV0(sym)
	}
	return nil, false
}

func demangleRustLegacy(sym string) ([]string, bool) {
	s := sym
	switch {
	case strings.HasPrefix(s, "__ZN"):
		s = s[4:]
	case strings.HasPrefix(s, "_ZN"):
		s = s[3:]
	case strings.HasPrefix(s, "ZN"):
		s = s[2:]
	default:
		return nil, false
	}

	var segs []string
	i := 0
	for i < len(s) {
		if s[i] == 'E' {
			break
		}
		startDigits := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == startDigits {
			return nil, false
		}
		n, err := strconv.Atoi(s[startDigits:i])
		if err != nil || n <= 0 || i+n > len(s) {
			return nil, false
		}
		rawSeg := s[i : i+n]
		i += n
		segs = append(segs, unescapeRustLegacySegment(rawSeg))
	}

	if len(segs) == 0 {
		return nil, false
	}
	if isRustHashSegment(segs[len(segs)-1]) {
		segs = segs[:len(segs)-1]
	}
	if len(segs) == 0 {
		return nil, false
	}
	return segs, true
}

func isRustHashSegment(seg string) bool {
	if len(seg) != 17 || seg[0] != 'h' {
		return false
	}
	for i := 1; i < len(seg); i++ {
		c := seg[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

var rustLegacyEscapes = strings.NewReplacer(
	"$LT$", "<",
	"$GT$", ">",
	"$LP$", "(",
	"$RP$", ")",
	"$C$", ",",
	"$SP$", " ",
	"$RF$", "&",
	"$BP$", "*",
	"$u20$", " ",
	"$u27$", "'",
	"$u3b$", ";",
	"$u5b$", "[",
	"$u5d$", "]",
	"$u7b$", "{",
	"$u7d$", "}",
	"$u7e$", "~",
	"..", "::",
)

func unescapeRustLegacySegment(seg string) string {
	return rustLegacyEscapes.Replace(seg)
}

// demangleRustV0 extracts readable identifier segments from Rust v0 mangled
// symbols (RFC 2603, prefix `_R`), sufficient for mapping symbols onto AST nodes.
func demangleRustV0(sym string) ([]string, bool) {
	s := sym
	switch {
	case strings.HasPrefix(s, "__R"):
		s = s[3:]
	case strings.HasPrefix(s, "_R"):
		s = s[2:]
	default:
		return nil, false
	}
	if s == "" {
		return nil, false
	}

	var segs []string
	for i := 0; i < len(s); {
		// Skip Rust v0 disambiguator `s<base62>_` before an identifier.
		if s[i] == 's' && i+1 < len(s) {
			j := i + 1
			for j < len(s) && isBase62(s[j]) {
				j++
			}
			if j < len(s) && s[j] == '_' {
				i = j + 1
				continue
			}
		}

		// Skip backreferences `B<base62>_`.
		if s[i] == 'B' && i+1 < len(s) {
			j := i + 1
			for j < len(s) && isBase62(s[j]) {
				j++
			}
			if j < len(s) && s[j] == '_' {
				i = j + 1
				continue
			}
		}

		if s[i] >= '1' && s[i] <= '9' {
			startDigits := i
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				i++
			}
			n, err := strconv.Atoi(s[startDigits:i])
			if err == nil && n > 0 {
				if i < len(s) && s[i] == '_' {
					i++
				}
				if i+n <= len(s) {
					cand := s[i : i+n]
					if isRustIdent(cand) {
						segs = append(segs, cand)
						i += n
						continue
					}
				}
			}
			continue
		}
		i++
	}

	if len(segs) == 0 {
		return nil, false
	}
	return segs, true
}

func isBase62(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isRustIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 0 {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_') {
				return false
			}
		} else {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
				return false
			}
		}
	}
	return true
}

// BuildDeltaPulseBatch converts per-probe counter snapshots (prev -> curr) over
// dtSec seconds into a RuntimePulseBatch with CallsPerSec, smooth log-normalized
// CpuHeat in [0.15, 1.0], and derived adjacent EdgePulses. When no counters
// increased, it returns an empty batch (0 nodes, 0 edges).
func BuildDeltaPulseBatch(
	probes []ResolvedProbe,
	prev, curr []uint64,
	dtSec float64,
	topo graph.TopologySnapshot,
	nowMs int64,
) graph.RuntimePulseBatch {
	batch := graph.RuntimePulseBatch{
		TimestampMs: nowMs,
		NodeHeat:    make(map[string]graph.NodeTelemetry),
		EdgePulses:  make([]graph.EdgePulse, 0),
	}

	if len(probes) == 0 || len(curr) == 0 {
		return batch
	}
	if dtSec <= 0 || math.IsNaN(dtSec) || math.IsInf(dtSec, 0) {
		dtSec = 1.0 / float64(DefaultEBPFHz)
	}

	const maxCallsScale = 10000.0
	logScale := math.Log1p(maxCallsScale)

	for i, p := range probes {
		if i >= len(curr) {
			break
		}
		var prevVal uint64
		if i < len(prev) {
			prevVal = prev[i]
		}
		if curr[i] <= prevVal {
			continue
		}

		delta := curr[i] - prevVal
		callsPerSec := float64(delta) / dtSec
		norm := clamp01(math.Log1p(callsPerSec) / logScale)
		heat := clamp01(0.15 + 0.85*norm)

		cur := batch.NodeHeat[p.NodeID]
		cur.CallsPerSec += callsPerSec
		if heat > cur.CpuHeat {
			cur.CpuHeat = heat
		}
		batch.NodeHeat[p.NodeID] = cur
	}

	if len(batch.NodeHeat) == 0 {
		return batch
	}

	batch.EdgePulses = deriveAdjacentEdgePulses(batch.NodeHeat, topo.Edges)
	return batch
}
