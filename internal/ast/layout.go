package ast

import (
	"math"
	"sort"

	"github.com/circuitome/circuitome/pkg/graph"
)

const (
	districtGutter  = 4.0 // street width between adjacent district platforms
	districtPadding = 2.0 // inner margin between district edge and outer buildings
	nodeGap         = 1.2 // gap between buildings in the same file row/column
	fileBlockGap    = 1.8 // vertical gap between distinct file groups within a district
	minBuildingH    = 1.2
	maxBuildingH    = 22.0
	minBuildingFoot = 1.2
	maxBuildingFoot = 4.0
)

// LayoutTopology deterministically computes 3D coordinates and dimensions for every
// district and symbol monolith in snap using a Squarified Treemap with street gutters.
func LayoutTopology(snap *graph.TopologySnapshot) {
	if snap == nil {
		return
	}

	// Enforce deterministic lexicographic ordering before any layout computation.
	sort.Slice(snap.Districts, func(i, j int) bool {
		return snap.Districts[i].ID < snap.Districts[j].ID
	})
	sort.Slice(snap.Nodes, func(i, j int) bool {
		return snap.Nodes[i].ID < snap.Nodes[j].ID
	})
	sort.Slice(snap.Edges, func(i, j int) bool {
		return snap.Edges[i].ID < snap.Edges[j].ID
	})

	// Step 1: Compute sculptural dimensions for every symbol monolith.
	districtNodes := make(map[string][]int, len(snap.Districts))
	for i := range snap.Nodes {
		n := &snap.Nodes[i]
		n.Size = computeNodeSize(n.Metrics)
		districtNodes[n.DistrictID] = append(districtNodes[n.DistrictID], i)
	}

	if len(snap.Districts) == 0 {
		return
	}

	// Step 2: Estimate each district's natural area from its grouped file/node footprints.
	type districtPlan struct {
		idx       int
		id        string
		nodeIdxs  []int
		maxNodeW  float64
		area      float64
		outerRect graph.Rect2D
		packed    districtPackResult
	}

	plans := make([]districtPlan, len(snap.Districts))
	totalArea := 0.0

	for i, d := range snap.Districts {
		idxs := districtNodes[d.ID]
		maxW := minBuildingFoot
		cellAreaSum := 0.0
		for _, ni := range idxs {
			sz := snap.Nodes[ni].Size
			if sz.W > maxW {
				maxW = sz.W
			}
			cellAreaSum += (sz.W + nodeGap) * (sz.D + nodeGap)
		}

		estTargetW := math.Max(maxW, math.Sqrt(math.Max(cellAreaSum, 1.0))*1.15)
		estPack := packDistrictNodes(snap.Nodes, idxs, estTargetW)

		reqW := math.Max(estPack.usedW, minBuildingFoot) + 2*districtPadding + districtGutter
		reqD := math.Max(estPack.usedD, minBuildingFoot) + 2*districtPadding + districtGutter
		area := reqW * reqD * 1.25
		if area < 64.0 {
			area = 64.0
		}

		plans[i] = districtPlan{
			idx:      i,
			id:       d.ID,
			nodeIdxs: idxs,
			maxNodeW: maxW,
			area:     area,
		}
		totalArea += area
	}

	// Step 3: Squarified Treemap on a square canvas of area == totalArea.
	// Sort a separate index slice by area descending (with ID tie-breaker) for optimal squarification.
	order := make([]int, len(plans))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool {
		ai, aj := plans[order[i]].area, plans[order[j]].area
		if ai != aj {
			return ai > aj
		}
		return plans[order[i]].id < plans[order[j]].id
	})

	items := make([]treemapItem, len(order))
	for i, pi := range order {
		items[i] = treemapItem{index: pi, area: plans[pi].area}
	}

	canvasSide := math.Sqrt(totalArea)
	rects := squarifyTreemap(items, graph.Rect2D{X: 0, Z: 0, W: canvasSide, D: canvasSide})
	for idx, r := range rects {
		plans[idx].outerRect = r
	}

	// Step 4: Pack nodes inside each district's treemap cell and compute uniform scale
	// (if needed) so every district strictly contains all of its buildings without overlap.
	scale := 1.0
	for i := range plans {
		p := &plans[i]
		availW := p.outerRect.W - districtGutter - 2*districtPadding
		targetW := math.Max(availW, p.maxNodeW)
		p.packed = packDistrictNodes(snap.Nodes, p.nodeIdxs, targetW)

		needOuterW := p.packed.usedW + 2*districtPadding + districtGutter
		needOuterD := p.packed.usedD + 2*districtPadding + districtGutter

		if p.outerRect.W > 0 {
			if s := needOuterW / p.outerRect.W; s > scale {
				scale = s
			}
		}
		if p.outerRect.D > 0 {
			if s := needOuterD / p.outerRect.D; s > scale {
				scale = s
			}
		}
	}

	// Step 5: Apply scale, inset by half-gutter on all sides, and center city around (0, 0).
	scaledCanvas := canvasSide * scale
	centerOffsetX := scaledCanvas / 2.0
	centerOffsetZ := scaledCanvas / 2.0
	halfGutter := districtGutter / 2.0

	for i := range plans {
		p := &plans[i]
		bounds := graph.Rect2D{
			X: round4(p.outerRect.X*scale + halfGutter - centerOffsetX),
			Z: round4(p.outerRect.Z*scale + halfGutter - centerOffsetZ),
			W: round4(p.outerRect.W*scale - districtGutter),
			D: round4(p.outerRect.D*scale - districtGutter),
		}
		snap.Districts[p.idx].Bounds = bounds

		// Center packed node cluster inside the district bounds.
		originX := bounds.X + (bounds.W-p.packed.usedW)/2.0
		originZ := bounds.Z + (bounds.D-p.packed.usedD)/2.0

		for _, placed := range p.packed.placed {
			n := &snap.Nodes[placed.nodeIdx]
			n.Pos = graph.Vec3{
				X: round4(originX + placed.centerX),
				Y: 0,
				Z: round4(originZ + placed.centerZ),
			}
		}
	}
}

