// Runtime fluid classification, FlowingFluid tick and drainage simulation,
// downward and slope-guided horizontal spread, water/lava contact reactions,
// wash drops, and sponge water absorption.

package world

import (
	"strconv"
	"strings"
)

// classifyFluidState returns the fluid kind and its block-state level (0 =
// source, 1..7 = flowing, 8..15 = falling). Waterlogged blocks act as stationary
// water sources (level 0).
func classifyFluidState(state uint16) (fluidKind, int, bool) {
	if state == StateWater {
		return fluidWater, 0, true
	}
	if state == StateLava {
		return fluidLava, 0, true
	}
	info, ok := stateByID(state)
	if !ok {
		return fluidNone, 0, false
	}
	switch info.Name {
	case "minecraft:water":
		lvl, err := strconv.Atoi(info.Properties["level"])
		if err != nil {
			lvl = 0
		}
		return fluidWater, lvl, true
	case "minecraft:lava":
		lvl, err := strconv.Atoi(info.Properties["level"])
		if err != nil {
			lvl = 0
		}
		return fluidLava, lvl, true
	case "minecraft:bubble_column", "minecraft:kelp", "minecraft:kelp_plant",
		"minecraft:seagrass", "minecraft:tall_seagrass":
		return fluidWater, 0, true
	}
	if info.Properties["waterlogged"] == "true" {
		return fluidWater, 0, true
	}
	return fluidNone, 0, false
}

func isWaterloggedState(state uint16) bool {
	info, ok := stateByID(state)
	return ok && info.Properties["waterlogged"] == "true"
}

func hasWaterFluid(state uint16) bool {
	kind, _, ok := classifyFluidState(state)
	return ok && kind == fluidWater
}

func isLavaBlock(state uint16) bool {
	kind, _, ok := classifyFluidState(state)
	return ok && kind == fluidLava
}

func fluidStateForLevel(kind fluidKind, level int) uint16 {
	if level < 0 || level > 15 {
		return StateAir
	}
	name := "minecraft:water"
	if kind == fluidLava {
		name = "minecraft:lava"
	}
	id, ok := nameToStateID(name, map[string]string{"level": strconv.Itoa(level)})
	if !ok {
		return StateAir
	}
	return id
}

func fluidSlopeDistance(kind fluidKind) int {
	if kind == fluidLava {
		return 2
	}
	return 4
}

func isStandaloneFluidBlock(state uint16) (fluidKind, int, bool) {
	if state == StateWater {
		return fluidWater, 0, true
	}
	if state == StateLava {
		return fluidLava, 0, true
	}
	info, ok := stateByID(state)
	if !ok {
		return fluidNone, 0, false
	}
	if info.Name == "minecraft:water" {
		lvl, _ := strconv.Atoi(info.Properties["level"])
		return fluidWater, lvl, true
	}
	if info.Name == "minecraft:lava" {
		lvl, _ := strconv.Atoi(info.Properties["level"])
		return fluidLava, lvl, true
	}
	return fluidNone, 0, false
}

