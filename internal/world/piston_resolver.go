package world

import (
	"strings"
	"sync"
)

// --- Precomputed [65536] Piston State & Direction LUTs ---

const (
	pDirDown  uint8 = 0
	pDirUp    uint8 = 1
	pDirNorth uint8 = 2
	pDirSouth uint8 = 3
	pDirWest  uint8 = 4
	pDirEast  uint8 = 5
	pDirNone  uint8 = 6
)

var pistonDirNames = [6]string{"down", "up", "north", "south", "west", "east"}

var pistonDirOffsets = [6][3]int{
	{0, -1, 0}, // down
	{0, 1, 0},  // up
	{0, 0, -1}, // north
	{0, 0, 1},  // south
	{-1, 0, 0}, // west
	{1, 0, 0},  // east
}

// pistonPerpDirs lists the 4 directions perpendicular to each push axis in the
// exact iteration order of allSixDirections = {"down", "up", "north", "south", "west", "east"}.
var pistonPerpDirs = [6][4]uint8{
	{pDirNorth, pDirSouth, pDirWest, pDirEast}, // down
	{pDirNorth, pDirSouth, pDirWest, pDirEast}, // up
	{pDirDown, pDirUp, pDirWest, pDirEast},     // north
	{pDirDown, pDirUp, pDirWest, pDirEast},     // south
	{pDirDown, pDirUp, pDirNorth, pDirSouth},   // west
	{pDirDown, pDirUp, pDirNorth, pDirSouth},   // east
}

func pistonDirFromName(dir string) uint8 {
	switch dir {
	case "down":
		return pDirDown
	case "up":
		return pDirUp
	case "north":
		return pDirNorth
	case "south":
		return pDirSouth
	case "west":
		return pDirWest
	case "east":
		return pDirEast
	default:
		return pDirNone
	}
}

func pistonDirFromNameNormalized(dir string) uint8 {
	if d := pistonDirFromName(dir); d != pDirNone {
		return d
	}
	return pistonDirFromName(strings.ToLower(strings.TrimSpace(dir)))
}

const (
	pfValid uint32 = 1 << iota
	pfAir
	pfSlime
	pfHoney
	pfGlazedTerracotta
	pfDestroyOnPush
	pfPushNormal
	pfPushDestroy
	pfPushGlazed
	pfCanStickToSticky
	pfMovingPiston
	pfPistonBase
	pfPistonSticky
	pfPistonExtended
	pfPistonHead
	pfObserver
	pfTripwireOrHook
	pfSkipDestroyDrop
	pfWaterlogged
)

const pfStickyBlock = pfSlime | pfHoney

var (
	pistonLUTOnce           sync.Once
	pistonBlockFlags        [65536]uint32
	pistonStateFacing       [65536]uint8
	pistonNonSourceFinal    [65536]uint16
	movingPistonStates      [6][2]uint16    // [dir][sticky]
	pistonHeadStates        [6][2]uint16    // [dir][sticky]
	pistonBaseStates        [6][2][2]uint16 // [dir][sticky][extended]
	pistonObserverUnpowered [6]uint16       // [dir]
)

func ensurePistonTables() {
	pistonLUTOnce.Do(buildPistonTables)
}

