// Multi-block partner break propagation, iterative neighbor support cascades,
// block survival evaluation, and wall, ceiling, floor, and plant/soil support
// predicates.

package world

import (
	"strconv"
	"strings"
)

// propagateMultiBlockPartnerBreak removes the other half of a two-block-tall
// plant, door, or extended piston/piston_head when one half is broken.
func (c *Cache) propagateMultiBlockPartnerBreak(x, y, z int, brokenState uint16, res *BlockUpdateResult) {
	info, ok := stateByID(brokenState)
	if !ok {
		return
	}
	switch info.Name {
	case "minecraft:piston", "minecraft:sticky_piston":
		if info.Properties["extended"] == "true" {
			if dx, dy, dz, ok := directionOffset3D(info.Properties["facing"]); ok {
				hx, hy, hz := x+dx, y+dy, z+dz
				if c.inYBounds(hy) {
					hState := c.GetBlock(hx, hy, hz)
					if hInfo, ok := stateByID(hState); ok &&
						(hInfo.Name == "minecraft:piston_head" || hInfo.Name == "minecraft:moving_piston") &&
						hInfo.Properties["facing"] == info.Properties["facing"] {
						c.RemovePistonMovingBlockEntityAt(hx, hy, hz)
						if c.setBlockRecorded(hx, hy, hz, StateAir, res) {
							c.scheduleAround(hx, hy, hz)
						}
					}
				}
			}
		}
		return
	case "minecraft:piston_head", "minecraft:moving_piston":
		if info.Name == "minecraft:moving_piston" {
			c.RemovePistonMovingBlockEntityAt(x, y, z)
		}
		if dx, dy, dz, ok := directionOffset3D(info.Properties["facing"]); ok {
			bx, by, bz := x-dx, y-dy, z-dz
			if c.inYBounds(by) {
				bState := c.GetBlock(bx, by, bz)
				if bInfo, ok := stateByID(bState); ok &&
					(bInfo.Name == "minecraft:piston" || bInfo.Name == "minecraft:sticky_piston") &&
					(info.Name == "minecraft:moving_piston" || bInfo.Properties["facing"] == info.Properties["facing"]) &&
					bInfo.Properties["extended"] == "true" {
					c.ClearPistonRuntimeAt(bx, by, bz)
					if c.setBlockRecorded(bx, by, bz, StateAir, res) {
						c.scheduleAround(bx, by, bz)
					}
				}
			}
		}
		return
	}
	if IsPairableChestBlock(brokenState) {
		trappedChestOpenCounts.Delete(trappedChestOpenKey{c: c, x: x, y: y, z: z})
		copperChestOpenCounts.Delete(copperChestOpenKey{c: c, x: x, y: y, z: z})
		if info.Name == "minecraft:trapped_chest" && y-1 >= c.minY() {
			belowSt := c.GetBlock(x, y-1, z)
			c.propagateRedstoneAround(x, y-1, z, belowSt, belowSt, res)
		}
		chestType := info.Properties["type"]
		facing := info.Properties["facing"]
		if dx, dz, _, ok := DoubleChestConnectedOffset(facing, chestType); ok {
			px, py, pz := x+dx, y, z+dz
			pState := c.GetBlock(px, py, pz)
			if sameChestFamily(brokenState, pState) {
				if pInfo, ok := stateByID(pState); ok && pInfo.Properties["facing"] == facing {
					wantPartnerType := "right"
					if chestType == "right" {
						wantPartnerType = "left"
					}
					if pInfo.Properties["type"] == wantPartnerType {
						if singleSt, ok := withStateProperty(pState, "type", "single"); ok {
							if c.setBlockRecorded(px, py, pz, singleSt, res) {
								c.propagateRedstoneAround(px, py, pz, pState, singleSt, res)
							}
						}
					}
				}
			}
		}
		return
	}
	if strings.HasSuffix(info.Name, "_bed") {
		part := info.Properties["part"]
		facing := info.Properties["facing"]
		if dx, _, dz, ok := directionOffset3D(facing); ok && (part == "foot" || part == "head") {
			px, pz := x+dx, z+dz
			wantPartnerPart := "head"
			if part == "head" {
				px, pz = x-dx, z-dz
				wantPartnerPart = "foot"
			}
			pState := c.GetBlock(px, y, pz)
			if pInfo, ok := stateByID(pState); ok && pInfo.Name == info.Name && pInfo.Properties["part"] == wantPartnerPart {
				if c.setBlockRecorded(px, y, pz, StateAir, res) {
					c.scheduleAround(px, y, pz)
					c.propagateRedstoneAround(px, y, pz, pState, StateAir, res)
				}
			}
		}
		return
	}
	half := info.Properties["half"]
	if half != "lower" && half != "upper" {
		return
	}
	if !isDoubleHeightBlock(info.Name) && info.Name != "minecraft:pitcher_crop" {
		return
	}
	partnerY := y + 1
	wantPartnerHalf := "upper"
	if half == "upper" {
		partnerY = y - 1
		wantPartnerHalf = "lower"
	}
	if !c.inYBounds(partnerY) {
		return
	}
	partnerState := c.GetBlock(x, partnerY, z)
	pInfo, ok := stateByID(partnerState)
	if !ok || pInfo.Name != info.Name || pInfo.Properties["half"] != wantPartnerHalf {
		return
	}
	replacement := StateAir
	if pInfo.Name == "minecraft:tall_seagrass" || pInfo.Properties["waterlogged"] == "true" {
		replacement = StateWater
	}
	if c.setBlockRecorded(x, partnerY, z, replacement, res) {
		c.scheduleAround(x, partnerY, z)
	}
}

