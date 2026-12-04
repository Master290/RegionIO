package world

import "strings"

// --- Sticky Block, Glazed Terracotta, & Immovable Block Predicates ---

// IsStickyBlock reports whether state is `minecraft:slime_block` or
// `minecraft:honey_block` (blocks that drag adjacent movable blocks when moved
// by a piston).
func IsStickyBlock(state uint16) bool {
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	return info.Name == "minecraft:slime_block" || info.Name == "minecraft:honey_block"
}

// CanBlocksStickToEachOther reports whether two adjacent blocks stick to each
// other during piston movement, matching vanilla `PistonStructureResolver.canStickToEachOther`:
//   - Slime blocks stick to slime blocks and movable non-honey blocks.
//   - Honey blocks stick to honey blocks and movable non-slime blocks.
//   - Slime blocks and honey blocks NEVER stick to each other!
func CanBlocksStickToEachOther(stateA, stateB uint16) bool {
	infoA, okA := stateByID(stateA)
	infoB, okB := stateByID(stateB)
	if !okA || !okB {
		return false
	}
	if (infoA.Name == "minecraft:honey_block" && infoB.Name == "minecraft:slime_block") ||
		(infoA.Name == "minecraft:slime_block" && infoB.Name == "minecraft:honey_block") {
		return false
	}
	return IsStickyBlock(stateA) || IsStickyBlock(stateB)
}

// IsGlazedTerracotta reports whether state is a `*_glazed_terracotta` block,
// which has `PushReaction.PUSH_ONLY` in vanilla (can be pushed in line by a
// piston, but cannot be pulled by a sticky piston and does NOT stick to
// adjacent slime or honey blocks).
func IsGlazedTerracotta(state uint16) bool {
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	return strings.HasSuffix(info.Name, "_glazed_terracotta")
}

// CanStickToStickyBlock reports whether state can be dragged by an adjacent
// slime block or honey block. Glazed terracotta, fragile (`DESTROY`) blocks,
// and immovable blocks do not stick to slime or honey blocks.
func CanStickToStickyBlock(state uint16) bool {
	if isAirState(state) || IsGlazedTerracotta(state) || isPistonDestroyOnPush(state) {
		return false
	}
	return canPistonPushBlock(state)
}

// CanPistonPushBlockInDirection reports whether `state` can be moved in
// `moveDir` when the cause direction is `pistonActionDir` and whether fragile
// blocks are allowed to break (`allowDestroy`), matching vanilla `PistonBaseBlock.isPushable`.
func CanPistonPushBlockInDirection(state uint16, moveDir string, allowDestroy bool, pistonActionDir string) bool {
	if isAirState(state) {
		return true
	}
	info, ok := stateByID(state)
	if !ok || info.Name == "" {
		return false
	}
	switch info.Name {
	case "minecraft:obsidian", "minecraft:crying_obsidian",
		"minecraft:respawn_anchor", "minecraft:reinforced_deepslate":
		return false
	case "minecraft:piston", "minecraft:sticky_piston":
		return info.Properties["extended"] != "true"
	}
	// Unbreakable (-1.0f) and PushReaction.BLOCK blocks are never pushable, even if allowDestroy is true.
	if isPistonUnbreakableOrBlockReaction(info.Name) {
		return false
	}
	if isPistonDestroyOnPush(state) {
		return allowDestroy
	}
	if IsGlazedTerracotta(state) {
		return moveDir == pistonActionDir
	}
	return canPistonPushBlock(state)
}

func isPistonUnbreakableOrBlockReaction(name string) bool {
	switch name {
	case "minecraft:bedrock", "minecraft:barrier", "minecraft:light",
		"minecraft:command_block", "minecraft:chain_command_block", "minecraft:repeating_command_block",
		"minecraft:structure_block", "minecraft:jigsaw",
		"minecraft:test_block", "minecraft:test_instance_block",
		"minecraft:end_portal_frame", "minecraft:end_portal", "minecraft:end_gateway", "minecraft:nether_portal",
		"minecraft:moving_piston", "minecraft:piston_head",
		"minecraft:anvil", "minecraft:chipped_anvil", "minecraft:damaged_anvil",
		"minecraft:grindstone", "minecraft:lodestone":
		return true
	}
	return false
}

// CanPistonPushBlockAt mirrors vanilla 26.1.2 `PistonBaseBlock.isPushable`,
// enforcing dimension Y limits (`minY..maxY-1` and blocking pushes out of
// `minY` downward or `maxY-1` upward) in addition to block push reactions.
func (c *Cache) CanPistonPushBlockAt(x, y, z int, state uint16, moveDir string, allowDestroy bool, pistonActionDir string) bool {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return false
	}
	if isAirState(state) {
		return true
	}
	if moveDir == "down" && y == c.minY() {
		return false
	}
	if moveDir == "up" && y == c.maxY()-1 {
		return false
	}
	return CanPistonPushBlockInDirection(state, moveDir, allowDestroy, pistonActionDir)
}

// --- Quasi-Connectivity & Power Check ---

