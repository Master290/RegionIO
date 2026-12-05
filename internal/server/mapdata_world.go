package server

import (
	"math"
	"strings"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
	"regionio/internal/worldgen"
)

// --- Using an Empty Map (minecraft:map -> minecraft:filled_map) ---

// UseEmptyMap handles right-clicking (use_item) with a minecraft:map in hand:
// creates a new filled_map centered on the player's grid sector, consumes 1 empty map
// in survival/adventure mode, places the filled_map into the player's hand or inventory,
// scans the surrounding terrain colors, and sends ClientboundMapItemDataPacket (0x32).
func (s *Server) UseEmptyMap(session *PlayerSession, hand int32) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	slot, held := session.handSlotAndStack(hand)
	if held.IsEmpty() || held.ResolvedID() != EmptyMapItemID {
		return false
	}

	snap := session.Snapshot()
	data, filledStack := s.CreateNewMap(snap.X, snap.Z, MapMinScale, true, false, snap.Dimension)

	// Immediately scan terrain around the player and update player icon.
	s.UpdateMapTerrainForPlayer(session, data)
	s.refreshMapDecorations(data)

	targetSlot := slot
	if snap.GameMode != GameModeCreative {
		rem := held.Count - 1
		if rem <= 0 {
			session.SetInventorySlot(slot, filledStack)
			SetSlotMapID(session, slot, data.MapID)
		} else {
			session.SetInventorySlot(slot, world.NewItemStack(held.ResolvedItemID(), rem))
			targetSlot = s.giveFilledMapToPlayer(session, filledStack, data.MapID, snap)
		}
	} else {
		// In Creative mode, if the player doesn't already hold a filled_map, place it in inventory or replace single empty map.
		if held.Count == 1 {
			session.SetInventorySlot(slot, filledStack)
			SetSlotMapID(session, slot, data.MapID)
		} else {
			targetSlot = s.giveFilledMapToPlayer(session, filledStack, data.MapID, snap)
		}
	}

	if session.send != nil {
		stateID := session.NextContainerStateID()
		_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotPacket(stateID, slot, session.InventorySlot(slot)))
		if targetSlot >= 0 && targetSlot < world.PlayerInventorySlots {
			_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotWithMapID(0, session.NextContainerStateID(), targetSlot, filledStack, data.MapID, true))
		}
		pkt := EncodeMapItemDataPacket(data.MapID, data.Scale, data.Locked, data.DecorationList(), data.FullMapColorPatch())
		_ = session.send(PlayMapItemDataCB, pkt)
	}

	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastChunk(cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:item.book.page_turn", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 1.0, 1.0, 0))
	return true
}

func (s *Server) giveFilledMapToPlayer(session *PlayerSession, filledStack world.ItemStack, mapID int32, snap PlayerSnapshot) int {
	// Find an empty inventory slot so each filled_map keeps its own distinct mapId.
	inv := session.Inventory()
	// Check hotbar (36..44) first, then main inventory (9..35).
	for _, r := range [][2]int{{36, 45}, {9, 36}} {
		for i := r[0]; i < r[1]; i++ {
			if inv[i].IsEmpty() {
				session.SetInventorySlot(i, filledStack)
				SetSlotMapID(session, i, mapID)
				return i
			}
		}
	}
	if entID, _ := s.SpawnItemEntityInDimension(snap.Dimension, snap.X, snap.Y+0.25, snap.Z, filledStack); entID != 0 {
		s.AssociateDroppedMapEntity(entID, mapID)
	}
	return -1
}

func (s *Server) chunksForDimension(dim string) *world.Cache {
	if s == nil {
		return nil
	}
	if (dim == "" || dim == world.DimensionOverworld) && s.chunks != nil {
		return s.chunks
	}
	norm := world.NormalizeDimension(dim)
	if norm == world.DimensionOverworld && s.chunks != nil {
		return s.chunks
	}
	if c := s.DimensionChunks(norm); c != nil {
		return c
	}
	return s.chunks
}

func (s *Server) appendOnlinePlayers(dst []*PlayerSession) []*PlayerSession {
	if s == nil {
		return dst[:0]
	}
	s.playersMu.RLock()
	for _, p := range s.players {
		if p != nil && p.IsJoined() {
			dst = append(dst, p)
		}
	}
	s.playersMu.RUnlock()
	return dst
}

func (s *Server) onlinePlayersSnapshot() []*PlayerSession {
	if s == nil {
		return nil
	}
	s.playersMu.RLock()
	out := make([]*PlayerSession, 0, len(s.players))
	for _, p := range s.players {
		if p != nil && p.IsJoined() {
			out = append(out, p)
		}
	}
	s.playersMu.RUnlock()
	return out
}

func isFilledMapStack(st world.ItemStack) bool {
	if st.Count <= 0 {
		return false
	}
	if st.ID == FilledMapItemID {
		return true
	}
	return st.ResolvedID() == FilledMapItemID
}

// --- Banner Markers on Maps ---

