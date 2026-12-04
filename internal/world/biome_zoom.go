package world

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"sort"
	"sync"
	"sync/atomic"

	"regionio/internal/worldgen"
)

// biome_zoom.go is BiomeManager.getBiome: the block-resolution biome lookup that
// vanilla hands to the surface rules and the carvers. It is not the noise biome of
// the 4x4x4 cell holding the block. The block position is shifted by -2 on every
// axis, and of the eight surrounding quart corners the one with the smallest
// "fiddled" distance wins - each corner is jittered by up to +-0.45 of a cell by a
// seed-dependent LCG - so biome borders as the surface rules see them are wavy and
// offset by up to a couple of blocks from the cell grid.
//
// Read off the 26.1.2 jar, not recalled:
//   - SurfaceRules$Context.updateY memoizes biomeGetter.apply(pos.set(x, y, z)) per
//     block, so the biome a surface rule tests is per block, not per column;
//   - SurfaceSystem.buildSurface and NoiseBasedChunkGenerator.applyCarvers both pass
//     BiomeManager::getBiome as that getter;
//   - getBiome, getFiddledDistance and getFiddle are transcribed below from javap,
//     including the strict `>` that keeps the first corner on a tie and the order of
//     the three squared terms;
//   - the zoom seed is BiomeManager.obfuscateSeed(seed) = the first eight bytes of
//     SHA-256 over the seed, both little-endian (Guava's hashLong / asLong).
//
// Before this, the surface pass used one biome per column, found from the 2D climate
// at the exact block column with depth 0. That agreed with vanilla everywhere except
// near a border between two biomes whose surface rules differ, which is exactly the
// one residual the featureless land capture showed: 29 cells of podzol where vanilla
// has grass_block, along an old_growth_pine_taiga edge.

// biomeFiddleTable precomputes every possible output of biomeFiddle(l) for
// (l>>24)&1023 in [0..1023]. Every entry holds the exact IEEE-754 value of
// (float64(i)/1024.0 - 0.5) * 0.9.
var biomeFiddleTable [1024]float64

func init() {
	for i := 0; i < 1024; i++ {
		d := float64(i) / 1024.0
		biomeFiddleTable[i] = (d - 0.5) * 0.9
	}
}

type obfuscatedSeedEntry struct {
	seed     int64
	zoomSeed int64
}

var lastObfuscatedSeed atomic.Pointer[obfuscatedSeedEntry]

// obfuscateBiomeSeed is BiomeManager.obfuscateSeed.
func obfuscateBiomeSeed(seed int64) int64 {
	if cached := lastObfuscatedSeed.Load(); cached != nil && cached.seed == seed {
		return cached.zoomSeed
	}
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], uint64(seed))
	sum := sha256.Sum256(b[:])
	zs := int64(binary.LittleEndian.Uint64(sum[:8]))
	lastObfuscatedSeed.Store(&obfuscatedSeedEntry{seed: seed, zoomSeed: zs})
	return zs
}

// lcgNext is LinearCongruentialGenerator.next.
func lcgNext(a, b int64) int64 {
	return a*(a*6364136223846793005+1442695040888963407) + b
}

// biomeFiddle is BiomeManager.getFiddle: floorMod(l >> 24, 1024) / 1024, centred
// and scaled to +-0.45. The mask is floorMod for a power-of-two modulus.
func biomeFiddle(l int64) float64 {
	return biomeFiddleTable[(l>>24)&1023]
}

// biomeFiddledDistance is BiomeManager.getFiddledDistance.
func biomeFiddledDistance(seed int64, x, y, z int, xf, yf, zf float64) float64 {
	m := lcgNext(seed, int64(x))
	m = lcgNext(m, int64(y))
	m = lcgNext(m, int64(z))
	m = lcgNext(m, int64(x))
	m = lcgNext(m, int64(y))
	m = lcgNext(m, int64(z))
	d := biomeFiddleTable[(m>>24)&1023]
	m = lcgNext(m, seed)
	e := biomeFiddleTable[(m>>24)&1023]
	m = lcgNext(m, seed)
	f := biomeFiddleTable[(m>>24)&1023]
	return sq(zf+f) + sq(yf+e) + sq(xf+d)
}

func sq(v float64) float64 { return v * v }

// biomeFiddledDistanceXY completes BiomeManager.getFiddledDistance from the
// shared (x, y) LCG prefix mXY = lcgNext(lcgNext(seed, x), y).
func biomeFiddledDistanceXY(seed, mXY, x, y, z int64, xf, yf, zf float64) float64 {
	m := lcgNext(mXY, z)
	m = lcgNext(m, x)
	m = lcgNext(m, y)
	m = lcgNext(m, z)
	d := biomeFiddleTable[(m>>24)&1023]
	m = lcgNext(m, seed)
	e := biomeFiddleTable[(m>>24)&1023]
	m = lcgNext(m, seed)
	f := biomeFiddleTable[(m>>24)&1023]
	return sq(zf+f) + sq(yf+e) + sq(xf+d)
}

