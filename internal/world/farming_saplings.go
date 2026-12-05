// Sapling growth, datapack tree placement and fallback tree generation,
// huge mushroom growth, leaf distance propagation, leaf decay, and leaf
// decay drop helpers.

package world

import (
	"math/rand"
	"strconv"
	"strings"

	"regionio/internal/worldgen"
)

// ---------------------------------------------------------------------------
// Saplings Growing into Trees
// ---------------------------------------------------------------------------

func (c *Cache) randomTickSaplingWithChunk(ch *Chunk, x, y, z int, state uint16, rng *rand.Rand, res *BlockUpdateResult) {
	if farmingFlags[state]&ffMangroveHanging != 0 {
		return
	}
	if c.rawBrightnessAtWithChunk(ch, x, y+1, z) < 9 {
		return
	}
	if rng.Intn(7) != 0 {
		return
	}
	if nextState := farmingNextState[state]; nextState != 0 {
		c.setBlockRecorded(x, y, z, nextState, res)
		return
	}
	c.AdvanceSapling(x, y, z, rng, res)
}

// AdvanceSapling advances a sapling's growth stage (stage 0 -> 1, or stage 1 ->
// full tree placement). For mangrove_propagule (age 0..4, stage 0..1) and
// azalea / flowering_azalea (no stage property), it transitions into tree
// growth when ready.
func (c *Cache) AdvanceSapling(x, y, z int, rng *rand.Rand, res *BlockUpdateResult) bool {
	state := c.GetBlock(x, y, z)
	ensureFarmingTables()
	if int(state) < totalBlockStates &&
		farmingRTDispatch[state]&rtKindMask == rtSapling &&
		farmingFlags[state]&ffMangroveHanging == 0 {
		if nextState := farmingNextState[state]; nextState != 0 {
			return c.setBlockRecorded(x, y, z, nextState, res)
		}
		if rng == nil {
			rng = rand.New(rand.NewSource(1))
		}
		return c.GrowTreeFromSapling(x, y, z, rng, res)
	}
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(1))
	}
	if stage, hasStage := info.Properties["stage"]; hasStage && stage == "0" {
		if nextState, ok := withStateProperty(state, "stage", "1"); ok {
			return c.setBlockRecorded(x, y, z, nextState, res)
		}
		return false
	}
	return c.GrowTreeFromSapling(x, y, z, rng, res)
}

