package server

import (
	"context"
	"sync"
	"time"

	"regionio/internal/world"
)

type furnaceLitUpdate struct {
	x, y, z int
	isLit   bool
}

type furnaceViewerUpdate struct {
	x, y, z      int
	slotsChanged bool
	litRem       int16
	litTotal     int16
	cookTimer    int16
	cookTotal    int16
}

type activeFurnaceViewer struct {
	sess        *PlayerSession
	containerID int32
	key         furnaceKey
}

type furnaceTickContext struct {
	removed       []furnaceKey
	litUpdates    []furnaceLitUpdate
	compUpdates   []furnaceKey
	dirtyChunks   [][2]int32
	viewerUpdates []furnaceViewerUpdate
	blockChanges  []world.BlockChange
	lightChunks   []world.ChunkPos
	sessions      []*PlayerSession
	activeViewers []activeFurnaceViewer
}

func (ctx *furnaceTickContext) reset() {
	ctx.removed = ctx.removed[:0]
	ctx.litUpdates = ctx.litUpdates[:0]
	ctx.compUpdates = ctx.compUpdates[:0]
	ctx.dirtyChunks = ctx.dirtyChunks[:0]
	ctx.viewerUpdates = ctx.viewerUpdates[:0]
	ctx.blockChanges = ctx.blockChanges[:0]
	ctx.lightChunks = ctx.lightChunks[:0]
	clear(ctx.sessions)
	ctx.sessions = ctx.sessions[:0]
	clear(ctx.activeViewers)
	ctx.activeViewers = ctx.activeViewers[:0]
}

func (ctx *furnaceTickContext) addDirtyChunk(cx, cz int32) {
	ck := [2]int32{cx, cz}
	for _, existing := range ctx.dirtyChunks {
		if existing == ck {
			return
		}
	}
	ctx.dirtyChunks = append(ctx.dirtyChunks, ck)
}

func (ctx *furnaceTickContext) addLightChunk(cp world.ChunkPos) {
	for _, existing := range ctx.lightChunks {
		if existing == cp {
			return
		}
	}
	ctx.lightChunks = append(ctx.lightChunks, cp)
}

var furnaceTickCtxPool = sync.Pool{
	New: func() any {
		return &furnaceTickContext{}
	},
}

func acquireFurnaceTickContext() *furnaceTickContext {
	ctx := furnaceTickCtxPool.Get().(*furnaceTickContext)
	ctx.reset()
	return ctx
}

func releaseFurnaceTickContext(ctx *furnaceTickContext) {
	ctx.reset()
	furnaceTickCtxPool.Put(ctx)
}

func (s *Server) syncFurnaceLitBlockStateAt(x, y, z int, wantLit bool) {
	if s == nil || s.chunks == nil {
		return
	}
	initFurnaceLookupTables()
	curState := s.chunks.GetBlock(x, y, z)
	meta := furnaceBlockMetaTable[curState]
	if meta == 0 {
		return
	}
	if ((meta & furnaceMetaLitBit) != 0) == wantLit {
		return
	}
	if nextState, ok := furnaceStateSetLitFast(curState, wantLit); ok && nextState != curState {
		_, _ = s.chunks.SetBlockWithLight(x, y, z, nextState)
		if s.hasConnectedPlayers() {
			s.broadcastBlockUpdateInDim(world.DimensionOverworld, x, y, z, nextState)
		}
	}
}

// FurnaceComparatorSignal returns the redstone comparator output (0..15) for a
// furnace block entity snapshot.
func FurnaceComparatorSignal(f world.FurnaceBlockEntity) int {
	return CalculateContainerComparatorSignal(f.Items[:])
}

// FurnaceComparatorSignalAt returns the redstone comparator output (0..15) for
// the furnace, blast_furnace, or smoker at (x, y, z).
func (s *Server) FurnaceComparatorSignalAt(x, y, z int) int {
	if s == nil {
		return 0
	}
	slots := s.FurnaceSlots(x, y, z)
	return CalculateContainerComparatorSignal(slots[:])
}

func isFurnaceIdleLocked(f *world.FurnaceBlockEntity) bool {
	return f.LitTimeRemaining <= 0 &&
		f.CookingTimer == 0 &&
		(f.Items[world.FurnaceSlotInput].IsEmpty() || f.Items[world.FurnaceSlotFuel].IsEmpty())
}