// zoomQuart returns the quart coordinates BiomeManager.getBiome resolves block
// (x, y, z) to. Split from the lookup so it can be tested without a density graph.
// The eight corners are evaluated in exact p = 0..7 order with strict `g > v`
// tie-breaking and bit-identical IEEE-754 operations.
func zoomQuart(zoomSeed int64, x, y, z int) (qx, qy, qz int) {
	i, j, k := x-2, y-2, z-2
	l, m, n := i>>2, j>>2, k>>2
	d := float64(i&3) * 0.25
	e := float64(j&3) * 0.25
	f := float64(k&3) * 0.25
	d1, e1, f1 := d-1.0, e-1.0, f-1.0

	l64, l164 := int64(l), int64(l+1)
	m64, m164 := int64(m), int64(m+1)
	n64, n164 := int64(n), int64(n+1)

	mL := lcgNext(zoomSeed, l64)
	mL1 := lcgNext(zoomSeed, l164)
	mLM := lcgNext(mL, m64)
	mLM1 := lcgNext(mL, m164)
	mL1M := lcgNext(mL1, m64)
	mL1M1 := lcgNext(mL1, m164)

	best := 0
	g := biomeFiddledDistanceXY(zoomSeed, mLM, l64, m64, n64, d, e, f)
	if v := biomeFiddledDistanceXY(zoomSeed, mLM, l64, m64, n164, d, e, f1); g > v {
		best, g = 1, v
	}
	if v := biomeFiddledDistanceXY(zoomSeed, mLM1, l64, m164, n64, d, e1, f); g > v {
		best, g = 2, v
	}
	if v := biomeFiddledDistanceXY(zoomSeed, mLM1, l64, m164, n164, d, e1, f1); g > v {
		best, g = 3, v
	}
	if v := biomeFiddledDistanceXY(zoomSeed, mL1M, l164, m64, n64, d1, e, f); g > v {
		best, g = 4, v
	}
	if v := biomeFiddledDistanceXY(zoomSeed, mL1M, l164, m64, n164, d1, e, f1); g > v {
		best, g = 5, v
	}
	if v := biomeFiddledDistanceXY(zoomSeed, mL1M1, l164, m164, n64, d1, e1, f); g > v {
		best, g = 6, v
	}
	if v := biomeFiddledDistanceXY(zoomSeed, mL1M1, l164, m164, n164, d1, e1, f1); g > v {
		best = 7
	}

	qx, qy, qz = l, m, n
	if best&4 != 0 {
		qx++
	}
	if best&2 != 0 {
		qy++
	}
	if best&1 != 0 {
		qz++
	}
	return qx, qy, qz
}

// ---- Exact depth-grouped 5D column biome index -----------------------------
//
// In vanilla's 6D climate metric:
//   fitDistance(pt, entry) = baseDist5D(T,H,C,E,W, offset) + dist(D, [dMin,dMax])^2
// For a fixed (x, z) column, (T,H,C,E,W) are invariant across all 96 vertical
// quart cells and only depth D varies. Partitioning the biome parameter table by
// distinct depth range [dMin,dMax] (only 4 groups in vanilla: 0.0, [0.2,0.9],
// 1.0, 1.1 — with 0.0 and 1.0 sharing identical 5D ranges) guarantees that the
// minimum-fitness entry within each depth group is independent of D. Solving
// each unique 5D group once per column turns 96 full 6D tree searches per column
// into 1 fast iterative 5D search plus 96 trivial 4-candidate integer comparisons,
// while remaining 100.000% algebraically identical to ParameterTable.FindBiome
// (including exact original-index tie-breaking).

const biome5DLeafSize = 12

type biome5DEntry struct {
	min0, max0 int64 // Temperature
	min1, max1 int64 // Humidity
	min2, max2 int64 // Continentalness
	min3, max3 int64 // Erosion
	min4, max4 int64 // Weirdness
	offsetSq   int64
	origIdx    int32
	groupPos   int32 // position within group, used to look up twin origIdx
	id         uint16
	name       string
}

type biome5DNode struct {
	min0, max0  int64
	min1, max1  int64
	min2, max2  int64
	min3, max3  int64
	min4, max4  int64
	minOffsetSq int64
	left        int32 // >= 0 for internal node; < 0 for leaf
	right       int32 // right child index (internal) or start entry index (leaf)
	count       int32 // number of entries (leaf)
}

type biome5DGroup struct {
	depthMin, depthMax int64
	nodes              []biome5DNode
	entries            []biome5DEntry
	// If twinOf >= 0, this group has identical 5D entries in identical order as
	// groups[twinOf] and reuses its 5D search result, mapping winner.groupPos
	// through twinOrigIdx to preserve exact original-table tie-breaking.
	twinOf      int
	twinOrigIdx []int32
}

type columnBiomeIndex struct {
	groups []biome5DGroup
}

const maxInlineDepthCands = 8

type depthCandidate struct {
	minDepth int64
	maxDepth int64
	baseDist int64
	origIdx  int32
	id       uint16
	name     string
}

