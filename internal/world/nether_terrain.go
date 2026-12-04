package world

import (
	"math"
	"sync"
	"sync/atomic"

	"regionio/internal/worldgen"
)

// netherGenScratch holds all transient per-chunk buffers for Nether base
// terrain generation so steady-state generation allocates zero scratch buffers.
type netherGenScratch struct {
	columns      [16][16][netherHeight]uint16
	grids        []netherCornerGrid
	interp       [16][16]float64
	interpExtra  [16][]float64
	worldSurface [16][16]int
	carveView    netherCarveView
}

func (s *netherGenScratch) workerInterp(workerID, n int) []float64 {
	if n <= len(s.interp[workerID]) {
		return s.interp[workerID][:n]
	}
	if cap(s.interpExtra[workerID]) < n {
		s.interpExtra[workerID] = make([]float64, n)
	}
	return s.interpExtra[workerID][:n]
}

var netherGenScratchPool = sync.Pool{
	New: func() any {
		return &netherGenScratch{}
	},
}

func acquireNetherScratch(nGrids int) *netherGenScratch {
	s := netherGenScratchPool.Get().(*netherGenScratch)
	if cap(s.grids) < nGrids {
		s.grids = make([]netherCornerGrid, nGrids)
	} else {
		s.grids = s.grids[:nGrids]
	}
	return s
}

func releaseNetherScratch(s *netherGenScratch) {
	if s == nil {
		return
	}
	s.carveView = netherCarveView{}
	netherGenScratchPool.Put(s)
}

