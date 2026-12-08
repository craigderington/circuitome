package telemetry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cartograph/cartograph/pkg/graph"
)

var (
	goTestResultRe = regexp.MustCompile(`^---\s+(PASS|FAIL):\s+(\S+)\s+\(([0-9.]+)s\)`)
	typeParamRe    = regexp.MustCompile(`\[[^\]]*\]`)
)

// GoRunner executes a Go test suite or Go binary, captures CPU pprof and test
// status output, and maps observed symbols onto TopologySnapshot nodes/edges.
type GoRunner struct {
	repoRoot string
	command  []string
	topo     TopologySource
}

// NewGoRunner creates a collector that executes command inside repoRoot.
func NewGoRunner(repoRoot string, command []string, topo TopologySource) *GoRunner {
	cmdCopy := make([]string, len(command))
	copy(cmdCopy, command)
	return &GoRunner{
		repoRoot: repoRoot,
		command:  cmdCopy,
		topo:     topo,
	}
}

// Name returns the canonical collector mode label.
func (g *GoRunner) Name() string {
	return "GO-TRACE"
}

// Start runs the configured Go command, collects pprof/test telemetry, and
// emits one or more RuntimePulseBatch frames via emit.
func (g *GoRunner) Start(ctx context.Context, emit func(graph.RuntimePulseBatch)) error {
	if len(g.command) == 0 {
		return errors.New("go runner requires a non-empty command")
	}

	tmpDir, err := os.MkdirTemp("", "cartograph-gorunner-*")
	if err != nil {
		return fmt.Errorf("create temp profile dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	args, cpuProfilePath, injected := prepareGoCommand(g.command, tmpDir)

	out, runErr := g.execCapture(ctx, args)

	// `go test -cpuprofile` rejects multi-package patterns (e.g. `./...`).
	// When we auto-injected -cpuprofile and hit that error, fall back cleanly
	// to profiling each test package individually and emitting per-package batches.
	if runErr != nil && injected && strings.Contains(out, "cannot use -cpuprofile flag with multiple packages") {
		return g.runMultiPackageGoTest(ctx, tmpDir, emit)
	}

	var topo graph.TopologySnapshot
	if g.topo != nil {
		topo = g.topo()
	}

	nowMs := time.Now().UnixMilli()
	batch := graph.RuntimePulseBatch{
		TimestampMs: nowMs,
		NodeHeat:    make(map[string]graph.NodeTelemetry),
		EdgePulses:  make([]graph.EdgePulse, 0),
	}

	if cpuProfilePath != "" {
		if info, statErr := os.Stat(cpuProfilePath); statErr == nil && info.Size() > 0 {
			if pprofOut, pprofErr := g.readPprofTop(ctx, cpuProfilePath); pprofErr == nil {
				pprofBatch := ParsePprofTop(pprofOut, topo, nowMs)
				mergePulseBatch(&batch, pprofBatch)
			}
		}
	}

	testBatch := parseGoTestOutput(out, topo, nowMs)
	mergePulseBatch(&batch, testBatch)

	if emit != nil && (len(batch.NodeHeat) > 0 || len(batch.EdgePulses) > 0) {
		emit(batch)
	}

	if runErr != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("go runner command failed: %w", runErr)
	}
	return nil
}

func (g *GoRunner) runMultiPackageGoTest(ctx context.Context, tmpDir string, emit func(graph.RuntimePulseBatch)) error {
	baseFlags, pkgArgs := splitGoTestFlagsAndPkgs(g.command[2:])
	if len(pkgArgs) == 0 {
		pkgArgs = []string{"./..."}
	}

	listArgs := append([]string{"list", "-f", `{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}`}, pkgArgs...)
	listOut, err := g.execCapture(ctx, append([]string{g.command[0]}, listArgs...))
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("list test packages: %w", err)
	}

	var pkgs []string
	for _, line := range strings.Split(listOut, "\n") {
		pkg := strings.TrimSpace(line)
		if pkg != "" {
			pkgs = append(pkgs, pkg)
		}
	}

	var firstErr error
	for i, pkg := range pkgs {
		if ctx.Err() != nil {
			return nil
		}
		profPath := filepath.Join(tmpDir, fmt.Sprintf("cpu-%d.pprof", i))
		binPath := filepath.Join(tmpDir, fmt.Sprintf("pkg-%d.test", i))

		cmdArgs := make([]string, 0, len(baseFlags)+6)
		cmdArgs = append(cmdArgs, g.command[0], "test")
		cmdArgs = append(cmdArgs, "-cpuprofile="+profPath)
		if !hasFlag(baseFlags, "-o") {
			cmdArgs = append(cmdArgs, "-o="+binPath)
		}
		cmdArgs = append(cmdArgs, baseFlags...)
		cmdArgs = append(cmdArgs, pkg)

		out, runErr := g.execCapture(ctx, cmdArgs)
		if runErr != nil && firstErr == nil {
			firstErr = runErr
		}

		var topo graph.TopologySnapshot
		if g.topo != nil {
			topo = g.topo()
		}
		nowMs := time.Now().UnixMilli()
		batch := graph.RuntimePulseBatch{
			TimestampMs: nowMs,
			NodeHeat:    make(map[string]graph.NodeTelemetry),
			EdgePulses:  make([]graph.EdgePulse, 0),
		}

		if info, statErr := os.Stat(profPath); statErr == nil && info.Size() > 0 {
			if pprofOut, pprofErr := g.readPprofTop(ctx, profPath); pprofErr == nil {
				mergePulseBatch(&batch, ParsePprofTop(pprofOut, topo, nowMs))
			}
		}
		mergePulseBatch(&batch, parseGoTestOutput(out, topo, nowMs))

		if emit != nil && (len(batch.NodeHeat) > 0 || len(batch.EdgePulses) > 0) {
			emit(batch)
		}
	}

	if firstErr != nil && ctx.Err() == nil {
		return fmt.Errorf("go runner tests failed: %w", firstErr)
	}
	return nil
}

