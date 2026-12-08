package tui

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/cartograph/cartograph/pkg/graph"
)

const maxSparklineFrames = 32

// SortMode controls how symbols are ordered in the left cockpit pane.
type SortMode int

const (
	SortByHeat SortMode = iota
	SortByComplexity
)

func (s SortMode) String() string {
	switch s {
	case SortByComplexity:
		return "COMPLEXITY"
	default:
		return "HEAT"
	}
}

// WSEnvelopeMsg delivers an incoming server WebSocket envelope to the Bubbletea loop.
type WSEnvelopeMsg struct {
	Envelope graph.WSEnvelope
}

// WSClosedMsg signals that the WebSocket event stream has closed.
type WSClosedMsg struct{}

// Palette constants matching Cartograph's "Nocturnal Rotoscope Circuit" theme.
const (
	colorObsidian = lipgloss.Color("#07090F")
	colorSlate    = lipgloss.Color("#101624")
	colorHairline = lipgloss.Color("#1D2942")
	colorColdFill = lipgloss.Color("#2A3B5C")
	colorColdInk  = lipgloss.Color("#4B6A9B")
	colorCyan     = lipgloss.Color("#00F0FF")
	colorAmber    = lipgloss.Color("#F5A623")
	colorOrange   = lipgloss.Color("#FF5E1A")
	colorCrimson  = lipgloss.Color("#FF2E63")
	colorText     = lipgloss.Color("#D6E2F5")
	colorMuted    = lipgloss.Color("#6D84A8")
)

type styles struct {
	topBar      lipgloss.Style
	bottomBar   lipgloss.Style
	pane        lipgloss.Style
	paneTitle   lipgloss.Style
	repoBadge   lipgloss.Style
	modeBadge   lipgloss.Style
	liveBadge   lipgloss.Style
	pausedBadge lipgloss.Style
	toastStyle  lipgloss.Style
	selectedRow lipgloss.Style
	normalRow   lipgloss.Style
	cyan        lipgloss.Style
	amber       lipgloss.Style
	orange      lipgloss.Style
	crimson     lipgloss.Style
	coldInk     lipgloss.Style
	muted       lipgloss.Style
	label       lipgloss.Style
	value       lipgloss.Style
	searchBox   lipgloss.Style
}

func defaultStyles() styles {
	return styles{
		topBar: lipgloss.NewStyle().
			Background(colorSlate).
			Foreground(colorText).
			Padding(0, 1),
		bottomBar: lipgloss.NewStyle().
			Background(colorObsidian).
			Foreground(colorColdInk).
			Padding(0, 1),
		pane: lipgloss.NewStyle().
			Background(colorObsidian).
			Foreground(colorText).
			Border(lipgloss.NormalBorder()).
			BorderForeground(colorHairline).
			Padding(0, 1),
		paneTitle: lipgloss.NewStyle().
			Foreground(colorCyan).
			Bold(true),
		repoBadge: lipgloss.NewStyle().
			Background(colorColdFill).
			Foreground(colorCyan).
			Bold(true).
			Padding(0, 1),
		modeBadge: lipgloss.NewStyle().
			Background(colorHairline).
			Foreground(colorAmber).
			Bold(true).
			Padding(0, 1),
		liveBadge: lipgloss.NewStyle().
			Foreground(colorCyan).
			Bold(true),
		pausedBadge: lipgloss.NewStyle().
			Foreground(colorAmber).
			Bold(true),
		toastStyle: lipgloss.NewStyle().
			Foreground(colorAmber).
			Italic(true),
		selectedRow: lipgloss.NewStyle().
			Background(colorSlate).
			Foreground(colorCyan).
			Bold(true),
		normalRow: lipgloss.NewStyle().
			Foreground(colorText),
		cyan:    lipgloss.NewStyle().Foreground(colorCyan),
		amber:   lipgloss.NewStyle().Foreground(colorAmber),
		orange:  lipgloss.NewStyle().Foreground(colorOrange),
		crimson: lipgloss.NewStyle().Foreground(colorCrimson).Bold(true),
		coldInk: lipgloss.NewStyle().Foreground(colorColdInk),
		muted:   lipgloss.NewStyle().Foreground(colorMuted),
		label:   lipgloss.NewStyle().Foreground(colorColdInk),
		value:   lipgloss.NewStyle().Foreground(colorText).Bold(true),
		searchBox: lipgloss.NewStyle().
			Background(colorSlate).
			Foreground(colorCyan).
			Padding(0, 1),
	}
}

