//go:build linux

package telemetry

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/asm"
	"github.com/cilium/ebpf/link"
	"github.com/cilium/ebpf/rlimit"

	"github.com/circuitome/circuitome/pkg/graph"
)

const ebpfPermissionHint = "eBPF uprobe attachment requires CAP_BPF + CAP_PERFMON (run with sudo or: sudo setcap cap_bpf,cap_perfmon,cap_sys_resource=ep ./bin/circuitome)"

// EBPFCollector attaches Linux kernel uprobes to ELF function symbols in a
// target Go, C, or Rust binary, counts per-CPU invocations inside a lock-free
// eBPF PerCPUArray map, and streams RuntimePulseBatch frames at a fixed rate.
type EBPFCollector struct {
	opts EBPFOptions
	topo TopologySource
}

// NewEBPFCollector constructs an EBPFCollector targeting targetBinary with
// default polling frequency (20 Hz) and probe cap (128).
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
// TopologySnapshot and returns the deterministic list of probes that would be
// attached on Start.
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

// buildCounterProgram assembles an eBPF uprobe program that increments the
// per-CPU uint64 counter stored in mapFD at index symIdx.
//
// When useCookie is true (Linux 5.15+), symIdx is loaded from the uprobe attach
// cookie via bpf_get_attach_cookie(), enabling a single shared program across
// all uprobes. When useCookie is false, constIndex is embedded directly as a
// constant fallback for older kernels.
func buildCounterProgram(mapFD int, useCookie bool, constIndex uint32) asm.Instructions {
	var loadKey asm.Instruction
	if useCookie {
		loadKey = asm.FnGetAttachCookie.Call()
	} else {
		loadKey = asm.Mov.Imm(asm.R0, int32(constIndex))
	}

	return asm.Instructions{
		loadKey,
		asm.StoreMem(asm.RFP, -4, asm.R0, asm.Word),
		asm.LoadMapPtr(asm.R1, mapFD),
		asm.Mov.Reg(asm.R2, asm.RFP),
		asm.Add.Imm(asm.R2, -4),
		asm.FnMapLookupElem.Call(),
		asm.JEq.Imm(asm.R0, 0, "exit"),
		asm.LoadMem(asm.R1, asm.R0, 0, asm.DWord),
		asm.Add.Imm(asm.R1, 1),
		asm.StoreMem(asm.R0, 0, asm.R1, asm.DWord),
		asm.Mov.Imm(asm.R0, 0).WithSymbol("exit"),
		asm.Return(),
	}
}

// Start resolves ELF symbols, loads the per-CPU counter map and uprobe
// program(s), attaches uprobes to the target binary, and polls counters at
// opts.Hz until ctx is canceled.
func (e *EBPFCollector) Start(ctx context.Context, emit func(graph.RuntimePulseBatch)) error {
	if strings.TrimSpace(e.opts.BinaryPath) == "" {
		return errors.New("ebpf: target binary path must not be empty")
	}

	var topo graph.TopologySnapshot
	if e.topo != nil {
		topo = e.topo()
	}

	probes, err := ResolveELFSymbols(e.opts.BinaryPath, topo, e.opts.MaxProbes)
	if err != nil {
		return err
	}
	if len(probes) == 0 {
		return fmt.Errorf("ebpf: no matching ELF function symbols found in %q", e.opts.BinaryPath)
	}

	// Best-effort memlock removal for kernels < 5.11; non-fatal if already
	// unlimited or unprivileged (ebpf.NewMap will report permission failure).
	_ = rlimit.RemoveMemlock()

	counterMap, err := ebpf.NewMap(&ebpf.MapSpec{
		Name:       "carto_uprobe_cnt",
		Type:       ebpf.PerCPUArray,
		KeySize:    4,
		ValueSize:  8,
		MaxEntries: uint32(len(probes)),
	})
	if err != nil {
		return wrapEBPFErr("create PerCPUArray map", err)
	}
	defer counterMap.Close()

	ex, err := link.OpenExecutable(e.opts.BinaryPath)
	if err != nil {
		return wrapEBPFErr("open executable", err)
	}

	links, progs, err := e.attachProbes(ex, counterMap.FD(), probes)
	defer func() {
		for _, l := range links {
			_ = l.Close()
		}
		for _, p := range progs {
			_ = p.Close()
		}
	}()
	if err != nil {
		return err
	}

	numCPUs, cpuErr := ebpf.PossibleCPU()
	var perCPU []uint64
	if cpuErr == nil && numCPUs > 0 {
		perCPU = make([]uint64, numCPUs)
	}

	prev := make([]uint64, len(probes))
	curr := make([]uint64, len(probes))

	hz := e.opts.Hz
	if hz <= 0 {
		hz = DefaultEBPFHz
	}
	interval := time.Second / time.Duration(hz)
	if interval <= 0 {
		interval = 50 * time.Millisecond
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	lastTick := time.Now()
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-ticker.C:
			dtSec := now.Sub(lastTick).Seconds()
			lastTick = now

			for i := range probes {
				key := uint32(i)
				if lookupErr := counterMap.Lookup(key, &perCPU); lookupErr != nil {
					continue
				}
				var sum uint64
				for _, v := range perCPU {
					sum += v
				}
				curr[i] = sum
			}

			if e.topo != nil {
				topo = e.topo()
			}
			batch := BuildDeltaPulseBatch(probes, prev, curr, dtSec, topo, now.UnixMilli())
			copy(prev, curr)

			if emit != nil && (len(batch.NodeHeat) > 0 || len(batch.EdgePulses) > 0) {
				emit(batch)
			}
		}
	}
}