func buildNetherChunkBeardifier(od *worldgen.OverworldDensity, sets *worldgen.StructureSets, seed int64, cx, cz int32) *chunkBeardifier {
	if od == nil || sets == nil {
		return nil
	}
	chunkMinX := int(cx) * 16
	chunkMinZ := int(cz) * 16
	closeBox := msBox{
		minX: chunkMinX - 12,
		minY: -1 << 20,
		minZ: chunkMinZ - 12,
		maxX: chunkMinX + 15 + 12,
		maxY: 1 << 20,
		maxZ: chunkMinZ + 15 + 12,
	}

	var rigids []beardifierRigid
	var affected msBox
	hasAffected := false
	includeBox := func(b msBox) {
		if !hasAffected {
			affected = b
			hasAffected = true
		} else {
			affected = msEncapsulate(affected, b)
		}
	}

	if fossilSet := sets.Sets["minecraft:nether_fossils"]; fossilSet != nil && fossilSet.Placement != nil && fossilSet.Placement.RandomSpread != nil && fossilSet.Placement.RandomSpread.Spacing > 0 {
		rs := fossilSet.Placement.RandomSpread
		spacing := int32(rs.Spacing)
		minGX := floorDiv32(cx-2, spacing)
		maxGX := floorDiv32(cx+2, spacing)
		minGZ := floorDiv32(cz-2, spacing)
		maxGZ := floorDiv32(cz+2, spacing)
		for gx := minGX; gx <= maxGX; gx++ {
			for gz := minGZ; gz <= maxGZ; gz++ {
				cand := rs.PotentialChunk(seed, gx*spacing, gz*spacing)
				sx, sz := cand[0], cand[1]
				if sx < cx-2 || sx > cx+2 || sz < cz-2 || sz > cz+2 {
					continue
				}
				stub := NetherFossilGenerationPoint(od, sets, seed, sx, sz)
				if stub == nil || !msBoxesIntersect(stub.Box, closeBox) {
					continue
				}
				rigids = append(rigids, beardifierRigid{
					box:              stub.Box,
					groundLevelDelta: 0,
					adaptation:       "beard_thin",
				})
				includeBox(stub.Box)
			}
		}
	} else {
		for sx := cx - 2; sx <= cx+2; sx++ {
			for sz := cz - 2; sz <= cz+2; sz++ {
				stub := NetherFossilGenerationPoint(od, sets, seed, sx, sz)
				if stub == nil || !msBoxesIntersect(stub.Box, closeBox) {
					continue
				}
				rigids = append(rigids, beardifierRigid{
					box:              stub.Box,
					groundLevelDelta: 0,
					adaptation:       "beard_thin",
				})
				includeBox(stub.Box)
			}
		}
	}

	if def := sets.Structures["minecraft:bastion_remnant"]; def != nil && def.TerrainAdaptation != "" && def.TerrainAdaptation != "none" {
		checkComplexChunk := func(sx, sz int32) {
			stub, ok := FindStructureSetStart(od, sets, "minecraft:nether_complexes", seed, sx, sz)
			if !ok || stub == nil || stub.StructureName != "minecraft:bastion_remnant" {
				return
			}
			jStart, cached := getCachedJigsawStart(seed, "minecraft:nether_complexes", sx, sz)
			if !cached {
				var err error
				jStart, err = BuildJigsawStart(od, sets, def, seed, sx, sz, nil)
				if err != nil {
					jStart = nil
				}
				putCachedJigsawStart(seed, "minecraft:nether_complexes", sx, sz, jStart)
			}
			if jStart == nil || !msBoxesIntersect(jStart.Box, closeBox) {
				return
			}
			for _, p := range jStart.Pieces {
				if p.Element.Projection == "rigid" && msBoxesIntersect(p.Box, closeBox) {
					rigids = append(rigids, beardifierRigid{
						box:              p.Box,
						groundLevelDelta: p.GroundLevelDelta,
						adaptation:       def.TerrainAdaptation,
					})
					includeBox(p.Box)
				}
			}
		}
		if complexSet := sets.Sets["minecraft:nether_complexes"]; complexSet != nil && complexSet.Placement != nil && complexSet.Placement.RandomSpread != nil && complexSet.Placement.RandomSpread.Spacing > 0 {
			rs := complexSet.Placement.RandomSpread
			spacing := int32(rs.Spacing)
			minGX := floorDiv32(cx-6, spacing)
			maxGX := floorDiv32(cx+6, spacing)
			minGZ := floorDiv32(cz-6, spacing)
			maxGZ := floorDiv32(cz+6, spacing)
			for gx := minGX; gx <= maxGX; gx++ {
				for gz := minGZ; gz <= maxGZ; gz++ {
					cand := rs.PotentialChunk(seed, gx*spacing, gz*spacing)
					sx, sz := cand[0], cand[1]
					if sx < cx-6 || sx > cx+6 || sz < cz-6 || sz > cz+6 {
						continue
					}
					checkComplexChunk(sx, sz)
				}
			}
		} else {
			for sx := cx - 6; sx <= cx+6; sx++ {
				for sz := cz - 6; sz <= cz+6; sz++ {
					checkComplexChunk(sx, sz)
				}
			}
		}
	}

	if !hasAffected {
		return nil
	}
	affected.minX -= 24
	affected.minY -= 24
	affected.minZ -= 24
	affected.maxX += 24
	affected.maxY += 24
	affected.maxZ += 24
	return &chunkBeardifier{
		affectedBox: affected,
		rigids:      rigids,
	}
}

// generateNetherBaseTerrain builds the noise, surface, and carved base terrain
// for Nether chunk (cx, cz).
func generateNetherBaseTerrain(od *worldgen.OverworldDensity, carver *worldgen.Carver, seed int64, cx, cz int32) baseTerrain {
	return generateNetherBaseTerrainWithSets(od, carver, nil, seed, cx, cz)
}

