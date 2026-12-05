package world

import (
	"slices"
	"sync"
	"sync/atomic"
)

// PistonTickDelay is the vanilla duration (2 game ticks = 1 redstone tick)
// for a piston or sticky piston to extend or retract (`TICKS_TO_EXTEND = 2`).
const PistonTickDelay = 2

// Vanilla `PistonBaseBlock` BlockEvent trigger IDs (`TRIGGER_EXTEND`,
// `TRIGGER_CONTRACT`, `TRIGGER_DROP`).
const (
	PistonTriggerExtend   byte = 0
	PistonTriggerContract byte = 1
	PistonTriggerDrop     byte = 2
)

type pistonActionKind uint8

const (
	pistonActionNone pistonActionKind = iota
	pistonActionExtend
	pistonActionRetract
)

type pistonStateEntry struct {
	pulseStartTick    uint64
	lastExtendedTick  uint64
	pushedOnThisPulse bool
	pendingAction     pistonActionKind
	spitOnRetract     bool
}

type pistonRuntimeTracker struct {
	mu                 sync.Mutex
	entries            map[BlockPos]*pistonStateEntry
	movingBlocks       map[BlockPos]PistonMovingBlockEntity
	inShortPulseEnd    bool
	trackedMovingCount int64
	closed             bool
	movingHint         atomic.Int64
}

func (t *pistonRuntimeTracker) syncMovingCountLocked() {
	if t.closed {
		return
	}
	cur := int64(len(t.movingBlocks))
	delta := cur - t.trackedMovingCount
	if delta != 0 {
		t.trackedMovingCount = cur
		t.movingHint.Store(cur)
		globalActiveMovingPistons.Add(delta)
	}
}

func (c *Cache) setInShortPulseEnd(v bool) {
	tr := c.pistonTracker()
	tr.mu.Lock()
	tr.inShortPulseEnd = v
	tr.mu.Unlock()
}

var (
	pistonTrackers             sync.Map // map[*Cache]*pistonRuntimeTracker
	pistonBlockEventHandlers   sync.Map // map[*Cache]func(pistonPos BlockPos, isSticky bool, actionID byte, facing string)
	pistonMoveEntitiesHandlers sync.Map // map[*Cache]func(pistonPos BlockPos, dir string, extending bool, movedBlocks []BlockPos, movedStates []uint16)
	pistonDestroyBlockHandlers sync.Map // map[*Cache]func(pos BlockPos, oldState uint16)
	globalActiveMovingPistons  atomic.Int64
)

func init() {
	registerCacheCleanup(func(c *Cache) {
		if v, loaded := pistonTrackers.LoadAndDelete(c); loaded && v != nil {
			tr := v.(*pistonRuntimeTracker)
			tr.mu.Lock()
			if tr.trackedMovingCount != 0 {
				globalActiveMovingPistons.Add(-tr.trackedMovingCount)
				tr.trackedMovingCount = 0
				tr.movingHint.Store(0)
			}
			tr.closed = true
			tr.mu.Unlock()
		}
		pistonBlockEventHandlers.Delete(c)
		pistonMoveEntitiesHandlers.Delete(c)
		pistonDestroyBlockHandlers.Delete(c)
	})
}

func (c *Cache) pistonTracker() *pistonRuntimeTracker {
	if v, ok := pistonTrackers.Load(c); ok {
		return v.(*pistonRuntimeTracker)
	}
	created := &pistonRuntimeTracker{
		entries:      make(map[BlockPos]*pistonStateEntry),
		movingBlocks: make(map[BlockPos]PistonMovingBlockEntity),
	}
	actual, _ := pistonTrackers.LoadOrStore(c, created)
	return actual.(*pistonRuntimeTracker)
}

func (t *pistonRuntimeTracker) getOrCreate(pos BlockPos) *pistonStateEntry {
	e, ok := t.entries[pos]
	if !ok {
		e = &pistonStateEntry{}
		t.entries[pos] = e
	}
	return e
}

// ClearPistonRuntimeAt removes any runtime state tracker entry for a piston at (x, y, z).
func (c *Cache) ClearPistonRuntimeAt(x, y, z int) {
	if c == nil {
		return
	}
	if v, ok := pistonTrackers.Load(c); ok && v != nil {
		tr := v.(*pistonRuntimeTracker)
		tr.mu.Lock()
		delete(tr.entries, BlockPos{X: x, Y: y, Z: z})
		tr.mu.Unlock()
	}
}

// SetPistonBlockEventListener registers an optional callback invoked once per
// piston `BlockEvent` (`actionID`: 0 = extend, 1 = retract, 2 = drop/retract)
// so the server can broadcast `ClientboundBlockEventPacket`, piston sounds, and
// game events at `pistonPos`.
func (c *Cache) SetPistonBlockEventListener(fn func(pistonPos BlockPos, isSticky bool, actionID byte, facing string)) {
	if fn == nil {
		pistonBlockEventHandlers.Delete(c)
		return
	}
	pistonBlockEventHandlers.Store(c, fn)
}

func (c *Cache) notifyPistonBlockEvent(pistonPos BlockPos, isSticky bool, actionID byte, facing string) {
	if v, ok := pistonBlockEventHandlers.Load(c); ok && v != nil {
		if fn, ok := v.(func(BlockPos, bool, byte, string)); ok && fn != nil {
			fn(pistonPos, isSticky, actionID, facing)
		}
	}
}