func computeNodeSize(m graph.SymbolMetrics) graph.Size3 {
	loc := m.LOC
	if loc < 1 {
		loc = 1
	}
	comp := m.Complexity
	if comp < 1 {
		comp = 1
	}
	fanIn := m.FanIn
	if fanIn < 0 {
		fanIn = 0
	}

	foot := clampFloat(1.2+0.35*math.Sqrt(float64(fanIn)+1.0), minBuildingFoot, maxBuildingFoot)
	rawH := math.Log2(float64(loc)+1.0) * (1.0 + 0.18*float64(comp))
	h := clampFloat(rawH, minBuildingH, maxBuildingH)

	return graph.Size3{
		W: round4(foot),
		H: round4(h),
		D: round4(foot),
	}
}

type placedLocal struct {
	nodeIdx int
	centerX float64
	centerZ float64
}

type districtPackResult struct {
	usedW  float64
	usedD  float64
	placed []placedLocal
}

// packDistrictNodes groups nodes by File (sorted lexicographically) and shelf-packs
// each file's monoliths cleanly within targetW without any overlap.
func packDistrictNodes(nodes []graph.SymbolNode, idxs []int, targetW float64) districtPackResult {
	if len(idxs) == 0 {
		return districtPackResult{usedW: minBuildingFoot, usedD: minBuildingFoot}
	}

	// Group by file in deterministic order.
	byFile := make(map[string][]int)
	var files []string
	for _, ni := range idxs {
		f := nodes[ni].File
		if _, ok := byFile[f]; !ok {
			files = append(files, f)
		}
		byFile[f] = append(byFile[f], ni)
	}
	sort.Strings(files)

	placed := make([]placedLocal, 0, len(idxs))
	cursorZ := 0.0
	maxUsedW := 0.0

	for fi, f := range files {
		if fi > 0 {
			cursorZ += fileBlockGap
		}
		fNodes := byFile[f]
		sort.Slice(fNodes, func(i, j int) bool {
			return nodes[fNodes[i]].ID < nodes[fNodes[j]].ID
		})

		cursorX := 0.0
		rowMaxD := 0.0

		for _, ni := range fNodes {
			sz := nodes[ni].Size
			if cursorX > 0 && cursorX+sz.W > targetW {
				cursorZ += rowMaxD + nodeGap
				cursorX = 0.0
				rowMaxD = 0.0
			}

			placed = append(placed, placedLocal{
				nodeIdx: ni,
				centerX: cursorX + sz.W/2.0,
				centerZ: cursorZ + sz.D/2.0,
			})

			cursorX += sz.W
			if cursorX > maxUsedW {
				maxUsedW = cursorX
			}
			cursorX += nodeGap
			if sz.D > rowMaxD {
				rowMaxD = sz.D
			}
		}

		cursorZ += rowMaxD
	}

	return districtPackResult{
		usedW:  maxUsedW,
		usedD:  cursorZ,
		placed: placed,
	}
}