func generateNetherBaseTerrainWithSets(od *worldgen.OverworldDensity, carver *worldgen.Carver, sets *worldgen.StructureSets, seed int64, cx, cz int32) baseTerrain {
	baseX, baseZ := int(cx)*16, int(cz)*16
	beard := buildNetherChunkBeardifier(od, sets, seed, cx, cz)

	nInterp := len(od.Interpolated)
	scratch := acquireNetherScratch(nInterp)
	defer releaseNetherScratch(scratch)
	grids := scratch.grids

	// Sample the 5x5x17 cell-corner grid. Walking (ix, iz) outer and iy inner
	// writes sequentially into netherCornerGrid[ix][iz][iy] and uses bounded
	// parallelism so worker 0 runs inline on the calling goroutine.
	const cornerCols = (netherCellsXZ + 1) * (netherCellsXZ + 1) // 25
	cornerWorkers := genParallelWorkers(cornerCols)
	if cornerWorkers == 1 {
		for ix := 0; ix <= netherCellsXZ; ix++ {
			wx := float64(baseX + ix*netherCellWidth)
			for iz := 0; iz <= netherCellsXZ; iz++ {
				wz := float64(baseZ + iz*netherCellWidth)
				for iy := 0; iy <= netherCellsY; iy++ {
					ctx := worldgen.FunctionContext{X: wx, Y: float64(netherMinY + iy*netherCellHeight), Z: wz}
					for n, node := range od.Interpolated {
						grids[n][ix][iz][iy] = node.Inner.Compute(ctx)
					}
				}
			}
		}
	} else {
		var nextCol atomic.Int32
		runCornerWorker := func() {
			for {
				col := int(nextCol.Add(1) - 1)
				if col >= cornerCols {
					return
				}
				ix := col / (netherCellsXZ + 1)
				iz := col % (netherCellsXZ + 1)
				wx := float64(baseX + ix*netherCellWidth)
				wz := float64(baseZ + iz*netherCellWidth)
				for iy := 0; iy <= netherCellsY; iy++ {
					ctx := worldgen.FunctionContext{X: wx, Y: float64(netherMinY + iy*netherCellHeight), Z: wz}
					for n, node := range od.Interpolated {
						grids[n][ix][iz][iy] = node.Inner.Compute(ctx)
					}
				}
			}
		}
		var wg sync.WaitGroup
		wg.Add(cornerWorkers - 1)
		for w := 1; w < cornerWorkers; w++ {
			go func() {
				defer wg.Done()
				runCornerWorker()
			}()
		}
		runCornerWorker()
		wg.Wait()
	}

	// Precompute the 6x6 biome quart window once for both the chunk's 4x4 biomes
	// (interior [1..4][1..4]) and lock-free zoomed biome lookups during surface
	// rules and carving.
	zoomed := newNetherZoomedBiomes(od, seed, cx, cz)
	defer releaseNetherZoomedBiomes(zoomed)

	biomeName := new([16][16]string)
	var qBiomeIDs [biomeCellsXZ][biomeCellsXZ]uint16
	firstBiomeID := biomeID(zoomed.names[1][1])
	uniformChunkBiome := true
	for bx := 0; bx < biomeCellsXZ; bx++ {
		lx0 := bx * biomeCellSize
		for bz := 0; bz < biomeCellsXZ; bz++ {
			lz0 := bz * biomeCellSize
			name := zoomed.names[bx+1][bz+1]
			bID := biomeID(name)
			qBiomeIDs[bx][bz] = bID
			if bID != firstBiomeID {
				uniformChunkBiome = false
			}
			for dx := 0; dx < biomeCellSize; dx++ {
				for dz := 0; dz < biomeCellSize; dz++ {
					biomeName[lx0+dx][lz0+dz] = name
				}
			}
		}
	}

	c := NewDimensionChunk(cx, cz, firstBiomeID, NetherDimensionType)
	surfaceRule, ruleErr := od.SurfaceRule()

	columns := &scratch.columns
	worldSurface := &scratch.worldSurface
	fastSqueeze := isStandardSqueeze64Final(od)

	colWorkers := genParallelWorkers(16)
	if colWorkers == 1 {
		interp := scratch.workerInterp(0, nInterp)
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				worldSurface[lx][lz] = fillNetherColumn(od, grids, interp, beard, fastSqueeze, &columns[lx][lz], baseX+lx, baseZ+lz, lx, lz)
			}
		}
	} else {
		var nextLX atomic.Int32
		runColWorker := func(workerID int) {
			interp := scratch.workerInterp(workerID, nInterp)
			for {
				lx := int(nextLX.Add(1) - 1)
				if lx >= 16 {
					return
				}
				for lz := 0; lz < 16; lz++ {
					worldSurface[lx][lz] = fillNetherColumn(od, grids, interp, beard, fastSqueeze, &columns[lx][lz], baseX+lx, baseZ+lz, lx, lz)
				}
			}
		}
		var wg sync.WaitGroup
		wg.Add(colWorkers - 1)
		for w := 1; w < colWorkers; w++ {
			go func(workerID int) {
				defer wg.Done()
				runColWorker(workerID)
			}(w)
		}
		runColWorker(0)
		wg.Wait()
	}

	if ruleErr == nil && surfaceRule != nil {
		surfWorkers := genParallelWorkers(16)
		if surfWorkers == 1 {
			sctx := surfaceRule.AcquireContext()
			sctx.BiomeGetter = zoomed
			defer worldgen.ReleaseSurfaceContext(sctx)
			for lx := 0; lx < 16; lx++ {
				for lz := 0; lz < 16; lz++ {
					applyNetherSurfaceRule(od, surfaceRule, sctx, zoomed, &columns[lx][lz],
						baseX+lx, baseZ+lz, worldSurface[lx][lz], biomeName[lx][lz])
				}
			}
		} else {
			var nextLX atomic.Int32
			runSurfWorker := func() {
				sctx := surfaceRule.AcquireContext()
				sctx.BiomeGetter = zoomed
				defer worldgen.ReleaseSurfaceContext(sctx)
				for {
					lx := int(nextLX.Add(1) - 1)
					if lx >= 16 {
						return
					}
					for lz := 0; lz < 16; lz++ {
						applyNetherSurfaceRule(od, surfaceRule, sctx, zoomed, &columns[lx][lz],
							baseX+lx, baseZ+lz, worldSurface[lx][lz], biomeName[lx][lz])
					}
				}
			}
			var wg sync.WaitGroup
			wg.Add(surfWorkers - 1)
			for w := 1; w < surfWorkers; w++ {
				go func() {
					defer wg.Done()
					runSurfWorker()
				}()
			}
			runSurfWorker()
			wg.Wait()
		}
	}

	if carver != nil && ruleErr == nil && surfaceRule != nil {
		carveCtx := surfaceRule.AcquireContext()
		carveCtx.BiomeGetter = zoomed
		scratch.carveView = netherCarveView{
			cols: columns, od: od, rules: surfaceRule,
			sctx: carveCtx, biomes: biomeName,
			worldSurface: worldSurface, baseX: baseX, baseZ: baseZ,
		}
		carver.CarveChunk(&scratch.carveView, nil, int(cx), int(cz))
		worldgen.ReleaseSurfaceContext(carveCtx)
	}

	// Populate the unshared chunk's Nether sections (y = 0..127, si = 4..11)
	// directly in section-major order, avoiding per-block bounds/nil checks.
	for off := 0; off < netherSections; off++ {
		yBase := off << 4
		si := netherStartSec + off
		var sec *[sectionVol]uint16
		for lz := 0; lz < 16; lz++ {
			zOff := lz << 4
			for lx := 0; lx < 16; lx++ {
				seg := columns[lx][lz][yBase : yBase+16 : yBase+16]
				if sec != nil {
					for ly, s := range seg {
						if s != StateAir {
							sec[(ly<<8)|zOff|lx] = s
						}
					}
				} else {
					for ly, s := range seg {
						if s != StateAir {
							sec = new([sectionVol]uint16)
							c.sections[si] = sec
							sec[(ly<<8)|zOff|lx] = s
							for ly2 := ly + 1; ly2 < 16; ly2++ {
								if s2 := seg[ly2]; s2 != StateAir {
									sec[(ly2<<8)|zOff|lx] = s2
								}
							}
							break
						}
					}
				}
			}
		}
	}
	if !uniformChunkBiome {
		fillNetherBiomes3DDirect(c, qBiomeIDs)
	}
	return baseTerrain{
		c:         c,
		biomeName: biomeName,
	}
}

