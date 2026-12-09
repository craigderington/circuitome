package telemetry

import (
	"context"
	"math"
	"math/rand"
	"sort"
	"sync"
	"time"

	"github.com/circuitome/circuitome/pkg/graph"
)

const defaultDemoHz = 20

type demoGraphIndex struct {
	revision   uint64
	nodeCount  int
	edgeCount  int
	nodes      []graph.SymbolNode
	nodeByID   map[string]graph.SymbolNode
	outEdges   map[string][]graph.CallEdge
	startIDs   []string
	startCumWt []float64
	startTotal float64
	hubIDs     []string
}

type errorCascade struct {
	edges []graph.CallEdge
	step  int
}

// DemoDriver synthesizes realistic runtime traffic by performing deterministic
// weighted random walks over the real call-graph edges of a TopologySnapshot.
type DemoDriver struct {
	topo TopologySource
	hz   int

	mu          sync.Mutex
	rng         *rand.Rand
	tick        uint64
	index       *demoGraphIndex
	hotNodes    []string
	activeError *errorCascade
}

// NewDemoDriver creates a seeded synthetic telemetry collector.
// If hz <= 0, it defaults to 20 Hz.
func NewDemoDriver(topo TopologySource, seed int64, hz int) *DemoDriver {
	if hz <= 0 {
		hz = defaultDemoHz
	}
	return &DemoDriver{
		topo: topo,
		hz:   hz,
		rng:  rand.New(rand.NewSource(seed)),
	}
}

// Name returns the canonical collector mode label.
func (d *DemoDriver) Name() string {
	return "DEMO"
}

// Start streams synthetic RuntimePulseBatch frames at the configured frequency
// until ctx is canceled.
func (d *DemoDriver) Start(ctx context.Context, emit func(graph.RuntimePulseBatch)) error {
	if ctx.Err() != nil {
		return nil
	}

	interval := time.Second / time.Duration(d.hz)
	if interval <= 0 {
		interval = time.Second / defaultDemoHz
	}

	if emit != nil {
		emit(d.NextBatch(time.Now().UnixMilli()))
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-ticker.C:
			if emit != nil {
				emit(d.NextBatch(now.UnixMilli()))
			}
		}
	}
}