// TickFurnaceAt advances the furnace block entity at (x, y, z) by one game tick,
// matching vanilla 26.1.2 AbstractFurnaceBlockEntity.serverTick. It returns true
// if the furnace state, inventory, or lit block state changed.
func (s *Server) TickFurnaceAt(x, y, z int) bool {
	if s == nil {
		return false
	}
	initFurnaceLookupTables()
	resolvedID := ""
	if s.chunks != nil {
		state := s.chunks.GetBlock(x, y, z)
		meta := furnaceBlockMetaTable[state]
		if meta == 0 {
			// If a furnace block was removed from the world, drop its contents.
			s.DropFurnaceContents(x, y, z)
			return false
		}
		resolvedID = furnaceBlockEntityIDs[meta&furnaceMetaKindMask]
	}

	book := DefaultSmeltingBook()
	fs := s.furnaceState()
	fs.mu.Lock()
	f := s.getOrCreateFurnaceWithIDLocked(fs, x, y, z, resolvedID)
	changed, slotsChanged, litChanged, isLit := stepFurnaceTickLocked(f, book)
	litRem, litTotal, cookTimer, cookTotal := f.LitTimeRemaining, f.LitTotalTime, f.CookingTimer, f.CookingTotalTime
	fs.mu.Unlock()

	if !changed && !slotsChanged && !litChanged {
		return false
	}

	hasPlayers := s.hasConnectedPlayers()
	if litChanged && s.chunks != nil {
		curState := s.chunks.GetBlock(x, y, z)
		if newState, ok := furnaceStateSetLitFast(curState, isLit); ok && newState != curState {
			if valid, lightChunks := s.chunks.SetBlockWithLight(x, y, z, newState); valid && hasPlayers {
				s.broadcastBlockAndLightUpdate(x, y, z, newState, lightChunks)
			}
		}
	}

	if slotsChanged {
		cache := s.furnaceOverworldCache(fs)
		s.updateHopperComparatorsAndBroadcastWithCache(world.DimensionOverworld, cache, x, y, z, nil)
	}
	if (slotsChanged || litChanged) && s.chunks != nil && s.chunks.Store() != nil {
		s.persistChunkFurnaces(int32(x>>4), int32(z>>4))
	}
	if hasPlayers {
		s.broadcastFurnaceProgressValuesToViewers(x, y, z, slotsChanged, litRem, litTotal, cookTimer, cookTotal)
	}
	return changed
}