// ToggleMapBanner toggles a banner marker at (x, y, z) on mapID when the block at (x, y, z)
// is a banner and lies within the map's bounds, matching MapItemSavedData.toggleBanner.
func (s *Server) ToggleMapBanner(dimension string, mapID int32, x, y, z int, customName string) bool {
	if s == nil {
		return false
	}
	data, ok := s.GetMapData(mapID)
	if !ok || data == nil {
		return false
	}
	if customName == "" {
		if b, hasB := s.GetBannerAt(dimension, x, y, z); hasB && b != nil && b.CustomName != nil {
			customName = b.CustomName.PlainText()
		}
	}

	data.mu.Lock()
	defer data.mu.Unlock()
	if data.Locked || world.NormalizeDimension(dimension) != world.NormalizeDimension(data.Dimension) {
		return false
	}

	cache := s.chunksForDimension(data.Dimension)
	if cache == nil {
		return false
	}
	state := cache.GetBlock(x, y, z)
	dyeColor, isBanner := BannerBlockColor(state)
	if !isBanner {
		return false
	}

	blocksPerPixel := float64(int(1) << data.Scale)
	fx := float32((float64(x) + 0.5 - float64(data.CenterX)) / blocksPerPixel)
	fz := float32((float64(z) + 0.5 - float64(data.CenterZ)) / blocksPerPixel)
	if !IsInsideMap(fx, fz) {
		return false
	}

	marker := MapBannerMarker{
		X:          x,
		Y:          y,
		Z:          z,
		Color:      dyeColor,
		CustomName: customName,
	}
	key := marker.Key()
	if data.Banners == nil {
		data.Banners = make(map[string]MapBannerMarker)
	}
	if _, exists := data.Banners[key]; exists {
		delete(data.Banners, key)
		delete(data.Decorations, key)
		data.Dirty = true
		return true
	}
	if len(data.Decorations) >= MapTrackedDecorLimit {
		return false
	}
	data.Banners[key] = marker
	data.addDecorationLocked(marker.DecorationType(), key, float64(x)+0.5, float64(z)+0.5, 180.0, customName, 0)
	data.Dirty = true
	return true
}

// UseMapItemOn handles right-clicking a block (use_item_on) while holding a filled_map:
// if the clicked block is a banner, toggles its marker on the held map and sends an updated
// ClientboundMapItemDataPacket (0x32) to the player.
func (s *Server) UseMapItemOn(session *PlayerSession, hand int32, x, y, z int) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	slot, held := session.handSlotAndStack(hand)
	if held.IsEmpty() || held.ResolvedID() != FilledMapItemID {
		return false
	}
	mapID, ok := GetSlotMapID(session, slot)
	if !ok {
		return false
	}
	snap := session.Snapshot()
	bannerName := ""
	if b, hasB := s.GetBannerAt(snap.Dimension, x, y, z); hasB && b != nil && b.CustomName != nil {
		bannerName = b.CustomName.PlainText()
	}
	if !s.ToggleMapBanner(snap.Dimension, mapID, x, y, z, bannerName) {
		return false
	}
	if data, exists := s.GetMapData(mapID); exists && session.send != nil {
		s.refreshMapDecorations(data)
		pkt := EncodeMapItemDataPacket(data.MapID, data.Scale, data.Locked, data.DecorationList(), nil)
		_ = session.send(PlayMapItemDataCB, pkt)
	}
	return true
}

// RemoveBannerMarkersAt removes any tracked banner marker at (x, y, z) across all unlocked
// maps in dimension, returning the number of maps updated.
func (s *Server) RemoveBannerMarkersAt(dimension string, x, y, z int) int {
	if s == nil {
		return 0
	}
	st := s.mapStore()
	if st == nil {
		return 0
	}
	normDim := world.NormalizeDimension(dimension)
	st.mu.RLock()
	maps := make([]*MapItemSavedData, 0, len(st.maps))
	for _, d := range st.maps {
		if d != nil {
			maps = append(maps, d)
		}
	}
	st.mu.RUnlock()

	removedCount := 0
	for _, data := range maps {
		data.mu.Lock()
		if !data.Locked && world.NormalizeDimension(data.Dimension) == normDim {
			changed := false
			for key, b := range data.Banners {
				if b.X == x && b.Y == y && b.Z == z {
					delete(data.Banners, key)
					delete(data.Decorations, key)
					data.Dirty = true
					changed = true
				}
			}
			if changed {
				removedCount++
			}
		}
		data.mu.Unlock()
	}
	return removedCount
}

func (s *Server) checkMapBannersAt(cache *world.Cache, data *MapItemSavedData, worldBaseX, worldBaseZ, blocksPerPixel int) {
	if cache == nil || data == nil {
		return
	}
	if blocksPerPixel < 1 {
		blocksPerPixel = 1
	}
	data.mu.RLock()
	hasBanners := len(data.Banners) > 0
	data.mu.RUnlock()
	if !hasBanners {
		return
	}
	data.mu.Lock()
	defer data.mu.Unlock()
	for key, b := range data.Banners {
		if b.X >= worldBaseX && b.X < worldBaseX+blocksPerPixel &&
			b.Z >= worldBaseZ && b.Z < worldBaseZ+blocksPerPixel {
			st := cache.GetBlock(b.X, b.Y, b.Z)
			if color, ok := BannerBlockColor(st); !ok || color != b.Color {
				delete(data.Banners, key)
				delete(data.Decorations, key)
				data.Dirty = true
			}
		}
	}
}

// --- Item Frame Integration (Green Frame Marker on Maps) ---

