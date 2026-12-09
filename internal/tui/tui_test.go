package tui

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/gorilla/websocket"

	"github.com/circuitome/circuitome/pkg/graph"
)

type recordingSender struct {
	mu       sync.Mutex
	controls []graph.ControlMessage
	closed   bool
}

func (r *recordingSender) SendControl(msg graph.ControlMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.controls = append(r.controls, msg)
	return nil
}

func (r *recordingSender) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	return nil
}

func (r *recordingSender) last() (graph.ControlMessage, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.controls) == 0 {
		return graph.ControlMessage{}, false
	}
	return r.controls[len(r.controls)-1], true
}

func testTopology() graph.TopologySnapshot {
	return graph.TopologySnapshot{
		SchemaVersion: graph.SchemaVersion,
		RepoRoot:      "/workspace/circuitome",
		Revision:      3,
		Districts: []graph.District{
			{ID: "internal/server", Name: "server", Path: "internal/server"},
		},
		Nodes: []graph.SymbolNode{
			{
				ID:         "srv.AlphaRouter",
				Name:       "AlphaRouter",
				Signature:  "func AlphaRouter(req Request) Response",
				Kind:       graph.SymbolFunc,
				Lang:       "go",
				File:       "internal/server/router.go",
				StartLine:  12,
				EndLine:    48,
				DistrictID: "internal/server",
				Metrics:    graph.SymbolMetrics{LOC: 36, Complexity: 14, FanIn: 1, FanOut: 2},
			},
			{
				ID:         "srv.BetaWorker",
				Name:       "BetaWorker",
				Signature:  "func BetaWorker(job Job) error",
				Kind:       graph.SymbolMethod,
				Lang:       "go",
				File:       "internal/server/worker.go",
				StartLine:  80,
				EndLine:    110,
				DistrictID: "internal/server",
				Metrics:    graph.SymbolMetrics{LOC: 30, Complexity: 4, FanIn: 2, FanOut: 1},
			},
			{
				ID:         "srv.GammaFlush",
				Name:       "GammaFlush",
				Signature:  "func GammaFlush()",
				Kind:       graph.SymbolFunc,
				Lang:       "go",
				File:       "internal/server/flush.go",
				StartLine:  5,
				EndLine:    15,
				DistrictID: "internal/server",
				Metrics:    graph.SymbolMetrics{LOC: 10, Complexity: 2, FanIn: 1, FanOut: 0},
			},
		},
		Edges: []graph.CallEdge{
			{ID: "e1", SourceID: "srv.AlphaRouter", TargetID: "srv.BetaWorker", Kind: graph.EdgeCall, Weight: 1},
			{ID: "e2", SourceID: "srv.BetaWorker", TargetID: "srv.GammaFlush", Kind: graph.EdgeCall, Weight: 1},
		},
	}
}

func TestRenderSparkline(t *testing.T) {
	tests := []struct {
		name   string
		values []float64
		width  int
		want   string
	}{
		{
			name:   "zero width",
			values: []float64{1, 2, 3},
			width:  0,
			want:   "",
		},
		{
			name:   "empty slice renders baseline",
			values: nil,
			width:  5,
			want:   "▁▁▁▁▁",
		},
		{
			name:   "all zeros renders baseline",
			values: []float64{0, 0, 0, 0},
			width:  4,
			want:   "▁▁▁▁",
		},
		{
			name:   "full rising ramp",
			values: []float64{0, 1, 2, 3, 4, 5, 6, 7},
			width:  8,
			want:   "▁▂▃▄▅▆▇█",
		},
		{
			name:   "short slice right-aligned with left padding",
			values: []float64{0.5, 1.0},
			width:  4,
			want:   "▁▁▅█",
		},
		{
			name:   "long slice keeps trailing width samples",
			values: []float64{100, 0, 0, 1},
			width:  3,
			want:   "▁▁█",
		},
		{
			name:   "handles NaN and negatives safely",
			values: []float64{math.NaN(), -5, 0, 10},
			width:  4,
			want:   "▁▁▁█",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := RenderSparkline(tc.values, tc.width)
			if got != tc.want {
				t.Fatalf("RenderSparkline(%v, %d) = %q, want %q", tc.values, tc.width, got, tc.want)
			}
			if tc.width > 0 && utf8.RuneCountInString(got) != tc.width {
				t.Fatalf("rune count = %d, want %d", utf8.RuneCountInString(got), tc.width)
			}
		})
	}
}

