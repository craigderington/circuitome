package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gorilla/websocket"

	"github.com/circuitome/circuitome/pkg/graph"
)

type memHistory struct {
	mu      sync.RWMutex
	batches []graph.RuntimePulseBatch
}

func (m *memHistory) Push(b graph.RuntimePulseBatch) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.batches = append(m.batches, b)
}

func (m *memHistory) Slice(fromMs, toMs int64) []graph.RuntimePulseBatch {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []graph.RuntimePulseBatch
	for _, b := range m.batches {
		if b.TimestampMs >= fromMs && b.TimestampMs <= toMs {
			out = append(out, b)
		}
	}
	return out
}

func (m *memHistory) Seek(timestampMs int64) (graph.RuntimePulseBatch, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.batches) == 0 {
		return graph.RuntimePulseBatch{}, false
	}
	best := m.batches[0]
	bestDiff := abs64(best.TimestampMs - timestampMs)
	for _, b := range m.batches[1:] {
		if d := abs64(b.TimestampMs - timestampMs); d < bestDiff {
			best = b
			bestDiff = d
		}
	}
	return best, true
}

func (m *memHistory) Bounds() (int64, int64, int) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.batches) == 0 {
		return 0, 0, 0
	}
	return m.batches[0].TimestampMs, m.batches[len(m.batches)-1].TimestampMs, len(m.batches)
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func sampleTopology(repoRoot string) graph.TopologySnapshot {
	return graph.TopologySnapshot{
		SchemaVersion: graph.SchemaVersion,
		RepoRoot:      repoRoot,
		GeneratedAt:   time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Revision:      1,
		Districts: []graph.District{
			{ID: "pkg/core", Name: "core", Path: "pkg/core", Bounds: graph.Rect2D{X: 0, Z: 0, W: 10, D: 10}},
		},
		Nodes: []graph.SymbolNode{
			{
				ID:         "pkg/core.Handle",
				Name:       "Handle",
				Signature:  "func Handle(ctx context.Context) error",
				Kind:       graph.SymbolFunc,
				Lang:       "go",
				File:       "pkg/core/handler.go",
				StartLine:  42,
				EndLine:    68,
				DistrictID: "pkg/core",
				Metrics:    graph.SymbolMetrics{LOC: 26, Complexity: 5, FanIn: 2, FanOut: 1},
			},
		},
		Edges: []graph.CallEdge{},
	}
}