// Model implements tea.Model for Cartograph's terminal cockpit.
type Model struct {
	sender      ControlSender
	events      <-chan graph.WSEnvelope
	webURL      string
	openBrowser func(string) error

	topology    graph.TopologySnapshot
	status      graph.ServerStatus
	nodeByID    map[string]graph.SymbolNode
	callers     map[string][]graph.SymbolNode
	callees     map[string][]graph.SymbolNode
	nodeHeat    map[string]graph.NodeTelemetry
	heatHistory map[string][]float64

	filtered   []graph.SymbolNode
	cursor     int
	listOffset int
	searching  bool
	query      string
	sortMode   SortMode

	currentTimestampMs int64
	lastLiveMs         int64

	toast        string
	disconnected bool

	width  int
	height int
	st     styles
}

// NewModel creates an initialized Bubbletea cockpit model.
func NewModel(sender ControlSender, events <-chan graph.WSEnvelope, webURL string) Model {
	return Model{
		sender:      sender,
		events:      events,
		webURL:      webURL,
		openBrowser: openURLInBrowser,
		nodeByID:    make(map[string]graph.SymbolNode),
		callers:     make(map[string][]graph.SymbolNode),
		callees:     make(map[string][]graph.SymbolNode),
		nodeHeat:    make(map[string]graph.NodeTelemetry),
		heatHistory: make(map[string][]float64),
		sortMode:    SortByHeat,
		width:       120,
		height:      36,
		st:          defaultStyles(),
	}
}

// SetOpenBrowser overrides the browser opener callback (for testing).
func (m *Model) SetOpenBrowser(fn func(string) error) {
	if fn != nil {
		m.openBrowser = fn
	}
}

// Init starts listening on the incoming WebSocket envelope stream.
func (m Model) Init() tea.Cmd {
	if m.events == nil {
		return nil
	}
	return waitForWSEvent(m.events)
}

func waitForWSEvent(ch <-chan graph.WSEnvelope) tea.Cmd {
	return func() tea.Msg {
		env, ok := <-ch
		if !ok {
			return WSClosedMsg{}
		}
		return WSEnvelopeMsg{Envelope: env}
	}
}

// Update handles Bubbletea messages, keyboard input, and WebSocket events.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil

	case WSClosedMsg:
		m.disconnected = true
		m.toast = "Disconnected from server"
		return m, nil

	case WSEnvelopeMsg:
		m.applyEnvelope(msg.Envelope)
		if m.events != nil {
			return m, waitForWSEvent(m.events)
		}
		return m, nil

	case tea.KeyMsg:
		return m.handleKey(msg)
	}

	return m, nil
}

func (m *Model) applyEnvelope(env graph.WSEnvelope) {
	switch env.Type {
	case graph.WSMessageTopology:
		if env.Topology != nil {
			m.ApplyTopology(*env.Topology)
		}
	case graph.WSMessagePulse:
		if env.Pulse != nil {
			m.ApplyPulse(*env.Pulse)
		}
	case graph.WSMessageStatus:
		if env.Status != nil {
			m.ApplyStatus(*env.Status)
		}
	case graph.WSMessageControl:
		if env.Control != nil {
			m.applyControl(*env.Control)
		}
	}
}