func TestFuzzyMatchAndFilterMode(t *testing.T) {
	if _, ok := FuzzyMatch("bwk", "BetaWorker"); !ok {
		t.Fatal("expected subsequence 'bwk' to match 'BetaWorker'")
	}
	if _, ok := FuzzyMatch("xyz", "BetaWorker"); ok {
		t.Fatal("expected 'xyz' not to match 'BetaWorker'")
	}

	sender := &recordingSender{}
	m := NewModel(sender, nil, "http://127.0.0.1:7777")
	m.ApplyTopology(testTopology())

	// Press '/' to enter search mode.
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	m = next.(Model)
	if !m.Searching() {
		t.Fatal("expected searching=true after '/'")
	}

	// Type "gam" -> only GammaFlush matches.
	for _, r := range []rune{'g', 'a', 'm'} {
		next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = next.(Model)
	}
	if len(m.FilteredNodes()) != 1 || m.FilteredNodes()[0].ID != "srv.GammaFlush" {
		t.Fatalf("expected only srv.GammaFlush, got %+v", m.FilteredNodes())
	}

	// Verify ControlFilterQuery was sent.
	ctrl, ok := sender.last()
	if !ok || ctrl.Type != graph.ControlFilterQuery || ctrl.Query != "gam" {
		t.Fatalf("expected filter_query 'gam', got %+v", ctrl)
	}

	// Press Enter to exit search mode while keeping filter.
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	if m.Searching() {
		t.Fatal("expected searching=false after Enter")
	}
	if m.Query() != "gam" {
		t.Fatalf("expected query to remain 'gam', got %q", m.Query())
	}

	// Press Esc outside search mode to clear filter.
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if m.Query() != "" || len(m.FilteredNodes()) != 3 {
		t.Fatalf("expected cleared filter with 3 nodes, got query=%q len=%d", m.Query(), len(m.FilteredNodes()))
	}
}

func TestSortByHeatVsComplexity(t *testing.T) {
	m := NewModel(nil, nil, "")
	m.ApplyTopology(testTopology())

	// Give BetaWorker the highest heat even though AlphaRouter has highest complexity (14 vs 4).
	m.ApplyPulse(graph.RuntimePulseBatch{
		TimestampMs: 5000,
		NodeHeat: map[string]graph.NodeTelemetry{
			"srv.BetaWorker":  {CpuHeat: 0.9, CallsPerSec: 250},
			"srv.AlphaRouter": {CpuHeat: 0.2, CallsPerSec: 30},
		},
	})

	if m.SortMode() != SortByHeat {
		t.Fatalf("expected initial SortByHeat, got %v", m.SortMode())
	}
	if got := m.FilteredNodes()[0].ID; got != "srv.BetaWorker" {
		t.Fatalf("expected hottest node srv.BetaWorker first, got %s", got)
	}

	// Toggle sort with 's' -> SortByComplexity -> AlphaRouter (CC=14) must be first.
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	m = next.(Model)
	if m.SortMode() != SortByComplexity {
		t.Fatalf("expected SortByComplexity after 's', got %v", m.SortMode())
	}
	if got := m.FilteredNodes()[0].ID; got != "srv.AlphaRouter" {
		t.Fatalf("expected most complex node srv.AlphaRouter first, got %s", got)
	}
}

func TestKeybindingsAndControls(t *testing.T) {
	sender := &recordingSender{}
	m := NewModel(sender, nil, "http://127.0.0.1:7777")
	m.ApplyTopology(testTopology())
	m.ApplyStatus(graph.ServerStatus{
		CollectorMode: "DEMO",
		Paused:        false,
		ViewportCount: 2,
		HistoryFromMs: 10000,
		HistoryToMs:   20000,
	})
	m.ApplyPulse(graph.RuntimePulseBatch{
		TimestampMs: 18000,
		NodeHeat: map[string]graph.NodeTelemetry{
			"srv.AlphaRouter": {CpuHeat: 0.8, CallsPerSec: 95},
		},
	})

	// Navigate down with 'j' to second node (BetaWorker), then up with 'k' back to AlphaRouter.
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	m = next.(Model)
	sel, _ := m.SelectedNode()
	if sel.ID != "srv.BetaWorker" {
		t.Fatalf("expected srv.BetaWorker after 'j', got %s", sel.ID)
	}

	// 'f' focuses selected node in 3D viewport.
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}})
	m = next.(Model)
	ctrl, _ := sender.last()
	if ctrl.Type != graph.ControlFocusNode || ctrl.NodeID != "srv.BetaWorker" {
		t.Fatalf("expected focus_node srv.BetaWorker, got %+v", ctrl)
	}

	// Enter sends jump_editor with node's file and start line.
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	ctrl, _ = sender.last()
	if ctrl.Type != graph.ControlJumpEditor || ctrl.File != "internal/server/worker.go" || ctrl.Line != 80 {
		t.Fatalf("expected jump_editor worker.go:80, got %+v", ctrl)
	}

	// Space toggles pause.
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}})
	m = next.(Model)
	ctrl, _ = sender.last()
	if ctrl.Type != graph.ControlSetPaused || ctrl.Paused == nil || !*ctrl.Paused || !m.Paused() {
		t.Fatalf("expected set_paused=true, got %+v (paused=%v)", ctrl, m.Paused())
	}

	// '[' scrubs backward 1000ms (18000 -> 17000).
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'['}})
	m = next.(Model)
	ctrl, _ = sender.last()
	if ctrl.Type != graph.ControlScrubTime || ctrl.TimestampMs != 17000 {
		t.Fatalf("expected scrub_time 17000, got %+v", ctrl)
	}

	// ']' scrubs forward 1000ms (17000 -> 18000).
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})
	m = next.(Model)
	ctrl, _ = sender.last()
	if ctrl.Type != graph.ControlScrubTime || ctrl.TimestampMs != 18000 {
		t.Fatalf("expected scrub_time 18000, got %+v", ctrl)
	}

	// 'o' invokes browser opener.
	var openedURL string
	m.SetOpenBrowser(func(u string) error {
		openedURL = u
		return nil
	})
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'o'}})
	m = next.(Model)
	if openedURL != "http://127.0.0.1:7777" {
		t.Fatalf("expected browser opened with webURL, got %q", openedURL)
	}

	// 'q' returns tea.Quit command.
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if cmd == nil {
		t.Fatal("expected non-nil quit cmd on 'q'")
	}
	if _, isQuit := cmd().(tea.QuitMsg); !isQuit {
		t.Fatalf("expected tea.QuitMsg from 'q', got %T", cmd())
	}
}

