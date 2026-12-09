package telemetry

import (
	"debug/elf"
	"math"
	"reflect"
	"testing"

	"github.com/circuitome/circuitome/pkg/graph"
)

func TestDemangleRustSymbol(t *testing.T) {
	tests := []struct {
		name string
		sym  string
		want []string
		ok   bool
	}{
		{
			name: "legacy struct method with hash",
			sym:  "_ZN6router6Router5score17h1234567890abcdefE",
			want: []string{"router", "Router", "score"},
			ok:   true,
		},
		{
			name: "legacy trait impl with escapes",
			sym:  "_ZN49_$LT$router..Router$u20$as$u20$router..Scorer$GT$5score17h0123456789abcdefE",
			want: []string{"_<router::Router as router::Scorer>", "score"},
			ok:   true,
		},
		{
			name: "v0 nested method",
			sym:  "_RNvNtCs4f2a_6router6Router5score",
			want: []string{"router", "Router", "score"},
			ok:   true,
		},
		{
			name: "non-rust symbol",
			sym:  "parse_packet",
			want: nil,
			ok:   false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := demangleRustSymbol(tc.sym)
			if ok != tc.ok {
				t.Fatalf("demangleRustSymbol(%q) ok=%v, want %v (got=%v)", tc.sym, ok, tc.ok, got)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("demangleRustSymbol(%q) = %#v, want %#v", tc.sym, got, tc.want)
			}
		})
	}
}

func TestResolveRustAndCSymbolsAndPrioritization(t *testing.T) {
	topo := graph.TopologySnapshot{
		SchemaVersion: graph.SchemaVersion,
		RepoRoot:      "/workspace/polyglot",
		Nodes: []graph.SymbolNode{
			{
				ID:         "src/router.Router.score",
				Name:       "Router.score",
				Kind:       graph.SymbolMethod,
				Lang:       "rust",
				File:       "src/router.rs",
				DistrictID: "src",
				Metrics:    graph.SymbolMetrics{FanIn: 10, FanOut: 4, Complexity: 12}, // priority 26
			},
			{
				ID:         "src/router.compute_weight",
				Name:       "compute_weight",
				Kind:       graph.SymbolFunc,
				Lang:       "rust",
				File:       "src/router.rs",
				DistrictID: "src",
				Metrics:    graph.SymbolMetrics{FanIn: 1, FanOut: 1, Complexity: 2}, // priority 4
			},
			{
				ID:         "csrc/net.parse_packet",
				Name:       "parse_packet",
				Kind:       graph.SymbolFunc,
				Lang:       "c",
				File:       "csrc/net.c",
				DistrictID: "csrc",
				Metrics:    graph.SymbolMetrics{FanIn: 8, FanOut: 3, Complexity: 9}, // priority 20
			},
			{
				ID:         "csrc/net.PacketHeader",
				Name:       "PacketHeader",
				Kind:       graph.SymbolStruct,
				Lang:       "c",
				File:       "csrc/net.h",
				DistrictID: "csrc",
				Metrics:    graph.SymbolMetrics{FanIn: 50, FanOut: 0, Complexity: 1},
			},
		},
	}

	execSegs := []loadSegment{{vaddr: 0x401000, memsz: 0x10000, off: 0x1000}}
	syms := []elf.Symbol{
		{
			Name:    "_ZN6router6Router5score17h1234567890abcdefE",
			Info:    elf.ST_INFO(elf.STB_GLOBAL, elf.STT_FUNC),
			Section: 1,
			Value:   0x402100,
			Size:    128,
		},
		{
			Name:    "_RNvCs9abc_6router14compute_weight",
			Info:    elf.ST_INFO(elf.STB_GLOBAL, elf.STT_FUNC),
			Section: 1,
			Value:   0x402200,
			Size:    64,
		},
		{
			Name:    "parse_packet",
			Info:    elf.ST_INFO(elf.STB_GLOBAL, elf.STT_FUNC),
			Section: 1,
			Value:   0x402300,
			Size:    96,
		},
		// Duplicate symbol for same Rust method should deduplicate cleanly.
		{
			Name:    "_ZN49_$LT$router..Router$u20$as$u20$router..Scorer$GT$5score17hfedcba0987654321E",
			Info:    elf.ST_INFO(elf.STB_GLOBAL, elf.STT_FUNC),
			Section: 1,
			Value:   0x402400,
			Size:    80,
		},
		// Struct name should never be matched as an STT_FUNC probe.
		{
			Name:    "PacketHeader",
			Info:    elf.ST_INFO(elf.STB_GLOBAL, elf.STT_FUNC),
			Section: 1,
			Value:   0x402500,
			Size:    16,
		},
	}

	all := resolveSymbolsAgainstTopology(syms, execSegs, topo, 128)
	if len(all) != 3 {
		t.Fatalf("expected 3 resolved probes, got %d: %+v", len(all), all)
	}

	byNode := make(map[string]ResolvedProbe, len(all))
	for _, p := range all {
		byNode[p.NodeID] = p
	}

	routerProbe, ok := byNode["src/router.Router.score"]
	if !ok {
		t.Fatalf("expected Rust method src/router.Router.score to match, got %+v", all)
	}
	if routerProbe.Address != 0x2100 {
		t.Fatalf("Router.score file offset = 0x%x, want 0x2100", routerProbe.Address)
	}

	cProbe, ok := byNode["csrc/net.parse_packet"]
	if !ok {
		t.Fatalf("expected C function csrc/net.parse_packet to match, got %+v", all)
	}
	if cProbe.ELFSymbol != "parse_packet" || cProbe.Address != 0x2300 {
		t.Fatalf("unexpected C probe: %+v", cProbe)
	}

	if _, ok := byNode["src/router.compute_weight"]; !ok {
		t.Fatalf("expected Rust v0 function src/router.compute_weight to match, got %+v", all)
	}

	// Verify maxProbes=2 retains the two highest (FanIn + FanOut + Complexity) nodes:
	// Router.score (26) and parse_packet (20), dropping compute_weight (4).
	capped := resolveSymbolsAgainstTopology(syms, execSegs, topo, 2)
	if len(capped) != 2 {
		t.Fatalf("expected 2 capped probes, got %d: %+v", len(capped), capped)
	}
	wantOrder := []string{"csrc/net.parse_packet", "src/router.Router.score"}
	for i, wantID := range wantOrder {
		if capped[i].NodeID != wantID {
			t.Fatalf("capped[%d].NodeID = %q, want %q (all=%+v)", i, capped[i].NodeID, wantID, capped)
		}
	}
}