func buildPistonTables() {
	ensureBlockUpdateTables()
	stateByIDOnce.Do(buildStateTable)

	for i := 0; i < 65536; i++ {
		pistonStateFacing[i] = pDirNone
		pistonNonSourceFinal[i] = uint16(i)
	}

	for id := 0; id < totalBlockStates; id++ {
		st := uint16(id)
		var f uint32
		air := isAirState(st)
		if air {
			f |= pfAir
		}

		info := stateByIDTable[id]
		if info.Name != "" {
			f |= pfValid
			name := info.Name
			props := info.Properties

			switch name {
			case "minecraft:slime_block":
				f |= pfSlime
			case "minecraft:honey_block":
				f |= pfHoney
			case "minecraft:moving_piston":
				f |= pfMovingPiston
				if d := pistonDirFromName(props["facing"]); d != pDirNone {
					pistonStateFacing[id] = d
				}
				if props["type"] == "sticky" {
					f |= pfPistonSticky
				}
			case "minecraft:piston_head":
				f |= pfPistonHead
				if d := pistonDirFromName(props["facing"]); d != pDirNone {
					pistonStateFacing[id] = d
				}
				if props["type"] == "sticky" {
					f |= pfPistonSticky
				}
			case "minecraft:piston":
				f |= pfPistonBase
				if d := pistonDirFromName(props["facing"]); d != pDirNone {
					pistonStateFacing[id] = d
				} else {
					pistonStateFacing[id] = pDirNorth
				}
				if props["extended"] == "true" {
					f |= pfPistonExtended
				}
			case "minecraft:sticky_piston":
				f |= pfPistonBase | pfPistonSticky
				if d := pistonDirFromName(props["facing"]); d != pDirNone {
					pistonStateFacing[id] = d
				} else {
					pistonStateFacing[id] = pDirNorth
				}
				if props["extended"] == "true" {
					f |= pfPistonExtended
				}
			case "minecraft:observer":
				f |= pfObserver
				if d := pistonDirFromName(props["facing"]); d != pDirNone {
					pistonStateFacing[id] = d
				}
			case "minecraft:tripwire", "minecraft:tripwire_hook":
				f |= pfTripwireOrHook
			}

			glazed := strings.HasSuffix(name, "_glazed_terracotta")
			if glazed {
				f |= pfGlazedTerracotta
			}

			destroy := buStateTable[id].flags&buFlagPistonDestroyOnPush != 0
			if destroy {
				f |= pfDestroyOnPush
			}

			canPush := buStateTable[id].flags&buFlagCanPistonPush != 0
			if !air && !glazed && !destroy && canPush {
				f |= pfCanStickToSticky
			}

			if !air {
				switch name {
				case "minecraft:obsidian", "minecraft:crying_obsidian",
					"minecraft:respawn_anchor", "minecraft:reinforced_deepslate":
					// immovable
				case "minecraft:piston", "minecraft:sticky_piston":
					if props["extended"] != "true" {
						f |= pfPushNormal
					}
				default:
					if !isPistonUnbreakableOrBlockReaction(name) {
						if destroy {
							f |= pfPushDestroy
						} else if glazed {
							f |= pfPushGlazed
						} else if canPush {
							f |= pfPushNormal
						}
					}
				}
			}

			if (strings.HasSuffix(name, "_bed") && props["part"] == "head") ||
				(strings.HasSuffix(name, "_door") && !strings.HasSuffix(name, "_trapdoor") && props["half"] == "upper") ||
				(isDoubleHeightPlantName(name) && props["half"] == "upper") {
				f |= pfSkipDestroyDrop
			}

			if isWaterloggedState(st) {
				f |= pfWaterlogged
			}

			if f&pfMovingPiston != 0 {
				pistonNonSourceFinal[id] = StateAir
			} else if f&pfWaterlogged != 0 {
				if unw, ok := SetWaterlogged(st, false); ok {
					pistonNonSourceFinal[id] = unw
				}
			}
		}

		pistonBlockFlags[id] = f
	}

	for d := uint8(0); d < 6; d++ {
		dirName := pistonDirNames[d]
		for sticky := 0; sticky < 2; sticky++ {
			pType := "normal"
			baseName := "minecraft:piston"
			if sticky == 1 {
				pType = "sticky"
				baseName = "minecraft:sticky_piston"
			}
			if st, ok := nameToStateID("minecraft:moving_piston", map[string]string{
				"facing": dirName,
				"type":   pType,
			}); ok {
				movingPistonStates[d][sticky] = st
			} else {
				movingPistonStates[d][sticky] = StateAir
			}
			if st, ok := nameToStateID("minecraft:piston_head", map[string]string{
				"facing": dirName,
				"type":   pType,
				"short":  "false",
			}); ok {
				pistonHeadStates[d][sticky] = st
			}
			for ext := 0; ext < 2; ext++ {
				extStr := "false"
				if ext == 1 {
					extStr = "true"
				}
				if st, ok := nameToStateID(baseName, map[string]string{
					"facing":   dirName,
					"extended": extStr,
				}); ok {
					pistonBaseStates[d][sticky][ext] = st
				}
			}
		}
		if st, ok := nameToStateID("minecraft:observer", map[string]string{
			"facing":  dirName,
			"powered": "false",
		}); ok {
			pistonObserverUnpowered[d] = st
		}
	}
}