// NextBatch advances the simulation by one deterministic tick and returns the
// resulting RuntimePulseBatch stamped at nowMs.
func (d *DemoDriver) NextBatch(nowMs int64) graph.RuntimePulseBatch {
	d.mu.Lock()
	defer d.mu.Unlock()

	batch := graph.RuntimePulseBatch{
		TimestampMs: nowMs,
		NodeHeat:    make(map[string]graph.NodeTelemetry),
		EdgePulses:  make([]graph.EdgePulse, 0),
	}

	if d.topo == nil {
		return batch
	}
	snap := d.topo()
	if len(snap.Nodes) == 0 {
		d.tick++
		return batch
	}

	idx := d.ensureIndexLocked(snap)
	d.tick++

	// Oscillating traffic wave with periodic bursts.
	t := float64(d.tick)
	wave := 0.55 + 0.35*math.Sin(t*0.17) + 0.15*math.Sin(t*0.06+1.1)
	if d.tick%45 >= 38 {
		// Periodic traffic burst.
		wave += 0.35
	}
	if wave < 0.20 {
		wave = 0.20
	}
	if wave > 1.35 {
		wave = 1.35
	}

	edgeMap := make(map[string]graph.EdgePulse)

	addNodeHeat := func(nodeID string, calls, heat float64, alloc uint64, errs uint64) {
		cur := batch.NodeHeat[nodeID]
		cur.CallsPerSec += calls
		if heat > cur.CpuHeat {
			cur.CpuHeat = clamp01(heat)
		} else {
			cur.CpuHeat = clamp01(cur.CpuHeat + heat*0.15)
		}
		cur.AllocBytes += alloc
		cur.ErrorCount += errs
		batch.NodeHeat[nodeID] = cur
	}

	addEdgePulse := func(edgeID string, intensity float64, kind graph.PulseKind) {
		intensity = clamp01(intensity)
		if existing, ok := edgeMap[edgeID]; ok {
			if pulseKindPriority(kind) > pulseKindPriority(existing.Kind) {
				existing.Kind = kind
			}
			if intensity > existing.Intensity {
				existing.Intensity = intensity
			}
			edgeMap[edgeID] = existing
			return
		}
		edgeMap[edgeID] = graph.EdgePulse{
			EdgeID:    edgeID,
			Intensity: intensity,
			Kind:      kind,
		}
	}

	// Rotate persistent hot-loop hubs every 60 ticks.
	if len(d.hotNodes) == 0 || d.tick%60 == 1 {
		d.pickHotNodesLocked(idx)
	}

	// 1. Hot loops: sustained amber/orange CpuHeat (0.60..1.00) on hub nodes.
	for _, hotID := range d.hotNodes {
		if _, ok := idx.nodeByID[hotID]; !ok {
			continue
		}
		heat := clamp01(0.64 + 0.26*wave + d.rng.Float64()*0.12)
		if heat < 0.62 {
			heat = 0.62
		}
		calls := (45.0 + d.rng.Float64()*90.0) * wave
		addNodeHeat(hotID, calls, heat, 0, 0)

		if outs := idx.outEdges[hotID]; len(outs) > 0 {
			edge := d.pickWeightedEdgeLocked(outs)
			addEdgePulse(edge.ID, clamp01(0.55+0.35*wave), graph.PulseNormal)
			addNodeHeat(edge.TargetID, calls*0.7, clamp01(heat*0.75), 0, 0)
		}
	}

	// 2. Weighted random walks along real call-graph edges.
	baseWalks := len(idx.nodes) / 6
	if baseWalks < 2 {
		baseWalks = 2
	}
	if baseWalks > 14 {
		baseWalks = 14
	}
	walkCount := int(math.Round(float64(baseWalks) * wave))
	if walkCount < 1 {
		walkCount = 1
	}

	allocSpikeTick := d.tick%12 == 0

	for w := 0; w < walkCount; w++ {
		curID := d.pickStartNodeLocked(idx)
		isAllocWalk := (allocSpikeTick && w == 0) || d.rng.Float64() < 0.14
		maxHops := 2 + d.rng.Intn(4) // 2..5 hops

		calls := (12.0 + d.rng.Float64()*55.0) * wave
		baseHeat := clamp01(0.22 + 0.40*wave + d.rng.Float64()*0.18)
		var allocBytes uint64
		if isAllocWalk {
			allocBytes = uint64(16384 + d.rng.Intn(245760))
		}
		addNodeHeat(curID, calls, baseHeat, allocBytes, 0)

		visited := map[string]bool{curID: true}
		for hop := 0; hop < maxHops; hop++ {
			outs := idx.outEdges[curID]
			if len(outs) == 0 {
				break
			}
			edge := d.pickWeightedEdgeLocked(outs)
			decay := math.Pow(0.84, float64(hop))
			kind := graph.PulseNormal
			var hopAlloc uint64
			if isAllocWalk {
				kind = graph.PulseAlloc
				hopAlloc = uint64(float64(8192+d.rng.Intn(131072)) * decay)
			}
			intensity := clamp01((0.45 + 0.45*wave) * decay)
			addEdgePulse(edge.ID, intensity, kind)
			addNodeHeat(edge.TargetID, calls*decay, clamp01(baseHeat*decay), hopAlloc, 0)

			if visited[edge.TargetID] {
				break
			}
			visited[edge.TargetID] = true
			curID = edge.TargetID
		}
	}

	// 3. Occasional crimson error cascades propagating down 2-3 call hops.
	if d.activeError == nil && (d.tick%29 == 0 || (d.tick > 5 && d.rng.Float64() < 0.04)) {
		d.startErrorCascadeLocked(idx)
	}
	if d.activeError != nil {
		c := d.activeError
		if len(c.edges) > 0 {
			// Propagate one more hop each tick up to full 2-3 hop chain.
			activeHops := c.step + 1
			if activeHops > len(c.edges) {
				activeHops = len(c.edges)
			}
			for i := 0; i < activeHops; i++ {
				e := c.edges[i]
				hopDecay := math.Pow(0.88, float64(i))
				errHeat := clamp01(0.96 * hopDecay)
				addEdgePulse(e.ID, clamp01(0.95*hopDecay), graph.PulseError)
				addNodeHeat(e.SourceID, 18.0*hopDecay, errHeat, 0, 1)
				addNodeHeat(e.TargetID, 15.0*hopDecay, clamp01(errHeat*0.92), 0, 1)
			}
			c.step++
			if c.step >= len(c.edges)+1 {
				d.activeError = nil
			}
		} else {
			// Fallback for edgeless topology: emit node-level error spike.
			errNode := d.pickStartNodeLocked(idx)
			addNodeHeat(errNode, 20.0, 0.92, 0, 1)
			d.activeError = nil
		}
	}

	// Emit EdgePulses in deterministic order.
	batch.EdgePulses = make([]graph.EdgePulse, 0, len(edgeMap))
	for _, p := range edgeMap {
		batch.EdgePulses = append(batch.EdgePulses, p)
	}
	sort.Slice(batch.EdgePulses, func(i, j int) bool {
		return batch.EdgePulses[i].EdgeID < batch.EdgePulses[j].EdgeID
	})

	return batch
}