// runNeighborSupportPass iteratively checks the 6 neighbors of (x, y, z) and
// any further blocks cascaded by their removal.
func (c *Cache) runNeighborSupportPass(x, y, z int, res *BlockUpdateResult) {
	queue := make([]BlockPos, 0, 8)
	seen := make(map[BlockPos]bool, 16)
	enqueueAround := func(px, py, pz int) {
		for _, off := range sixNeighborOffsets {
			np := BlockPos{X: px + off[0], Y: py + off[1], Z: pz + off[2]}
			if !c.inYBounds(np.Y) {
				continue
			}
			if !seen[np] {
				seen[np] = true
				queue = append(queue, np)
			}
		}
	}
	self := BlockPos{X: x, Y: y, Z: z}
	seen[self] = true
	queue = append(queue, self)
	enqueueAround(x, y, z)

	for len(queue) > 0 && len(res.Changes) < maxUpdatesPerTick {
		cur := queue[0]
		queue = queue[1:]
		delete(seen, cur)
		if cur != self && !c.allowChainedNeighborUpdate() {
			break
		}

		state := c.GetBlock(cur.X, cur.Y, cur.Z)
		if isAirState(state) {
			continue
		}
		if concrete, ok := concretePowderToConcrete(state); ok && c.touchesWater(cur.X, cur.Y, cur.Z) {
			if c.setBlockRecorded(cur.X, cur.Y, cur.Z, concrete, res) {
				c.scheduleAround(cur.X, cur.Y, cur.Z)
				enqueueAround(cur.X, cur.Y, cur.Z)
			}
			continue
		}
		if newState, stays := c.evaluateBlockSurvival(cur.X, cur.Y, cur.Z, state); !stays {
			if c.setBlockRecorded(cur.X, cur.Y, cur.Z, newState, res) {
				if IsPointedDripstoneBlock(state) && PointedDripstoneDirection(state) == "down" {
					landY := c.findFallingLandingY(cur.X, cur.Y, cur.Z)
					fallDist := cur.Y - landY
					if fallDist < 1 {
						fallDist = 1
					}
					res.Landings = append(res.Landings, FallingBlockLanding{
						Pos:          BlockPos{X: cur.X, Y: landY, Z: cur.Z},
						State:        state,
						FallDistance: fallDist,
					})
				}
				if IsPointedDripstoneBlock(state) {
					c.RecalculatePointedDripstoneColumnAround(cur.X, cur.Y, cur.Z, res)
				}
				if isBlockNamed(state, "minecraft:tripwire") || isBlockNamed(state, "minecraft:tripwire_hook") {
					c.recalculateTripwireAround(cur.X, cur.Y, cur.Z, state, newState, res)
				}
				c.propagateMultiBlockPartnerBreak(cur.X, cur.Y, cur.Z, state, res)
				c.scheduleAround(cur.X, cur.Y, cur.Z)
				enqueueAround(cur.X, cur.Y, cur.Z)
			}
		} else if newState != state {
			if c.setBlockRecorded(cur.X, cur.Y, cur.Z, newState, res) {
				c.scheduleAround(cur.X, cur.Y, cur.Z)
				enqueueAround(cur.X, cur.Y, cur.Z)
			}
		}
	}
}