func fillNetherColumn(od *worldgen.OverworldDensity, grids []netherCornerGrid, interp []float64, beard *chunkBeardifier, fastSqueeze bool, out *[netherHeight]uint16, wx, wz, lx, lz int) int {
	cx0 := lx >> 2
	cx1 := cx0 + 1
	cz0 := lz >> 2
	cz1 := cz0 + 1
	fx := netherCellFX[lx&3]
	fz := netherCellFX[lz&3]

	seaLevel := od.SeaLevel
	if seaLevel <= 0 {
		seaLevel = NetherLavaSeaLevel
	}

	// Check once per column whether the beardifier's affectedBox even touches (wx, wz).
	colBeard := beard
	if colBeard != nil && (wx < colBeard.affectedBox.minX || wx > colBeard.affectedBox.maxX || wz < colBeard.affectedBox.minZ || wz > colBeard.affectedBox.maxZ) {
		colBeard = nil
	}

	// Fast path for standard Nether density (len(grids) == 1, Final == Squeeze(0.64 * interp[0])).
	if fastSqueeze {
		g := &grids[0]
		c00 := lerpf(fx, g[cx0][cz0][0], g[cx1][cz0][0])
		c01 := lerpf(fx, g[cx0][cz1][0], g[cx1][cz1][0])
		worldSurface := netherMinY - 1
		for cy0 := 0; cy0 < netherCellsY; cy0++ {
			cy1 := cy0 + 1
			c10 := lerpf(fx, g[cx0][cz0][cy1], g[cx1][cz0][cy1])
			c11 := lerpf(fx, g[cx0][cz1][cy1], g[cx1][cz1][cy1])
			baseY := cy0 * netherCellHeight

			if colBeard == nil {
				if c00 > 1e-300 && c10 > 1e-300 && c01 > 1e-300 && c11 > 1e-300 {
					for ly := 0; ly < netherCellHeight; ly++ {
						out[baseY+ly] = StateNetherrack
					}
					worldSurface = baseY + netherCellHeight - 1
					c00, c01 = c10, c11
					continue
				}
				if c00 <= 0 && c10 <= 0 && c01 <= 0 && c11 <= 0 {
					if baseY+netherCellHeight <= seaLevel {
						for ly := 0; ly < netherCellHeight; ly++ {
							out[baseY+ly] = StateLava
						}
						worldSurface = baseY + netherCellHeight - 1
					} else if baseY >= seaLevel {
						for ly := 0; ly < netherCellHeight; ly++ {
							out[baseY+ly] = StateAir
						}
					} else {
						for ly := 0; ly < netherCellHeight; ly++ {
							y := baseY + ly
							if y < seaLevel {
								out[y] = StateLava
								worldSurface = y
							} else {
								out[y] = StateAir
							}
						}
					}
					c00, c01 = c10, c11
					continue
				}
			}

			d0 := c10 - c00
			d1 := c11 - c01
			for ly := 0; ly < netherCellHeight; ly++ {
				fy := netherCellFY[ly]
				v0 := c00 + fy*d0
				v1 := c01 + fy*d1
				v := v0 + fz*(v1-v0)
				density := squeeze64(v)
				y := baseY + ly
				if colBeard != nil {
					density += colBeard.compute(wx, y, wz)
				}
				var state uint16
				if density > 0 {
					state = StateNetherrack
					worldSurface = y
				} else if y < seaLevel {
					state = StateLava
					worldSurface = y
				} else {
					state = StateAir
				}
				out[y] = state
			}
			c00, c01 = c10, c11
		}
		return worldSurface
	}

	// Generic fallback for any custom density graph.
	nGrids := len(grids)
	var cellsBuf [16]interpCell
	var cells []interpCell
	if nGrids <= len(cellsBuf) {
		cells = cellsBuf[:nGrids]
	} else {
		cells = make([]interpCell, nGrids)
	}
	for n := 0; n < nGrids; n++ {
		g := &grids[n]
		cells[n].c00 = lerpf(fx, g[cx0][cz0][0], g[cx1][cz0][0])
		cells[n].c01 = lerpf(fx, g[cx0][cz1][0], g[cx1][cz1][0])
	}
	interp = interp[:nGrids]
	ctx := worldgen.FunctionContext{X: float64(wx), Z: float64(wz)}.WithInterp(interp)
	worldSurface := netherMinY - 1
	for cy0 := 0; cy0 < netherCellsY; cy0++ {
		cy1 := cy0 + 1
		for n := range cells {
			g := &grids[n]
			c := &cells[n]
			c10 := lerpf(fx, g[cx0][cz0][cy1], g[cx1][cz0][cy1])
			c11 := lerpf(fx, g[cx0][cz1][cy1], g[cx1][cz1][cy1])
			c.c10 = c10
			c.c11 = c11
			c.d0 = c10 - c.c00
			c.d1 = c11 - c.c01
		}
		baseY := cy0 * netherCellHeight
		for ly := 0; ly < netherCellHeight; ly++ {
			fy := netherCellFY[ly]
			for n := range cells {
				c := &cells[n]
				v0 := c.c00 + fy*c.d0
				v1 := c.c01 + fy*c.d1
				interp[n] = v0 + fz*(v1-v0)
			}
			y := baseY + ly
			ctx.Y = float64(y)
			density := od.Final.Compute(ctx)
			if colBeard != nil {
				density += colBeard.compute(wx, y, wz)
			}
			var state uint16
			if density > 0 {
				state = StateNetherrack
				worldSurface = y
			} else if y < seaLevel {
				state = StateLava
				worldSurface = y
			} else {
				state = StateAir
			}
			out[y] = state
		}
		for n := range cells {
			c := &cells[n]
			c.c00 = c.c10
			c.c01 = c.c11
		}
	}
	return worldSurface
}

