package graph

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func sampleTopology() TopologySnapshot {
	return TopologySnapshot{
		SchemaVersion: SchemaVersion,
		RepoRoot:      "/workspace/demo",
		GeneratedAt:   time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
		Revision:      7,
		Districts: []District{
			{
				ID:     "pkg/engine",
				Name:   "engine",
				Path:   "pkg/engine",
				Bounds: Rect2D{X: 0, Z: 0, W: 40, D: 30},
			},
		},
		Nodes: []SymbolNode{
			{
				ID:         "pkg/engine.Start",
				Name:       "Start",
				Signature:  "func Start(ctx context.Context) error",
				Kind:       SymbolFunc,
				Lang:       "go",
				File:       "pkg/engine/engine.go",
				StartLine:  12,
				EndLine:    44,
				DistrictID: "pkg/engine",
				Metrics:    SymbolMetrics{LOC: 33, Complexity: 4, FanIn: 2, FanOut: 3},
				Pos:        Vec3{X: 10, Y: 0, Z: 8},
				Size:       Size3{W: 2.5, H: 8.2, D: 2.5},
			},
			{
				ID:         "pkg/engine.Tick",
				Name:       "Tick",
				Signature:  "func Tick(dt float64)",
				Kind:       SymbolMethod,
				Lang:       "go",
				File:       "pkg/engine/engine.go",
				StartLine:  46,
				EndLine:    72,
				DistrictID: "pkg/engine",
				Metrics:    SymbolMetrics{LOC: 27, Complexity: 3, FanIn: 1, FanOut: 1},
				Pos:        Vec3{X: 18, Y: 0, Z: 8},
				Size:       Size3{W: 2.0, H: 6.4, D: 2.0},
			},
		},
		Edges: []CallEdge{
			{
				ID:       "pkg/engine.Start->pkg/engine.Tick:call",
				SourceID: "pkg/engine.Start",
				TargetID: "pkg/engine.Tick",
				Kind:     EdgeCall,
				Weight:   1.5,
			},
		},
	}
}

func TestTopologySnapshotRoundTrip(t *testing.T) {
	orig := sampleTopology()
	if err := orig.Validate(); err != nil {
		t.Fatalf("sampleTopology failed validation: %v", err)
	}

	raw, err := json.Marshal(orig)
	if err != nil {
		t.Fatalf("marshal TopologySnapshot: %v", err)
	}

	var decoded TopologySnapshot
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal TopologySnapshot: %v", err)
	}

	if !reflect.DeepEqual(orig, decoded) {
		t.Fatalf("round-trip mismatch:\norig:    %+v\ndecoded: %+v", orig, decoded)
	}

	// Deterministic serialization check: marshaling again must be byte-identical.
	raw2, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("re-marshal TopologySnapshot: %v", err)
	}
	if string(raw) != string(raw2) {
		t.Fatalf("non-deterministic JSON serialization:\n%s\nvs\n%s", raw, raw2)
	}
}

func TestTopologySnapshotValidationErrors(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*TopologySnapshot)
	}{
		{
			name:   "missing schemaVersion",
			mutate: func(s *TopologySnapshot) { s.SchemaVersion = "" },
		},
		{
			name:   "missing repoRoot",
			mutate: func(s *TopologySnapshot) { s.RepoRoot = "" },
		},
		{
			name: "duplicate district id",
			mutate: func(s *TopologySnapshot) {
				s.Districts = append(s.Districts, s.Districts[0])
			},
		},
		{
			name: "unknown node district",
			mutate: func(s *TopologySnapshot) {
				s.Nodes[0].DistrictID = "does/not/exist"
			},
		},
		{
			name: "unknown edge target",
			mutate: func(s *TopologySnapshot) {
				s.Edges[0].TargetID = "missing.Node"
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			snap := sampleTopology()
			tc.mutate(&snap)
			if err := snap.Validate(); err == nil {
				t.Fatalf("expected validation error for %s, got nil", tc.name)
			}
		})
	}
}

func TestWSEnvelopeRoundTrip(t *testing.T) {
	paused := true
	topo := sampleTopology()
	envelopes := []WSEnvelope{
		{
			Type:     WSMessageTopology,
			Topology: &topo,
		},
		{
			Type: WSMessagePulse,
			Pulse: &RuntimePulseBatch{
				TimestampMs: 1733680000123,
				NodeHeat: map[string]NodeTelemetry{
					"pkg/engine.Start": {
						CallsPerSec: 120.5,
						CpuHeat:     0.82,
						AllocBytes:  4096,
						ErrorCount:  1,
					},
				},
				EdgePulses: []EdgePulse{
					{
						EdgeID:    "pkg/engine.Start->pkg/engine.Tick:call",
						Intensity: 0.95,
						Kind:      PulseNormal,
					},
				},
			},
		},
		{
			Type: WSMessageControl,
			Control: &ControlMessage{
				Type:   ControlSetPaused,
				Paused: &paused,
			},
		},
		{
			Type: WSMessageStatus,
			Status: &ServerStatus{
				CollectorMode: "DEMO",
				Paused:        false,
				ViewportCount: 2,
				HistoryFromMs: 1733679940000,
				HistoryToMs:   1733680000000,
			},
		},
	}

	for _, env := range envelopes {
		raw, err := json.Marshal(env)
		if err != nil {
			t.Fatalf("marshal %s: %v", env.Type, err)
		}
		var got WSEnvelope
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal %s: %v", env.Type, err)
		}
		if !reflect.DeepEqual(env, got) {
			t.Fatalf("envelope %s round-trip mismatch:\nwant: %+v\ngot:  %+v", env.Type, env, got)
		}
	}
}

func TestControlMessageValidation(t *testing.T) {
	paused := false
	valid := []ControlMessage{
		{Type: ControlFocusNode, NodeID: "pkg/engine.Start"},
		{Type: ControlJumpEditor, File: "pkg/engine/engine.go", Line: 12},
		{Type: ControlScrubTime, TimestampMs: 1733680000000},
		{Type: ControlSetPaused, Paused: &paused},
		{Type: ControlFilterQuery, Query: "Start"},
		{Type: ControlFilterQuery, Query: ""},
	}
	for _, msg := range valid {
		if err := msg.Validate(); err != nil {
			t.Fatalf("expected valid control message %+v, got error: %v", msg, err)
		}
	}

	invalid := []ControlMessage{
		{Type: ControlFocusNode},
		{Type: ControlJumpEditor},
		{Type: ControlScrubTime, TimestampMs: 0},
		{Type: ControlSetPaused},
		{Type: ControlType("unknown")},
	}
	for _, msg := range invalid {
		if err := msg.Validate(); err == nil {
			t.Fatalf("expected invalid control message %+v to fail validation", msg)
		}
	}
}