// evaluateBlockSurvival checks whether state at (x, y, z) can still survive or
// if its state transforms (e.g. kelp_plant becoming kelp tip when the block
// above is broken, or snowy grass losing snowy=true when snow above is removed).
func (c *Cache) evaluateBlockSurvival(x, y, z int, state uint16) (replacement uint16, survives bool) {
	info, ok := stateByID(state)
	if !ok {
		return state, true
	}
	name := info.Name
	props := info.Properties

	replacement = StateAir
	if isWaterloggedState(state) || name == "minecraft:seagrass" || name == "minecraft:tall_seagrass" ||
		name == "minecraft:kelp" || name == "minecraft:kelp_plant" {
		replacement = StateWater
	}
	if name == "minecraft:nether_portal" {
		if !c.isCompletePortalAt(x, y, z, props["axis"]) {
			return StateAir, false
		}
		return state, true
	}
	if name == "minecraft:piston_head" {
		dx, dy, dz, ok := directionOffset3D(props["facing"])
		if !ok {
			return StateAir, false
		}
		bx, by, bz := x-dx, y-dy, z-dz
		if by < c.minY() || by >= c.maxY() {
			return StateAir, false
		}
		bInfo, ok := stateByID(c.GetBlock(bx, by, bz))
		if !ok {
			return StateAir, false
		}
		if bInfo.Name == "minecraft:moving_piston" && bInfo.Properties["facing"] == props["facing"] {
			return state, true
		}
		needBase := "minecraft:piston"
		if props["type"] == "sticky" {
			needBase = "minecraft:sticky_piston"
		}
		if bInfo.Name != needBase || bInfo.Properties["facing"] != props["facing"] || bInfo.Properties["extended"] != "true" {
			return StateAir, false
		}
		return state, true
	}

	// Update snowy property on grass_block / podzol / mycelium when the block above changes.
	if snowy, hasSnowy := props["snowy"]; hasSnowy {
		above := c.GetBlock(x, y+1, z)
		wantSnowy := "false"
		if isSnowBlockOrLayer(above) {
			wantSnowy = "true"
		}
		if snowy != wantSnowy {
			if updated, ok := withStateProperty(state, "snowy", wantSnowy); ok {
				return updated, true
			}
		}
	}

	// Update instrument property on minecraft:note_block when block below (y-1) or head above (y+1) changes.
	if name == "minecraft:note_block" {
		wantInst := c.ResolveNoteBlockInstrumentAt(x, y, z)
		if props["instrument"] != wantInst {
			if updated, ok := withStateProperty(state, "instrument", wantInst); ok {
				return updated, true
			}
		}
		return state, true
	}

	// Update signal_fire property on minecraft:campfire / minecraft:soul_campfire when hay_block below changes,
	// and ensure waterlogged campfires are extinguished (lit=false).
	if name == "minecraft:campfire" || name == "minecraft:soul_campfire" {
		cur := state
		wantSignal := "false"
		if y > c.minY() && isBlockNamed(c.GetBlock(x, y-1, z), "minecraft:hay_block") {
			wantSignal = "true"
		}
		if props["signal_fire"] != wantSignal {
			if updated, ok := withStateProperty(cur, "signal_fire", wantSignal); ok {
				cur = updated
			}
		}
		if props["waterlogged"] == "true" && props["lit"] == "true" {
			if updated, ok := withStateProperty(cur, "lit", "false"); ok {
				cur = updated
			}
		}
		return cur, true
	}

	if IsCandleBlockName(name) && props["waterlogged"] == "true" && props["lit"] == "true" {
		if updated, ok := withStateProperty(state, "lit", "false"); ok {
			state = updated
		}
	}

	if name == "minecraft:soul_fire" {
		if !c.CanSoulFireSurviveAt(x, y, z) {
			return StateAir, false
		}
		return state, true
	}

	if name == "minecraft:fire" {
		if !c.CanFireSurviveAt(x, y, z) {
			return StateAir, false
		}
		resolved := c.ResolveFireBlockStateAt(x, y, z, FireAge(state))
		return resolved, true
	}

	if IsStairsBlock(state) {
		return c.ResolveStairsStateAt(x, y, z, state), true
	}

	if IsFenceBlock(state) {
		return c.ResolveFenceStateAt(x, y, z, state), true
	}

	if IsPaneOrBarsBlock(state) {
		return c.ResolvePaneOrBarsStateAt(x, y, z, state), true
	}

	if IsWallBlock(state) {
		return c.ResolveWallStateAt(x, y, z, state), true
	}

	if IsFenceGateBlock(state) {
		return c.ResolveFenceGateStateAt(x, y, z, state), true
	}

	if name == "minecraft:bell" {
		return c.EvaluateBellSurvivalAt(x, y, z, state)
	}

	if name == "minecraft:vine" {
		return c.EvaluateVineSupportAt(x, y, z, state)
	}

	if name == "minecraft:glow_lichen" {
		return c.EvaluateGlowLichenSupportAt(x, y, z, state)
	}

	if name == "minecraft:sculk_vein" || name == "minecraft:resin_clump" {
		return c.EvaluateSculkVeinSupportAt(x, y, z, state)
	}

	if name == "minecraft:pale_hanging_moss" {
		return c.EvaluatePaleHangingMossAt(x, y, z, state)
	}

	if IsAmethystBudOrClusterBlock(state) {
		return c.EvaluateAmethystClusterSupportAt(x, y, z, state)
	}

	if IsChorusPlantBlock(state) || IsChorusFlowerBlock(state) {
		return c.EvaluateChorusBlockAt(x, y, z, state)
	}

	// Pointed dripstone uses vanilla scheduled ticks on lost support
	// (2 ticks for downward stalactites, 1 tick for upward stalagmites).
	if name == "minecraft:pointed_dripstone" {
		dir := PointedDripstoneDirection(state)
		if dir == "down" && !c.CanPointedDripstoneSurviveAt(x, y, z, "down") {
			c.ScheduleBlockUpdate(x, y, z, UpdateFalling, DripstoneFallingDelayTicks)
			return state, true
		}
		if dir == "up" && !c.CanPointedDripstoneSurviveAt(x, y, z, "up") {
			c.ScheduleBlockUpdate(x, y, z, UpdateFalling, DripstoneStalagmiteBreakDelayTicks)
			return state, true
		}
		return state, true
	}

	minY, maxY := c.yBounds()

	// 1. Wall-mounted blocks (wall_torch, ladder, wall_sign, wall_banner, button/lever on wall, etc.)
	if supportPos, isWallMounted := wallSupportPos(x, y, z, name, props); isWallMounted {
		if supportPos.Y < minY || supportPos.Y >= maxY {
			return replacement, false
		}
		support := c.GetBlock(supportPos.X, supportPos.Y, supportPos.Z)
		if !isSturdySupportBlock(support) {
			return replacement, false
		}
		return state, true
	}

	// 2. Ceiling-mounted blocks (hanging lantern, hanging_roots, spore_blossom, cave_vines, weeping_vines, ceiling button/pointed_dripstone)
	if requiresCeilingSupport(name, props) {
		if y+1 >= maxY {
			return replacement, false
		}
		above := c.GetBlock(x, y+1, z)
		if !canSupportHangingBlock(name, above) {
			return replacement, false
		}
		// If cave_vines_plant or weeping_vines_plant lost its lower continuation, convert it to the tip block.
		if name == "minecraft:cave_vines_plant" {
			below := c.GetBlock(x, y-1, z)
			if !isBlockNamed(below, "minecraft:cave_vines") && !isBlockNamed(below, "minecraft:cave_vines_plant") {
				if tip, ok := nameToStateID("minecraft:cave_vines", map[string]string{"berries": props["berries"]}); ok {
					return tip, true
				}
			}
		}
		if name == "minecraft:weeping_vines_plant" {
			below := c.GetBlock(x, y-1, z)
			if !isBlockNamed(below, "minecraft:weeping_vines") && !isBlockNamed(below, "minecraft:weeping_vines_plant") {
				if tip, ok := nameToStateID("minecraft:weeping_vines", nil); ok {
					return tip, true
				}
			}
		}
		return state, true
	}

	// 3. Cactus: requires sand/red_sand/cactus below and no solid/lava horizontal neighbors.
	if name == "minecraft:cactus" {
		if y <= minY {
			return StateAir, false
		}
		below := c.GetBlock(x, y-1, z)
		if !isBlockNamed(below, "minecraft:cactus") && !isBlockNamed(below, "minecraft:sand") && !isBlockNamed(below, "minecraft:red_sand") {
			return StateAir, false
		}
		for _, off := range horizontalOffsets {
			h := c.GetBlock(x+off[0], y, z+off[2])
			if isSolidState(h) || isBlockNamed(h, "minecraft:cactus") || isLavaBlock(h) {
				return StateAir, false
			}
		}
		return state, true
	}

	// 4. Sugar cane: requires sugar_cane below, or grass/dirt/sand/podzol/mud with adjacent water/frosted_ice at y-1.
	if name == "minecraft:sugar_cane" {
		if y <= minY {
			return StateAir, false
		}
		below := c.GetBlock(x, y-1, z)
		if isBlockNamed(below, "minecraft:sugar_cane") {
			return state, true
		}
		if !isSugarCaneSoil(below) {
			return StateAir, false
		}
		for _, off := range horizontalOffsets {
			adj := c.GetBlock(x+off[0], y-1, z+off[2])
			if hasWaterFluid(adj) || isBlockNamed(adj, "minecraft:frosted_ice") {
				return state, true
			}
		}
		return StateAir, false
	}

	// 5. Kelp / Kelp plant: requires water/solid below; kelp_plant converts to kelp tip if block above is not kelp.
	if name == "minecraft:kelp" || name == "minecraft:kelp_plant" {
		if y <= minY {
			return StateWater, false
		}
		below := c.GetBlock(x, y-1, z)
		if !isBlockNamed(below, "minecraft:kelp") && !isBlockNamed(below, "minecraft:kelp_plant") &&
			(!isSturdySupportBlock(below) || isBlockNamed(below, "minecraft:magma_block")) {
			return StateWater, false
		}
		if name == "minecraft:kelp_plant" {
			above := c.GetBlock(x, y+1, z)
			if !isBlockNamed(above, "minecraft:kelp") && !isBlockNamed(above, "minecraft:kelp_plant") {
				if tip, ok := nameToStateID("minecraft:kelp", nil); ok {
					return tip, true
				}
			}
		}
		return state, true
	}

	// 6. Double-height blocks (tall_grass, large_fern, sunflower, lilac, rose_bush, peony, pitcher_plant, tall_seagrass, doors).
	if isDoubleHeightBlock(name) {
		half := props["half"]
		if half == "upper" {
			if y <= minY {
				return replacement, false
			}
			below := c.GetBlock(x, y-1, z)
			bInfo, ok := stateByID(below)
			if !ok || bInfo.Properties["half"] != "lower" {
				return replacement, false
			}
			if bInfo.Name != name {
				if IsCopperDoorBlock(state) && IsCopperDoorBlock(below) {
					if synced, ok := nameToStateID(bInfo.Name, props); ok {
						return synced, true
					}
				}
				return replacement, false
			}
			return state, true
		}
		if half == "lower" {
			if y <= minY {
				return replacement, false
			}
			below := c.GetBlock(x, y-1, z)
			if strings.HasSuffix(name, "_door") {
				if !isSturdySupportBlock(below) {
					return replacement, false
				}
			} else if !isSoilOrFarmland(below) {
				return replacement, false
			}
			return state, true
		}
	}

	// 6b. Pitcher crop (single-block at age 0..2 with half=lower on farmland; double-height at age 3..4 with lower+upper).
	if name == "minecraft:pitcher_crop" {
		half := props["half"]
		age, _ := strconv.Atoi(props["age"])
		if half == "upper" {
			if age < 3 || y <= minY {
				return replacement, false
			}
			bInfo, ok := stateByID(c.GetBlock(x, y-1, z))
			if !ok || bInfo.Name != "minecraft:pitcher_crop" || bInfo.Properties["half"] != "lower" || bInfo.Properties["age"] != props["age"] {
				return replacement, false
			}
			return state, true
		}
		if y <= minY || !isBlockNamed(c.GetBlock(x, y-1, z), "minecraft:farmland") {
			return replacement, false
		}
		if age >= 3 {
			if y+1 >= maxY {
				return replacement, false
			}
			uInfo, ok := stateByID(c.GetBlock(x, y+1, z))
			if !ok || uInfo.Name != "minecraft:pitcher_crop" || uInfo.Properties["half"] != "upper" || uInfo.Properties["age"] != props["age"] {
				return replacement, false
			}
		}
		return state, true
	}

	// 7. Floor-supported plants & flora (short_grass, fern, flowers, saplings, mushrooms, crops, dead_bush, lily_pad, bamboo, etc.).
	if isPlantRequiringSoil(name) {
		if y <= minY {
			return replacement, false
		}
		below := c.GetBlock(x, y-1, z)
		if !canPlantSurviveOn(name, below) {
			return replacement, false
		}
		// Attached melon/pumpkin stem reverts to mature stem[age=7] when its fruit is broken or carved.
		if name == "minecraft:attached_melon_stem" || name == "minecraft:attached_pumpkin_stem" {
			dx, dz := facingOffset(props["facing"])
			fruit := c.GetBlock(x+dx, y, z+dz)
			if name == "minecraft:attached_melon_stem" && !isBlockNamed(fruit, "minecraft:melon") {
				if stem, ok := nameToStateID("minecraft:melon_stem", map[string]string{"age": "7"}); ok {
					return stem, true
				}
			}
			if name == "minecraft:attached_pumpkin_stem" && !isBlockNamed(fruit, "minecraft:pumpkin") {
				if stem, ok := nameToStateID("minecraft:pumpkin_stem", map[string]string{"age": "7"}); ok {
					return stem, true
				}
			}
		}
		return state, true
	}

	// 7b. Cocoa pods require an adjacent jungle log/wood on their facing side.
	if name == "minecraft:cocoa" {
		if !c.canCocoaSurviveAt(x, y, z, props["facing"]) {
			return StateAir, false
		}
		return state, true
	}

	// 7c. Farmland schedules a 1-tick turnToDirt update when covered by a solid block not in #minecraft:maintains_farmland.
	if name == "minecraft:farmland" {
		if !c.CanFarmlandSurviveAt(x, y, z) {
			c.ScheduleBlockUpdate(x, y, z, UpdateRedstone, 1)
		}
		return state, true
	}

	// 8. Floor-supported non-plant blocks (torches, standing signs/banners, carpets, snow layers, rails, pressure plates, redstone wire/diodes, floor buttons, upright pointed_dripstone, twisting_vines).
	if requiresFloorSupport(name, props) {
		if y <= minY {
			return replacement, false
		}
		below := c.GetBlock(x, y-1, z)
		if !canSupportFloorBlock(name, below) {
			return replacement, false
		}
		if name == "minecraft:twisting_vines_plant" {
			above := c.GetBlock(x, y+1, z)
			if !isBlockNamed(above, "minecraft:twisting_vines") && !isBlockNamed(above, "minecraft:twisting_vines_plant") {
				if tip, ok := nameToStateID("minecraft:twisting_vines", nil); ok {
					return tip, true
				}
			}
		}
		return state, true
	}

	return state, true
}