// stepFluid executes one runtime fluid tick at (x, y, z), matching Vanilla
// 26.1.2 `FlowingFluid.tick` + `FlowingFluid.spread`: drainage and `getNewLiquid`
// recalculation (with `LavaFluid.getSpreadDelay`), contact reactions, downward
// waterfall (`level=8`) spread, slope-guided horizontal spread, infinite source
// conversion, and `WaterFluid.beforeDestroyingBlock` item drops.
func (c *Cache) stepFluid(x, y, z int, res *BlockUpdateResult) {
	if y < c.minY() || y >= c.maxY() {
		return
	}
	if c.needsBubbleColumnTickAt(x, y, z) {
		c.UpdateBubbleColumnFrom(x, y, z, res)
	}
	state := c.GetBlock(x, y, z)
	if IsLiveCoralAny(state) && !c.HasWaterForCoralAt(x, y, z, state) {
		c.stepCoralUpdate(x, y, z, res)
		return
	}
	kind, level, ok := classifyFluidState(state)
	if !ok {
		return
	}
	_, _, standalone := isStandaloneFluidBlock(state)

	// 1. For non-source standalone fluid blocks (level > 0), recalculate their
	// level from upstream neighbors (FlowingFluid.getNewLiquid).
	if standalone && level > 0 {
		newLevel := c.computeFlowingFluidLevelForState(x, y, z, state, kind)
		spreadDelay := c.fluidSpreadDelay(kind, level, newLevel)
		if newLevel < 0 {
			// Fluid dried up.
			if c.setBlockRecorded(x, y, z, StateAir, res) {
				c.runNeighborSupportPass(x, y, z, res)
				c.scheduleAround(x, y, z)
			}
			return
		}
		if newLevel != level {
			newState := fluidStateForLevel(kind, newLevel)
			if c.setBlockRecorded(x, y, z, newState, res) {
				if c.onFluidPlacedAt(x, y, z, newState, res) {
					return
				}
				c.scheduleNeighborsOnly(x, y, z)
				c.ScheduleBlockUpdate(x, y, z, UpdateFluid, spreadDelay)
			}
			state = newState
			level = newLevel
		}
	}

	// 2. Check contact reactions (water + lava -> obsidian/cobblestone, basalt generator,
	// or adjacent concrete_powder / sponge).
	if kind == fluidWater {
		if c.checkAdjacentWaterAbsorbersOrPowder(x, y, z, res) {
			return
		}
	}
	if c.checkFluidContactReactions(x, y, z, res) {
		return
	}

	// 3. Downward spread into (x, y-1, z) (FlowingFluid.spread).
	if y > c.minY() {
		below := c.GetBlock(x, y-1, z)
		if c.tryFlowDownwardFrom(x, y, z, state, kind, below, res) {
			// In vanilla FlowingFluid.spread, ANY fluid block (including a
			// level=0 source!) that spreads downward on this tick only spreads
			// to the sides on the same tick if surrounded by 3+ horizontal sources.
			if c.countHorizontalFluidSources(x, y, z, kind) < 3 {
				return
			}
		} else if level > 0 && c.isFluidHole(x, y, z, kind, state) {
			return
		}
	}

	// 4. Horizontal spread into (-X, +X, -Z, +Z) (FlowingFluid.spreadToSides).
	drop := c.fluidDropOffFor(kind)
	effectiveAmount := 8 - level
	if level == 0 || level >= 8 {
		effectiveAmount = 8
	}
	remAmount := effectiveAmount - drop
	if level >= 8 {
		remAmount = 7
	}
	if remAmount <= 0 {
		return
	}

	dirs := c.chooseHorizontalSpreadDirs(x, y, z, state, kind)
	for _, off := range dirs {
		nx, nz := x+off[0], z+off[2]
		target := c.GetBlock(nx, y, nz)
		if c.tryInteractOppositeFluidHorizontally(nx, y, nz, kind, target, res) {
			continue
		}
		if kind == fluidWater {
			if concrete, ok := concretePowderToConcrete(target); ok && c.touchesWater(nx, y, nz) {
				if c.setBlockRecorded(nx, y, nz, concrete, res) {
					c.scheduleAround(nx, y, nz)
				}
				continue
			}
			if isBlockNamed(target, "minecraft:sponge") {
				c.tryAbsorbWaterWithSponge(nx, y, nz, res)
				return
			}
		}
		nextLevel := c.computeFlowingFluidLevelForState(nx, y, nz, target, kind)
		if nextLevel < 0 || nextLevel > 7 {
			continue
		}
		if !c.canFluidSpreadHorizontallyInto(nx, y, nz, kind, nextLevel, target) {
			continue
		}
		if !isAirState(target) {
			if _, _, isFluid := isStandaloneFluidBlock(target); !isFluid {
				c.recordFluidWashDrops(nx, y, nz, kind, target, res)
			}
			c.propagateMultiBlockPartnerBreak(nx, y, nz, target, res)
		}
		nextState := fluidStateForLevel(kind, nextLevel)
		if c.setBlockRecorded(nx, y, nz, nextState, res) {
			if isBlockNamed(target, "minecraft:tripwire") || isBlockNamed(target, "minecraft:tripwire_hook") {
				c.recalculateTripwireAround(nx, y, nz, target, nextState, res)
			}
			c.runNeighborSupportPass(nx, y, nz, res)
			if IsRedstoneComponent(target) {
				c.propagateRedstoneAround(nx, y, nz, target, nextState, res)
			}
			if !c.onFluidPlacedAt(nx, y, nz, nextState, res) {
				c.scheduleAround(nx, y, nz)
			}
		}
	}
}