// ApplyTopology replaces the active topology and recomputes graph indexes and filtered list.
func (m *Model) ApplyTopology(snap graph.TopologySnapshot) {
	m.topology = snap
	m.nodeByID = make(map[string]graph.SymbolNode, len(snap.Nodes))
	for _, n := range snap.Nodes {
		m.nodeByID[n.ID] = n
	}

	m.callers = make(map[string][]graph.SymbolNode)
	m.callees = make(map[string][]graph.SymbolNode)

	callerSeen := make(map[string]map[string]struct{})
	calleeSeen := make(map[string]map[string]struct{})

	for _, e := range snap.Edges {
		src, okSrc := m.nodeByID[e.SourceID]
		dst, okDst := m.nodeByID[e.TargetID]
		if !okSrc || !okDst {
			continue
		}

		if calleeSeen[e.SourceID] == nil {
			calleeSeen[e.SourceID] = make(map[string]struct{})
		}
		if _, dup := calleeSeen[e.SourceID][e.TargetID]; !dup {
			calleeSeen[e.SourceID][e.TargetID] = struct{}{}
			m.callees[e.SourceID] = append(m.callees[e.SourceID], dst)
		}

		if callerSeen[e.TargetID] == nil {
			callerSeen[e.TargetID] = make(map[string]struct{})
		}
		if _, dup := callerSeen[e.TargetID][e.SourceID]; !dup {
			callerSeen[e.TargetID][e.SourceID] = struct{}{}
			m.callers[e.TargetID] = append(m.callers[e.TargetID], src)
		}
	}

	for id := range m.callers {
		sort.Slice(m.callers[id], func(i, j int) bool {
			return m.callers[id][i].ID < m.callers[id][j].ID
		})
	}
	for id := range m.callees {
		sort.Slice(m.callees[id], func(i, j int) bool {
			return m.callees[id][i].ID < m.callees[id][j].ID
		})
	}

	m.refilterAndSort()
}

// ApplyPulse ingests a RuntimePulseBatch and appends sparkline history samples.
func (m *Model) ApplyPulse(batch graph.RuntimePulseBatch) {
	m.currentTimestampMs = batch.TimestampMs
	if !m.status.Paused && batch.TimestampMs > m.lastLiveMs {
		m.lastLiveMs = batch.TimestampMs
	}

	// Update instantaneous heat map.
	nextHeat := make(map[string]graph.NodeTelemetry, len(batch.NodeHeat))
	for id, h := range batch.NodeHeat {
		nextHeat[id] = h
	}
	m.nodeHeat = nextHeat

	// Append one frame sample for all known nodes (0 if idle in this batch) so sparklines advance smoothly.
	for id := range m.nodeByID {
		sample := 0.0
		if h, ok := batch.NodeHeat[id]; ok {
			sample = h.CpuHeat
			if sample <= 0 && h.CallsPerSec > 0 {
				sample = h.CallsPerSec
			}
		}
		hist := append(m.heatHistory[id], sample)
		if len(hist) > maxSparklineFrames {
			hist = hist[len(hist)-maxSparklineFrames:]
		}
		m.heatHistory[id] = hist
	}

	if m.sortMode == SortByHeat {
		m.refilterAndSort()
	}
}

// ApplyStatus updates hub status metadata (mode, pause state, viewport count, history bounds).
func (m *Model) ApplyStatus(st graph.ServerStatus) {
	m.status = st
	if st.HistoryToMs > m.lastLiveMs {
		m.lastLiveMs = st.HistoryToMs
	}
}

func (m *Model) applyControl(ctrl graph.ControlMessage) {
	switch ctrl.Type {
	case graph.ControlJumpEditor:
		if ctrl.File != "" {
			m.toast = fmt.Sprintf("Jump → %s:%d", ctrl.File, ctrl.Line)
		}
	case graph.ControlFocusNode:
		if n, ok := m.nodeByID[ctrl.NodeID]; ok {
			m.toast = fmt.Sprintf("Focused %s", n.Name)
		}
	}
}

