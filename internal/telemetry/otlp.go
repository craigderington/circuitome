package telemetry

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cartograph/cartograph/pkg/graph"
)

const (
	defaultOTLPAddr    = ":4318"
	maxOTLPRequestSize = 16 << 20 // 16 MiB
)

// OTLPCollector ingests OpenTelemetry HTTP/JSON traces on POST /v1/traces
// and projects spans onto TopologySnapshot nodes and call-graph conduits.
type OTLPCollector struct {
	addr string
	topo TopologySource

	mu        sync.RWMutex
	boundAddr string
}

// NewOTLPCollector creates an OTLP HTTP/JSON trace collector.
// If addr is empty, it defaults to ":4318".
func NewOTLPCollector(addr string, topo TopologySource) *OTLPCollector {
	if strings.TrimSpace(addr) == "" {
		addr = defaultOTLPAddr
	}
	return &OTLPCollector{
		addr: addr,
		topo: topo,
	}
}

// Name returns the canonical collector mode label.
func (c *OTLPCollector) Name() string {
	return "OTLP"
}

// Addr returns the listening address once started, or the configured address.
func (c *OTLPCollector) Addr() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.boundAddr != "" {
		return c.boundAddr
	}
	return c.addr
}

// Start launches the OTLP HTTP server on the configured address and shuts it
// down gracefully when ctx is canceled.
func (c *OTLPCollector) Start(ctx context.Context, emit func(graph.RuntimePulseBatch)) error {
	if ctx.Err() != nil {
		return nil
	}

	ln, err := net.Listen("tcp", c.addr)
	if err != nil {
		return err
	}

	c.mu.Lock()
	c.boundAddr = ln.Addr().String()
	c.mu.Unlock()

	srv := &http.Server{
		Handler:           c.Handler(emit),
		ReadHeaderTimeout: 5 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ln)
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		err := <-errCh
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

// Handler returns an http.Handler serving OTLP/HTTP JSON trace ingestion at
// POST /v1/traces.
func (c *OTLPCollector) Handler(emit func(graph.RuntimePulseBatch)) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/traces", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		bodyReader := io.Reader(io.LimitReader(r.Body, maxOTLPRequestSize))
		if strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip") {
			gz, err := gzip.NewReader(bodyReader)
			if err != nil {
				http.Error(w, "invalid gzip body", http.StatusBadRequest)
				return
			}
			defer gz.Close()
			bodyReader = io.LimitReader(gz, maxOTLPRequestSize)
		}

		var payload otlpTraceRequest
		if err := json.NewDecoder(bodyReader).Decode(&payload); err != nil {
			http.Error(w, "invalid OTLP JSON payload", http.StatusBadRequest)
			return
		}

		var topo graph.TopologySnapshot
		if c.topo != nil {
			topo = c.topo()
		}

		batch := spansToPulseBatch(payload, topo, time.Now().UnixMilli())
		if emit != nil && (len(batch.NodeHeat) > 0 || len(batch.EdgePulses) > 0) {
			emit(batch)
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"partialSuccess":{}}`))
	})
	return mux
}

// --- OTLP JSON wire models (subset needed for trace ingestion) ---

type otlpTraceRequest struct {
	ResourceSpans []otlpResourceSpans `json:"resourceSpans"`
}

type otlpResourceSpans struct {
	ScopeSpans                  []otlpScopeSpans `json:"scopeSpans"`
	InstrumentationLibrarySpans []otlpScopeSpans `json:"instrumentationLibrarySpans"`
}

type otlpScopeSpans struct {
	Spans []otlpSpan `json:"spans"`
}

type otlpSpan struct {
	TraceID           string          `json:"traceId"`
	SpanID            string          `json:"spanId"`
	ParentSpanID      string          `json:"parentSpanId"`
	Name              string          `json:"name"`
	StartTimeUnixNano flexInt64       `json:"startTimeUnixNano"`
	EndTimeUnixNano   flexInt64       `json:"endTimeUnixNano"`
	Attributes        []otlpAttribute `json:"attributes"`
	Status            *otlpStatus     `json:"status"`
}

type otlpAttribute struct {
	Key   string       `json:"key"`
	Value otlpAnyValue `json:"value"`
}

type otlpAnyValue struct {
	StringValue *string    `json:"stringValue"`
	IntValue    *flexInt64 `json:"intValue"`
	DoubleValue *float64   `json:"doubleValue"`
	BoolValue   *bool      `json:"boolValue"`
}

type otlpStatus struct {
	Code    otlpStatusCode `json:"code"`
	Message string         `json:"message"`
}

type flexInt64 int64

func (f *flexInt64) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*f = 0
		return nil
	}
	if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
		unq, err := strconv.Unquote(trimmed)
		if err != nil {
			return err
		}
		if unq == "" {
			*f = 0
			return nil
		}
		v, err := strconv.ParseInt(unq, 10, 64)
		if err != nil {
			return err
		}
		*f = flexInt64(v)
		return nil
	}
	v, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil {
		return err
	}
	*f = flexInt64(v)
	return nil
}

type otlpStatusCode struct {
	isError bool
}

func (s *otlpStatusCode) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		s.isError = false
		return nil
	}
	if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
		unq, err := strconv.Unquote(trimmed)
		if err != nil {
			return err
		}
		upper := strings.ToUpper(strings.TrimSpace(unq))
		s.isError = upper == "STATUS_CODE_ERROR" || upper == "ERROR" || upper == "2"
		return nil
	}
	v, err := strconv.Atoi(trimmed)
	if err != nil {
		return err
	}
	s.isError = v == 2
	return nil
}

type resolvedSpan struct {
	span    otlpSpan
	nodeID  string
	isError bool
	alloc   uint64
	heat    float64
}

func spansToPulseBatch(req otlpTraceRequest, topo graph.TopologySnapshot, fallbackNowMs int64) graph.RuntimePulseBatch {
	batch := graph.RuntimePulseBatch{
		TimestampMs: fallbackNowMs,
		NodeHeat:    make(map[string]graph.NodeTelemetry),
		EdgePulses:  make([]graph.EdgePulse, 0),
	}

	if len(topo.Nodes) == 0 {
		return batch
	}

	nodes := sortedNodeCopy(topo.Nodes)

	var allSpans []otlpSpan
	for _, rs := range req.ResourceSpans {
		for _, ss := range rs.ScopeSpans {
			allSpans = append(allSpans, ss.Spans...)
		}
		for _, ss := range rs.InstrumentationLibrarySpans {
			allSpans = append(allSpans, ss.Spans...)
		}
	}
	if len(allSpans) == 0 {
		return batch
	}

	var latestNano int64
	resolved := make([]resolvedSpan, 0, len(allSpans))
	spanToNode := make(map[string]string, len(allSpans))
	spanIsError := make(map[string]bool, len(allSpans))

	for _, sp := range allSpans {
		if int64(sp.EndTimeUnixNano) > latestNano {
			latestNano = int64(sp.EndTimeUnixNano)
		} else if int64(sp.StartTimeUnixNano) > latestNano {
			latestNano = int64(sp.StartTimeUnixNano)
		}

		attrs := extractSpanAttrs(sp.Attributes)
		nodeID := matchSpanToNode(sp.Name, attrs, nodes)
		if nodeID == "" {
			continue
		}

		isErr := sp.Status != nil && sp.Status.Code.isError
		durMs := 0.0
		if sp.EndTimeUnixNano > sp.StartTimeUnixNano && sp.StartTimeUnixNano > 0 {
			durMs = float64(sp.EndTimeUnixNano-sp.StartTimeUnixNano) / 1e6
		}

		heat := 0.40
		if durMs > 0 {
			heat = clamp01(0.30 + (durMs/100.0)*0.70)
		}
		if isErr && heat < 0.85 {
			heat = 0.85
		}

		cur := batch.NodeHeat[nodeID]
		cur.CallsPerSec += 1.0
		if heat > cur.CpuHeat {
			cur.CpuHeat = heat
		} else {
			cur.CpuHeat = clamp01(cur.CpuHeat + heat*0.15)
		}
		cur.AllocBytes += attrs.allocBytes
		if isErr {
			cur.ErrorCount++
		}
		batch.NodeHeat[nodeID] = cur

		if sp.SpanID != "" {
			spanToNode[sp.SpanID] = nodeID
			if isErr {
				spanIsError[sp.SpanID] = true
			}
		}

		resolved = append(resolved, resolvedSpan{
			span:    sp,
			nodeID:  nodeID,
			isError: isErr,
			alloc:   attrs.allocBytes,
			heat:    heat,
		})
	}

	if latestNano > 0 {
		batch.TimestampMs = latestNano / 1e6
	}

	// Build edge lookup (source -> target -> []CallEdge).
	type edgeKey struct {
		src string
		dst string
	}
	staticEdges := make(map[edgeKey][]graph.CallEdge, len(topo.Edges))
	for _, e := range topo.Edges {
		k := edgeKey{src: e.SourceID, dst: e.TargetID}
		staticEdges[k] = append(staticEdges[k], e)
	}

	pulseMap := make(map[string]graph.EdgePulse)
	addPulse := func(edgeID string, intensity float64, kind graph.PulseKind) {
		intensity = clamp01(intensity)
		if existing, ok := pulseMap[edgeID]; ok {
			if pulseKindPriority(kind) > pulseKindPriority(existing.Kind) {
				existing.Kind = kind
			}
			if intensity > existing.Intensity {
				existing.Intensity = intensity
			}
			pulseMap[edgeID] = existing
			return
		}
		pulseMap[edgeID] = graph.EdgePulse{
			EdgeID:    edgeID,
			Intensity: intensity,
			Kind:      kind,
		}
	}

	// 1. Fire EdgePulses for explicit parent->child span relationships.
	for _, r := range resolved {
		if r.span.ParentSpanID == "" {
			continue
		}
		parentNodeID, ok := spanToNode[r.span.ParentSpanID]
		if !ok || parentNodeID == "" || parentNodeID == r.nodeID {
			continue
		}

		kind := graph.PulseNormal
		if r.isError || spanIsError[r.span.ParentSpanID] {
			kind = graph.PulseError
		} else if r.alloc > 0 {
			kind = graph.PulseAlloc
		}

		intensity := r.heat
		if kind == graph.PulseError && intensity < 0.9 {
			intensity = 0.9
		}

		if matches := staticEdges[edgeKey{src: parentNodeID, dst: r.nodeID}]; len(matches) > 0 {
			for _, e := range matches {
				addPulse(e.ID, intensity, kind)
			}
		} else {
			// Fallback canonical parent->child edge ID for dynamic dispatch.
			addPulse(parentNodeID+"->"+r.nodeID+":call", intensity, kind)
		}
	}

	// 2. Also fire any static CallEdges whose endpoints were both active in this batch.
	for _, e := range topo.Edges {
		srcHeat, srcOK := batch.NodeHeat[e.SourceID]
		dstHeat, dstOK := batch.NodeHeat[e.TargetID]
		if !srcOK || !dstOK {
			continue
		}
		kind := graph.PulseNormal
		if srcHeat.ErrorCount > 0 || dstHeat.ErrorCount > 0 {
			kind = graph.PulseError
		} else if srcHeat.AllocBytes > 0 || dstHeat.AllocBytes > 0 {
			kind = graph.PulseAlloc
		}
		intensity := clamp01((srcHeat.CpuHeat + dstHeat.CpuHeat) / 2.0)
		if intensity < 0.3 {
			intensity = 0.3
		}
		addPulse(e.ID, intensity, kind)
	}

	batch.EdgePulses = make([]graph.EdgePulse, 0, len(pulseMap))
	for _, p := range pulseMap {
		batch.EdgePulses = append(batch.EdgePulses, p)
	}
	sort.Slice(batch.EdgePulses, func(i, j int) bool {
		return batch.EdgePulses[i].EdgeID < batch.EdgePulses[j].EdgeID
	})

	return batch
}

type spanCodeAttrs struct {
	filepath   string
	function   string
	namespace  string
	lineno     int
	allocBytes uint64
}

func extractSpanAttrs(attrs []otlpAttribute) spanCodeAttrs {
	var out spanCodeAttrs
	for _, a := range attrs {
		switch a.Key {
		case "code.filepath", "code.file.path":
			if a.Value.StringValue != nil {
				out.filepath = *a.Value.StringValue
			}
		case "code.function", "code.function.name":
			if a.Value.StringValue != nil {
				out.function = *a.Value.StringValue
			}
		case "code.namespace":
			if a.Value.StringValue != nil {
				out.namespace = *a.Value.StringValue
			}
		case "code.lineno", "code.line.number":
			if a.Value.IntValue != nil {
				out.lineno = int(*a.Value.IntValue)
			} else if a.Value.StringValue != nil {
				if n, err := strconv.Atoi(strings.TrimSpace(*a.Value.StringValue)); err == nil {
					out.lineno = n
				}
			}
		case "alloc.bytes", "cartograph.alloc_bytes":
			if a.Value.IntValue != nil && *a.Value.IntValue > 0 {
				out.allocBytes = uint64(*a.Value.IntValue)
			}
		}
	}
	return out
}

// matchSpanToNode resolves an OTLP span onto a SymbolNode.ID using strict priority:
//  1. Exact SymbolNode.ID match (via span name, code.function, or namespace.function)
//  2. File path + line number containment (narrowest enclosing symbol wins)
//  3. File path + function/span name match
//  4. Function name / ID suffix match
func matchSpanToNode(spanName string, attrs spanCodeAttrs, nodes []graph.SymbolNode) string {
	candidates := make([]string, 0, 3)
	if attrs.namespace != "" && attrs.function != "" {
		candidates = append(candidates, attrs.namespace+"."+attrs.function)
	}
	if attrs.function != "" {
		candidates = append(candidates, attrs.function)
	}
	if spanName != "" {
		candidates = append(candidates, spanName)
	}

	// 1. Exact ID match.
	for _, cand := range candidates {
		for _, n := range nodes {
			if n.ID == cand {
				return n.ID
			}
		}
	}

	// 2. File + line containment (narrowest span wins).
	if attrs.filepath != "" && attrs.lineno > 0 {
		bestID := ""
		bestSpan := int(^uint(0) >> 1)
		bestPrio := 99
		for _, n := range nodes {
			if !fileMatches(attrs.filepath, n.File) {
				continue
			}
			if n.StartLine > 0 && attrs.lineno >= n.StartLine && (n.EndLine == 0 || attrs.lineno <= n.EndLine) {
				lineSpan := n.EndLine - n.StartLine
				if lineSpan < 0 {
					lineSpan = 1000000
				}
				prio := symbolKindPriority(n.Kind)
				if bestID == "" || prio < bestPrio || (prio == bestPrio && lineSpan < bestSpan) {
					bestID = n.ID
					bestSpan = lineSpan
					bestPrio = prio
				}
			}
		}
		if bestID != "" {
			return bestID
		}
	}

	// 3. File + name match.
	if attrs.filepath != "" {
		for _, cand := range candidates {
			base := baseSymbolName(cand)
			canon := canonicalFuncName(cand)
			for _, n := range nodes {
				if !fileMatches(attrs.filepath, n.File) {
					continue
				}
				if n.Name == cand || n.Name == base || canonicalFuncName(n.Name) == canon {
					return n.ID
				}
			}
		}
	}

	// 4. Function name / ID suffix match.
	for _, cand := range candidates {
		canon := canonicalFuncName(cand)
		base := baseSymbolName(cand)

		// Prefer suffix match on full ID (e.g. "pkg/engine.Start" vs "github.com/.../pkg/engine.Start").
		for _, n := range nodes {
			canonID := canonicalFuncName(n.ID)
			if strings.HasSuffix(canon, "/"+canonID) || strings.HasSuffix(canonID, "/"+canon) ||
				strings.HasSuffix(canon, "."+canonID) || strings.HasSuffix(canonID, "."+canon) {
				return n.ID
			}
		}
		// Fallback to exact symbol Name match.
		for _, n := range nodes {
			if n.Name == cand || n.Name == base || canonicalFuncName(n.Name) == canon {
				return n.ID
			}
		}
	}

	return ""
}
