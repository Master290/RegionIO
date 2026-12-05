// Multi-block partner break propagation, iterative neighbor support cascades,
// block survival evaluation, and wall, ceiling, floor, and plant/soil support
// predicates.

package world

import (
	"strconv"
	"strings"
	"sync"
)

type supportScratch struct {
	queue []BlockPos
	seen  posSet
}

var supportScratchPool = sync.Pool{
	New: func() any {
		sc := &supportScratch{
			queue: make([]BlockPos, 0, 32),
		}
		sc.seen.initCap(64)
		return sc
	},
}

func getSupportScratch() *supportScratch {
	sc := supportScratchPool.Get().(*supportScratch)
	sc.queue = sc.queue[:0]
	sc.seen.reset()
	return sc
}

func putSupportScratch(sc *supportScratch) {
	if cap(sc.queue) <= 4096 && len(sc.seen.keys) <= 8192 {
		sc.queue = sc.queue[:0]
		supportScratchPool.Put(sc)
	}
}

// propagateMultiBlockPartnerBreak removes the other half of a two-block-tall
// plant, door, or extended piston/piston_head when one half is broken.
func (c *Cache) propagateMultiBlockPartnerBreak(x, y, z int, brokenState uint16, res *BlockUpdateResult) {
	ensureBlockUpdateTables()
	if int(brokenState) >= totalBlockStates || buStateTable[brokenState].flags&buFlagHasPartnerBreak == 0 {
		return
	}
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
	ensureBlockUpdateTables()
	sc := getSupportScratch()
	defer putSupportScratch(sc)

	minY, maxY := c.yBounds()
	enqueueAround := func(px, py, pz int) {
		for _, off := range sixNeighborOffsets {
			np := BlockPos{X: px + off[0], Y: py + off[1], Z: pz + off[2]}
			if np.Y < minY || np.Y >= maxY {
				continue
			}
			if sc.seen.add(np) {
				sc.queue = append(sc.queue, np)
			}
		}
	}
	self := BlockPos{X: x, Y: y, Z: z}
	sc.seen.add(self)
	sc.queue = append(sc.queue, self)
	enqueueAround(x, y, z)

	r := c.newLocalBlockReader()
	defer r.release()

	for head := 0; head < len(sc.queue) && len(res.Changes) < maxUpdatesPerTick; head++ {
		cur := sc.queue[head]
		sc.seen.delete(cur)
		if cur != self && !c.allowChainedNeighborUpdate() {
			break
		}

		state := r.get(cur.X, cur.Y, cur.Z)
		if int(state) >= totalBlockStates {
			continue
		}
		meta := buStateTable[state]
		if meta.flags&buFlagAir != 0 {
			continue
		}
		if meta.supportKind == supportNone && meta.flags&buFlagConcretePowder == 0 {
			continue
		}

		// Release read lock before evaluating/mutating.
		r.release()

		if meta.flags&buFlagConcretePowder != 0 && meta.toggleState != 0 && c.touchesWater(cur.X, cur.Y, cur.Z) {
			if c.setBlockRecorded(cur.X, cur.Y, cur.Z, meta.toggleState, res) {
				c.scheduleAround(cur.X, cur.Y, cur.Z)
				enqueueAround(cur.X, cur.Y, cur.Z)
			}
			continue
		}
		if meta.supportKind == supportNone {
			continue
		}
		if newState, stays := c.evaluateBlockSurvival(cur.X, cur.Y, cur.Z, state); !stays {
			if c.setBlockRecorded(cur.X, cur.Y, cur.Z, newState, res) {
				if meta.flags&buFlagPointedDripstone != 0 {
					if PointedDripstoneDirection(state) == "down" {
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
					c.RecalculatePointedDripstoneColumnAround(cur.X, cur.Y, cur.Z, res)
				}
				if meta.flags&buFlagTripwireOrHook != 0 {
					c.recalculateTripwireAround(cur.X, cur.Y, cur.Z, state, newState, res)
				}
				if meta.flags&buFlagHasPartnerBreak != 0 {
					c.propagateMultiBlockPartnerBreak(cur.X, cur.Y, cur.Z, state, res)
				}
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
	ensureBlockUpdateTables()
	if int(state) >= totalBlockStates {
		return state, true
	}
	meta := buStateTable[state]
	if meta.supportKind == supportNone {
		return state, true
	}

	replacement = StateAir
	if meta.flags&buFlagWaterReplacement != 0 {
		replacement = StateWater
	}
	minY, maxY := c.yBounds()

	switch meta.supportKind {
	case supportSnowy:
		above := c.GetBlock(x, y+1, z)
		wantSnowy := int(above) < totalBlockStates && buStateTable[above].flags&buFlagSnowBlockOrLayer != 0
		curSnowy := meta.flags&buFlagPoweredOrLit != 0
		if curSnowy != wantSnowy && meta.toggleState != 0 {
			return meta.toggleState, true
		}
		return state, true

	case supportWallMounted:
		if meta.supportDir >= 6 {
			return state, true
		}
		off := buDirOffsets[meta.supportDir]
		sy := y + off[1]
		if sy < minY || sy >= maxY {
			return replacement, false
		}
		support := c.GetBlock(x+off[0], sy, z+off[2])
		if !isSturdySupportBlock(support) {
			return replacement, false
		}
		return state, true

	case supportSugarCane:
		if y <= minY {
			return StateAir, false
		}
		r := c.newLocalBlockReader()
		below := r.get(x, y-1, z)
		if int(below) < totalBlockStates {
			bf := buStateTable[below].flags
			if bf&buFlagSugarCane != 0 {
				r.release()
				return state, true
			}
			if bf&buFlagSugarCaneSoil == 0 {
				r.release()
				return StateAir, false
			}
		} else {
			r.release()
			return StateAir, false
		}
		for _, off := range horizontalOffsets {
			adj := r.get(x+off[0], y-1, z+off[2])
			if int(adj) < totalBlockStates {
				am := buStateTable[adj]
				if fluidKind(am.fluidInfo&buFluidKindMask) == fluidWater || am.flags&buFlagFrostedIce != 0 {
					r.release()
					return state, true
				}
			}
		}
		r.release()
		return StateAir, false

	case supportCactus:
		if y <= minY {
			return StateAir, false
		}
		r := c.newLocalBlockReader()
		below := r.get(x, y-1, z)
		if int(below) >= totalBlockStates || buStateTable[below].flags&(buFlagCactus|buFlagSandOrRedSand) == 0 {
			r.release()
			return StateAir, false
		}
		for _, off := range horizontalOffsets {
			h := r.get(x+off[0], y, z+off[2])
			if isSolidState(h) || (int(h) < totalBlockStates && (buStateTable[h].flags&buFlagCactus != 0 || fluidKind(buStateTable[h].fluidInfo&buFluidKindMask) == fluidLava)) {
				r.release()
				return StateAir, false
			}
		}
		r.release()
		return state, true

	case supportKelp:
		if y <= minY {
			return StateWater, false
		}
		below := c.GetBlock(x, y-1, z)
		if !isBlockNamed(below, "minecraft:kelp") && !isBlockNamed(below, "minecraft:kelp_plant") &&
			(!isSturdySupportBlock(below) || isBlockNamed(below, "minecraft:magma_block")) {
			return StateWater, false
		}
		if stateByIDTable[state].Name == "minecraft:kelp_plant" {
			above := c.GetBlock(x, y+1, z)
			if !isBlockNamed(above, "minecraft:kelp") && !isBlockNamed(above, "minecraft:kelp_plant") {
				if stateKelpTip != 0 {
					return stateKelpTip, true
				}
			}
		}
		return state, true

	case supportNetherPortal:
		info := stateByIDTable[state]
		if !c.isCompletePortalAt(x, y, z, info.Properties["axis"]) {
			return StateAir, false
		}
		return state, true

	case supportPistonHead:
		info := stateByIDTable[state]
		props := info.Properties
		dx, dy, dz, ok := directionOffset3D(props["facing"])
		if !ok {
			return StateAir, false
		}
		bx, by, bz := x-dx, y-dy, z-dz
		if by < minY || by >= maxY {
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

	case supportNoteBlock:
		info := stateByIDTable[state]
		wantInst := c.ResolveNoteBlockInstrumentAt(x, y, z)
		if info.Properties["instrument"] != wantInst {
			if updated, ok := withStateProperty(state, "instrument", wantInst); ok {
				return updated, true
			}
		}
		return state, true

	case supportCampfire:
		info := stateByIDTable[state]
		props := info.Properties
		cur := state
		wantSignal := "false"
		if y > minY && isBlockNamed(c.GetBlock(x, y-1, z), "minecraft:hay_block") {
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

	case supportCandle:
		if meta.toggleState != 0 {
			state = meta.toggleState
		}
		if y <= minY {
			return replacement, false
		}
		if !isSturdySupportBlock(c.GetBlock(x, y-1, z)) {
			return replacement, false
		}
		return state, true

	case supportSoulFire:
		if !c.CanSoulFireSurviveAt(x, y, z) {
			return StateAir, false
		}
		return state, true

	case supportFire:
		if !c.CanFireSurviveAt(x, y, z) {
			return StateAir, false
		}
		return c.ResolveFireBlockStateAt(x, y, z, FireAge(state)), true

	case supportStairs:
		return c.ResolveStairsStateAt(x, y, z, state), true

	case supportFence:
		return c.ResolveFenceStateAt(x, y, z, state), true

	case supportPaneOrBars:
		return c.ResolvePaneOrBarsStateAt(x, y, z, state), true

	case supportWall:
		return c.ResolveWallStateAt(x, y, z, state), true

	case supportFenceGate:
		return c.ResolveFenceGateStateAt(x, y, z, state), true

	case supportBell:
		return c.EvaluateBellSurvivalAt(x, y, z, state)

	case supportVine:
		return c.EvaluateVineSupportAt(x, y, z, state)

	case supportGlowLichen:
		return c.EvaluateGlowLichenSupportAt(x, y, z, state)

	case supportSculkVein:
		return c.EvaluateSculkVeinSupportAt(x, y, z, state)

	case supportPaleHangingMoss:
		return c.EvaluatePaleHangingMossAt(x, y, z, state)

	case supportAmethyst:
		return c.EvaluateAmethystClusterSupportAt(x, y, z, state)

	case supportChorus:
		return c.EvaluateChorusBlockAt(x, y, z, state)

	case supportPointedDripstone:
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

	case supportCeiling:
		if y+1 >= maxY {
			return replacement, false
		}
		info := stateByIDTable[state]
		name := info.Name
		above := c.GetBlock(x, y+1, z)
		if !canSupportHangingBlock(name, above) {
			return replacement, false
		}
		if name == "minecraft:cave_vines_plant" {
			below := c.GetBlock(x, y-1, z)
			if !isBlockNamed(below, "minecraft:cave_vines") && !isBlockNamed(below, "minecraft:cave_vines_plant") {
				tipIdx := 0
				if info.Properties["berries"] == "true" {
					tipIdx = 1
				}
				if tip := stateCaveVinesTip[tipIdx]; tip != 0 {
					return tip, true
				}
			}
		} else if name == "minecraft:weeping_vines_plant" {
			below := c.GetBlock(x, y-1, z)
			if !isBlockNamed(below, "minecraft:weeping_vines") && !isBlockNamed(below, "minecraft:weeping_vines_plant") {
				if stateWeepingVinesTip != 0 {
					return stateWeepingVinesTip, true
				}
			}
		}
		return state, true

	case supportDoubleHeight:
		info := stateByIDTable[state]
		name := info.Name
		props := info.Properties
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
			if meta.flags&buFlagDoor != 0 {
				if !isSturdySupportBlock(below) {
					return replacement, false
				}
			} else if !isSoilOrFarmland(below) {
				return replacement, false
			}
			return state, true
		}
		return state, true

	case supportPitcherCrop:
		info := stateByIDTable[state]
		props := info.Properties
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

	case supportPlant:
		if y <= minY {
			return replacement, false
		}
		info := stateByIDTable[state]
		name := info.Name
		below := c.GetBlock(x, y-1, z)
		if !canPlantSurviveOn(name, below) {
			return replacement, false
		}
		if name == "minecraft:attached_melon_stem" || name == "minecraft:attached_pumpkin_stem" {
			dx, dz := facingOffset(info.Properties["facing"])
			fruit := c.GetBlock(x+dx, y, z+dz)
			if name == "minecraft:attached_melon_stem" && !isBlockNamed(fruit, "minecraft:melon") {
				if stateMelonStem7 != 0 {
					return stateMelonStem7, true
				}
			}
			if name == "minecraft:attached_pumpkin_stem" && !isBlockNamed(fruit, "minecraft:pumpkin") {
				if statePumpkinStem7 != 0 {
					return statePumpkinStem7, true
				}
			}
		}
		return state, true

	case supportCocoa:
		if !c.canCocoaSurviveAt(x, y, z, stateByIDTable[state].Properties["facing"]) {
			return StateAir, false
		}
		return state, true

	case supportFarmland:
		if !c.CanFarmlandSurviveAt(x, y, z) {
			c.ScheduleBlockUpdate(x, y, z, UpdateRedstone, 1)
		}
		return state, true

	case supportFloor:
		if y <= minY {
			return replacement, false
		}
		name := stateByIDTable[state].Name
		below := c.GetBlock(x, y-1, z)
		if !canSupportFloorBlock(name, below) {
			return replacement, false
		}
		if name == "minecraft:twisting_vines_plant" {
			above := c.GetBlock(x, y+1, z)
			if !isBlockNamed(above, "minecraft:twisting_vines") && !isBlockNamed(above, "minecraft:twisting_vines_plant") {
				if stateTwistingVinesTip != 0 {
					return stateTwistingVinesTip, true
				}
			}
		}
		return state, true
	}

	return state, true
}

func isSnowBlockOrLayer(state uint16) bool {
	ensureBlockUpdateTables()
	return int(state) < totalBlockStates && buStateTable[state].flags&buFlagSnowBlockOrLayer != 0
}

func isSturdySupportBlock(state uint16) bool {
	ensureBlockUpdateTables()
	return int(state) < totalBlockStates && buStateTable[state].flags&buFlagSturdySupport != 0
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
	ensureBlockUpdateTables()
	return int(state) < totalBlockStates && buStateTable[state].flags&buFlagSoilOrFarmland != 0
}

func isSugarCaneSoil(state uint16) bool {
	ensureBlockUpdateTables()
	return int(state) < totalBlockStates && buStateTable[state].flags&buFlagSugarCaneSoil != 0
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