// TickFurnaces advances all tracked furnace block entities by one game tick and
// returns the number of furnaces whose state changed.
func (s *Server) TickFurnaces() int {
	if s == nil {
		return 0
	}
	initFurnaceLookupTables()
	book := DefaultSmeltingBook()
	fs := s.furnaceState()
	ctx := acquireFurnaceTickContext()
	defer releaseFurnaceTickContext(ctx)

	chunks := s.chunks
	hasBackingStore := chunks != nil && chunks.Store() != nil
	changedCount := 0

	fs.mu.Lock()
	if !fs.loadedStore {
		s.ensureFurnacesLoadedLocked(fs)
	}
	if len(fs.furnaces) == 0 {
		fs.mu.Unlock()
		return 0
	}
	if fs.cachedGen != fs.entriesGen || len(fs.cachedEntries) != len(fs.furnaces) {
		fs.rebuildCachedEntriesLocked()
	}

	for _, entry := range fs.cachedEntries {
		f := entry.f
		if f == nil || isFurnaceIdleLocked(f) {
			continue
		}
		k := entry.key
		if chunks != nil {
			st := chunks.GetBlock(k.x, k.y, k.z)
			meta := furnaceBlockMetaTable[st]
			if meta == 0 {
				ctx.removed = append(ctx.removed, k)
				continue
			}
			f.ID = furnaceBlockEntityIDs[meta&furnaceMetaKindMask]
		}
		changed, slotsChanged, litChanged, isLit := stepFurnaceTickLocked(f, book)
		if changed {
			changedCount++
		}
		if litChanged && chunks != nil {
			ctx.litUpdates = append(ctx.litUpdates, furnaceLitUpdate{
				x: k.x, y: k.y, z: k.z,
				isLit: isLit,
			})
		}
		if slotsChanged {
			ctx.compUpdates = append(ctx.compUpdates, k)
		}
		if (slotsChanged || litChanged) && hasBackingStore {
			ctx.addDirtyChunk(int32(k.x>>4), int32(k.z>>4))
		}
		if changed || slotsChanged {
			ctx.viewerUpdates = append(ctx.viewerUpdates, furnaceViewerUpdate{
				x: k.x, y: k.y, z: k.z,
				slotsChanged: slotsChanged,
				litRem:       f.LitTimeRemaining,
				litTotal:     f.LitTotalTime,
				cookTimer:    f.CookingTimer,
				cookTotal:    f.CookingTotalTime,
			})
		}
	}
	fs.mu.Unlock()

	if len(ctx.removed) == 0 && len(ctx.litUpdates) == 0 && len(ctx.compUpdates) == 0 &&
		len(ctx.dirtyChunks) == 0 && len(ctx.viewerUpdates) == 0 {
		return changedCount
	}

	for _, k := range ctx.removed {
		s.DropFurnaceContents(k.x, k.y, k.z)
	}

	hasPlayers := false
	if len(ctx.litUpdates) > 0 || len(ctx.viewerUpdates) > 0 {
		hasPlayers = s.hasConnectedPlayers()
	}

	if len(ctx.litUpdates) > 0 && chunks != nil {
		for _, lu := range ctx.litUpdates {
			curState := chunks.GetBlock(lu.x, lu.y, lu.z)
			if newState, ok := furnaceStateSetLitFast(curState, lu.isLit); ok && newState != curState {
				if valid, lightChunks := chunks.SetBlockWithLight(lu.x, lu.y, lu.z, newState); valid && hasPlayers {
					ctx.blockChanges = append(ctx.blockChanges, world.BlockChange{
						Pos:      world.BlockPos{X: lu.x, Y: lu.y, Z: lu.z},
						NewState: newState,
					})
					for _, lc := range lightChunks {
						ctx.addLightChunk(lc)
					}
				}
			}
		}
		if hasPlayers && (len(ctx.blockChanges) > 0 || len(ctx.lightChunks) > 0) {
			s.broadcastDimensionBlockChanges(world.DimensionOverworld, chunks, ctx.blockChanges, ctx.lightChunks)
		}
	}

	if len(ctx.compUpdates) > 0 {
		cache := s.furnaceOverworldCache(fs)
		for _, k := range ctx.compUpdates {
			s.updateHopperComparatorsAndBroadcastWithCache(world.DimensionOverworld, cache, k.x, k.y, k.z, nil)
		}
	}

	for _, ck := range ctx.dirtyChunks {
		s.persistChunkFurnaces(ck[0], ck[1])
	}

	if hasPlayers && len(ctx.viewerUpdates) > 0 {
		s.playersMu.RLock()
		for _, sess := range s.players {
			ctx.sessions = append(ctx.sessions, sess)
		}
		s.playersMu.RUnlock()

		for _, sess := range ctx.sessions {
			if cid, key, ok := openFurnaceForSession(sess); ok {
				ctx.activeViewers = append(ctx.activeViewers, activeFurnaceViewer{
					sess:        sess,
					containerID: cid,
					key:         key,
				})
			}
		}
		if len(ctx.activeViewers) > 0 {
			for _, vu := range ctx.viewerUpdates {
				vKey := furnaceKey{vu.x, vu.y, vu.z}
				for _, av := range ctx.activeViewers {
					if av.key != vKey {
						continue
					}
					if vu.slotsChanged {
						_ = s.syncOpenContainer(av.sess)
					} else {
						_ = sendFurnaceDataPropertyValues(av.sess, av.containerID, vu.litRem, vu.litTotal, vu.cookTimer, vu.cookTotal)
					}
				}
			}
		}
	}

	return changedCount
}

// StartFurnaceTicker runs a 20 TPS (50ms) background goroutine ticking all
// furnaces until ctx is cancelled or the server stops, then flushes furnace block entities.
func (s *Server) StartFurnaceTicker(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	if s == nil {
		close(done)
		return done
	}
	stopCh := s.StopCh()
	var ctxDone <-chan struct{}
	if ctx != nil {
		ctxDone = ctx.Done()
	}
	go func() {
		defer close(done)
		select {
		case <-ctxDone:
			if !s.closed.Load() {
				_ = s.SaveFurnaces()
			}
			return
		case <-stopCh:
			if !s.closed.Load() {
				_ = s.SaveFurnaces()
			}
			return
		default:
		}
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctxDone:
				if !s.closed.Load() {
					_ = s.SaveFurnaces()
				}
				return
			case <-stopCh:
				if !s.closed.Load() {
					_ = s.SaveFurnaces()
				}
				return
			case <-ticker.C:
				if s.closed.Load() {
					return
				}
				s.TickFurnaces()
			}
		}
	}()
	return done
}

