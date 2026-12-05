// Runtime fluid classification, FlowingFluid tick and drainage simulation,
// downward and slope-guided horizontal spread, water/lava contact reactions,
// wash drops, and sponge water absorption.

package world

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
	ensureBlockUpdateTables()
	if int(state) >= totalBlockStates {
		return fluidNone, 0, false
	}
	fi := buStateTable[state].fluidInfo
	fk := fluidKind(fi & buFluidKindMask)
	if fk == fluidNone {
		return fluidNone, 0, false
	}
	return fk, int((fi >> buFluidLevelShift) & buFluidLevelMask), true
}

func isWaterloggedState(state uint16) bool {
	ensureBlockUpdateTables()
	return int(state) < totalBlockStates && buStateTable[state].fluidInfo&buFluidWaterlog != 0
}

func hasWaterFluid(state uint16) bool {
	if state == StateWater {
		return true
	}
	ensureBlockUpdateTables()
	return int(state) < totalBlockStates && fluidKind(buStateTable[state].fluidInfo&buFluidKindMask) == fluidWater
}

func isLavaBlock(state uint16) bool {
	if state == StateLava {
		return true
	}
	ensureBlockUpdateTables()
	return int(state) < totalBlockStates && fluidKind(buStateTable[state].fluidInfo&buFluidKindMask) == fluidLava
}

func fluidStateForLevel(kind fluidKind, level int) uint16 {
	if level < 0 || level > 15 {
		return StateAir
	}
	ensureBlockUpdateTables()
	if kind == fluidLava {
		return lavaLevelStates[level]
	}
	return waterLevelStates[level]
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
	ensureBlockUpdateTables()
	if int(state) >= totalBlockStates {
		return fluidNone, 0, false
	}
	fi := buStateTable[state].fluidInfo
	if fi&buFluidStandalone == 0 {
		return fluidNone, 0, false
	}
	return fluidKind(fi & buFluidKindMask), int((fi >> buFluidLevelShift) & buFluidLevelMask), true
}

