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

	"github.com/cartograph/cartograph/internal/ast"
	"github.com/cartograph/cartograph/internal/server"
	"github.com/cartograph/cartograph/internal/telemetry"
	"github.com/cartograph/cartograph/internal/tui"
	"github.com/cartograph/cartograph/pkg/graph"
	"github.com/cartograph/cartograph/web"
)

const version = "0.2.0"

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
		fmt.Printf("cartograph %s\n", version)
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
	fmt.Println(`cartograph — Living Codebase Cartography

Usage:
  cartograph [--repo .] [--port 7777] [--demo] [--nvim-socket <sock>]
      Start local server + Bubbletea TUI cockpit in-process

  cartograph analyze [path] [--json]
      Analyze repository into deterministic 3D circuit-city topology

  cartograph serve [--repo .] [--port 7777] [--demo] [--seed 42] [--otlp-addr :4318] [--nvim-socket <sock>] [--no-watch]
      Serve embedded WebGL2 3D viewport, HTTP API, and WebSocket telemetry hub

  cartograph tui [--host 127.0.0.1] [--port 7777]
      Attach Bubbletea TUI cockpit to a running Cartograph server

  cartograph run [--repo .] [--port 7777] [--nvim-socket <sock>] -- <cmd...>
      Execute a Go command/test suite and stream profiled runtime pulses to the 3D city

  cartograph version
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

	fmt.Printf("Cartograph analyzed %s: %d districts, %d nodes, %d edges\n",
		snap.RepoRoot, len(snap.Districts), len(snap.Nodes), len(snap.Edges))
	return nil
}

type serveOptions struct {
	repo       string
	host       string
	port       int
	demo       bool
	seed       int64
	hz         int
	otlpAddr   string
	nvimSocket string
	noWatch    bool
}

func bindServeFlags(fs *flag.FlagSet, opts *serveOptions) {
	fs.StringVar(&opts.repo, "repo", ".", "path to repository root")
	fs.StringVar(&opts.host, "host", "127.0.0.1", "HTTP/WebSocket bind host")
	fs.IntVar(&opts.port, "port", 7777, "HTTP/WebSocket server port")
	fs.BoolVar(&opts.demo, "demo", false, "enable synthetic telemetry demo driver")
	fs.Int64Var(&opts.seed, "seed", 42, "deterministic seed for --demo driver")
	fs.IntVar(&opts.hz, "hz", 20, "telemetry pulse frequency in Hz for --demo driver")
	fs.StringVar(&opts.otlpAddr, "otlp-addr", ":4318", "OTLP HTTP JSON ingest listen address (empty to disable)")
	fs.StringVar(&opts.nvimSocket, "nvim-socket", "", "Neovim RPC socket path (defaults to $NVIM)")
	fs.BoolVar(&opts.noWatch, "no-watch", false, "disable fsnotify file watcher")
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

	mode := "LIVE"
	if opts.demo {
		mode = "DEMO"
	} else if opts.otlpAddr != "" {
		mode = "OTLP"
	}

	srv, _, absRepo, err := buildServer(opts, mode)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	startCollectors(ctx, srv, opts)

	snap := srv.Topology()
	fmt.Printf("Cartograph %s [%s] — %s (%d districts, %d nodes, %d edges)\n",
		version, mode, absRepo, len(snap.Districts), len(snap.Nodes), len(snap.Edges))
	fmt.Printf("3D Viewport: http://%s:%d\n", opts.host, opts.port)
	if !opts.demo && opts.otlpAddr != "" {
		fmt.Printf("OTLP Ingest: http://127.0.0.1%s/v1/traces\n", opts.otlpAddr)
	}

	return srv.Start(ctx)
}

func runTUI(args []string) error {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	host := fs.String("host", "127.0.0.1", "Cartograph server host")
	port := fs.Int("port", 7777, "Cartograph server port")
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
	fs := flag.NewFlagSet("cartograph", flag.ContinueOnError)
	bindServeFlags(fs, &opts)
	if err := fs.Parse(args); err != nil {
		return err
	}

	mode := "LIVE"
	if opts.demo {
		mode = "DEMO"
	} else if opts.otlpAddr != "" {
		mode = "OTLP"
	}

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
		return errors.New("missing command after `--` (example: cartograph run -- go test ./...)")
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

	fmt.Printf("Cartograph [GO-TRACE] viewport: http://%s\n", addr)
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
				// Brief cool-down so each test cascade reads distinctly.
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