// --- Sticky Block, Glazed Terracotta, & Immovable Block Predicates ---

// IsStickyBlock reports whether state is `minecraft:slime_block` or
// `minecraft:honey_block` (blocks that drag adjacent movable blocks when moved
// by a piston).
func IsStickyBlock(state uint16) bool {
	ensurePistonTables()
	return pistonBlockFlags[state]&pfStickyBlock != 0
}

// CanBlocksStickToEachOther reports whether two adjacent blocks stick to each
// other during piston movement, matching vanilla `PistonStructureResolver.canStickToEachOther`:
//   - Slime blocks stick to slime blocks and movable non-honey blocks.
//   - Honey blocks stick to honey blocks and movable non-slime blocks.
//   - Slime blocks and honey blocks NEVER stick to each other!
func CanBlocksStickToEachOther(stateA, stateB uint16) bool {
	ensurePistonTables()
	return canBlocksStickLUT(stateA, stateB)
}

func canBlocksStickLUT(stateA, stateB uint16) bool {
	fA := pistonBlockFlags[stateA]
	fB := pistonBlockFlags[stateB]
	if fA&pfValid == 0 || fB&pfValid == 0 {
		return false
	}
	stick := (fA | fB) & pfStickyBlock
	return stick != 0 && stick != pfStickyBlock
}

// IsGlazedTerracotta reports whether state is a `*_glazed_terracotta` block,
// which has `PushReaction.PUSH_ONLY` in vanilla (can be pushed in line by a
// piston, but cannot be pulled by a sticky piston and does NOT stick to
// adjacent slime or honey blocks).
func IsGlazedTerracotta(state uint16) bool {
	ensurePistonTables()
	return pistonBlockFlags[state]&pfGlazedTerracotta != 0
}

// CanStickToStickyBlock reports whether state can be dragged by an adjacent
// slime block or honey block. Glazed terracotta, fragile (`DESTROY`) blocks,
// and immovable blocks do not stick to slime or honey blocks.
func CanStickToStickyBlock(state uint16) bool {
	ensurePistonTables()
	return pistonBlockFlags[state]&pfCanStickToSticky != 0
}

func canPistonPushLUT(state uint16, allowDestroy, sameDir bool) bool {
	f := pistonBlockFlags[state]
	if f&(pfAir|pfPushNormal) != 0 {
		return true
	}
	if f&pfPushDestroy != 0 {
		return allowDestroy
	}
	if f&pfPushGlazed != 0 {
		return sameDir
	}
	return false
}

// CanPistonPushBlockInDirection reports whether `state` can be moved in
// `moveDir` when the cause direction is `pistonActionDir` and whether fragile
// blocks are allowed to break (`allowDestroy`), matching vanilla `PistonBaseBlock.isPushable`.
func CanPistonPushBlockInDirection(state uint16, moveDir string, allowDestroy bool, pistonActionDir string) bool {
	ensurePistonTables()
	return canPistonPushLUT(state, allowDestroy, moveDir == pistonActionDir)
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
	if c == nil {
		return false
	}
	minY, maxY := c.yBounds()
	if y < minY || y >= maxY {
		return false
	}
	ensurePistonTables()
	if pistonBlockFlags[state]&pfAir != 0 {
		return true
	}
	if moveDir == "down" && y == minY {
		return false
	}
	if moveDir == "up" && y == maxY-1 {
		return false
	}
	return canPistonPushLUT(state, allowDestroy, moveDir == pistonActionDir)
}