func (g *GoRunner) execCapture(ctx context.Context, args []string) (string, error) {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	if g.repoRoot != "" {
		cmd.Dir = g.repoRoot
	}
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return buf.String(), err
}

func (g *GoRunner) readPprofTop(ctx context.Context, profilePath string) (string, error) {
	goBin := "go"
	if len(g.command) > 0 && isGoBinary(g.command[0]) {
		goBin = g.command[0]
	}
	return g.execCapture(ctx, []string{goBin, "tool", "pprof", "-top", "-nodecount=0", "-cum", profilePath})
}

func isGoBinary(bin string) bool {
	base := filepath.Base(bin)
	return base == "go" || base == "go.exe"
}

func isGoTestCommand(cmd []string) bool {
	return len(cmd) >= 2 && isGoBinary(cmd[0]) && cmd[1] == "test"
}

// prepareGoCommand inspects command and, when it starts with `go test` without
// an existing `-cpuprofile` flag, injects `-cpuprofile=<tmpDir>/cpu.pprof` (and
// `-o=<tmpDir>/pkg.test` so no test binary is left in the repo).
func prepareGoCommand(cmd []string, tmpDir string) (prepared []string, cpuProfilePath string, injected bool) {
	prepared = make([]string, len(cmd))
	copy(prepared, cmd)

	if existing := extractFlagValue(cmd, "-cpuprofile"); existing != "" {
		return prepared, existing, false
	}

	if !isGoTestCommand(cmd) {
		return prepared, "", false
	}

	cpuProfilePath = filepath.Join(tmpDir, "cpu.pprof")
	extra := []string{"-cpuprofile=" + cpuProfilePath}
	if !hasFlag(cmd[2:], "-o") {
		extra = append(extra, "-o="+filepath.Join(tmpDir, "pkg.test"))
	}

	out := make([]string, 0, len(cmd)+len(extra))
	out = append(out, cmd[0], cmd[1])
	out = append(out, extra...)
	out = append(out, cmd[2:]...)
	return out, cpuProfilePath, true
}

func extractFlagValue(args []string, flagName string) string {
	altFlag := "-" + flagName // supports --cpuprofile as well as -cpuprofile
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if a == flagName || a == altFlag {
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		}
		if strings.HasPrefix(a, flagName+"=") {
			return strings.TrimPrefix(a, flagName+"=")
		}
		if strings.HasPrefix(a, altFlag+"=") {
			return strings.TrimPrefix(a, altFlag+"=")
		}
	}
	return ""
}

