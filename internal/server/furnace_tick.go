package server

import (
	"context"
	"sync"
	"time"

	"regionio/internal/world"
)

type furnaceLitUpdate struct {
	dim     string
	x, y, z int
	isLit   bool
}

type furnaceViewerUpdate struct {
	dim          string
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
	dirtyChunks   []furnaceChunkKey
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

func (ctx *furnaceTickContext) addDirtyChunk(dim string, cx, cz int32) {
	ck := furnaceChunkKey{dim: dim, cx: cx, cz: cz}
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
	s.syncFurnaceLitBlockStateInDim(world.DimensionOverworld, x, y, z, wantLit)
}

func (s *Server) syncFurnaceLitBlockStateInDim(dim string, x, y, z int, wantLit bool) {
	if s == nil {
		return
	}
	normDim := normalizeFurnaceDim(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return
	}
	initFurnaceLookupTables()
	curState := cache.GetBlock(x, y, z)
	meta := furnaceBlockMetaTable[curState]
	if meta == 0 {
		return
	}
	if ((meta & furnaceMetaLitBit) != 0) == wantLit {
		return
	}
	if nextState, ok := furnaceStateSetLitFast(curState, wantLit); ok && nextState != curState {
		_, _ = cache.SetBlockWithLight(x, y, z, nextState)
		if s.hasConnectedPlayers() {
			s.broadcastBlockUpdateInDim(normDim, x, y, z, nextState)
		}
	}
}

// FurnaceComparatorSignal returns the redstone comparator output (0..15) for a
// furnace block entity snapshot.
func FurnaceComparatorSignal(f world.FurnaceBlockEntity) int {
	return CalculateContainerComparatorSignal(f.Items[:])
}

// FurnaceComparatorSignalAt returns the redstone comparator output (0..15) for
// the Overworld furnace, blast_furnace, or smoker at (x, y, z).
func (s *Server) FurnaceComparatorSignalAt(x, y, z int) int {
	return s.FurnaceComparatorSignalAtInDim(world.DimensionOverworld, x, y, z)
}

// FurnaceComparatorSignalAtInDim returns the redstone comparator output (0..15)
// for the furnace, blast_furnace, or smoker at (x, y, z) in dim.
func (s *Server) FurnaceComparatorSignalAtInDim(dim string, x, y, z int) int {
	if s == nil {
		return 0
	}
	slots := s.FurnaceSlotsInDim(dim, x, y, z)
	return CalculateContainerComparatorSignal(slots[:])
}

func isFurnaceIdleLocked(f *world.FurnaceBlockEntity) bool {
	return f.LitTimeRemaining <= 0 &&
		f.CookingTimer == 0 &&
		(f.Items[world.FurnaceSlotInput].IsEmpty() || f.Items[world.FurnaceSlotFuel].IsEmpty())
}

// TickFurnaceAt advances the Overworld furnace block entity at (x, y, z) by one
// game tick, matching vanilla 26.1.2 AbstractFurnaceBlockEntity.serverTick. It
// returns true if the furnace state, inventory, or lit block state changed.
func (s *Server) TickFurnaceAt(x, y, z int) bool {
	return s.TickFurnaceAtInDim(world.DimensionOverworld, x, y, z)
}

// TickFurnaceAtInDim advances the furnace block entity at (x, y, z) in dim by
// one game tick, matching vanilla 26.1.2 AbstractFurnaceBlockEntity.serverTick.
func (s *Server) TickFurnaceAtInDim(dim string, x, y, z int) bool {
	if s == nil {
		return false
	}
	initFurnaceLookupTables()
	normDim := normalizeFurnaceDim(dim)
	fs := s.furnaceState()
	cache := s.furnaceDimCache(fs, normDim)
	resolvedID := ""
	if cache != nil {
		state := cache.GetBlock(x, y, z)
		meta := furnaceBlockMetaTable[state]
		if meta == 0 {
			// If a furnace block was removed from the world, drop its contents.
			s.DropFurnaceContentsInDim(normDim, x, y, z)
			return false
		}
		resolvedID = furnaceBlockEntityIDs[meta&furnaceMetaKindMask]
	}

	book := DefaultSmeltingBook()
	fs.mu.Lock()
	f := s.getOrCreateFurnaceWithIDLockedInDim(fs, normDim, x, y, z, resolvedID)
	changed, slotsChanged, litChanged, isLit := stepFurnaceTickLocked(f, book)
	litRem, litTotal, cookTimer, cookTotal := f.LitTimeRemaining, f.LitTotalTime, f.CookingTimer, f.CookingTotalTime
	fs.mu.Unlock()

	if !changed && !slotsChanged && !litChanged {
		return false
	}

	hasPlayers := s.hasConnectedPlayers()
	if litChanged && cache != nil {
		curState := cache.GetBlock(x, y, z)
		if newState, ok := furnaceStateSetLitFast(curState, isLit); ok && newState != curState {
			if valid, lightChunks := cache.SetBlockWithLight(x, y, z, newState); valid && hasPlayers {
				s.broadcastDimensionBlockChanges(normDim, cache, []world.BlockChange{{
					Pos:      world.BlockPos{X: x, Y: y, Z: z},
					NewState: newState,
				}}, lightChunks)
			}
		}
	}

	if slotsChanged {
		s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, x, y, z, nil)
	}
	if (slotsChanged || litChanged) && cache != nil && cache.Store() != nil {
		s.persistChunkFurnacesInDim(normDim, int32(x>>4), int32(z>>4))
	}
	if hasPlayers {
		s.broadcastFurnaceProgressValuesToViewersInDim(normDim, x, y, z, slotsChanged, litRem, litTotal, cookTimer, cookTotal)
	}
	return changed
}

