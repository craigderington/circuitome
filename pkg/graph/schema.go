package graph

import (
	"errors"
	"fmt"
	"time"
)

// SchemaVersion is the canonical wire-format version shared between Go and web/src/types/graph.ts.
const SchemaVersion = "1.0.0"

// SymbolKind classifies a monolith node in the 3D circuit city.
type SymbolKind string

const (
	SymbolFunc      SymbolKind = "func"
	SymbolMethod    SymbolKind = "method"
	SymbolStruct    SymbolKind = "struct"
	SymbolInterface SymbolKind = "interface"
	SymbolFile      SymbolKind = "file"
)

// EdgeKind classifies a conduit between two symbols.
type EdgeKind string

const (
	EdgeCall       EdgeKind = "call"
	EdgeImport     EdgeKind = "import"
	EdgeImplements EdgeKind = "implements"
)

// PulseKind classifies an active runtime signal traveling along an edge.
type PulseKind string

const (
	PulseNormal PulseKind = "normal"
	PulseAlloc  PulseKind = "alloc"
	PulseError  PulseKind = "error"
)

// ControlType enumerates bidirectional WebSocket control commands.
type ControlType string

const (
	ControlFocusNode   ControlType = "focus_node"
	ControlJumpEditor  ControlType = "jump_editor"
	ControlScrubTime   ControlType = "scrub_time"
	ControlSetPaused   ControlType = "set_paused"
	ControlFilterQuery ControlType = "filter_query"
)

// WSMessageType identifies the payload carried by a multiplexed /ws frame.
type WSMessageType string

const (
	WSMessageTopology WSMessageType = "topology"
	WSMessagePulse    WSMessageType = "pulse"
	WSMessageControl  WSMessageType = "control"
	WSMessageStatus   WSMessageType = "status"
)

// Rect2D defines a district's horizontal footprint on the XZ ground plane.
type Rect2D struct {
	X float64 `json:"x"`
	Z float64 `json:"z"`
	W float64 `json:"w"`
	D float64 `json:"d"`
}

// Vec3 defines a 3D world-space position (Y is vertical elevation).
type Vec3 struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	Z float64 `json:"z"`
}

// Size3 defines a monolith's 3D dimensions (width, height, depth).
type Size3 struct {
	W float64 `json:"w"`
	H float64 `json:"h"`
	D float64 `json:"d"`
}

// District represents a package or directory platform in the circuit city.
type District struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Path   string `json:"path"`
	Bounds Rect2D `json:"bounds"`
}

// SymbolMetrics holds static complexity and structural graph metrics for a symbol.
type SymbolMetrics struct {
	LOC        int `json:"loc"`
	Complexity int `json:"complexity"`
	FanIn      int `json:"fanIn"`
	FanOut     int `json:"fanOut"`
}

// SymbolNode represents a single building/monolith in the circuit city.
type SymbolNode struct {
	ID         string        `json:"id"`
	Name       string        `json:"name"`
	Signature  string        `json:"signature,omitempty"`
	Kind       SymbolKind    `json:"kind"`
	Lang       string        `json:"lang"`
	File       string        `json:"file"`
	StartLine  int           `json:"startLine"`
	EndLine    int           `json:"endLine"`
	DistrictID string        `json:"districtId"`
	Metrics    SymbolMetrics `json:"metrics"`
	Pos        Vec3          `json:"pos"`
	Size       Size3         `json:"size"`
}

// CallEdge represents a directed call, import, or interface-implementation conduit.
type CallEdge struct {
	ID       string   `json:"id"`
	SourceID string   `json:"sourceId"`
	TargetID string   `json:"targetId"`
	Kind     EdgeKind `json:"kind"`
	Weight   float64  `json:"weight"`
}

// TopologySnapshot is the complete deterministic spatial graph of a repository.
type TopologySnapshot struct {
	SchemaVersion string       `json:"schemaVersion"`
	RepoRoot      string       `json:"repoRoot"`
	GeneratedAt   time.Time    `json:"generatedAt"`
	Revision      uint64       `json:"revision"`
	Districts     []District   `json:"districts"`
	Nodes         []SymbolNode `json:"nodes"`
	Edges         []CallEdge   `json:"edges"`
}

// NodeTelemetry holds instantaneous runtime execution heat for a single symbol.
type NodeTelemetry struct {
	CallsPerSec float64 `json:"callsPerSec"`
	CpuHeat     float64 `json:"cpuHeat"`
	AllocBytes  uint64  `json:"allocBytes"`
	ErrorCount  uint64  `json:"errorCount"`
}