// IsPistonPowered reports whether a piston or sticky piston at (x, y, z) facing
// `facing` receives redstone power either:
//  1. Directly on any of its 5 non-front faces at (x, y, z), OR
//  2. Via quasi-connectivity at (x, y+1, z) from any neighbor other than the
//     piston itself, matching vanilla `PistonBaseBlock.getNeighborSignal`.
func (c *Cache) IsPistonPowered(x, y, z int, facing string) bool {
	if c == nil || y < c.minY() || y >= c.maxY() {
		return false
	}
	frontDX, frontDY, frontDZ, ok := directionOffset3D(facing)
	if !ok {
		return false
	}
	frontPos := BlockPos{X: x + frontDX, Y: y + frontDY, Z: z + frontDZ}
	if c.bestNeighborSignalExcluding(x, y, z, frontPos, true) > 0 {
		return true
	}
	// Quasi-connectivity: check if the cell directly above the piston (x, y+1, z)
	// would be powered by any of its 5 neighbors (excluding the piston at (x, y, z)).
	if y+1 < c.maxY() {
		if c.bestNeighborSignalExcluding(x, y+1, z, BlockPos{X: x, Y: y, Z: z}, true) > 0 {
			return true
		}
	}
	return false
}

func (c *Cache) isPistonPowered(x, y, z int, facing string) bool {
	return c.IsPistonPowered(x, y, z, facing)
}

// --- Vanilla PistonStructureResolver (12-Block Limit + Slime/Honey Adhesion) ---

type pistonStructureResolver struct {
	c          *Cache
	pistonPos  BlockPos
	startPos   BlockPos
	pistonDir  string
	pushDir    string
	extending  bool
	dx, dy, dz int
	toPush     []BlockPos
	toDestroy  []BlockPos
}

// ResolvePistonStructure runs the vanilla `PistonStructureResolver` algorithm
// for a piston at (x, y, z) with `facing`.
//   - When `extending` is true, resolves pushing starting at `pos + facing` in
//     direction `facing`.
//   - When `extending` is false (sticky piston retraction), resolves pulling
//     starting at `pos + 2*facing` in direction `oppositeDirection(facing)`.
//
// Returns the ordered list of blocks to move (`toPush`, up to 12 blocks),
// fragile blocks to break (`toDestroy`), and `ok = true` if the movement is unobstructed.
func (c *Cache) ResolvePistonStructure(x, y, z int, facing string, extending bool) (toPush []BlockPos, toDestroy []BlockPos, ok bool) {
	if c == nil {
		return nil, nil, false
	}
	fdx, fdy, fdz, valid := directionOffset3D(facing)
	if !valid {
		return nil, nil, false
	}
	r := &pistonStructureResolver{
		c:         c,
		pistonPos: BlockPos{X: x, Y: y, Z: z},
		pistonDir: facing,
		extending: extending,
	}
	if extending {
		r.pushDir = facing
		r.dx, r.dy, r.dz = fdx, fdy, fdz
		r.startPos = BlockPos{X: x + fdx, Y: y + fdy, Z: z + fdz}
	} else {
		r.pushDir = oppositeDirection(facing)
		r.dx, r.dy, r.dz = -fdx, -fdy, -fdz
		r.startPos = BlockPos{X: x + 2*fdx, Y: y + 2*fdy, Z: z + 2*fdz}
	}

	if !r.resolve() {
		return nil, nil, false
	}
	return r.toPush, r.toDestroy, true
}

func (r *pistonStructureResolver) indexOfPush(pos BlockPos) int {
	for i, p := range r.toPush {
		if p == pos {
			return i
		}
	}
	return -1
}

func (r *pistonStructureResolver) addDestroy(pos BlockPos) {
	for _, p := range r.toDestroy {
		if p == pos {
			return
		}
	}
	r.toDestroy = append(r.toDestroy, pos)
}

func (r *pistonStructureResolver) resolve() bool {
	if r.startPos.Y < r.c.minY() || r.startPos.Y >= r.c.maxY() {
		return false
	}
	startState := r.c.GetBlock(r.startPos.X, r.startPos.Y, r.startPos.Z)
	if !r.c.CanPistonPushBlockAt(r.startPos.X, r.startPos.Y, r.startPos.Z, startState, r.pushDir, false, r.pistonDir) {
		if r.extending && !isAirState(startState) && isPistonDestroyOnPush(startState) {
			r.addDestroy(r.startPos)
			return true
		}
		return false
	}
	if isAirState(startState) {
		return true
	}
	if !r.addBlockLine(r.startPos, r.pushDir) {
		return false
	}
	for i := 0; i < len(r.toPush); i++ {
		pos := r.toPush[i]
		st := r.c.GetBlock(pos.X, pos.Y, pos.Z)
		if IsStickyBlock(st) {
			if !r.addBranchingBlocks(pos) {
				return false
			}
		}
	}
	return true
}