// columnBiomeSolution holds the exact per-depth-group winning biomes for a
// single (T, H, C, E, W) column. Evaluating any depth D is a branch-light loop
// over at most 4 candidates (in vanilla).
type columnBiomeSolution struct {
	count int
	cands [maxInlineDepthCands]depthCandidate
	extra []depthCandidate // nil unless a custom table has >8 distinct depth ranges
}

func (s *columnBiomeSolution) add(c depthCandidate) {
	if s.count < maxInlineDepthCands {
		s.cands[s.count] = c
	} else {
		s.extra = append(s.extra, c)
	}
	s.count++
}

func (s *columnBiomeSolution) atQuantizedDepth(qDepth int64) (string, uint16) {
	bestDist := int64(math.MaxInt64)
	bestIdx := int32(math.MaxInt32)
	var bestName string
	var bestID uint16

	nInline := s.count
	if nInline > maxInlineDepthCands {
		nInline = maxInlineDepthCands
	}
	for i := 0; i < nInline; i++ {
		c := &s.cands[i]
		var dd int64
		if qDepth < c.minDepth {
			dd = c.minDepth - qDepth
		} else if qDepth > c.maxDepth {
			dd = qDepth - c.maxDepth
		}
		d := c.baseDist + dd*dd
		if d < bestDist || (d == bestDist && c.origIdx < bestIdx) {
			bestDist = d
			bestIdx = c.origIdx
			bestName = c.name
			bestID = c.id
		}
	}
	for i := range s.extra {
		c := &s.extra[i]
		var dd int64
		if qDepth < c.minDepth {
			dd = c.minDepth - qDepth
		} else if qDepth > c.maxDepth {
			dd = qDepth - c.maxDepth
		}
		d := c.baseDist + dd*dd
		if d < bestDist || (d == bestDist && c.origIdx < bestIdx) {
			bestDist = d
			bestIdx = c.origIdx
			bestName = c.name
			bestID = c.id
		}
	}
	return bestName, bestID
}

func (s *columnBiomeSolution) biomeNameAtDepth(od *worldgen.OverworldDensity, wx, wy, wz int) string {
	depth := 0.0
	if od.Depth != nil {
		depth = od.Depth.Compute(worldgen.FunctionContext{X: float64(wx), Y: float64(wy), Z: float64(wz)})
	}
	name, _ := s.atQuantizedDepth(worldgen.Quantize(depth))
	return name
}

func (s *columnBiomeSolution) biomeIDAtDepth(od *worldgen.OverworldDensity, wx, wy, wz int) uint16 {
	depth := 0.0
	if od.Depth != nil {
		depth = od.Depth.Compute(worldgen.FunctionContext{X: float64(wx), Y: float64(wy), Z: float64(wz)})
	}
	_, id := s.atQuantizedDepth(worldgen.Quantize(depth))
	return id
}

var (
	colBiomeIdx     *columnBiomeIndex
	colBiomeIdxOnce sync.Once
)

func loadColumnBiomeIndex() *columnBiomeIndex {
	colBiomeIdxOnce.Do(func() {
		params, _, err := parseBiomeParametersJSON(biomeParametersJSON)
		if err != nil {
			panic(fmt.Sprintf("world: building 5D column biome index: %v", err))
		}
		colBiomeIdx = buildColumnBiomeIndex(params)
	})
	return colBiomeIdx
}

func buildColumnBiomeIndex(params []worldgen.BiomeParameter) *columnBiomeIndex {
	type depthKey struct{ min, max int64 }
	groupMap := make(map[depthKey]int, 8)
	var rawGroups [][]biome5DEntry
	var rawDepths []depthKey

	for origIdx, p := range params {
		k := depthKey{min: p.Ranges[4].Min, max: p.Ranges[4].Max}
		gi, ok := groupMap[k]
		if !ok {
			gi = len(rawGroups)
			groupMap[k] = gi
			rawGroups = append(rawGroups, nil)
			rawDepths = append(rawDepths, k)
		}
		pos := int32(len(rawGroups[gi]))
		rawGroups[gi] = append(rawGroups[gi], biome5DEntry{
			min0: p.Ranges[0].Min, max0: p.Ranges[0].Max,
			min1: p.Ranges[1].Min, max1: p.Ranges[1].Max,
			min2: p.Ranges[2].Min, max2: p.Ranges[2].Max,
			min3: p.Ranges[3].Min, max3: p.Ranges[3].Max,
			min4: p.Ranges[5].Min, max4: p.Ranges[5].Max,
			offsetSq: p.Offset * p.Offset,
			origIdx:  int32(origIdx),
			groupPos: pos,
			id:       biomeID(p.Name),
			name:     p.Name,
		})
	}

	idx := &columnBiomeIndex{groups: make([]biome5DGroup, len(rawGroups))}
	for gi, entries := range rawGroups {
		g := &idx.groups[gi]
		g.depthMin = rawDepths[gi].min
		g.depthMax = rawDepths[gi].max
		g.twinOf = -1

		// Detect exact 5D twins (e.g. vanilla's depth=1.0 mirrors depth=0.0).
		for prev := 0; prev < gi; prev++ {
			if idx.groups[prev].twinOf >= 0 {
				continue
			}
			if same5DEntries(rawGroups[prev], entries) {
				g.twinOf = prev
				g.twinOrigIdx = make([]int32, len(entries))
				for k := range entries {
					g.twinOrigIdx[k] = entries[k].origIdx
				}
				break
			}
		}
		if g.twinOf >= 0 {
			continue
		}

		if len(entries) <= biome5DLeafSize {
			g.entries = entries
			continue
		}
		ordered := make([]biome5DEntry, 0, len(entries))
		work := make([]biome5DEntry, len(entries))
		copy(work, entries)
		var nodes []biome5DNode
		buildBiome5DTree(work, &nodes, &ordered)
		g.nodes = nodes
		g.entries = ordered
	}
	return idx
}

