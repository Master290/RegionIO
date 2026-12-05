// Block edit entry points (ApplyBlockWithUpdates, BreakBlockWithUpdates,
// UpdateNeighbors), recorded state transitions, placement reactions, immediate
// post-placement propagation, neighbor tick scheduling, and falling-block tick
// dispatch and anvil helpers.

package world

import (
	"strings"
)

const (
	reactObserver uint8 = 1 << iota
	reactNoteBlock
	reactTNT
	reactCopperBulb
	reactBell
	reactFenceGate
)

// scanReactiveNeighbors performs a single chunk-cached scan over the 25 cells
// within Manhattan distance 2 of (x, y, z) and returns a bitmask indicating
// which reactive neighbor block classes are present.
func (c *Cache) scanReactiveNeighbors(x, y, z int) uint8 {
	r := c.newLocalBlockReader()
	var found uint8
	for dx := -2; dx <= 2; dx++ {
		adx := dx
		if adx < 0 {
			adx = -adx
		}
		remX := 2 - adx
		nx := x + dx
		for dz := -remX; dz <= remX; dz++ {
			adz := dz
			if adz < 0 {
				adz = -adz
			}
			remZ := remX - adz
			nz := z + dz
			for dy := -remZ; dy <= remZ; dy++ {
				ny := y + dy
				if ny < r.minY || ny >= r.maxY {
					continue
				}
				st := r.get(nx, ny, nz)
				if int(st) >= totalBlockStates {
					continue
				}
				f := buStateTable[st].flags
				if f&buFlagReactiveNeighborMask == 0 {
					continue
				}
				ady := dy
				if ady < 0 {
					ady = -ady
				}
				dist := adx + ady + adz
				if dist == 1 && f&buFlagObserver != 0 {
					found |= reactObserver
				}
				if dx == 0 && dz == 0 && ady == 1 && f&buFlagNoteBlock != 0 {
					found |= reactNoteBlock
				}
				if f&buFlagTNT != 0 {
					found |= reactTNT
				}
				if f&buFlagCopperBulb != 0 {
					found |= reactCopperBulb
				}
				if f&buFlagBell != 0 {
					found |= reactBell
				}
				if f&buFlagFenceGate != 0 {
					found |= reactFenceGate
				}
			}
		}
	}
	r.release()
	return found
}

// scanImmediateObserverAndNoteBlock scans only the 6 direct neighbors of (x, y, z).
func (c *Cache) scanImmediateObserverAndNoteBlock(x, y, z int) uint8 {
	r := c.newLocalBlockReader()
	var found uint8
	for _, off := range sixNeighborOffsets {
		ny := y + off[1]
		if ny < r.minY || ny >= r.maxY {
			continue
		}
		st := r.get(x+off[0], ny, z+off[2])
		if int(st) >= totalBlockStates {
			continue
		}
		f := buStateTable[st].flags
		if f&buFlagObserver != 0 {
			found |= reactObserver
		}
		if off[0] == 0 && off[2] == 0 && f&buFlagNoteBlock != 0 {
			found |= reactNoteBlock
		}
	}
	r.release()
	return found
}