// TickFurnaces advances all tracked furnace block entities across all
// dimensions by one game tick and returns the number of furnaces whose state changed.
func (s *Server) TickFurnaces() int {
	if s == nil {
		return 0
	}
	initFurnaceLookupTables()
	book := DefaultSmeltingBook()
	fs := s.furnaceState()
	ctx := acquireFurnaceTickContext()
	defer releaseFurnaceTickContext(ctx)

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

	var curDim string
	var curCache *world.Cache
	var curHasBackingStore bool
	for _, entry := range fs.cachedEntries {
		f := entry.f
		if f == nil || isFurnaceIdleLocked(f) {
			continue
		}
		k := entry.key
		if k.dim != curDim {
			curDim = k.dim
			curCache = s.furnaceDimCacheFast(fs, curDim)
			curHasBackingStore = curCache != nil && curCache.Store() != nil
		}
		if curCache != nil {
			st := curCache.GetBlock(k.x, k.y, k.z)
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
		if litChanged && curCache != nil {
			ctx.litUpdates = append(ctx.litUpdates, furnaceLitUpdate{
				dim: k.dim,
				x:   k.x, y: k.y, z: k.z,
				isLit: isLit,
			})
		}
		if slotsChanged {
			ctx.compUpdates = append(ctx.compUpdates, k)
		}
		if (slotsChanged || litChanged) && curHasBackingStore {
			ctx.addDirtyChunk(k.dim, int32(k.x>>4), int32(k.z>>4))
		}
		if changed || slotsChanged {
			ctx.viewerUpdates = append(ctx.viewerUpdates, furnaceViewerUpdate{
				dim: k.dim,
				x:   k.x, y: k.y, z: k.z,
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
		s.DropFurnaceContentsInDim(k.dim, k.x, k.y, k.z)
	}

	hasPlayers := false
	if len(ctx.litUpdates) > 0 || len(ctx.viewerUpdates) > 0 {
		hasPlayers = s.hasConnectedPlayers()
	}

	if len(ctx.litUpdates) > 0 {
		var luDim string
		var luCache *world.Cache
		for _, lu := range ctx.litUpdates {
			if lu.dim != luDim {
				if hasPlayers && luCache != nil && (len(ctx.blockChanges) > 0 || len(ctx.lightChunks) > 0) {
					s.broadcastDimensionBlockChanges(luDim, luCache, ctx.blockChanges, ctx.lightChunks)
					ctx.blockChanges = ctx.blockChanges[:0]
					ctx.lightChunks = ctx.lightChunks[:0]
				}
				luDim = lu.dim
				luCache = s.furnaceDimCache(fs, luDim)
			}
			if luCache == nil {
				continue
			}
			curState := luCache.GetBlock(lu.x, lu.y, lu.z)
			if newState, ok := furnaceStateSetLitFast(curState, lu.isLit); ok && newState != curState {
				if valid, lightChunks := luCache.SetBlockWithLight(lu.x, lu.y, lu.z, newState); valid && hasPlayers {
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
		if hasPlayers && luCache != nil && (len(ctx.blockChanges) > 0 || len(ctx.lightChunks) > 0) {
			s.broadcastDimensionBlockChanges(luDim, luCache, ctx.blockChanges, ctx.lightChunks)
		}
	}

	if len(ctx.compUpdates) > 0 {
		var compDim string
		var compCache *world.Cache
		for _, k := range ctx.compUpdates {
			if k.dim != compDim {
				compDim = k.dim
				compCache = s.furnaceDimCache(fs, compDim)
			}
			s.updateHopperComparatorsAndBroadcastWithCache(compDim, compCache, k.x, k.y, k.z, nil)
		}
	}

	for _, ck := range ctx.dirtyChunks {
		s.persistChunkFurnacesInDim(ck.dim, ck.cx, ck.cz)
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
				vKey := furnaceKey{dim: vu.dim, x: vu.x, y: vu.y, z: vu.z}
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
			rec, _ = book.MatchByTypeIndex(typeIdx, input)
		}
		if rec != nil && canFurnaceBurnOutput(f.Items[world.FurnaceSlotOutput], rec.Result) {
			if !isLit {
				burnDur := book.FurnaceFuelBurnDurationByType(typeIdx, fuel)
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
	wasLavaBucket := book.IsLavaBucket(fuel)
	rem := fuel.Count - 1
	if rem <= 0 {
		if wasLavaBucket {
			if book != nil && !book.BucketStack().IsEmpty() {
				items[world.FurnaceSlotFuel] = book.BucketStack()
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
	if book.IsWetSponge(input) &&
		items[world.FurnaceSlotFuel].Count == 1 &&
		book.IsBucket(items[world.FurnaceSlotFuel]) {
		if book != nil && !book.WaterBucketStack().IsEmpty() {
			items[world.FurnaceSlotFuel] = book.WaterBucketStack()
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