// AddItemFrameToMap registers an item frame holding mapID so the map displays a green
// MapDecorationFrame (1) icon at (blockX, blockZ) with the frame's 2D facing rotation.
func (s *Server) AddItemFrameToMap(mapID, entityID int32, blockX, blockY, blockZ, direction int) {
	if s == nil || mapID < 0 {
		return
	}
	data, ok := s.GetMapData(mapID)
	if !ok || data == nil {
		dim := world.DimensionOverworld
		if s.entities != nil {
			if ent := s.entities.Get(entityID); ent != nil {
				dim = ent.EffectiveDimension()
			}
		}
		data = NewFreshMapSavedData(mapID, float64(blockX), float64(blockZ), MapMinScale, true, false, dim)
		s.SetMapData(mapID, data)
	}
	rotDeg := directionTo2DMapRotationDegrees(direction)
	marker := MapFrameMarker{
		X:        blockX,
		Y:        blockY,
		Z:        blockZ,
		Rotation: rotDeg,
		EntityID: entityID,
	}
	data.mu.Lock()
	if data.Frames == nil {
		data.Frames = make(map[string]MapFrameMarker)
	}
	// If another frame marker existed at the same block pos, remove its old decoration.
	if prev, exists := data.Frames[marker.Key()]; exists && prev.EntityID != entityID {
		delete(data.Decorations, prev.DecorationKey())
	}
	data.Frames[marker.Key()] = marker
	data.addDecorationLocked(MapDecorationFrame, marker.DecorationKey(), float64(blockX), float64(blockZ), float64(rotDeg), "", 0)
	data.Dirty = true
	data.mu.Unlock()
}

// RemoveItemFrameFromMap removes the green MapDecorationFrame marker when a filled_map
// is popped from or broken with an item frame (matching MapItemSavedData.removedFromFrame).
func (s *Server) RemoveItemFrameFromMap(mapID, entityID int32, blockX, blockY, blockZ int) {
	if s == nil {
		return
	}
	data, ok := s.GetMapData(mapID)
	if !ok || data == nil {
		return
	}
	marker := MapFrameMarker{X: blockX, Y: blockY, Z: blockZ, EntityID: entityID}
	data.mu.Lock()
	delete(data.Frames, marker.Key())
	delete(data.Decorations, marker.DecorationKey())
	data.Dirty = true
	data.mu.Unlock()
}

func directionTo2DMapRotationDegrees(direction int) int {
	// Direction.get2DDataValue(): SOUTH=0 (0°), WEST=1 (90°), NORTH=2 (180°), EAST=3 (270°).
	switch direction {
	case DirectionWest:
		return 90
	case DirectionNorth:
		return 180
	case DirectionEast:
		return 270
	default:
		return 0
	}
}

// --- Ticking Maps & Synchronizing MapItemData Packets ---

type framedMapRef struct {
	dim   string
	mapID int32
}

type mapTickScratch struct {
	players    []*PlayerSession
	framedMaps []framedMapRef
}

var mapTickScratchPool = sync.Pool{
	New: func() any {
		return &mapTickScratch{}
	},
}

func acquireMapTickScratch() *mapTickScratch {
	sc := mapTickScratchPool.Get().(*mapTickScratch)
	sc.players = sc.players[:0]
	sc.framedMaps = sc.framedMaps[:0]
	return sc
}

func releaseMapTickScratch(sc *mapTickScratch) {
	if sc == nil {
		return
	}
	clear(sc.players)
	sc.players = sc.players[:0]
	sc.framedMaps = sc.framedMaps[:0]
	mapTickScratchPool.Put(sc)
}

type smallMapIDSet struct {
	arr      [8]int32
	n        int
	overflow map[int32]bool
}

func (s *smallMapIDSet) has(id int32) bool {
	for i := 0; i < s.n; i++ {
		if s.arr[i] == id {
			return true
		}
	}
	if s.overflow != nil {
		return s.overflow[id]
	}
	return false
}

func (s *smallMapIDSet) add(id int32) {
	if s.n < len(s.arr) {
		s.arr[s.n] = id
		s.n++
		return
	}
	if s.overflow == nil {
		s.overflow = make(map[int32]bool, 8)
	}
	s.overflow[id] = true
}

func (s *Server) refreshMapDecorations(data *MapItemSavedData) {
	if s == nil || data == nil {
		return
	}
	sc := acquireMapTickScratch()
	defer releaseMapTickScratch(sc)
	sc.players = s.appendOnlinePlayers(sc.players[:0])
	s.refreshMapDecorationsWithPlayers(data, sc.players)
}