// SetPistonMoveEntitiesListener registers an optional callback invoked when a
// `moving_piston` (`PistonMovingBlockEntity`) translates so colliding entities
// (and entities stuck to horizontal honey blocks) are pushed and bounced on slime.
func (c *Cache) SetPistonMoveEntitiesListener(fn func(pistonPos BlockPos, dir string, extending bool, movedBlocks []BlockPos, movedStates []uint16)) {
	if fn == nil {
		pistonMoveEntitiesHandlers.Delete(c)
		return
	}
	pistonMoveEntitiesHandlers.Store(c, fn)
}

func (c *Cache) getPistonMoveEntitiesListener() func(BlockPos, string, bool, []BlockPos, []uint16) {
	if v, ok := pistonMoveEntitiesHandlers.Load(c); ok && v != nil {
		if fn, ok := v.(func(BlockPos, string, bool, []BlockPos, []uint16)); ok {
			return fn
		}
	}
	return nil
}

func (c *Cache) notifyPistonMoveEntities(pistonPos BlockPos, dir string, extending bool, movedBlocks []BlockPos, movedStates []uint16) {
	if fn := c.getPistonMoveEntitiesListener(); fn != nil {
		fn(pistonPos, dir, extending, movedBlocks, movedStates)
	}
}

// SetPistonDestroyBlockListener registers an optional callback invoked when a
// fragile block (`PushReaction.DESTROY`, such as plants, torches, redstone
// components, shulker boxes, or `minecraft:decorated_pot`) is broken by a pushing piston.
func (c *Cache) SetPistonDestroyBlockListener(fn func(pos BlockPos, oldState uint16)) {
	if fn == nil {
		pistonDestroyBlockHandlers.Delete(c)
		return
	}
	pistonDestroyBlockHandlers.Store(c, fn)
}

func (c *Cache) notifyOrRecordPistonDestroyDrops(pos BlockPos, oldState uint16, res *BlockUpdateResult) {
	if v, ok := pistonDestroyBlockHandlers.Load(c); ok && v != nil {
		if fn, ok := v.(func(BlockPos, uint16)); ok && fn != nil {
			fn(pos, oldState)
			return
		}
	}
	ensurePistonTables()
	if res == nil || pistonBlockFlags[oldState]&(pfAir|pfValid) != pfValid {
		return
	}
	if pistonBlockFlags[oldState]&pfSkipDestroyDrop != 0 {
		return
	}
	for _, st := range c.evaluateFluidOrSpongeBlockDrops(oldState) {
		if !st.IsEmpty() {
			res.Drops = append(res.Drops, BlockPosDrop{Pos: pos, Stack: st})
		}
	}
}

// --- Batched Block + Light Writes for Multi-Block Piston Moves ---

type pistonBlockEdit struct {
	pos      BlockPos
	newState uint16
	oldState uint16
	applied  bool
}

type pistonChunkEditGroup struct {
	key        [2]int32
	ch         *Chunk
	live       map[[2]int32]*Chunk
	editIdxs   [16]int
	extraIdxs  []int
	count      int
	anyChanged bool
	needBlock  bool
	needSky    bool
}

func (g *pistonChunkEditGroup) addIdx(idx int) {
	if g.count < len(g.editIdxs) {
		g.editIdxs[g.count] = idx
	} else {
		g.extraIdxs = append(g.extraIdxs, idx)
	}
	g.count++
}

func (g *pistonChunkEditGroup) idxAt(i int) int {
	if i < len(g.editIdxs) {
		return g.editIdxs[i]
	}
	return g.extraIdxs[i-len(g.editIdxs)]
}

func appendUniqueChunkPos(dst []ChunkPos, cp ChunkPos) []ChunkPos {
	for _, existing := range dst {
		if existing == cp {
			return dst
		}
	}
	return append(dst, cp)
}