func isSnowBlockOrLayer(state uint16) bool {
	if state == StateSnow || state == StateSnowBlock || state == StatePowderSnow {
		return true
	}
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	switch info.Name {
	case "minecraft:snow", "minecraft:snow_block", "minecraft:powder_snow":
		return true
	}
	return false
}

func isSturdySupportBlock(state uint16) bool {
	if isAirState(state) {
		return false
	}
	if _, _, isFluid := isStandaloneFluidBlock(state); isFluid {
		return false
	}
	if isFaceSturdy(state) || isSolidState(state) {
		return true
	}
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	if strings.HasSuffix(info.Name, "_leaves") || strings.HasSuffix(info.Name, "_glass") {
		return true
	}
	return false
}

func wallSupportPos(x, y, z int, name string, props map[string]string) (BlockPos, bool) {
	isWall := strings.HasSuffix(name, "_wall_torch") || name == "minecraft:wall_torch" ||
		strings.HasSuffix(name, "_wall_sign") || strings.HasSuffix(name, "_wall_hanging_sign") ||
		strings.HasSuffix(name, "_wall_banner") || strings.HasSuffix(name, "_wall_fan") ||
		name == "minecraft:ladder" || name == "minecraft:tripwire_hook"
	if !isWall && (strings.HasSuffix(name, "_button") || name == "minecraft:lever") && props["face"] == "wall" {
		isWall = true
	}
	if !isWall {
		return BlockPos{}, false
	}
	// A wall-mounted block faces AWAY from the block supporting it.
	switch props["facing"] {
	case "north":
		return BlockPos{X: x, Y: y, Z: z + 1}, true
	case "south":
		return BlockPos{X: x, Y: y, Z: z - 1}, true
	case "west":
		return BlockPos{X: x + 1, Y: y, Z: z}, true
	case "east":
		return BlockPos{X: x - 1, Y: y, Z: z}, true
	default:
		return BlockPos{}, false
	}
}