func (s *Server) refreshMapDecorationsWithPlayers(data *MapItemSavedData, players []*PlayerSession) {
	if s == nil || data == nil {
		return
	}
	_, gameTime := s.WorldTime()

	data.mu.Lock()
	defer data.mu.Unlock()

	if data.Decorations == nil {
		data.Decorations = make(map[string]MapDecoration)
	}

	// Remove stale player decorations first.
	for k, dec := range data.Decorations {
		if dec.Type == MapDecorationPlayer || dec.Type == MapDecorationPlayerOffMap || dec.Type == MapDecorationPlayerOffLimits {
			delete(data.Decorations, k)
		}
	}

	// Re-apply target decorations (explorer/treasure maps).
	for _, t := range data.Targets {
		data.addDecorationLocked(t.Type, t.Key, t.X, t.Z, t.Rotation, "", gameTime)
	}

	// Re-apply banner markers.
	for key, b := range data.Banners {
		data.addDecorationLocked(b.DecorationType(), key, float64(b.X)+0.5, float64(b.Z)+0.5, 180.0, b.CustomName, gameTime)
	}

	// Re-apply item frame markers.
	for _, f := range data.Frames {
		data.addDecorationLocked(MapDecorationFrame, f.DecorationKey(), float64(f.X), float64(f.Z), float64(f.Rotation), "", gameTime)
	}

	// Add player decorations for players who are carrying this map (when TrackingPosition is true).
	if data.TrackingPosition {
		mapDim := world.NormalizeDimension(data.Dimension)
		for _, p := range players {
			if p == nil || p.IsDead() {
				continue
			}
			if !playerCarriesMapID(p, data.MapID) {
				continue
			}
			p.mu.RLock()
			gm := p.gameMode
			px := p.position[0]
			pz := p.position[2]
			pyaw := p.yaw
			p.mu.RUnlock()
			if gm == GameModeSpectator || p.Dimension() != mapDim || hasMapInvisibilityHeadgear(p) {
				continue
			}
			data.addDecorationLocked(MapDecorationPlayer, p.Profile.Name, px, pz, float64(pyaw), "", gameTime)
		}
	}
}

func playerCarriesMapID(session *PlayerSession, mapID int32) bool {
	if session == nil {
		return false
	}
	v, ok := playerMapMetas.Load(session)
	if !ok {
		return false
	}
	tr := v.(*sessionMapMetaTracker)
	tr.mu.Lock()
	var matchSlots [world.PlayerInventorySlots]int
	matchCount := 0
	for slot := 0; slot < world.PlayerInventorySlots; slot++ {
		if tr.hasSlotMap[slot] && tr.slotMapID[slot] == mapID {
			matchSlots[matchCount] = slot
			matchCount++
		}
	}
	carriedMatch := tr.hasCarried && tr.carriedMapID == mapID
	tr.mu.Unlock()

	for i := 0; i < matchCount; i++ {
		if isFilledMapStack(session.InventorySlot(matchSlots[i])) {
			return true
		}
	}
	if carriedMatch && isFilledMapStack(session.CarriedItem()) {
		return true
	}
	return false
}

func playerHoldsMapInHands(session *PlayerSession, mapID int32) bool {
	if session == nil {
		return false
	}
	mainSlot, mainStack := session.handSlotAndStack(HandMain)
	if isFilledMapStack(mainStack) {
		if id, ok := GetSlotMapID(session, mainSlot); ok && id == mapID {
			return true
		}
	}
	offSlot, offStack := session.handSlotAndStack(HandOffHand)
	if isFilledMapStack(offStack) {
		if id, ok := GetSlotMapID(session, offSlot); ok && id == mapID {
			return true
		}
	}
	return false
}

// hasMapInvisibilityHeadgear ports MapItemSavedData.hasMapInvisibilityItemEquipped:
// wearing a carved_pumpkin or mob head/skull in the helmet slot (slot 5) hides the player's icon on maps.
func hasMapInvisibilityHeadgear(session *PlayerSession) bool {
	if session == nil {
		return false
	}
	head := session.InventorySlot(5)
	if head.Count <= 0 {
		return false
	}
	id := head.ResolvedID()
	return id == "minecraft:carved_pumpkin" || strings.HasSuffix(id, "_head") || strings.HasSuffix(id, "_skull")
}

