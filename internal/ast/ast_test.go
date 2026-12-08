package ast

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cartograph/cartograph/pkg/graph"
)

func TestAnalyzeFixtures(t *testing.T) {
	type expectedSymbol struct {
		name          string
		kind          graph.SymbolKind
		minComplexity int
	}
	type expectedEdge struct {
		srcSubstr string
		dstSubstr string
		kind      graph.EdgeKind
	}

	tests := []struct {
		name              string
		fixtureDir        string
		expectedDistricts []string
		expectedSymbols   []expectedSymbol
		expectedEdges     []expectedEdge
	}{
		{
			name:              "mini-go",
			fixtureDir:        filepath.Join("..", "..", "testdata", "mini-go"),
			expectedDistricts: []string{".", "calc"},
			expectedSymbols: []expectedSymbol{
				{name: "main", kind: graph.SymbolFunc, minComplexity: 1},
				{name: "computeBatch", kind: graph.SymbolFunc, minComplexity: 3},
				{name: "Operator", kind: graph.SymbolInterface, minComplexity: 1},
				{name: "Engine", kind: graph.SymbolStruct, minComplexity: 1},
				{name: "NewEngine", kind: graph.SymbolFunc, minComplexity: 2},
				{name: "Engine.Scale", kind: graph.SymbolMethod, minComplexity: 1},
				{name: "Engine.Add", kind: graph.SymbolMethod, minComplexity: 1},
				{name: "multiply", kind: graph.SymbolFunc, minComplexity: 1},
			},
			expectedEdges: []expectedEdge{
				{srcSubstr: "main.main", dstSubstr: "calc.NewEngine", kind: graph.EdgeCall},
				{srcSubstr: "main.main", dstSubstr: "main.computeBatch", kind: graph.EdgeCall},
				{srcSubstr: "main.computeBatch", dstSubstr: "calc.Engine.Scale", kind: graph.EdgeCall},
				{srcSubstr: "main.computeBatch", dstSubstr: "calc.Engine.Add", kind: graph.EdgeCall},
				{srcSubstr: "calc.Engine.Scale", dstSubstr: "calc.multiply", kind: graph.EdgeCall},
				{srcSubstr: "calc.Engine", dstSubstr: "calc.Operator", kind: graph.EdgeImplements},
			},
		},
		{
			name:              "mini-c",
			fixtureDir:        filepath.Join("..", "..", "testdata", "mini-c"),
			expectedDistricts: []string{"."},
			expectedSymbols: []expectedSymbol{
				{name: "Signal", kind: graph.SymbolStruct, minComplexity: 1},
				{name: "run_pipeline", kind: graph.SymbolFunc, minComplexity: 2},
				{name: "main", kind: graph.SymbolFunc, minComplexity: 1},
				{name: "clamp_value", kind: graph.SymbolFunc, minComplexity: 3},
				{name: "signal_energy", kind: graph.SymbolFunc, minComplexity: 1},
			},
			expectedEdges: []expectedEdge{
				{srcSubstr: "main.main", dstSubstr: "main.run_pipeline", kind: graph.EdgeCall},
				{srcSubstr: "main.run_pipeline", dstSubstr: "math_ops.signal_energy", kind: graph.EdgeCall},
				{srcSubstr: "math_ops.signal_energy", dstSubstr: "math_ops.clamp_value", kind: graph.EdgeCall},
				{srcSubstr: "main.run_pipeline", dstSubstr: "math_ops.Signal", kind: graph.EdgeImport},
			},
		},
		{
			name:              "mini-ts",
			fixtureDir:        filepath.Join("..", "..", "testdata", "mini-ts"),
			expectedDistricts: []string{"src"},
			expectedSymbols: []expectedSymbol{
				{name: "dispatchAll", kind: graph.SymbolFunc, minComplexity: 2},
				{name: "bootstrap", kind: graph.SymbolFunc, minComplexity: 1},
				{name: "Packet", kind: graph.SymbolInterface, minComplexity: 1},
				{name: "Router", kind: graph.SymbolStruct, minComplexity: 1},
				{name: "Router.constructor", kind: graph.SymbolMethod, minComplexity: 1},
				{name: "Router.score", kind: graph.SymbolMethod, minComplexity: 2},
				{name: "normalize", kind: graph.SymbolFunc, minComplexity: 2},
			},
			expectedEdges: []expectedEdge{
				{srcSubstr: "src.bootstrap", dstSubstr: "src.dispatchAll", kind: graph.EdgeCall},
				{srcSubstr: "src.dispatchAll", dstSubstr: "src.Router.constructor", kind: graph.EdgeCall},
				{srcSubstr: "src.dispatchAll", dstSubstr: "src.Router.score", kind: graph.EdgeCall},
				{srcSubstr: "src.Router.score", dstSubstr: "src.normalize", kind: graph.EdgeCall},
				{srcSubstr: "src.dispatchAll", dstSubstr: "src.Router", kind: graph.EdgeImport},
				{srcSubstr: "src.dispatchAll", dstSubstr: "src.Packet", kind: graph.EdgeImport},
			},
		},
	}

	eng := DefaultEngine()
	hasTS := false
	for _, ext := range eng.SupportedExtensions() {
		if ext == ".ts" {
			hasTS = true
		}
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if (tc.name == "mini-c" || tc.name == "mini-ts") && !hasTS {
				t.Skip("skipping tree-sitter fixture in !cgo build")
			}

			snap, err := AnalyzeRepo(tc.fixtureDir)
			if err != nil {
				t.Fatalf("AnalyzeRepo(%s) failed: %v", tc.fixtureDir, err)
			}

			if err := snap.Validate(); err != nil {
				t.Fatalf("Validate() failed: %v", err)
			}
			if snap.GeneratedAt.IsZero() {
				t.Fatalf("expected non-zero GeneratedAt")
			}

			// Verify expected districts.
			gotDistricts := make(map[string]graph.District, len(snap.Districts))
			for _, d := range snap.Districts {
				gotDistricts[d.ID] = d
			}
			for _, wantD := range tc.expectedDistricts {
				if _, ok := gotDistricts[wantD]; !ok {
					t.Errorf("missing expected district %q; got %v", wantD, snap.Districts)
				}
			}

			// Verify expected symbols and metrics.
			byName := make(map[string]graph.SymbolNode, len(snap.Nodes))
			for _, n := range snap.Nodes {
				byName[n.Name] = n
				if n.Metrics.LOC < 1 {
					t.Errorf("node %q has invalid LOC %d", n.ID, n.Metrics.LOC)
				}
				if n.Metrics.Complexity < 1 {
					t.Errorf("node %q has invalid Complexity %d", n.ID, n.Metrics.Complexity)
				}
			}

			for _, wantSym := range tc.expectedSymbols {
				got, ok := byName[wantSym.name]
				if !ok {
					t.Errorf("missing expected symbol %q; got nodes: %v", wantSym.name, nodeIDs(snap.Nodes))
					continue
				}
				if got.Kind != wantSym.kind {
					t.Errorf("symbol %q kind = %q, want %q", wantSym.name, got.Kind, wantSym.kind)
				}
				if got.Metrics.Complexity < wantSym.minComplexity {
					t.Errorf("symbol %q complexity = %d, want >= %d", wantSym.name, got.Metrics.Complexity, wantSym.minComplexity)
				}
			}

			// Verify expected edges and no self-edges.
			edgeKeySet := make(map[string]bool, len(snap.Edges))
			for _, e := range snap.Edges {
				if e.SourceID == e.TargetID {
					t.Errorf("unexpected self-edge %q", e.ID)
				}
				if e.Weight < 1 {
					t.Errorf("edge %q weight = %v, want >= 1", e.ID, e.Weight)
				}
				edgeKeySet[e.SourceID+"->"+e.TargetID+":"+string(e.Kind)] = true
			}

			for _, wantEdge := range tc.expectedEdges {
				key := wantEdge.srcSubstr + "->" + wantEdge.dstSubstr + ":" + string(wantEdge.kind)
				if !edgeKeySet[key] {
					t.Errorf("missing expected edge %q; got edges: %v", key, edgeIDs(snap.Edges))
				}
			}

			// Verify FanIn/FanOut match actual edges.
			assertFanMetricsMatchEdges(t, snap)

			// Verify spatial layout invariants (containment, non-overlap, gutter).
			assertValidLayout(t, snap)
		})
	}
}