func TestViewRenderingAcrossTerminalSizes(t *testing.T) {
	m := NewModel(nil, nil, "http://127.0.0.1:7777")
	// Render before topology arrives (empty state).
	if v := m.View(); v == "" {
		t.Fatal("expected non-empty initial View()")
	}

	m.ApplyTopology(testTopology())
	m.ApplyStatus(graph.ServerStatus{
		CollectorMode: "DEMO",
		Paused:        false,
		ViewportCount: 1,
		HistoryFromMs: 1000,
		HistoryToMs:   9000,
	})
	for i := 0; i < 10; i++ {
		m.ApplyPulse(graph.RuntimePulseBatch{
			TimestampMs: int64(2000 + i*500),
			NodeHeat: map[string]graph.NodeTelemetry{
				"srv.BetaWorker": {
					CallsPerSec: float64(50 + i*10),
					CpuHeat:     0.65,
					AllocBytes:  4096,
					ErrorCount:  1,
				},
			},
		})
	}

	sizes := [][2]int{
		{20, 8},
		{40, 12},
		{80, 24},
		{120, 36},
		{220, 60},
	}

	for _, sz := range sizes {
		next, _ := m.Update(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
		m = next.(Model)
		out := m.View()
		if out == "" {
			t.Fatalf("View() empty for size %dx%d", sz[0], sz[1])
		}
		if sz[0] >= 80 {
			for _, needle := range []string{"circuitome", "DEMO", "BetaWorker", "CALLERS", "CALLEES", "Activity"} {
				if !strings.Contains(out, needle) {
					t.Errorf("expected View(%dx%d) to contain %q", sz[0], sz[1], needle)
				}
			}
		}
	}

	// Render paused state as well.
	m.ApplyStatus(graph.ServerStatus{
		CollectorMode: "DEMO",
		Paused:        true,
		ViewportCount: 1,
		HistoryFromMs: 1000,
		HistoryToMs:   9000,
	})
	pausedOut := m.View()
	if !strings.Contains(pausedOut, "PAUSED") {
		t.Fatalf("expected PAUSED indicator in top bar")
	}
}

func TestWSClient_DialReceiveAndSend(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	gotClientParam := make(chan string, 1)
	gotControl := make(chan graph.ControlMessage, 1)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotClientParam <- r.URL.Query().Get("client")
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()

		_ = conn.WriteJSON(graph.WSEnvelope{
			Type: graph.WSMessageStatus,
			Status: &graph.ServerStatus{
				CollectorMode: "OTLP",
				ViewportCount: 3,
			},
		})

		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var env graph.WSEnvelope
		if err := json.Unmarshal(data, &env); err == nil && env.Control != nil {
			gotControl <- *env.Control
		}
	}))
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	client, err := DialWS(ctx, wsURL)
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer client.Close()

	if q := <-gotClientParam; q != "tui" {
		t.Fatalf("expected client=tui query param, got %q", q)
	}

	select {
	case env := <-client.Events():
		if env.Type != graph.WSMessageStatus || env.Status == nil || env.Status.CollectorMode != "OTLP" {
			t.Fatalf("unexpected received envelope: %+v", env)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ws event")
	}

	if err := client.SendControl(graph.ControlMessage{
		Type:   graph.ControlFocusNode,
		NodeID: "srv.AlphaRouter",
	}); err != nil {
		t.Fatalf("SendControl: %v", err)
	}

	select {
	case ctrl := <-gotControl:
		if ctrl.Type != graph.ControlFocusNode || ctrl.NodeID != "srv.AlphaRouter" {
			t.Fatalf("unexpected received control: %+v", ctrl)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for sent control")
	}
}