// EdgePulse represents an energy packet firing along a call-graph conduit.
type EdgePulse struct {
	EdgeID    string    `json:"edgeId"`
	Intensity float64   `json:"intensity"`
	Kind      PulseKind `json:"kind"`
}

// RuntimePulseBatch is streamed at 20-30 Hz over /ws and stored in the 60s ring buffer.
type RuntimePulseBatch struct {
	TimestampMs int64                    `json:"timestampMs"`
	NodeHeat    map[string]NodeTelemetry `json:"nodeHeat"`
	EdgePulses  []EdgePulse              `json:"edgePulses"`
}

// ControlMessage carries bidirectional commands between Web UI, Server, and TUI.
type ControlMessage struct {
	Type        ControlType `json:"type"`
	NodeID      string      `json:"nodeId,omitempty"`
	File        string      `json:"file,omitempty"`
	Line        int         `json:"line,omitempty"`
	TimestampMs int64       `json:"timestampMs,omitempty"`
	Paused      *bool       `json:"paused,omitempty"`
	Query       string      `json:"query,omitempty"`
}

// ServerStatus summarizes live hub state for both TUI and Web HUD status bars.
type ServerStatus struct {
	CollectorMode string `json:"collectorMode"`
	Paused        bool   `json:"paused"`
	ViewportCount int    `json:"viewportCount"`
	HistoryFromMs int64  `json:"historyFromMs"`
	HistoryToMs   int64  `json:"historyToMs"`
}

// WSEnvelope is the top-level multiplexed WebSocket frame on GET /ws.
type WSEnvelope struct {
	Type     WSMessageType      `json:"type"`
	Topology *TopologySnapshot  `json:"topology,omitempty"`
	Pulse    *RuntimePulseBatch `json:"pulse,omitempty"`
	Control  *ControlMessage    `json:"control,omitempty"`
	Status   *ServerStatus      `json:"status,omitempty"`
}

// Validate checks basic structural invariants of a TopologySnapshot.
func (s TopologySnapshot) Validate() error {
	if s.SchemaVersion == "" {
		return errors.New("topology snapshot missing schemaVersion")
	}
	if s.RepoRoot == "" {
		return errors.New("topology snapshot missing repoRoot")
	}

	districtIDs := make(map[string]struct{}, len(s.Districts))
	for _, d := range s.Districts {
		if d.ID == "" {
			return errors.New("district missing id")
		}
		if _, dup := districtIDs[d.ID]; dup {
			return fmt.Errorf("duplicate district id %q", d.ID)
		}
		districtIDs[d.ID] = struct{}{}
	}

	nodeIDs := make(map[string]struct{}, len(s.Nodes))
	for _, n := range s.Nodes {
		if n.ID == "" {
			return errors.New("node missing id")
		}
		if _, dup := nodeIDs[n.ID]; dup {
			return fmt.Errorf("duplicate node id %q", n.ID)
		}
		if n.DistrictID != "" {
			if _, ok := districtIDs[n.DistrictID]; !ok {
				return fmt.Errorf("node %q references unknown district %q", n.ID, n.DistrictID)
			}
		}
		nodeIDs[n.ID] = struct{}{}
	}

	edgeIDs := make(map[string]struct{}, len(s.Edges))
	for _, e := range s.Edges {
		if e.ID == "" {
			return errors.New("edge missing id")
		}
		if _, dup := edgeIDs[e.ID]; dup {
			return fmt.Errorf("duplicate edge id %q", e.ID)
		}
		if _, ok := nodeIDs[e.SourceID]; !ok {
			return fmt.Errorf("edge %q references unknown sourceId %q", e.ID, e.SourceID)
		}
		if _, ok := nodeIDs[e.TargetID]; !ok {
			return fmt.Errorf("edge %q references unknown targetId %q", e.ID, e.TargetID)
		}
		edgeIDs[e.ID] = struct{}{}
	}

	return nil
}

// Validate checks basic structural invariants of a ControlMessage.
func (c ControlMessage) Validate() error {
	switch c.Type {
	case ControlFocusNode:
		if c.NodeID == "" {
			return errors.New("focus_node requires nodeId")
		}
	case ControlJumpEditor:
		if c.File == "" && c.NodeID == "" {
			return errors.New("jump_editor requires file or nodeId")
		}
	case ControlScrubTime:
		if c.TimestampMs <= 0 {
			return errors.New("scrub_time requires positive timestampMs")
		}
	case ControlSetPaused:
		if c.Paused == nil {
			return errors.New("set_paused requires paused boolean")
		}
	case ControlFilterQuery:
		// Empty query clears the filter.
	default:
		return fmt.Errorf("unknown control message type %q", c.Type)
	}
	return nil
}