func stepFurnaceTickLocked(f *world.FurnaceBlockEntity, book *SmeltingBook) (changed, slotsChanged, litChanged, isLit bool) {
	wasLit := f.LitTimeRemaining > 0
	if f.LitTimeRemaining > 0 {
		f.LitTimeRemaining--
		changed = true
	}
	isLit = f.LitTimeRemaining > 0

	input := f.Items[world.FurnaceSlotInput]
	fuel := f.Items[world.FurnaceSlotFuel]
	hasInput := !input.IsEmpty()
	hasFuel := !fuel.IsEmpty()

	if isLit || (hasFuel && hasInput) {
		typeIdx := furnaceRecipeTypeIndex(f.ID)
		var rec *SmeltingRecipe
		if hasInput {
			rec, _ = book.matchByTypeIndex(typeIdx, input)
		}
		if rec != nil && canFurnaceBurnOutput(f.Items[world.FurnaceSlotOutput], rec.Result) {
			if !isLit {
				burnDur := book.furnaceFuelBurnDurationByType(typeIdx, fuel)
				f.LitTimeRemaining = burnDur
				f.LitTotalTime = burnDur
				if burnDur > 0 {
					isLit = true
					changed = true
					slotsChanged = true
					consumeFurnaceFuel(&f.Items, book)
				}
			}
			if isLit {
				if f.CookingTotalTime <= 0 {
					f.CookingTotalTime = rec.CookingTime
				}
				f.CookingTimer++
				changed = true
				if f.CookingTimer >= f.CookingTotalTime {
					f.CookingTimer = 0
					f.CookingTotalTime = rec.CookingTime
					completeFurnaceBurn(&f.Items, rec.Result, book)
					if f.RecipesUsed == nil {
						f.RecipesUsed = make(map[string]int32)
					}
					f.RecipesUsed[rec.Name]++
					slotsChanged = true
				}
			} else if f.CookingTimer != 0 {
				f.CookingTimer = 0
				changed = true
			}
		} else if f.CookingTimer != 0 {
			f.CookingTimer = 0
			changed = true
		}
	} else if !isLit && f.CookingTimer > 0 {
		// Cool down by 2 ticks per tick when fuel runs out mid-smelt.
		next := f.CookingTimer - 2
		if next < 0 {
			next = 0
		}
		if f.CookingTotalTime > 0 && next > f.CookingTotalTime {
			next = f.CookingTotalTime
		}
		f.CookingTimer = next
		changed = true
	}

	litChanged = wasLit != isLit
	if litChanged {
		changed = true
	}
	return changed, slotsChanged, litChanged, isLit
}

func furnaceStackWithCount(stack world.ItemStack, count int32) world.ItemStack {
	if count <= 0 {
		return world.ItemStack{}
	}
	if stack.ItemID > 0 && stack.ID != "" {
		return world.ItemStack{ItemID: stack.ItemID, ID: stack.ID, Count: count}
	}
	return world.NewItemStack(stack.ResolvedItemID(), count)
}

func canFurnaceBurnOutput(currentOutput, recipeResult world.ItemStack) bool {
	if recipeResult.IsEmpty() {
		return false
	}
	if currentOutput.IsEmpty() {
		return true
	}
	if currentOutput.ItemID > 0 && recipeResult.ItemID > 0 {
		if currentOutput.ItemID != recipeResult.ItemID {
			return false
		}
	} else if currentOutput.ResolvedItemID() != recipeResult.ResolvedItemID() {
		return false
	}
	return currentOutput.Count+recipeResult.Count <= MaxItemStackSize
}

func consumeFurnaceFuel(items *[FurnaceSlotCount]world.ItemStack, book *SmeltingBook) {
	fuel := items[world.FurnaceSlotFuel]
	if fuel.IsEmpty() {
		return
	}
	wasLavaBucket := book.isLavaBucket(fuel)
	rem := fuel.Count - 1
	if rem <= 0 {
		if wasLavaBucket {
			if book != nil && !book.bucketStack.IsEmpty() {
				items[world.FurnaceSlotFuel] = book.bucketStack
			} else {
				items[world.FurnaceSlotFuel] = world.NewNamedItemStack("minecraft:bucket", 1)
			}
		} else {
			items[world.FurnaceSlotFuel] = world.ItemStack{}
		}
	} else {
		items[world.FurnaceSlotFuel] = furnaceStackWithCount(fuel, rem)
	}
}

func completeFurnaceBurn(items *[FurnaceSlotCount]world.ItemStack, result world.ItemStack, book *SmeltingBook) {
	input := items[world.FurnaceSlotInput]
	out := items[world.FurnaceSlotOutput]
	if out.IsEmpty() {
		items[world.FurnaceSlotOutput] = furnaceStackWithCount(result, result.Count)
	} else {
		items[world.FurnaceSlotOutput] = furnaceStackWithCount(out, out.Count+result.Count)
	}

	// Vanilla wet_sponge -> sponge special case: fills an empty bucket in the fuel slot with water.
	if book.isWetSponge(input) &&
		items[world.FurnaceSlotFuel].Count == 1 &&
		book.isBucket(items[world.FurnaceSlotFuel]) {
		if book != nil && !book.waterBucketStack.IsEmpty() {
			items[world.FurnaceSlotFuel] = book.waterBucketStack
		} else {
			items[world.FurnaceSlotFuel] = world.NewNamedItemStack("minecraft:water_bucket", 1)
		}
	}

	rem := input.Count - 1
	if rem <= 0 {
		items[world.FurnaceSlotInput] = world.ItemStack{}
	} else {
		items[world.FurnaceSlotInput] = furnaceStackWithCount(input, rem)
	}
}