func (m Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.Type == tea.KeyCtrlC {
		return m, tea.Quit
	}

	if m.searching {
		return m.handleSearchKey(msg)
	}

	switch msg.String() {
	case "q":
		return m, tea.Quit

	case "/":
		m.searching = true
		return m, nil

	case "esc":
		if m.query != "" {
			m.query = ""
			m.refilterAndSort()
			m.sendControl(graph.ControlMessage{
				Type:  graph.ControlFilterQuery,
				Query: "",
			})
			m.toast = "Filter cleared"
		}
		return m, nil

	case "j", "down":
		if len(m.filtered) > 0 && m.cursor < len(m.filtered)-1 {
			m.cursor++
		}
		return m, nil

	case "k", "up":
		if m.cursor > 0 {
			m.cursor--
		}
		return m, nil

	case "g", "home":
		m.cursor = 0
		m.listOffset = 0
		return m, nil

	case "G", "end":
		if len(m.filtered) > 0 {
			m.cursor = len(m.filtered) - 1
		}
		return m, nil

	case "s":
		if m.sortMode == SortByHeat {
			m.sortMode = SortByComplexity
		} else {
			m.sortMode = SortByHeat
		}
		m.refilterAndSort()
		m.toast = fmt.Sprintf("Sort: %s", m.sortMode.String())
		return m, nil

	case "f":
		if node, ok := m.SelectedNode(); ok {
			m.sendControl(graph.ControlMessage{
				Type:   graph.ControlFocusNode,
				NodeID: node.ID,
			})
			m.toast = fmt.Sprintf("Focus 3D → %s", node.Name)
		}
		return m, nil

	case "enter":
		if node, ok := m.SelectedNode(); ok {
			line := node.StartLine
			if line < 1 {
				line = 1
			}
			m.sendControl(graph.ControlMessage{
				Type:   graph.ControlJumpEditor,
				NodeID: node.ID,
				File:   node.File,
				Line:   line,
			})
			m.toast = fmt.Sprintf("Jump → %s:%d", node.File, line)
		}
		return m, nil

	case " ":
		nextPaused := !m.status.Paused
		m.status.Paused = nextPaused
		m.sendControl(graph.ControlMessage{
			Type:   graph.ControlSetPaused,
			Paused: &nextPaused,
		})
		if nextPaused {
			m.toast = "Stream paused"
		} else {
			m.toast = "Stream resumed (LIVE)"
		}
		return m, nil

	case "[":
		m.scrubBy(-1000)
		return m, nil

	case "]":
		m.scrubBy(1000)
		return m, nil

	case "o":
		if m.webURL == "" {
			m.toast = "No web URL configured"
			return m, nil
		}
		if m.openBrowser != nil {
			if err := m.openBrowser(m.webURL); err != nil {
				m.toast = fmt.Sprintf("Open failed: %v", err)
			} else {
				m.toast = fmt.Sprintf("Opened %s", m.webURL)
			}
		}
		return m, nil
	}

	return m, nil
}

func (m Model) handleSearchKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEsc, tea.KeyEnter:
		m.searching = false
		return m, nil

	case tea.KeyBackspace:
		runes := []rune(m.query)
		if len(runes) > 0 {
			m.query = string(runes[:len(runes)-1])
			m.refilterAndSort()
			m.sendControl(graph.ControlMessage{
				Type:  graph.ControlFilterQuery,
				Query: m.query,
			})
		}
		return m, nil

	case tea.KeyRunes:
		m.query += string(msg.Runes)
		m.refilterAndSort()
		m.sendControl(graph.ControlMessage{
			Type:  graph.ControlFilterQuery,
			Query: m.query,
		})
		return m, nil

	case tea.KeySpace:
		m.query += " "
		m.refilterAndSort()
		m.sendControl(graph.ControlMessage{
			Type:  graph.ControlFilterQuery,
			Query: m.query,
		})
		return m, nil
	}

	return m, nil
}

func (m *Model) scrubBy(deltaMs int64) {
	base := m.currentTimestampMs
	if base <= 0 {
		base = m.status.HistoryToMs
	}
	if base <= 0 {
		base = time.Now().UnixMilli()
	}

	target := base + deltaMs
	if m.status.HistoryFromMs > 0 && target < m.status.HistoryFromMs {
		target = m.status.HistoryFromMs
	}
	if m.status.HistoryToMs > 0 && target > m.status.HistoryToMs {
		target = m.status.HistoryToMs
	}
	if target < 1 {
		target = 1
	}

	m.currentTimestampMs = target
	m.status.Paused = true
	m.sendControl(graph.ControlMessage{
		Type:        graph.ControlScrubTime,
		TimestampMs: target,
	})
	m.toast = fmt.Sprintf("Scrubbed %+.1fs", float64(deltaMs)/1000.0)
}

func (m *Model) sendControl(ctrl graph.ControlMessage) {
	if m.sender == nil {
		return
	}
	if err := m.sender.SendControl(ctrl); err != nil {
		m.toast = fmt.Sprintf("Send failed: %v", err)
	}
}