func same5DEntries(a, b []biome5DEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		ea, eb := &a[i], &b[i]
		if ea.min0 != eb.min0 || ea.max0 != eb.max0 ||
			ea.min1 != eb.min1 || ea.max1 != eb.max1 ||
			ea.min2 != eb.min2 || ea.max2 != eb.max2 ||
			ea.min3 != eb.min3 || ea.max3 != eb.max3 ||
			ea.min4 != eb.min4 || ea.max4 != eb.max4 ||
			ea.offsetSq != eb.offsetSq || ea.name != eb.name {
			return false
		}
	}
	return true
}

func buildBiome5DTree(entries []biome5DEntry, nodes *[]biome5DNode, ordered *[]biome5DEntry) int32 {
	nodeIdx := int32(len(*nodes))
	*nodes = append(*nodes, biome5DNode{})

	min0, max0 := int64(math.MaxInt64), int64(math.MinInt64)
	min1, max1 := int64(math.MaxInt64), int64(math.MinInt64)
	min2, max2 := int64(math.MaxInt64), int64(math.MinInt64)
	min3, max3 := int64(math.MaxInt64), int64(math.MinInt64)
	min4, max4 := int64(math.MaxInt64), int64(math.MinInt64)
	minOffSq := int64(math.MaxInt64)

	for i := range entries {
		e := &entries[i]
		if e.min0 < min0 {
			min0 = e.min0
		}
		if e.max0 > max0 {
			max0 = e.max0
		}
		if e.min1 < min1 {
			min1 = e.min1
		}
		if e.max1 > max1 {
			max1 = e.max1
		}
		if e.min2 < min2 {
			min2 = e.min2
		}
		if e.max2 > max2 {
			max2 = e.max2
		}
		if e.min3 < min3 {
			min3 = e.min3
		}
		if e.max3 > max3 {
			max3 = e.max3
		}
		if e.min4 < min4 {
			min4 = e.min4
		}
		if e.max4 > max4 {
			max4 = e.max4
		}
		if e.offsetSq < minOffSq {
			minOffSq = e.offsetSq
		}
	}

	if len(entries) <= biome5DLeafSize {
		start := int32(len(*ordered))
		*ordered = append(*ordered, entries...)
		(*nodes)[nodeIdx] = biome5DNode{
			min0: min0, max0: max0,
			min1: min1, max1: max1,
			min2: min2, max2: max2,
			min3: min3, max3: max3,
			min4: min4, max4: max4,
			minOffsetSq: minOffSq,
			left:        -1,
			right:       start,
			count:       int32(len(entries)),
		}
		return nodeIdx
	}

	spans := [5]int64{max0 - min0, max1 - min1, max2 - min2, max3 - min3, max4 - min4}
	axis := 0
	for a := 1; a < 5; a++ {
		if spans[a] > spans[axis] {
			axis = a
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		var lMin, lMax, rMin, rMax int64
		switch axis {
		case 0:
			lMin, lMax, rMin, rMax = entries[i].min0, entries[i].max0, entries[j].min0, entries[j].max0
		case 1:
			lMin, lMax, rMin, rMax = entries[i].min1, entries[i].max1, entries[j].min1, entries[j].max1
		case 2:
			lMin, lMax, rMin, rMax = entries[i].min2, entries[i].max2, entries[j].min2, entries[j].max2
		case 3:
			lMin, lMax, rMin, rMax = entries[i].min3, entries[i].max3, entries[j].min3, entries[j].max3
		default:
			lMin, lMax, rMin, rMax = entries[i].min4, entries[i].max4, entries[j].min4, entries[j].max4
		}
		lMid := lMin + (lMax-lMin)/2
		rMid := rMin + (rMax-rMin)/2
		if lMid != rMid {
			return lMid < rMid
		}
		return entries[i].origIdx < entries[j].origIdx
	})

	mid := len(entries) / 2
	leftIdx := buildBiome5DTree(entries[:mid], nodes, ordered)
	rightIdx := buildBiome5DTree(entries[mid:], nodes, ordered)
	(*nodes)[nodeIdx] = biome5DNode{
		min0: min0, max0: max0,
		min1: min1, max1: max1,
		min2: min2, max2: max2,
		min3: min3, max3: max3,
		min4: min4, max4: max4,
		minOffsetSq: minOffSq,
		left:        leftIdx,
		right:       rightIdx,
	}
	return nodeIdx
}