// ApplyBlockWithUpdates sets the block at (x, y, z) to state, incrementally
// updates lighting, runs immediate neighbor support/survival cascades and
// contact reactions (concrete powder solidification, sponge absorption,
// fluid mixing), and schedules delayed gravity and fluid ticks.
func (c *Cache) ApplyBlockWithUpdates(x, y, z int, state uint16) (bool, BlockUpdateResult) {
	ensureBlockUpdateTables()
	var res BlockUpdateResult
	minY, maxY := c.yBounds()
	if y < minY || y >= maxY {
		return false, res
	}
	oldState := c.GetBlock(x, y, z)
	targetState := c.resolvePlacementReaction(x, y, z, state)
	c.ensureLightNeighborhoodLoadedAt(x, z, oldState, targetState)
	ok, lightChanged := c.SetBlockWithLight(x, y, z, targetState)
	if !ok {
		return false, res
	}
	if oldState != targetState {
		res.appendChange(BlockPos{X: x, Y: y, Z: z}, oldState, targetState, lightChanged)
		near := c.scanImmediateObserverAndNoteBlock(x, y, z)
		if near&reactObserver != 0 {
			c.notifyObserversOfChangeAt(x, y, z, oldState, targetState)
		}
		var oldFlags, targetFlags uint64
		if int(oldState) < totalBlockStates {
			oldFlags = buStateTable[oldState].flags
		}
		if int(targetState) < totalBlockStates {
			targetFlags = buStateTable[targetState].flags
		}
		if oldFlags&buFlagNeedsOldStateCleanup != 0 && !isSameBlockType(oldState, targetState) {
			if oldFlags&buFlagObserver != 0 {
				c.clearObserverStateAt(BlockPos{X: x, Y: y, Z: z})
				c.CancelScheduledBlockUpdate(x, y, z, UpdateRedstone)
			} else if oldFlags&buFlagPistonBase != 0 {
				c.ClearPistonRuntimeAt(x, y, z)
				c.CancelScheduledBlockUpdate(x, y, z, UpdateRedstone)
			} else if oldFlags&buFlagRedstoneTorch != 0 {
				c.ResetRedstoneTorchBurnoutAt(x, y, z)
				c.CancelScheduledBlockUpdate(x, y, z, UpdateRedstone)
			} else if IsCommandBlock(oldState) && !IsCommandBlock(targetState) {
				c.RemoveCommandBlockEntityAt(x, y, z)
				c.CancelScheduledBlockUpdate(x, y, z, UpdateRedstone)
			} else if IsStructureBlock(oldState) && !IsStructureBlock(targetState) {
				c.RemoveStructureBlockDataAt(x, y, z)
			} else if IsJigsawBlock(oldState) && !IsJigsawBlock(targetState) {
				c.RemoveJigsawBlockEntityAt(x, y, z)
			} else if IsBrushableBlock(oldState) && !IsBrushableBlock(targetState) {
				c.ClearBrushableRuntimeAt(x, y, z, true)
			}
		}
		if near&reactNoteBlock != 0 && (targetFlags&buFlagNoteBlock == 0 || oldFlags&buFlagNoteBlock == 0) {
			c.syncVerticalNoteBlocksAt(x, y, z, &res)
		}
	}
	c.applyImmediatePostPlacement(x, y, z, oldState, targetState, &res)
	return true, res
}

// BreakBlockWithUpdates breaks the block at (x, y, z), replacing waterlogged
// blocks with source water and ordinary blocks with air, then propagates all
// neighbor support cascades and schedules gravity and fluid updates.
func (c *Cache) BreakBlockWithUpdates(x, y, z int) (bool, BlockUpdateResult) {
	if !c.inYBounds(y) {
		return false, BlockUpdateResult{}
	}
	oldState := c.GetBlock(x, y, z)
	if isAirState(oldState) {
		return true, BlockUpdateResult{}
	}
	replacement := StateAir
	if isWaterloggedState(oldState) {
		replacement = StateWater
	}
	return c.ApplyBlockWithUpdates(x, y, z, replacement)
}

// UpdateNeighbors triggers neighbor support checks, contact reactions, and
// gravity/fluid tick scheduling around (x, y, z) without changing the block at
// (x, y, z) itself.
func (c *Cache) UpdateNeighbors(x, y, z int) BlockUpdateResult {
	var res BlockUpdateResult
	if !c.inYBounds(y) {
		return res
	}
	state := c.GetBlock(x, y, z)
	c.applyImmediatePostPlacement(x, y, z, state, state, &res)
	return res
}