// GrowTreeFromSapling replaces a sapling (or 2x2 sapling arrangement) at
// (x, y, z) with a generated tree by invoking the datapack tree feature code in
// internal/world (placeConfiguredVegetation / placeTree) and recording all
// block and lighting updates.
func (c *Cache) GrowTreeFromSapling(x, y, z int, rng *rand.Rand, res *BlockUpdateResult) bool {
	state := c.GetBlock(x, y, z)
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(1))
	}

	featureName, originX, originZ, is2x2 := c.selectSaplingTreeFeature(x, y, z, info.Name, rng)
	if featureName == "" {
		return false
	}

	cx, cz := int32(originX>>4), int32(originZ>>4)
	set := loadFarmingFeatureSet()

	if set != nil {
		// Snapshot the 3x3 chunk neighborhood around (cx, cz) into a decorationRegion.
		chunks := make([]*Chunk, 0, 9)
		origSnapshots := make(map[[2]int32]*Chunk, 9)
		allLoaded := true
		for dz := int32(-1); dz <= 1; dz++ {
			for dx := int32(-1); dx <= 1; dx++ {
				ch := c.chunkAt(cx+dx, cz+dz)
				if ch == nil {
					allLoaded = false
					break
				}
				before, _ := ch.snapshot()
				working, _ := ch.snapshot()
				origSnapshots[[2]int32{cx + dx, cz + dz}] = before
				chunks = append(chunks, working)
			}
		}

		if allLoaded {
			if region, err := newDecorationRegion(chunks); err == nil {
				region.bindSeed(rng.Int63())
				if err := region.setSource(cx, cz); err == nil {
					// Clear the sapling(s) in the working region and ensure dirt below so
					// tree_features.go's isDirtState check succeeds even if grown on farmland.
					saplingPositions := []BlockPos{{X: originX, Y: y, Z: originZ}}
					if is2x2 {
						saplingPositions = []BlockPos{
							{X: originX, Y: y, Z: originZ},
							{X: originX + 1, Y: y, Z: originZ},
							{X: originX, Y: y, Z: originZ + 1},
							{X: originX + 1, Y: y, Z: originZ + 1},
						}
					}
					for _, sp := range saplingPositions {
						region.setBlock(sp.X, sp.Y, sp.Z, StateAir)
						if isBlockNamed(region.getBlock(sp.X, sp.Y-1, sp.Z), "minecraft:farmland") {
							region.setBlock(sp.X, sp.Y-1, sp.Z, StateDirt)
						}
					}

					wRng, _ := worldgen.DecorationRandom(rng.Int63(), 0, 0)
					_ = region.placeConfiguredVegetation(
						set,
						wRng,
						worldgen.FeaturePosition{X: originX, Y: y, Z: originZ},
						featureName,
						worldgen.PlacementContext{},
					)

					// Count how many non-air blocks were placed at or above y.
					placedTreeBlocks := 0
					type diffCell struct {
						x, y, z  int
						newState uint16
					}
					var diffs []diffCell
					minY, maxY := c.yBounds()
					for _, working := range chunks {
						before := origSnapshots[[2]int32{working.X, working.Z}]
						baseX, baseZ := int(working.X)*16, int(working.Z)*16
						for sy := Max(minY, y-2); sy < Min(maxY, y+36); sy++ {
							for lz := 0; lz < 16; lz++ {
								for lx := 0; lx < 16; lx++ {
									oldSt := before.getBlock(lx, sy, lz)
									newSt := working.getBlock(lx, sy, lz)
									if oldSt != newSt {
										diffs = append(diffs, diffCell{
											x:        baseX + lx,
											y:        sy,
											z:        baseZ + lz,
											newState: newSt,
										})
										if sy >= y && newSt != StateAir {
											placedTreeBlocks++
										}
									}
								}
							}
						}
					}

					if placedTreeBlocks > 0 {
						for _, d := range diffs {
							c.setBlockRecorded(d.x, d.y, d.z, d.newState, res)
						}
						c.scheduleAround(originX, y, originZ)
						return true
					}
				}
			}
		}
	}

	// Fallback if the datapack feature did not place (e.g. tight ceiling or
	// single dark_oak/mangrove in a unit test): build a compact vanilla-shaped
	// tree using the sapling's matching wood and leaf blocks.
	return c.growFallbackTree(originX, y, originZ, info.Name, is2x2, rng, res)
}

func (c *Cache) selectSaplingTreeFeature(x, y, z int, saplingName string, rng *rand.Rand) (feature string, ox, oz int, is2x2 bool) {
	// Check 2x2 mega sapling formation for spruce, jungle, dark_oak, pale_oak.
	switch saplingName {
	case "minecraft:dark_oak_sapling", "minecraft:pale_oak_sapling",
		"minecraft:spruce_sapling", "minecraft:jungle_sapling":
		for dx := 0; dx >= -1; dx-- {
			for dz := 0; dz >= -1; dz-- {
				if isBlockNamed(c.GetBlock(x+dx, y, z+dz), saplingName) &&
					isBlockNamed(c.GetBlock(x+dx+1, y, z+dz), saplingName) &&
					isBlockNamed(c.GetBlock(x+dx, y, z+dz+1), saplingName) &&
					isBlockNamed(c.GetBlock(x+dx+1, y, z+dz+1), saplingName) {
					switch saplingName {
					case "minecraft:dark_oak_sapling":
						return "minecraft:dark_oak", x + dx, z + dz, true
					case "minecraft:pale_oak_sapling":
						return "minecraft:pale_oak", x + dx, z + dz, true
					case "minecraft:spruce_sapling":
						if rng.Intn(2) == 0 {
							return "minecraft:mega_spruce", x + dx, z + dz, true
						}
						return "minecraft:mega_pine", x + dx, z + dz, true
					case "minecraft:jungle_sapling":
						return "minecraft:mega_jungle_tree", x + dx, z + dz, true
					}
				}
			}
		}
	}

	switch saplingName {
	case "minecraft:oak_sapling":
		if c.hasFlowerNearSapling(x, y, z) {
			if rng.Intn(10) == 0 {
				return "minecraft:fancy_oak_bees_005", x, z, false
			}
			return "minecraft:oak_bees_005", x, z, false
		}
		if rng.Intn(10) == 0 {
			return "minecraft:fancy_oak", x, z, false
		}
		return "minecraft:oak", x, z, false
	case "minecraft:birch_sapling":
		if c.hasFlowerNearSapling(x, y, z) {
			return "minecraft:birch_bees_005", x, z, false
		}
		return "minecraft:birch", x, z, false
	case "minecraft:spruce_sapling":
		return "minecraft:spruce", x, z, false
	case "minecraft:jungle_sapling":
		return "minecraft:jungle_tree_no_vine", x, z, false
	case "minecraft:acacia_sapling":
		return "minecraft:acacia", x, z, false
	case "minecraft:cherry_sapling":
		if c.hasFlowerNearSapling(x, y, z) {
			return "minecraft:cherry_bees_005", x, z, false
		}
		return "minecraft:cherry", x, z, false
	case "minecraft:dark_oak_sapling":
		return "minecraft:dark_oak", x, z, false
	case "minecraft:pale_oak_sapling":
		return "minecraft:pale_oak", x, z, false
	case "minecraft:mangrove_propagule":
		return "minecraft:mangrove", x, z, false
	case "minecraft:azalea", "minecraft:flowering_azalea":
		return "minecraft:azalea_tree", x, z, false
	}
	return "", x, z, false
}

