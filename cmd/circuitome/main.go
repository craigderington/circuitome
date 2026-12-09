package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/circuitome/circuitome/internal/ast"
	"github.com/circuitome/circuitome/internal/server"
	"github.com/circuitome/circuitome/internal/telemetry"
	"github.com/circuitome/circuitome/internal/tui"
	"github.com/circuitome/circuitome/pkg/graph"
	"github.com/circuitome/circuitome/web"
)

const version = "0.3.0"

func main() {
	if len(os.Args) < 2 {
		if err := runInteractive(nil); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	switch os.Args[1] {
	case "version", "--version", "-v":
		fmt.Printf("circuitome %s\n", version)
	case "help", "--help", "-h":
		printUsage()
	case "analyze":
		if err := runAnalyze(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "analyze error: %v\n", err)
			os.Exit(1)
		}
	case "serve":
		if err := runServe(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "serve error: %v\n", err)
			os.Exit(1)
		}
	case "tui":
		if err := runTUI(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "tui error: %v\n", err)
			os.Exit(1)
		}
	case "run":
		if err := runTraceCommand(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "run error: %v\n", err)
			os.Exit(1)
		}
	case "ebpf":
		if err := runEBPFCommand(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "ebpf error: %v\n", err)
			os.Exit(1)
		}
	default:
		if strings.HasPrefix(os.Args[1], "-") {
			if err := runInteractive(os.Args[1:]); err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				os.Exit(1)
			}
			return
		}
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println(`circuitome — The Living Connectome of Your Codebase

Usage:
  circuitome [--repo .] [--port 7777] [--demo] [--nvim-socket <sock>]
      Start local server + Bubbletea TUI cockpit in-process

  circuitome analyze [path] [--json]
      Analyze Go, C, TypeScript, Python, and Rust code into a deterministic 3D city topology

  circuitome serve [--repo .] [--port 7777] [--demo] [--seed 42] [--otlp-addr :4318] [--ebpf-binary <path>] [--nvim-socket <sock>] [--no-watch]
      Serve embedded WebGL2 3D viewport, HTTP API, and WebSocket telemetry hub

  circuitome tui [--host 127.0.0.1] [--port 7777]
      Attach Bubbletea TUI cockpit to a running Circuitome server

  circuitome run [--repo .] [--port 7777] [--loop=true] [--nvim-socket <sock>] -- <cmd...>
      Execute a Go command/test suite and stream profiled runtime pulses to the 3D city

  circuitome ebpf --binary <path> [--pid <pid>] [--max-probes 128] [--hz 20] [--dry-run] [--repo .] [--port 7777]
      Attach Linux eBPF uprobes to an ELF binary (Go/C/Rust) and stream live call pulses

  circuitome version
      Print version information`)
}

func runAnalyze(args []string) error {
	var flags, positional []string
	for _, a := range args {
		if len(a) > 0 && a[0] == '-' {
			flags = append(flags, a)
		} else {
			positional = append(positional, a)
		}
	}

	fsFlags := flag.NewFlagSet("analyze", flag.ContinueOnError)
	asJSON := fsFlags.Bool("json", false, "output topology snapshot as JSON")
	if err := fsFlags.Parse(flags); err != nil {
		return err
	}

	target := "."
	if len(positional) > 0 {
		target = positional[0]
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return fmt.Errorf("resolve path: %w", err)
	}

	engine := ast.DefaultEngine()
	snap, err := engine.AnalyzeRepo(absTarget, 1)
	if err != nil {
		return err
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(snap)
	}

	fmt.Printf("Circuitome analyzed %s: %d districts, %d nodes, %d edges\n",
		snap.RepoRoot, len(snap.Districts), len(snap.Nodes), len(snap.Edges))
	return nil
}

type serveOptions struct {
	repo          string
	host          string
	port          int
	demo          bool
	seed          int64
	hz            int
	otlpAddr      string
	ebpfBinary    string
	ebpfPID       int
	ebpfMaxProbes int
	nvimSocket    string
	noWatch       bool
}