func (d *DemoDriver) ensureIndexLocked(snap graph.TopologySnapshot) *demoGraphIndex {
	if d.index != nil &&
		d.index.revision == snap.Revision &&
		d.index.nodeCount == len(snap.Nodes) &&
		d.index.edgeCount == len(snap.Edges) {
		return d.index
	}

	nodes := make([]graph.SymbolNode, len(snap.Nodes))
	copy(nodes, snap.Nodes)
	sort.Slice(nodes, func(i, j int) bool {
		return nodes[i].ID < nodes[j].ID
	})

	edges := make([]graph.CallEdge, len(snap.Edges))
	copy(edges, snap.Edges)
	sort.Slice(edges, func(i, j int) bool {
		return edges[i].ID < edges[j].ID
	})

	nodeByID := make(map[string]graph.SymbolNode, len(nodes))
	for _, n := range nodes {
		nodeByID[n.ID] = n
	}

	outEdges := make(map[string][]graph.CallEdge, len(nodes))
	for _, e := range edges {
		if _, ok := nodeByID[e.SourceID]; !ok {
			continue
		}
		if _, ok := nodeByID[e.TargetID]; !ok {
			continue
		}
		outEdges[e.SourceID] = append(outEdges[e.SourceID], e)
	}

	startIDs := make([]string, 0, len(nodes))
	startCumWt := make([]float64, 0, len(nodes))
	var total float64
	hasAnyEdges := len(edges) > 0

	type scoredNode struct {
		id    string
		score float64
	}
	scored := make([]scoredNode, 0, len(nodes))

	for _, n := range nodes {
		outs := len(outEdges[n.ID])
		w := 1.0 +
			float64(n.Metrics.FanIn)*1.8 +
			float64(n.Metrics.Complexity)*0.6 +
			float64(outs)*1.5
		if hasAnyEdges && outs > 0 {
			w *= 2.5
		}
		total += w
		startIDs = append(startIDs, n.ID)
		startCumWt = append(startCumWt, total)
		scored = append(scored, scoredNode{id: n.ID, score: w})
	}

	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].id < scored[j].id
	})
	hubCount := len(scored)
	if hubCount > 6 {
		hubCount = 6
	}
	hubIDs := make([]string, hubCount)
	for i := 0; i < hubCount; i++ {
		hubIDs[i] = scored[i].id
	}

	d.index = &demoGraphIndex{
		revision:   snap.Revision,
		nodeCount:  len(snap.Nodes),
		edgeCount:  len(snap.Edges),
		nodes:      nodes,
		nodeByID:   nodeByID,
		outEdges:   outEdges,
		startIDs:   startIDs,
		startCumWt: startCumWt,
		startTotal: total,
		hubIDs:     hubIDs,
	}
	d.hotNodes = nil
	d.activeError = nil
	return d.index
}

func (d *DemoDriver) pickHotNodesLocked(idx *demoGraphIndex) {
	if len(idx.hubIDs) == 0 {
		d.hotNodes = nil
		return
	}
	count := 2
	if len(idx.hubIDs) < count {
		count = len(idx.hubIDs)
	}
	chosen := make([]string, 0, count)
	seen := make(map[string]bool, count)
	for attempts := 0; attempts < count*4 && len(chosen) < count; attempts++ {
		id := idx.hubIDs[d.rng.Intn(len(idx.hubIDs))]
		if !seen[id] {
			seen[id] = true
			chosen = append(chosen, id)
		}
	}
	d.hotNodes = chosen
}