func hasFlag(args []string, flagName string) bool {
	altFlag := "-" + flagName
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == flagName || a == altFlag ||
			strings.HasPrefix(a, flagName+"=") ||
			strings.HasPrefix(a, altFlag+"=") {
			return true
		}
	}
	return false
}

func splitGoTestFlagsAndPkgs(args []string) (flags []string, pkgs []string) {
	takesValue := map[string]bool{
		"-run": true, "-bench": true, "-benchtime": true, "-count": true,
		"-cpu": true, "-parallel": true, "-timeout": true, "-tags": true,
		"-o": true, "-coverpkg": true, "-covermode": true, "-coverprofile": true,
		"-memprofile": true, "-blockprofile": true, "-mutexprofile": true,
		"-trace": true, "-fuzz": true, "-fuzztime": true, "-skip": true,
	}

	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			flags = append(flags, args[i:]...)
			break
		}
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			norm := a
			if strings.HasPrefix(norm, "--") {
				norm = norm[1:]
			}
			if !strings.Contains(norm, "=") && takesValue[norm] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pkgs = append(pkgs, a)
	}
	return flags, pkgs
}

type pprofEntry struct {
	flatMs  float64
	flatPct float64
	cumMs   float64
	cumPct  float64
}

// ParsePprofTop parses the text output of `go tool pprof -top -nodecount=0 -cum`
// and maps profiled Go symbols onto matching SymbolNode IDs and adjacent
// CallEdges in topo.
func ParsePprofTop(output string, topo graph.TopologySnapshot, nowMs int64) graph.RuntimePulseBatch {
	batch := graph.RuntimePulseBatch{
		TimestampMs: nowMs,
		NodeHeat:    make(map[string]graph.NodeTelemetry),
		EdgePulses:  make([]graph.EdgePulse, 0),
	}

	if strings.TrimSpace(output) == "" || len(topo.Nodes) == 0 {
		return batch
	}

	nodes := sortedNodeCopy(topo.Nodes)
	aggregated := make(map[string]pprofEntry)

	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		// Standard `pprof -top` data row has percentage columns at indices 1, 2, 4.
		if !strings.HasSuffix(fields[1], "%") || !strings.HasSuffix(fields[2], "%") || !strings.HasSuffix(fields[4], "%") {
			continue
		}

		flatMs := parsePprofDurationMs(fields[0])
		flatPct := parsePprofPercent(fields[1])
		cumMs := parsePprofDurationMs(fields[3])
		cumPct := parsePprofPercent(fields[4])

		sym := strings.Join(fields[5:], " ")
		sym = strings.TrimSuffix(sym, " (inline)")
		sym = strings.TrimSuffix(sym, " (partial)")
		sym = strings.TrimSpace(sym)
		if sym == "" {
			continue
		}

		nodeID := matchGoPprofSymbol(sym, nodes)
		if nodeID == "" {
			continue
		}

		prev := aggregated[nodeID]
		prev.flatMs += flatMs
		prev.flatPct += flatPct
		if cumMs > prev.cumMs {
			prev.cumMs = cumMs
		}
		if cumPct > prev.cumPct {
			prev.cumPct = cumPct
		}
		aggregated[nodeID] = prev
	}

	if len(aggregated) == 0 {
		return batch
	}

	var maxScore float64
	scores := make(map[string]float64, len(aggregated))
	for id, e := range aggregated {
		score := e.flatPct*0.65 + e.cumPct*0.35
		if score <= 0 {
			score = e.flatMs*0.65 + e.cumMs*0.35
		}
		if score <= 0 {
			score = 1.0
		}
		scores[id] = score
		if score > maxScore {
			maxScore = score
		}
	}

	for id, e := range aggregated {
		score := scores[id]
		rel := 1.0
		if maxScore > 0 {
			rel = score / maxScore
		}
		heat := clamp01(0.20 + 0.65*rel + 0.15*clamp01(score/100.0))
		calls := math.Max(1.0, e.flatMs*2.0+e.cumMs*0.5+e.flatPct*3.0)
		batch.NodeHeat[id] = graph.NodeTelemetry{
			CallsPerSec: calls,
			CpuHeat:     heat,
		}
	}

	batch.EdgePulses = deriveAdjacentEdgePulses(batch.NodeHeat, topo.Edges)
	return batch
}

