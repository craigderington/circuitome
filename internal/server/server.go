package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/circuitome/circuitome/pkg/graph"
)

// HistoryStore stores time-indexed runtime pulse batches for scrubbing and replay.
type HistoryStore interface {
	Push(graph.RuntimePulseBatch)
	Slice(fromMs, toMs int64) []graph.RuntimePulseBatch
	Seek(timestampMs int64) (graph.RuntimePulseBatch, bool)
	Bounds() (fromMs, toMs int64, count int)
}

// AnalyzerFunc re-analyzes a repository into a fresh deterministic TopologySnapshot.
type AnalyzerFunc func(repoRoot string, revision uint64) (graph.TopologySnapshot, error)

// Config configures a Circuitome HTTP and WebSocket hub server.
type Config struct {
	RepoRoot        string
	Addr            string
	NvimSocket      string
	CollectorMode   string
	StaticFS        fs.FS
	InitialTopology graph.TopologySnapshot
	Reanalyze       AnalyzerFunc
	History         HistoryStore
	WatchEnabled    bool
	WatchDebounce   time.Duration
	OnControl       func(graph.ControlMessage)
}

type wsClient struct {
	conn       *websocket.Conn
	send       chan []byte
	isViewport bool
	closeOnce  sync.Once
}

func (c *wsClient) closeConn() {
	c.closeOnce.Do(func() {
		_ = c.conn.Close()
	})
}

// Server hosts the Circuitome REST API, embedded web UI, WebSocket telemetry hub,
// file watcher, and Neovim RPC bridge.
type Server struct {
	cfg      Config
	nvim     *NvimBridge
	upgrader websocket.Upgrader
	mux      *http.ServeMux

	stateMu             sync.RWMutex
	topology            graph.TopologySnapshot
	nodesByID           map[string]graph.SymbolNode
	paused              bool
	collectorMode       string
	lastStatusBroadcast time.Time

	clientsMu sync.RWMutex
	clients   map[*wsClient]struct{}
}

// New constructs a Server with the provided Config.
func New(cfg Config) *Server {
	if cfg.Addr == "" {
		cfg.Addr = "127.0.0.1:7777"
	}
	if cfg.CollectorMode == "" {
		cfg.CollectorMode = "IDLE"
	}

	topo := normalizeTopology(cfg.InitialTopology)
	if topo.RepoRoot == "" {
		topo.RepoRoot = cfg.RepoRoot
	}
	if topo.SchemaVersion == "" {
		topo.SchemaVersion = graph.SchemaVersion
	}

	s := &Server{
		cfg:           cfg,
		nvim:          NewNvimBridge(cfg.RepoRoot, cfg.NvimSocket),
		topology:      topo,
		nodesByID:     indexNodes(topo.Nodes),
		collectorMode: cfg.CollectorMode,
		clients:       make(map[*wsClient]struct{}),
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 16384,
			CheckOrigin: func(_ *http.Request) bool {
				return true
			},
		},
	}

	s.mux = s.buildMux()
	return s
}

// Nvim returns the server's Neovim RPC bridge.
func (s *Server) Nvim() *NvimBridge {
	return s.nvim
}

// Handler returns the HTTP handler serving REST routes, /ws, and static assets.
func (s *Server) Handler() http.Handler {
	return s.mux
}

// Start runs the HTTP server and optional recursive file watcher until ctx is cancelled.
func (s *Server) Start(ctx context.Context) error {
	var watchErrCh chan error
	if s.cfg.WatchEnabled && s.cfg.Reanalyze != nil && s.cfg.RepoRoot != "" {
		w, err := NewWatcher(s.cfg.RepoRoot, s.cfg.WatchDebounce, s.triggerReanalyze)
		if err != nil {
			return fmt.Errorf("start watcher: %w", err)
		}
		watchErrCh = make(chan error, 1)
		go func() {
			watchErrCh <- w.Run(ctx)
		}()
	}

	httpSrv := &http.Server{
		Addr:              s.cfg.Addr,
		Handler:           s.mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		err := httpSrv.ListenAndServe()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		s.closeAllClients()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
		if watchErrCh != nil {
			<-watchErrCh
		}
		return <-errCh
	case err := <-errCh:
		s.closeAllClients()
		return err
	}
}

func (s *Server) triggerReanalyze() {
	if s.cfg.Reanalyze == nil {
		return
	}
	s.stateMu.RLock()
	nextRev := s.topology.Revision + 1
	repoRoot := s.cfg.RepoRoot
	s.stateMu.RUnlock()

	snap, err := s.cfg.Reanalyze(repoRoot, nextRev)
	if err != nil {
		log.Printf("circuitome: reanalyze failed: %v", err)
		return
	}
	if snap.Revision < nextRev {
		snap.Revision = nextRev
	}
	s.UpdateTopology(snap)
}