func biome5DNodeLB(n *biome5DNode, t, h, c, e, w int64) int64 {
	total := n.minOffsetSq
	if t < n.min0 {
		d := n.min0 - t
		total += d * d
	} else if t > n.max0 {
		d := t - n.max0
		total += d * d
	}
	if h < n.min1 {
		d := n.min1 - h
		total += d * d
	} else if h > n.max1 {
		d := h - n.max1
		total += d * d
	}
	if c < n.min2 {
		d := n.min2 - c
		total += d * d
	} else if c > n.max2 {
		d := c - n.max2
		total += d * d
	}
	if e < n.min3 {
		d := n.min3 - e
		total += d * d
	} else if e > n.max3 {
		d := e - n.max3
		total += d * d
	}
	if w < n.min4 {
		d := n.min4 - w
		total += d * d
	} else if w > n.max4 {
		d := w - n.max4
		total += d * d
	}
	return total
}

func (g *biome5DGroup) search5D(t, h, c, e, w int64) (int64, *biome5DEntry) {
	bestDist := int64(math.MaxInt64)
	bestOrig := int32(math.MaxInt32)
	var bestEntry *biome5DEntry

	if len(g.nodes) == 0 {
		for i := range g.entries {
			en := &g.entries[i]
			total := en.offsetSq
			if t < en.min0 {
				d := en.min0 - t
				total += d * d
			} else if t > en.max0 {
				d := t - en.max0
				total += d * d
			}
			if h < en.min1 {
				d := en.min1 - h
				total += d * d
			} else if h > en.max1 {
				d := h - en.max1
				total += d * d
			}
			if c < en.min2 {
				d := en.min2 - c
				total += d * d
			} else if c > en.max2 {
				d := c - en.max2
				total += d * d
			}
			if e < en.min3 {
				d := en.min3 - e
				total += d * d
			} else if e > en.max3 {
				d := e - en.max3
				total += d * d
			}
			if w < en.min4 {
				d := en.min4 - w
				total += d * d
			} else if w > en.max4 {
				d := w - en.max4
				total += d * d
			}
			if total < bestDist || (total == bestDist && en.origIdx < bestOrig) {
				bestDist = total
				bestOrig = en.origIdx
				bestEntry = en
			}
		}
		return bestDist, bestEntry
	}

	type stackFrame struct {
		nodeIdx int32
		lb      int64
	}
	var stack [64]stackFrame
	nodes := g.nodes
	entries := g.entries
	sp := 1
	stack[0] = stackFrame{nodeIdx: 0, lb: biome5DNodeLB(&nodes[0], t, h, c, e, w)}

	for sp > 0 {
		sp--
		f := stack[sp]
		if f.lb > bestDist {
			continue
		}
		n := &nodes[f.nodeIdx]
		if n.left < 0 {
			end := n.right + n.count
			for i := n.right; i < end; i++ {
				en := &entries[i]
				total := en.offsetSq
				if t < en.min0 {
					d := en.min0 - t
					total += d * d
				} else if t > en.max0 {
					d := t - en.max0
					total += d * d
				}
				if h < en.min1 {
					d := en.min1 - h
					total += d * d
				} else if h > en.max1 {
					d := h - en.max1
					total += d * d
				}
				if c < en.min2 {
					d := en.min2 - c
					total += d * d
				} else if c > en.max2 {
					d := c - en.max2
					total += d * d
				}
				if e < en.min3 {
					d := en.min3 - e
					total += d * d
				} else if e > en.max3 {
					d := e - en.max3
					total += d * d
				}
				if w < en.min4 {
					d := en.min4 - w
					total += d * d
				} else if w > en.max4 {
					d := w - en.max4
					total += d * d
				}
				if total < bestDist || (total == bestDist && en.origIdx < bestOrig) {
					bestDist = total
					bestOrig = en.origIdx
					bestEntry = en
				}
			}
			continue
		}
		ln := &nodes[n.left]
		lbL := ln.minOffsetSq
		if t < ln.min0 {
			d := ln.min0 - t
			lbL += d * d
		} else if t > ln.max0 {
			d := t - ln.max0
			lbL += d * d
		}
		if h < ln.min1 {
			d := ln.min1 - h
			lbL += d * d
		} else if h > ln.max1 {
			d := h - ln.max1
			lbL += d * d
		}
		if c < ln.min2 {
			d := ln.min2 - c
			lbL += d * d
		} else if c > ln.max2 {
			d := c - ln.max2
			lbL += d * d
		}
		if e < ln.min3 {
			d := ln.min3 - e
			lbL += d * d
		} else if e > ln.max3 {
			d := e - ln.max3
			lbL += d * d
		}
		if w < ln.min4 {
			d := ln.min4 - w
			lbL += d * d
		} else if w > ln.max4 {
			d := w - ln.max4
			lbL += d * d
		}

		rn := &nodes[n.right]
		lbR := rn.minOffsetSq
		if t < rn.min0 {
			d := rn.min0 - t
			lbR += d * d
		} else if t > rn.max0 {
			d := t - rn.max0
			lbR += d * d
		}
		if h < rn.min1 {
			d := rn.min1 - h
			lbR += d * d
		} else if h > rn.max1 {
			d := h - rn.max1
			lbR += d * d
		}
		if c < rn.min2 {
			d := rn.min2 - c
			lbR += d * d
		} else if c > rn.max2 {
			d := c - rn.max2
			lbR += d * d
		}
		if e < rn.min3 {
			d := rn.min3 - e
			lbR += d * d
		} else if e > rn.max3 {
			d := e - rn.max3
			lbR += d * d
		}
		if w < rn.min4 {
			d := rn.min4 - w
			lbR += d * d
		} else if w > rn.max4 {
			d := w - rn.max4
			lbR += d * d
		}

		if lbL <= lbR {
			if lbR <= bestDist {
				stack[sp] = stackFrame{nodeIdx: n.right, lb: lbR}
				sp++
			}
			if lbL <= bestDist {
				stack[sp] = stackFrame{nodeIdx: n.left, lb: lbL}
				sp++
			}
		} else {
			if lbL <= bestDist {
				stack[sp] = stackFrame{nodeIdx: n.left, lb: lbL}
				sp++
			}
			if lbR <= bestDist {
				stack[sp] = stackFrame{nodeIdx: n.right, lb: lbR}
				sp++
			}
		}
	}
	return bestDist, bestEntry
}