func applyNetherSurfaceRule(od *worldgen.OverworldDensity, rules *worldgen.SurfaceRuleSet, sctx *worldgen.SurfaceContext, zoomed *netherZoomedBiomes, out *[netherHeight]uint16, wx, wz, topY int, biomeName string) {
	if topY < netherMinY {
		return
	}

	// Defer rules.BeginColumn (6 NormalNoise samples) until a block actually
	// reaches a noise-dependent surface rule (y <= 121 within stone-depth range).
	// Bedrock floor/roof gradients only read sctx.X, sctx.Y, sctx.Z.
	sctx.X, sctx.Z = wx, wz
	begun := false
	surfaceDepth := od.Surface.SurfaceDepth(wx, wz)
	sctx.SeaLevel = od.SeaLevel
	sctx.BiomeName = biomeName
	sctx.MinY = netherMinY
	sctx.SurfaceSecondary = 0
	sctx.SurfaceDepth = surfaceDepth
	sctx.MinSurfaceLevel = netherMinY
	sctx.Steep = false

	// Check if every Y in column (wx, wz) resolves to a single zoomed biome.
	colBiome := ""
	if zoomed != nil {
		colBiome = zoomed.columnUniformBiome(wx, wz)
	}
	isForest := colBiome == "minecraft:crimson_forest" || colBiome == "minecraft:warped_forest"
	isWastes := colBiome == "minecraft:nether_wastes"

	// In vanilla nether.json surface_rule:
	//   - y == 127: always bedrock; y == 0: always bedrock
	//   - y in [123..126]: bedrock_roof gradient / netherrack (no noise_threshold)
	//   - y == 122: always netherrack (y_above below_top 5)
	//   - y in [1..4]: bedrock_floor gradient, falling through to biome rules only if within stone_depth
	//   - y in [5..121]:
	//       * crimson/warped_forest: only stoneDepthAbove == 1 (global floor) can change netherrack
	//       * nether_wastes: only y <= 34 && stoneDepthAbove <= maxDepth can change netherrack
	//       * basalt_deltas / soul_sand_valley / border: only stoneDepthAbove <= maxDepth || stoneDepthBelow <= maxDepth
	maxDepth := 1 + surfaceDepth
	if maxDepth < 1 {
		maxDepth = 1
	}

	stoneDepthAbove := 0
	waterHeight := worldgen.NoWaterAbove
	nextCeilingStoneY := math.MaxInt

	for y := topY; y >= netherMinY; y-- {
		old := out[y]
		if old == StateAir {
			stoneDepthAbove = 0
			waterHeight = worldgen.NoWaterAbove
			continue
		}
		if isFluidState(old) {
			if waterHeight == worldgen.NoWaterAbove {
				waterHeight = y + 1
			}
			continue
		}
		if nextCeilingStoneY >= y {
			nextCeilingStoneY = worldgen.WayBelowMinY
			for vy := y - 1; vy >= netherMinY-1; vy-- {
				if vy >= netherMinY && isStoneState(out[vy]) {
					continue
				}
				nextCeilingStoneY = vy + 1
				break
			}
		}
		stoneDepthAbove++
		if old != StateNetherrack {
			continue
		}
		if y == 127 || y == 0 {
			out[y] = StateBedrock
			continue
		}
		if y == 122 {
			continue
		}
		stoneDepthBelow := y - nextCeilingStoneY + 1
		if y >= 5 && y <= 121 {
			if isForest {
				if stoneDepthAbove > 1 {
					skipTo := nextCeilingStoneY
					if skipTo < 5 {
						skipTo = 5
					}
					if skipTo < y {
						stoneDepthAbove += y - skipTo
						y = skipTo
					}
					continue
				}
			} else if isWastes {
				if stoneDepthAbove > maxDepth {
					skipTo := nextCeilingStoneY
					if skipTo < 5 {
						skipTo = 5
					}
					if skipTo < y {
						stoneDepthAbove += y - skipTo
						y = skipTo
					}
					continue
				}
				if y >= 35 {
					skipTo := nextCeilingStoneY
					if skipTo < 35 {
						skipTo = 35
					}
					if skipTo < y {
						stoneDepthAbove += y - skipTo
						y = skipTo
					}
					continue
				}
			} else if stoneDepthAbove > maxDepth && stoneDepthBelow > maxDepth {
				skipTo := nextCeilingStoneY + maxDepth
				if skipTo < 5 {
					skipTo = 5
				}
				if skipTo < y {
					stoneDepthAbove += y - skipTo
					y = skipTo
				}
				continue
			}
			if !begun {
				rules.BeginColumn(sctx, wx, wz)
				begun = true
			}
		} else if y <= 4 && (stoneDepthAbove <= maxDepth || stoneDepthBelow <= maxDepth) {
			if !begun {
				rules.BeginColumn(sctx, wx, wz)
				begun = true
			}
		}
		sctx.Y = y
		sctx.StoneDepthAbove = stoneDepthAbove
		sctx.StoneDepthBelow = stoneDepthBelow
		sctx.WaterHeight = waterHeight
		if state, ok := rules.Apply(sctx); ok {
			out[y] = state
		}
	}
}