func bindServeFlags(fs *flag.FlagSet, opts *serveOptions) {
	fs.StringVar(&opts.repo, "repo", ".", "path to repository root")
	fs.StringVar(&opts.host, "host", "127.0.0.1", "HTTP/WebSocket bind host")
	fs.IntVar(&opts.port, "port", 7777, "HTTP/WebSocket server port")
	fs.BoolVar(&opts.demo, "demo", false, "enable synthetic telemetry demo driver")
	fs.Int64Var(&opts.seed, "seed", 42, "deterministic seed for --demo driver")
	fs.IntVar(&opts.hz, "hz", 20, "telemetry pulse frequency in Hz for --demo / eBPF")
	fs.StringVar(&opts.otlpAddr, "otlp-addr", ":4318", "OTLP HTTP JSON ingest listen address (empty to disable)")
	fs.StringVar(&opts.ebpfBinary, "ebpf-binary", "", "attach Linux eBPF uprobes to target ELF executable")
	fs.IntVar(&opts.ebpfPID, "ebpf-pid", 0, "optional PID filter for eBPF uprobes (0 = all processes)")
	fs.IntVar(&opts.ebpfMaxProbes, "ebpf-max-probes", telemetry.DefaultEBPFMaxProbes, "maximum ELF symbols to attach uprobes to")
	fs.StringVar(&opts.nvimSocket, "nvim-socket", "", "Neovim RPC socket path (defaults to $NVIM)")
	fs.BoolVar(&opts.noWatch, "no-watch", false, "disable fsnotify file watcher")
}

func collectorModeForOptions(opts serveOptions) string {
	switch {
	case opts.ebpfBinary != "":
		return "EBPF"
	case opts.demo:
		return "DEMO"
	case opts.otlpAddr != "":
		return "OTLP"
	default:
		return "LIVE"
	}
}

func buildServer(opts serveOptions, collectorMode string) (*server.Server, *telemetry.RingBuffer, string, error) {
	absRepo, err := filepath.Abs(opts.repo)
	if err != nil {
		return nil, nil, "", fmt.Errorf("resolve repo: %w", err)
	}

	engine := ast.DefaultEngine()
	snap, err := engine.AnalyzeRepo(absRepo, 1)
	if err != nil {
		return nil, nil, "", fmt.Errorf("initial analysis: %w", err)
	}

	distFS, err := web.DistFS()
	if err != nil {
		return nil, nil, "", fmt.Errorf("load embedded web/dist: %w", err)
	}

	ringBuf := telemetry.NewRingBuffer(telemetry.DefaultRingCapacity)
	addr := fmt.Sprintf("%s:%d", opts.host, opts.port)

	srv := server.New(server.Config{
		RepoRoot:        absRepo,
		Addr:            addr,
		NvimSocket:      opts.nvimSocket,
		CollectorMode:   collectorMode,
		StaticFS:        distFS,
		InitialTopology: snap,
		Reanalyze:       engine.AnalyzeRepo,
		History:         ringBuf,
		WatchEnabled:    !opts.noWatch,
	})
	return srv, ringBuf, absRepo, nil
}

func startCollectors(ctx context.Context, srv *server.Server, opts serveOptions) {
	if opts.ebpfBinary != "" {
		collector := telemetry.NewEBPFCollectorWithOptions(telemetry.EBPFOptions{
			BinaryPath: opts.ebpfBinary,
			PID:        opts.ebpfPID,
			Hz:         opts.hz,
			MaxProbes:  opts.ebpfMaxProbes,
		}, srv.Topology)
		go func() {
			if err := collector.Start(ctx, srv.PublishPulse); err != nil && !errors.Is(err, context.Canceled) {
				fmt.Fprintf(os.Stderr, "ebpf collector (%s): %v\n", opts.ebpfBinary, err)
			}
		}()
		return
	}

	if opts.demo {
		driver := telemetry.NewDemoDriver(srv.Topology, opts.seed, opts.hz)
		go func() {
			if err := driver.Start(ctx, srv.PublishPulse); err != nil && !errors.Is(err, context.Canceled) {
				fmt.Fprintf(os.Stderr, "demo driver stopped: %v\n", err)
			}
		}()
		return
	}

	if opts.otlpAddr != "" {
		otlp := telemetry.NewOTLPCollector(opts.otlpAddr, srv.Topology)
		go func() {
			if err := otlp.Start(ctx, srv.PublishPulse); err != nil && !errors.Is(err, context.Canceled) {
				fmt.Fprintf(os.Stderr, "otlp collector (%s): %v\n", opts.otlpAddr, err)
			}
		}()
	}
}

func runServe(args []string) error {
	var opts serveOptions
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	bindServeFlags(fs, &opts)
	if err := fs.Parse(args); err != nil {
		return err
	}

	mode := collectorModeForOptions(opts)
	srv, _, absRepo, err := buildServer(opts, mode)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	startCollectors(ctx, srv, opts)

	snap := srv.Topology()
	fmt.Printf("Circuitome %s [%s] — %s (%d districts, %d nodes, %d edges)\n",
		version, mode, absRepo, len(snap.Districts), len(snap.Nodes), len(snap.Edges))
	fmt.Printf("3D Viewport: http://%s:%d\n", opts.host, opts.port)
	if mode == "OTLP" && opts.otlpAddr != "" {
		fmt.Printf("OTLP Ingest: http://127.0.0.1%s/v1/traces\n", opts.otlpAddr)
	}
	if mode == "EBPF" {
		fmt.Printf("eBPF Target: %s (pid=%d, maxProbes=%d)\n", opts.ebpfBinary, opts.ebpfPID, opts.ebpfMaxProbes)
	}

	return srv.Start(ctx)
}