func canPistonPushAtBounds(y, minY, maxY int, state uint16, moveDirIdx uint8, allowDestroy bool, actionDirIdx uint8) bool {
	if y < minY || y >= maxY {
		return false
	}
	f := pistonBlockFlags[state]
	if f&pfAir != 0 {
		return true
	}
	if moveDirIdx == pDirDown && y == minY {
		return false
	}
	if moveDirIdx == pDirUp && y == maxY-1 {
		return false
	}
	if f&pfPushNormal != 0 {
		return true
	}
	if f&pfPushDestroy != 0 {
		return allowDestroy
	}
	if f&pfPushGlazed != 0 {
		return moveDirIdx == actionDirIdx
	}
	return false
}

// --- Quasi-Connectivity & Power Check ---

// IsPistonPowered reports whether a piston or sticky piston at (x, y, z) facing
// `facing` receives redstone power either:
//  1. Directly on any of its 5 non-front faces at (x, y, z), OR
//  2. Via quasi-connectivity at (x, y+1, z) from any neighbor other than the
//     piston itself, matching vanilla `PistonBaseBlock.getNeighborSignal`.
func (c *Cache) IsPistonPowered(x, y, z int, facing string) bool {
	if c == nil {
		return false
	}
	dirIdx := pistonDirFromName(facing)
	if dirIdx == pDirNone {
		return false
	}
	return c.isPistonPoweredDir(x, y, z, dirIdx)
}

func (c *Cache) isPistonPoweredDir(x, y, z int, dirIdx uint8) bool {
	ensureBlockUpdateTables()
	r := c.newLocalBlockReader()
	if y < r.minY || y >= r.maxY {
		r.release()
		return false
	}
	off := pistonDirOffsets[dirIdx]
	frontPos := BlockPos{X: x + off[0], Y: y + off[1], Z: z + off[2]}

	// 1. Direct signal on any of the 5 non-front faces at (x, y, z), short-circuiting on first signal > 0.
	if c.hasAnyNeighborSignalExcludingR(&r, x, y, z, frontPos) {
		r.release()
		return true
	}

	// 2. Quasi-connectivity: check if (x, y+1, z) receives signal from any neighbor other than (x, y, z).
	if y+1 < r.maxY {
		if c.hasAnyNeighborSignalExcludingR(&r, x, y+1, z, BlockPos{X: x, Y: y, Z: z}) {
			r.release()
			return true
		}
	}
	r.release()
	return false
}