type netherZoomedBiomes struct {
	od          *worldgen.OverworldDensity
	zoomSeed    int64
	qx0, qz0    int
	uniform     bool
	uniformName string
	names       [biomeZoomSpan][biomeZoomSpan]string
	quadUniform [biomeZoomSpan - 1][biomeZoomSpan - 1]string
}

var netherZoomedBiomesPool = sync.Pool{
	New: func() any {
		return &netherZoomedBiomes{}
	},
}

func newNetherZoomedBiomes(od *worldgen.OverworldDensity, seed int64, cx, cz int32) *netherZoomedBiomes {
	z := netherZoomedBiomesPool.Get().(*netherZoomedBiomes)
	z.od = od
	z.zoomSeed = obfuscateBiomeSeed(seed)
	z.qx0 = int(cx)*4 - 1
	z.qz0 = int(cz)*4 - 1

	table := worldgen.NetherBiomeTable()
	seaLevel := od.SeaLevel
	uniform := true
	var first string
	for i := 0; i < biomeZoomSpan; i++ {
		wx := (z.qx0 + i) * 4
		for k := 0; k < biomeZoomSpan; k++ {
			wz := (z.qz0 + k) * 4
			pt := worldgen.SampleColumn(od, seaLevel, wx, wz)
			name := table.FindBiome(pt)
			z.names[i][k] = name
			if i == 0 && k == 0 {
				first = name
			} else if name != first {
				uniform = false
			}
		}
	}
	z.uniform = uniform
	z.uniformName = first
	if !uniform {
		for i := 0; i < biomeZoomSpan-1; i++ {
			for k := 0; k < biomeZoomSpan-1; k++ {
				n00 := z.names[i][k]
				if n00 == z.names[i][k+1] && n00 == z.names[i+1][k] && n00 == z.names[i+1][k+1] {
					z.quadUniform[i][k] = n00
				} else {
					z.quadUniform[i][k] = ""
				}
			}
		}
	}
	return z
}