// TickMaps updates all active maps carried by online players or displayed in item frames,
// scanning terrain around players holding a map in mainhand/offhand and sending
// ClientboundMapItemDataPacket (0x32) updates.
func (s *Server) TickMaps() {
	if s == nil {
		return
	}
	// O(1) idle fast skip: if no maps exist on this server, no player or item frame
	// can resolve a MapItemSavedData.
	stRaw, hasStore := serverMapsRegistry.Load(s)
	if !hasStore {
		return
	}
	st := stRaw.(*serverMapStore)
	st.mu.RLock()
	hasMaps := len(st.maps) > 0
	st.mu.RUnlock()
	if !hasMaps {
		return
	}

	sc := acquireMapTickScratch()
	defer releaseMapTickScratch(sc)

	sc.players = s.appendOnlinePlayers(sc.players[:0])
	if len(sc.players) == 0 {
		return
	}

	// Collect map IDs currently displayed in item frames by dimension (only if decorations exist).
	if dtRaw, hasDec := serverDecorationTrackers.Load(s); hasDec {
		dt := dtRaw.(*decorationTracker)
		dt.mu.RLock()
		for _, fst := range dt.itemFrames {
			if fst != nil && fst.HasMapID && !fst.Item.IsEmpty() {
				sc.framedMaps = append(sc.framedMaps, framedMapRef{
					dim:   world.NormalizeDimension(fst.Dimension),
					mapID: fst.MapID,
				})
			}
		}
		dt.mu.RUnlock()
	}

	hasFramedMaps := len(sc.framedMaps) > 0

	for _, p := range sc.players {
		if p == nil || p.IsDead() {
			continue
		}
		var seen smallMapIDSet

		// Fast path: only inspect inventory/hand/cursor slots that have an associated mapID
		// in playerMapMetas (avoids copying the 46-slot inventory and calling ResolvedID 46x
		// for players without maps).
		if metaRaw, hasMeta := playerMapMetas.Load(p); hasMeta {
			tr := metaRaw.(*sessionMapMetaTracker)
			tr.mu.Lock()
			hasSlotMap := tr.hasSlotMap
			slotMapID := tr.slotMapID
			hasCarried := tr.hasCarried
			carriedMapID := tr.carriedMapID
			tr.mu.Unlock()

			// Check both hands first (updates terrain colors + sends packet).
			for _, hand := range [2]int32{HandMain, HandOffHand} {
				slot, stack := p.handSlotAndStack(hand)
				if slot < 0 || slot >= world.PlayerInventorySlots || !hasSlotMap[slot] {
					continue
				}
				mapID := slotMapID[slot]
				if seen.has(mapID) || !isFilledMapStack(stack) {
					continue
				}
				seen.add(mapID)
				data, exists := s.GetMapData(mapID)
				if !exists || data == nil {
					continue
				}
				patch := s.UpdateMapTerrainForPlayer(p, data)
				s.refreshMapDecorationsWithPlayers(data, sc.players)
				s.sendMapUpdateToPlayer(st, p, data, patch)
			}

			// Also sync any filled_map in other inventory slots (vanilla MapItem.inventoryTick).
			for slot := 0; slot < world.PlayerInventorySlots; slot++ {
				if !hasSlotMap[slot] {
					continue
				}
				mapID := slotMapID[slot]
				if seen.has(mapID) {
					continue
				}
				if !isFilledMapStack(p.InventorySlot(slot)) {
					continue
				}
				seen.add(mapID)
				data, exists := s.GetMapData(mapID)
				if !exists || data == nil {
					continue
				}
				s.refreshMapDecorationsWithPlayers(data, sc.players)
				s.sendMapUpdateToPlayer(st, p, data, nil)
			}

			if hasCarried && !seen.has(carriedMapID) && isFilledMapStack(p.CarriedItem()) {
				seen.add(carriedMapID)
				if data, exists := s.GetMapData(carriedMapID); exists && data != nil {
					s.refreshMapDecorationsWithPlayers(data, sc.players)
					s.sendMapUpdateToPlayer(st, p, data, nil)
				}
			}
		}

		// Also sync maps displayed in item frames in the player's dimension.
		if hasFramedMaps {
			pDim := p.Dimension()
			for _, fm := range sc.framedMaps {
				if fm.dim != pDim || seen.has(fm.mapID) {
					continue
				}
				seen.add(fm.mapID)
				data, exists := s.GetMapData(fm.mapID)
				if !exists || data == nil {
					continue
				}
				s.refreshMapDecorationsWithPlayers(data, sc.players)
				s.sendMapUpdateToPlayer(st, p, data, nil)
			}
		}
	}
}

func (s *Server) sendMapUpdateToPlayer(st *serverMapStore, session *PlayerSession, data *MapItemSavedData, patch *MapColorPatch) {
	if st == nil || session == nil || session.send == nil || data == nil {
		return
	}
	st.mu.Lock()
	byMap := st.holding[session]
	if byMap == nil {
		byMap = make(map[int32]*mapHoldingProgress)
		st.holding[session] = byMap
	}
	prog := byMap[data.MapID]
	if prog == nil {
		prog = &mapHoldingProgress{}
		byMap[data.MapID] = prog
	}
	firstSend := !prog.sentFull
	prog.sentFull = true
	prog.step++
	step := prog.step
	st.mu.Unlock()

	if firstSend {
		patch = data.FullMapColorPatch()
	}
	// Send immediately when first held, when terrain colors changed, or every 5 ticks for icon movement.
	if firstSend || patch != nil || step%5 == 0 {
		pkt := EncodeMapItemDataPacket(data.MapID, data.Scale, data.Locked, data.DecorationList(), patch)
		_ = session.send(PlayMapItemDataCB, pkt)
	}
}

// --- Explorer & Buried Treasure Maps (Read-Only Structure Locator + Biome Preview) ---

func (s *Server) ensureWorldgenInputs(seed int64) (*worldgen.StructureSets, *worldgen.OverworldDensity) {
	st := s.mapStore()
	if st == nil {
		return nil, nil
	}
	st.worldgenOnce.Do(func() {
		sets, err := worldgen.LoadStructureSets()
		if err == nil {
			st.sets = sets
		}
	})
	st.mu.Lock()
	od, ok := st.odBySeed[seed]
	st.mu.Unlock()
	if !ok && st.sets != nil {
		loaded, err := worldgen.LoadOverworldFinalDensity(seed)
		if err == nil {
			st.mu.Lock()
			st.odBySeed[seed] = loaded
			od = loaded
			st.mu.Unlock()
		}
	}
	return st.sets, od
}