func TestDeterminism(t *testing.T) {
	fixtures := []string{
		filepath.Join("..", "..", "testdata", "mini-go"),
		filepath.Join("..", "..", "testdata", "mini-c"),
		filepath.Join("..", "..", "testdata", "mini-ts"),
	}

	eng := DefaultEngine()
	fixedTime := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	for _, dir := range fixtures {
		snap1, err := eng.AnalyzeRepoAt(dir, 1, fixedTime)
		if err != nil {
			t.Fatalf("first AnalyzeRepoAt(%s): %v", dir, err)
		}
		snap2, err := eng.AnalyzeRepoAt(dir, 1, fixedTime)
		if err != nil {
			t.Fatalf("second AnalyzeRepoAt(%s): %v", dir, err)
		}

		b1, err := json.Marshal(snap1)
		if err != nil {
			t.Fatalf("marshal snap1: %v", err)
		}
		b2, err := json.Marshal(snap2)
		if err != nil {
			t.Fatalf("marshal snap2: %v", err)
		}
		if string(b1) != string(b2) {
			t.Fatalf("non-deterministic output for %s:\nrun1: %s\nrun2: %s", dir, b1, b2)
		}

		// Also verify AnalyzeRepo (wall-clock timestamps normalized) is byte-identical.
		live1, err := AnalyzeRepo(dir)
		if err != nil {
			t.Fatalf("first AnalyzeRepo(%s): %v", dir, err)
		}
		live2, err := AnalyzeRepo(dir)
		if err != nil {
			t.Fatalf("second AnalyzeRepo(%s): %v", dir, err)
		}
		live1.GeneratedAt = fixedTime
		live2.GeneratedAt = fixedTime
		lb1, _ := json.Marshal(live1)
		lb2, _ := json.Marshal(live2)
		if string(lb1) != string(lb2) {
			t.Fatalf("non-deterministic AnalyzeRepo for %s", dir)
		}
	}
}