func (m *Model) refilterAndSort() {
	query := strings.TrimSpace(m.query)
	type scoredNode struct {
		node  graph.SymbolNode
		score int
	}

	scored := make([]scoredNode, 0, len(m.topology.Nodes))
	for _, n := range m.topology.Nodes {
		if query == "" {
			scored = append(scored, scoredNode{node: n})
			continue
		}
		haystack := n.Name + " " + n.ID + " " + n.File + " " + string(n.Kind)
		if sc, ok := FuzzyMatch(query, haystack); ok {
			scored = append(scored, scoredNode{node: n, score: sc})
		}
	}

	sort.Slice(scored, func(i, j int) bool {
		a, b := scored[i], scored[j]
		if query != "" && a.score != b.score {
			return a.score > b.score
		}
		switch m.sortMode {
		case SortByComplexity:
			if a.node.Metrics.Complexity != b.node.Metrics.Complexity {
				return a.node.Metrics.Complexity > b.node.Metrics.Complexity
			}
			if a.node.Metrics.LOC != b.node.Metrics.LOC {
				return a.node.Metrics.LOC > b.node.Metrics.LOC
			}
		default: // SortByHeat
			ha := m.nodeHeat[a.node.ID]
			hb := m.nodeHeat[b.node.ID]
			if ha.CpuHeat != hb.CpuHeat {
				return ha.CpuHeat > hb.CpuHeat
			}
			if ha.CallsPerSec != hb.CallsPerSec {
				return ha.CallsPerSec > hb.CallsPerSec
			}
			if a.node.Metrics.Complexity != b.node.Metrics.Complexity {
				return a.node.Metrics.Complexity > b.node.Metrics.Complexity
			}
		}
		return a.node.ID < b.node.ID
	})

	m.filtered = make([]graph.SymbolNode, len(scored))
	for i, s := range scored {
		m.filtered[i] = s.node
	}

	if len(m.filtered) == 0 {
		m.cursor = 0
		m.listOffset = 0
	} else if m.cursor >= len(m.filtered) {
		m.cursor = len(m.filtered) - 1
	}
}

// FuzzyMatch performs case-insensitive subsequence matching and returns a relevance score.
func FuzzyMatch(query, target string) (int, bool) {
	qRunes := []rune(strings.ToLower(strings.TrimSpace(query)))
	if len(qRunes) == 0 {
		return 0, true
	}
	tRunes := []rune(strings.ToLower(target))

	qi := 0
	score := 0
	prevMatch := -2
	for ti, tr := range tRunes {
		if tr == qRunes[qi] {
			score += 10
			if ti == prevMatch+1 {
				score += 8 // contiguous bonus
			}
			if ti == 0 || isWordBoundary(tRunes[ti-1]) {
				score += 6 // boundary bonus
			}
			prevMatch = ti
			qi++
			if qi == len(qRunes) {
				// Favor tighter matches slightly.
				score -= len(tRunes) / 8
				return score, true
			}
		}
	}
	return 0, false
}

func isWordBoundary(r rune) bool {
	return r == '/' || r == '.' || r == '_' || r == '-' || unicode.IsSpace(r)
}

// SelectedNode returns the currently highlighted symbol node, if any.
func (m Model) SelectedNode() (graph.SymbolNode, bool) {
	if len(m.filtered) == 0 || m.cursor < 0 || m.cursor >= len(m.filtered) {
		return graph.SymbolNode{}, false
	}
	return m.filtered[m.cursor], true
}

// FilteredNodes returns the currently visible filtered and sorted symbol list.
func (m Model) FilteredNodes() []graph.SymbolNode {
	return m.filtered
}

// SortMode returns the active symbol sort mode.
func (m Model) SortMode() SortMode {
	return m.sortMode
}

// Searching reports whether search input mode is active.
func (m Model) Searching() bool {
	return m.searching
}

// Query returns the current fuzzy filter string.
func (m Model) Query() string {
	return m.query
}

// Paused reports whether the telemetry stream is currently paused.
func (m Model) Paused() bool {
	return m.status.Paused
}

// Toast returns the current transient status message.
func (m Model) Toast() string {
	return m.toast
}