func (c *Cache) setBlockRecorded(x, y, z int, newState uint16, res *BlockUpdateResult) bool {
	ensureBlockUpdateTables()
	minY, maxY := c.yBounds()
	if y < minY || y >= maxY {
		return false
	}
	oldState := c.GetBlock(x, y, z)
	if oldState == newState {
		return false
	}
	c.ensureLightNeighborhoodLoadedAt(x, z, oldState, newState)
	ok, light := c.SetBlockWithLight(x, y, z, newState)
	if !ok {
		return false
	}
	res.appendChange(BlockPos{X: x, Y: y, Z: z}, oldState, newState, light)
	found := c.scanReactiveNeighbors(x, y, z)
	if found&reactObserver != 0 {
		c.notifyObserversOfChangeAt(x, y, z, oldState, newState)
	}
	var oldFlags, newFlags uint64
	if int(oldState) < totalBlockStates {
		oldFlags = buStateTable[oldState].flags
	}
	if int(newState) < totalBlockStates {
		newFlags = buStateTable[newState].flags
	}
	if (oldFlags&buFlagNeedsOldStateCleanup != 0 || newFlags&buFlagNetherPortal != 0) && !isSameBlockType(oldState, newState) {
		if oldFlags&buFlagObserver != 0 {
			c.clearObserverStateAt(BlockPos{X: x, Y: y, Z: z})
			c.CancelScheduledBlockUpdate(x, y, z, UpdateRedstone)
		} else if oldFlags&buFlagPistonBase != 0 {
			c.ClearPistonRuntimeAt(x, y, z)
			c.CancelScheduledBlockUpdate(x, y, z, UpdateRedstone)
		} else if oldFlags&buFlagRedstoneTorch != 0 {
			c.ResetRedstoneTorchBurnoutAt(x, y, z)
			c.CancelScheduledBlockUpdate(x, y, z, UpdateRedstone)
		} else if oldFlags&buFlagNetherPortal != 0 {
			c.UnregisterPortalPOI(BlockPos{X: x, Y: y, Z: z})
		} else if IsBrushableBlock(oldState) && !IsBrushableBlock(newState) {
			c.ClearBrushableRuntimeAt(x, y, z, true)
		}
		if newFlags&buFlagNetherPortal != 0 {
			c.RegisterPortalPOI(BlockPos{X: x, Y: y, Z: z}, BlockProperties(newState)["axis"])
		}
	}
	if found&reactNoteBlock != 0 && (newFlags&buFlagNoteBlock == 0 || oldFlags&buFlagNoteBlock == 0) {
		c.syncVerticalNoteBlocksAt(x, y, z, res)
	}
	if found&reactTNT != 0 && newState != StateAir {
		c.checkPoweredTNTAround(x, y, z, res)
	}
	if found&reactCopperBulb != 0 {
		c.checkCopperBulbsAround(x, y, z, res)
	}
	if found&reactBell != 0 {
		c.checkBellsAround(x, y, z, res)
	}
	if found&reactFenceGate != 0 {
		c.checkFenceGatesAround(x, y, z, res)
	}
	return true
}

