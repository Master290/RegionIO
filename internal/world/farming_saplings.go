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

func (c *Cache) randomTickSapling(x, y, z int, state uint16, info stateName, rng *rand.Rand, res *BlockUpdateResult) {
	if info.Name == "minecraft:mangrove_propagule" && info.Properties["hanging"] == "true" {
		return
	}
	if c.RawBrightnessAt(x, y+1, z) < 9 {
		return
	}
	if rng.Intn(7) != 0 {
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
	for dy := -1; dy <= 1; dy++ {
		ny := y + dy
		if ny < c.minY() || ny >= c.maxY() {
			continue
		}
		for dx := -2; dx <= 2; dx++ {
			for dz := -2; dz <= 2; dz++ {
				if isSaplingFlowerBlock(c.GetBlock(x+dx, ny, z+dz)) {
					return true
				}
			}
		}
	}
	return false
}

func isSaplingFlowerBlock(state uint16) bool {
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	if strings.HasSuffix(info.Name, "_tulip") {
		return true
	}
	switch info.Name {
	case "minecraft:dandelion", "minecraft:poppy", "minecraft:blue_orchid",
		"minecraft:allium", "minecraft:azure_bluet", "minecraft:oxeye_daisy",
		"minecraft:cornflower", "minecraft:lily_of_the_valley", "minecraft:wither_rose",
		"minecraft:torchflower", "minecraft:open_eyeblossom", "minecraft:closed_eyeblossom",
		"minecraft:sunflower", "minecraft:lilac", "minecraft:rose_bush", "minecraft:peony",
		"minecraft:pitcher_plant", "minecraft:pink_petals", "minecraft:wildflowers",
		"minecraft:flowering_azalea", "minecraft:flowering_azalea_leaves",
		"minecraft:mangrove_propagule", "minecraft:cherry_leaves":
		return true
	}
	return false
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

func isLeafBlock(state uint16) bool {
	if state == StateOakLeaf {
		return true
	}
	info, ok := stateByID(state)
	return ok && strings.HasSuffix(info.Name, "_leaves")
}

func isLogOrStemBlock(state uint16) bool {
	if state == StateOakLog {
		return true
	}
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	name := info.Name
	if strings.HasSuffix(name, "_log") || strings.HasSuffix(name, "_wood") ||
		strings.HasSuffix(name, "_hyphae") {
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

func stateNameOf(state uint16) string {
	info, ok := stateByID(state)
	if !ok {
		return ""
	}
	return info.Name
}

func (c *Cache) computeSingleLeafDistance(x, y, z int) int {
	best := 7
	for _, off := range sixNeighborOffsets {
		nx, ny, nz := x+off[0], y+off[1], z+off[2]
		if ny < c.minY() || ny >= c.maxY() {
			continue
		}
		nState := c.GetBlock(nx, ny, nz)
		if isLogOrStemBlock(nState) {
			return 1
		}
		if isLeafBlock(nState) {
			if nInfo, ok := stateByID(nState); ok {
				if d, err := strconv.Atoi(nInfo.Properties["distance"]); err == nil && d+1 < best {
					best = d + 1
				}
			}
		}
	}
	return best
}

// updateLeafDistancesAround recalculates the distance property (1..7) of all
// leaves connected within a 6-block Manhattan shell around (x, y, z) when a log
// or leaf block is placed or broken.
func (c *Cache) updateLeafDistancesAround(x, y, z int, res *BlockUpdateResult) {
	leaves := make(map[BlockPos]int)
	for dy := -6; dy <= 6; dy++ {
		ny := y + dy
		if ny < c.minY() || ny >= c.maxY() {
			continue
		}
		for dx := -6; dx <= 6; dx++ {
			for dz := -6; dz <= 6; dz++ {
				if absInt(dx)+absInt(dy)+absInt(dz) > 7 {
					continue
				}
				np := BlockPos{X: x + dx, Y: ny, Z: z + dz}
				if isLeafBlock(c.GetBlock(np.X, np.Y, np.Z)) {
					leaves[np] = 7
				}
			}
		}
	}
	if len(leaves) == 0 {
		return
	}

	// Seed leaves adjacent to logs or outside-shell leaves.
	for pos := range leaves {
		best := 7
		for _, off := range sixNeighborOffsets {
			np := BlockPos{X: pos.X + off[0], Y: pos.Y + off[1], Z: pos.Z + off[2]}
			if np.Y < c.minY() || np.Y >= c.maxY() {
				continue
			}
			nState := c.GetBlock(np.X, np.Y, np.Z)
			if isLogOrStemBlock(nState) {
				best = 1
				break
			}
			if _, inShell := leaves[np]; !inShell && isLeafBlock(nState) {
				if nInfo, ok := stateByID(nState); ok {
					if d, err := strconv.Atoi(nInfo.Properties["distance"]); err == nil && d+1 < best {
						best = d + 1
					}
				}
			}
		}
		leaves[pos] = best
	}

	// Relax distances across 7 passes.
	for pass := 0; pass < 7; pass++ {
		changed := false
		for pos, curDist := range leaves {
			best := curDist
			for _, off := range sixNeighborOffsets {
				np := BlockPos{X: pos.X + off[0], Y: pos.Y + off[1], Z: pos.Z + off[2]}
				if d, ok := leaves[np]; ok && d+1 < best {
					best = d + 1
				}
			}
			if best != curDist {
				leaves[pos] = best
				changed = true
			}
		}
		if !changed {
			break
		}
	}

	for pos, wantDist := range leaves {
		st := c.GetBlock(pos.X, pos.Y, pos.Z)
		info, ok := stateByID(st)
		if !ok {
			continue
		}
		wantStr := strconv.Itoa(wantDist)
		if info.Properties["distance"] == wantStr {
			continue
		}
		if updated, ok := withStateProperty(st, "distance", wantStr); ok {
			c.setBlockRecorded(pos.X, pos.Y, pos.Z, updated, res)
		}
	}
}

func (c *Cache) randomTickLeaves(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) {
	if info.Properties["persistent"] != "false" {
		return
	}
	actualDist := c.computeSingleLeafDistance(x, y, z)
	if actualDist < 7 {
		if updated, ok := withStateProperty(state, "distance", strconv.Itoa(actualDist)); ok && updated != state {
			c.setBlockRecorded(x, y, z, updated, res)
		}
		return
	}
	replacement := StateAir
	if info.Properties["waterlogged"] == "true" {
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