// CurrentTimestampMs returns the latest observed or scrubbed pulse timestamp.
func (m Model) CurrentTimestampMs() int64 {
	return m.currentTimestampMs
}

// View renders the nocturnal Cartograph TUI cockpit.
func (m Model) View() string {
	w := m.width
	h := m.height
	if w < 24 {
		w = 24
	}
	if h < 10 {
		h = 10
	}

	topBar := m.renderTopBar(w)
	bottomBar := m.renderBottomBar(w)

	bodyHeight := h - 2
	if bodyHeight < 5 {
		bodyHeight = 5
	}

	leftOuterW := int(float64(w) * 0.44)
	if leftOuterW < 12 {
		leftOuterW = 12
	}
	rightOuterW := w - leftOuterW
	if rightOuterW < 12 {
		rightOuterW = 12
		leftOuterW = maxInt(12, w-rightOuterW)
	}

	leftPane := m.renderLeftPane(leftOuterW, bodyHeight)
	rightPane := m.renderRightPane(rightOuterW, bodyHeight)

	body := lipgloss.JoinHorizontal(lipgloss.Top, leftPane, rightPane)
	return lipgloss.JoinVertical(lipgloss.Left, topBar, body, bottomBar)
}

func (m Model) renderTopBar(width int) string {
	repoName := "cartograph"
	if m.topology.RepoRoot != "" {
		base := filepath.Base(m.topology.RepoRoot)
		if base != "" && base != "." && base != string(filepath.Separator) {
			repoName = base
		}
	}

	mode := m.status.CollectorMode
	if mode == "" {
		mode = "IDLE"
	}

	var timeBadge string
	if m.status.Paused {
		offsetSec := 0.0
		ref := m.status.HistoryToMs
		if ref <= 0 {
			ref = m.lastLiveMs
		}
		if ref > 0 && m.currentTimestampMs > 0 && m.currentTimestampMs <= ref {
			offsetSec = float64(ref-m.currentTimestampMs) / 1000.0
		}
		timeBadge = m.st.pausedBadge.Render(fmt.Sprintf("⏸ -%.1fs PAUSED", offsetSec))
	} else {
		timeBadge = m.st.liveBadge.Render("● LIVE")
	}

	counts := m.st.coldInk.Render(fmt.Sprintf("%dN %dE", len(m.topology.Nodes), len(m.topology.Edges)))
	viewports := m.st.cyan.Render(fmt.Sprintf("3D:%d", m.status.ViewportCount))

	parts := []string{
		m.st.repoBadge.Render("◈ " + repoName),
		counts,
		m.st.modeBadge.Render(mode),
		timeBadge,
		viewports,
	}
	if m.toast != "" {
		parts = append(parts, m.st.toastStyle.Render("│ "+truncateStr(m.toast, maxInt(10, width/3))))
	}

	line := strings.Join(parts, " ")
	return m.st.topBar.Width(width).MaxHeight(1).Render(line)
}

func (m Model) renderBottomBar(width int) string {
	hints := "f: focus 3D  Enter: jump nvim  Space: pause  [/]: scrub ±1s  /: filter  s: sort  o: open web  q: quit"
	if m.searching {
		hints = "SEARCH MODE — type to filter symbols  Enter/Esc: exit search"
	}
	return m.st.bottomBar.Width(width).MaxHeight(1).Render(truncateStr(hints, maxInt(1, width-2)))
}