// LocateNearestStructureForMap searches outward in concentric region rings around
// (originX, originZ) using read-only world.FindStructureSetStart without modifying
// any worldgen state or generating chunks.
func (s *Server) LocateNearestStructureForMap(setOrStructureName string, originX, originZ int, maxRegionRadius int) (foundX, foundZ int, structureID string, ok bool) {
	if s == nil {
		return 0, 0, "", false
	}
	if maxRegionRadius <= 0 {
		maxRegionRadius = 16
	}
	seed := s.cfg.WorldSeed
	sets, od := s.ensureWorldgenInputs(seed)
	if sets == nil {
		return 0, 0, "", false
	}

	target := "minecraft:" + strings.TrimPrefix(strings.ToLower(strings.TrimSpace(setOrStructureName)), "minecraft:")
	setName := resolveStructureSetForTarget(sets, target)
	set := sets.Sets[setName]
	if set == nil || set.Placement == nil || set.Placement.RandomSpread == nil {
		return 0, 0, "", false
	}

	spread := set.Placement.RandomSpread
	spacing := int(spread.Spacing)
	if spacing < 1 {
		spacing = 1
	}
	originChunkX := originX >> 4
	originChunkZ := originZ >> 4
	baseRX := int32(math.Floor(float64(originChunkX) / float64(spacing)))
	baseRZ := int32(math.Floor(float64(originChunkZ) / float64(spacing)))

	bestDistSq := math.MaxFloat64
	for r := int32(0); r <= int32(maxRegionRadius); r++ {
		for dx := -r; dx <= r; dx++ {
			for dz := -r; dz <= r; dz++ {
				if r > 0 && absInt32(dx) != r && absInt32(dz) != r {
					continue
				}
				rx := baseRX + dx
				rz := baseRZ + dz
				cand := spread.PotentialChunk(seed, rx*int32(spacing), rz*int32(spacing))
				if !set.IsStartChunk(seed, cand[0], cand[1]) {
					continue
				}
				stub, valid := world.FindStructureSetStart(od, sets, setName, seed, cand[0], cand[1])
				if !valid || stub == nil {
					continue
				}
				if target != setName && stub.StructureName != target {
					continue
				}
				wx, wz := stub.StubPos[0], stub.StubPos[2]
				ddx := float64(wx - originX)
				ddz := float64(wz - originZ)
				distSq := ddx*ddx + ddz*ddz
				if distSq < bestDistSq {
					bestDistSq = distSq
					foundX = wx
					foundZ = wz
					structureID = stub.StructureName
					ok = true
				}
			}
		}
		if ok {
			return foundX, foundZ, structureID, true
		}
	}
	return 0, 0, "", false
}

func resolveStructureSetForTarget(sets *worldgen.StructureSets, target string) string {
	switch target {
	case "minecraft:buried_treasure", "minecraft:buried_treasures":
		return "minecraft:buried_treasures"
	case "minecraft:monument", "minecraft:ocean_monument", "minecraft:ocean_monuments":
		return "minecraft:ocean_monuments"
	case "minecraft:mansion", "minecraft:woodland_mansion", "minecraft:woodland_mansions":
		return "minecraft:woodland_mansions"
	case "minecraft:trial_chambers":
		return "minecraft:trial_chambers"
	case "minecraft:jungle_pyramid", "minecraft:jungle_temple", "minecraft:jungle_temples":
		return "minecraft:jungle_temples"
	case "minecraft:swamp_hut", "minecraft:swamp_huts":
		return "minecraft:swamp_huts"
	case "minecraft:desert_pyramid", "minecraft:desert_pyramids":
		return "minecraft:desert_pyramids"
	case "minecraft:village", "minecraft:villages":
		return "minecraft:villages"
	}
	if _, exists := sets.Sets[target]; exists {
		return target
	}
	for name, set := range sets.Sets {
		for _, entry := range set.Structures {
			if entry.Structure == target {
				return name
			}
		}
	}
	return target
}

func absInt32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}

// RenderBiomePreviewMap ports vanilla MapItem.renderBiomePreviewMap:
// fills data.Colors with the sepia water/coastal outline preview around data.CenterX/Z.
func (s *Server) RenderBiomePreviewMap(data *MapItemSavedData) {
	if s == nil || data == nil {
		return
	}
	data.mu.RLock()
	scale := data.Scale
	centerX := int(data.CenterX)
	centerZ := int(data.CenterZ)
	dim := world.NormalizeDimension(data.Dimension)
	data.mu.RUnlock()

	if dim != world.DimensionOverworld {
		return
	}

	blocksPerPixel := 1 << scale
	startX := centerX/blocksPerPixel - MapHalfSize
	startZ := centerZ/blocksPerPixel - MapHalfSize

	cache := s.chunksForDimension(dim)
	_, od := s.ensureWorldgenInputs(s.cfg.WorldSeed)

	var watery [MapPixelCount]bool
	for z := 0; z < MapHeight; z++ {
		for x := 0; x < MapWidth; x++ {
			wx := (startX + x) * blocksPerPixel
			wz := (startZ + z) * blocksPerPixel
			watery[z*MapWidth+x] = isPositionWateryForPreview(cache, od, wx, wz)
		}
	}

	data.mu.Lock()
	for z := 1; z < MapHeight-1; z++ {
		for x := 1; x < MapWidth-1; x++ {
			waterNeighbors := 0
			for dz := -1; dz <= 1; dz++ {
				for dx := -1; dx <= 1; dx++ {
					if dx == 0 && dz == 0 {
						continue
					}
					if watery[(z+dz)*MapWidth+(x+dx)] {
						waterNeighbors++
					}
				}
			}

			brightness := MapBrightnessLowest
			color := MapColorNone

			if watery[z*MapWidth+x] {
				color = MapColorOrange
				if waterNeighbors > 7 && z%2 == 0 {
					wave := (x + int(float32(math.Sin(float64(float32(z))))*7.0)) / 8 % 5
					if wave < 0 {
						wave += 5
					}
					switch wave {
					case 0, 4:
						brightness = MapBrightnessLow
					case 1, 3:
						brightness = MapBrightnessNormal
					case 2:
						brightness = MapBrightnessHigh
					}
				} else if waterNeighbors > 7 {
					color = MapColorNone
				} else if waterNeighbors > 5 {
					brightness = MapBrightnessNormal
				} else if waterNeighbors > 3 {
					brightness = MapBrightnessLow
				} else if waterNeighbors > 1 {
					brightness = MapBrightnessLow
				}
			} else if waterNeighbors > 0 {
				color = MapColorBrown
				if waterNeighbors > 3 {
					brightness = MapBrightnessNormal
				} else {
					brightness = MapBrightnessLowest
				}
			}

			if color != MapColorNone {
				data.Colors[x+z*MapWidth] = PackMapColor(color, brightness)
			}
		}
	}
	data.Dirty = true
	data.mu.Unlock()
}