func (c *Cache) hasFlowerNearSapling(x, y, z int) bool {
	if c == nil {
		return false
	}
	minY, maxY := c.yBounds()
	y0 := y - 1
	if y0 < minY {
		y0 = minY
	}
	y1 := y + 1
	if y1 >= maxY {
		y1 = maxY - 1
	}
	if y0 > y1 {
		return false
	}
	ensureFarmingTables()

	minX, maxX := x-2, x+2
	minZ, maxZ := z-2, z+2
	cx0, cx1 := int32(minX>>4), int32(maxX>>4)
	cz0, cz1 := int32(minZ>>4), int32(maxZ>>4)

	for cx := cx0; cx <= cx1; cx++ {
		baseX := int(cx) * 16
		lx0 := minX - baseX
		if lx0 < 0 {
			lx0 = 0
		}
		lx1 := maxX - baseX
		if lx1 > 15 {
			lx1 = 15
		}
		for cz := cz0; cz <= cz1; cz++ {
			baseZ := int(cz) * 16
			lz0 := minZ - baseZ
			if lz0 < 0 {
				lz0 = 0
			}
			lz1 := maxZ - baseZ
			if lz1 > 15 {
				lz1 = 15
			}
			ch := c.farmingChunkAt(cx, cz)
			if ch == nil {
				continue
			}
			ch.mu.RLock()
			for ny := y0; ny <= y1; ny++ {
				si := (ny - MinY) >> 4
				if !ch.inSectionBounds(si) {
					continue
				}
				sec := ch.sections[si]
				if sec == nil {
					continue
				}
				yOff := (ny & 15) << 8
				for lz := lz0; lz <= lz1; lz++ {
					rowOff := yOff | (lz << 4)
					for lx := lx0; lx <= lx1; lx++ {
						st := sec[rowOff|lx]
						if st != StateAir && int(st) < totalBlockStates && farmingFlags[st]&ffIsSaplingFlower != 0 {
							ch.mu.RUnlock()
							return true
						}
					}
				}
			}
			ch.mu.RUnlock()
		}
	}
	return false
}

func isSaplingFlowerBlock(state uint16) bool {
	if state == StateAir {
		return false
	}
	ensureFarmingTables()
	return int(state) < totalBlockStates && farmingFlags[state]&ffIsSaplingFlower != 0
}