// pistonSetBlocksRecordedBatch applies pairwise-distinct block edits with a
// single 3x3 light relaxation pass per touched chunk instead of one 3x3 chunk
// load + relaxation per block, preserving exact light, observer, and reactive
// neighbor semantics of setBlockRecorded.
func (c *Cache) pistonSetBlocksRecordedBatch(edits []pistonBlockEdit, res *BlockUpdateResult, afterWrite func()) {
	if c == nil || len(edits) == 0 {
		if afterWrite != nil {
			afterWrite()
		}
		return
	}
	ensureBlockUpdateTables()
	minY, maxY := c.yBounds()

	if len(edits) == 1 && afterWrite == nil {
		e := &edits[0]
		if e.pos.Y < minY || e.pos.Y >= maxY {
			return
		}
		e.oldState = c.GetBlock(e.pos.X, e.pos.Y, e.pos.Z)
		if c.setBlockRecorded(e.pos.X, e.pos.Y, e.pos.Z, e.newState, res) {
			e.applied = true
		}
		return
	}

	var groupsBuf [8]pistonChunkEditGroup
	groups := groupsBuf[:0]
	for i := range edits {
		pos := edits[i].pos
		if pos.Y < minY || pos.Y >= maxY {
			continue
		}
		key := [2]int32{int32(pos.X >> 4), int32(pos.Z >> 4)}
		gi := -1
		for j := range groups {
			if groups[j].key == key {
				gi = j
				break
			}
		}
		if gi < 0 {
			groups = append(groups, pistonChunkEditGroup{key: key})
			gi = len(groups) - 1
		}
		groups[gi].addIdx(i)
	}
	if len(groups) == 0 {
		if afterWrite != nil {
			afterWrite()
		}
		return
	}

	for gi := range groups {
		key := groups[gi].key
		c.startUse(key)
		ch, err := c.chunkAtErr(key[0], key[1])
		if err != nil || ch == nil {
			c.endUse(key)
			continue
		}
		groups[gi].ch = ch
	}
	defer func() {
		for gi := range groups {
			if groups[gi].ch != nil {
				c.endUse(groups[gi].key)
			}
		}
	}()

	// Pre-load light neighborhoods for any edits that affect light before taking lightMu.
	for gi := range groups {
		g := &groups[gi]
		if g.ch == nil {
			continue
		}
		for k := 0; k < g.count; k++ {
			e := &edits[g.idxAt(k)]
			oldSt := g.ch.GetBlock(e.pos.X, e.pos.Y, e.pos.Z)
			if oldSt != e.newState {
				c.ensureLightNeighborhoodLoadedAt(e.pos.X, e.pos.Z, oldSt, e.newState)
			}
		}
	}

	var lightChangedBuf [16]ChunkPos
	lightChanged := lightChangedBuf[:0]

	c.lightMu.Lock()
	// Phase 1: Ensure light ready and apply all block writes across touched chunks.
	anyApplied := false
	for gi := range groups {
		g := &groups[gi]
		if g.ch == nil {
			continue
		}
		live := c.cachedLightNeighborhood(g.key[0], g.key[1])
		lightOK := true
		for _, neighbor := range live {
			if err := c.ensureLightLocked(neighbor); err != nil {
				lightOK = false
				break
			}
		}
		if !lightOK {
			continue
		}
		g.live = live
		for k := 0; k < g.count; k++ {
			e := &edits[g.idxAt(k)]
			prevState := g.ch.GetBlock(e.pos.X, e.pos.Y, e.pos.Z)
			_, changed := g.ch.setBlock(e.pos.X, e.pos.Y, e.pos.Z, e.newState)
			if !changed {
				continue
			}
			if IsBellBlock(e.newState) && !IsBellBlock(prevState) {
				g.ch.AddStructureBlockEntity(StructureBlockEntity{ID: "minecraft:bell", X: e.pos.X, Y: e.pos.Y, Z: e.pos.Z})
			} else if !IsBellBlock(e.newState) && IsBellBlock(prevState) {
				g.ch.RemoveStructureBlockEntity(e.pos.X, e.pos.Y, e.pos.Z)
			}
			e.oldState = prevState
			e.applied = true
			g.anyChanged = true
			anyApplied = true
		}
	}

	// Phase 2: Batch-relax light once per touched chunk and mark chunks dirty.
	if anyApplied {
		for gi := range groups {
			g := &groups[gi]
			if !g.anyChanged {
				continue
			}
			for k := 0; k < g.count; k++ {
				e := &edits[g.idxAt(k)]
				if !e.applied {
					continue
				}
				blkInv, skyInv := c.checkLightInvarianceLocked(e.pos.X, e.pos.Y, e.pos.Z, g.live)
				if !blkInv {
					g.needBlock = true
				}
				if !skyInv {
					g.needSky = true
				}
				if g.needBlock && g.needSky {
					break
				}
			}
			if g.needBlock || g.needSky {
				c.updateLightAfterPistonBatchLocked(g, edits, &lightChanged)
			}

			c.mu.Lock()
			delete(c.frames, g.key)
			if c.store != nil {
				c.dirty[g.key] = g.ch.currentRevision()
			}
			c.touch(g.key)
			c.mu.Unlock()
		}
	}
	c.lightMu.Unlock()

	if afterWrite != nil {
		afterWrite()
	}

	if !anyApplied {
		return
	}

	var lightSlice []ChunkPos
	if len(lightChanged) > 0 {
		lightSlice = make([]ChunkPos, len(lightChanged))
		copy(lightSlice, lightChanged)
	}

	// Phase 3: Record changes and run post-set observer, cleanup, and reactive neighbor hooks.
	lightAttached := false
	for i := range edits {
		e := &edits[i]
		if !e.applied {
			continue
		}
		x, y, z := e.pos.X, e.pos.Y, e.pos.Z
		oldState, newState := e.oldState, e.newState
		if res != nil {
			var lc []ChunkPos
			if !lightAttached && len(lightSlice) > 0 {
				lc = lightSlice
				lightAttached = true
			}
			res.appendChange(e.pos, oldState, newState, lc)
		}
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
				c.clearObserverStateAt(e.pos)
				c.CancelScheduledBlockUpdate(x, y, z, UpdateRedstone)
			} else if oldFlags&buFlagPistonBase != 0 {
				c.ClearPistonRuntimeAt(x, y, z)
				c.CancelScheduledBlockUpdate(x, y, z, UpdateRedstone)
			} else if oldFlags&buFlagRedstoneTorch != 0 {
				c.ResetRedstoneTorchBurnoutAt(x, y, z)
				c.CancelScheduledBlockUpdate(x, y, z, UpdateRedstone)
			} else if oldFlags&buFlagNetherPortal != 0 {
				c.UnregisterPortalPOI(e.pos)
			} else if IsBrushableBlock(oldState) && !IsBrushableBlock(newState) {
				c.ClearBrushableRuntimeAt(x, y, z, true)
			}
			if newFlags&buFlagNetherPortal != 0 {
				c.RegisterPortalPOI(e.pos, BlockProperties(newState)["axis"])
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
	}
}