func (c *Cache) checkAdjacentWaterAbsorbersOrPowder(x, y, z int, res *BlockUpdateResult) bool {
	for _, off := range sixNeighborOffsets {
		nx, ny, nz := x+off[0], y+off[1], z+off[2]
		if ny < c.minY() || ny >= c.maxY() {
			continue
		}
		nState := c.GetBlock(nx, ny, nz)
		if off[1] <= 0 {
			if concrete, ok := concretePowderToConcrete(nState); ok && c.touchesWater(nx, ny, nz) {
				if c.setBlockRecorded(nx, ny, nz, concrete, res) {
					c.scheduleAround(nx, ny, nz)
				}
				continue
			}
		}
		if isBlockNamed(nState, "minecraft:sponge") {
			if c.tryAbsorbWaterWithSponge(nx, ny, nz, res) && !hasWaterFluid(c.GetBlock(x, y, z)) {
				return true
			}
		}
	}
	return false
}

// onFluidPlacedAt runs immediate `LiquidBlock.onPlace` / neighbor reactions
// when runtime fluid enters (x, y, z); returns true if the newly placed fluid
// at (x, y, z) was immediately replaced (e.g. converted to basalt/cobblestone/obsidian
// or absorbed by an adjacent dry sponge).
func (c *Cache) onFluidPlacedAt(x, y, z int, placedState uint16, res *BlockUpdateResult) bool {
	if hasWaterFluid(placedState) {
		if c.checkAdjacentWaterAbsorbersOrPowder(x, y, z, res) {
			return true
		}
	}
	if c.checkFluidContactReactions(x, y, z, res) {
		return true
	}
	return c.GetBlock(x, y, z) != placedState
}

func (c *Cache) evaluateFluidOrSpongeBlockDrops(state uint16) []ItemStack {
	if isAirState(state) {
		return nil
	}
	if _, _, isFluid := isStandaloneFluidBlock(state); isFluid || IsBubbleColumnBlock(state) {
		return nil
	}
	if isBlockNamed(state, "minecraft:cobweb") {
		return []ItemStack{NewNamedItemStack("minecraft:string", 1)}
	}
	if isBlockNamed(state, "minecraft:kelp") || isBlockNamed(state, "minecraft:kelp_plant") {
		return []ItemStack{NewNamedItemStack("minecraft:kelp", 1)}
	}
	if isBlockNamed(state, "minecraft:seagrass") || isBlockNamed(state, "minecraft:tall_seagrass") {
		return nil
	}
	fs := c.farmingState()
	fs.mu.Lock()
	seed := fs.rng.Int63()
	fs.mu.Unlock()
	// Use a dedicated local math/rand via EvaluateBlockDrops(rng=nil uses deterministic hash, or pass nil? Wait: EvaluateBlockDrops accepts nil rng or *rand.Rand; let's check!)
	_ = seed
	return EvaluateBlockDrops(state, "", false, 0, nil)
}