// resolvePlacementReaction handles immediate state substitutions when a block
// is placed (e.g. concrete powder placed directly touching water solidifies
// immediately into concrete).
func (c *Cache) resolvePlacementReaction(x, y, z int, state uint16) uint16 {
	ensureBlockUpdateTables()
	if int(state) >= totalBlockStates || buStateTable[state].flags&buFlagNeedsPlacementReaction == 0 {
		return state
	}
	if concrete, ok := concretePowderToConcrete(state); ok {
		if c.touchesWater(x, y, z) {
			return concrete
		}
	}
	if IsFireBlock(state) || IsSoulFireBlock(state) {
		if c.CanSoulFireSurviveAt(x, y, z) {
			if sf := SoulFireBlockState(); sf != StateAir {
				return sf
			}
		}
		if IsFireBlock(state) {
			return c.ResolveFireBlockStateAt(x, y, z, FireAge(state))
		}
	}
	if IsNoteBlock(state) {
		wantInst := c.ResolveNoteBlockInstrumentAt(x, y, z)
		if updated, ok := withStateProperty(state, "instrument", wantInst); ok {
			return updated
		}
	}
	existing := c.GetBlock(x, y, z)
	if CanBlockBeWaterlogged(state) && isStandaloneWaterSourceOrBubble(existing) {
		if updated, ok := SetWaterlogged(state, true); ok {
			state = updated
		}
	} else if info, ok := stateByID(state); ok && strings.HasSuffix(info.Name, "_slab") && info.Properties["type"] == "double" && info.Properties["waterlogged"] == "true" {
		if updated, ok := withStateProperty(state, "waterlogged", "false"); ok {
			state = updated
		}
	}
	if IsScaffoldingBlock(state) {
		return c.ResolveScaffoldingStateAt(x, y, z, state)
	}
	if IsPointedDripstoneBlock(state) {
		return c.ResolvePointedDripstoneStateAt(x, y, z, state)
	}
	if isBlockNamed(state, "minecraft:farmland") && !c.CanFarmlandSurviveAt(x, y, z) {
		return StateDirt
	}
	if IsLanternBlock(state) {
		return c.ResolveLanternPlacementAt(x, y, z, state)
	}
	if IsCandleBlock(state) {
		cur := state
		if isStandaloneWaterSourceOrBubble(existing) {
			if updated, ok := SetWaterlogged(cur, true); ok {
				cur = updated
			}
		}
		if isWaterloggedState(cur) && IsCandleOrCandleCakeLit(cur) {
			if updated, ok := withStateProperty(cur, "lit", "false"); ok {
				cur = updated
			}
		}
		return cur
	}
	if IsStairsBlock(state) {
		return c.ResolveStairsStateAt(x, y, z, state)
	}
	if IsFenceBlock(state) {
		return c.ResolveFenceStateAt(x, y, z, state)
	}
	if IsPaneOrBarsBlock(state) {
		return c.ResolvePaneOrBarsStateAt(x, y, z, state)
	}
	if IsWallBlock(state) {
		return c.ResolveWallStateAt(x, y, z, state)
	}
	if IsSkullOrHeadBlock(state) {
		return c.ResolveSkullRedstoneStateAt(x, y, z, state)
	}
	if IsFenceGateBlock(state) {
		state = c.ResolveFenceGateStateAt(x, y, z, state)
		if c.IsBlockPowered(x, y, z) {
			if s1, ok1 := withStateProperty(state, "powered", "true"); ok1 {
				state = s1
			}
			if s2, ok2 := withStateProperty(state, "open", "true"); ok2 {
				state = s2
			}
		}
		return state
	}
	if IsBellBlock(state) {
		if resolved, ok := c.EvaluateBellSurvivalAt(x, y, z, state); ok {
			state = resolved
		}
		if c.IsBlockPowered(x, y, z) {
			if updated, ok := withStateProperty(state, "powered", "true"); ok {
				state = updated
			}
		}
		return state
	}
	if IsPaleHangingMossBlock(state) {
		if resolved, ok := c.EvaluatePaleHangingMossAt(x, y, z, state); ok {
			return resolved
		}
	}
	if IsCopperBulbBlock(state) {
		if info, ok := stateByID(state); ok {
			powered := c.IsBlockPowered(x, y, z)
			wasPowered := info.Properties["powered"] == "true"
			if powered && !wasPowered {
				nextLit := "true"
				if info.Properties["lit"] == "true" {
					nextLit = "false"
				}
				if updated, ok := nameToStateID(info.Name, map[string]string{"lit": nextLit, "powered": "true"}); ok {
					return updated
				}
			}
		}
	}
	if isBlockNamed(state, "minecraft:campfire") || isBlockNamed(state, "minecraft:soul_campfire") {
		cur := state
		if isStandaloneWaterSourceOrBubble(existing) {
			if updated, ok := SetWaterlogged(cur, true); ok {
				cur = updated
			}
		}
		wantSignal := "false"
		if y > c.minY() && isBlockNamed(c.GetBlock(x, y-1, z), "minecraft:hay_block") {
			wantSignal = "true"
		}
		if updated, ok := withStateProperty(cur, "signal_fire", wantSignal); ok {
			cur = updated
		}
		return cur
	}
	if IsChorusPlantBlock(state) {
		return c.ResolveChorusPlantStateAt(x, y, z)
	}
	if IsMultifaceGrowthBlock(state) && IsMultifaceGrowthBlock(existing) {
		if merged, ok := MergeMultifaceStates(existing, state); ok {
			state = merged
		}
	}
	if info, ok := stateByID(state); ok {
		if _, hasSnowy := info.Properties["snowy"]; hasSnowy && y+1 < c.maxY() {
			wantSnowy := "false"
			if isSnowBlockOrLayer(c.GetBlock(x, y+1, z)) {
				wantSnowy = "true"
			}
			if updated, ok := withStateProperty(state, "snowy", wantSnowy); ok {
				state = updated
			}
		}
	}
	return state
}

// touchesWater mirrors vanilla 26.1.2 ConcretePowderBlock.touchesLiquid + shouldSolidify:
// checks whether (x, y, z) itself contains `#minecraft:water` or any of the 5 non-downward
// neighbors (west, east, up, north, south) contains `#minecraft:water` WITHOUT a sturdy
// face blocking contact (`!neighbor.isFaceSturdy(level, pos, dir.getOpposite())`).
// Deliberately excludes Direction.DOWN (unless (x, y, z) itself already has water) so
// concrete powder placed above water falls into the water cell before solidifying.
func (c *Cache) touchesWater(x, y, z int) bool {
	if hasWaterFluid(c.GetBlock(x, y, z)) {
		return true
	}
	nonDownNeighbors := [5]struct {
		dx, dy, dz  int
		oppositeDir string
	}{
		{-1, 0, 0, "east"},
		{1, 0, 0, "west"},
		{0, 1, 0, "down"},
		{0, 0, -1, "south"},
		{0, 0, 1, "north"},
	}
	for _, nb := range nonDownNeighbors {
		ny := y + nb.dy
		if ny < c.minY() || ny >= c.maxY() {
			continue
		}
		nState := c.GetBlock(x+nb.dx, ny, z+nb.dz)
		if hasWaterFluid(nState) && !IsBlockFaceSturdy(nState, nb.oppositeDir) {
			return true
		}
	}
	return false
}