func (m Model) renderLeftPane(outerW, outerH int) string {
	innerW := maxInt(6, outerW-4)
	innerH := maxInt(3, outerH-2)

	header := m.st.paneTitle.Render(fmt.Sprintf("SYMBOLS (%d)", len(m.filtered))) +
		" " + m.st.muted.Render("["+m.sortMode.String()+"]")

	var searchLine string
	if m.searching {
		searchLine = m.st.searchBox.Width(innerW).Render("/ " + m.query + "█")
	} else if m.query != "" {
		searchLine = m.st.searchBox.Width(innerW).Render("/ " + m.query)
	} else {
		searchLine = m.st.muted.Render("/ press '/' to fuzzy filter")
	}

	listHeight := maxInt(1, innerH-2)

	// Adjust scroll offset for visible viewport.
	offset := m.listOffset
	if m.cursor < offset {
		offset = m.cursor
	}
	if m.cursor >= offset+listHeight {
		offset = m.cursor - listHeight + 1
	}
	if offset < 0 {
		offset = 0
	}

	rows := make([]string, 0, listHeight+2)
	rows = append(rows, truncateStr(header, innerW))
	rows = append(rows, searchLine)

	if len(m.filtered) == 0 {
		rows = append(rows, m.st.muted.Render("No matching symbols"))
	} else {
		end := offset + listHeight
		if end > len(m.filtered) {
			end = len(m.filtered)
		}
		for i := offset; i < end; i++ {
			rows = append(rows, m.renderSymbolRow(m.filtered[i], i == m.cursor, innerW))
		}
	}

	content := strings.Join(rows, "\n")
	return m.st.pane.Width(outerW - 2).Height(outerH - 2).Render(content)
}

func (m Model) renderSymbolRow(node graph.SymbolNode, selected bool, width int) string {
	tel := m.nodeHeat[node.ID]
	dot := m.heatIndicator(tel)
	kindTag := shortKind(node.Kind)
	callsStr := fmt.Sprintf("%4.0f/s", tel.CallsPerSec)
	if tel.CallsPerSec == 0 {
		callsStr = "   -/s"
	}

	// Reserve space for dot(2) + kind(5) + calls(7) + spaces(3) = 17 chars.
	nameWidth := width - 17
	if nameWidth < 4 {
		nameWidth = 4
	}
	name := truncateStr(node.Name, nameWidth)

	raw := fmt.Sprintf("%s %-*s %s %s", dot, nameWidth, name, m.st.coldInk.Render(kindTag), m.st.muted.Render(callsStr))
	if selected {
		prefix := m.st.cyan.Render("▸")
		plain := fmt.Sprintf("%s %-*s %s %s", prefix, maxInt(1, nameWidth-1), truncateStr(node.Name, maxInt(1, nameWidth-1)), kindTag, callsStr)
		return m.st.selectedRow.Width(width).Render(truncateStr(plain, width))
	}
	return raw
}

func (m Model) heatIndicator(tel graph.NodeTelemetry) string {
	switch {
	case tel.ErrorCount > 0:
		return m.st.crimson.Render("◆")
	case tel.CpuHeat >= 0.7:
		return m.st.orange.Render("●")
	case tel.CpuHeat >= 0.3:
		return m.st.amber.Render("●")
	case tel.CpuHeat > 0 || tel.CallsPerSec > 0:
		return m.st.cyan.Render("●")
	default:
		return m.st.coldInk.Render("○")
	}
}