func (c *Cache) recordFluidWashDrops(x, y, z int, kind fluidKind, oldState uint16, res *BlockUpdateResult) {
	// In Vanilla 26.1.2, WaterFluid.beforeDestroyingBlock calls Block.dropResources,
	// whereas LavaFluid.beforeDestroyingBlock only plays fizz (levelEvent 1501) with 0 drops.
	if kind != fluidWater || res == nil {
		return
	}
	pos := BlockPos{X: x, Y: y, Z: z}
	for _, st := range c.evaluateFluidOrSpongeBlockDrops(oldState) {
		if !st.IsEmpty() {
			res.Drops = append(res.Drops, BlockPosDrop{Pos: pos, Stack: st})
		}
	}
}

func (c *Cache) countHorizontalFluidSources(x, y, z int, kind fluidKind) int {
	sources := 0
	for _, off := range horizontalOffsets {
		nKind, nLevel, ok := classifyFluidState(c.GetBlock(x+off[0], y, z+off[2]))
		if ok && nKind == kind && nLevel == 0 {
			sources++
		}
	}
	return sources
}

func (c *Cache) computeFlowingFluidLevel(x, y, z int, kind fluidKind) int {
	return c.computeFlowingFluidLevelForState(x, y, z, c.GetBlock(x, y, z), kind)
}

func (c *Cache) computeFlowingFluidLevelForState(x, y, z int, curState uint16, kind fluidKind) int {
	drop := c.fluidDropOffFor(kind)
	maxNeighborAmount := 0
	sourceNeighbors := 0
	for _, off := range horizontalOffsets {
		nx, nz := x+off[0], z+off[2]
		nState := c.GetBlock(nx, y, nz)
		nKind, nLevel, ok := classifyFluidState(nState)
		if !ok || nKind != kind {
			continue
		}
		if !canFluidPassThroughWall(off[0], 0, off[2], curState, nState) {
			continue
		}
		if nLevel == 0 {
			sourceNeighbors++
		}
		amt := 8 - nLevel
		if nLevel == 0 || nLevel >= 8 {
			amt = 8
		}
		if amt > maxNeighborAmount {
			maxNeighborAmount = amt
		}
	}

	// Infinite fluid source rule (FlowingFluid.getNewLiquid + waterSourceConversion / lavaSourceConversion):
	// >= 2 horizontal sources of the same fluid (reachable via canPassThroughWall) over a solid block
	// or another source of the same fluid.
	canConvertToSource := (kind == fluidWater && c.WaterSourceConversion()) ||
		(kind == fluidLava && c.LavaSourceConversion())
	if canConvertToSource && sourceNeighbors >= 2 && y > c.minY() {
		below := c.GetBlock(x, y-1, z)
		if isSolidState(below) {
			return 0
		}
		if bKind, bLevel, ok := classifyFluidState(below); ok && bKind == kind && bLevel == 0 {
			return 0
		}
	}

	// If the cell above holds the same fluid and can pass through the ceiling boundary,
	// this cell becomes falling fluid (level 8, FALLING=true, amount=8).
	if y+1 < c.maxY() {
		aboveState := c.GetBlock(x, y+1, z)
		if upKind, _, ok := classifyFluidState(aboveState); ok && upKind == kind {
			if canFluidPassThroughWall(0, 1, 0, curState, aboveState) {
				return 8
			}
		}
	}

	newAmount := maxNeighborAmount - drop
	if newAmount <= 0 {
		return -1
	}
	return 8 - newAmount
}