func requiresCeilingSupport(name string, props map[string]string) bool {
	switch name {
	case "minecraft:hanging_roots", "minecraft:pale_hanging_moss", "minecraft:spore_blossom",
		"minecraft:cave_vines", "minecraft:cave_vines_plant",
		"minecraft:weeping_vines", "minecraft:weeping_vines_plant":
		return true
	case "minecraft:lantern", "minecraft:soul_lantern", "minecraft:copper_lantern",
		"minecraft:exposed_copper_lantern", "minecraft:weathered_copper_lantern", "minecraft:oxidized_copper_lantern",
		"minecraft:waxed_copper_lantern", "minecraft:waxed_exposed_copper_lantern",
		"minecraft:waxed_weathered_copper_lantern", "minecraft:waxed_oxidized_copper_lantern":
		return props["hanging"] == "true"
	case "minecraft:pointed_dripstone":
		return props["vertical_direction"] == "down" || props["tip_direction"] == "down"
	}
	if (strings.HasSuffix(name, "_button") || name == "minecraft:lever") && props["face"] == "ceiling" {
		return true
	}
	return false
}

func canSupportHangingBlock(name string, above uint16) bool {
	if isAirState(above) {
		return false
	}
	switch name {
	case "minecraft:cave_vines", "minecraft:cave_vines_plant":
		if isBlockNamed(above, "minecraft:cave_vines") || isBlockNamed(above, "minecraft:cave_vines_plant") {
			return true
		}
	case "minecraft:weeping_vines", "minecraft:weeping_vines_plant":
		if isBlockNamed(above, "minecraft:weeping_vines") || isBlockNamed(above, "minecraft:weeping_vines_plant") {
			return true
		}
	case "minecraft:pointed_dripstone":
		if aInfo, ok := stateByID(above); ok && aInfo.Name == "minecraft:pointed_dripstone" &&
			(aInfo.Properties["vertical_direction"] == "down" || aInfo.Properties["tip_direction"] == "down") {
			return true
		}
	case "minecraft:pale_hanging_moss":
		if isBlockNamed(above, "minecraft:pale_hanging_moss") {
			return true
		}
	}
	if IsChainBlock(above) {
		return IsVerticalChainBlock(above)
	}
	if strings.HasSuffix(name, "lantern") {
		if IsCopperBarsBlock(above) || isBlockNamed(above, "minecraft:iron_bars") {
			return true
		}
		if aInfo, ok := stateByID(above); ok {
			if strings.HasSuffix(aInfo.Name, "_fence") || strings.HasSuffix(aInfo.Name, "_wall") || aInfo.Name == "minecraft:hopper" {
				return true
			}
		}
	}
	return isSturdySupportBlock(above)
}