// stepFluid executes one runtime fluid tick at (x, y, z), matching Vanilla
// 26.1.2 `FlowingFluid.tick` + `FlowingFluid.spread`: drainage and `getNewLiquid`
// recalculation (with `LavaFluid.getSpreadDelay`), contact reactions, downward
// waterfall (`level=8`) spread, slope-guided horizontal spread, infinite source
// conversion, and `WaterFluid.beforeDestroyingBlock` item drops.
func (c *Cache) stepFluid(x, y, z int, res *BlockUpdateResult) {
	ensureBlockUpdateTables()
	minY, maxY := c.yBounds()
	if y < minY || y >= maxY {
		return
	}
	state := c.GetBlock(x, y, z)
	if int(state) >= totalBlockStates {
		return
	}
	meta := buStateTable[state]
	if (state == StateWater || meta.flags&buFlagBubbleColumn != 0) && c.needsBubbleColumnTickAt(x, y, z) {
		c.UpdateBubbleColumnFrom(x, y, z, res)
		state = c.GetBlock(x, y, z)
		if int(state) >= totalBlockStates {
			return
		}
		meta = buStateTable[state]
	}
	if meta.flags&buFlagLiveCoral != 0 && !c.HasWaterForCoralAt(x, y, z, state) {
		c.stepCoralUpdate(x, y, z, res)
		return
	}
	fi := meta.fluidInfo
	kind := fluidKind(fi & buFluidKindMask)
	if kind == fluidNone {
		return
	}
	level := int((fi >> buFluidLevelShift) & buFluidLevelMask)
	standalone := fi&buFluidStandalone != 0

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
	if y > minY {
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

	dirs, dirCount := c.chooseHorizontalSpreadDirs(x, y, z, state, kind)
	for i := 0; i < dirCount; i++ {
		off := dirs[i]
		nx, nz := x+off[0], z+off[2]
		if (nx>>4 != x>>4 || nz>>4 != z>>4) && !c.IsChunkLoaded(int32(nx>>4), int32(nz>>4)) {
			continue
		}
		target := c.GetBlock(nx, y, nz)
		if c.tryInteractOppositeFluidHorizontally(nx, y, nz, kind, target, res) {
			continue
		}
		var tFlags uint64
		if int(target) < totalBlockStates {
			tFlags = buStateTable[target].flags
		}
		if kind == fluidWater {
			if tFlags&buFlagConcretePowder != 0 {
				if concrete := buStateTable[target].toggleState; concrete != 0 && c.touchesWater(nx, y, nz) {
					if c.setBlockRecorded(nx, y, nz, concrete, res) {
						c.scheduleAround(nx, y, nz)
					}
					continue
				}
			}
			if tFlags&buFlagSponge != 0 {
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
		if tFlags&buFlagAir == 0 {
			if int(target) >= totalBlockStates || buStateTable[target].fluidInfo&buFluidStandalone == 0 {
				c.recordFluidWashDrops(nx, y, nz, kind, target, res)
			}
			if tFlags&buFlagHasPartnerBreak != 0 {
				c.propagateMultiBlockPartnerBreak(nx, y, nz, target, res)
			}
		}
		nextState := fluidStateForLevel(kind, nextLevel)
		if c.setBlockRecorded(nx, y, nz, nextState, res) {
			if tFlags&buFlagTripwireOrHook != 0 {
				c.recalculateTripwireAround(nx, y, nz, target, nextState, res)
			}
			c.runNeighborSupportPass(nx, y, nz, res)
			if tFlags&buFlagRedstoneComponent != 0 {
				c.propagateRedstoneAround(nx, y, nz, target, nextState, res)
			}
			if !c.onFluidPlacedAt(nx, y, nz, nextState, res) {
				c.scheduleAround(nx, y, nz)
			}
		}
	}
}

func (c *Cache) checkAdjacentWaterAbsorbersOrPowder(x, y, z int, res *BlockUpdateResult) bool {
	r := c.newLocalBlockReader()
	var hitMask uint8
	var hitStates [6]uint16
	for i, off := range sixNeighborOffsets {
		ny := y + off[1]
		if ny < r.minY || ny >= r.maxY {
			continue
		}
		nState := r.get(x+off[0], ny, z+off[2])
		if int(nState) >= totalBlockStates {
			continue
		}
		f := buStateTable[nState].flags
		if (off[1] <= 0 && f&buFlagConcretePowder != 0) || f&buFlagSponge != 0 {
			hitMask |= 1 << uint(i)
			hitStates[i] = nState
		}
	}
	r.release()
	if hitMask == 0 {
		return false
	}
	for i, off := range sixNeighborOffsets {
		if hitMask&(1<<uint(i)) == 0 {
			continue
		}
		nx, ny, nz := x+off[0], y+off[1], z+off[2]
		nState := hitStates[i]
		f := buStateTable[nState].flags
		if off[1] <= 0 && f&buFlagConcretePowder != 0 {
			if concrete := buStateTable[nState].toggleState; concrete != 0 && c.touchesWater(nx, ny, nz) {
				if c.setBlockRecorded(nx, ny, nz, concrete, res) {
					c.scheduleAround(nx, ny, nz)
				}
				continue
			}
		}
		if f&buFlagSponge != 0 {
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
	ensureBlockUpdateTables()
	r := c.newLocalBlockReader()
	sources := 0
	for _, off := range horizontalOffsets {
		st := r.get(x+off[0], y, z+off[2])
		if int(st) < totalBlockStates {
			fi := buStateTable[st].fluidInfo
			if fluidKind(fi&buFluidKindMask) == kind && (fi>>buFluidLevelShift)&buFluidLevelMask == 0 {
				sources++
			}
		}
	}
	r.release()
	return sources
}

func (c *Cache) computeFlowingFluidLevel(x, y, z int, kind fluidKind) int {
	return c.computeFlowingFluidLevelForState(x, y, z, c.GetBlock(x, y, z), kind)
}

func (c *Cache) computeFlowingFluidLevelForState(x, y, z int, curState uint16, kind fluidKind) int {
	ensureBlockUpdateTables()
	drop := c.fluidDropOffFor(kind)
	maxNeighborAmount := 0
	sourceNeighbors := 0
	r := c.newLocalBlockReader()
	for _, off := range horizontalOffsets {
		nx, nz := x+off[0], z+off[2]
		nState := r.get(nx, y, nz)
		if int(nState) >= totalBlockStates {
			continue
		}
		fi := buStateTable[nState].fluidInfo
		if fluidKind(fi&buFluidKindMask) != kind {
			continue
		}
		if !canFluidPassThroughWall(off[0], 0, off[2], curState, nState) {
			continue
		}
		nLevel := int((fi >> buFluidLevelShift) & buFluidLevelMask)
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
	if sourceNeighbors >= 2 && y > r.minY {
		canConvertToSource := (kind == fluidWater && c.WaterSourceConversion()) ||
			(kind == fluidLava && c.LavaSourceConversion())
		if canConvertToSource {
			below := r.get(x, y-1, z)
			if isSolidState(below) {
				r.release()
				return 0
			}
			if int(below) < totalBlockStates {
				bfi := buStateTable[below].fluidInfo
				if fluidKind(bfi&buFluidKindMask) == kind && (bfi>>buFluidLevelShift)&buFluidLevelMask == 0 {
					r.release()
					return 0
				}
			}
		}
	}

	// If the cell above holds the same fluid and can pass through the ceiling boundary,
	// this cell becomes falling fluid (level 8, FALLING=true, amount=8).
	if y+1 < r.maxY {
		aboveState := r.get(x, y+1, z)
		if int(aboveState) < totalBlockStates && fluidKind(buStateTable[aboveState].fluidInfo&buFluidKindMask) == kind {
			if canFluidPassThroughWall(0, 1, 0, curState, aboveState) {
				r.release()
				return 8
			}
		}
	}
	r.release()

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
	ensureBlockUpdateTables()
	return canFluidReplaceFast(kind, target)
}

func canFluidReplaceFast(kind fluidKind, target uint16) bool {
	if int(target) >= totalBlockStates {
		return false
	}
	m := buStateTable[target]
	if m.fluidInfo&buFluidStandalone != 0 {
		tKind := fluidKind(m.fluidInfo & buFluidKindMask)
		tLevel := int((m.fluidInfo >> buFluidLevelShift) & buFluidLevelMask)
		return tKind == kind && tLevel > 0
	}
	return m.flags&buFlagCanFluidReplaceNonFluid != 0
}

func (c *Cache) canFluidSpreadHorizontallyInto(x, y, z int, kind fluidKind, nextLevel int, target uint16) bool {
	ensureBlockUpdateTables()
	if int(target) >= totalBlockStates {
		return false
	}
	m := buStateTable[target]
	if m.fluidInfo&buFluidStandalone != 0 {
		tKind := fluidKind(m.fluidInfo & buFluidKindMask)
		if tKind != kind {
			return false
		}
		tLevel := int((m.fluidInfo >> buFluidLevelShift) & buFluidLevelMask)
		if tLevel == 0 || tLevel >= 8 {
			return false
		}
		return nextLevel < tLevel
	}
	if fluidKind(m.fluidInfo&buFluidKindMask) != fluidNone {
		return false
	}
	return m.flags&buFlagCanFluidReplaceNonFluid != 0
}

func (c *Cache) isFluidHole(x, y, z int, kind fluidKind, stateAtPos uint16) bool {
	ensureBlockUpdateTables()
	if y <= c.minY() {
		return false
	}
	below := c.GetBlock(x, y-1, z)
	return isFluidHoleWithBelow(kind, stateAtPos, below)
}

func isFluidHoleWithBelow(kind fluidKind, stateAtPos, below uint16) bool {
	if !canFluidPassThroughWall(0, -1, 0, stateAtPos, below) {
		return false
	}
	if int(below) < totalBlockStates && fluidKind(buStateTable[below].fluidInfo&buFluidKindMask) == kind {
		return true
	}
	return canFluidReplaceFast(kind, below)
}

func isOppositeFluidFast(kind fluidKind, state uint16) bool {
	if int(state) >= totalBlockStates {
		return false
	}
	fk := fluidKind(buStateTable[state].fluidInfo & buFluidKindMask)
	return fk != fluidNone && fk != kind
}

func canPassThroughForSlopeFast(dx, dz int, kind fluidKind, fromState, toState uint16) bool {
	if int(toState) < totalBlockStates {
		fi := buStateTable[toState].fluidInfo
		if fluidKind(fi&buFluidKindMask) == kind && (fi>>buFluidLevelShift)&buFluidLevelMask == 0 {
			return false
		}
	}
	if !canFluidReplaceFast(kind, toState) && !isOppositeFluidFast(kind, toState) {
		return false
	}
	return canFluidPassThroughWall(dx, 0, dz, fromState, toState)
}

// slopeSearchCache holds stack-allocated per-cell state and hole memoization
// for a fluid slope search up to radius 5 (maxDist <= 4 -> max offset 5).
type slopeSearchCache struct {
	r          *localBlockReader
	originX    int
	originY    int
	originZ    int
	kind       fluidKind
	stateValid [121]uint8
	states     [121]uint16
	holeStatus [121]uint8 // 0=unknown, 1=false, 2=true
}

func (sc *slopeSearchCache) getState(x, z int) uint16 {
	dx := x - sc.originX + 5
	dz := z - sc.originZ + 5
	if uint(dx) < 11 && uint(dz) < 11 {
		idx := dx*11 + dz
		if sc.stateValid[idx] != 0 {
			return sc.states[idx]
		}
		st := sc.r.get(x, sc.originY, z)
		sc.states[idx] = st
		sc.stateValid[idx] = 1
		return st
	}
	return sc.r.get(x, sc.originY, z)
}

func (sc *slopeSearchCache) isHole(x, z int, stateAtPos uint16) bool {
	if sc.originY <= sc.r.minY {
		return false
	}
	dx := x - sc.originX + 5
	dz := z - sc.originZ + 5
	if uint(dx) < 11 && uint(dz) < 11 {
		idx := dx*11 + dz
		if hs := sc.holeStatus[idx]; hs != 0 {
			return hs == 2
		}
		below := sc.r.get(x, sc.originY-1, z)
		res := isFluidHoleWithBelow(sc.kind, stateAtPos, below)
		if res {
			sc.holeStatus[idx] = 2
		} else {
			sc.holeStatus[idx] = 1
		}
		return res
	}
	below := sc.r.get(x, sc.originY-1, z)
	return isFluidHoleWithBelow(sc.kind, stateAtPos, below)
}

func (sc *slopeSearchCache) slopeDistanceFrom(x, z int, curState uint16, step, maxSteps int, excludeX, excludeZ int) int {
	best := 1000
	limit := maxSteps
	for _, off := range horizontalOffsets {
		if off[0] == excludeX && off[2] == excludeZ {
			continue
		}
		nx, nz := x+off[0], z+off[2]
		target := sc.getState(nx, nz)
		if !canPassThroughForSlopeFast(off[0], off[2], sc.kind, curState, target) {
			continue
		}
		if sc.isHole(nx, nz, target) {
			return step
		}
		if step < limit {
			d := sc.slopeDistanceFrom(nx, nz, target, step+1, limit, -off[0], -off[2])
			if d < best {
				best = d
				if best-1 < limit {
					limit = best - 1
				}
			}
		}
	}
	return best
}

func (c *Cache) chooseHorizontalSpreadDirs(x, y, z int, fromState uint16, kind fluidKind) ([4][3]int, int) {
	ensureBlockUpdateTables()
	maxDist := c.fluidSlopeDistanceFor(kind)
	bestDist := 1000
	var dirs [4][3]int
	dirCount := 0

	r := c.newLocalBlockReader()
	sc := slopeSearchCache{
		r:       &r,
		originX: x,
		originY: y,
		originZ: z,
		kind:    kind,
	}

	for _, off := range horizontalOffsets {
		nx, nz := x+off[0], z+off[2]
		target := sc.getState(nx, nz)
		if !canFluidPassThroughWall(off[0], 0, off[2], fromState, target) {
			if isConcretePowderOrSponge(target) && kind == fluidWater && bestDist == 1000 {
				dirs[dirCount] = off
				dirCount++
			}
			continue
		}
		if !canFluidReplaceFast(kind, target) && !isOppositeFluidFast(kind, target) && !isConcretePowderOrSponge(target) {
			continue
		}
		dist := 1000
		if sc.isHole(nx, nz, target) {
			dist = 0
		} else if bestDist > 0 {
			limit := maxDist
			if bestDist < limit {
				limit = bestDist
			}
			dist = sc.slopeDistanceFrom(nx, nz, target, 1, limit, -off[0], -off[2])
		}
		if dist < bestDist {
			bestDist = dist
			dirCount = 0
		}
		if dist <= bestDist {
			dirs[dirCount] = off
			dirCount++
		}
	}
	r.release()
	return dirs, dirCount
}

func (c *Cache) isOppositeFluid(kind fluidKind, state uint16) bool {
	ensureBlockUpdateTables()
	return isOppositeFluidFast(kind, state)
}

func isConcretePowderOrSponge(state uint16) bool {
	ensureBlockUpdateTables()
	return int(state) < totalBlockStates && buStateTable[state].flags&(buFlagConcretePowder|buFlagSponge) != 0
}

func (c *Cache) checkFluidContactReactions(x, y, z int, res *BlockUpdateResult) bool {
	ensureBlockUpdateTables()
	r := c.newLocalBlockReader()
	state := r.get(x, y, z)
	if int(state) >= totalBlockStates {
		r.release()
		return false
	}
	fi := buStateTable[state].fluidInfo
	kind := fluidKind(fi & buFluidKindMask)
	if kind == fluidNone {
		r.release()
		return false
	}
	level := int((fi >> buFluidLevelShift) & buFluidLevelMask)

	if kind == fluidLava {
		// Lava touching water on any horizontal face or from above turns into
		// obsidian (if source lava) or cobblestone (if flowing lava).
		touchesWater := false
		for _, off := range horizontalOffsets {
			st := r.get(x+off[0], y, z+off[2])
			if int(st) < totalBlockStates && fluidKind(buStateTable[st].fluidInfo&buFluidKindMask) == fluidWater {
				touchesWater = true
				break
			}
		}
		if !touchesWater && y+1 < r.maxY {
			st := r.get(x, y+1, z)
			if int(st) < totalBlockStates && fluidKind(buStateTable[st].fluidInfo&buFluidKindMask) == fluidWater {
				touchesWater = true
			}
		}
		r.release()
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
		var lavaHits [5]struct {
			x, y, z int
			level   int
		}
		hitCount := 0
		for _, off := range horizontalOffsets {
			nx, nz := x+off[0], z+off[2]
			nState := r.get(nx, y, nz)
			if int(nState) < totalBlockStates {
				nfi := buStateTable[nState].fluidInfo
				if fluidKind(nfi&buFluidKindMask) == fluidLava {
					lavaHits[hitCount] = struct {
						x, y, z int
						level   int
					}{nx, y, nz, int((nfi >> buFluidLevelShift) & buFluidLevelMask)}
					hitCount++
				}
			}
		}
		if y > r.minY {
			below := r.get(x, y-1, z)
			if int(below) < totalBlockStates {
				bfi := buStateTable[below].fluidInfo
				if fluidKind(bfi&buFluidKindMask) == fluidLava {
					lavaHits[hitCount] = struct {
						x, y, z int
						level   int
					}{x, y - 1, z, int((bfi >> buFluidLevelShift) & buFluidLevelMask)}
					hitCount++
				}
			}
		}
		r.release()
		for i := 0; i < hitCount; i++ {
			h := lavaHits[i]
			solid := c.obsidianOrCobblestone(h.level)
			if c.setBlockRecorded(h.x, h.y, h.z, solid, res) {
				c.scheduleAround(h.x, h.y, h.z)
			}
		}
	} else {
		r.release()
	}
	return false
}

func (c *Cache) tryInteractOppositeFluidHorizontally(nx, y, nz int, kind fluidKind, target uint16, res *BlockUpdateResult) bool {
	if int(target) >= totalBlockStates {
		return false
	}
	fi := buStateTable[target].fluidInfo
	tKind := fluidKind(fi & buFluidKindMask)
	if tKind == fluidNone || tKind == kind {
		return false
	}
	if kind == fluidWater && tKind == fluidLava {
		tLevel := int((fi >> buFluidLevelShift) & buFluidLevelMask)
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
	ensureBlockUpdateTables()
	if lavaLevel == 0 && stateObsidian != 0 {
		return stateObsidian
	}
	if stateCobblestone != 0 {
		return stateCobblestone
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
	ensureBlockUpdateTables()
	wetSponge := stateWetSponge
	if wetSponge == 0 {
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