func (c *Cache) tryFlowDownwardFrom(fromX, fromY, fromZ int, fromState uint16, kind fluidKind, below uint16, res *BlockUpdateResult) bool {
	x, y, z := fromX, fromY-1, fromZ
	if !canFluidPassThroughWall(0, -1, 0, fromState, below) {
		return false
	}
	if bKind, bLevel, ok := classifyFluidState(below); ok {
		if bKind == kind {
			if bLevel == 0 || bLevel == 8 {
				return false
			}
			if _, _, standalone := isStandaloneFluidBlock(below); standalone {
				falling := fluidStateForLevel(kind, 8)
				if c.setBlockRecorded(x, y, z, falling, res) {
					if !c.onFluidPlacedAt(x, y, z, falling, res) {
						c.scheduleAround(x, y, z)
					}
				}
				return true
			}
			return false
		}
		// Opposite fluid below:
		if kind == fluidLava && bKind == fluidWater {
			// LavaFluid.spreadTo(Direction.DOWN): standalone water / bubble column turns into stone;
			// waterlogged blocks below lava are NOT overwritten with stone.
			if isStandaloneWaterOrBubble(below) {
				if c.setBlockRecorded(x, y, z, StateStone, res) {
					c.scheduleAround(x, y, z)
				}
			}
			return true
		}
		if kind == fluidWater && bKind == fluidLava {
			solid := c.obsidianOrCobblestone(bLevel)
			if c.setBlockRecorded(x, y, z, solid, res) {
				c.scheduleAround(x, y, z)
			}
			return true
		}
	}
	if kind == fluidWater {
		if concrete, ok := concretePowderToConcrete(below); ok {
			if c.setBlockRecorded(x, y, z, concrete, res) {
				c.scheduleAround(x, y, z)
			}
			return false
		}
		if isBlockNamed(below, "minecraft:sponge") {
			c.tryAbsorbWaterWithSponge(x, y, z, res)
			return false
		}
	}
	if !c.canFluidReplace(x, y, z, kind, below) {
		return false
	}
	if !isAirState(below) {
		if _, _, isFluid := isStandaloneFluidBlock(below); !isFluid {
			c.recordFluidWashDrops(x, y, z, kind, below, res)
		}
		c.propagateMultiBlockPartnerBreak(x, y, z, below, res)
	}
	downLevel := c.computeFlowingFluidLevelForState(x, y, z, below, kind)
	if downLevel < 0 {
		downLevel = 8
	}
	nextBelow := fluidStateForLevel(kind, downLevel)
	if c.setBlockRecorded(x, y, z, nextBelow, res) {
		if isBlockNamed(below, "minecraft:tripwire") || isBlockNamed(below, "minecraft:tripwire_hook") {
			c.recalculateTripwireAround(x, y, z, below, nextBelow, res)
		}
		c.runNeighborSupportPass(x, y, z, res)
		if IsRedstoneComponent(below) {
			c.propagateRedstoneAround(x, y, z, below, nextBelow, res)
		}
		if !c.onFluidPlacedAt(x, y, z, nextBelow, res) {
			c.scheduleAround(x, y, z)
		}
	}
	return true
}

func (c *Cache) canFluidReplace(x, y, z int, kind fluidKind, target uint16) bool {
	if isAirState(target) || IsPowderSnowBlock(target) || IsSnowLayerBlock(target) {
		return true
	}
	if tKind, tLevel, ok := isStandaloneFluidBlock(target); ok {
		return tKind == kind && tLevel > 0
	}
	if stateFlags(target)&flagBlocksMotion != 0 {
		return false
	}
	info, ok := stateByID(target)
	if !ok {
		return false
	}
	// In vanilla FlowingFluid.canHoldFluid / canHoldSpecificFluid, any
	// SimpleWaterloggedBlock / LiquidBlockContainer with the `waterlogged`
	// property cannot be washed away or auto-waterlogged by external flowing fluid.
	if info.Properties["waterlogged"] != "" {
		return false
	}
	// DoorBlock, #signs, ladder, sugar_cane, bubble_column, portals, and structure_void
	// explicitly return false in FlowingFluid.canHoldAnyFluid.
	if strings.HasSuffix(info.Name, "_door") || strings.HasSuffix(info.Name, "_sign") ||
		strings.HasSuffix(info.Name, "_banner") {
		return false
	}
	switch info.Name {
	case "minecraft:ladder", "minecraft:sugar_cane", "minecraft:bubble_column",
		"minecraft:nether_portal", "minecraft:end_portal", "minecraft:end_gateway",
		"minecraft:structure_void",
		"minecraft:cactus", "minecraft:kelp", "minecraft:kelp_plant",
		"minecraft:seagrass", "minecraft:tall_seagrass":
		return false
	}
	return true
}