func isPositionWateryForPreview(cache *world.Cache, od *worldgen.OverworldDensity, wx, wz int) bool {
	if cache != nil && cache.IsChunkLoaded(int32(wx>>4), int32(wz>>4)) {
		st := cache.GetBlock(wx, world.SeaLevel-1, wz)
		if st == world.StateWater || BlockStateMapColor(st) == MapColorWater {
			return true
		}
	}
	if od != nil {
		s2D := worldgen.SampleColumn2D(od, world.SeaLevel, wx, wz)
		// Continentalness < -0.11 corresponds to ocean/coastline in vanilla Overworld biome parameters,
		// and weirdness near 0 in low erosion corresponds to rivers.
		if s2D.Continentalness < -0.11 {
			return true
		}
	}
	return false
}

// CreateExplorerMap locates the nearest matching structure around (originX, originZ)
// using read-only structure placement queries, creates a scale=2 explorer/treasure map
// with unlimitedTracking=true, renders the sepia biome water/shoreline preview, and
// attaches the target structure decoration (e.g. MapDecorationRedX, MapDecorationMonument,
// MapDecorationMansion, MapDecorationTrialChambers).
func (s *Server) CreateExplorerMap(originX, originZ int, structureOrSet string, decorationType int32, scale byte) (*MapItemSavedData, world.ItemStack, bool) {
	if s == nil {
		return nil, world.ItemStack{}, false
	}
	if scale > MapMaxScale {
		scale = 2
	}
	tx, tz, _, found := s.LocateNearestStructureForMap(structureOrSet, originX, originZ, 24)
	if !found {
		// Fallback to a deterministic target position when using a flat/custom test cache without structure sets.
		tx, tz = originX+128, originZ+128
	}
	data, stack := s.CreateNewMap(float64(tx), float64(tz), scale, true, true, world.DimensionOverworld)
	s.RenderBiomePreviewMap(data)
	data.AddTargetDecoration("+", decorationType, float64(tx), float64(tz), 180.0)
	return data, stack, found
}

// CreateBuriedTreasureMap creates a buried treasure map (scale 2, red_x marker).
func (s *Server) CreateBuriedTreasureMap(originX, originZ int) (*MapItemSavedData, world.ItemStack, bool) {
	return s.CreateExplorerMap(originX, originZ, "minecraft:buried_treasures", MapDecorationRedX, 2)
}

// CreateOceanExplorerMap creates an ocean monument explorer map (scale 2, monument marker).
func (s *Server) CreateOceanExplorerMap(originX, originZ int) (*MapItemSavedData, world.ItemStack, bool) {
	return s.CreateExplorerMap(originX, originZ, "minecraft:ocean_monuments", MapDecorationMonument, 2)
}

// CreateWoodlandExplorerMap creates a woodland mansion explorer map (scale 2, mansion marker).
func (s *Server) CreateWoodlandExplorerMap(originX, originZ int) (*MapItemSavedData, world.ItemStack, bool) {
	return s.CreateExplorerMap(originX, originZ, "minecraft:woodland_mansions", MapDecorationMansion, 2)
}

// CreateTrialChambersMap creates a trial chambers explorer map (scale 2, trial_chambers marker).
func (s *Server) CreateTrialChambersMap(originX, originZ int) (*MapItemSavedData, world.ItemStack, bool) {
	return s.CreateExplorerMap(originX, originZ, "minecraft:trial_chambers", MapDecorationTrialChambers, 2)
}