func (e *EBPFCollector) attachProbes(
	ex *link.Executable,
	mapFD int,
	probes []ResolvedProbe,
) ([]link.Link, []*ebpf.Program, error) {
	// Fast path (Linux 5.15+): load one shared program using bpf_get_attach_cookie().
	sharedProg, err := ebpf.NewProgram(&ebpf.ProgramSpec{
		Name:         "carto_uprobe_cnt",
		Type:         ebpf.Kprobe,
		License:      "Dual MIT/GPL",
		Instructions: buildCounterProgram(mapFD, true, 0),
	})
	if err != nil && isPermissionErr(err) {
		return nil, nil, wrapEBPFErr("load uprobe program", err)
	}

	if err == nil {
		links, attachErr := e.attachWithCookieProgram(ex, sharedProg, probes)
		if attachErr == nil {
			return links, []*ebpf.Program{sharedProg}, nil
		}
		_ = sharedProg.Close()
		if isPermissionErr(attachErr) {
			return nil, nil, wrapEBPFErr("attach uprobe", attachErr)
		}
		// Kernel rejected attach cookie (e.g. older kernel < 5.15); fall back
		// cleanly to per-probe constant index programs below.
	}

	// Fallback path: one tiny constant-index program per probe.
	links := make([]link.Link, 0, len(probes))
	progs := make([]*ebpf.Program, 0, len(probes))
	var firstErr error

	for i, p := range probes {
		prog, progErr := ebpf.NewProgram(&ebpf.ProgramSpec{
			Name:         fmt.Sprintf("carto_up_%d", i),
			Type:         ebpf.Kprobe,
			License:      "Dual MIT/GPL",
			Instructions: buildCounterProgram(mapFD, false, uint32(i)),
		})
		if progErr != nil {
			if isPermissionErr(progErr) {
				return links, progs, wrapEBPFErr("load uprobe program", progErr)
			}
			if firstErr == nil {
				firstErr = progErr
			}
			continue
		}

		lnk, linkErr := attachSingleUprobe(ex, p, prog, e.opts.PID, 0, false)
		if linkErr != nil {
			_ = prog.Close()
			if isPermissionErr(linkErr) {
				return links, progs, wrapEBPFErr("attach uprobe", linkErr)
			}
			if firstErr == nil {
				firstErr = linkErr
			}
			continue
		}

		progs = append(progs, prog)
		links = append(links, lnk)
	}

	if len(links) == 0 {
		if firstErr == nil {
			firstErr = errors.New("no uprobes could be attached")
		}
		return nil, progs, wrapEBPFErr("attach uprobes", firstErr)
	}
	return links, progs, nil
}

func (e *EBPFCollector) attachWithCookieProgram(
	ex *link.Executable,
	prog *ebpf.Program,
	probes []ResolvedProbe,
) ([]link.Link, error) {
	links := make([]link.Link, 0, len(probes))
	var firstErr error

	for i, p := range probes {
		lnk, err := attachSingleUprobe(ex, p, prog, e.opts.PID, uint64(i), true)
		if err != nil {
			if isPermissionErr(err) {
				for _, l := range links {
					_ = l.Close()
				}
				return nil, err
			}
			// If the very first attach fails with an unsupported-cookie error,
			// abort immediately so caller falls back to constant-index programs.
			if i == 0 && (errors.Is(err, link.ErrNotSupported) || errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.EINVAL)) {
				return nil, err
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		links = append(links, lnk)
	}

	if len(links) == 0 {
		if firstErr == nil {
			firstErr = errors.New("no uprobes could be attached")
		}
		return nil, firstErr
	}
	return links, nil
}

func attachSingleUprobe(
	ex *link.Executable,
	p ResolvedProbe,
	prog *ebpf.Program,
	pid int,
	cookie uint64,
	useCookie bool,
) (link.Link, error) {
	opts := &link.UprobeOptions{
		PID: pid,
	}
	if useCookie {
		opts.Cookie = cookie
	}
	if p.Address > 0 {
		opts.Address = p.Address
		return ex.Uprobe("", prog, opts)
	}
	return ex.Uprobe(p.ELFSymbol, prog, opts)
}

func isPermissionErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) || errors.Is(err, os.ErrPermission) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "operation not permitted") || strings.Contains(msg, "permission denied")
}

func wrapEBPFErr(op string, err error) error {
	if isPermissionErr(err) {
		return fmt.Errorf("%w: %s: %s (%v)", ErrEBPFPermission, op, ebpfPermissionHint, err)
	}
	return fmt.Errorf("ebpf %s: %w", op, err)
}