func (c *Cache) growFallbackTree(x, y, z int, saplingName string, is2x2 bool, rng *rand.Rand, res *BlockUpdateResult) bool {
	logName, leafName := saplingLogAndLeafNames(saplingName)
	logState, okLog := nameToStateID(logName, map[string]string{"axis": "y"})
	if !okLog {
		logState = StateOakLog
	}
	height := 5 + rng.Intn(2)
	if y+height+1 >= c.maxY() {
		return false
	}
	// Check vertical clearance for the trunk.
	for ty := y + 1; ty <= y+height; ty++ {
		st := c.GetBlock(x, ty, z)
		if !isAirState(st) && !isLeafBlock(st) && !strings.HasSuffix(stateNameOf(st), "_sapling") {
			return false
		}
	}
	if y > c.minY() && isSoilOrFarmland(c.GetBlock(x, y-1, z)) {
		underState := StateDirt
		if saplingName == "minecraft:azalea" || saplingName == "minecraft:flowering_azalea" {
			if rooted, ok := nameToStateID("minecraft:rooted_dirt", nil); ok {
				underState = rooted
			}
		}
		c.setBlockRecorded(x, y-1, z, underState, res)
	}
	if is2x2 && saplingName == "minecraft:spruce_sapling" && y > c.minY() {
		if podzol, ok := nameToStateID("minecraft:podzol", map[string]string{"snowy": "false"}); ok {
			for dx := -1; dx <= 2; dx++ {
				for dz := -1; dz <= 2; dz++ {
					ground := c.GetBlock(x+dx, y-1, z+dz)
					if isBlockNamed(ground, "minecraft:grass_block") || isBlockNamed(ground, "minecraft:dirt") {
						c.setBlockRecorded(x+dx, y-1, z+dz, podzol, res)
					}
				}
			}
		}
	}
	if is2x2 {
		for dx := 0; dx <= 1; dx++ {
			for dz := 0; dz <= 1; dz++ {
				c.setBlockRecorded(x+dx, y, z+dz, StateAir, res)
			}
		}
	}
	for ty := y; ty < y+height; ty++ {
		c.setBlockRecorded(x, ty, z, logState, res)
		if is2x2 {
			c.setBlockRecorded(x+1, ty, z, logState, res)
			c.setBlockRecorded(x, ty, z+1, logState, res)
			c.setBlockRecorded(x+1, ty, z+1, logState, res)
		}
	}
	topY := y + height - 1
	for ly := topY - 2; ly <= topY+1; ly++ {
		radius := 2
		if ly >= topY {
			radius = 1
		}
		for dx := -radius; dx <= radius; dx++ {
			for dz := -radius; dz <= radius; dz++ {
				if absInt(dx) == radius && absInt(dz) == radius && ly == topY+1 {
					continue
				}
				lx, lz := x+dx, z+dz
				if !isAirState(c.GetBlock(lx, ly, lz)) {
					continue
				}
				dist := absInt(dx) + absInt(dz)
				if ly > topY {
					dist += ly - topY
				}
				if dist < 1 {
					dist = 1
				}
				if dist > 7 {
					dist = 7
				}
				leafState, ok := nameToStateID(leafName, map[string]string{
					"distance":    strconv.Itoa(dist),
					"persistent":  "false",
					"waterlogged": "false",
				})
				if ok {
					c.setBlockRecorded(lx, ly, lz, leafState, res)
				}
			}
		}
	}
	c.updateLeafDistancesAround(x, topY, z, res)
	return true
}

func saplingLogAndLeafNames(saplingName string) (logName, leafName string) {
	switch saplingName {
	case "minecraft:spruce_sapling":
		return "minecraft:spruce_log", "minecraft:spruce_leaves"
	case "minecraft:birch_sapling":
		return "minecraft:birch_log", "minecraft:birch_leaves"
	case "minecraft:jungle_sapling":
		return "minecraft:jungle_log", "minecraft:jungle_leaves"
	case "minecraft:acacia_sapling":
		return "minecraft:acacia_log", "minecraft:acacia_leaves"
	case "minecraft:dark_oak_sapling":
		return "minecraft:dark_oak_log", "minecraft:dark_oak_leaves"
	case "minecraft:pale_oak_sapling":
		return "minecraft:pale_oak_log", "minecraft:pale_oak_leaves"
	case "minecraft:cherry_sapling":
		return "minecraft:cherry_log", "minecraft:cherry_leaves"
	case "minecraft:mangrove_propagule":
		return "minecraft:mangrove_log", "minecraft:mangrove_leaves"
	case "minecraft:azalea":
		return "minecraft:oak_log", "minecraft:azalea_leaves"
	case "minecraft:flowering_azalea":
		return "minecraft:oak_log", "minecraft:flowering_azalea_leaves"
	default:
		return "minecraft:oak_log", "minecraft:oak_leaves"
	}
}