func (m Model) renderRightPane(outerW, outerH int) string {
	innerW := maxInt(8, outerW-4)
	innerH := maxInt(3, outerH-2)

	node, ok := m.SelectedNode()
	if !ok {
		placeholder := m.st.paneTitle.Render("INSPECTOR") + "\n\n" +
			m.st.muted.Render("Waiting for topology snapshot or symbol selection...")
		return m.st.pane.Width(outerW - 2).Height(outerH - 2).Render(placeholder)
	}

	tel := m.nodeHeat[node.ID]
	lines := make([]string, 0, innerH)

	// Header: Symbol Name + Kind + Lang
	title := fmt.Sprintf("%s  %s", m.st.paneTitle.Render(truncateStr(node.Name, maxInt(4, innerW-16))),
		m.st.modeBadge.Render(strings.ToUpper(string(node.Kind))))
	lines = append(lines, title)

	// Signature
	if node.Signature != "" {
		lines = append(lines, m.st.cyan.Render(truncateStr(node.Signature, innerW)))
	}

	// File location
	loc := fmt.Sprintf("%s:%d-%d", node.File, node.StartLine, node.EndLine)
	lines = append(lines, m.st.muted.Render(truncateStr(loc, innerW)))
	lines = append(lines, m.st.coldInk.Render(strings.Repeat("─", minInt(innerW, 48))))

	// Static metrics
	metricsLine := fmt.Sprintf("%s %s  %s %s  %s %s  %s %s",
		m.st.label.Render("LOC"), m.st.value.Render(fmt.Sprintf("%d", node.Metrics.LOC)),
		m.st.label.Render("CC"), m.st.value.Render(fmt.Sprintf("%d", node.Metrics.Complexity)),
		m.st.label.Render("In"), m.st.value.Render(fmt.Sprintf("%d", node.Metrics.FanIn)),
		m.st.label.Render("Out"), m.st.value.Render(fmt.Sprintf("%d", node.Metrics.FanOut)),
	)
	lines = append(lines, metricsLine)

	// Live telemetry
	errStyle := m.st.value
	if tel.ErrorCount > 0 {
		errStyle = m.st.crimson
	}
	telLine := fmt.Sprintf("%s %s  %s %s  %s %s  %s %s",
		m.st.label.Render("Heat"), m.st.amber.Render(fmt.Sprintf("%.0f%%", tel.CpuHeat*100)),
		m.st.label.Render("Calls"), m.st.cyan.Render(fmt.Sprintf("%.1f/s", tel.CallsPerSec)),
		m.st.label.Render("Alloc"), m.st.value.Render(formatBytes(tel.AllocBytes)),
		m.st.label.Render("Err"), errStyle.Render(fmt.Sprintf("%d", tel.ErrorCount)),
	)
	lines = append(lines, telLine)

	// Activity Sparkline (recent 32 frames)
	sparkW := minInt(maxSparklineFrames, maxInt(8, innerW-12))
	spark := RenderSparkline(m.heatHistory[node.ID], sparkW)
	sparkStyle := m.st.cyan
	if tel.ErrorCount > 0 {
		sparkStyle = m.st.crimson
	} else if tel.CpuHeat >= 0.5 {
		sparkStyle = m.st.amber
	}
	lines = append(lines, fmt.Sprintf("%s %s", m.st.label.Render("Activity"), sparkStyle.Render(spark)))
	lines = append(lines, "")

	// Remaining height split between Callers (cyan) and Callees (amber).
	remaining := innerH - len(lines)
	if remaining > 0 {
		half := maxInt(2, remaining/2)
		callers := m.callers[node.ID]
		lines = append(lines, m.st.cyan.Bold(true).Render(fmt.Sprintf("CALLERS (%d)", len(callers))))
		if len(callers) == 0 {
			lines = append(lines, m.st.muted.Render("  (none)"))
		} else {
			limit := minInt(len(callers), maxInt(1, half-1))
			for i := 0; i < limit; i++ {
				c := callers[i]
				lines = append(lines, m.st.cyan.Render("  ← "+truncateStr(c.Name+" ("+c.File+")", maxInt(4, innerW-4))))
			}
		}

		callees := m.callees[node.ID]
		lines = append(lines, m.st.amber.Bold(true).Render(fmt.Sprintf("CALLEES (%d)", len(callees))))
		if len(callees) == 0 {
			lines = append(lines, m.st.muted.Render("  (none)"))
		} else {
			rem := innerH - len(lines)
			limit := minInt(len(callees), maxInt(1, rem))
			for i := 0; i < limit; i++ {
				c := callees[i]
				lines = append(lines, m.st.amber.Render("  → "+truncateStr(c.Name+" ("+c.File+")", maxInt(4, innerW-4))))
			}
		}
	}

	if len(lines) > innerH {
		lines = lines[:innerH]
	}

	return m.st.pane.Width(outerW - 2).Height(outerH - 2).Render(strings.Join(lines, "\n"))
}

func shortKind(k graph.SymbolKind) string {
	switch k {
	case graph.SymbolFunc:
		return "FUNC"
	case graph.SymbolMethod:
		return "METH"
	case graph.SymbolStruct:
		return "TYPE"
	case graph.SymbolInterface:
		return "IFAC"
	case graph.SymbolFile:
		return "FILE"
	default:
		return "SYMB"
	}
}

func formatBytes(b uint64) string {
	switch {
	case b >= 1<<20:
		return fmt.Sprintf("%.1fMB", float64(b)/(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.1fKB", float64(b)/(1<<10))
	default:
		return fmt.Sprintf("%dB", b)
	}
}

func truncateStr(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	if maxLen == 1 {
		return "…"
	}
	return string(runes[:maxLen-1]) + "…"
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