func runEBPFCommand(args []string) error {
	var opts serveOptions
	fs := flag.NewFlagSet("ebpf", flag.ContinueOnError)
	bindServeFlags(fs, &opts)
	binaryFlag := fs.String("binary", "", "path to target ELF executable (Go, C, or Rust)")
	pidFlag := fs.Int("pid", 0, "optional PID to restrict uprobes to (0 = all processes)")
	maxProbesFlag := fs.Int("max-probes", telemetry.DefaultEBPFMaxProbes, "maximum ELF symbols to attach uprobes to")
	dryRun := fs.Bool("dry-run", false, "resolve ELF symbols against topology and print probe plan without attaching")
	if err := fs.Parse(args); err != nil {
		return err
	}

	binPath := *binaryFlag
	if binPath == "" {
		binPath = opts.ebpfBinary
	}
	if binPath == "" && fs.NArg() > 0 {
		binPath = fs.Arg(0)
	}
	if binPath == "" {
		return errors.New("missing --binary <path> (example: circuitome ebpf --binary ./bin/myapp --repo .)")
	}
	absBin, err := filepath.Abs(binPath)
	if err != nil {
		return fmt.Errorf("resolve binary: %w", err)
	}

	pid := *pidFlag
	if pid == 0 {
		pid = opts.ebpfPID
	}
	maxProbes := *maxProbesFlag
	if maxProbes <= 0 {
		maxProbes = opts.ebpfMaxProbes
	}

	srv, _, absRepo, err := buildServer(opts, "EBPF")
	if err != nil {
		return err
	}

	collector := telemetry.NewEBPFCollectorWithOptions(telemetry.EBPFOptions{
		BinaryPath: absBin,
		PID:        pid,
		Hz:         opts.hz,
		MaxProbes:  maxProbes,
	}, srv.Topology)

	probes, err := collector.ResolveProbes()
	if err != nil {
		return fmt.Errorf("resolve ELF symbols from %s: %w", absBin, err)
	}

	snap := srv.Topology()
	fmt.Printf("Circuitome %s [EBPF] — %s (%d districts, %d nodes, %d edges)\n",
		version, absRepo, len(snap.Districts), len(snap.Nodes), len(snap.Edges))
	fmt.Printf("Matched %d ELF uprobe targets in %s\n", len(probes), absBin)

	if *dryRun {
		limit := len(probes)
		if limit > 20 {
			limit = 20
		}
		for i := 0; i < limit; i++ {
			p := probes[i]
			fmt.Printf("  [%03d] 0x%x  %-48s -> %s\n", i, p.Address, p.ELFSymbol, p.NodeID)
		}
		if len(probes) > limit {
			fmt.Printf("  ... and %d more symbols\n", len(probes)-limit)
		}
		return nil
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srvErr := make(chan error, 1)
	go func() {
		srvErr <- srv.Start(ctx)
	}()

	addr := fmt.Sprintf("%s:%d", opts.host, opts.port)
	if err := waitForPort(ctx, addr, 3*time.Second); err != nil {
		return fmt.Errorf("server failed to start on %s: %w", addr, err)
	}
	fmt.Printf("3D Viewport: http://%s\n", addr)

	ebpfErr := collector.Start(ctx, srv.PublishPulse)
	stop()
	<-srvErr
	return ebpfErr
}

func runTUI(args []string) error {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	host := fs.String("host", "127.0.0.1", "Circuitome server host")
	port := fs.Int("port", 7777, "Circuitome server port")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	wsURL := fmt.Sprintf("ws://%s:%d/ws", *host, *port)
	webURL := fmt.Sprintf("http://%s:%d", *host, *port)
	return tui.Run(ctx, wsURL, webURL)
}

func runInteractive(args []string) error {
	var opts serveOptions
	fs := flag.NewFlagSet("circuitome", flag.ContinueOnError)
	bindServeFlags(fs, &opts)
	if err := fs.Parse(args); err != nil {
		return err
	}

	mode := collectorModeForOptions(opts)
	srv, _, _, err := buildServer(opts, mode)
	if err != nil {
		return err
	}
	// Suppress stderr log lines from NvimBridge while Bubbletea owns the terminal.
	srv.Nvim().SetLogger(func(string, ...any) {})

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	startCollectors(ctx, srv, opts)

	srvErr := make(chan error, 1)
	go func() {
		srvErr <- srv.Start(ctx)
	}()

	addr := fmt.Sprintf("%s:%d", opts.host, opts.port)
	if err := waitForPort(ctx, addr, 3*time.Second); err != nil {
		select {
		case sErr := <-srvErr:
			return sErr
		default:
			return fmt.Errorf("server failed to start on %s: %w", addr, err)
		}
	}

	wsURL := fmt.Sprintf("ws://%s/ws", addr)
	webURL := fmt.Sprintf("http://%s", addr)
	err = tui.Run(ctx, wsURL, webURL)
	cancel()
	<-srvErr
	return err
}

func runTraceCommand(args []string) error {
	var flagArgs, cmdArgs []string
	splitIdx := -1
	for i, a := range args {
		if a == "--" {
			splitIdx = i
			break
		}
	}
	if splitIdx >= 0 {
		flagArgs = args[:splitIdx]
		cmdArgs = args[splitIdx+1:]
	} else {
		flagArgs = args
	}

	var opts serveOptions
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	bindServeFlags(fs, &opts)
	keepServing := fs.Bool("serve", true, "keep HTTP/WS server alive after command finishes")
	loopReplay := fs.Bool("loop", true, "continuously replay captured trace frames while serving")
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	if len(cmdArgs) == 0 {
		cmdArgs = fs.Args()
	}
	if len(cmdArgs) == 0 {
		return errors.New("missing command after `--` (example: circuitome run -- go test ./...)")
	}

	srv, _, absRepo, err := buildServer(opts, "GO-TRACE")
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srvErr := make(chan error, 1)
	go func() {
		srvErr <- srv.Start(ctx)
	}()

	addr := fmt.Sprintf("%s:%d", opts.host, opts.port)
	if err := waitForPort(ctx, addr, 3*time.Second); err != nil {
		return fmt.Errorf("server failed to start on %s: %w", addr, err)
	}

	fmt.Printf("Circuitome [GO-TRACE] viewport: http://%s\n", addr)
	fmt.Printf("Running: %s\n", strings.Join(cmdArgs, " "))

	var (
		capMu    sync.Mutex
		captured []graph.RuntimePulseBatch
		nodeSet  = make(map[string]struct{})
		edgeSet  = make(map[string]struct{})
	)
	recordAndPublish := func(batch graph.RuntimePulseBatch) {
		capMu.Lock()
		captured = append(captured, batch)
		for id := range batch.NodeHeat {
			nodeSet[id] = struct{}{}
		}
		for _, ep := range batch.EdgePulses {
			edgeSet[ep.EdgeID] = struct{}{}
		}
		capMu.Unlock()
		srv.PublishPulse(batch)
	}

	runner := telemetry.NewGoRunner(absRepo, cmdArgs, srv.Topology)
	runErr := runner.Start(ctx, recordAndPublish)

	capMu.Lock()
	frames := make([]graph.RuntimePulseBatch, len(captured))
	copy(frames, captured)
	nNodes := len(nodeSet)
	nEdges := len(edgeSet)
	capMu.Unlock()

	if runErr != nil {
		fmt.Fprintf(os.Stderr, "runner finished with error: %v\n", runErr)
	}
	fmt.Printf("Trace capture complete — %d symbols illuminated, %d conduit edges active across %d frames.\n",
		nNodes, nEdges, len(frames))

	if !*keepServing {
		stop()
		<-srvErr
		return runErr
	}

	if *loopReplay && len(frames) > 0 {
		fmt.Printf("Replaying captured trace in a loop at http://%s (Space in browser to pause/scrub, Ctrl+C to exit)\n", addr)
		go replayCapturedFrames(ctx, srv, frames)
	} else {
		fmt.Printf("Press Ctrl+C to stop serving http://%s\n", addr)
	}

	<-ctx.Done()
	<-srvErr
	return runErr
}

func replayCapturedFrames(ctx context.Context, srv *server.Server, frames []graph.RuntimePulseBatch) {
	const frameInterval = 90 * time.Millisecond
	const cyclePause = 1200 * time.Millisecond

	idx := 0
	ticker := time.NewTicker(frameInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if srv.Status().Paused {
				continue
			}
			f := frames[idx]
			f.TimestampMs = time.Now().UnixMilli()
			srv.PublishPulse(f)
			idx++
			if idx >= len(frames) {
				idx = 0
				timer := time.NewTimer(cyclePause)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		}
	}
}

func waitForPort(ctx context.Context, addr string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return fmt.Errorf("timed out waiting for %s", addr)
}
