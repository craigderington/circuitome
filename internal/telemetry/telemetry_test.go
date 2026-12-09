package telemetry

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/circuitome/circuitome/pkg/graph"
)

func sampleTestTopology() graph.TopologySnapshot {
	return graph.TopologySnapshot{
		SchemaVersion: graph.SchemaVersion,
		RepoRoot:      "/workspace/circuitome",
		GeneratedAt:   time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
		Revision:      3,
		Districts: []graph.District{
			{ID: "pkg/engine", Name: "engine", Path: "pkg/engine"},
			{ID: "internal/ast", Name: "ast", Path: "internal/ast"},
			{ID: "internal/store", Name: "store", Path: "internal/store"},
		},
		Nodes: []graph.SymbolNode{
			{
				ID:         "pkg/engine.Start",
				Name:       "Start",
				Kind:       graph.SymbolFunc,
				Lang:       "go",
				File:       "pkg/engine/engine.go",
				StartLine:  10,
				EndLine:    45,
				DistrictID: "pkg/engine",
				Metrics:    graph.SymbolMetrics{LOC: 36, Complexity: 6, FanIn: 4, FanOut: 2},
			},
			{
				ID:         "pkg/engine.(*Worker).Tick",
				Name:       "Tick",
				Kind:       graph.SymbolMethod,
				Lang:       "go",
				File:       "pkg/engine/worker.go",
				StartLine:  20,
				EndLine:    60,
				DistrictID: "pkg/engine",
				Metrics:    graph.SymbolMetrics{LOC: 41, Complexity: 8, FanIn: 3, FanOut: 2},
			},
			{
				ID:         "internal/ast.ParseFile",
				Name:       "ParseFile",
				Kind:       graph.SymbolFunc,
				Lang:       "go",
				File:       "internal/ast/parser.go",
				StartLine:  15,
				EndLine:    80,
				DistrictID: "internal/ast",
				Metrics:    graph.SymbolMetrics{LOC: 66, Complexity: 10, FanIn: 2, FanOut: 2},
			},
			{
				ID:         "internal/store.SaveSnapshot",
				Name:       "SaveSnapshot",
				Kind:       graph.SymbolFunc,
				Lang:       "go",
				File:       "internal/store/store.go",
				StartLine:  5,
				EndLine:    35,
				DistrictID: "internal/store",
				Metrics:    graph.SymbolMetrics{LOC: 31, Complexity: 4, FanIn: 2, FanOut: 1},
			},
			{
				ID:         "internal/store.Flush",
				Name:       "Flush",
				Kind:       graph.SymbolFunc,
				Lang:       "go",
				File:       "internal/store/store.go",
				StartLine:  40,
				EndLine:    65,
				DistrictID: "internal/store",
				Metrics:    graph.SymbolMetrics{LOC: 26, Complexity: 3, FanIn: 1, FanOut: 0},
			},
			{
				ID:         "pkg/engine.TestEngineStart",
				Name:       "TestEngineStart",
				Kind:       graph.SymbolFunc,
				Lang:       "go",
				File:       "pkg/engine/engine_test.go",
				StartLine:  10,
				EndLine:    30,
				DistrictID: "pkg/engine",
				Metrics:    graph.SymbolMetrics{LOC: 21, Complexity: 2, FanIn: 0, FanOut: 1},
			},
		},
		Edges: []graph.CallEdge{
			{
				ID:       "pkg/engine.Start->pkg/engine.(*Worker).Tick:call",
				SourceID: "pkg/engine.Start",
				TargetID: "pkg/engine.(*Worker).Tick",
				Kind:     graph.EdgeCall,
				Weight:   2.0,
			},
			{
				ID:       "pkg/engine.(*Worker).Tick->internal/ast.ParseFile:call",
				SourceID: "pkg/engine.(*Worker).Tick",
				TargetID: "internal/ast.ParseFile",
				Kind:     graph.EdgeCall,
				Weight:   1.8,
			},
			{
				ID:       "internal/ast.ParseFile->internal/store.SaveSnapshot:call",
				SourceID: "internal/ast.ParseFile",
				TargetID: "internal/store.SaveSnapshot",
				Kind:     graph.EdgeCall,
				Weight:   1.5,
			},
			{
				ID:       "internal/store.SaveSnapshot->internal/store.Flush:call",
				SourceID: "internal/store.SaveSnapshot",
				TargetID: "internal/store.Flush",
				Kind:     graph.EdgeCall,
				Weight:   1.2,
			},
			{
				ID:       "pkg/engine.TestEngineStart->pkg/engine.Start:call",
				SourceID: "pkg/engine.TestEngineStart",
				TargetID: "pkg/engine.Start",
				Kind:     graph.EdgeCall,
				Weight:   1.0,
			},
		},
	}
}