func (c *Cache) canFluidSpreadHorizontallyInto(x, y, z int, kind fluidKind, nextLevel int, target uint16) bool {
	if tKind, tLevel, ok := isStandaloneFluidBlock(target); ok {
		if tKind != kind {
			return false
		}
		if tLevel == 0 || tLevel >= 8 {
			return false
		}
		return nextLevel < tLevel
	}
	if _, _, hasFluid := classifyFluidState(target); hasFluid {
		return false
	}
	return c.canFluidReplace(x, y, z, kind, target)
}

func (c *Cache) isFluidHole(x, y, z int, kind fluidKind, stateAtPos uint16) bool {
	if y <= c.minY() {
		return false
	}
	below := c.GetBlock(x, y-1, z)
	if !canFluidPassThroughWall(0, -1, 0, stateAtPos, below) {
		return false
	}
	if bKind, _, ok := classifyFluidState(below); ok && bKind == kind {
		return true
	}
	return c.canFluidReplace(x, y-1, z, kind, below)
}

func (c *Cache) canPassThroughForSlope(x, y, z, dx, dz int, kind fluidKind, fromState, toState uint16) bool {
	if tKind, tLevel, ok := classifyFluidState(toState); ok && tKind == kind && tLevel == 0 {
		return false
	}
	if !c.canFluidReplace(x+dx, y, z+dz, kind, toState) && !c.isOppositeFluid(kind, toState) {
		return false
	}
	return canFluidPassThroughWall(dx, 0, dz, fromState, toState)
}

func (c *Cache) chooseHorizontalSpreadDirs(x, y, z int, fromState uint16, kind fluidKind) [][3]int {
	maxDist := c.fluidSlopeDistanceFor(kind)
	bestDist := 1000
	var dirs [][3]int
	for _, off := range horizontalOffsets {
		nx, nz := x+off[0], z+off[2]
		target := c.GetBlock(nx, y, nz)
		if !canFluidPassThroughWall(off[0], 0, off[2], fromState, target) {
			if isConcretePowderOrSponge(target) && kind == fluidWater && bestDist == 1000 {
				dirs = append(dirs, off)
			}
			continue
		}
		if !c.canFluidReplace(nx, y, nz, kind, target) && !c.isOppositeFluid(kind, target) && !isConcretePowderOrSponge(target) {
			continue
		}
		dist := 1000
		if c.isFluidHole(nx, y, nz, kind, target) {
			dist = 0
		} else {
			dist = c.slopeDistanceFrom(nx, y, nz, kind, target, 1, maxDist, [2]int{-off[0], -off[2]})
		}
		if dist < bestDist {
			bestDist = dist
			dirs = dirs[:0]
		}
		if dist <= bestDist {
			dirs = append(dirs, off)
		}
	}
	return dirs
}

func (c *Cache) slopeDistanceFrom(x, y, z int, kind fluidKind, curState uint16, step, maxSteps int, exclude [2]int) int {
	best := 1000
	for _, off := range horizontalOffsets {
		if off[0] == exclude[0] && off[2] == exclude[1] {
			continue
		}
		nx, nz := x+off[0], z+off[2]
		target := c.GetBlock(nx, y, nz)
		if !c.canPassThroughForSlope(x, y, z, off[0], off[2], kind, curState, target) {
			continue
		}
		if c.isFluidHole(nx, y, nz, kind, target) {
			return step
		}
		if step < maxSteps {
			d := c.slopeDistanceFrom(nx, y, nz, kind, target, step+1, maxSteps, [2]int{-off[0], -off[2]})
			if d < best {
				best = d
			}
		}
	}
	return best
}

func (c *Cache) isOppositeFluid(kind fluidKind, state uint16) bool {
	tKind, _, ok := classifyFluidState(state)
	return ok && tKind != kind
}

func isConcretePowderOrSponge(state uint16) bool {
	if _, ok := concretePowderToConcrete(state); ok {
		return true
	}
	return isBlockNamed(state, "minecraft:sponge")
}