func parseGoTestOutput(output string, topo graph.TopologySnapshot, nowMs int64) graph.RuntimePulseBatch {
	batch := graph.RuntimePulseBatch{
		TimestampMs: nowMs,
		NodeHeat:    make(map[string]graph.NodeTelemetry),
		EdgePulses:  make([]graph.EdgePulse, 0),
	}
	if strings.TrimSpace(output) == "" || len(topo.Nodes) == 0 {
		return batch
	}

	nodes := sortedNodeCopy(topo.Nodes)
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		m := goTestResultRe.FindStringSubmatch(line)
		if len(m) != 4 {
			continue
		}
		status := m[1]
		testName := m[2]
		// Strip subtest suffix "TestFoo/subcase" -> "TestFoo".
		if slash := strings.IndexByte(testName, '/'); slash > 0 {
			testName = testName[:slash]
		}
		durSec, _ := strconv.ParseFloat(m[3], 64)

		nodeID := matchTestSymbol(testName, nodes)
		if nodeID == "" {
			continue
		}

		cur := batch.NodeHeat[nodeID]
		cur.CallsPerSec += 1.0
		if status == "FAIL" {
			cur.ErrorCount++
			cur.CpuHeat = 0.96
		} else {
			heat := clamp01(0.35 + durSec*0.4)
			if heat > cur.CpuHeat {
				cur.CpuHeat = heat
			}
		}
		batch.NodeHeat[nodeID] = cur
	}

	if len(batch.NodeHeat) > 0 {
		batch.EdgePulses = deriveAdjacentEdgePulses(batch.NodeHeat, topo.Edges)
	}
	return batch
}

func deriveAdjacentEdgePulses(nodeHeat map[string]graph.NodeTelemetry, edges []graph.CallEdge) []graph.EdgePulse {
	if len(nodeHeat) == 0 || len(edges) == 0 {
		return []graph.EdgePulse{}
	}

	pulseMap := make(map[string]graph.EdgePulse)
	hasStrongEdge := make(map[string]bool)

	addPulse := func(edgeID string, intensity float64, kind graph.PulseKind) {
		intensity = clamp01(intensity)
		if existing, ok := pulseMap[edgeID]; ok {
			if pulseKindPriority(kind) > pulseKindPriority(existing.Kind) {
				existing.Kind = kind
			}
			if intensity > existing.Intensity {
				existing.Intensity = intensity
			}
			pulseMap[edgeID] = existing
			return
		}
		pulseMap[edgeID] = graph.EdgePulse{
			EdgeID:    edgeID,
			Intensity: intensity,
			Kind:      kind,
		}
	}

	// Pass 1: edges where both endpoints were observed in telemetry.
	for _, e := range edges {
		src, srcOK := nodeHeat[e.SourceID]
		dst, dstOK := nodeHeat[e.TargetID]
		if !srcOK || !dstOK {
			continue
		}
		kind := graph.PulseNormal
		if src.ErrorCount > 0 || dst.ErrorCount > 0 {
			kind = graph.PulseError
		}
		intensity := clamp01(0.30 + 0.70*(src.CpuHeat+dst.CpuHeat)/2.0)
		addPulse(e.ID, intensity, kind)
		hasStrongEdge[e.SourceID] = true
		hasStrongEdge[e.TargetID] = true
	}

	// Pass 2: edges adjacent to a failing node or hot node without a paired edge.
	for _, e := range edges {
		src, srcOK := nodeHeat[e.SourceID]
		dst, dstOK := nodeHeat[e.TargetID]
		if srcOK && dstOK {
			continue
		}
		if srcOK && (src.ErrorCount > 0 || (!hasStrongEdge[e.SourceID] && src.CpuHeat >= 0.35)) {
			kind := graph.PulseNormal
			intensity := clamp01(src.CpuHeat * 0.65)
			if src.ErrorCount > 0 {
				kind = graph.PulseError
				intensity = 0.90
			}
			addPulse(e.ID, intensity, kind)
		} else if dstOK && (dst.ErrorCount > 0 || (!hasStrongEdge[e.TargetID] && dst.CpuHeat >= 0.35)) {
			kind := graph.PulseNormal
			intensity := clamp01(dst.CpuHeat * 0.65)
			if dst.ErrorCount > 0 {
				kind = graph.PulseError
				intensity = 0.90
			}
			addPulse(e.ID, intensity, kind)
		}
	}

	out := make([]graph.EdgePulse, 0, len(pulseMap))
	for _, p := range pulseMap {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].EdgeID < out[j].EdgeID
	})
	return out
}