var pistonSkySeedsPool = sync.Pool{
	New: func() any {
		s := make([]int, 0, WorldHeight*5*4)
		return &s
	},
}

func (c *Cache) updateLightAfterPistonBatchLocked(g *pistonChunkEditGroup, edits []pistonBlockEdit, lightChanged *[]ChunkPos) {
	cx, cz := g.key[0], g.key[1]
	live := g.live
	needBlock := g.needBlock
	needSky := g.needSky

	volume := acquireLightVolume3x3(int(cx-1), int(cz-1))
	defer releaseLightVolume3x3(volume)

	var wasReady [9]bool
	var wasNoSky [9]bool
	loadAll := func(loadSky, loadBlock bool) error {
		for dz := int32(-1); dz <= 1; dz++ {
			for dx := int32(-1); dx <= 1; dx++ {
				key := [2]int32{cx + dx, cz + dz}
				slot := int(dz+1)*3 + int(dx+1)
				if chunk := live[key]; chunk != nil {
					chunk.mu.RLock()
					wasReady[slot] = chunk.lightReady
					wasNoSky[slot] = chunk.noSkylight
					volume.loadChunkData(chunk, loadSky, loadBlock)
					chunk.mu.RUnlock()
					continue
				}
				if err := c.copyLightInput(key[0], key[1], volume, loadSky, loadBlock); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := loadAll(needSky, needBlock); err != nil {
		g.ch.mu.Lock()
		g.ch.lightReady = false
		g.ch.lightValidated = false
		g.ch.mu.Unlock()
		*lightChanged = appendUniqueChunkPos(*lightChanged, ChunkPos{X: cx, Z: cz})
		return
	}
	if !needSky || !needBlock {
		allReady := true
		for dz := int32(-1); dz <= 1 && allReady; dz++ {
			for dx := int32(-1); dx <= 1; dx++ {
				key := [2]int32{cx + dx, cz + dz}
				if live[key] != nil && !wasReady[int(dz+1)*3+int(dx+1)] {
					allReady = false
					break
				}
			}
		}
		if !allReady {
			needSky = true
			needBlock = true
			if err := loadAll(true, true); err != nil {
				g.ch.mu.Lock()
				g.ch.lightReady = false
				g.ch.lightValidated = false
				g.ch.mu.Unlock()
				*lightChanged = appendUniqueChunkPos(*lightChanged, ChunkPos{X: cx, Z: cz})
				return
			}
		}
	}

	volume.ensureRelaxScratch()
	volume.skyChangedSecs = [9]uint32{}
	volume.blockChangedSecs = [9]uint32{}

	if needBlock {
		var blockSeedsBuf [128]int
		blockSeeds := blockSeedsBuf[:0]
		for k := 0; k < g.count; k++ {
			e := &edits[g.idxAt(k)]
			if !e.applied {
				continue
			}
			lx := e.pos.X - volume.minX
			ly := e.pos.Y
			lz := e.pos.Z - volume.minZ
			if volume.inside(lx, ly, lz) {
				blockSeeds = append(blockSeeds, volume.indexLocal(lx, ly, lz))
				for _, delta := range lightDirections {
					if volume.inside(lx+delta.x, ly+delta.y, lz+delta.z) {
						blockSeeds = append(blockSeeds, volume.indexLocal(lx+delta.x, ly+delta.y, lz+delta.z))
					}
				}
			}
		}
		volume.relax(volume.block, false, blockSeeds)
	}

	if needSky && !volume.noSky {
		volume.resetSkyStopCache()
		strideY := volume.depth * volume.width
		strideZ := volume.width
		var seenCol [4]uint64
		seedsPtr := pistonSkySeedsPool.Get().(*[]int)
		skySeeds := (*seedsPtr)[:0]
		for k := 0; k < g.count; k++ {
			e := &edits[g.idxAt(k)]
			if !e.applied {
				continue
			}
			colBit := uint((e.pos.Z&15)<<4 | (e.pos.X & 15))
			word := colBit >> 6
			mask := uint64(1) << (colBit & 63)
			if seenCol[word]&mask != 0 {
				continue
			}
			seenCol[word] |= mask

			lx := e.pos.X - volume.minX
			lz := e.pos.Z - volume.minZ
			colBase := lz*strideZ + lx
			hasLeft := lx > 0
			hasRight := lx+1 < volume.width
			hasNorth := lz > 0
			hasSouth := lz+1 < volume.depth
			for sy := volume.minY; sy < volume.maxY; sy++ {
				idx := (sy-MinY)*strideY + colBase
				skySeeds = append(skySeeds, idx)
				if hasLeft {
					skySeeds = append(skySeeds, idx-1)
				}
				if hasRight {
					skySeeds = append(skySeeds, idx+1)
				}
				if hasNorth {
					skySeeds = append(skySeeds, idx-strideZ)
				}
				if hasSouth {
					skySeeds = append(skySeeds, idx+strideZ)
				}
			}
		}
		if len(skySeeds) > 0 {
			volume.relax(volume.sky, true, skySeeds)
		}
		if cap(skySeeds) <= WorldHeight*5*64 {
			*seedsPtr = skySeeds[:0]
			pistonSkySeedsPool.Put(seedsPtr)
		}
	}

	var keysBuf [9][2]int32
	keys := keysBuf[:0]
	for key := range live {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b [2]int32) int {
		if a[0] != b[0] {
			if a[0] < b[0] {
				return -1
			}
			return 1
		}
		if a[1] < b[1] {
			return -1
		}
		if a[1] > b[1] {
			return 1
		}
		return 0
	})

	for _, key := range keys {
		chunk := live[key]
		dx := int(key[0] - (cx - 1))
		dz := int(key[1] - (cz - 1))
		slot := dz*3 + dx
		useMasked := dx >= 0 && dx < 3 && dz >= 0 && dz < 3 && wasReady[slot] && wasNoSky[slot] == volume.noSky
		var skyMask, blkMask uint32
		if useMasked {
			skyMask = volume.skyChangedSecs[slot]
			blkMask = volume.blockChangedSecs[slot]
			if skyMask == 0 && blkMask == 0 {
				continue
			}
		}

		chunk.mu.Lock()
		var didChange bool
		if useMasked {
			didChange = chunk.installLightMasked(volume, skyMask, blkMask, false)
		} else {
			didChange = chunk.installLight(volume)
		}
		if didChange {
			chunk.revision.Add(1)
			*lightChanged = appendUniqueChunkPos(*lightChanged, ChunkPos{X: key[0], Z: key[1]})
		}
		revision := chunk.revision.Load()
		chunk.mu.Unlock()

		if didChange {
			c.mu.Lock()
			delete(c.frames, key)
			if c.store != nil {
				c.dirty[key] = revision
			}
			c.touch(key)
			c.mu.Unlock()
		}
	}
}

// --- Piston Evaluation (`checkIfExtend`), `triggerEvent`, & `moveBlocks` ---

func (c *Cache) evaluatePistonRedstone(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) []BlockPos {
	ensurePistonTables()
	curAtBase := c.GetBlock(x, y, z)
	f := pistonBlockFlags[curAtBase]
	if f&pfPistonBase == 0 {
		return nil
	}
	dirIdx := pistonStateFacing[curAtBase]
	if dirIdx >= 6 {
		dirIdx = pDirNorth
	}
	isExtended := f&pfPistonExtended != 0
	isPowered := c.isPistonPoweredDir(x, y, z, dirIdx)

	if isPowered && !isExtended {
		r := acquirePistonResolver()
		defer releasePistonResolver(r)
		if c.resolvePistonStructureWith(x, y, z, dirIdx, true, r) {
			return c.triggerPistonEventInternal(x, y, z, curAtBase, dirIdx, PistonTriggerExtend, dirIdx, true, true, r, res)
		}
		return nil
	}

	if !isPowered && isExtended {
		off := pistonDirOffsets[dirIdx]
		actionID := PistonTriggerContract
		f2x, f2y, f2z := x+2*off[0], y+2*off[1], z+2*off[2]
		minY, maxY := c.yBounds()
		if f2y >= minY && f2y < maxY {
			f2State := c.GetBlock(f2x, f2y, f2z)
			if pistonBlockFlags[f2State]&pfMovingPiston != 0 && pistonStateFacing[f2State] == dirIdx {
				if pmbe, hasBE := c.GetPistonMovingBlockEntityAt(f2x, f2y, f2z); hasBE && pmbe.Extending {
					now := c.CurrentBlockTick()
					if pmbe.ProgressO < 0.5 || pmbe.LastTicked == now || c.isHandlingBlockTick() {
						actionID = PistonTriggerDrop
					}
				}
			}
		}
		return c.triggerPistonEventInternal(x, y, z, curAtBase, dirIdx, actionID, dirIdx, true, false, nil, res)
	}

	return nil
}

func (c *Cache) stepPistonUpdate(x, y, z int, state uint16, info stateName, res *BlockUpdateResult) {
	// Legacy scheduled piston ticks (e.g. imported from older runtime snapshots)
	// re-run checkIfExtend cleanly.
	affected := c.evaluatePistonRedstone(x, y, z, state, info, res)
	for _, p := range affected {
		cur := c.GetBlock(p.X, p.Y, p.Z)
		c.propagateRedstoneAround(p.X, p.Y, p.Z, cur, cur, res)
	}
}

func (c *Cache) tryExtendPiston(x, y, z int, state uint16, facing string, isSticky bool, res *BlockUpdateResult) []BlockPos {
	ensurePistonTables()
	dirIdx := pistonDirFromName(facing)
	if dirIdx >= 6 {
		return nil
	}
	r := acquirePistonResolver()
	defer releasePistonResolver(r)
	if !c.resolvePistonStructureWith(x, y, z, dirIdx, true, r) {
		return nil
	}
	stickyIdx := 0
	if isSticky {
		stickyIdx = 1
	}
	extState := pistonBaseStates[dirIdx][stickyIdx][1]
	affected, ok := c.pistonMoveBlocksInternal(x, y, z, dirIdx, isSticky, true, c.currentMovingPistonCreatedTick(), r, extState, res)
	if !ok {
		return nil
	}
	pistonPos := BlockPos{X: x, Y: y, Z: z}
	c.notifyPistonBlockEvent(pistonPos, isSticky, PistonTriggerExtend, pistonDirNames[dirIdx])
	for _, pos := range affected {
		c.runNeighborSupportPass(pos.X, pos.Y, pos.Z, res)
		c.scheduleAround(pos.X, pos.Y, pos.Z)
	}
	return affected
}

func (c *Cache) retractPiston(x, y, z int, state uint16, facing string, isSticky bool, res *BlockUpdateResult) []BlockPos {
	return c.retractPistonWithOption(x, y, z, state, facing, isSticky, false, res)
}

func (c *Cache) retractPistonWithOption(x, y, z int, state uint16, facing string, isSticky bool, spitBlock bool, res *BlockUpdateResult) []BlockPos {
	info, _ := stateByID(state)
	actionID := PistonTriggerContract
	if spitBlock {
		actionID = PistonTriggerDrop
	}
	return c.triggerPistonEvent(x, y, z, state, info, actionID, facing, res)
}

func (c *Cache) currentMovingPistonCreatedTick() uint64 {
	if c.isHandlingBlockTick() {
		return c.CurrentBlockTick()
	}
	return 0
}

// triggerPistonEvent ports vanilla 26.1.2 `PistonBaseBlock.triggerEvent`.
func (c *Cache) triggerPistonEvent(x, y, z int, state uint16, info stateName, actionID byte, paramFacing string, res *BlockUpdateResult) []BlockPos {
	ensurePistonTables()
	curAtBase := c.GetBlock(x, y, z)
	f := pistonBlockFlags[curAtBase]
	if f&pfPistonBase == 0 {
		return nil
	}
	dirIdx := pistonStateFacing[curAtBase]
	if dirIdx >= 6 {
		dirIdx = pDirNorth
	}
	paramDirIdx := pistonDirFromName(paramFacing)
	if paramDirIdx >= 6 {
		paramDirIdx = dirIdx
	}
	return c.triggerPistonEventInternal(x, y, z, curAtBase, dirIdx, actionID, paramDirIdx, false, false, nil, res)
}

func (c *Cache) triggerPistonEventInternal(
	x, y, z int,
	state uint16,
	dirIdx uint8,
	actionID byte,
	paramDirIdx uint8,
	signalKnown bool,
	hasSignal bool,
	preResolved *pistonStructureResolver,
	res *BlockUpdateResult,
) []BlockPos {
	f := pistonBlockFlags[state]
	isExtended := f&pfPistonExtended != 0
	if actionID == PistonTriggerExtend && isExtended {
		return nil
	}
	if (actionID == PistonTriggerContract || actionID == PistonTriggerDrop) && !isExtended {
		return nil
	}
	if dirIdx >= 6 {
		return nil
	}
	isSticky := f&pfPistonSticky != 0
	stickyIdx := 0
	if isSticky {
		stickyIdx = 1
	}
	facing := pistonDirNames[dirIdx]
	off := pistonDirOffsets[dirIdx]
	dx, dy, dz := off[0], off[1], off[2]

	// Re-verify signal (`PistonBaseBlock.triggerEvent` lines 324-351):
	if !signalKnown {
		hasSignal = c.isPistonPoweredDir(x, y, z, dirIdx)
	}
	if hasSignal && (actionID == PistonTriggerContract || actionID == PistonTriggerDrop) {
		if extState := pistonBaseStates[dirIdx][stickyIdx][1]; extState != 0 {
			c.setBlockRecorded(x, y, z, extState, res)
		}
		return nil
	}
	if !hasSignal && actionID == PistonTriggerExtend {
		return nil
	}

	pistonPos := BlockPos{X: x, Y: y, Z: z}
	createdTick := c.currentMovingPistonCreatedTick()

	if actionID == PistonTriggerExtend {
		extState := pistonBaseStates[dirIdx][stickyIdx][1]
		affected, ok := c.pistonMoveBlocksInternal(x, y, z, dirIdx, isSticky, true, createdTick, preResolved, extState, res)
		if !ok {
			return nil
		}
		c.notifyPistonBlockEvent(pistonPos, isSticky, PistonTriggerExtend, facing)
		for _, pos := range affected {
			c.runNeighborSupportPass(pos.X, pos.Y, pos.Z, res)
			c.scheduleAround(pos.X, pos.Y, pos.Z)
		}
		return affected
	}

	if actionID == PistonTriggerContract || actionID == PistonTriggerDrop {
		var affected []BlockPos
		minY, maxY := c.yBounds()
		hx, hy, hz := x+dx, y+dy, z+dz
		headPos := BlockPos{X: hx, Y: hy, Z: hz}
		if hy >= minY && hy < maxY {
			if headBE, hasHeadBE := c.GetPistonMovingBlockEntityAt(hx, hy, hz); hasHeadBE {
				c.finalizeMovingPistonEarly(hx, hy, hz, headBE, res)
				affected = append(affected, headPos)
			}
		}

		// Place retracting source `moving_piston` at the piston base `(x, y, z)` itself:
		if paramDirIdx >= 6 {
			paramDirIdx = dirIdx
		}
		retractedBase := pistonBaseStates[paramDirIdx][stickyIdx][0]
		if retractedBase == 0 {
			retractedBase = state
		}
		mpBaseState := movingPistonStates[dirIdx][stickyIdx]
		c.setBlockRecorded(x, y, z, mpBaseState, res)
		baseBE := PistonMovingBlockEntity{
			X:              x,
			Y:              y,
			Z:              z,
			MovedState:     retractedBase,
			Facing:         facing,
			Extending:      false,
			IsSourcePiston: true,
			createdInTick:  createdTick,
		}
		c.setPistonMovingBlockEntityInternal(baseBE, false)
		affected = append(affected, pistonPos)

		if isSticky {
			f2x, f2y, f2z := x+2*dx, y+2*dy, z+2*dz
			f2Pos := BlockPos{X: f2x, Y: f2y, Z: f2z}
			dropped := false
			if f2y >= minY && f2y < maxY {
				f2State := c.GetBlock(f2x, f2y, f2z)
				if pistonBlockFlags[f2State]&pfMovingPiston != 0 {
					if pmbe2, hasBE := c.GetPistonMovingBlockEntityAt(f2x, f2y, f2z); hasBE &&
						pmbe2.Facing == facing && pmbe2.Extending {
						// Sticky piston short-pulse block spitting (`pmbe.finalTick()`):
						// finalize the extending block at `pos + 2*facing` in place and
						// retract the head without pulling it back!
						c.finalizeMovingPistonEarly(f2x, f2y, f2z, pmbe2, res)
						affected = append(affected, f2Pos)
						dropped = true
					}
				}
				if !dropped {
					pullDirIdx := dirIdx ^ 1
					f2Flags := pistonBlockFlags[f2State]
					if actionID == PistonTriggerContract &&
						f2Flags&pfAir == 0 &&
						canPistonPushAtBounds(f2y, minY, maxY, f2State, pullDirIdx, false, dirIdx) &&
						f2Flags&(pfDestroyOnPush|pfGlazedTerracotta) == 0 {
						pulledAffected, _ := c.pistonMoveBlocksInternal(x, y, z, dirIdx, isSticky, false, createdTick, nil, 0, res)
						affected = append(affected, pulledAffected...)
					} else if hy >= minY && hy < maxY {
						oldHead := c.GetBlock(hx, hy, hz)
						if pistonBlockFlags[oldHead]&pfAir == 0 {
							c.RemovePistonMovingBlockEntityAt(hx, hy, hz)
							c.setBlockRecorded(hx, hy, hz, StateAir, res)
							affected = append(affected, headPos)
						}
					}
				}
			}
		} else if hy >= minY && hy < maxY {
			oldHead := c.GetBlock(hx, hy, hz)
			if pistonBlockFlags[oldHead]&pfAir == 0 {
				c.RemovePistonMovingBlockEntityAt(hx, hy, hz)
				c.setBlockRecorded(hx, hy, hz, StateAir, res)
				affected = append(affected, headPos)
			}
		}

		c.notifyPistonBlockEvent(pistonPos, isSticky, actionID, facing)
		for _, pos := range affected {
			c.runNeighborSupportPass(pos.X, pos.Y, pos.Z, res)
			c.scheduleAround(pos.X, pos.Y, pos.Z)
		}
		return affected
	}

	return nil
}

// finalizeMovingPistonEarly ports `PistonMovingBlockEntity.finalTick()` as
// invoked inside `PistonBaseBlock.triggerEvent`: source pistons become `AIR`,
// while non-source moving blocks immediately place their `MovedState`.
func (c *Cache) finalizeMovingPistonEarly(x, y, z int, be PistonMovingBlockEntity, res *BlockUpdateResult) {
	ensurePistonTables()
	c.RemovePistonMovingBlockEntityAt(x, y, z)
	curState := c.GetBlock(x, y, z)
	if pistonBlockFlags[curState]&pfMovingPiston == 0 {
		return
	}
	var nextState uint16
	if be.IsSourcePiston {
		nextState = StateAir
	} else {
		nextState = be.FinalBlockState()
	}
	if c.setBlockRecorded(x, y, z, nextState, res) {
		c.scheduleAround(x, y, z)
		if pistonBlockFlags[nextState]&pfObserver != 0 {
			c.ScheduleBlockUpdate(x, y, z, UpdateRedstone, ObserverTickDelay)
		}
	}
}

// pistonMoveBlocks ports vanilla 26.1.2 `PistonBaseBlock.moveBlocks`.
func (c *Cache) pistonMoveBlocks(x, y, z int, facing string, isSticky, extending bool, createdTick uint64, res *BlockUpdateResult) ([]BlockPos, bool) {
	ensurePistonTables()
	dirIdx := pistonDirFromName(facing)
	if dirIdx >= 6 {
		return nil, false
	}
	return c.pistonMoveBlocksInternal(x, y, z, dirIdx, isSticky, extending, createdTick, nil, 0, res)
}

func (c *Cache) pistonMoveBlocksInternal(
	x, y, z int,
	dirIdx uint8,
	isSticky, extending bool,
	createdTick uint64,
	preResolved *pistonStructureResolver,
	extBaseState uint16,
	res *BlockUpdateResult,
) ([]BlockPos, bool) {
	off := pistonDirOffsets[dirIdx]
	fdx, fdy, fdz := off[0], off[1], off[2]
	hx, hy, hz := x+fdx, y+fdy, z+fdz
	headPos := BlockPos{X: hx, Y: hy, Z: hz}
	minY, maxY := c.yBounds()

	// When retracting, clear `piston_head` at `pos.relative(facing)` before resolving!
	if !extending && hy >= minY && hy < maxY {
		if pistonBlockFlags[c.GetBlock(hx, hy, hz)]&pfPistonHead != 0 {
			c.setBlockRecorded(hx, hy, hz, StateAir, res)
		}
	}

	scratch := preResolved
	if scratch == nil {
		scratch = acquirePistonResolver()
		defer releasePistonResolver(scratch)
		if !c.resolvePistonStructureWith(x, y, z, dirIdx, extending, scratch) {
			return []BlockPos{headPos}, false
		}
	}

	mdx, mdy, mdz := fdx, fdy, fdz
	if !extending {
		mdx, mdy, mdz = -fdx, -fdy, -fdz
	}

	nPush := scratch.toPushLen
	toPush := scratch.toPushBuf[:nPush]
	origStates := scratch.toPushStates[:nPush]
	toDestroy := scratch.toDestroy

	// Bitmask tracking which of the <=12 source positions remain uncovered by a destination or headPos.
	uncoveredMask := uint16((1 << uint(nPush)) - 1)

	affected := make([]BlockPos, 0, nPush*2+len(toDestroy)+2)

	// 1. Destroy fragile `toDestroy` blocks in reverse order (`size-1 .. 0`) with loot drops.
	for i := len(toDestroy) - 1; i >= 0; i-- {
		dp := toDestroy[i]
		oldSt := c.GetBlock(dp.X, dp.Y, dp.Z)
		if pistonBlockFlags[oldSt]&pfAir != 0 {
			continue
		}
		c.notifyOrRecordPistonDestroyDrops(dp, oldSt, res)
		c.setBlockRecorded(dp.X, dp.Y, dp.Z, StateAir, res)
		c.propagateMultiBlockPartnerBreak(dp.X, dp.Y, dp.Z, oldSt, res)
		if pistonBlockFlags[oldSt]&pfTripwireOrHook != 0 {
			c.recalculateTripwireAround(dp.X, dp.Y, dp.Z, oldSt, StateAir, res)
		}
		affected = append(affected, dp)
		if sup, ok := redstoneSupportOf(dp.X, dp.Y, dp.Z, oldSt); ok {
			affected = append(affected, sup)
		}
	}

	facing := pistonDirNames[dirIdx]
	stickyIdx := 0
	if isSticky {
		stickyIdx = 1
	}

	// Collect all pairwise-distinct block edits for Steps 2, 3, 4 (+ extended piston base)
	// and all moving block entities so we run ONE light relaxation pass per touched chunk.
	var editsBuf [MaxPistonPushBlocks*2 + 2]pistonBlockEdit
	edits := editsBuf[:0]
	var besBuf [MaxPistonPushBlocks + 1]PistonMovingBlockEntity
	bes := besBuf[:0]

	// 2. Move `toPush` blocks in reverse order (`size-1 .. 0`), placing
	// `minecraft:moving_piston` + `PistonMovingBlockEntity` at each destination.
	mpDefault := movingPistonStates[dirIdx][0]
	for i := nPush - 1; i >= 0; i-- {
		src := toPush[i]
		dst := BlockPos{X: src.X + mdx, Y: src.Y + mdy, Z: src.Z + mdz}
		for j := 0; j < nPush; j++ {
			if toPush[j] == dst {
				uncoveredMask &^= 1 << uint(j)
				break
			}
		}

		c.CancelScheduledBlockUpdate(src.X, src.Y, src.Z, UpdateRedstone)
		movedSt := origStates[i]
		mf := pistonBlockFlags[movedSt]
		if mf&pfObserver != 0 {
			c.clearObserverStateAt(src)
			if obsDir := pistonStateFacing[movedSt]; obsDir < 6 {
				if unpowered := pistonObserverUnpowered[obsDir]; unpowered != 0 {
					movedSt = unpowered
				}
			}
		} else if mf&pfPistonBase != 0 {
			c.ClearPistonRuntimeAt(src.X, src.Y, src.Z)
		}

		edits = append(edits, pistonBlockEdit{pos: dst, newState: mpDefault})
		bes = append(bes, PistonMovingBlockEntity{
			X:              dst.X,
			Y:              dst.Y,
			Z:              dst.Z,
			MovedState:     movedSt,
			Facing:         facing,
			Extending:      extending,
			IsSourcePiston: false,
			createdInTick:  createdTick,
		})
		affected = append(affected, dst)
	}

	// 3. When extending, place source `moving_piston` (`piston_head`) at `headPos`.
	if extending {
		for j := 0; j < nPush; j++ {
			if toPush[j] == headPos {
				uncoveredMask &^= 1 << uint(j)
				break
			}
		}
		headState := pistonHeadStates[dirIdx][stickyIdx]
		if headState == 0 {
			return affected, false
		}
		mpHead := movingPistonStates[dirIdx][stickyIdx]
		edits = append(edits, pistonBlockEdit{pos: headPos, newState: mpHead})
		bes = append(bes, PistonMovingBlockEntity{
			X:              hx,
			Y:              hy,
			Z:              hz,
			MovedState:     headState,
			Facing:         facing,
			Extending:      true,
			IsSourcePiston: true,
			createdInTick:  createdTick,
		})
		affected = append(affected, headPos)
	}

	// 4. Clear any source positions not overwritten by a destination `moving_piston`.
	for i := nPush - 1; i >= 0; i-- {
		if uncoveredMask&(1<<uint(i)) != 0 {
			src := toPush[i]
			oldSrcSt := origStates[i]
			edits = append(edits, pistonBlockEdit{pos: src, newState: StateAir})
			affected = append(affected, src)
			if sup, ok := redstoneSupportOf(src.X, src.Y, src.Z, oldSrcSt); ok {
				affected = append(affected, sup)
			}
		}
	}

	// 5. When extending with an extended piston base state, include it in the same batch.
	if extending && extBaseState != 0 {
		pistonPos := BlockPos{X: x, Y: y, Z: z}
		edits = append(edits, pistonBlockEdit{pos: pistonPos, newState: extBaseState})
		affected = append(affected, pistonPos)
	}

	c.pistonSetBlocksRecordedBatch(edits, res, func() {
		if len(bes) > 0 {
			c.setPistonMovingBlockEntitiesBatch(bes)
		}
	})

	return affected, true
}
