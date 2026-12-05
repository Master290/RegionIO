package server

import (
	"errors"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Furnace ContainerData property indices in ClientboundContainerSetDataPacket (0x13),
// matching vanilla AbstractFurnaceBlockEntity.dataAccess.
const (
	FurnaceDataLitTimeRemaining int16 = 0
	FurnaceDataLitTotalTime     int16 = 1
	FurnaceDataCookingTimer     int16 = 2
	FurnaceDataCookingTotalTime int16 = 3
)

func isFurnaceMenuType(menuType int32) bool {
	return menuType == MenuTypeFurnace || menuType == MenuTypeBlastFurnace || menuType == MenuTypeSmoker
}

// OpenFurnace opens the furnace, blast furnace, or smoker screen at (x, y, z)
// in session's current dimension and sends open_screen, container_set_content,
// and the four container_set_data progress properties.
func (s *Server) OpenFurnace(session *PlayerSession, x, y, z int) (int32, error) {
	dim := world.DimensionOverworld
	if session != nil {
		dim = session.Dimension()
	}
	return s.OpenFurnaceInDim(session, dim, x, y, z)
}

// OpenFurnaceInDim opens the furnace, blast furnace, or smoker screen at
// (x, y, z) in dim for session.
func (s *Server) OpenFurnaceInDim(session *PlayerSession, dim string, x, y, z int) (int32, error) {
	if s == nil || session == nil {
		return 0, errors.New("server: nil session")
	}
	_ = s.CloseContainer(session, 0, false)

	normDim := normalizeFurnaceDim(dim)
	menuType := MenuTypeFurnace
	blockEntityID := "minecraft:furnace"
	title := "Furnace"
	if cache := s.DimensionChunks(normDim); cache != nil {
		if mt, id, t, ok := FurnaceMenuInfo(cache.GetBlock(x, y, z)); ok {
			menuType, blockEntityID, title = mt, id, t
		}
	}

	fs := s.furnaceState()
	_ = s.furnaceDimCache(fs, normDim)
	resolvedID := s.resolveFurnaceIDInDim(normDim, x, y, z, blockEntityID)
	fs.mu.Lock()
	f := s.getOrCreateFurnaceWithIDLockedInDim(fs, normDim, x, y, z, resolvedID)
	menuType, title = furnaceMenuAndTitleForID(f.ID)
	if f.CustomName != "" {
		title = f.CustomName
	}
	fs.mu.Unlock()

	tr := getContainerTracker(session)
	tr.mu.Lock()
	tr.nextWindow = (tr.nextWindow % 100) + 1
	cid := tr.nextWindow
	tr.open = &OpenContainerState{
		ContainerID: cid,
		MenuType:    menuType,
		Dimension:   normDim,
		BlockX:      x,
		BlockY:      y,
		BlockZ:      z,
	}
	carried := tr.carried
	tr.mu.Unlock()

	if session.send != nil {
		if err := session.send(protocol.PlayOpenScreen, EncodeOpenScreen(cid, menuType, title)); err != nil {
			return cid, err
		}
		slots := s.buildFurnaceMenuSlotsInDim(session, normDim, x, y, z)
		stateID := session.NextContainerStateID()
		if err := session.send(protocol.PlayContainerSetContent, EncodeContainerContent(cid, stateID, slots, carried)); err != nil {
			return cid, err
		}
		if err := s.sendFurnaceDataPropertiesInDim(session, cid, normDim, x, y, z); err != nil {
			return cid, err
		}
	}
	return cid, nil
}

func (s *Server) buildFurnaceMenuSlots(session *PlayerSession, x, y, z int) []world.ItemStack {
	return s.buildFurnaceMenuSlotsInDim(session, world.DimensionOverworld, x, y, z)
}

func (s *Server) buildFurnaceMenuSlotsInDim(session *PlayerSession, dim string, x, y, z int) []world.ItemStack {
	furnaceSlots := s.FurnaceSlotsInDim(dim, x, y, z)
	inv := session.Inventory()
	slots := make([]world.ItemStack, FurnaceMenuSlotCount)
	copy(slots[0:3], furnaceSlots[:])
	copy(slots[3:30], inv[9:36])
	copy(slots[30:39], inv[36:45])
	return slots
}

func (s *Server) sendFurnaceDataProperties(session *PlayerSession, containerID int32, x, y, z int) error {
	return s.sendFurnaceDataPropertiesInDim(session, containerID, world.DimensionOverworld, x, y, z)
}

func (s *Server) sendFurnaceDataPropertiesInDim(session *PlayerSession, containerID int32, dim string, x, y, z int) error {
	if session == nil || session.send == nil {
		return nil
	}
	normDim := normalizeFurnaceDim(dim)
	var litRem, litTotal, cookTimer, cookTotal int16
	if s != nil {
		fs := s.furnaceState()
		fs.mu.Lock()
		s.ensureChunkFurnacesLoadedLockedInDim(fs, normDim, int32(x>>4), int32(z>>4))
		if f := fs.furnaces[furnaceKey{dim: normDim, x: x, y: y, z: z}]; f != nil {
			litRem = f.LitTimeRemaining
			litTotal = f.LitTotalTime
			cookTimer = f.CookingTimer
			cookTotal = f.CookingTotalTime
		}
		fs.mu.Unlock()
	}
	return sendFurnaceDataPropertyValues(session, containerID, litRem, litTotal, cookTimer, cookTotal)
}

func openFurnaceForSession(sess *PlayerSession) (containerID int32, key furnaceKey, ok bool) {
	if sess == nil {
		return 0, furnaceKey{}, false
	}
	v, loaded := playerContainers.Load(sess)
	if !loaded {
		return 0, furnaceKey{}, false
	}
	tr := v.(*playerContainerTracker)
	tr.mu.Lock()
	open := tr.open
	if open != nil && isFurnaceMenuType(open.MenuType) {
		containerID = open.ContainerID
		key = furnaceKey{dim: normalizeFurnaceDim(open.Dimension), x: open.BlockX, y: open.BlockY, z: open.BlockZ}
		ok = true
	}
	tr.mu.Unlock()
	return containerID, key, ok
}

func sendFurnaceDataPropertyValues(session *PlayerSession, containerID int32, litRem, litTotal, cookTimer, cookTotal int16) error {
	if session == nil || session.send == nil {
		return nil
	}
	if containerID >= 0 && containerID < 128 {
		cid := byte(containerID)
		buf := make([]byte, 20)
		// Property 0: LitTimeRemaining
		buf[0] = cid
		buf[1] = byte(uint16(FurnaceDataLitTimeRemaining) >> 8)
		buf[2] = byte(uint16(FurnaceDataLitTimeRemaining))
		buf[3] = byte(uint16(litRem) >> 8)
		buf[4] = byte(uint16(litRem))
		// Property 1: LitTotalTime
		buf[5] = cid
		buf[6] = byte(uint16(FurnaceDataLitTotalTime) >> 8)
		buf[7] = byte(uint16(FurnaceDataLitTotalTime))
		buf[8] = byte(uint16(litTotal) >> 8)
		buf[9] = byte(uint16(litTotal))
		// Property 2: CookingTimer
		buf[10] = cid
		buf[11] = byte(uint16(FurnaceDataCookingTimer) >> 8)
		buf[12] = byte(uint16(FurnaceDataCookingTimer))
		buf[13] = byte(uint16(cookTimer) >> 8)
		buf[14] = byte(uint16(cookTimer))
		// Property 3: CookingTotalTime
		buf[15] = cid
		buf[16] = byte(uint16(FurnaceDataCookingTotalTime) >> 8)
		buf[17] = byte(uint16(FurnaceDataCookingTotalTime))
		buf[18] = byte(uint16(cookTotal) >> 8)
		buf[19] = byte(uint16(cookTotal))

		if err := session.send(protocol.PlayContainerSetData, buf[0:5:5]); err != nil {
			return err
		}
		if err := session.send(protocol.PlayContainerSetData, buf[5:10:10]); err != nil {
			return err
		}
		if err := session.send(protocol.PlayContainerSetData, buf[10:15:15]); err != nil {
			return err
		}
		return session.send(protocol.PlayContainerSetData, buf[15:20:20])
	}
	props := [4]struct {
		id  int16
		val int16
	}{
		{FurnaceDataLitTimeRemaining, litRem},
		{FurnaceDataLitTotalTime, litTotal},
		{FurnaceDataCookingTimer, cookTimer},
		{FurnaceDataCookingTotalTime, cookTotal},
	}
	for _, p := range props {
		if err := session.send(protocol.PlayContainerSetData, EncodeContainerSetData(containerID, p.id, p.val)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) applyFurnaceClickLocked(session *PlayerSession, tr *playerContainerTracker, menuType int32, bx, by, bz, slot int, button int8, mode int32) {
	dim := world.DimensionOverworld
	if tr != nil && tr.open != nil && tr.open.Dimension != "" {
		dim = tr.open.Dimension
	}
	s.applyFurnaceClickLockedInDim(session, tr, dim, menuType, bx, by, bz, slot, button, mode)
}

func (s *Server) applyFurnaceClickLockedInDim(session *PlayerSession, tr *playerContainerTracker, dim string, menuType int32, bx, by, bz, slot int, button int8, mode int32) {
	if slot < 0 || slot >= FurnaceMenuSlotCount {
		return
	}
	normDim := normalizeFurnaceDim(dim)
	slots := s.buildFurnaceMenuSlotsInDim(session, normDim, bx, by, bz)
	prevOutput := slots[world.FurnaceSlotOutput]
	prevOutputCount := prevOutput.Count
	furnaceID := s.resolveFurnaceIDInDim(normDim, bx, by, bz, furnaceIDForMenuType(menuType))

	switch mode {
	case ContainerInputPickup:
		switch slot {
		case world.FurnaceSlotOutput:
			// FurnaceResultSlot: players can only take items out, never place into slot 2.
			if !slots[slot].IsEmpty() {
				if tr.carried.IsEmpty() {
					if button == 1 {
						take := (slots[slot].Count + 1) / 2
						leave := slots[slot].Count - take
						tr.carried = world.NewItemStack(slots[slot].ResolvedItemID(), take)
						if leave <= 0 {
							slots[slot] = world.ItemStack{}
						} else {
							slots[slot] = world.NewItemStack(slots[slot].ResolvedItemID(), leave)
						}
					} else {
						tr.carried = slots[slot]
						slots[slot] = world.ItemStack{}
					}
				} else if tr.carried.ResolvedItemID() == slots[slot].ResolvedItemID() {
					space := MaxItemStackSize - tr.carried.Count
					if space > 0 {
						take := slots[slot].Count
						if take > space {
							take = space
						}
						tr.carried = world.NewItemStack(tr.carried.ResolvedItemID(), tr.carried.Count+take)
						rem := slots[slot].Count - take
						if rem <= 0 {
							slots[slot] = world.ItemStack{}
						} else {
							slots[slot] = world.NewItemStack(slots[slot].ResolvedItemID(), rem)
						}
					}
				}
			}
		case world.FurnaceSlotFuel:
			// FurnaceFuelSlot: taking out is always allowed; placing requires fuel or empty bucket.
			if tr.carried.IsEmpty() || CanPlaceInFurnaceFuelSlot(tr.carried) {
				if !tr.carried.IsEmpty() && tr.carried.ResolvedID() == "minecraft:bucket" && !slots[slot].IsEmpty() {
					break
				}
				slots[slot], tr.carried = applyPickupSlot(slots[slot], tr.carried, button)
			}
		default:
			slots[slot], tr.carried = applyPickupSlot(slots[slot], tr.carried, button)
		}

	case ContainerInputQuickMove:
		if slot < FurnaceSlotCount {
			// Furnace slot (0..2) -> Player inventory (prefer hotbar 30..38, then main 3..29).
			slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 30, 39)
			slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 3, 30)
		} else {
			// Player inventory (3..38) -> Furnace input (0), fuel (1), or toggle main/hotbar.
			clicked := slots[slot]
			if !clicked.IsEmpty() {
				if _, canSmelt := MatchSmeltingRecipe(furnaceID, clicked); canSmelt {
					slots[slot] = mergeIntoSlotSlice(slots, clicked, 0, 1)
				} else if CanPlaceInFurnaceFuelSlot(clicked) {
					slots[slot] = mergeIntoSlotSlice(slots, clicked, 1, 2)
				} else if slot >= 3 && slot < 30 {
					slots[slot] = mergeIntoSlotSlice(slots, clicked, 30, 39)
				} else if slot >= 30 && slot < 39 {
					slots[slot] = mergeIntoSlotSlice(slots, clicked, 3, 30)
				}
			}
		}

	case ContainerInputSwap:
		if slot != world.FurnaceSlotOutput {
			if button >= 0 && button < 9 {
				hotbarIdx := 30 + int(button)
				if slot == world.FurnaceSlotFuel && !slots[hotbarIdx].IsEmpty() && !CanPlaceInFurnaceFuelSlot(slots[hotbarIdx]) {
					break
				}
				slots[slot], slots[hotbarIdx] = slots[hotbarIdx], slots[slot]
			} else if button == 40 {
				offStack := session.InventorySlot(OffHandContainerSlot)
				if slot == world.FurnaceSlotFuel && !offStack.IsEmpty() && !CanPlaceInFurnaceFuelSlot(offStack) {
					break
				}
				slots[slot], offStack = offStack, slots[slot]
				session.SetInventorySlot(OffHandContainerSlot, offStack)
			}
		}

	case ContainerInputClone:
		if session.Snapshot().GameMode == GameModeCreative && tr.carried.IsEmpty() && !slots[slot].IsEmpty() {
			tr.carried = world.NewItemStack(slots[slot].ResolvedItemID(), MaxItemStackSize)
		}

	case ContainerInputThrow:
		if !slots[slot].IsEmpty() {
			dropCount := int32(1)
			if button == 1 {
				dropCount = slots[slot].Count
			}
			dropStack := world.NewItemStack(slots[slot].ResolvedItemID(), dropCount)
			rem := slots[slot].Count - dropCount
			if rem <= 0 {
				slots[slot] = world.ItemStack{}
			} else {
				slots[slot] = world.NewItemStack(slots[slot].ResolvedItemID(), rem)
			}
			snap := session.Snapshot()
			_, _ = s.SpawnItemEntityInDimension(normDim, snap.X, snap.Y+0.5, snap.Z, dropStack)
		}
	}

	s.setFurnaceSlotsBatchInDim(normDim, bx, by, bz, [FurnaceSlotCount]world.ItemStack{slots[0], slots[1], slots[2]})
	if slots[world.FurnaceSlotOutput].Count < prevOutputCount {
		if xp := s.AwardFurnaceExperienceInDim(normDim, bx, by, bz); xp > 0 && session != nil {
			_ = s.AddPlayerExperience(session, int32(xp))
		}
		s.TriggerItemSmelted(session, prevOutput)
	}
	for i := 0; i < 27; i++ {
		session.SetInventorySlot(9+i, slots[3+i])
	}
	for i := 0; i < 9; i++ {
		session.SetInventorySlot(36+i, slots[30+i])
	}
}

func (s *Server) syncFurnaceViewers(actor *PlayerSession, bx, by, bz int) error {
	return s.syncFurnaceViewersInDim(actor, world.DimensionOverworld, bx, by, bz)
}

func (s *Server) syncFurnaceViewersInDim(actor *PlayerSession, dim string, bx, by, bz int) error {
	if !s.hasConnectedPlayers() {
		return nil
	}
	s.playersMu.RLock()
	sessions := make([]*PlayerSession, 0, len(s.players))
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	targetKey := furnaceKey{dim: normalizeFurnaceDim(dim), x: bx, y: by, z: bz}
	var firstErr error
	for _, sess := range sessions {
		if _, key, ok := openFurnaceForSession(sess); (ok && key == targetKey) || sess == actor {
			if err := s.syncOpenContainer(sess); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func (s *Server) broadcastFurnaceProgressValuesToViewers(bx, by, bz int, slotsChanged bool, litRem, litTotal, cookTimer, cookTotal int16) {
	s.broadcastFurnaceProgressValuesToViewersInDim(world.DimensionOverworld, bx, by, bz, slotsChanged, litRem, litTotal, cookTimer, cookTotal)
}

func (s *Server) broadcastFurnaceProgressValuesToViewersInDim(dim string, bx, by, bz int, slotsChanged bool, litRem, litTotal, cookTimer, cookTotal int16) {
	s.playersMu.RLock()
	n := len(s.players)
	if n == 0 {
		s.playersMu.RUnlock()
		return
	}
	var stackSessions [8]*PlayerSession
	sessions := stackSessions[:0]
	if n > len(stackSessions) {
		sessions = make([]*PlayerSession, 0, n)
	}
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	targetKey := furnaceKey{dim: normalizeFurnaceDim(dim), x: bx, y: by, z: bz}
	for _, sess := range sessions {
		cid, key, ok := openFurnaceForSession(sess)
		if !ok || key != targetKey {
			continue
		}
		if slotsChanged {
			_ = s.syncOpenContainer(sess)
		} else {
			_ = sendFurnaceDataPropertyValues(sess, cid, litRem, litTotal, cookTimer, cookTotal)
		}
	}
}

func (s *Server) persistChunkFurnaces(cx, cz int32) {
	_ = s.SaveChunkFurnacesInDim(world.DimensionOverworld, cx, cz)
}

func (s *Server) persistChunkFurnacesInDim(dim string, cx, cz int32) {
	_ = s.SaveChunkFurnacesInDim(dim, cx, cz)
}

// SaveChunkFurnaces persists all Overworld furnace block entities in chunk
// (cx, cz) into the chunk's `block_entities` NBT list.
func (s *Server) SaveChunkFurnaces(cx, cz int32) error {
	return s.SaveChunkFurnacesInDim(world.DimensionOverworld, cx, cz)
}

// SaveChunkFurnacesInDim persists all furnace block entities in chunk (cx, cz)
// of dim into the chunk's `block_entities` NBT list.
func (s *Server) SaveChunkFurnacesInDim(dim string, cx, cz int32) error {
	if s == nil {
		return nil
	}
	normDim := normalizeFurnaceDim(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return nil
	}
	fs := s.furnaceState()
	fs.mu.Lock()
	s.ensureChunkFurnacesLoadedLockedInDim(fs, normDim, cx, cz)
	list := s.collectChunkFurnacesLockedInDim(fs, normDim, cx, cz)
	fs.mu.Unlock()
	return cache.SaveChunkFurnaces(cx, cz, list)
}

// SaveFurnaces flushes all chunks containing furnace block entities across all
// dimensions to the underlying world store.
func (s *Server) SaveFurnaces() error {
	if s == nil {
		return nil
	}
	fs := s.furnaceState()
	fs.mu.Lock()
	s.ensureFurnacesLoadedLocked(fs)
	byChunk := make(map[furnaceChunkKey][]world.FurnaceBlockEntity)
	for ck := range fs.loadedChunk {
		byChunk[ck] = nil
	}
	for key, f := range fs.furnaces {
		if f == nil {
			continue
		}
		ck := furnaceChunkKey{dim: key.dim, cx: int32(key.x >> 4), cz: int32(key.z >> 4)}
		byChunk[ck] = append(byChunk[ck], f.Clone())
	}
	fs.mu.Unlock()

	var firstErr error
	for ck, list := range byChunk {
		cache := s.DimensionChunks(ck.dim)
		if cache == nil {
			continue
		}
		if err := cache.SaveChunkFurnaces(ck.cx, ck.cz, list); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// LoadFurnaces loads all persisted furnace block entities from disk across all
// dimensions and synchronizes their `lit` block states, cooking total times,
// and comparators.
func (s *Server) LoadFurnaces() error {
	if s == nil {
		return nil
	}
	s.BindNoteBlockAndJukeboxRedstone(world.DimensionOverworld)
	fs := s.furnaceState()
	fs.mu.Lock()
	fs.loadedStore = false
	s.ensureFurnacesLoadedLocked(fs)
	type loadedFurnace struct {
		dim string
		f   world.FurnaceBlockEntity
	}
	var loaded []loadedFurnace
	for k, f := range fs.furnaces {
		if f == nil {
			continue
		}
		if f.CookingTotalTime <= 0 && !f.Items[world.FurnaceSlotInput].IsEmpty() {
			if rec, ok := MatchSmeltingRecipe(f.ID, f.Items[world.FurnaceSlotInput]); ok {
				f.CookingTotalTime = rec.CookingTime
			}
		}
		loaded = append(loaded, loadedFurnace{dim: k.dim, f: f.Clone()})
	}
	fs.mu.Unlock()

	for _, lf := range loaded {
		_ = s.furnaceDimCache(fs, lf.dim)
		s.syncFurnaceLitBlockStateInDim(lf.dim, lf.f.X, lf.f.Y, lf.f.Z, lf.f.LitTimeRemaining > 0)
		s.updateHopperComparatorsAndBroadcast(lf.dim, lf.f.X, lf.f.Y, lf.f.Z)
	}
	return nil
}

// UnloadChunkFurnaces persists and removes all Overworld furnace block entities
// in chunk (cx, cz) from runtime memory when the chunk is unloaded.
func (s *Server) UnloadChunkFurnaces(cx, cz int32) error {
	return s.UnloadChunkFurnacesInDim(world.DimensionOverworld, cx, cz)
}

// UnloadChunkFurnacesInDim persists and removes all furnace block entities in
// chunk (cx, cz) of dim from runtime memory when the chunk is unloaded.
func (s *Server) UnloadChunkFurnacesInDim(dim string, cx, cz int32) error {
	if s == nil {
		return nil
	}
	normDim := normalizeFurnaceDim(dim)
	fs := s.furnaceState()
	fs.mu.Lock()
	list := s.collectChunkFurnacesLockedInDim(fs, normDim, cx, cz)
	for key := range fs.furnaces {
		if key.dim == normDim && int32(key.x>>4) == cx && int32(key.z>>4) == cz {
			delete(fs.furnaces, key)
			fs.entriesGen++
		}
	}
	delete(fs.loadedChunk, furnaceChunkKey{dim: normDim, cx: cx, cz: cz})
	fs.mu.Unlock()

	if cache := s.DimensionChunks(normDim); cache != nil {
		return cache.SaveChunkFurnaces(cx, cz, list)
	}
	return nil
}

// ReloadChunkFurnaces reloads Overworld furnace block entities for chunk
// (cx, cz) from disk and synchronizes their `lit` block states and comparators.
func (s *Server) ReloadChunkFurnaces(cx, cz int32) error {
	return s.ReloadChunkFurnacesInDim(world.DimensionOverworld, cx, cz)
}

// ReloadChunkFurnacesInDim reloads furnace block entities for chunk (cx, cz) of
// dim from disk and synchronizes their `lit` block states and comparators.
func (s *Server) ReloadChunkFurnacesInDim(dim string, cx, cz int32) error {
	if s == nil {
		return nil
	}
	normDim := normalizeFurnaceDim(dim)
	fs := s.furnaceState()
	_ = s.furnaceDimCache(fs, normDim)
	fs.mu.Lock()
	delete(fs.loadedChunk, furnaceChunkKey{dim: normDim, cx: cx, cz: cz})
	s.ensureChunkFurnacesLoadedLockedInDim(fs, normDim, cx, cz)
	var chunkFurnaces []world.FurnaceBlockEntity
	for key, f := range fs.furnaces {
		if key.dim == normDim && int32(key.x>>4) == cx && int32(key.z>>4) == cz && f != nil {
			if f.CookingTotalTime <= 0 && !f.Items[world.FurnaceSlotInput].IsEmpty() {
				if rec, ok := MatchSmeltingRecipe(f.ID, f.Items[world.FurnaceSlotInput]); ok {
					f.CookingTotalTime = rec.CookingTime
				}
			}
			chunkFurnaces = append(chunkFurnaces, f.Clone())
		}
	}
	fs.mu.Unlock()

	for _, f := range chunkFurnaces {
		s.syncFurnaceLitBlockStateInDim(normDim, f.X, f.Y, f.Z, f.LitTimeRemaining > 0)
		s.updateHopperComparatorsAndBroadcast(normDim, f.X, f.Y, f.Z)
	}
	return nil
}

// ChunkFurnaceBlockEntitiesNBT returns vanilla `block_entities` NBT compounds
// for all furnaces, blast furnaces, and smokers in chunk (cx, cz) of dim.
func (s *Server) ChunkFurnaceBlockEntitiesNBT(dim string, cx, cz int32) []*nbt.Compound {
	if s == nil {
		return nil
	}
	normDim := normalizeFurnaceDim(dim)
	fs := s.furnaceState()
	fs.mu.Lock()
	s.ensureChunkFurnacesLoadedLockedInDim(fs, normDim, cx, cz)
	list := s.collectChunkFurnacesLockedInDim(fs, normDim, cx, cz)
	fs.mu.Unlock()

	out := make([]*nbt.Compound, 0, len(list))
	for _, f := range list {
		out = append(out, world.EncodeFurnaceBlockEntityNBT(f))
	}
	return out
}

// LoadChunkFurnaceBlockEntitiesNBT decodes and loads furnace block entities
// from a chunk's `block_entities` NBT list for dim.
func (s *Server) LoadChunkFurnaceBlockEntitiesNBT(dim string, list []*nbt.Compound) int {
	if s == nil || len(list) == 0 {
		return 0
	}
	normDim := normalizeFurnaceDim(dim)
	fs := s.furnaceState()
	_ = s.furnaceDimCache(fs, normDim)
	fs.mu.Lock()
	var loaded []world.FurnaceBlockEntity
	for _, c := range list {
		f, ok := world.DecodeFurnaceBlockEntityNBT(c)
		if !ok {
			continue
		}
		f.ID = s.resolveFurnaceIDInDim(normDim, f.X, f.Y, f.Z, f.ID)
		if f.RecipesUsed == nil {
			f.RecipesUsed = make(map[string]int32)
		}
		if f.CookingTotalTime <= 0 && !f.Items[world.FurnaceSlotInput].IsEmpty() {
			if rec, ok := MatchSmeltingRecipe(f.ID, f.Items[world.FurnaceSlotInput]); ok {
				f.CookingTotalTime = rec.CookingTime
			}
		}
		cp := f.Clone()
		fs.furnaces[furnaceKey{dim: normDim, x: f.X, y: f.Y, z: f.Z}] = &cp
		fs.entriesGen++
		fs.loadedChunk[furnaceChunkKey{dim: normDim, cx: int32(f.X >> 4), cz: int32(f.Z >> 4)}] = true
		loaded = append(loaded, cp)
	}
	fs.mu.Unlock()

	for _, f := range loaded {
		s.syncFurnaceLitBlockStateInDim(normDim, f.X, f.Y, f.Z, f.LitTimeRemaining > 0)
		s.updateHopperComparatorsAndBroadcast(normDim, f.X, f.Y, f.Z)
	}
	return len(loaded)
}