func mergePulseBatch(dst *graph.RuntimePulseBatch, src graph.RuntimePulseBatch) {
	if dst.NodeHeat == nil {
		dst.NodeHeat = make(map[string]graph.NodeTelemetry)
	}
	for id, h := range src.NodeHeat {
		cur := dst.NodeHeat[id]
		cur.CallsPerSec += h.CallsPerSec
		if h.CpuHeat > cur.CpuHeat {
			cur.CpuHeat = h.CpuHeat
		}
		cur.AllocBytes += h.AllocBytes
		cur.ErrorCount += h.ErrorCount
		dst.NodeHeat[id] = cur
	}

	edgeMap := make(map[string]graph.EdgePulse, len(dst.EdgePulses)+len(src.EdgePulses))
	for _, p := range dst.EdgePulses {
		edgeMap[p.EdgeID] = p
	}
	for _, p := range src.EdgePulses {
		if existing, ok := edgeMap[p.EdgeID]; ok {
			if pulseKindPriority(p.Kind) > pulseKindPriority(existing.Kind) {
				existing.Kind = p.Kind
			}
			if p.Intensity > existing.Intensity {
				existing.Intensity = p.Intensity
			}
			edgeMap[p.EdgeID] = existing
		} else {
			edgeMap[p.EdgeID] = p
		}
	}

	merged := make([]graph.EdgePulse, 0, len(edgeMap))
	for _, p := range edgeMap {
		merged = append(merged, p)
	}
	sort.Slice(merged, func(i, j int) bool {
		return merged[i].EdgeID < merged[j].EdgeID
	})
	dst.EdgePulses = merged
}

type parsedGoSymbol struct {
	raw      string
	canon    string
	pkgPath  string
	pkgBase  string
	recvType string
	funcName string
}

func parseGoPprofSymbol(sym string) parsedGoSymbol {
	cleaned := typeParamRe.ReplaceAllString(strings.TrimSpace(sym), "")
	out := parsedGoSymbol{
		raw:   cleaned,
		canon: canonicalFuncName(cleaned),
	}

	lastSlash := strings.LastIndex(cleaned, "/")
	dirPrefix := ""
	tail := cleaned
	if lastSlash >= 0 {
		dirPrefix = cleaned[:lastSlash]
		tail = cleaned[lastSlash+1:]
	}

	firstDot := strings.IndexByte(tail, '.')
	if firstDot <= 0 {
		out.funcName = canonicalFuncName(tail)
		return out
	}

	out.pkgBase = tail[:firstDot]
	if dirPrefix != "" {
		out.pkgPath = dirPrefix + "/" + out.pkgBase
	} else {
		out.pkgPath = out.pkgBase
	}

	rest := canonicalFuncName(tail[firstDot+1:])
	if dot := strings.LastIndexByte(rest, '.'); dot >= 0 {
		out.recvType = rest[:dot]
		out.funcName = rest[dot+1:]
	} else {
		out.funcName = rest
	}
	return out
}