func releaseNetherZoomedBiomes(z *netherZoomedBiomes) {
	if z == nil {
		return
	}
	z.od = nil
	netherZoomedBiomesPool.Put(z)
}

func (z *netherZoomedBiomes) BiomeAt(x, y, zc int) string {
	return z.at(x, y, zc)
}

// columnUniformBiome returns the unique zoomed biome for column (x, zc) across
// all Y if all four surrounding quart cells share that biome, or "" otherwise.
func (z *netherZoomedBiomes) columnUniformBiome(x, zc int) string {
	li := ((x - 2) >> 2) - z.qx0
	ki := ((zc - 2) >> 2) - z.qz0
	if uint(li) < biomeZoomSpan-1 && uint(ki) < biomeZoomSpan-1 {
		if z.uniform {
			return z.uniformName
		}
		return z.quadUniform[li][ki]
	}
	return ""
}

func (z *netherZoomedBiomes) at(x, y, zc int) string {
	li := ((x - 2) >> 2) - z.qx0
	ki := ((zc - 2) >> 2) - z.qz0
	if uint(li) < biomeZoomSpan-1 && uint(ki) < biomeZoomSpan-1 {
		if z.uniform {
			return z.uniformName
		}
		if b := z.quadUniform[li][ki]; b != "" {
			return b
		}
	}
	qx, _, qz := zoomQuart(z.zoomSeed, x, y, zc)
	i, k := qx-z.qx0, qz-z.qz0
	if uint(i) < biomeZoomSpan && uint(k) < biomeZoomSpan {
		return z.names[i][k]
	}
	pt := worldgen.SampleColumn(z.od, z.od.SeaLevel, qx*4, qz*4)
	return worldgen.NetherBiomeTable().FindBiome(pt)
}