// Topology returns the latest TopologySnapshot.
func (s *Server) Topology() graph.TopologySnapshot {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	return s.topology
}

// UpdateTopology replaces the server's active topology and broadcasts it to all WS clients.
func (s *Server) UpdateTopology(snap graph.TopologySnapshot) {
	norm := normalizeTopology(snap)
	if norm.SchemaVersion == "" {
		norm.SchemaVersion = graph.SchemaVersion
	}
	if norm.RepoRoot == "" {
		norm.RepoRoot = s.cfg.RepoRoot
	}

	s.stateMu.Lock()
	s.topology = norm
	s.nodesByID = indexNodes(norm.Nodes)
	s.stateMu.Unlock()

	s.broadcastEnvelope(graph.WSEnvelope{
		Type:     graph.WSMessageTopology,
		Topology: &norm,
	})
}

// Status computes the current live hub status snapshot.
func (s *Server) Status() graph.ServerStatus {
	s.stateMu.RLock()
	mode := s.collectorMode
	paused := s.paused
	s.stateMu.RUnlock()

	s.clientsMu.RLock()
	viewports := 0
	for c := range s.clients {
		if c.isViewport {
			viewports++
		}
	}
	s.clientsMu.RUnlock()

	var fromMs, toMs int64
	if s.cfg.History != nil {
		fromMs, toMs, _ = s.cfg.History.Bounds()
	}

	return graph.ServerStatus{
		CollectorMode: mode,
		Paused:        paused,
		ViewportCount: viewports,
		HistoryFromMs: fromMs,
		HistoryToMs:   toMs,
	}
}

// PublishPulse records a runtime pulse batch in history and broadcasts it when unpaused.
func (s *Server) PublishPulse(batch graph.RuntimePulseBatch) {
	if s.cfg.History != nil {
		s.cfg.History.Push(batch)
	}

	s.stateMu.Lock()
	paused := s.paused
	shouldBroadcastStatus := s.lastStatusBroadcast.IsZero() || time.Since(s.lastStatusBroadcast) >= 500*time.Millisecond
	if shouldBroadcastStatus {
		s.lastStatusBroadcast = time.Now()
	}
	s.stateMu.Unlock()

	if !paused {
		batchCopy := batch
		s.broadcastEnvelope(graph.WSEnvelope{
			Type:  graph.WSMessagePulse,
			Pulse: &batchCopy,
		})
	}

	if shouldBroadcastStatus {
		st := s.Status()
		s.broadcastEnvelope(graph.WSEnvelope{
			Type:   graph.WSMessageStatus,
			Status: &st,
		})
	}
}

func (s *Server) buildMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/api/topology", s.handleTopology)
	mux.HandleFunc("/api/history", s.handleHistory)
	mux.HandleFunc("/api/jump", s.handleJump)
	mux.HandleFunc("/ws", s.handleWS)
	mux.Handle("/", s.handleStatic())
	return mux
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	topo := s.Topology()
	st := s.Status()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "ok",
		"revision":      topo.Revision,
		"nodes":         len(topo.Nodes),
		"edges":         len(topo.Edges),
		"collectorMode": st.CollectorMode,
	})
}

func (s *Server) handleTopology(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, s.Topology())
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var (
		fromMs int64 = 0
		toMs   int64 = math.MaxInt64
		err    error
	)

	if rawFrom := r.URL.Query().Get("from"); rawFrom != "" {
		fromMs, err = strconv.ParseInt(rawFrom, 10, 64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid 'from' timestamp"})
			return
		}
	}
	if rawTo := r.URL.Query().Get("to"); rawTo != "" {
		toMs, err = strconv.ParseInt(rawTo, 10, 64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid 'to' timestamp"})
			return
		}
	}

	if s.cfg.History == nil {
		writeJSON(w, http.StatusOK, []graph.RuntimePulseBatch{})
		return
	}

	slice := s.cfg.History.Slice(fromMs, toMs)
	if slice == nil {
		slice = []graph.RuntimePulseBatch{}
	}
	writeJSON(w, http.StatusOK, slice)
}

type jumpRequest struct {
	NodeID string `json:"nodeId"`
	File   string `json:"file"`
	Line   int    `json:"line"`
}