func (idx *columnBiomeIndex) solve(s2D worldgen.Sample2D) columnBiomeSolution {
	t := worldgen.Quantize(s2D.Temperature)
	h := worldgen.Quantize(s2D.Humidity)
	c := worldgen.Quantize(s2D.Continentalness)
	e := worldgen.Quantize(s2D.Erosion)
	w := worldgen.Quantize(s2D.Weirdness)

	var sol columnBiomeSolution
	var bestByGroup [maxInlineDepthCands]*biome5DEntry
	var distByGroup [maxInlineDepthCands]int64
	var extraBest []*biome5DEntry
	var extraDist []int64
	if len(idx.groups) > maxInlineDepthCands {
		extraBest = make([]*biome5DEntry, len(idx.groups))
		extraDist = make([]int64, len(idx.groups))
	}

	for gi := range idx.groups {
		g := &idx.groups[gi]
		if g.twinOf >= 0 {
			var srcEntry *biome5DEntry
			var srcDist int64
			if len(idx.groups) <= maxInlineDepthCands {
				srcEntry = bestByGroup[g.twinOf]
				srcDist = distByGroup[g.twinOf]
			} else {
				srcEntry = extraBest[g.twinOf]
				srcDist = extraDist[g.twinOf]
			}
			if srcEntry != nil {
				sol.add(depthCandidate{
					minDepth: g.depthMin,
					maxDepth: g.depthMax,
					baseDist: srcDist,
					origIdx:  g.twinOrigIdx[srcEntry.groupPos],
					id:       srcEntry.id,
					name:     srcEntry.name,
				})
			}
			continue
		}
		dist, entry := g.search5D(t, h, c, e, w)
		if len(idx.groups) <= maxInlineDepthCands {
			bestByGroup[gi] = entry
			distByGroup[gi] = dist
		} else {
			extraBest[gi] = entry
			extraDist[gi] = dist
		}
		if entry != nil {
			sol.add(depthCandidate{
				minDepth: g.depthMin,
				maxDepth: g.depthMax,
				baseDist: dist,
				origIdx:  entry.origIdx,
				id:       entry.id,
				name:     entry.name,
			})
		}
	}
	return sol
}

func solveColumnBiomes(s2D worldgen.Sample2D) columnBiomeSolution {
	return loadColumnBiomeIndex().solve(s2D)
}

const (
	biomeZoomSpan    = 6 // quart columns a chunk's block lookups can reach: cx*4-1 .. cx*4+4
	biomeQuartsY     = WorldHeight / biomeCellSize
	biomeMinQuartY   = MinY >> 2
	biomeJitterMinY  = biomeMinQuartY - 1 // covers y = MinY (-64) -> (y-2)>>2 = -17
	biomeJitterSpanY = biomeQuartsY + 2   // covers qy = -17 .. 80 (y = -64 .. 320)
	biomeJitterTotal = biomeZoomSpan * biomeZoomSpan * biomeJitterSpanY
)

type cornerJitter struct {
	dx, dy, dz float64
}