func TestBuildDeltaPulseBatch(t *testing.T) {
	topo := sampleTestTopology()
	probes := []ResolvedProbe{
		{NodeID: "pkg/engine.Start", ELFSymbol: "engine.Start", Address: 0x1000},
		{NodeID: "pkg/engine.(*Worker).Tick", ELFSymbol: "engine.(*Worker).Tick", Address: 0x1100},
		{NodeID: "internal/ast.ParseFile", ELFSymbol: "ast.ParseFile", Address: 0x1200},
	}

	// 1. Zero deltas produce a completely silent batch (0 nodes, 0 edges).
	silent := BuildDeltaPulseBatch(probes, []uint64{10, 20, 30}, []uint64{10, 20, 30}, 0.05, topo, 1733680010000)
	if silent.TimestampMs != 1733680010000 {
		t.Fatalf("silent.TimestampMs = %d, want 1733680010000", silent.TimestampMs)
	}
	if len(silent.NodeHeat) != 0 || len(silent.EdgePulses) != 0 {
		t.Fatalf("expected empty batch on zero deltas, got nodes=%d edges=%d", len(silent.NodeHeat), len(silent.EdgePulses))
	}

	// 2. Positive deltas compute CallsPerSec, bounded CpuHeat in [0.15, 1.0], and adjacent EdgePulses.
	prev := []uint64{10, 20, 30}
	curr := []uint64{110, 22, 30} // Start: +100 (2000/s), Tick: +2 (40/s), ParseFile: +0
	batch := BuildDeltaPulseBatch(probes, prev, curr, 0.05, topo, 1733680010050)

	if len(batch.NodeHeat) != 2 {
		t.Fatalf("expected 2 active nodes, got %d: %+v", len(batch.NodeHeat), batch.NodeHeat)
	}

	startHeat := batch.NodeHeat["pkg/engine.Start"]
	tickHeat := batch.NodeHeat["pkg/engine.(*Worker).Tick"]

	if math.Abs(startHeat.CallsPerSec-2000.0) > 1e-6 {
		t.Fatalf("Start CallsPerSec = %v, want 2000", startHeat.CallsPerSec)
	}
	if math.Abs(tickHeat.CallsPerSec-40.0) > 1e-6 {
		t.Fatalf("Tick CallsPerSec = %v, want 40", tickHeat.CallsPerSec)
	}
	if startHeat.CpuHeat < 0.15 || startHeat.CpuHeat > 1.0 {
		t.Fatalf("Start CpuHeat out of [0.15, 1.0]: %v", startHeat.CpuHeat)
	}
	if tickHeat.CpuHeat < 0.15 || tickHeat.CpuHeat > 1.0 {
		t.Fatalf("Tick CpuHeat out of [0.15, 1.0]: %v", tickHeat.CpuHeat)
	}
	if startHeat.CpuHeat <= tickHeat.CpuHeat {
		t.Fatalf("expected hotter Start (%.3f) > Tick (%.3f)", startHeat.CpuHeat, tickHeat.CpuHeat)
	}

	foundEdge := false
	for _, ep := range batch.EdgePulses {
		if ep.EdgeID == "pkg/engine.Start->pkg/engine.(*Worker).Tick:call" {
			foundEdge = true
			if ep.Intensity <= 0 || ep.Intensity > 1.0 {
				t.Fatalf("unexpected edge intensity: %v", ep.Intensity)
			}
		}
	}
	if !foundEdge {
		t.Fatalf("expected derived edge pulse between Start and Tick, got %+v", batch.EdgePulses)
	}
}