func TestRingBufferDefaultsAndEmpty(t *testing.T) {
	rb := NewRingBuffer(0)
	if rb.Cap() != DefaultRingCapacity {
		t.Fatalf("expected default capacity %d, got %d", DefaultRingCapacity, rb.Cap())
	}

	if _, ok := rb.Latest(); ok {
		t.Fatal("expected Latest() == false on empty ring buffer")
	}
	if _, ok := rb.Seek(1000); ok {
		t.Fatal("expected Seek() == false on empty ring buffer")
	}
	if got := rb.Slice(0, 0); len(got) != 0 {
		t.Fatalf("expected empty Slice on empty ring buffer, got %d", len(got))
	}
	from, to, count := rb.Bounds()
	if from != 0 || to != 0 || count != 0 {
		t.Fatalf("expected zero Bounds on empty buffer, got (%d, %d, %d)", from, to, count)
	}
}

func TestRingBufferWrapAroundSeekSliceAndIsolation(t *testing.T) {
	rb := NewRingBuffer(4)

	for i := 1; i <= 7; i++ {
		ts := int64(i * 100)
		in := graph.RuntimePulseBatch{
			TimestampMs: ts,
			NodeHeat: map[string]graph.NodeTelemetry{
				"n": {CpuHeat: float64(i) * 0.1},
			},
			EdgePulses: []graph.EdgePulse{
				{EdgeID: "e1", Intensity: float64(i) * 0.1, Kind: graph.PulseNormal},
			},
		}
		rb.Push(in)
		// Mutate input after Push to verify deep copy.
		in.NodeHeat["n"] = graph.NodeTelemetry{CpuHeat: 999}
		in.EdgePulses[0].EdgeID = "corrupted"
	}

	from, to, count := rb.Bounds()
	if from != 400 || to != 700 || count != 4 {
		t.Fatalf("unexpected Bounds after wrap: got (%d, %d, %d), want (400, 700, 4)", from, to, count)
	}

	latest, ok := rb.Latest()
	if !ok || latest.TimestampMs != 700 {
		t.Fatalf("expected Latest=700, got (%v, %d)", ok, latest.TimestampMs)
	}
	if latest.NodeHeat["n"].CpuHeat > 1.0 || latest.EdgePulses[0].EdgeID != "e1" {
		t.Fatalf("deep-copy isolation failed on Push: %+v", latest)
	}
	// Mutate returned Latest and ensure buffer isn't affected.
	latest.NodeHeat["n"] = graph.NodeTelemetry{CpuHeat: -1}
	latest2, _ := rb.Latest()
	if latest2.NodeHeat["n"].CpuHeat < 0 {
		t.Fatal("mutating Latest() corrupted RingBuffer state")
	}

	// Seek table-driven tests.
	seekTests := []struct {
		name   string
		query  int64
		wantTs int64
	}{
		{"before oldest falls back to oldest", 50, 400},
		{"exact oldest", 400, 400},
		{"between 400 and 500", 499, 400},
		{"exact middle", 500, 500},
		{"between 500 and 600", 550, 500},
		{"exact newest", 700, 700},
		{"after newest returns newest", 9999, 700},
	}
	for _, tc := range seekTests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := rb.Seek(tc.query)
			if !ok {
				t.Fatalf("Seek(%d) returned ok=false", tc.query)
			}
			if got.TimestampMs != tc.wantTs {
				t.Fatalf("Seek(%d) = %d, want %d", tc.query, got.TimestampMs, tc.wantTs)
			}
		})
	}

	// Slice all via (0, 0).
	all := rb.Slice(0, 0)
	if len(all) != 4 {
		t.Fatalf("Slice(0, 0) len = %d, want 4", len(all))
	}
	wantAll := []int64{400, 500, 600, 700}
	for i, w := range wantAll {
		if all[i].TimestampMs != w {
			t.Fatalf("Slice(0,0)[%d] = %d, want %d", i, all[i].TimestampMs, w)
		}
	}

	// Slice bounded range [450, 650].
	sub := rb.Slice(450, 650)
	if len(sub) != 2 || sub[0].TimestampMs != 500 || sub[1].TimestampMs != 600 {
		t.Fatalf("Slice(450, 650) = %+v, want [500, 600]", sub)
	}

	// Slice inverted range returns empty.
	if empty := rb.Slice(600, 500); len(empty) != 0 {
		t.Fatalf("expected empty slice for inverted bounds, got %d", len(empty))
	}
}