func computeCornerJitter(seed int64, x, y, z int) cornerJitter {
	m := lcgNext(seed, int64(x))
	m = lcgNext(m, int64(y))
	m = lcgNext(m, int64(z))
	m = lcgNext(m, int64(x))
	m = lcgNext(m, int64(y))
	m = lcgNext(m, int64(z))
	dx := biomeFiddleTable[(m>>24)&1023]
	m = lcgNext(m, seed)
	dy := biomeFiddleTable[(m>>24)&1023]
	m = lcgNext(m, seed)
	dz := biomeFiddleTable[(m>>24)&1023]
	return cornerJitter{dx: dx, dy: dy, dz: dz}
}

// zoomedBiomes answers BiomeManager.getBiome for the blocks of one chunk. The noise
// biomes it zooms into are computed on demand and memoized per quart: vanilla only
// evaluates the getter when a biome condition is actually tested, and most stone
// never reaches one, so an eager 6x6x96 table would cost more than the surface pass.
// Cache hits on both corner jitter offsets and resolved noise biomes are lock-free
// via generation-stamped atomics, and safe for concurrent surface goroutines.
type zoomedBiomes struct {
	od       *worldgen.OverworldDensity
	idx      *columnBiomeIndex
	zoomSeed int64
	qx0, qz0 int
	gen      uint32

	colMu     [biomeZoomSpan][biomeZoomSpan]sync.Mutex
	colGen    [biomeZoomSpan][biomeZoomSpan]atomic.Uint32
	colSolved [biomeZoomSpan][biomeZoomSpan]columnBiomeSolution

	nameGen [biomeZoomSpan][biomeZoomSpan][biomeQuartsY]atomic.Uint32
	names   [biomeZoomSpan][biomeZoomSpan][biomeQuartsY]string

	jitterGen [biomeJitterTotal]atomic.Uint32
	jitter    [biomeJitterTotal]cornerJitter
}

var zoomedBiomesPool = sync.Pool{
	New: func() any {
		return &zoomedBiomes{}
	},
}

func newZoomedBiomes(od *worldgen.OverworldDensity, seed int64, cx, cz int32) *zoomedBiomes {
	z := zoomedBiomesPool.Get().(*zoomedBiomes)
	z.od = od
	z.idx = loadColumnBiomeIndex()
	z.zoomSeed = obfuscateBiomeSeed(seed)
	z.qx0 = int(cx)*4 - 1
	z.qz0 = int(cz)*4 - 1
	z.gen++
	if z.gen == 0 {
		for idx := 0; idx < biomeJitterTotal; idx++ {
			z.jitterGen[idx].Store(0)
		}
		for i := 0; i < biomeZoomSpan; i++ {
			for k := 0; k < biomeZoomSpan; k++ {
				z.colGen[i][k].Store(0)
				for j := 0; j < biomeQuartsY; j++ {
					z.nameGen[i][k][j].Store(0)
				}
			}
		}
		z.gen = 1
	}
	return z
}

func releaseZoomedBiomes(z *zoomedBiomes) {
	if z == nil {
		return
	}
	z.od = nil
	zoomedBiomesPool.Put(z)
}

// BiomeAt implements worldgen.BiomeGetter without allocating a method-value closure.
func (z *zoomedBiomes) BiomeAt(x, y, zc int) string {
	return z.at(x, y, zc)
}

func (z *zoomedBiomes) cornerJitterAt(idx, ci, ck, qx, qy, qz int) *cornerJitter {
	if z.jitterGen[idx].Load() == z.gen {
		return &z.jitter[idx]
	}
	return z.cornerJitterSlow(idx, ci, ck, qx, qy, qz)
}

func (z *zoomedBiomes) cornerJitterSlow(idx, ci, ck, qx, qy, qz int) *cornerJitter {
	z.colMu[ci][ck].Lock()
	if z.jitterGen[idx].Load() != z.gen {
		z.jitter[idx] = computeCornerJitter(z.zoomSeed, qx, qy, qz)
		z.jitterGen[idx].Store(z.gen)
	}
	z.colMu[ci][ck].Unlock()
	return &z.jitter[idx]
}