func (c *Cache) hasAnyNeighborSignalExcludingR(r *localBlockReader, x, y, z int, excludePos BlockPos) bool {
	for _, off := range sixNeighborOffsets {
		nx, ny, nz := x+off[0], y+off[1], z+off[2]
		if ny < r.minY || ny >= r.maxY {
			continue
		}
		if nx == excludePos.X && ny == excludePos.Y && nz == excludePos.Z {
			continue
		}
		if c.signalFromNeighborExcludingR(r, nx, ny, nz, x, y, z, excludePos, true) > 0 {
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
	lr           localBlockReader
	pistonPos    BlockPos
	startPos     BlockPos
	pistonDirIdx uint8
	pushDirIdx   uint8
	oppPushIdx   uint8
	extending    bool
	dx, dy, dz   int
	toPushBuf    [MaxPistonPushBlocks]BlockPos
	toPushStates [MaxPistonPushBlocks]uint16
	toPushLen    int
	toDestroyBuf [16]BlockPos
	toDestroy    []BlockPos
}

var pistonResolverPool = sync.Pool{
	New: func() any {
		return &pistonStructureResolver{}
	},
}

func acquirePistonResolver() *pistonStructureResolver {
	return pistonResolverPool.Get().(*pistonStructureResolver)
}

func releasePistonResolver(r *pistonStructureResolver) {
	r.lr = localBlockReader{}
	r.toPushLen = 0
	r.toDestroy = nil
	pistonResolverPool.Put(r)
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
	dirIdx := pistonDirFromName(facing)
	if dirIdx == pDirNone {
		return nil, nil, false
	}
	r := acquirePistonResolver()
	defer releasePistonResolver(r)
	if !c.resolvePistonStructureWith(x, y, z, dirIdx, extending, r) {
		return nil, nil, false
	}
	if r.toPushLen > 0 {
		toPush = make([]BlockPos, r.toPushLen)
		copy(toPush, r.toPushBuf[:r.toPushLen])
	}
	if len(r.toDestroy) > 0 {
		toDestroy = make([]BlockPos, len(r.toDestroy))
		copy(toDestroy, r.toDestroy)
	}
	return toPush, toDestroy, true
}

func (c *Cache) resolvePistonStructureWith(x, y, z int, dirIdx uint8, extending bool, r *pistonStructureResolver) bool {
	if c == nil || dirIdx >= 6 {
		return false
	}
	ensurePistonTables()

	r.toPushLen = 0
	r.toDestroy = r.toDestroyBuf[:0]
	r.lr = c.newLocalBlockReader()
	off := pistonDirOffsets[dirIdx]
	fdx, fdy, fdz := off[0], off[1], off[2]

	r.pistonPos = BlockPos{X: x, Y: y, Z: z}
	r.pistonDirIdx = dirIdx
	r.extending = extending
	if extending {
		r.pushDirIdx = dirIdx
		r.oppPushIdx = dirIdx ^ 1
		r.dx, r.dy, r.dz = fdx, fdy, fdz
		r.startPos = BlockPos{X: x + fdx, Y: y + fdy, Z: z + fdz}
	} else {
		r.pushDirIdx = dirIdx ^ 1
		r.oppPushIdx = dirIdx
		r.dx, r.dy, r.dz = -fdx, -fdy, -fdz
		r.startPos = BlockPos{X: x + 2*fdx, Y: y + 2*fdy, Z: z + 2*fdz}
	}

	ok := r.resolve()
	r.lr.release()
	return ok
}

func (r *pistonStructureResolver) indexOfPush(pos BlockPos) int {
	n := r.toPushLen
	buf := &r.toPushBuf
	for i := 0; i < n; i++ {
		if buf[i] == pos {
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
	minY, maxY := r.lr.minY, r.lr.maxY
	if r.startPos.Y < minY || r.startPos.Y >= maxY {
		return false
	}
	startState := r.lr.get(r.startPos.X, r.startPos.Y, r.startPos.Z)
	if !canPistonPushAtBounds(r.startPos.Y, minY, maxY, startState, r.pushDirIdx, false, r.pistonDirIdx) {
		if r.extending && pistonBlockFlags[startState]&(pfAir|pfDestroyOnPush) == pfDestroyOnPush {
			r.addDestroy(r.startPos)
			return true
		}
		return false
	}
	if pistonBlockFlags[startState]&pfAir != 0 {
		return true
	}
	if !r.addBlockLine(r.startPos, startState, r.pushDirIdx) {
		return false
	}
	for i := 0; i < r.toPushLen; i++ {
		st := r.toPushStates[i]
		if pistonBlockFlags[st]&pfStickyBlock != 0 {
			if !r.addBranchingBlocks(r.toPushBuf[i], st) {
				return false
			}
		}
	}
	return true
}

func (r *pistonStructureResolver) addBlockLine(origin BlockPos, curState uint16, branchDirIdx uint8) bool {
	minY, maxY := r.lr.minY, r.lr.maxY
	if origin.Y < minY || origin.Y >= maxY {
		return true
	}
	if pistonBlockFlags[curState]&pfAir != 0 {
		return true
	}
	if !canPistonPushAtBounds(origin.Y, minY, maxY, curState, r.pushDirIdx, false, branchDirIdx) {
		return true
	}
	if origin == r.pistonPos || r.indexOfPush(origin) >= 0 {
		return true
	}

	// 1. Walk backwards along -pushDir while blocks stick to each other.
	lineCount := 1
	if lineCount+r.toPushLen > MaxPistonPushBlocks {
		return false
	}
	var backStates [MaxPistonPushBlocks]uint16
	backStates[0] = curState
	prevState := curState
	for pistonBlockFlags[prevState]&pfStickyBlock != 0 {
		bx := origin.X - r.dx*lineCount
		by := origin.Y - r.dy*lineCount
		bz := origin.Z - r.dz*lineCount
		backPos := BlockPos{X: bx, Y: by, Z: bz}
		if by < minY || by >= maxY || backPos == r.pistonPos {
			break
		}
		backState := r.lr.get(bx, by, bz)
		if pistonBlockFlags[backState]&pfAir != 0 ||
			!canBlocksStickLUT(prevState, backState) ||
			!canPistonPushAtBounds(by, minY, maxY, backState, r.pushDirIdx, false, r.oppPushIdx) {
			break
		}
		if lineCount+r.toPushLen >= MaxPistonPushBlocks {
			return false
		}
		prevState = backState
		backStates[lineCount] = backState
		lineCount++
	}

	// 2. Append the backward-stuck chain from farthest-back up to origin.
	addedCount := 0
	for i := lineCount - 1; i >= 0; i-- {
		idx := r.toPushLen
		r.toPushBuf[idx] = BlockPos{
			X: origin.X - r.dx*i,
			Y: origin.Y - r.dy*i,
			Z: origin.Z - r.dz*i,
		}
		r.toPushStates[idx] = backStates[i]
		r.toPushLen = idx + 1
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
			for i := 0; i <= existingIdx+addedCount && i < r.toPushLen; i++ {
				st := r.toPushStates[i]
				if pistonBlockFlags[st]&pfStickyBlock != 0 {
					if !r.addBranchingBlocks(r.toPushBuf[i], st) {
						return false
					}
				}
			}
			return true
		}

		if fy < minY || fy >= maxY {
			return false
		}
		fwdState := r.lr.get(fx, fy, fz)
		if pistonBlockFlags[fwdState]&pfAir != 0 {
			return true
		}
		if fwdPos == r.pistonPos || !canPistonPushAtBounds(fy, minY, maxY, fwdState, r.pushDirIdx, true, r.pushDirIdx) {
			return false
		}
		if pistonBlockFlags[fwdState]&pfDestroyOnPush != 0 {
			r.addDestroy(fwdPos)
			return true
		}
		if r.toPushLen >= MaxPistonPushBlocks {
			return false
		}
		idx := r.toPushLen
		r.toPushBuf[idx] = fwdPos
		r.toPushStates[idx] = fwdState
		r.toPushLen = idx + 1
		addedCount++
		step++
	}
}

func (r *pistonStructureResolver) reorderListAtCollision(addedCount, collisionIdx int) {
	n := r.toPushLen
	tailStart := n - addedCount
	var tmpPos [MaxPistonPushBlocks]BlockPos
	var tmpSt [MaxPistonPushBlocks]uint16

	out := 0
	// head: [0 : collisionIdx]
	for i := 0; i < collisionIdx; i++ {
		tmpPos[out] = r.toPushBuf[i]
		tmpSt[out] = r.toPushStates[i]
		out++
	}
	// tail: [tailStart : n]
	for i := tailStart; i < n; i++ {
		tmpPos[out] = r.toPushBuf[i]
		tmpSt[out] = r.toPushStates[i]
		out++
	}
	// mid: [collisionIdx : tailStart]
	for i := collisionIdx; i < tailStart; i++ {
		tmpPos[out] = r.toPushBuf[i]
		tmpSt[out] = r.toPushStates[i]
		out++
	}
	for i := 0; i < n; i++ {
		r.toPushBuf[i] = tmpPos[i]
		r.toPushStates[i] = tmpSt[i]
	}
}

func (r *pistonStructureResolver) addBranchingBlocks(pos BlockPos, stateA uint16) bool {
	minY, maxY := r.lr.minY, r.lr.maxY
	perp := pistonPerpDirs[r.pushDirIdx]
	for _, dirIdx := range perp {
		off := pistonDirOffsets[dirIdx]
		nb := BlockPos{X: pos.X + off[0], Y: pos.Y + off[1], Z: pos.Z + off[2]}
		if nb.Y < minY || nb.Y >= maxY {
			continue
		}
		stateB := r.lr.get(nb.X, nb.Y, nb.Z)
		if !canBlocksStickLUT(stateB, stateA) {
			continue
		}
		if !r.addBlockLine(nb, stateB, dirIdx) {
			return false
		}
	}
	return true
}