func isDoubleHeightBlock(name string) bool {
	if strings.HasSuffix(name, "_door") && !strings.HasSuffix(name, "_trapdoor") {
		return true
	}
	switch name {
	case "minecraft:tall_grass", "minecraft:large_fern", "minecraft:sunflower",
		"minecraft:lilac", "minecraft:rose_bush", "minecraft:peony",
		"minecraft:pitcher_plant", "minecraft:tall_seagrass":
		return true
	}
	return false
}

func isSoilOrFarmland(state uint16) bool {
	if state == StateGrass || state == StateDirt || state == StateCoarseDirt ||
		state == StatePodzol || state == StateMycelium {
		return true
	}
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	switch info.Name {
	case "minecraft:grass_block", "minecraft:dirt", "minecraft:coarse_dirt",
		"minecraft:podzol", "minecraft:rooted_dirt", "minecraft:mycelium",
		"minecraft:farmland", "minecraft:mud", "minecraft:muddy_mangrove_roots",
		"minecraft:moss_block", "minecraft:pale_moss_block":
		return true
	}
	return false
}

func isSugarCaneSoil(state uint16) bool {
	if isSoilOrFarmland(state) || state == StateSand || state == StateRedSand {
		return true
	}
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	switch info.Name {
	case "minecraft:sand", "minecraft:red_sand", "minecraft:suspicious_sand":
		return true
	}
	return false
}

