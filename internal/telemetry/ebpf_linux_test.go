//go:build linux

package telemetry

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cilium/ebpf/asm"

	"github.com/circuitome/circuitome/pkg/graph"
)

func selfTelemetryTopology() graph.TopologySnapshot {
	return graph.TopologySnapshot{
		SchemaVersion: graph.SchemaVersion,
		RepoRoot:      "/workspace/circuitome",
		Districts: []graph.District{
			{ID: "internal/telemetry", Name: "telemetry", Path: "internal/telemetry"},
		},
		Nodes: []graph.SymbolNode{
			{
				ID:         "internal/telemetry.RingBuffer.Push",
				Name:       "RingBuffer.Push",
				Kind:       graph.SymbolMethod,
				Lang:       "go",
				File:       "internal/telemetry/ringbuf.go",
				DistrictID: "internal/telemetry",
				Metrics:    graph.SymbolMetrics{FanIn: 6, FanOut: 2, Complexity: 5},
			},
			{
				ID:         "internal/telemetry.DemoDriver.NextBatch",
				Name:       "DemoDriver.NextBatch",
				Kind:       graph.SymbolMethod,
				Lang:       "go",
				File:       "internal/telemetry/demo.go",
				DistrictID: "internal/telemetry",
				Metrics:    graph.SymbolMetrics{FanIn: 4, FanOut: 5, Complexity: 11},
			},
			{
				ID:         "internal/telemetry.ParsePprofTop",
				Name:       "ParsePprofTop",
				Kind:       graph.SymbolFunc,
				Lang:       "go",
				File:       "internal/telemetry/gorunner.go",
				DistrictID: "internal/telemetry",
				Metrics:    graph.SymbolMetrics{FanIn: 3, FanOut: 4, Complexity: 9},
			},
		},
	}
}

func TestResolveELFSymbolsAgainstProcSelfExe(t *testing.T) {
	topo := selfTelemetryTopology()

	probes, err := ResolveELFSymbols("/proc/self/exe", topo, 128)
	if err != nil {
		t.Fatalf("ResolveELFSymbols(/proc/self/exe) failed: %v", err)
	}
	if len(probes) != 3 {
		t.Fatalf("expected 3 matched telemetry probes in /proc/self/exe, got %d: %+v", len(probes), probes)
	}

	// Verify deterministic sorted order and valid ELF addresses/symbols.
	wantIDs := []string{
		"internal/telemetry.DemoDriver.NextBatch",
		"internal/telemetry.ParsePprofTop",
		"internal/telemetry.RingBuffer.Push",
	}
	for i, wantID := range wantIDs {
		p := probes[i]
		if p.NodeID != wantID {
			t.Fatalf("probes[%d].NodeID = %q, want %q (all=%+v)", i, p.NodeID, wantID, probes)
		}
		if p.ELFSymbol == "" {
			t.Fatalf("probes[%d] has empty ELFSymbol", i)
		}
		if p.Address == 0 {
			t.Fatalf("probes[%d] (%s) has zero Address", i, p.ELFSymbol)
		}
	}

	// Verify collector.ResolveProbes() agrees and respects MaxProbes prioritization.
	c := NewEBPFCollectorWithOptions(EBPFOptions{
		BinaryPath: "/proc/self/exe",
		MaxProbes:  2,
	}, func() graph.TopologySnapshot { return topo })

	capped, err := c.ResolveProbes()
	if err != nil {
		t.Fatalf("ResolveProbes() failed: %v", err)
	}
	if len(capped) != 2 {
		t.Fatalf("expected 2 probes with MaxProbes=2, got %d: %+v", len(capped), capped)
	}
	// Priorities: NextBatch = 20, ParsePprofTop = 16, RingBuffer.Push = 13.
	if capped[0].NodeID != "internal/telemetry.DemoDriver.NextBatch" ||
		capped[1].NodeID != "internal/telemetry.ParsePprofTop" {
		t.Fatalf("unexpected priority selection: %+v", capped)
	}
}

func TestBuildCounterProgram(t *testing.T) {
	for _, useCookie := range []bool{true, false} {
		insns := buildCounterProgram(7, useCookie, 42)
		if len(insns) < 10 {
			t.Fatalf("buildCounterProgram(useCookie=%v) returned too few instructions: %d", useCookie, len(insns))
		}

		var sawCookie, sawMapLookup, sawExit bool
		for _, ins := range insns {
			if ins.OpCode.JumpOp() == asm.Call {
				switch asm.BuiltinFunc(ins.Constant) {
				case asm.FnGetAttachCookie:
					sawCookie = true
				case asm.FnMapLookupElem:
					sawMapLookup = true
				}
			}
			if ins.OpCode.JumpOp() == asm.Exit {
				sawExit = true
			}
		}

		if useCookie && !sawCookie {
			t.Fatal("expected FnGetAttachCookie call when useCookie=true")
		}
		if !useCookie && sawCookie {
			t.Fatal("did not expect FnGetAttachCookie call when useCookie=false")
		}
		if !sawMapLookup {
			t.Fatalf("expected FnMapLookupElem call (useCookie=%v)", useCookie)
		}
		if !sawExit {
			t.Fatalf("expected Exit instruction (useCookie=%v)", useCookie)
		}
	}
}

func TestEBPFCollectorStartMissingAndSelfBinary(t *testing.T) {
	topo := selfTelemetryTopology()

	// 1. Missing binary returns a clear error.
	missing := NewEBPFCollector("/nonexistent/circuitome/ebpf-binary", func() graph.TopologySnapshot { return topo })
	if err := missing.Start(context.Background(), nil); err == nil {
		t.Fatal("expected error for missing binary")
	}

	// 2. Empty binary path returns a clear error.
	empty := NewEBPFCollector("", func() graph.TopologySnapshot { return topo })
	if err := empty.Start(context.Background(), nil); err == nil {
		t.Fatal("expected error for empty binary path")
	}

	// 3. Real /proc/self/exe: either attaches & cleanly exits on cancel (if privileged)
	// or cleanly returns ErrEBPFPermission (when running unprivileged) without panicking.
	selfCollector := NewEBPFCollectorWithOptions(EBPFOptions{
		BinaryPath: "/proc/self/exe",
		Hz:         20,
		MaxProbes:  3,
	}, func() graph.TopologySnapshot { return topo })

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	err := selfCollector.Start(ctx, func(graph.RuntimePulseBatch) {})
	if err != nil && !errors.Is(err, ErrEBPFPermission) {
		t.Fatalf("EBPFCollector.Start(/proc/self/exe) returned unexpected error: %v (want nil or ErrEBPFPermission)", err)
	}
}