func (s *Server) handleJump(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req jumpRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, JumpResult{
			OK:      false,
			Message: "invalid JSON body",
		})
		return
	}

	file, line, ok := s.resolveJumpTarget(req.NodeID, req.File, req.Line)
	if !ok {
		writeJSON(w, http.StatusNotFound, JumpResult{
			OK:      false,
			Message: fmt.Sprintf("unknown nodeId %q", req.NodeID),
		})
		return
	}

	res, err := s.nvim.Jump(file, line)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, ErrPathTraversal) || file == "" {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, res)
		return
	}

	ctrl := graph.ControlMessage{
		Type:   graph.ControlJumpEditor,
		NodeID: req.NodeID,
		File:   res.File,
		Line:   res.Line,
	}
	s.broadcastEnvelope(graph.WSEnvelope{
		Type:    graph.WSMessageControl,
		Control: &ctrl,
	})

	writeJSON(w, http.StatusOK, res)
}

func (s *Server) resolveJumpTarget(nodeID, file string, line int) (string, int, bool) {
	if file == "" && nodeID != "" {
		s.stateMu.RLock()
		node, exists := s.nodesByID[nodeID]
		s.stateMu.RUnlock()
		if !exists {
			return "", 0, false
		}
		file = node.File
		if line <= 0 {
			line = node.StartLine
		}
	}
	return file, line, true
}

func (s *Server) handleStatic() http.Handler {
	if s.cfg.StaticFS == nil {
		return http.NotFoundHandler()
	}
	fileServer := http.FileServer(http.FS(s.cfg.StaticFS))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/ws" {
			http.NotFound(w, r)
			return
		}

		cleanPath := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if cleanPath == "" || cleanPath == "." {
			fileServer.ServeHTTP(w, r)
			return
		}

		if _, err := fs.Stat(s.cfg.StaticFS, cleanPath); err == nil {
			fileServer.ServeHTTP(w, r)
			return
		}

		// SPA fallback to index.html for client-side routes.
		data, err := fs.ReadFile(s.cfg.StaticFS, "index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	})
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}

	clientKind := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("client")))
	client := &wsClient{
		conn:       conn,
		send:       make(chan []byte, 64),
		isViewport: clientKind != "tui",
	}

	s.registerClient(client)

	// Immediately push current topology and status to the new client.
	topo := s.Topology()
	st := s.Status()
	s.enqueueToClient(client, graph.WSEnvelope{
		Type:     graph.WSMessageTopology,
		Topology: &topo,
	})
	s.enqueueToClient(client, graph.WSEnvelope{
		Type:   graph.WSMessageStatus,
		Status: &st,
	})

	// Notify other clients if viewport count changed.
	if client.isViewport {
		s.broadcastStatusExcept(client)
	}

	go s.writePump(client)
	s.readPump(client)
}

func (s *Server) registerClient(c *wsClient) {
	s.clientsMu.Lock()
	s.clients[c] = struct{}{}
	s.clientsMu.Unlock()
}

func (s *Server) unregisterClient(c *wsClient) {
	s.clientsMu.Lock()
	_, existed := s.clients[c]
	if existed {
		delete(s.clients, c)
		close(c.send)
	}
	s.clientsMu.Unlock()

	c.closeConn()

	if existed && c.isViewport {
		st := s.Status()
		s.broadcastEnvelope(graph.WSEnvelope{
			Type:   graph.WSMessageStatus,
			Status: &st,
		})
	}
}

func (s *Server) closeAllClients() {
	s.clientsMu.Lock()
	clients := make([]*wsClient, 0, len(s.clients))
	for c := range s.clients {
		clients = append(clients, c)
		delete(s.clients, c)
		close(c.send)
	}
	s.clientsMu.Unlock()

	for _, c := range clients {
		c.closeConn()
	}
}

func (s *Server) enqueueToClient(c *wsClient, env graph.WSEnvelope) {
	payload, err := json.Marshal(env)
	if err != nil {
		return
	}
	s.clientsMu.RLock()
	if _, ok := s.clients[c]; ok {
		select {
		case c.send <- payload:
		default:
		}
	}
	s.clientsMu.RUnlock()
}

func (s *Server) broadcastEnvelope(env graph.WSEnvelope) {
	payload, err := json.Marshal(env)
	if err != nil {
		return
	}
	s.clientsMu.RLock()
	for c := range s.clients {
		select {
		case c.send <- payload:
		default:
			// Slow client drops frame rather than stalling the hub.
		}
	}
	s.clientsMu.RUnlock()
}

