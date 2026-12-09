//go:build !linux

package telemetry

import (
	"context"
	"errors"
	"strings"

	"github.com/circuitome/circuitome/pkg/graph"
)

// EBPFCollector is only supported on Linux; on other operating systems it
// preserves the Collector interface and ELF symbol inspection helpers while
// returning ErrEBPFUnsupported from Start.
type EBPFCollector struct {
	opts EBPFOptions
	topo TopologySource
}

// NewEBPFCollector constructs an EBPFCollector targeting targetBinary.
func NewEBPFCollector(targetBinary string, topo TopologySource) *EBPFCollector {
	return NewEBPFCollectorWithOptions(EBPFOptions{
		BinaryPath: targetBinary,
	}, topo)
}

// NewEBPFCollectorWithOptions constructs an EBPFCollector with explicit options.
func NewEBPFCollectorWithOptions(opts EBPFOptions, topo TopologySource) *EBPFCollector {
	return &EBPFCollector{
		opts: opts.normalized(),
		topo: topo,
	}
}

// Name returns the canonical collector identifier shown in the TUI and HUD.
func (e *EBPFCollector) Name() string {
	return "EBPF"
}

// ResolveProbes inspects the configured target ELF binary against the current
// TopologySnapshot using pure-Go debug/elf.
func (e *EBPFCollector) ResolveProbes() ([]ResolvedProbe, error) {
	if strings.TrimSpace(e.opts.BinaryPath) == "" {
		return nil, errors.New("ebpf: target binary path must not be empty")
	}
	var topo graph.TopologySnapshot
	if e.topo != nil {
		topo = e.topo()
	}
	return ResolveELFSymbols(e.opts.BinaryPath, topo, e.opts.MaxProbes)
}

// Start always returns ErrEBPFUnsupported on non-Linux platforms.
func (e *EBPFCollector) Start(ctx context.Context, emit func(graph.RuntimePulseBatch)) error {
	_ = ctx
	_ = emit
	return ErrEBPFUnsupported
}