func matchGoPprofSymbol(sym string, nodes []graph.SymbolNode) string {
	p := parseGoPprofSymbol(sym)
	if p.funcName == "" {
		return ""
	}

	// Pass 1: Exact or path-suffixed SymbolNode.ID match.
	for _, n := range nodes {
		canonID := canonicalFuncName(n.ID)
		if n.ID == p.raw || canonID == p.canon {
			return n.ID
		}
		if strings.HasSuffix(p.raw, "/"+n.ID) || strings.HasSuffix(p.canon, "/"+canonID) {
			return n.ID
		}
		// Match pkg/sub.Method against module/pkg/sub.(*Type).Method when node ID omits receiver.
		if p.recvType != "" && p.pkgPath != "" {
			noRecv := p.pkgPath + "." + p.funcName
			if n.ID == noRecv || strings.HasSuffix(noRecv, "/"+n.ID) || strings.HasSuffix(noRecv, "/"+canonID) {
				return n.ID
			}
		}
	}

	// Pass 2: District / file directory path match + symbol name match.
	if p.pkgPath != "" {
		bestID := ""
		bestScore := 0
		for _, n := range nodes {
			if !pkgMatchesNode(p.pkgPath, p.pkgBase, n) {
				continue
			}
			score := matchNameScore(p.recvType, p.funcName, n)
			if score > bestScore {
				bestScore = score
				bestID = n.ID
			}
		}
		if bestID != "" {
			return bestID
		}
	}

	return ""
}

func pkgMatchesNode(pkgPath, pkgBase string, n graph.SymbolNode) bool {
	dist := normalizePath(n.DistrictID)
	fileDir := ""
	if n.File != "" {
		d := path.Dir(normalizePath(n.File))
		if d != "." {
			fileDir = d
		}
	}

	for _, dir := range []string{dist, fileDir} {
		if dir == "" {
			continue
		}
		if pkgPath == dir || strings.HasSuffix(pkgPath, "/"+dir) || strings.HasSuffix(dir, "/"+pkgPath) {
			return true
		}
	}

	if pkgBase == "main" {
		if strings.HasPrefix(dist, "cmd/") || dist == "cmd" || dist == "." || dist == "" {
			return true
		}
	}

	if pkgBase != "" && strings.Contains(pkgPath, "/") {
		if dist == pkgBase || strings.HasSuffix(dist, "/"+pkgBase) ||
			fileDir == pkgBase || strings.HasSuffix(fileDir, "/"+pkgBase) {
			return true
		}
	}
	return false
}

func matchNameScore(recvType, funcName string, n graph.SymbolNode) int {
	canonName := canonicalFuncName(n.Name)
	canonID := canonicalFuncName(n.ID)
	if recvType != "" {
		qual := recvType + "." + funcName
		if canonName == qual || strings.HasSuffix(canonID, "."+qual) {
			return 3
		}
	}
	if n.Name == funcName || canonName == funcName {
		return 2
	}
	if baseSymbolName(n.Name) == funcName || baseSymbolName(n.ID) == funcName {
		return 1
	}
	return 0
}

func matchTestSymbol(testName string, nodes []graph.SymbolNode) string {
	for _, n := range nodes {
		if n.Name == testName || strings.HasSuffix(n.ID, "."+testName) {
			return n.ID
		}
	}
	return ""
}

func parsePprofPercent(s string) float64 {
	s = strings.TrimSuffix(strings.TrimSpace(s), "%")
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func parsePprofDurationMs(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" || s == "0" {
		return 0
	}
	switch {
	case strings.HasSuffix(s, "ns"):
		v, _ := strconv.ParseFloat(strings.TrimSuffix(s, "ns"), 64)
		return v / 1e6
	case strings.HasSuffix(s, "us"), strings.HasSuffix(s, "µs"):
		trimmed := strings.TrimSuffix(strings.TrimSuffix(s, "us"), "µs")
		v, _ := strconv.ParseFloat(trimmed, 64)
		return v / 1e3
	case strings.HasSuffix(s, "ms"):
		v, _ := strconv.ParseFloat(strings.TrimSuffix(s, "ms"), 64)
		return v
	case strings.HasSuffix(s, "min"):
		v, _ := strconv.ParseFloat(strings.TrimSuffix(s, "min"), 64)
		return v * 60000.0
	case strings.HasSuffix(s, "hrs"):
		v, _ := strconv.ParseFloat(strings.TrimSuffix(s, "hrs"), 64)
		return v * 3600000.0
	case strings.HasSuffix(s, "s"):
		v, _ := strconv.ParseFloat(strings.TrimSuffix(s, "s"), 64)
		return v * 1000.0
	default:
		v, _ := strconv.ParseFloat(s, 64)
		return v
	}
}