func Max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func Min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (c *Cache) growHugeMushroom(x, y, z int, mushroomName string, rng *rand.Rand, res *BlockUpdateResult) bool {
	set := loadFarmingFeatureSet()
	if set == nil {
		return false
	}
	featureName := "minecraft:huge_brown_mushroom"
	if mushroomName == "minecraft:red_mushroom" {
		featureName = "minecraft:huge_red_mushroom"
	}
	cx, cz := int32(x>>4), int32(z>>4)
	chunks := make([]*Chunk, 0, 9)
	origSnapshots := make(map[[2]int32]*Chunk, 9)
	for dz := int32(-1); dz <= 1; dz++ {
		for dx := int32(-1); dx <= 1; dx++ {
			ch := c.chunkAt(cx+dx, cz+dz)
			if ch == nil {
				return false
			}
			before, _ := ch.snapshot()
			working, _ := ch.snapshot()
			origSnapshots[[2]int32{cx + dx, cz + dz}] = before
			chunks = append(chunks, working)
		}
	}
	region, err := newDecorationRegion(chunks)
	if err != nil {
		return false
	}
	region.bindSeed(rng.Int63())
	if err := region.setSource(cx, cz); err != nil {
		return false
	}
	region.setBlock(x, y, z, StateAir)
	wRng, _ := worldgen.DecorationRandom(rng.Int63(), 0, 0)
	_ = region.placeConfiguredVegetation(set, wRng, worldgen.FeaturePosition{X: x, Y: y, Z: z}, featureName, worldgen.PlacementContext{})

	placed := 0
	minY, maxY := c.yBounds()
	for _, working := range chunks {
		before := origSnapshots[[2]int32{working.X, working.Z}]
		baseX, baseZ := int(working.X)*16, int(working.Z)*16
		for sy := Max(minY, y); sy < Min(maxY, y+16); sy++ {
			for lz := 0; lz < 16; lz++ {
				for lx := 0; lx < 16; lx++ {
					if working.getBlock(lx, sy, lz) != before.getBlock(lx, sy, lz) && working.getBlock(lx, sy, lz) != StateAir {
						placed++
					}
				}
			}
		}
		_ = baseX
		_ = baseZ
	}
	if placed == 0 {
		return false
	}
	for _, working := range chunks {
		before := origSnapshots[[2]int32{working.X, working.Z}]
		baseX, baseZ := int(working.X)*16, int(working.Z)*16
		for sy := Max(minY, y); sy < Min(maxY, y+16); sy++ {
			for lz := 0; lz < 16; lz++ {
				for lx := 0; lx < 16; lx++ {
					newSt := working.getBlock(lx, sy, lz)
					if newSt != before.getBlock(lx, sy, lz) {
						c.setBlockRecorded(baseX+lx, sy, baseZ+lz, newSt, res)
					}
				}
			}
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// Leaf Distance & Leaf Decay
// ---------------------------------------------------------------------------

func isLeafBlockName(name string) bool {
	return strings.HasSuffix(name, "_leaves")
}

func isLogOrStemBlockName(name string) bool {
	if strings.HasSuffix(name, "_log") || strings.HasSuffix(name, "_wood") || strings.HasSuffix(name, "_hyphae") {
		return true
	}
	switch name {
	case "minecraft:crimson_stem", "minecraft:stripped_crimson_stem",
		"minecraft:warped_stem", "minecraft:stripped_warped_stem",
		"minecraft:mangrove_roots":
		return true
	}
	return false
}

func isLeafBlock(state uint16) bool {
	if state == StateOakLeaf {
		return true
	}
	if state == StateAir {
		return false
	}
	ensureFarmingTables()
	return int(state) < totalBlockStates && farmingRTDispatch[state]&rtKindMask == rtLeaves
}

func isLogOrStemBlock(state uint16) bool {
	if state == StateOakLog {
		return true
	}
	if state == StateAir {
		return false
	}
	ensureFarmingTables()
	return int(state) < totalBlockStates && farmingFlags[state]&ffIsLogOrStem != 0
}

func leafStateWithDistance(state uint16, dist uint8) uint16 {
	if int(state) < totalBlockStates && dist >= 1 && dist <= 7 {
		if vIdx := farmingAux[state]; vIdx != 0 {
			if st := farmingLeafDistState[vIdx][dist]; st != 0 {
				return st
			}
		}
	}
	if updated, ok := withStateProperty(state, "distance", strconv.Itoa(int(dist))); ok {
		return updated
	}
	return 0
}

func stateNameOf(state uint16) string {
	info, ok := stateByID(state)
	if !ok {
		return ""
	}
	return info.Name
}

func (c *Cache) computeSingleLeafDistance(x, y, z int) int {
	ensureFarmingTables()
	return c.computeSingleLeafDistanceWithChunk(nil, x, y, z)
}

func (c *Cache) computeSingleLeafDistanceWithChunk(ch *Chunk, x, y, z int) int {
	minY, maxY := c.yBounds()
	best := 7
	lx, lz := x&15, z&15

	if lx >= 1 && lx <= 14 && lz >= 1 && lz <= 14 {
		cx, cz := int32(x>>4), int32(z>>4)
		if ch == nil || ch.X != cx || ch.Z != cz {
			ch = c.farmingChunkAt(cx, cz)
			if ch == nil {
				return best
			}
		}
		ch.mu.RLock()
		for _, off := range sixNeighborOffsets {
			ny := y + off[1]
			if ny < minY || ny >= maxY {
				continue
			}
			nState := ch.getBlock(lx+off[0], ny, lz+off[2])
			if nState == StateAir || int(nState) >= totalBlockStates {
				continue
			}
			if farmingFlags[nState]&ffIsLogOrStem != 0 {
				ch.mu.RUnlock()
				return 1
			}
			if farmingRTDispatch[nState]&rtKindMask == rtLeaves {
				if d := int(farmingVal[nState]); d > 0 && d+1 < best {
					best = d + 1
				}
			}
		}
		ch.mu.RUnlock()
		return best
	}

	for _, off := range sixNeighborOffsets {
		nx, ny, nz := x+off[0], y+off[1], z+off[2]
		if ny < minY || ny >= maxY {
			continue
		}
		var nState uint16
		if ch != nil && ch.X == int32(nx>>4) && ch.Z == int32(nz>>4) {
			nState = ch.GetBlock(nx&15, ny, nz&15)
		} else {
			nState = c.GetBlock(nx, ny, nz)
		}
		if nState == StateAir || int(nState) >= totalBlockStates {
			continue
		}
		if farmingFlags[nState]&ffIsLogOrStem != 0 {
			return 1
		}
		if farmingRTDispatch[nState]&rtKindMask == rtLeaves {
			if d := int(farmingVal[nState]); d > 0 && d+1 < best {
				best = d + 1
			}
		}
	}
	return best
}

const (
	leafGridSide  = 15 // [-7..7] covers the [-6..6] shell plus its 1-block neighbor halo
	leafGridPlane = leafGridSide * leafGridSide
	leafGridVol   = leafGridSide * leafGridPlane
)

// updateLeafDistancesAround recalculates the distance property (1..7) of all
// leaves connected within a 6-block Manhattan shell around (x, y, z) when a log
// or leaf block is placed or broken.
func (c *Cache) updateLeafDistancesAround(x, y, z int, res *BlockUpdateResult) {
	ensureFarmingTables()
	minY, maxY := c.yBounds()

	// Stack-allocated 15x15x15 neighborhood grid eliminates heap map allocations
	// and replaces ~1,500+ individual GetBlock calls with 1..4 chunk-batched reads.
	var grid [leafGridVol]uint16
	var dist [leafGridVol]uint8 // 0 = not a leaf in the shell; 1..7 = current leaf distance
	var leafIdx [673]uint16
	leafCount := 0

	y0 := y - 7
	if y0 < minY {
		y0 = minY
	}
	y1 := y + 7
	if y1 >= maxY {
		y1 = maxY - 1
	}
	if y0 > y1 {
		return
	}

	minX, maxX := x-7, x+7
	minZ, maxZ := z-7, z+7
	cx0, cx1 := int32(minX>>4), int32(maxX>>4)
	cz0, cz1 := int32(minZ>>4), int32(maxZ>>4)

	for cx := cx0; cx <= cx1; cx++ {
		baseX := int(cx) * 16
		lx0 := minX - baseX
		if lx0 < 0 {
			lx0 = 0
		}
		lx1 := maxX - baseX
		if lx1 > 15 {
			lx1 = 15
		}
		for cz := cz0; cz <= cz1; cz++ {
			baseZ := int(cz) * 16
			lz0 := minZ - baseZ
			if lz0 < 0 {
				lz0 = 0
			}
			lz1 := maxZ - baseZ
			if lz1 > 15 {
				lz1 = 15
			}
			ch := c.farmingChunkAt(cx, cz)
			if ch == nil {
				continue
			}
			ch.mu.RLock()
			startSec, endSec := ch.sectionBounds()
			si0 := (y0 - MinY) >> 4
			if si0 < startSec {
				si0 = startSec
			}
			si1 := (y1 - MinY) >> 4
			if si1 >= endSec {
				si1 = endSec - 1
			}
			for si := si0; si <= si1; si++ {
				sec := ch.sections[si]
				if sec == nil {
					continue
				}
				secBaseY := MinY + si*16
				ly0 := y0 - secBaseY
				if ly0 < 0 {
					ly0 = 0
				}
				ly1 := y1 - secBaseY
				if ly1 > 15 {
					ly1 = 15
				}
				for ly := ly0; ly <= ly1; ly++ {
					wy := secBaseY + ly
					dy := wy - y
					ady := absInt(dy)
					gyOff := (dy + 7) * leafGridPlane
					yOff := ly << 8
					for lz := lz0; lz <= lz1; lz++ {
						dz := (baseZ + lz) - z
						adyz := ady + absInt(dz)
						if adyz > 8 {
							continue
						}
						gzOff := gyOff + (dz+7)*leafGridSide
						rowOff := yOff | (lz << 4)
						for lx := lx0; lx <= lx1; lx++ {
							dx := (baseX + lx) - x
							manh := adyz + absInt(dx)
							if manh > 8 {
								continue
							}
							st := sec[rowOff|lx]
							if st == StateAir {
								continue
							}
							idx := gzOff + (dx + 7)
							grid[idx] = st
							if manh <= 7 && dx >= -6 && dx <= 6 && dy >= -6 && dy <= 6 && dz >= -6 && dz <= 6 {
								if int(st) < totalBlockStates && farmingRTDispatch[st]&rtKindMask == rtLeaves {
									dist[idx] = 7
									leafIdx[leafCount] = uint16(idx)
									leafCount++
								}
							}
						}
					}
				}
			}
			ch.mu.RUnlock()
		}
	}

	if leafCount == 0 {
		return
	}

	var neighborSteps = [6]int{-1, 1, -leafGridSide, leafGridSide, -leafGridPlane, leafGridPlane}

	// Seed leaves adjacent to logs or outside-shell leaves.
	for i := 0; i < leafCount; i++ {
		idx := int(leafIdx[i])
		best := uint8(7)
		for _, step := range neighborSteps {
			nIdx := idx + step
			nState := grid[nIdx]
			if nState == StateAir || int(nState) >= totalBlockStates {
				continue
			}
			if farmingFlags[nState]&ffIsLogOrStem != 0 {
				best = 1
				break
			}
			if dist[nIdx] == 0 && farmingRTDispatch[nState]&rtKindMask == rtLeaves {
				if d := farmingVal[nState]; d > 0 && d+1 < best {
					best = d + 1
				}
			}
		}
		dist[idx] = best
	}

	// Relax distances across up to 7 passes.
	for pass := 0; pass < 7; pass++ {
		changed := false
		for i := 0; i < leafCount; i++ {
			idx := int(leafIdx[i])
			curDist := dist[idx]
			if curDist <= 1 {
				continue
			}
			best := curDist
			for _, step := range neighborSteps {
				if nd := dist[idx+step]; nd != 0 && nd+1 < best {
					best = nd + 1
				}
			}
			if best != curDist {
				dist[idx] = best
				changed = true
			}
		}
		if !changed {
			break
		}
	}

	for i := 0; i < leafCount; i++ {
		idx := int(leafIdx[i])
		wantDist := dist[idx]
		oldSt := grid[idx]
		if farmingVal[oldSt] == wantDist {
			continue
		}
		gy := idx / leafGridPlane
		rem := idx - gy*leafGridPlane
		gz := rem / leafGridSide
		gx := rem - gz*leafGridSide
		wx := x + gx - 7
		wy := y + gy - 7
		wz := z + gz - 7
		curSt := c.GetBlock(wx, wy, wz)
		if int(curSt) >= totalBlockStates || farmingRTDispatch[curSt]&rtKindMask != rtLeaves {
			continue
		}
		if farmingVal[curSt] == wantDist {
			continue
		}
		if updated := leafStateWithDistance(curSt, wantDist); updated != 0 && updated != curSt {
			c.setBlockRecorded(wx, wy, wz, updated, res)
		}
	}
}

func (c *Cache) randomTickLeavesWithChunk(ch *Chunk, x, y, z int, state uint16, res *BlockUpdateResult) {
	if farmingFlags[state]&ffLeafPersistent != 0 {
		return
	}
	actualDist := c.computeSingleLeafDistanceWithChunk(ch, x, y, z)
	if actualDist < 7 {
		if updated := leafStateWithDistance(state, uint8(actualDist)); updated != 0 && updated != state {
			c.setBlockRecorded(x, y, z, updated, res)
		}
		return
	}
	replacement := StateAir
	if farmingFlags[state]&ffLeafWaterlogged != 0 {
		replacement = StateWater
	}
	if c.setBlockRecorded(x, y, z, replacement, res) {
		c.updateLeafDistancesAround(x, y, z, res)
		c.runNeighborSupportPass(x, y, z, res)
		c.scheduleAround(x, y, z)
	}
}

// LeafDecayDrops computes vanilla item drops (sapling, sticks, apple) when a
// leaf block decays or is broken without silk touch / shears.
func LeafDecayDrops(state uint16, fortuneLevel int, rng *rand.Rand) []ItemStack {
	info, ok := stateByID(state)
	if !ok || !strings.HasSuffix(info.Name, "_leaves") {
		return nil
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(1))
	}
	if fortuneLevel < 0 {
		fortuneLevel = 0
	}

	var drops []ItemStack
	saplingName := leafToSaplingItemName(info.Name)
	if saplingName != "" {
		// Vanilla sapling chance is 1/20 (5%), or 1/40 (2.5%) for jungle_leaves.
		denom := 20 - fortuneLevel*4
		if info.Name == "minecraft:jungle_leaves" {
			denom = 40 - fortuneLevel*4
		}
		if denom < 10 {
			denom = 10
		}
		if rng.Intn(denom) == 0 {
			drops = append(drops, NewNamedItemStack(saplingName, 1))
		}
	}

	// Stick drop: 1/50 (2%) chance for 1..2 sticks.
	stickDenom := 50 - fortuneLevel*5
	if stickDenom < 10 {
		stickDenom = 10
	}
	if rng.Intn(stickDenom) == 0 {
		drops = append(drops, NewNamedItemStack("minecraft:stick", int32(1+rng.Intn(2))))
	}

	// Apple drop on oak_leaves and dark_oak_leaves: 1/200 (0.5%) chance.
	if info.Name == "minecraft:oak_leaves" || info.Name == "minecraft:dark_oak_leaves" {
		appleDenom := 200 - fortuneLevel*20
		if appleDenom < 40 {
			appleDenom = 40
		}
		if rng.Intn(appleDenom) == 0 {
			drops = append(drops, NewNamedItemStack("minecraft:apple", 1))
		}
	}
	return drops
}

func leafToSaplingItemName(leafName string) string {
	switch leafName {
	case "minecraft:oak_leaves":
		return "minecraft:oak_sapling"
	case "minecraft:spruce_leaves":
		return "minecraft:spruce_sapling"
	case "minecraft:birch_leaves":
		return "minecraft:birch_sapling"
	case "minecraft:jungle_leaves":
		return "minecraft:jungle_sapling"
	case "minecraft:acacia_leaves":
		return "minecraft:acacia_sapling"
	case "minecraft:dark_oak_leaves":
		return "minecraft:dark_oak_sapling"
	case "minecraft:pale_oak_leaves":
		return "minecraft:pale_oak_sapling"
	case "minecraft:cherry_leaves":
		return "minecraft:cherry_sapling"
	case "minecraft:azalea_leaves":
		return "minecraft:azalea"
	case "minecraft:flowering_azalea_leaves":
		return "minecraft:flowering_azalea"
	}
	return ""
}