func (c *Cache) checkFluidContactReactions(x, y, z int, res *BlockUpdateResult) bool {
	state := c.GetBlock(x, y, z)
	kind, level, ok := classifyFluidState(state)
	if !ok {
		return false
	}
	if kind == fluidLava {
		// Lava touching water on any horizontal face or from above turns into
		// obsidian (if source lava) or cobblestone (if flowing lava).
		touchesWater := false
		for _, off := range horizontalOffsets {
			if hasWaterFluid(c.GetBlock(x+off[0], y, z+off[2])) {
				touchesWater = true
				break
			}
		}
		if !touchesWater && y+1 < c.maxY() && hasWaterFluid(c.GetBlock(x, y+1, z)) {
			touchesWater = true
		}
		if touchesWater {
			solid := c.obsidianOrCobblestone(level)
			if c.setBlockRecorded(x, y, z, solid, res) {
				c.scheduleAround(x, y, z)
				return true
			}
		}
		// Basalt generator: lava over soul_soil touching blue_ice horizontally or from above.
		if c.checkBasaltGeneratorReaction(x, y, z, res) {
			return true
		}
	} else if kind == fluidWater {
		// Water touching adjacent lava converts that lava cell.
		for _, off := range horizontalOffsets {
			nx, nz := x+off[0], z+off[2]
			nState := c.GetBlock(nx, y, nz)
			if nKind, nLevel, ok := classifyFluidState(nState); ok && nKind == fluidLava {
				solid := c.obsidianOrCobblestone(nLevel)
				if c.setBlockRecorded(nx, y, nz, solid, res) {
					c.scheduleAround(nx, y, nz)
				}
			}
		}
		if y > c.minY() {
			below := c.GetBlock(x, y-1, z)
			if bKind, bLevel, ok := classifyFluidState(below); ok && bKind == fluidLava {
				solid := c.obsidianOrCobblestone(bLevel)
				if c.setBlockRecorded(x, y-1, z, solid, res) {
					c.scheduleAround(x, y-1, z)
				}
			}
		}
	}
	return false
}

func (c *Cache) tryInteractOppositeFluidHorizontally(nx, y, nz int, kind fluidKind, target uint16, res *BlockUpdateResult) bool {
	tKind, tLevel, ok := classifyFluidState(target)
	if !ok || tKind == kind {
		return false
	}
	if kind == fluidWater && tKind == fluidLava {
		solid := c.obsidianOrCobblestone(tLevel)
		if c.setBlockRecorded(nx, y, nz, solid, res) {
			c.scheduleAround(nx, y, nz)
		}
		return true
	}
	if kind == fluidLava && tKind == fluidWater {
		// Lava spreading horizontally into water is blocked; the lava cell itself
		// is checked by checkFluidContactReactions.
		return true
	}
	return false
}

func (c *Cache) obsidianOrCobblestone(lavaLevel int) uint16 {
	if lavaLevel == 0 {
		if id, ok := nameToStateID("minecraft:obsidian", nil); ok {
			return id
		}
	}
	if id, ok := nameToStateID("minecraft:cobblestone", nil); ok {
		return id
	}
	return StateStone
}

// tryAbsorbWaterWithSponge implements SpongeBlock.tryAbsorbWater: breadth-first
// search up to depth 6 and 64 water cells (including standalone water,
// bubble_column, waterlogged blocks, and kelp/seagrass), converting the sponge
// into wet_sponge if at least one water cell was absorbed.
func (c *Cache) tryAbsorbWaterWithSponge(x, y, z int, res *BlockUpdateResult) bool {
	return c.absorbWaterWithSpongeCount(x, y, z, res) > 0
}

// spongeAllDirections matches Vanilla 26.1.2 `SpongeBlock.ALL_DIRECTIONS`
// (`Direction.values()`: DOWN, UP, NORTH, SOUTH, WEST, EAST).
var spongeAllDirections = [6][3]int{
	{0, -1, 0},
	{0, 1, 0},
	{0, 0, -1},
	{0, 0, 1},
	{-1, 0, 0},
	{1, 0, 0},
}