func TestRingBufferConcurrentAccess(t *testing.T) {
	rb := NewRingBuffer(64)

	var wg sync.WaitGroup
	// Concurrent writers.
	for w := 0; w < 3; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				rb.Push(graph.RuntimePulseBatch{
					TimestampMs: int64(1000 + i*10 + worker),
					NodeHeat: map[string]graph.NodeTelemetry{
						"pkg/engine.Start": {CallsPerSec: float64(i), CpuHeat: 0.5},
					},
					EdgePulses: []graph.EdgePulse{
						{EdgeID: "e1", Intensity: 0.8, Kind: graph.PulseNormal},
					},
				})
			}
		}(w)
	}

	// Concurrent readers exercising Latest, Seek, Slice, Bounds.
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				if b, ok := rb.Latest(); ok {
					b.NodeHeat["mutated"] = graph.NodeTelemetry{CpuHeat: 1}
				}
				_, _ = rb.Seek(int64(1000 + i*5))
				frames := rb.Slice(0, 0)
				if len(frames) > 0 && len(frames[0].EdgePulses) > 0 {
					frames[0].EdgePulses[0].Intensity = -1
				}
				_, _, _ = rb.Bounds()
			}
		}()
	}

	wg.Wait()
	_, _, count := rb.Bounds()
	if count != 64 {
		t.Fatalf("expected full ring buffer of 64 after concurrent pushes, got %d", count)
	}
}

func TestDemoDriverDeterminismAndBehavior(t *testing.T) {
	topo := sampleTestTopology()
	source := func() graph.TopologySnapshot { return topo }

	d1 := NewDemoDriver(source, 42, 20)
	d2 := NewDemoDriver(source, 42, 20)
	d3 := NewDemoDriver(source, 99, 20)

	if d1.Name() != "DEMO" {
		t.Fatalf("DemoDriver.Name() = %q, want DEMO", d1.Name())
	}

	validNodes := make(map[string]bool, len(topo.Nodes))
	for _, n := range topo.Nodes {
		validNodes[n.ID] = true
	}
	validEdges := make(map[string]graph.CallEdge, len(topo.Edges))
	for _, e := range topo.Edges {
		validEdges[e.ID] = e
	}

	var (
		sawHotLoop        bool
		sawAllocSpike     bool
		sawErrorCascade   bool
		sawMultiHopErrors bool
		differedFromSeed3 bool
	)

	for i := 0; i < 120; i++ {
		ts := int64(1700000000000 + i*50)
		b1 := d1.NextBatch(ts)
		b2 := d2.NextBatch(ts)
		b3 := d3.NextBatch(ts)

		if !reflect.DeepEqual(b1, b2) {
			t.Fatalf("tick %d: deterministic replay mismatch:\nb1=%+v\nb2=%+v", i, b1, b2)
		}
		if !reflect.DeepEqual(b1, b3) {
			differedFromSeed3 = true
		}

		for nodeID, h := range b1.NodeHeat {
			if !validNodes[nodeID] {
				t.Fatalf("tick %d: unknown node ID %q in NodeHeat", i, nodeID)
			}
			if h.CpuHeat < 0 || h.CpuHeat > 1 {
				t.Fatalf("tick %d: CpuHeat out of [0,1]: %v", i, h.CpuHeat)
			}
			if h.CpuHeat >= 0.6 {
				sawHotLoop = true
			}
			if h.AllocBytes > 0 {
				sawAllocSpike = true
			}
			if h.ErrorCount > 0 {
				sawErrorCascade = true
			}
		}

		var errEdges []graph.CallEdge
		for _, p := range b1.EdgePulses {
			e, ok := validEdges[p.EdgeID]
			if !ok {
				t.Fatalf("tick %d: unknown edge ID %q in EdgePulses", i, p.EdgeID)
			}
			if p.Intensity < 0 || p.Intensity > 1 {
				t.Fatalf("tick %d: EdgePulse intensity out of [0,1]: %v", i, p.Intensity)
			}
			if p.Kind == graph.PulseAlloc {
				sawAllocSpike = true
			}
			if p.Kind == graph.PulseError {
				errEdges = append(errEdges, e)
			}
		}

		// Verify multi-hop connected error propagation (at least 2 chained edges).
		for _, e1 := range errEdges {
			for _, e2 := range errEdges {
				if e1.TargetID == e2.SourceID {
					sawMultiHopErrors = true
				}
			}
		}
	}

	if !differedFromSeed3 {
		t.Fatal("expected different seeds to produce different pulse streams")
	}
	if !sawHotLoop {
		t.Fatal("expected DemoDriver to generate hot loops (CpuHeat >= 0.6)")
	}
	if !sawAllocSpike {
		t.Fatal("expected DemoDriver to generate allocation spikes (PulseAlloc / AllocBytes)")
	}
	if !sawErrorCascade || !sawMultiHopErrors {
		t.Fatalf("expected multi-hop crimson error cascades (sawError=%v, sawMultiHop=%v)", sawErrorCascade, sawMultiHopErrors)
	}
}