func (s *Server) broadcastStatusExcept(except *wsClient) {
	st := s.Status()
	payload, err := json.Marshal(graph.WSEnvelope{
		Type:   graph.WSMessageStatus,
		Status: &st,
	})
	if err != nil {
		return
	}
	s.clientsMu.RLock()
	for c := range s.clients {
		if c == except {
			continue
		}
		select {
		case c.send <- payload:
		default:
		}
	}
	s.clientsMu.RUnlock()
}

func (s *Server) writePump(c *wsClient) {
	ticker := time.NewTicker(30 * time.Second)
	defer func() {
		ticker.Stop()
		c.closeConn()
	}()

	for {
		select {
		case msg, ok := <-c.send:
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if !ok {
				_ = c.conn.WriteMessage(websocket.CloseMessage, []byte{})
				return
			}
			if err := c.conn.WriteMessage(websocket.TextMessage, msg); err != nil {
				return
			}
		case <-ticker.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

func (s *Server) readPump(c *wsClient) {
	defer s.unregisterClient(c)

	c.conn.SetReadLimit(1 << 20)
	_ = c.conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	c.conn.SetPongHandler(func(string) error {
		_ = c.conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		return nil
	})

	for {
		_, data, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		_ = c.conn.SetReadDeadline(time.Now().Add(90 * time.Second))

		msg, ok := decodeControlMessage(data)
		if !ok {
			continue
		}
		s.handleControl(msg)
	}
}

// decodeControlMessage accepts either a WSEnvelope{Type: "control", Control: ...}
// or a raw ControlMessage JSON payload.
func decodeControlMessage(data []byte) (graph.ControlMessage, bool) {
	var env graph.WSEnvelope
	if err := json.Unmarshal(data, &env); err == nil && env.Type == graph.WSMessageControl && env.Control != nil {
		if err := env.Control.Validate(); err == nil {
			return *env.Control, true
		}
		return graph.ControlMessage{}, false
	}

	var ctrl graph.ControlMessage
	if err := json.Unmarshal(data, &ctrl); err == nil {
		if err := ctrl.Validate(); err == nil {
			return ctrl, true
		}
	}
	return graph.ControlMessage{}, false
}

func (s *Server) handleControl(msg graph.ControlMessage) {
	if s.cfg.OnControl != nil {
		s.cfg.OnControl(msg)
	}

	switch msg.Type {
	case graph.ControlFocusNode:
		s.broadcastEnvelope(graph.WSEnvelope{
			Type:    graph.WSMessageControl,
			Control: &msg,
		})

	case graph.ControlJumpEditor:
		file, line, ok := s.resolveJumpTarget(msg.NodeID, msg.File, msg.Line)
		if ok && file != "" {
			if res, err := s.nvim.Jump(file, line); err == nil {
				msg.File = res.File
				msg.Line = res.Line
			}
		}
		s.broadcastEnvelope(graph.WSEnvelope{
			Type:    graph.WSMessageControl,
			Control: &msg,
		})

	case graph.ControlSetPaused:
		if msg.Paused != nil {
			s.stateMu.Lock()
			s.paused = *msg.Paused
			s.stateMu.Unlock()

			st := s.Status()
			s.broadcastEnvelope(graph.WSEnvelope{
				Type:   graph.WSMessageStatus,
				Status: &st,
			})
		}

	case graph.ControlScrubTime:
		s.stateMu.Lock()
		s.paused = true
		s.stateMu.Unlock()

		if s.cfg.History != nil {
			if batch, found := s.cfg.History.Seek(msg.TimestampMs); found {
				s.broadcastEnvelope(graph.WSEnvelope{
					Type:  graph.WSMessagePulse,
					Pulse: &batch,
				})
			}
		}

		st := s.Status()
		s.broadcastEnvelope(graph.WSEnvelope{
			Type:   graph.WSMessageStatus,
			Status: &st,
		})

	case graph.ControlFilterQuery:
		s.broadcastEnvelope(graph.WSEnvelope{
			Type:    graph.WSMessageControl,
			Control: &msg,
		})
	}
}

func normalizeTopology(snap graph.TopologySnapshot) graph.TopologySnapshot {
	if snap.Districts == nil {
		snap.Districts = []graph.District{}
	}
	if snap.Nodes == nil {
		snap.Nodes = []graph.SymbolNode{}
	}
	if snap.Edges == nil {
		snap.Edges = []graph.CallEdge{}
	}
	return snap
}

func indexNodes(nodes []graph.SymbolNode) map[string]graph.SymbolNode {
	idx := make(map[string]graph.SymbolNode, len(nodes))
	for _, n := range nodes {
		idx[n.ID] = n
	}
	return idx
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