func isPlantRequiringSoil(name string) bool {
	if strings.HasSuffix(name, "_sapling") || strings.HasSuffix(name, "_tulip") {
		return true
	}
	switch name {
	case "minecraft:short_grass", "minecraft:fern", "minecraft:dead_bush",
		"minecraft:dandelion", "minecraft:poppy", "minecraft:blue_orchid",
		"minecraft:allium", "minecraft:azure_bluet", "minecraft:oxeye_daisy",
		"minecraft:cornflower", "minecraft:lily_of_the_valley", "minecraft:wither_rose",
		"minecraft:torchflower", "minecraft:pink_petals", "minecraft:wildflowers",
		"minecraft:bush", "minecraft:short_dry_grass", "minecraft:tall_dry_grass",
		"minecraft:cactus_flower", "minecraft:sweet_berry_bush", "minecraft:nether_wart",
		"minecraft:brown_mushroom", "minecraft:red_mushroom",
		"minecraft:crimson_fungus", "minecraft:warped_fungus",
		"minecraft:crimson_roots", "minecraft:warped_roots", "minecraft:nether_sprouts",
		"minecraft:wheat", "minecraft:carrots", "minecraft:potatoes", "minecraft:beetroots",
		"minecraft:torchflower_crop", "minecraft:pitcher_crop",
		"minecraft:melon_stem", "minecraft:pumpkin_stem",
		"minecraft:attached_melon_stem", "minecraft:attached_pumpkin_stem",
		"minecraft:azalea", "minecraft:flowering_azalea",
		"minecraft:bamboo", "minecraft:bamboo_sapling", "minecraft:mangrove_propagule",
		"minecraft:golden_dandelion",
		"minecraft:lily_pad", "minecraft:seagrass":
		return true
	}
	return false
}