func (r *pistonStructureResolver) addBlockLine(origin BlockPos, branchDir string) bool {
	if origin.Y < r.c.minY() || origin.Y >= r.c.maxY() {
		return true
	}
	curState := r.c.GetBlock(origin.X, origin.Y, origin.Z)
	if isAirState(curState) {
		return true
	}
	if !r.c.CanPistonPushBlockAt(origin.X, origin.Y, origin.Z, curState, r.pushDir, false, branchDir) {
		return true
	}
	if origin == r.pistonPos || r.indexOfPush(origin) >= 0 {
		return true
	}

	// 1. Walk backwards along -pushDir while blocks stick to each other.
	lineCount := 1
	if lineCount+len(r.toPush) > MaxPistonPushBlocks {
		return false
	}
	prevState := curState
	oppPushDir := oppositeDirection(r.pushDir)
	for IsStickyBlock(prevState) {
		bx := origin.X - r.dx*lineCount
		by := origin.Y - r.dy*lineCount
		bz := origin.Z - r.dz*lineCount
		backPos := BlockPos{X: bx, Y: by, Z: bz}
		if by < r.c.minY() || by >= r.c.maxY() || backPos == r.pistonPos {
			break
		}
		backState := r.c.GetBlock(bx, by, bz)
		if isAirState(backState) ||
			!CanBlocksStickToEachOther(prevState, backState) ||
			!r.c.CanPistonPushBlockAt(bx, by, bz, backState, r.pushDir, false, oppPushDir) {
			break
		}
		prevState = backState
		lineCount++
		if lineCount+len(r.toPush) > MaxPistonPushBlocks {
			return false
		}
	}

	// 2. Append the backward-stuck chain from farthest-back up to origin.
	addedCount := 0
	for i := lineCount - 1; i >= 0; i-- {
		p := BlockPos{
			X: origin.X - r.dx*i,
			Y: origin.Y - r.dy*i,
			Z: origin.Z - r.dz*i,
		}
		r.toPush = append(r.toPush, p)
		addedCount++
	}

	// 3. Walk forward along +pushDir from origin + pushDir.
	step := 1
	for {
		fx := origin.X + r.dx*step
		fy := origin.Y + r.dy*step
		fz := origin.Z + r.dz*step
		fwdPos := BlockPos{X: fx, Y: fy, Z: fz}
		if existingIdx := r.indexOfPush(fwdPos); existingIdx >= 0 {
			r.reorderListAtCollision(addedCount, existingIdx)
			for i := 0; i <= existingIdx+addedCount && i < len(r.toPush); i++ {
				bp := r.toPush[i]
				if IsStickyBlock(r.c.GetBlock(bp.X, bp.Y, bp.Z)) {
					if !r.addBranchingBlocks(bp) {
						return false
					}
				}
			}
			return true
		}

		if fy < r.c.minY() || fy >= r.c.maxY() {
			return false
		}
		fwdState := r.c.GetBlock(fx, fy, fz)
		if isAirState(fwdState) {
			return true
		}
		if fwdPos == r.pistonPos || !r.c.CanPistonPushBlockAt(fx, fy, fz, fwdState, r.pushDir, true, r.pushDir) {
			return false
		}
		if isPistonDestroyOnPush(fwdState) {
			r.addDestroy(fwdPos)
			return true
		}
		if len(r.toPush) >= MaxPistonPushBlocks {
			return false
		}
		r.toPush = append(r.toPush, fwdPos)
		addedCount++
		step++
	}
}

func (r *pistonStructureResolver) reorderListAtCollision(addedCount, collisionIdx int) {
	head := append([]BlockPos(nil), r.toPush[:collisionIdx]...)
	tail := append([]BlockPos(nil), r.toPush[len(r.toPush)-addedCount:]...)
	mid := append([]BlockPos(nil), r.toPush[collisionIdx:len(r.toPush)-addedCount]...)
	r.toPush = r.toPush[:0]
	r.toPush = append(r.toPush, head...)
	r.toPush = append(r.toPush, tail...)
	r.toPush = append(r.toPush, mid...)
}

var allSixDirections = [6]string{"down", "up", "north", "south", "west", "east"}

func (r *pistonStructureResolver) addBranchingBlocks(pos BlockPos) bool {
	stateA := r.c.GetBlock(pos.X, pos.Y, pos.Z)
	for _, dir := range allSixDirections {
		// Only branch perpendicular to the push axis (`dir.getAxis() != pushDirection.getAxis()`).
		if dir == r.pushDir || dir == oppositeDirection(r.pushDir) {
			continue
		}
		bdx, bdy, bdz, ok := directionOffset3D(dir)
		if !ok {
			continue
		}
		nb := BlockPos{X: pos.X + bdx, Y: pos.Y + bdy, Z: pos.Z + bdz}
		if nb.Y < r.c.minY() || nb.Y >= r.c.maxY() {
			continue
		}
		stateB := r.c.GetBlock(nb.X, nb.Y, nb.Z)
		if !CanBlocksStickToEachOther(stateB, stateA) {
			continue
		}
		if !r.addBlockLine(nb, dir) {
			return false
		}
	}
	return true
}