type treemapItem struct {
	index int
	area  float64
}

// squarifyTreemap implements the Bruls-Huizing-van Wijk Squarified Treemap algorithm.
// Items must have positive areas summing to rect.W * rect.D and be sorted descending by area.
func squarifyTreemap(items []treemapItem, rect graph.Rect2D) map[int]graph.Rect2D {
	result := make(map[int]graph.Rect2D, len(items))
	remaining := items
	cur := rect

	for len(remaining) > 0 {
		if len(remaining) == 1 {
			result[remaining[0].index] = cur
			break
		}

		shortSide := math.Min(cur.W, cur.D)
		if shortSide <= 0 {
			for _, it := range remaining {
				result[it.index] = cur
			}
			break
		}

		row := remaining[:1]
		rowSum := remaining[0].area
		bestWorst := worstAspectRatio(row, rowSum, shortSide)

		k := 1
		for k < len(remaining) {
			candRow := remaining[:k+1]
			candSum := rowSum + remaining[k].area
			candWorst := worstAspectRatio(candRow, candSum, shortSide)
			if candWorst <= bestWorst {
				row = candRow
				rowSum = candSum
				bestWorst = candWorst
				k++
			} else {
				break
			}
		}

		// Lay out row along the shorter side of cur.
		if cur.W >= cur.D {
			stripW := rowSum / cur.D
			if stripW > cur.W {
				stripW = cur.W
			}
			z := cur.Z
			for i, it := range row {
				itemD := it.area / stripW
				if i == len(row)-1 {
					itemD = (cur.Z + cur.D) - z
				}
				result[it.index] = graph.Rect2D{
					X: cur.X,
					Z: z,
					W: stripW,
					D: itemD,
				}
				z += itemD
			}
			cur.X += stripW
			cur.W -= stripW
		} else {
			stripD := rowSum / cur.W
			if stripD > cur.D {
				stripD = cur.D
			}
			x := cur.X
			for i, it := range row {
				itemW := it.area / stripD
				if i == len(row)-1 {
					itemW = (cur.X + cur.W) - x
				}
				result[it.index] = graph.Rect2D{
					X: x,
					Z: cur.Z,
					W: itemW,
					D: stripD,
				}
				x += itemW
			}
			cur.Z += stripD
			cur.D -= stripD
		}

		remaining = remaining[len(row):]
	}

	return result
}

func worstAspectRatio(row []treemapItem, rowSum, side float64) float64 {
	if len(row) == 0 || rowSum <= 0 || side <= 0 {
		return math.Inf(1)
	}
	thickness := rowSum / side
	if thickness <= 0 {
		return math.Inf(1)
	}
	worst := 0.0
	for _, it := range row {
		length := it.area / thickness
		if length <= 0 {
			return math.Inf(1)
		}
		ratio := math.Max(thickness/length, length/thickness)
		if ratio > worst {
			worst = ratio
		}
	}
	return worst
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func round4(v float64) float64 {
	r := math.Round(v*10000.0) / 10000.0
	if r == 0 {
		return 0 // normalize -0.0 to 0.0
	}
	return r
}