func (c *Cache) absorbWaterWithSpongeCount(x, y, z int, res *BlockUpdateResult) int {
	wetSponge, ok := nameToStateID("minecraft:wet_sponge", nil)
	if !ok {
		return 0
	}
	type node struct {
		pos   BlockPos
		depth int
	}
	type absorbedCell struct {
		pos      BlockPos
		oldState uint16
		newState uint16
	}
	queue := []node{{pos: BlockPos{X: x, Y: y, Z: z}, depth: 0}}
	visited := map[BlockPos]bool{{X: x, Y: y, Z: z}: true}
	var absorbed []absorbedCell

	for len(queue) > 0 && len(absorbed) < SpongeMaxAbsorbBlocks {
		cur := queue[0]
		queue = queue[1:]
		for _, off := range spongeAllDirections {
			np := BlockPos{X: cur.pos.X + off[0], Y: cur.pos.Y + off[1], Z: cur.pos.Z + off[2]}
			if np.Y < c.minY() || np.Y >= c.maxY() || visited[np] {
				continue
			}
			visited[np] = true
			st := c.GetBlock(np.X, np.Y, np.Z)
			var nextSt uint16
			matched := false
			if kind, _, ok := isStandaloneFluidBlock(st); ok && kind == fluidWater {
				nextSt = StateAir
				matched = true
			} else if IsBubbleColumnBlock(st) || isRemovableAquaticPlant(st) {
				nextSt = StateAir
				matched = true
			} else if isWaterloggedState(st) && !isBlockNamed(st, "minecraft:barrier") {
				if drained, ok := SetWaterlogged(st, false); ok && drained != st {
					nextSt = drained
					matched = true
				}
			}
			if matched {
				absorbed = append(absorbed, absorbedCell{pos: np, oldState: st, newState: nextSt})
				if len(absorbed) >= SpongeMaxAbsorbBlocks {
					break
				}
				if cur.depth+1 < SpongeMaxAbsorbDepth {
					queue = append(queue, node{pos: np, depth: cur.depth + 1})
				}
			}
		}
	}
	if len(absorbed) == 0 {
		return 0
	}
	c.setBlockRecorded(x, y, z, wetSponge, res)
	var changedPositions []BlockPos
	for _, cell := range absorbed {
		if isRemovableAquaticPlant(cell.oldState) && res != nil {
			for _, st := range c.evaluateFluidOrSpongeBlockDrops(cell.oldState) {
				if !st.IsEmpty() {
					res.Drops = append(res.Drops, BlockPosDrop{Pos: cell.pos, Stack: st})
				}
			}
		}
		if c.setBlockRecorded(cell.pos.X, cell.pos.Y, cell.pos.Z, cell.newState, res) {
			changedPositions = append(changedPositions, cell.pos)
			// If a tall_seagrass half was absorbed at the edge of the BFS, clear its partner half to Air (not Water).
			if info, ok := stateByID(cell.oldState); ok && info.Name == "minecraft:tall_seagrass" {
				partnerY := cell.pos.Y + 1
				if info.Properties["half"] == "upper" {
					partnerY = cell.pos.Y - 1
				}
				if partnerY >= c.minY() && partnerY < c.maxY() && isBlockNamed(c.GetBlock(cell.pos.X, partnerY, cell.pos.Z), "minecraft:tall_seagrass") {
					if c.setBlockRecorded(cell.pos.X, partnerY, cell.pos.Z, StateAir, res) {
						changedPositions = append(changedPositions, BlockPos{X: cell.pos.X, Y: partnerY, Z: cell.pos.Z})
					}
				}
			}
		}
	}
	for _, pos := range changedPositions {
		c.runNeighborSupportPass(pos.X, pos.Y, pos.Z, res)
		c.scheduleAround(pos.X, pos.Y, pos.Z)
	}
	return len(absorbed)
}
