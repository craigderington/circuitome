package telemetry

import (
	"context"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cartograph/cartograph/pkg/graph"
)

// TopologySource returns the latest static codebase topology snapshot so
// collectors can map live execution signals onto known SymbolNodes and CallEdges.
type TopologySource func() graph.TopologySnapshot

// Collector ingests or synthesizes live runtime telemetry and emits
// RuntimePulseBatch frames until ctx is canceled or the run completes.
type Collector interface {
	Name() string
	Start(ctx context.Context, emit func(graph.RuntimePulseBatch)) error
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func normalizePath(p string) string {
	if p == "" {
		return ""
	}
	p = strings.ReplaceAll(p, "\\", "/")
	p = filepath.ToSlash(filepath.Clean(p))
	return strings.TrimPrefix(p, "./")
}

func fileMatches(candidate, nodeFile string) bool {
	c := normalizePath(candidate)
	n := normalizePath(nodeFile)
	if c == "" || n == "" {
		return false
	}
	if c == n {
		return true
	}
	if strings.HasSuffix(c, "/"+n) || strings.HasSuffix(n, "/"+c) {
		return true
	}
	return false
}

// canonicalFuncName strips Go receiver pointer syntax and closure suffixes
// to aid fuzzy symbol resolution (e.g. "(*Worker).Tick.func1" -> "Worker.Tick").
func canonicalFuncName(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "(*", "")
	s = strings.ReplaceAll(s, "(", "")
	s = strings.ReplaceAll(s, ")", "")
	// Strip trailing Go anonymous closure markers like ".func1" or ".func2.1".
	for {
		idx := strings.LastIndex(s, ".func")
		if idx <= 0 {
			break
		}
		tail := s[idx+5:]
		if isDigitsAndDots(tail) {
			s = s[:idx]
			continue
		}
		break
	}
	return s
}

func isDigitsAndDots(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if (s[i] < '0' || s[i] > '9') && s[i] != '.' {
			return false
		}
	}
	return true
}

func baseSymbolName(s string) string {
	s = canonicalFuncName(s)
	if idx := strings.LastIndex(s, "."); idx >= 0 && idx+1 < len(s) {
		return s[idx+1:]
	}
	return s
}

func symbolKindPriority(k graph.SymbolKind) int {
	switch k {
	case graph.SymbolFunc, graph.SymbolMethod:
		return 0
	case graph.SymbolStruct, graph.SymbolInterface:
		return 1
	default:
		return 2
	}
}

func sortedNodeCopy(nodes []graph.SymbolNode) []graph.SymbolNode {
	out := make([]graph.SymbolNode, len(nodes))
	copy(out, nodes)
	sort.Slice(out, func(i, j int) bool {
		if pi, pj := symbolKindPriority(out[i].Kind), symbolKindPriority(out[j].Kind); pi != pj {
			return pi < pj
		}
		return out[i].ID < out[j].ID
	})
	return out
}