func TestArrowFunctionsTSXAndSkippedDirs(t *testing.T) {
	eng := DefaultEngine()
	hasTS := false
	for _, ext := range eng.SupportedExtensions() {
		if ext == ".tsx" {
			hasTS = true
		}
	}

	tmpDir := t.TempDir()

	// Create skipped directories that must never appear in topology.
	for _, skip := range []string{".git", "node_modules", "dist", "bin", "vendor", ".hidden"} {
		p := filepath.Join(tmpDir, skip)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "ignored.go"), []byte("package ignored\nfunc Ignored() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Create a valid Go file.
	if err := os.WriteFile(filepath.Join(tmpDir, "app.go"), []byte("package app\nfunc Run() { helper() }\nfunc helper() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create a TSX file with arrow functions if CGO/tree-sitter is active.
	if hasTS {
		tsxSrc := `
export const formatLabel = (name: string, active: boolean): string => {
  return active ? name.toUpperCase() : name;
};

export const AppBadge = (props: { label: string }) => {
  const txt = formatLabel(props.label, true);
  return <span>{txt}</span>;
};
`
		uiDir := filepath.Join(tmpDir, "ui")
		if err := os.MkdirAll(uiDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(uiDir, "badge.tsx"), []byte(tsxSrc), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	snap, err := AnalyzeRepo(tmpDir)
	if err != nil {
		t.Fatalf("AnalyzeRepo(tmpDir): %v", err)
	}
	if err := snap.Validate(); err != nil {
		t.Fatalf("Validate(): %v", err)
	}

	for _, n := range snap.Nodes {
		if n.Name == "Ignored" {
			t.Fatalf("skipped directory file was unexpectedly analyzed: %+v", n)
		}
	}

	if hasTS {
		foundFormat := false
		foundBadge := false
		foundCall := false
		for _, n := range snap.Nodes {
			if n.Name == "formatLabel" && n.Kind == graph.SymbolFunc && n.Metrics.Complexity >= 2 {
				foundFormat = true
			}
			if n.Name == "AppBadge" && n.Kind == graph.SymbolFunc {
				foundBadge = true
			}
		}
		for _, e := range snap.Edges {
			if e.SourceID == "ui.AppBadge" && e.TargetID == "ui.formatLabel" && e.Kind == graph.EdgeCall {
				foundCall = true
			}
		}
		if !foundFormat || !foundBadge || !foundCall {
			t.Fatalf("expected TSX arrow functions & call edge (format=%v, badge=%v, call=%v); nodes=%v edges=%v",
				foundFormat, foundBadge, foundCall, nodeIDs(snap.Nodes), edgeIDs(snap.Edges))
		}
	}

	assertValidLayout(t, snap)
}

func TestDogfoodCartographRepo(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	snap, err := AnalyzeRepo(repoRoot)
	if err != nil {
		t.Fatalf("dogfood AnalyzeRepo(%s) failed: %v", repoRoot, err)
	}
	if err := snap.Validate(); err != nil {
		t.Fatalf("dogfood Validate() failed: %v", err)
	}
	if len(snap.Districts) == 0 {
		t.Fatalf("expected dogfood districts > 0")
	}
	if len(snap.Nodes) == 0 {
		t.Fatalf("expected dogfood nodes > 0")
	}
	if len(snap.Edges) == 0 {
		t.Fatalf("expected dogfood edges > 0")
	}

	assertFanMetricsMatchEdges(t, snap)
	assertValidLayout(t, snap)

	t.Logf("dogfood topology: %d districts, %d nodes, %d edges", len(snap.Districts), len(snap.Nodes), len(snap.Edges))
}

func TestEmptyRepoAndSkewedLayout(t *testing.T) {
	emptyDir := t.TempDir()
	snap, err := AnalyzeRepo(emptyDir)
	if err != nil {
		t.Fatalf("AnalyzeRepo(emptyDir): %v", err)
	}
	if err := snap.Validate(); err != nil {
		t.Fatalf("empty repo Validate(): %v", err)
	}
	if snap.Districts == nil || snap.Nodes == nil || snap.Edges == nil {
		t.Fatalf("expected non-nil empty slices in empty topology")
	}

	// Stress test squarified treemap with skewed district sizes (1 node vs 120 nodes).
	skewed := graph.TopologySnapshot{
		SchemaVersion: graph.SchemaVersion,
		RepoRoot:      "/skewed",
		GeneratedAt:   time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
		Revision:      1,
		Districts: []graph.District{
			{ID: "tiny", Name: "tiny", Path: "tiny"},
			{ID: "mega", Name: "mega", Path: "mega"},
			{ID: "mid", Name: "mid", Path: "mid"},
		},
		Edges: []graph.CallEdge{},
	}
	skewed.Nodes = append(skewed.Nodes, graph.SymbolNode{
		ID: "tiny.Only", Name: "Only", Kind: graph.SymbolFunc, Lang: "go",
		File: "tiny/only.go", DistrictID: "tiny",
		Metrics: graph.SymbolMetrics{LOC: 120, Complexity: 12, FanIn: 50},
	})
	for i := 0; i < 120; i++ {
		id := filepath.ToSlash(filepath.Join("mega", "fn")) + "_" + string(rune('a'+i%26)) + "_" + string(rune('0'+i/26))
		skewed.Nodes = append(skewed.Nodes, graph.SymbolNode{
			ID: id, Name: id, Kind: graph.SymbolFunc, Lang: "go",
			File: "mega/file_" + string(rune('a'+i%6)) + ".go", DistrictID: "mega",
			Metrics: graph.SymbolMetrics{LOC: 10 + i%40, Complexity: 1 + i%5, FanIn: i % 8},
		})
	}
	for i := 0; i < 12; i++ {
		id := "mid.Fn_" + string(rune('a'+i))
		skewed.Nodes = append(skewed.Nodes, graph.SymbolNode{
			ID: id, Name: id, Kind: graph.SymbolFunc, Lang: "go",
			File: "mid/mid.go", DistrictID: "mid",
			Metrics: graph.SymbolMetrics{LOC: 25, Complexity: 3, FanIn: 2},
		})
	}

	LayoutTopology(&skewed)
	if err := skewed.Validate(); err != nil {
		t.Fatalf("skewed Validate(): %v", err)
	}
	assertValidLayout(t, skewed)
}

func assertFanMetricsMatchEdges(t *testing.T, snap graph.TopologySnapshot) {
	t.Helper()
	wantIn := make(map[string]int, len(snap.Nodes))
	wantOut := make(map[string]int, len(snap.Nodes))
	for _, e := range snap.Edges {
		wantOut[e.SourceID]++
		wantIn[e.TargetID]++
	}
	for _, n := range snap.Nodes {
		if n.Metrics.FanIn != wantIn[n.ID] {
			t.Errorf("node %q FanIn = %d, want %d", n.ID, n.Metrics.FanIn, wantIn[n.ID])
		}
		if n.Metrics.FanOut != wantOut[n.ID] {
			t.Errorf("node %q FanOut = %d, want %d", n.ID, n.Metrics.FanOut, wantOut[n.ID])
		}
	}
}

func assertValidLayout(t *testing.T, snap graph.TopologySnapshot) {
	t.Helper()
	const eps = 1e-3

	districts := make(map[string]graph.District, len(snap.Districts))
	for _, d := range snap.Districts {
		if d.Bounds.W <= 0 || d.Bounds.D <= 0 {
			t.Errorf("district %q has non-positive bounds: %+v", d.ID, d.Bounds)
		}
		districts[d.ID] = d
	}

	// Districts must not overlap and must preserve street gutters.
	for i := 0; i < len(snap.Districts); i++ {
		a := snap.Districts[i].Bounds
		for j := i + 1; j < len(snap.Districts); j++ {
			b := snap.Districts[j].Bounds
			gapX := math.Max(b.X-(a.X+a.W), a.X-(b.X+b.W))
			gapZ := math.Max(b.Z-(a.Z+a.D), a.Z-(b.Z+b.D))
			if gapX < districtGutter-eps && gapZ < districtGutter-eps {
				t.Errorf("districts %q (%+v) and %q (%+v) violate street gutter %.1f (gapX=%.3f gapZ=%.3f)",
					snap.Districts[i].ID, a, snap.Districts[j].ID, b, districtGutter, gapX, gapZ)
			}
		}
	}

	// Nodes must have valid dimensions, Y == 0, and fit strictly inside their district's Bounds.
	for _, n := range snap.Nodes {
		if n.Pos.Y != 0 {
			t.Errorf("node %q Pos.Y = %v, want 0", n.ID, n.Pos.Y)
		}
		if n.Size.W < minBuildingFoot-eps || n.Size.D < minBuildingFoot-eps || n.Size.H < minBuildingH-eps {
			t.Errorf("node %q has undersized dimensions: %+v", n.ID, n.Size)
		}
		d, ok := districts[n.DistrictID]
		if !ok {
			t.Errorf("node %q references missing district %q", n.ID, n.DistrictID)
			continue
		}
		minX := n.Pos.X - n.Size.W/2.0
		maxX := n.Pos.X + n.Size.W/2.0
		minZ := n.Pos.Z - n.Size.D/2.0
		maxZ := n.Pos.Z + n.Size.D/2.0

		if minX < d.Bounds.X-eps || maxX > d.Bounds.X+d.Bounds.W+eps ||
			minZ < d.Bounds.Z-eps || maxZ > d.Bounds.Z+d.Bounds.D+eps {
			t.Errorf("node %q [x=%.3f..%.3f, z=%.3f..%.3f] exceeds district %q bounds [x=%.3f..%.3f, z=%.3f..%.3f]",
				n.ID, minX, maxX, minZ, maxZ, d.ID, d.Bounds.X, d.Bounds.X+d.Bounds.W, d.Bounds.Z, d.Bounds.Z+d.Bounds.D)
		}
	}

	// No two buildings may overlap horizontally.
	for i := 0; i < len(snap.Nodes); i++ {
		a := snap.Nodes[i]
		for j := i + 1; j < len(snap.Nodes); j++ {
			b := snap.Nodes[j]
			dx := math.Abs(a.Pos.X - b.Pos.X)
			dz := math.Abs(a.Pos.Z - b.Pos.Z)
			minDX := (a.Size.W + b.Size.W) / 2.0
			minDZ := (a.Size.D + b.Size.D) / 2.0
			if dx < minDX-eps && dz < minDZ-eps {
				t.Errorf("nodes %q (pos=%+v size=%+v) and %q (pos=%+v size=%+v) overlap",
					a.ID, a.Pos, a.Size, b.ID, b.Pos, b.Size)
			}
		}
	}
}

func nodeIDs(nodes []graph.SymbolNode) []string {
	out := make([]string, len(nodes))
	for i, n := range nodes {
		out[i] = n.ID
	}
	return out
}

func edgeIDs(edges []graph.CallEdge) []string {
	out := make([]string, len(edges))
	for i, e := range edges {
		out[i] = e.ID
	}
	return out
}