func fillNetherBiomes3DDirect(c *Chunk, qBiomeIDs [biomeCellsXZ][biomeCellsXZ]uint16) {
	var secCells [biomeCellsPerSection]uint16
	for by := 0; by < biomeCellsXZ; by++ {
		yOff := by << (biomeCellsXZBits * 2)
		for bz := 0; bz < biomeCellsXZ; bz++ {
			yzOff := yOff | (bz << biomeCellsXZBits)
			for bx := 0; bx < biomeCellsXZ; bx++ {
				secCells[yzOff|bx] = qBiomeIDs[bx][bz]
			}
		}
	}
	for off := 0; off < netherDimSections; off++ {
		buf := new([biomeCellsPerSection]uint16)
		*buf = secCells
		c.biomes[netherStartSec+off] = buf
	}
}

type netherCarveView struct {
	cols         *[16][16][netherHeight]uint16
	od           *worldgen.OverworldDensity
	rules        *worldgen.SurfaceRuleSet
	sctx         *worldgen.SurfaceContext
	biomes       *[16][16]string
	worldSurface *[16][16]int
	baseX, baseZ int
}

func (v *netherCarveView) Block(lx, y, lz int) uint16 {
	if uint(y) >= netherHeight || uint(lx) >= 16 || uint(lz) >= 16 {
		return StateAir
	}
	return v.cols[lx][lz][y]
}

func (v *netherCarveView) SetBlock(lx, y, lz int, state uint16) {
	if uint(y) >= netherHeight || uint(lx) >= 16 || uint(lz) >= 16 {
		return
	}
	v.cols[lx][lz][y] = state
}

func (v *netherCarveView) Replaceable(state uint16) bool {
	return netherCarverReplaceable(state)
}

func (v *netherCarveView) TopMaterial(_, _, _ int, _ bool) (uint16, bool) {
	return 0, false
}

var (
	netherCarverReplaceableOnce sync.Once
	netherCarverReplaceableSet  []bool
)

func initNetherCarverReplaceable(names []string) {
	netherCarverReplaceableOnce.Do(func() {
		stateByIDOnce.Do(buildStateTable)
		netherCarverReplaceableSet = make([]bool, totalBlockStates)
		for _, name := range names {
			for _, id := range idsByName[name] {
				if int(id) < len(netherCarverReplaceableSet) {
					netherCarverReplaceableSet[id] = true
				}
			}
		}
	})
}

func netherCarverReplaceable(state uint16) bool {
	if int(state) >= len(netherCarverReplaceableSet) {
		return false
	}
	return netherCarverReplaceableSet[state]
}