func (c *Cache) applyImmediatePostPlacement(x, y, z int, oldState, newState uint16, res *BlockUpdateResult) {
	ensureBlockUpdateTables()
	if !c.enterChainedNeighborUpdatePass() {
		return
	}
	defer c.exitChainedNeighborUpdatePass()

	var oldFlags, newFlags uint64
	if int(oldState) < totalBlockStates {
		oldFlags = buStateTable[oldState].flags
	}
	if int(newState) < totalBlockStates {
		newFlags = buStateTable[newState].flags
	}
	combinedSpecial := (oldFlags | newFlags) & buFlagPostPlacementSpecial

	if combinedSpecial != 0 {
		// BaseFireBlock.onPlace: placing fire or soul_fire inside a valid unlit obsidian
		// frame in the Overworld or Nether immediately lights the Nether portal.
		if IsAnyFireBlock(newState) && !IsAnyFireBlock(oldState) {
			c.tryLightNetherPortalFromFireAt(x, y, z, res)
		}
		// FrostedIceBlock: schedule initial 20..40 tick melt update when frosted_ice is placed.
		if newFlags&buFlagFrostedIce != 0 && oldFlags&buFlagFrostedIce == 0 {
			c.ScheduleFrostedIceTickAt(x, y, z, nil)
		}
		// WetSpongeBlock.onPlace: wet_sponge placed in a water-evaporating (ultrawarm)
		// dimension immediately dries into minecraft:sponge.
		if newFlags&buFlagWetSponge != 0 && c.IsWaterEvaporatingDimension() {
			if stateDrySponge != StateAir {
				if c.setBlockRecorded(x, y, z, stateDrySponge, res) {
					newState = stateDrySponge
					newFlags = buStateTable[newState].flags
				}
			}
		}
		// Dry sponge absorbs nearby water on placement or when water touches it.
		if newFlags&buFlagSponge != 0 {
			c.tryAbsorbWaterWithSponge(x, y, z, res)
		}
		// If water was placed, solidify any adjacent concrete powder (except above,
		// since ConcretePowderBlock.touchesLiquid excludes Direction.DOWN so powder
		// above water falls into the water cell first) or wet any adjacent sponge.
		if hasWaterFluid(newState) {
			minY, maxY := c.yBounds()
			for _, off := range sixNeighborOffsets {
				nx, ny, nz := x+off[0], y+off[1], z+off[2]
				if ny < minY || ny >= maxY {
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
				if int(nState) < totalBlockStates && buStateTable[nState].flags&buFlagSponge != 0 {
					c.tryAbsorbWaterWithSponge(nx, ny, nz, res)
				}
			}
		}
		// Check immediate water/lava/basalt contact reactions at and around (x, y, z).
		if isLavaBlock(newState) || hasWaterFluid(newState) {
			c.checkFluidContactReactions(x, y, z, res)
		} else if isBlockNamed(newState, "minecraft:blue_ice") || isBlockNamed(newState, "minecraft:soul_soil") {
			minY, maxY := c.yBounds()
			for _, off := range sixNeighborOffsets {
				nx, ny, nz := x+off[0], y+off[1], z+off[2]
				if ny < minY || ny >= maxY {
					continue
				}
				if isLavaBlock(c.GetBlock(nx, ny, nz)) {
					c.checkFluidContactReactions(nx, ny, nz, res)
				}
			}
		}

		// Break double-block partner (doors, tall plants, extended pistons/heads) when one half is removed,
		// or synchronize the partner half when a copper door or double copper chest is oxidized/waxed/scraped.
		if !isSameBlockType(oldState, newState) {
			if IsCopperDoorBlock(oldState) && IsCopperDoorBlock(newState) {
				c.syncCopperDoorPartner(x, y, z, newState, res)
			} else if IsCopperChestBlock(oldState) && IsCopperChestBlock(newState) {
				c.syncCopperChestPartner(x, y, z, newState, res)
			} else if oldFlags&buFlagHasPartnerBreak != 0 {
				c.propagateMultiBlockPartnerBreak(x, y, z, oldState, res)
			}
		}

		// Update tripwire horizontal connections and hook-to-hook attachment when tripwire or tripwire_hook changes.
		if (oldFlags|newFlags)&buFlagTripwireOrHook != 0 {
			c.recalculateTripwireAround(x, y, z, oldState, newState, res)
		}
	}

	// Propagate support/survival checks across neighbors (and chains like cacti,
	// sugar cane, bamboo, kelp, torches, carpets, wall attachments, hanging vines).
	c.runNeighborSupportPass(x, y, z, res)

	if combinedSpecial != 0 {
		// Recompute pointed_dripstone column thickness around (x, y, z) when a dripstone segment is placed or broken.
		if (oldFlags|newFlags)&buFlagPointedDripstone != 0 {
			c.RecalculatePointedDripstoneColumnAround(x, y, z, res)
		}

		// Recompute nearby leaf distances when a log or leaf block changes.
		if isLogOrStemBlock(oldState) || isLogOrStemBlock(newState) || isLeafBlock(oldState) || isLeafBlock(newState) {
			c.updateLeafDistancesAround(x, y, z, res)
		}
	}

	// Schedule falling ticks and fluid ticks at (x, y, z) and its 6 neighbors.
	c.scheduleAround(x, y, z)

	// Propagate redstone dust power, connection shapes, torches, repeaters, doors, trapdoors, and pistons.
	c.propagateRedstoneAround(x, y, z, oldState, newState, res)

	// Single fused scan for copper bulbs, bells, fence gates, and TNT around (x, y, z).
	found := c.scanReactiveNeighbors(x, y, z)
	if found&reactCopperBulb != 0 {
		c.checkCopperBulbsAround(x, y, z, res)
	}
	if combinedSpecial != 0 && (IsCopperBulbBlock(newState) || IsCopperGolemStatueBlock(newState) || IsCopperBulbBlock(oldState) || IsCopperGolemStatueBlock(oldState)) {
		c.syncComparatorsAroundCopperBlock(x, y, z, res)
	}
	if found&reactBell != 0 {
		c.checkBellsAround(x, y, z, res)
	}
	if found&reactFenceGate != 0 {
		c.checkFenceGatesAround(x, y, z, res)
	}
	if found&reactTNT != 0 {
		c.checkPoweredTNTAround(x, y, z, res)
	}
}

type scheduleCandidate struct {
	x, y, z int
	state   uint16
}

func (c *Cache) scheduleAround(x, y, z int) {
	ensureBlockUpdateTables()
	var cands [7]scheduleCandidate
	n := 0
	r := c.newLocalBlockReader()
	if y >= r.minY && y < r.maxY {
		st := r.get(x, y, z)
		if int(st) < totalBlockStates && buStateTable[st].flags&buFlagScheduleCandidate != 0 {
			cands[n] = scheduleCandidate{x: x, y: y, z: z, state: st}
			n++
		}
	}
	for _, off := range sixNeighborOffsets {
		nx, ny, nz := x+off[0], y+off[1], z+off[2]
		if ny < r.minY || ny >= r.maxY {
			continue
		}
		st := r.get(nx, ny, nz)
		if int(st) < totalBlockStates && buStateTable[st].flags&buFlagScheduleCandidate != 0 {
			cands[n] = scheduleCandidate{x: nx, y: ny, z: nz, state: st}
			n++
		}
	}
	r.release()
	for i := 0; i < n; i++ {
		c.scheduleCellWithState(cands[i].x, cands[i].y, cands[i].z, cands[i].state)
	}
}

func (c *Cache) scheduleNeighborsOnly(x, y, z int) {
	ensureBlockUpdateTables()
	var cands [6]scheduleCandidate
	n := 0
	r := c.newLocalBlockReader()
	for _, off := range sixNeighborOffsets {
		nx, ny, nz := x+off[0], y+off[1], z+off[2]
		if ny < r.minY || ny >= r.maxY {
			continue
		}
		st := r.get(nx, ny, nz)
		if int(st) < totalBlockStates && buStateTable[st].flags&buFlagScheduleCandidate != 0 {
			cands[n] = scheduleCandidate{x: nx, y: ny, z: nz, state: st}
			n++
		}
	}
	r.release()
	for i := 0; i < n; i++ {
		c.scheduleCellWithState(cands[i].x, cands[i].y, cands[i].z, cands[i].state)
	}
}

func (c *Cache) scheduleCellIfNeeded(x, y, z int) {
	ensureBlockUpdateTables()
	minY, maxY := c.yBounds()
	if y < minY || y >= maxY {
		return
	}
	state := c.GetBlock(x, y, z)
	if int(state) >= totalBlockStates || buStateTable[state].flags&buFlagScheduleCandidate == 0 {
		return
	}
	c.scheduleCellWithState(x, y, z, state)
}

func (c *Cache) scheduleCellWithState(x, y, z int, state uint16) {
	m := buStateTable[state]
	flags := m.flags
	minY, maxY := c.yBounds()
	if flags&buFlagFallingBlock != 0 && (y == minY || (y > minY && (isFreeToFallThrough(c.GetBlock(x, y-1, z)) || c.HasPendingBlockUpdate(x, y-1, z, UpdateFalling)))) {
		c.ScheduleBlockUpdate(x, y, z, UpdateFalling, FallingBlockDelayFor(state))
	}
	if IsScaffoldingBlock(state) && c.needsScaffoldingTickAt(x, y, z, state) {
		c.ScheduleBlockUpdate(x, y, z, UpdateFalling, ScaffoldingTickDelay)
	}
	if flags&buFlagPointedDripstone != 0 {
		dir := PointedDripstoneDirection(state)
		if dir == "down" && !c.CanPointedDripstoneSurviveAt(x, y, z, "down") {
			c.ScheduleBlockUpdate(x, y, z, UpdateFalling, DripstoneFallingDelayTicks)
		} else if dir == "up" && !c.CanPointedDripstoneSurviveAt(x, y, z, "up") {
			c.ScheduleBlockUpdate(x, y, z, UpdateFalling, DripstoneStalagmiteBreakDelayTicks)
		}
	}
	if m.supportKind == supportFarmland && !c.CanFarmlandSurviveAt(x, y, z) {
		c.ScheduleBlockUpdate(x, y, z, UpdateRedstone, 1)
	}
	if m.redstoneTickKind == rsTickComposter {
		if lvl, ok := ComposterLevel(state); ok && lvl == ComposterMaxFillLevel {
			c.ScheduleBlockUpdate(x, y, z, UpdateRedstone, ComposterReadyTickDelay)
		}
	}
	if flags&buFlagLiveCoral != 0 && c.needsCoralDeathTickAt(x, y, z, state) {
		c.ScheduleBlockUpdate(x, y, z, UpdateFluid, c.coralDeathDelay())
	} else if (state == StateWater || flags&buFlagBubbleColumn != 0) && c.needsBubbleColumnTickAt(x, y, z) {
		c.ScheduleBlockUpdate(x, y, z, UpdateFluid, BubbleColumnTickDelay)
	} else if fk := fluidKind(m.fluidInfo & buFluidKindMask); fk != fluidNone {
		c.ScheduleBlockUpdate(x, y, z, UpdateFluid, c.fluidTickDelayFor(fk))
	}
	if (isBlockNamed(state, "minecraft:soul_sand") || isBlockNamed(state, "minecraft:magma_block")) && y+1 < maxY && c.needsBubbleColumnTickAt(x, y+1, z) {
		c.ScheduleBlockUpdate(x, y+1, z, UpdateFluid, BubbleColumnTickDelay)
	}
	if m.supportKind == supportFire && c.DoFireTick() {
		c.ScheduleBlockUpdate(x, y, z, UpdateFire, FireTickDelay)
	}
}

// IsFallingBlock reports whether state is subject to gravity in vanilla
// Minecraft (FallingBlock subclasses: sand, red_sand, gravel, suspicious sand/
// gravel, concrete_powder, anvils, dragon_egg).
func IsFallingBlock(state uint16) bool {
	ensureBlockUpdateTables()
	return int(state) < totalBlockStates && buStateTable[state].flags&buFlagFallingBlock != 0
}

// IsDragonEggBlock reports whether state is `minecraft:dragon_egg`.
func IsDragonEggBlock(state uint16) bool {
	return isBlockNamed(state, "minecraft:dragon_egg")
}

// isFreeToFallThrough mirrors Vanilla 26.1.2 FallingBlock.isFree(BlockState):
// air, #minecraft:fire, standalone liquid (water/lava/bubble_column), or
// #minecraft:replaceable (913 states across 29 blocks).
func isFreeToFallThrough(state uint16) bool {
	return IsFallingBlockFree(state)
}

// IsAnvilBlockState reports whether state is any anvil variant
// (minecraft:anvil, minecraft:chipped_anvil, minecraft:damaged_anvil).
func IsAnvilBlockState(state uint16) bool {
	ensureBlockUpdateTables()
	return int(state) < totalBlockStates && buStateTable[state].flags&buFlagAnvil != 0
}

// StepAnvilDamageBlockState advances an anvil block state to its next damage
// stage (anvil -> chipped_anvil -> damaged_anvil -> StateAir) while preserving
// its horizontal facing property.
func StepAnvilDamageBlockState(state uint16) (nextState uint16, broken bool) {
	info, ok := stateByID(state)
	if !ok {
		return state, false
	}
	var nextName string
	switch info.Name {
	case "minecraft:anvil":
		nextName = "minecraft:chipped_anvil"
	case "minecraft:chipped_anvil":
		nextName = "minecraft:damaged_anvil"
	case "minecraft:damaged_anvil":
		return StateAir, true
	default:
		return state, false
	}
	facing := info.Properties["facing"]
	if facing == "" {
		facing = "north"
	}
	if id, ok := nameToStateID(nextName, map[string]string{"facing": facing}); ok {
		return id, false
	}
	return state, false
}

func (c *Cache) stepFallingBlock(x, y, z int, res *BlockUpdateResult) {
	if y < c.minY() || y >= c.maxY() {
		return
	}
	state := c.GetBlock(x, y, z)
	if IsScaffoldingBlock(state) {
		c.stepScaffoldingTick(x, y, z, state, res)
		return
	}
	if IsPointedDripstoneBlock(state) {
		c.stepPointedDripstoneTick(x, y, z, state, res)
		return
	}
	if !IsFallingBlock(state) {
		return
	}

	brushHandled := false
	if IsBrushableBlock(state) {
		brushHandled, _ = c.checkBrushableResetOnTick(x, y, z, res)
		state = c.GetBlock(x, y, z)
		if !IsBrushableBlock(state) {
			return
		}
	}

	// Vanilla 26.1.2 FallingBlock.tick / BrushableBlock.tick:
	//   if (isFree(level.getBlockState(pos.below())) && pos.getY() >= level.getMinY())
	//       FallingBlockEntity.fall(level, pos, state);
	// Note: at y == c.minY(), pos.below() is out-of-bounds void_air (isFree == true).
	belowFree := y == c.minY() || (y > c.minY() && IsFallingBlockFree(c.GetBlock(x, y-1, z)))
	if !belowFree {
		if IsBrushableBlock(state) && !brushHandled {
			c.DecayBrushableBlockAt(x, y, z, res)
		}
		return
	}

	c.detachBlockIntoFallingEntity(x, y, z, state, res)
}

func concretePowderToConcrete(state uint16) (uint16, bool) {
	ensureBlockUpdateTables()
	if int(state) >= totalBlockStates || buStateTable[state].flags&buFlagConcretePowder == 0 {
		return 0, false
	}
	target := buStateTable[state].toggleState
	return target, target != 0
}

func isSameBlockType(a, b uint16) bool {
	if a == b {
		return true
	}
	ensureBlockUpdateTables()
	if int(a) >= totalBlockStates || int(b) >= totalBlockStates {
		return false
	}
	ta := buStateTable[a].blockTypeID
	return ta != 0 && ta == buStateTable[b].blockTypeID
}

func withStateProperty(state uint16, key, value string) (uint16, bool) {
	stateByIDOnce.Do(buildStateTable)
	if int(state) >= totalBlockStates {
		return state, false
	}
	info := stateByIDTable[state]
	if info.Name == "" {
		return state, false
	}
	lookup := blockLookupByName[info.Name]
	if lookup == nil {
		defaultID, ok := defaultByName[info.Name]
		if !ok {
			return StateAir, false
		}
		return defaultID, true
	}
	return lookupSinglePropOverride(lookup, info.Properties, key, value)
}