func TestDemoDriverEmptyAndStartStop(t *testing.T) {
	emptyDriver := NewDemoDriver(func() graph.TopologySnapshot { return graph.TopologySnapshot{} }, 1, 0)
	b := emptyDriver.NextBatch(12345)
	if b.TimestampMs != 12345 || len(b.NodeHeat) != 0 || len(b.EdgePulses) != 0 {
		t.Fatalf("expected empty batch for empty topology, got %+v", b)
	}

	topo := sampleTestTopology()
	driver := NewDemoDriver(func() graph.TopologySnapshot { return topo }, 7, 100)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	var received int
	done := make(chan error, 1)
	go func() {
		done <- driver.Start(ctx, func(batch graph.RuntimePulseBatch) {
			mu.Lock()
			received++
			if received >= 3 {
				cancel()
			}
			mu.Unlock()
		})
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("DemoDriver.Start returned unexpected error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("DemoDriver.Start did not stop after context cancellation")
	}

	mu.Lock()
	got := received
	mu.Unlock()
	if got < 3 {
		t.Fatalf("expected at least 3 batches emitted, got %d", got)
	}
}

func TestOTLPCollectorHandlerMappingAndErrors(t *testing.T) {
	topo := sampleTestTopology()
	collector := NewOTLPCollector("", func() graph.TopologySnapshot { return topo })

	if collector.Name() != "OTLP" {
		t.Fatalf("OTLPCollector.Name() = %q, want OTLP", collector.Name())
	}
	if collector.Addr() != ":4318" {
		t.Fatalf("default OTLP addr = %q, want :4318", collector.Addr())
	}

	var batches []graph.RuntimePulseBatch
	handler := collector.Handler(func(b graph.RuntimePulseBatch) {
		batches = append(batches, b)
	})

	// Test 1: Method not allowed & invalid JSON.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/traces", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /v1/traces status = %d, want 405", rec.Code)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/traces", strings.NewReader("{bad json")))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad JSON status = %d, want 400", rec.Code)
	}

	// Test 2: Full OTLP trace payload exercising all 4 matching modes, parent->child edges, and both error status encodings.
	payload := `{
		"resourceSpans": [{
			"scopeSpans": [{
				"spans": [
					{
						"traceId": "abc123",
						"spanId": "span-root",
						"name": "pkg/engine.Start",
						"startTimeUnixNano": "1733680000000000000",
						"endTimeUnixNano": "1733680000040000000",
						"status": {"code": 1}
					},
					{
						"traceId": "abc123",
						"spanId": "span-tick",
						"parentSpanId": "span-root",
						"name": "worker.tick.op",
						"startTimeUnixNano": "1733680000005000000",
						"endTimeUnixNano": "1733680000035000000",
						"attributes": [
							{"key": "code.filepath", "value": {"stringValue": "/workspace/circuitome/pkg/engine/worker.go"}},
							{"key": "code.lineno", "value": {"intValue": "32"}}
						],
						"status": {"code": "STATUS_CODE_OK"}
					},
					{
						"traceId": "abc123",
						"spanId": "span-parse",
						"parentSpanId": "span-tick",
						"name": "ast-parse",
						"startTimeUnixNano": "1733680000010000000",
						"endTimeUnixNano": "1733680000030000000",
						"attributes": [
							{"key": "code.filepath", "value": {"stringValue": "internal/ast/parser.go"}},
							{"key": "code.function", "value": {"stringValue": "ParseFile"}}
						],
						"status": {"code": "STATUS_CODE_ERROR", "message": "syntax error"}
					},
					{
						"traceId": "abc123",
						"spanId": "span-save",
						"parentSpanId": "span-parse",
						"name": "github.com/circuitome/circuitome/internal/store.SaveSnapshot",
						"startTimeUnixNano": "1733680000015000000",
						"endTimeUnixNano": "1733680000025000000",
						"status": {"code": 2}
					}
				]
			}]
		}]
	}`

	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/traces", bytes.NewBufferString(payload))
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("POST /v1/traces status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	if len(batches) != 1 {
		t.Fatalf("expected 1 emitted batch, got %d", len(batches))
	}

	b := batches[0]
	if b.TimestampMs != 1733680000040 {
		t.Fatalf("TimestampMs = %d, want 1733680000040", b.TimestampMs)
	}

	expectedNodes := []string{
		"pkg/engine.Start",
		"pkg/engine.(*Worker).Tick",
		"internal/ast.ParseFile",
		"internal/store.SaveSnapshot",
	}
	for _, id := range expectedNodes {
		if _, ok := b.NodeHeat[id]; !ok {
			t.Fatalf("expected node %q to be matched in NodeHeat, got keys %v", id, b.NodeHeat)
		}
	}

	if b.NodeHeat["internal/ast.ParseFile"].ErrorCount != 1 {
		t.Fatalf("expected ErrorCount=1 for STATUS_CODE_ERROR span, got %d", b.NodeHeat["internal/ast.ParseFile"].ErrorCount)
	}
	if b.NodeHeat["internal/store.SaveSnapshot"].ErrorCount != 1 {
		t.Fatalf("expected ErrorCount=1 for numeric status code 2, got %d", b.NodeHeat["internal/store.SaveSnapshot"].ErrorCount)
	}
	if b.NodeHeat["pkg/engine.Start"].ErrorCount != 0 {
		t.Fatalf("expected ErrorCount=0 for OK span, got %d", b.NodeHeat["pkg/engine.Start"].ErrorCount)
	}

	pulseByEdge := make(map[string]graph.EdgePulse, len(b.EdgePulses))
	for _, p := range b.EdgePulses {
		pulseByEdge[p.EdgeID] = p
	}
	if p, ok := pulseByEdge["pkg/engine.Start->pkg/engine.(*Worker).Tick:call"]; !ok || p.Kind != graph.PulseNormal {
		t.Fatalf("expected normal pulse on Start->Tick edge, got %+v (ok=%v)", p, ok)
	}
	if p, ok := pulseByEdge["pkg/engine.(*Worker).Tick->internal/ast.ParseFile:call"]; !ok || p.Kind != graph.PulseError {
		t.Fatalf("expected error pulse on Tick->ParseFile edge, got %+v (ok=%v)", p, ok)
	}
	if p, ok := pulseByEdge["internal/ast.ParseFile->internal/store.SaveSnapshot:call"]; !ok || p.Kind != graph.PulseError {
		t.Fatalf("expected error pulse on ParseFile->SaveSnapshot edge, got %+v (ok=%v)", p, ok)
	}
}