// at is BiomeManager.getBiome(x, y, z) by name.
func (z *zoomedBiomes) at(x, y, zc int) string {
	i, j, k := x-2, y-2, zc-2
	l, m, n := i>>2, j>>2, k>>2
	ci, ck, cj := l-z.qx0, n-z.qz0, m-biomeJitterMinY
	if ci < 0 || ci+1 >= biomeZoomSpan || ck < 0 || ck+1 >= biomeZoomSpan || cj < 0 || cj+1 >= biomeJitterSpanY {
		qx, qy, qz := zoomQuart(z.zoomSeed, x, y, zc)
		return z.noiseBiome(qx, qy, qz)
	}

	d := float64(i&3) * 0.25
	e := float64(j&3) * 0.25
	f := float64(k&3) * 0.25
	d1, e1, f1 := d-1.0, e-1.0, f-1.0

	const (
		strideK = biomeJitterSpanY
		strideI = biomeZoomSpan * biomeJitterSpanY
	)
	base00 := ci*strideI + ck*strideK + cj
	base01 := base00 + strideK
	base10 := base00 + strideI
	base11 := base10 + strideK

	c0 := z.cornerJitterAt(base00, ci, ck, l, m, n)
	c1 := z.cornerJitterAt(base01, ci, ck+1, l, m, n+1)
	c2 := z.cornerJitterAt(base00+1, ci, ck, l, m+1, n)
	c3 := z.cornerJitterAt(base01+1, ci, ck+1, l, m+1, n+1)
	c4 := z.cornerJitterAt(base10, ci+1, ck, l+1, m, n)
	c5 := z.cornerJitterAt(base11, ci+1, ck+1, l+1, m, n+1)
	c6 := z.cornerJitterAt(base10+1, ci+1, ck, l+1, m+1, n)
	c7 := z.cornerJitterAt(base11+1, ci+1, ck+1, l+1, m+1, n+1)

	best := 0
	g := sq(f+c0.dz) + sq(e+c0.dy) + sq(d+c0.dx)
	if v := sq(f1+c1.dz) + sq(e+c1.dy) + sq(d+c1.dx); g > v {
		best, g = 1, v
	}
	if v := sq(f+c2.dz) + sq(e1+c2.dy) + sq(d+c2.dx); g > v {
		best, g = 2, v
	}
	if v := sq(f1+c3.dz) + sq(e1+c3.dy) + sq(d+c3.dx); g > v {
		best, g = 3, v
	}
	if v := sq(f+c4.dz) + sq(e+c4.dy) + sq(d1+c4.dx); g > v {
		best, g = 4, v
	}
	if v := sq(f1+c5.dz) + sq(e+c5.dy) + sq(d1+c5.dx); g > v {
		best, g = 5, v
	}
	if v := sq(f+c6.dz) + sq(e1+c6.dy) + sq(d1+c6.dx); g > v {
		best, g = 6, v
	}
	if v := sq(f1+c7.dz) + sq(e1+c7.dy) + sq(d1+c7.dx); g > v {
		best = 7
	}

	qx, qy, qz := l, m, n
	if best&4 != 0 {
		qx++
	}
	if best&2 != 0 {
		qy++
	}
	if best&1 != 0 {
		qz++
	}
	return z.noiseBiome(qx, qy, qz)
}

// columnSolution returns the cached 5D column biome solution for quart column
// (qx, qz), computing and caching it on demand. Safe for concurrent callers and
// also reused by fillBiomes3D after the surface pass finishes.
func (z *zoomedBiomes) columnSolution(i, k, qx, qz int) *columnBiomeSolution {
	if z.colGen[i][k].Load() == z.gen {
		return &z.colSolved[i][k]
	}
	z.colMu[i][k].Lock()
	if z.colGen[i][k].Load() != z.gen {
		s2D := worldgen.SampleColumn2D(z.od, SeaLevel, qx*4, qz*4)
		z.colSolved[i][k] = z.idx.solve(s2D)
		z.colGen[i][k].Store(z.gen)
	}
	z.colMu[i][k].Unlock()
	return &z.colSolved[i][k]
}

// noiseBiome is the noise biome of a quart, with Y clamped to the world the way
// ChunkAccess.getNoiseBiome clamps it. It samples the climate at the quart's block
// corner, which is where the stored chunk biomes come from (fillBiomes3D).
func (z *zoomedBiomes) noiseBiome(qx, qy, qz int) string {
	qy = min(max(qy, biomeMinQuartY), biomeMinQuartY+biomeQuartsY-1)
	i, k := qx-z.qx0, qz-z.qz0
	if uint(i) < biomeZoomSpan && uint(k) < biomeZoomSpan {
		j := qy - biomeMinQuartY
		if z.nameGen[i][k][j].Load() == z.gen {
			return z.names[i][k][j]
		}
		return z.noiseBiomeSlow(i, k, j, qx, qy, qz)
	}
	// Unreachable for a block inside the chunk; answered uncached rather
	// than wrongly.
	s2D := worldgen.SampleColumn2D(z.od, SeaLevel, qx*4, qz*4)
	sol := z.idx.solve(s2D)
	return sol.biomeNameAtDepth(z.od, qx*4, qy*4, qz*4)
}

func (z *zoomedBiomes) noiseBiomeSlow(i, k, j, qx, qy, qz int) string {
	z.colMu[i][k].Lock()
	if z.nameGen[i][k][j].Load() != z.gen {
		if z.colGen[i][k].Load() != z.gen {
			s2D := worldgen.SampleColumn2D(z.od, SeaLevel, qx*4, qz*4)
			z.colSolved[i][k] = z.idx.solve(s2D)
			z.colGen[i][k].Store(z.gen)
		}
		z.names[i][k][j] = z.colSolved[i][k].biomeNameAtDepth(z.od, qx*4, qy*4, qz*4)
		z.nameGen[i][k][j].Store(z.gen)
	}
	name := z.names[i][k][j]
	z.colMu[i][k].Unlock()
	return name
}