func canPlantSurviveOn(plantName string, below uint16) bool {
	if isAirState(below) {
		return false
	}
	bInfo, ok := stateByID(below)
	if !ok {
		return false
	}
	switch plantName {
	case "minecraft:nether_wart":
		return bInfo.Name == "minecraft:soul_sand"
	case "minecraft:lily_pad":
		return below == StateWater || bInfo.Name == "minecraft:water" ||
			bInfo.Name == "minecraft:ice" || bInfo.Name == "minecraft:frosted_ice"
	case "minecraft:seagrass":
		return isSturdySupportBlock(below) && bInfo.Name != "minecraft:magma_block"
	case "minecraft:dead_bush", "minecraft:short_dry_grass", "minecraft:tall_dry_grass":
		if isSoilOrFarmland(below) || below == StateSand || below == StateRedSand || below == StateTerracotta {
			return true
		}
		return strings.HasSuffix(bInfo.Name, "_terracotta") || bInfo.Name == "minecraft:sand" || bInfo.Name == "minecraft:red_sand"
	case "minecraft:bamboo", "minecraft:bamboo_sapling":
		return bInfo.Name == "minecraft:bamboo" || bInfo.Name == "minecraft:bamboo_sapling" ||
			isSoilOrFarmland(below) || below == StateSand || below == StateRedSand || below == StateGravel
	case "minecraft:brown_mushroom", "minecraft:red_mushroom":
		return isSturdySupportBlock(below) || isSoilOrFarmland(below)
	case "minecraft:wheat", "minecraft:carrots", "minecraft:potatoes", "minecraft:beetroots",
		"minecraft:torchflower_crop", "minecraft:pitcher_crop",
		"minecraft:melon_stem", "minecraft:pumpkin_stem",
		"minecraft:attached_melon_stem", "minecraft:attached_pumpkin_stem":
		return bInfo.Name == "minecraft:farmland"
	case "minecraft:azalea", "minecraft:flowering_azalea":
		return isSoilOrFarmland(below) || bInfo.Name == "minecraft:clay"
	case "minecraft:cactus_flower":
		return bInfo.Name == "minecraft:cactus" || isSturdySupportBlock(below)
	}
	return isSoilOrFarmland(below)
}

func requiresFloorSupport(name string, props map[string]string) bool {
	if strings.HasSuffix(name, "_carpet") || strings.HasSuffix(name, "_pressure_plate") {
		return true
	}
	if strings.HasSuffix(name, "_sign") && !strings.HasSuffix(name, "_wall_sign") && !strings.HasSuffix(name, "_hanging_sign") {
		return true
	}
	if strings.HasSuffix(name, "_banner") && !strings.HasSuffix(name, "_wall_banner") {
		return true
	}
	if (strings.HasSuffix(name, "_button") || name == "minecraft:lever") && props["face"] == "floor" {
		return true
	}
	if name == "minecraft:cake" || IsCandleBlockName(name) || IsCandleCakeBlockName(name) || IsCoralPlantOrFloorFanName(name) {
		return true
	}
	switch name {
	case "minecraft:torch", "minecraft:soul_torch", "minecraft:redstone_torch", "minecraft:copper_torch",
		"minecraft:snow", "minecraft:leaf_litter",
		"minecraft:rail", "minecraft:powered_rail", "minecraft:detector_rail", "minecraft:activator_rail",
		"minecraft:redstone_wire", "minecraft:repeater", "minecraft:comparator",
		"minecraft:twisting_vines", "minecraft:twisting_vines_plant":
		return true
	case "minecraft:lantern", "minecraft:soul_lantern", "minecraft:copper_lantern",
		"minecraft:exposed_copper_lantern", "minecraft:weathered_copper_lantern", "minecraft:oxidized_copper_lantern",
		"minecraft:waxed_copper_lantern", "minecraft:waxed_exposed_copper_lantern",
		"minecraft:waxed_weathered_copper_lantern", "minecraft:waxed_oxidized_copper_lantern":
		return props["hanging"] == "false"
	case "minecraft:pointed_dripstone":
		return props["vertical_direction"] == "up" || props["tip_direction"] == "up"
	}
	return false
}

func canSupportFloorBlock(name string, below uint16) bool {
	if isAirState(below) {
		return false
	}
	if _, _, isFluid := isStandaloneFluidBlock(below); isFluid {
		return false
	}
	switch name {
	case "minecraft:twisting_vines", "minecraft:twisting_vines_plant":
		if isBlockNamed(below, "minecraft:twisting_vines") || isBlockNamed(below, "minecraft:twisting_vines_plant") {
			return true
		}
	case "minecraft:pointed_dripstone":
		if bInfo, ok := stateByID(below); ok && bInfo.Name == "minecraft:pointed_dripstone" &&
			(bInfo.Properties["vertical_direction"] == "up" || bInfo.Properties["tip_direction"] == "up") {
			return true
		}
	case "minecraft:snow":
		return CanBlockSupportSnowLayer(below)
	}
	if IsChainBlock(below) {
		return IsVerticalChainBlock(below) && strings.HasSuffix(name, "lantern")
	}
	if strings.HasSuffix(name, "lantern") {
		if IsCopperBarsBlock(below) || isBlockNamed(below, "minecraft:iron_bars") {
			return true
		}
		if bInfo, ok := stateByID(below); ok {
			if strings.HasSuffix(bInfo.Name, "_fence") || strings.HasSuffix(bInfo.Name, "_wall") || bInfo.Name == "minecraft:hopper" {
				return true
			}
		}
	}
	if strings.HasSuffix(name, "_carpet") {
		return !isAirState(below)
	}
	return isSturdySupportBlock(below)
}