func TestOTLPCollectorStartAndShutdown(t *testing.T) {
	topo := sampleTestTopology()
	collector := NewOTLPCollector("127.0.0.1:0", func() graph.TopologySnapshot { return topo })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	gotBatch := make(chan graph.RuntimePulseBatch, 1)
	errCh := make(chan error, 1)
	go func() {
		errCh <- collector.Start(ctx, func(b graph.RuntimePulseBatch) {
			select {
			case gotBatch <- b:
			default:
			}
		})
	}()

	// Wait until listener binds an ephemeral port.
	deadline := time.Now().Add(2 * time.Second)
	var addr string
	for time.Now().Before(deadline) {
		addr = collector.Addr()
		if addr != "127.0.0.1:0" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if addr == "127.0.0.1:0" {
		t.Fatal("OTLPCollector did not bind port in time")
	}

	body := `{"resourceSpans":[{"scopeSpans":[{"spans":[{"spanId":"s1","name":"pkg/engine.Start"}]}]}]}`
	resp, err := http.Post("http://"+addr+"/v1/traces", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST to live OTLP server failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("live POST status = %d, want 200", resp.StatusCode)
	}

	select {
	case b := <-gotBatch:
		if _, ok := b.NodeHeat["pkg/engine.Start"]; !ok {
			t.Fatalf("expected pkg/engine.Start in emitted batch, got %+v", b.NodeHeat)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("did not receive batch from live OTLPCollector")
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("OTLPCollector.Start returned error on shutdown: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OTLPCollector.Start did not exit after cancel")
	}
}

func TestGoRunnerParsePprofTopAndTestOutput(t *testing.T) {
	topo := sampleTestTopology()
	runner := NewGoRunner(".", []string{"go", "test", "./..."}, func() graph.TopologySnapshot { return topo })
	if runner.Name() != "GO-TRACE" {
		t.Fatalf("GoRunner.Name() = %q, want GO-TRACE", runner.Name())
	}

	pprofSample := `
Showing nodes accounting for 200ms, 100% of 200ms total
      flat  flat%   sum%        cum   cum%
      80ms 40.00% 40.00%      140ms 70.00%  github.com/circuitome/circuitome/pkg/engine.Start
      50ms 25.00% 65.00%       90ms 45.00%  github.com/circuitome/circuitome/pkg/engine.(*Worker).Tick
      30ms 15.00% 80.00%       40ms 20.00%  github.com/circuitome/circuitome/internal/ast.ParseFile (inline)
      10ms  5.00% 85.00%       10ms  5.00%  github.com/circuitome/circuitome/internal/ast.ParseFile.func1
      30ms 15.00% 100.00%      30ms 15.00%  runtime.mallocgc
`

	batch := ParsePprofTop(pprofSample, topo, 1733680005000)
	if batch.TimestampMs != 1733680005000 {
		t.Fatalf("TimestampMs = %d, want 1733680005000", batch.TimestampMs)
	}

	if len(batch.NodeHeat) != 3 {
		t.Fatalf("expected 3 matched project nodes (excluding runtime.mallocgc), got %d: %+v", len(batch.NodeHeat), batch.NodeHeat)
	}

	startHeat, ok := batch.NodeHeat["pkg/engine.Start"]
	if !ok {
		t.Fatal("missing pkg/engine.Start")
	}
	tickHeat, ok := batch.NodeHeat["pkg/engine.(*Worker).Tick"]
	if !ok {
		t.Fatal("missing pkg/engine.(*Worker).Tick")
	}
	parseHeat, ok := batch.NodeHeat["internal/ast.ParseFile"]
	if !ok {
		t.Fatal("missing internal/ast.ParseFile")
	}

	if !(startHeat.CpuHeat > tickHeat.CpuHeat && tickHeat.CpuHeat > parseHeat.CpuHeat) {
		t.Fatalf("expected heat ordering Start > Tick > ParseFile, got Start=%.3f Tick=%.3f Parse=%.3f",
			startHeat.CpuHeat, tickHeat.CpuHeat, parseHeat.CpuHeat)
	}
	if startHeat.CallsPerSec <= 0 {
		t.Fatalf("expected positive CallsPerSec, got %v", startHeat.CallsPerSec)
	}

	edgeIDs := make(map[string]bool, len(batch.EdgePulses))
	for _, p := range batch.EdgePulses {
		edgeIDs[p.EdgeID] = true
	}
	if !edgeIDs["pkg/engine.Start->pkg/engine.(*Worker).Tick:call"] {
		t.Fatalf("expected pulse on Start->Tick edge, got %+v", batch.EdgePulses)
	}
	if !edgeIDs["pkg/engine.(*Worker).Tick->internal/ast.ParseFile:call"] {
		t.Fatalf("expected pulse on Tick->ParseFile edge, got %+v", batch.EdgePulses)
	}

	// Empty output yields empty batch safely.
	empty := ParsePprofTop("Showing nodes accounting for 0, 0% of 0 total\n", topo, 999)
	if len(empty.NodeHeat) != 0 || len(empty.EdgePulses) != 0 {
		t.Fatalf("expected empty batch for empty pprof output, got %+v", empty)
	}

	// Parse go test -v failure output -> ErrorCount > 0 & PulseError.
	testOut := `=== RUN   TestEngineStart
--- FAIL: TestEngineStart (0.04s)
FAIL
`
	failBatch := parseGoTestOutput(testOut, topo, 1733680006000)
	failHeat, ok := failBatch.NodeHeat["pkg/engine.TestEngineStart"]
	if !ok || failHeat.ErrorCount != 1 {
		t.Fatalf("expected failed test node with ErrorCount=1, got %+v (ok=%v)", failHeat, ok)
	}
	foundErrEdge := false
	for _, ep := range failBatch.EdgePulses {
		if ep.EdgeID == "pkg/engine.TestEngineStart->pkg/engine.Start:call" && ep.Kind == graph.PulseError {
			foundErrEdge = true
		}
	}
	if !foundErrEdge {
		t.Fatalf("expected crimson PulseError on failing test edge, got %+v", failBatch.EdgePulses)
	}
}

func TestGoRunnerPrepareCommandAndErrors(t *testing.T) {
	// 1. Auto-injects -cpuprofile, -v, and -count=1 for `go test ./...`.
	args, prof, injected := prepareGoCommand([]string{"go", "test", "./..."}, "/tmp/profdir")
	if !injected || prof == "" {
		t.Fatalf("expected -cpuprofile injection for go test, got injected=%v prof=%q args=%v", injected, prof, args)
	}
	if args[0] != "go" || args[1] != "test" || !strings.HasPrefix(args[2], "-cpuprofile=") {
		t.Fatalf("unexpected prepared args: %v", args)
	}
	if !hasFlag(args[2:], "-v") || !hasFlag(args[2:], "-count") {
		t.Fatalf("expected -v and -count=1 auto-injection, got args=%v", args)
	}

	// Verify call-graph propagation and multi-frame wave expansion on test output.
	topo := sampleTestTopology()
	passOut := "=== RUN   TestEngineStart\n--- PASS: TestEngineStart (0.02s)\nPASS\n"
	passBatch := parseGoTestOutput(passOut, topo, 1733680007000)
	if _, ok := passBatch.NodeHeat["pkg/engine.Start"]; !ok {
		t.Fatalf("expected downstream callee pkg/engine.Start illuminated from TestEngineStart, got %+v", passBatch.NodeHeat)
	}
	frames := expandWaveFrames(passBatch, topo)
	if len(frames) < 4 {
		t.Fatalf("expected multi-frame wave expansion (>=4 frames), got %d", len(frames))
	}

	// 2. Respects existing -cpuprofile flag.
	args2, prof2, injected2 := prepareGoCommand([]string{"go", "test", "-cpuprofile=custom.out", "./pkg/graph"}, "/tmp/profdir")
	if injected2 || prof2 != "custom.out" || !reflect.DeepEqual(args2, []string{"go", "test", "-cpuprofile=custom.out", "./pkg/graph"}) {
		t.Fatalf("should preserve user -cpuprofile, got injected=%v prof=%q args=%v", injected2, prof2, args2)
	}

	// 3. Leaves non-go-test commands untouched.
	args3, prof3, injected3 := prepareGoCommand([]string{"./bin/myserver", "--port", "8080"}, "/tmp/profdir")
	if injected3 || prof3 != "" || !reflect.DeepEqual(args3, []string{"./bin/myserver", "--port", "8080"}) {
		t.Fatalf("non-go-test command altered: injected=%v prof=%q args=%v", injected3, prof3, args3)
	}

	// 4. Error handling for empty command and nonexistent binary.
	emptyRunner := NewGoRunner(".", nil, nil)
	if err := emptyRunner.Start(context.Background(), nil); err == nil {
		t.Fatal("expected error when GoRunner has empty command")
	}

	badRunner := NewGoRunner(".", []string{"circuitome-nonexistent-binary-xyz"}, nil)
	if err := badRunner.Start(context.Background(), nil); err == nil {
		t.Fatal("expected error for nonexistent binary")
	}
}

func TestEBPFCollectorNameAndMissingBinary(t *testing.T) {
	c := NewEBPFCollector("/nonexistent/circuitome/missing-app", nil)
	if c.Name() != "EBPF" {
		t.Fatalf("EBPFCollector.Name() = %q, want EBPF", c.Name())
	}
	err := c.Start(context.Background(), nil)
	if err == nil {
		t.Fatal("expected error from EBPFCollector.Start on missing binary")
	}
	if runtime.GOOS != "linux" && !errors.Is(err, ErrEBPFUnsupported) {
		t.Fatalf("EBPFCollector.Start() on %s = %v, want ErrEBPFUnsupported", runtime.GOOS, err)
	}
}