func (d *DemoDriver) pickStartNodeLocked(idx *demoGraphIndex) string {
	if len(idx.startIDs) == 0 {
		return ""
	}
	if idx.startTotal <= 0 {
		return idx.startIDs[d.rng.Intn(len(idx.startIDs))]
	}
	r := d.rng.Float64() * idx.startTotal
	i := sort.Search(len(idx.startCumWt), func(k int) bool {
		return idx.startCumWt[k] >= r
	})
	if i >= len(idx.startIDs) {
		i = len(idx.startIDs) - 1
	}
	return idx.startIDs[i]
}

func (d *DemoDriver) pickWeightedEdgeLocked(edges []graph.CallEdge) graph.CallEdge {
	if len(edges) == 1 {
		return edges[0]
	}
	var total float64
	weights := make([]float64, len(edges))
	for i, e := range edges {
		w := e.Weight
		if w <= 0 {
			w = 1.0
		}
		if e.Kind == graph.EdgeCall {
			w *= 3.0
		}
		weights[i] = w
		total += w
	}
	r := d.rng.Float64() * total
	var acc float64
	for i, w := range weights {
		acc += w
		if r <= acc {
			return edges[i]
		}
	}
	return edges[len(edges)-1]
}

func (d *DemoDriver) startErrorCascadeLocked(idx *demoGraphIndex) {
	// Target a 2-3 hop connected call chain starting from a high-centrality node.
	targetHops := 2 + d.rng.Intn(2) // 2 or 3 hops
	var bestChain []graph.CallEdge

	// Try several candidates, preferring chains that reach targetHops.
	candidates := make([]string, 0, len(idx.hubIDs)+3)
	candidates = append(candidates, idx.hubIDs...)
	for i := 0; i < 3; i++ {
		if id := d.pickStartNodeLocked(idx); id != "" {
			candidates = append(candidates, id)
		}
	}

	// Deterministic shuffled probe order using d.rng.
	if len(candidates) > 1 {
		for i := len(candidates) - 1; i > 0; i-- {
			j := d.rng.Intn(i + 1)
			candidates[i], candidates[j] = candidates[j], candidates[i]
		}
	}

	for _, start := range candidates {
		chain := d.traceChainLocked(idx, start, targetHops)
		if len(chain) > len(bestChain) {
			bestChain = chain
		}
		if len(bestChain) >= targetHops {
			break
		}
	}

	d.activeError = &errorCascade{
		edges: bestChain,
		step:  0,
	}
}

func (d *DemoDriver) traceChainLocked(idx *demoGraphIndex, start string, maxHops int) []graph.CallEdge {
	chain := make([]graph.CallEdge, 0, maxHops)
	visited := map[string]bool{start: true}
	cur := start

	for hop := 0; hop < maxHops; hop++ {
		outs := idx.outEdges[cur]
		if len(outs) == 0 {
			break
		}
		// Prefer unvisited targets that themselves have outgoing edges.
		unvisited := make([]graph.CallEdge, 0, len(outs))
		unvisitedWithNext := make([]graph.CallEdge, 0, len(outs))
		for _, e := range outs {
			if !visited[e.TargetID] {
				unvisited = append(unvisited, e)
				if len(idx.outEdges[e.TargetID]) > 0 {
					unvisitedWithNext = append(unvisitedWithNext, e)
				}
			}
		}
		var edge graph.CallEdge
		switch {
		case hop+1 < maxHops && len(unvisitedWithNext) > 0:
			edge = d.pickWeightedEdgeLocked(unvisitedWithNext)
		case len(unvisited) > 0:
			edge = d.pickWeightedEdgeLocked(unvisited)
		default:
			return chain
		}
		chain = append(chain, edge)
		visited[edge.TargetID] = true
		cur = edge.TargetID
	}
	return chain
}

func pulseKindPriority(k graph.PulseKind) int {
	switch k {
	case graph.PulseError:
		return 3
	case graph.PulseAlloc:
		return 2
	default:
		return 1
	}
}
