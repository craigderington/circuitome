package telemetry

import (
	"context"
	"errors"

	"github.com/cartograph/cartograph/pkg/graph"
)

// ErrEBPFUnsupported is returned by EBPFCollector.Start until Phase 2 Linux
// uprobe/kprobe instrumentation is implemented.
var ErrEBPFUnsupported = errors.New("ebpf collector is not yet supported: Phase 2 Linux uprobe integration required")

// EBPFCollector is a Phase 2 collector stub implementing Collector for future
// Linux eBPF uprobe function-entry/return tracing.
//
// Planned Phase 2 architecture:
//   - Attach uprobes/uretprobes to ELF symbols resolved from the target binary's
//     DWARF/symtab tables (filtered to SymbolNodes in TopologySnapshot).
//   - Aggregate per-CPU call counts, latency histograms, and stack parent->child
//     transitions inside BPF ringbuf maps at 20 Hz.
//   - Stream zero-overhead RuntimePulseBatch frames without recompiling the
//     instrumented Go, C, or Rust binary.
type EBPFCollector struct {
	targetBinary string
	topo         TopologySource
}

// NewEBPFCollector constructs an EBPFCollector stub targeting targetBinary.
func NewEBPFCollector(targetBinary string, topo TopologySource) *EBPFCollector {
	return &EBPFCollector{
		targetBinary: targetBinary,
		topo:         topo,
	}
}

// Name returns the canonical collector identifier shown in the TUI and HUD.
func (e *EBPFCollector) Name() string {
	return "EBPF"
}

// Start always returns ErrEBPFUnsupported in Phase 1.
func (e *EBPFCollector) Start(ctx context.Context, emit func(graph.RuntimePulseBatch)) error {
	_ = ctx
	_ = emit
	return ErrEBPFUnsupported
}