func TestNvimBridge_JumpAndSecurity(t *testing.T) {
	repo := t.TempDir()
	outside := t.TempDir()

	// Create a valid file inside repo and an outside file + symlink escape.
	targetDir := filepath.Join(repo, "pkg", "core")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	targetFile := filepath.Join(targetDir, "handler.go")
	if err := os.WriteFile(targetFile, []byte("package core\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(repo, "escape.go")
	if err := os.Symlink(outsideFile, escapeLink); err != nil {
		t.Fatal(err)
	}

	// Create a dummy socket file so os.Stat succeeds.
	sockFile := filepath.Join(t.TempDir(), "nvim.sock")
	if err := os.WriteFile(sockFile, []byte{}, 0o600); err != nil {
		t.Fatal(err)
	}

	var gotName string
	var gotArgs []string
	bridge := NewNvimBridge(repo, sockFile)
	bridge.SetCommandRunner(func(_ context.Context, name string, args ...string) ([]byte, error) {
		gotName = name
		gotArgs = append([]string(nil), args...)
		return nil, nil
	})

	// 1. Valid jump with line clamping (0 -> 1).
	res, err := bridge.Jump("pkg/core/handler.go", 0)
	if err != nil {
		t.Fatalf("expected valid jump, got error: %v", err)
	}
	if !res.OK || !res.Jumped || res.Line != 1 || res.File != "pkg/core/handler.go" {
		t.Fatalf("unexpected jump result: %+v", res)
	}
	if gotName != "nvim" || len(gotArgs) != 4 || gotArgs[0] != "--server" || gotArgs[1] != sockFile || gotArgs[2] != "--remote-send" {
		t.Fatalf("unexpected command invocation: %s %v", gotName, gotArgs)
	}
	if !strings.HasPrefix(gotArgs[3], "<Esc>:e +1 ") || !strings.HasSuffix(gotArgs[3], "handler.go<CR>zz") {
		t.Fatalf("unexpected remote-send payload: %q", gotArgs[3])
	}

	// 2. Reject lexical traversal (`..`).
	if _, err := bridge.Jump("../outside.go", 10); err == nil {
		t.Fatal("expected error for ../ path traversal")
	}

	// 3. Reject absolute path outside repo.
	if _, err := bridge.Jump(outsideFile, 10); err == nil {
		t.Fatal("expected error for absolute path outside repo")
	}

	// 4. Reject symlink escaping repoRoot.
	if _, err := bridge.Jump("escape.go", 10); err == nil {
		t.Fatal("expected error for symlink escaping repoRoot")
	}

	// 5. Fallback cleanly when socket does not exist.
	var logged string
	fallbackBridge := NewNvimBridge(repo, filepath.Join(t.TempDir(), "missing.sock"))
	fallbackBridge.SetLogger(func(format string, args ...any) {
		logged = format
	})
	res, err = fallbackBridge.Jump("pkg/core/handler.go", 15)
	if err != nil {
		t.Fatalf("expected clean fallback without error, got %v", err)
	}
	if !res.OK || res.Jumped || res.Line != 15 {
		t.Fatalf("unexpected fallback result: %+v", res)
	}
	if !strings.Contains(res.Message, "no active nvim socket") || logged == "" {
		t.Fatalf("expected fallback message and log, got msg=%q log=%q", res.Message, logged)
	}

	// 6. Auto-detect $NVIM when socketPath is empty.
	t.Setenv("NVIM", sockFile)
	envBridge := NewNvimBridge(repo, "")
	if envBridge.SocketPath() != sockFile {
		t.Fatalf("expected SocketPath=%q from $NVIM, got %q", sockFile, envBridge.SocketPath())
	}
}

func TestServer_HTTPAPIsAndStaticSPA(t *testing.T) {
	repo := t.TempDir()
	fileDir := filepath.Join(repo, "pkg", "core")
	if err := os.MkdirAll(fileDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fileDir, "handler.go"), []byte("package core\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	hist := &memHistory{}
	staticFS := fstest.MapFS{
		"index.html": {Data: []byte("<html>circuitome-spa</html>")},
		"app.js":     {Data: []byte("console.log('ok')")},
	}

	srv := New(Config{
		RepoRoot:        repo,
		CollectorMode:   "DEMO",
		StaticFS:        staticFS,
		InitialTopology: sampleTopology(repo),
		History:         hist,
	})
	srv.Nvim().SetLogger(func(string, ...any) {})

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// GET /api/health
	resp, err := http.Get(ts.URL + "/api/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health status = %d", resp.StatusCode)
	}
	var health map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		t.Fatal(err)
	}
	if health["status"] != "ok" || health["collectorMode"] != "DEMO" {
		t.Fatalf("unexpected health payload: %+v", health)
	}

	// GET /api/topology
	resp2, err := http.Get(ts.URL + "/api/topology")
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	var topo graph.TopologySnapshot
	if err := json.NewDecoder(resp2.Body).Decode(&topo); err != nil {
		t.Fatal(err)
	}
	if len(topo.Nodes) != 1 || topo.Nodes[0].ID != "pkg/core.Handle" {
		t.Fatalf("unexpected topology: %+v", topo)
	}

	// GET /api/history when empty must return [] (not null)
	resp3, err := http.Get(ts.URL + "/api/history")
	if err != nil {
		t.Fatal(err)
	}
	var rawBuf bytes.Buffer
	_, _ = rawBuf.ReadFrom(resp3.Body)
	resp3.Body.Close()
	if strings.TrimSpace(rawBuf.String()) != "[]" {
		t.Fatalf("expected empty JSON array [], got %q", rawBuf.String())
	}

	// Populate history and query range
	hist.Push(graph.RuntimePulseBatch{TimestampMs: 1000})
	hist.Push(graph.RuntimePulseBatch{TimestampMs: 2000})
	hist.Push(graph.RuntimePulseBatch{TimestampMs: 3000})

	resp4, err := http.Get(ts.URL + "/api/history?from=1500&to=2500")
	if err != nil {
		t.Fatal(err)
	}
	defer resp4.Body.Close()
	var slice []graph.RuntimePulseBatch
	if err := json.NewDecoder(resp4.Body).Decode(&slice); err != nil {
		t.Fatal(err)
	}
	if len(slice) != 1 || slice[0].TimestampMs != 2000 {
		t.Fatalf("unexpected history slice: %+v", slice)
	}

	// POST /api/jump with nodeId lookup
	jumpResp, err := http.Post(ts.URL+"/api/jump", "application/json", strings.NewReader(`{"nodeId":"pkg/core.Handle"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer jumpResp.Body.Close()
	if jumpResp.StatusCode != http.StatusOK {
		t.Fatalf("jump status = %d", jumpResp.StatusCode)
	}
	var jr JumpResult
	if err := json.NewDecoder(jumpResp.Body).Decode(&jr); err != nil {
		t.Fatal(err)
	}
	if !jr.OK || jr.File != "pkg/core/handler.go" || jr.Line != 42 {
		t.Fatalf("unexpected jump result: %+v", jr)
	}

	// POST /api/jump path traversal rejected with 400
	badResp, err := http.Post(ts.URL+"/api/jump", "application/json", strings.NewReader(`{"file":"../../etc/passwd","line":1}`))
	if err != nil {
		t.Fatal(err)
	}
	defer badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for path traversal, got %d", badResp.StatusCode)
	}

	// Static SPA fallback
	spaResp, err := http.Get(ts.URL + "/nonexistent/route")
	if err != nil {
		t.Fatal(err)
	}
	defer spaResp.Body.Close()
	var spaBody bytes.Buffer
	_, _ = spaBody.ReadFrom(spaResp.Body)
	if spaResp.StatusCode != http.StatusOK || !strings.Contains(spaBody.String(), "circuitome-spa") {
		t.Fatalf("expected SPA fallback index.html, got status=%d body=%q", spaResp.StatusCode, spaBody.String())
	}
}

func readEnvelope(t *testing.T, conn *websocket.Conn) graph.WSEnvelope {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var env graph.WSEnvelope
	if err := conn.ReadJSON(&env); err != nil {
		t.Fatalf("read ws envelope: %v", err)
	}
	return env
}

func TestServer_WebSocketHubFlows(t *testing.T) {
	repo := t.TempDir()
	hist := &memHistory{}

	srv := New(Config{
		RepoRoot:        repo,
		CollectorMode:   "DEMO",
		InitialTopology: sampleTopology(repo),
		History:         hist,
	})
	srv.Nvim().SetLogger(func(string, ...any) {})

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	wsBase := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"

	// Connect one 3D viewport client and one TUI client.
	vpConn, _, err := websocket.DefaultDialer.Dial(wsBase, nil)
	if err != nil {
		t.Fatalf("dial viewport: %v", err)
	}
	defer vpConn.Close()

	// Viewport receives initial topology + status.
	env1 := readEnvelope(t, vpConn)
	env2 := readEnvelope(t, vpConn)
	if env1.Type != graph.WSMessageTopology || env2.Type != graph.WSMessageStatus {
		t.Fatalf("expected topology then status, got %q then %q", env1.Type, env2.Type)
	}
	if env2.Status == nil || env2.Status.ViewportCount != 1 {
		t.Fatalf("expected viewportCount=1, got %+v", env2.Status)
	}

	tuiConn, _, err := websocket.DefaultDialer.Dial(wsBase+"?client=tui", nil)
	if err != nil {
		t.Fatalf("dial tui: %v", err)
	}
	defer tuiConn.Close()

	tuiTopo := readEnvelope(t, tuiConn)
	tuiStatus := readEnvelope(t, tuiConn)
	if tuiTopo.Type != graph.WSMessageTopology || tuiStatus.Type != graph.WSMessageStatus {
		t.Fatalf("unexpected tui handshake: %q, %q", tuiTopo.Type, tuiStatus.Type)
	}
	// TUI client must NOT increment ViewportCount.
	if tuiStatus.Status.ViewportCount != 1 {
		t.Fatalf("expected viewportCount to remain 1 with tui connected, got %d", tuiStatus.Status.ViewportCount)
	}

	// Publish a live pulse -> both clients receive it.
	p1 := graph.RuntimePulseBatch{
		TimestampMs: 10000,
		NodeHeat: map[string]graph.NodeTelemetry{
			"pkg/core.Handle": {CallsPerSec: 120, CpuHeat: 0.75},
		},
	}
	srv.PublishPulse(p1)

	gotPulse := readUntilType(t, vpConn, graph.WSMessagePulse)
	if gotPulse.Pulse == nil || gotPulse.Pulse.TimestampMs != 10000 {
		t.Fatalf("unexpected pulse on viewport: %+v", gotPulse)
	}
	gotTuiPulse := readUntilType(t, tuiConn, graph.WSMessagePulse)
	if gotTuiPulse.Pulse == nil || gotTuiPulse.Pulse.TimestampMs != 10000 {
		t.Fatalf("unexpected pulse on tui: %+v", gotTuiPulse)
	}

	// TUI sends focus_node -> viewport receives control relay.
	if err := tuiConn.WriteJSON(graph.WSEnvelope{
		Type: graph.WSMessageControl,
		Control: &graph.ControlMessage{
			Type:   graph.ControlFocusNode,
			NodeID: "pkg/core.Handle",
		},
	}); err != nil {
		t.Fatal(err)
	}
	focusEnv := readUntilType(t, vpConn, graph.WSMessageControl)
	if focusEnv.Control == nil || focusEnv.Control.Type != graph.ControlFocusNode || focusEnv.Control.NodeID != "pkg/core.Handle" {
		t.Fatalf("unexpected relayed focus control: %+v", focusEnv)
	}
	_ = readUntilType(t, tuiConn, graph.WSMessageControl)

	// TUI sends set_paused=true -> status updates and subsequent live pulses are buffered in history but not broadcast.
	pausedTrue := true
	if err := tuiConn.WriteJSON(graph.ControlMessage{
		Type:   graph.ControlSetPaused,
		Paused: &pausedTrue,
	}); err != nil {
		t.Fatal(err)
	}
	stEnv := readUntilType(t, vpConn, graph.WSMessageStatus)
	if stEnv.Status == nil || !stEnv.Status.Paused {
		t.Fatalf("expected paused=true status, got %+v", stEnv)
	}
	_ = readUntilType(t, tuiConn, graph.WSMessageStatus)

	// Publish second pulse while paused -> stored in history, NOT broadcast immediately.
	p2 := graph.RuntimePulseBatch{TimestampMs: 20000}
	srv.PublishPulse(p2)

	// Scrub to 10000ms -> server seeks history and broadcasts historical pulse + paused status.
	if err := tuiConn.WriteJSON(graph.ControlMessage{
		Type:        graph.ControlScrubTime,
		TimestampMs: 10000,
	}); err != nil {
		t.Fatal(err)
	}

	scrubPulse := readUntilType(t, vpConn, graph.WSMessagePulse)
	if scrubPulse.Pulse == nil || scrubPulse.Pulse.TimestampMs != 10000 {
		t.Fatalf("expected scrubbed pulse ts=10000, got %+v", scrubPulse)
	}

	// Verify p2 was still persisted into history while paused.
	if _, toMs, count := hist.Bounds(); count != 2 || toMs != 20000 {
		t.Fatalf("expected 2 batches up to 20000ms in history, got count=%d toMs=%d", count, toMs)
	}
}

func readUntilType(t *testing.T, conn *websocket.Conn, want graph.WSMessageType) graph.WSEnvelope {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(deadline)
		var env graph.WSEnvelope
		if err := conn.ReadJSON(&env); err != nil {
			t.Fatalf("waiting for %q: %v", want, err)
		}
		if env.Type == want {
			return env
		}
	}
	t.Fatalf("timed out waiting for ws envelope type %q", want)
	return graph.WSEnvelope{}
}

func TestWatcher_DebounceAndFilters(t *testing.T) {
	root := t.TempDir()
	// Create ignored directories and a watched subdirectory.
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "node_modules", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	triggered := make(chan struct{}, 10)
	w, err := NewWatcher(root, 40*time.Millisecond, func() {
		calls.Add(1)
		select {
		case triggered <- struct{}{}:
		default:
		}
	})
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- w.Run(ctx)
	}()

	// Write ignored files first: should NOT trigger callback.
	_ = os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("ref"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "node_modules", "pkg", "index.ts"), []byte("export {}"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "README.md"), []byte("# doc"), 0o644)

	time.Sleep(100 * time.Millisecond)
	if c := calls.Load(); c != 0 {
		t.Fatalf("expected 0 callbacks for ignored files, got %d", c)
	}

	// Rapid burst of writes to a watched .go file should debounce into 1 callback.
	goFile := filepath.Join(root, "pkg", "main.go")
	for i := 0; i < 4; i++ {
		if err := os.WriteFile(goFile, []byte("package pkg\n// edit "+string(rune('a'+i))), 0o644); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}

	select {
	case <-triggered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for debounced watcher callback")
	}

	// Allow any extra timers to settle and assert debounce collapsed burst.
	time.Sleep(100 * time.Millisecond)
	if c := calls.Load(); c != 1 {
		t.Fatalf("expected 1 debounced callback, got %d", c)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("watcher Run returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not stop cleanly on ctx cancel")
	}
}