// CreateExplorerMapForTradeOffer resolves a Cartographer villager trade offer or loot kind
// (such as "minecraft:cartographer/3/ocean_monument_map", "woodland_mansion_map", "trial_chamber_map",
// "buried_treasure", "jungle_explorer_map", "swamp_explorer_map", or village map trades) into the
// target structure set, MapDecorationType icon, and custom display name, and generates the Explorer Map.
func (s *Server) CreateExplorerMapForTradeOffer(offerOrKind string, originX, originZ int) (*MapItemSavedData, world.ItemStack, string) {
	if s == nil {
		return nil, world.ItemStack{}, ""
	}
	low := strings.ToLower(strings.TrimSpace(offerOrKind))
	structureSet := "minecraft:ocean_monuments"
	decorType := MapDecorationMonument
	displayName := "Ocean Explorer Map"

	switch {
	case strings.Contains(low, "mansion") || strings.Contains(low, "woodland"):
		structureSet = "minecraft:woodland_mansions"
		decorType = MapDecorationMansion
		displayName = "Woodland Explorer Map"
	case strings.Contains(low, "trial"):
		structureSet = "minecraft:trial_chambers"
		decorType = MapDecorationTrialChambers
		displayName = "Trial Explorer Map"
	case strings.Contains(low, "treasure") || strings.Contains(low, "buried"):
		structureSet = "minecraft:buried_treasures"
		decorType = MapDecorationRedX
		displayName = "Buried Treasure Map"
	case strings.Contains(low, "jungle"):
		structureSet = "minecraft:jungle_temples"
		decorType = MapDecorationJungleTemple
		displayName = "Jungle Explorer Map"
	case strings.Contains(low, "swamp"):
		structureSet = "minecraft:swamp_huts"
		decorType = MapDecorationSwampHut
		displayName = "Swamp Explorer Map"
	case strings.Contains(low, "desert_village"):
		structureSet = "minecraft:village_desert"
		decorType = MapDecorationVillageDesert
		displayName = "Desert Village Map"
	case strings.Contains(low, "plains_village"):
		structureSet = "minecraft:village_plains"
		decorType = MapDecorationVillagePlains
		displayName = "Plains Village Map"
	case strings.Contains(low, "savanna_village"):
		structureSet = "minecraft:village_savanna"
		decorType = MapDecorationVillageSavanna
		displayName = "Savanna Village Map"
	case strings.Contains(low, "snowy_village"):
		structureSet = "minecraft:village_snowy"
		decorType = MapDecorationVillageSnowy
		displayName = "Snowy Village Map"
	case strings.Contains(low, "taiga_village"):
		structureSet = "minecraft:village_taiga"
		decorType = MapDecorationVillageTaiga
		displayName = "Taiga Village Map"
	case strings.Contains(low, "monument") || strings.Contains(low, "ocean"):
		structureSet = "minecraft:ocean_monuments"
		decorType = MapDecorationMonument
		displayName = "Ocean Explorer Map"
	}

	data, stack, _ := s.CreateExplorerMap(originX, originZ, structureSet, decorType, 2)
	return data, stack, displayName
}

// GetChestSlotMapID returns the mapID associated with a filled_map in chest (x, y, z) at slot (0..26).
func (s *Server) GetChestSlotMapID(x, y, z, slot int) (int32, bool) {
	st := s.mapStore()
	if st == nil || slot < 0 || slot >= ChestSlotCount {
		return 0, false
	}
	st.mu.RLock()
	id, ok := st.chestMaps[chestMapSlotKey{x: x, y: y, z: z, slot: slot}]
	st.mu.RUnlock()
	return id, ok
}

// SetChestSlotMapID associates mapID with a filled_map in chest (x, y, z) at slot (0..26).
func (s *Server) SetChestSlotMapID(x, y, z, slot int, mapID int32) {
	st := s.mapStore()
	if st == nil || slot < 0 || slot >= ChestSlotCount {
		return
	}
	st.mu.Lock()
	st.chestMaps[chestMapSlotKey{x: x, y: y, z: z, slot: slot}] = mapID
	st.mu.Unlock()
}

// ClearChestSlotMapID removes any mapID association for chest (x, y, z) at slot (0..26).
func (s *Server) ClearChestSlotMapID(x, y, z, slot int) {
	st := s.mapStore()
	if st == nil || slot < 0 || slot >= ChestSlotCount {
		return
	}
	st.mu.Lock()
	delete(st.chestMaps, chestMapSlotKey{x: x, y: y, z: z, slot: slot})
	st.mu.Unlock()
}

// PopulateChestExplorerMap generates an Explorer or Buried Treasure Map of mapType around (x, z),
// places the resulting filled_map into chest (x, y, z) at slot (0..26), and records its mapID.
func (s *Server) PopulateChestExplorerMap(x, y, z, slot int, mapType string) (*MapItemSavedData, int32, bool) {
	if s == nil || slot < 0 || slot >= ChestSlotCount {
		return nil, 0, false
	}
	if strings.TrimSpace(mapType) == "" {
		mapType = "buried_treasure"
	}
	data, stack, _ := s.CreateExplorerMapForTradeOffer(mapType, x, z)
	if data == nil || stack.IsEmpty() {
		return nil, 0, false
	}
	s.SetChestSlot(x, y, z, slot, stack)
	s.SetChestSlotMapID(x, y, z, slot, data.MapID)
	return data, data.MapID, true
}

// HydrateChestExplorerMaps scans chest (x, y, z) and allocates an Explorer / Buried Treasure Map
// for any minecraft:filled_map slot that does not yet have an associated mapID.
func (s *Server) HydrateChestExplorerMaps(x, y, z int, defaultMapType string) int {
	if s == nil {
		return 0
	}
	if strings.TrimSpace(defaultMapType) == "" {
		defaultMapType = "buried_treasure"
	}
	slots := s.ChestSlots(x, y, z)
	hydrated := 0
	for i := 0; i < ChestSlotCount; i++ {
		if slots[i].ResolvedID() != FilledMapItemID {
			continue
		}
		if _, hasID := s.GetChestSlotMapID(x, y, z, i); hasID {
			continue
		}
		if _, _, ok := s.PopulateChestExplorerMap(x, y, z, i, defaultMapType); ok {
			hydrated++
		}
	}
	return hydrated
}
