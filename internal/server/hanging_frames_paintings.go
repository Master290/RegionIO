package server

import (
	"errors"

	"regionio/internal/protocol"
	"regionio/internal/registry"
	"regionio/internal/world"
)

// SpawnItemFrame spawns an item_frame or glow_item_frame at the attachment block
// position (blockX, blockY, blockZ) facing direction (0..5) in dim.
func (s *Server) SpawnItemFrame(dim string, blockX, blockY, blockZ, direction int, glow bool) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	if direction < DirectionDown || direction > DirectionEast {
		return 0, errors.New("server: invalid item frame direction")
	}
	dim = world.NormalizeDimension(dim)

	dt := s.decorationTracker()
	dt.mu.Lock()
	if s.hasConflictingHangingLocked(dt, 0, dim, direction, [][3]int{{blockX, blockY, blockZ}}) {
		dt.mu.Unlock()
		return 0, errors.New("server: hanging entity already occupies block face")
	}

	typeName := EntityTypeItemFrame
	typeID := ResolveEntityTypeID(EntityTypeItemFrame)
	if typeID < 0 {
		typeID = EntityTypeItemFrameID
	}
	if glow {
		typeName = EntityTypeGlowItemFrame
		typeID = ResolveEntityTypeID(EntityTypeGlowItemFrame)
		if typeID < 0 {
			typeID = EntityTypeGlowItemFrameID
		}
	}

	yaw, pitch := HangingDirectionYawPitch(direction)
	dx, dy, dz := DirectionOffset(direction)
	supX, supY, supZ := blockX-dx, blockY-dy, blockZ-dz
	hasSupport := s.isSupportBlockSolidAt(dim, supX, supY, supZ)

	ent := &world.Entity{
		TypeID:    typeID,
		TypeName:  typeName,
		Dimension: dim,
		X:         float64(blockX),
		Y:         float64(blockY),
		Z:         float64(blockZ),
		Yaw:       yaw,
		Pitch:     pitch,
		HeadYaw:   yaw,
		OnGround:  false,
	}
	entityID := s.entities.Add(ent)
	st := &ItemFrameState{
		EntityID:       entityID,
		Glow:           glow,
		Dimension:      dim,
		BlockX:         blockX,
		BlockY:         blockY,
		BlockZ:         blockZ,
		Direction:      direction,
		hadWallSupport: hasSupport,
	}
	dt.itemFrames[entityID] = st
	dt.mu.Unlock()

	if spawned := s.entities.Get(entityID); spawned != nil {
		cp := spawned.ChunkPos()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayAddEntity,
			s.EncodeDecorationAddEntityPacket(nil, spawned))
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
			s.DecorationEntityDataPacket(entityID))
		placeSound := "minecraft:entity.item_frame.place"
		if glow {
			placeSound = "minecraft:entity.glow_item_frame.place"
		}
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(placeSound, SoundSourceBlocks, float64(blockX)+0.5, float64(blockY)+0.5, float64(blockZ)+0.5, 1.0, 1.0, 0))
	}
	return entityID, nil
}

// PlaceItemFrame places an item frame or glow item frame when session right-clicks
// the supporting block at (clickedX, clickedY, clickedZ) on face (0..5).
func (s *Server) PlaceItemFrame(session *PlayerSession, clickedX, clickedY, clickedZ, face int, glow bool) (int32, bool) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return 0, false
	}
	if face < DirectionDown || face > DirectionEast {
		return 0, false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator || snap.GameMode == GameModeAdventure {
		return 0, false
	}
	dim := world.NormalizeDimension(snap.Dimension)

	// Verify supporting block at (clickedX, clickedY, clickedZ) is solid.
	if !s.isSupportBlockSolidAt(dim, clickedX, clickedY, clickedZ) {
		return 0, false
	}
	dx, dy, dz := DirectionOffset(face)
	posX, posY, posZ := clickedX+dx, clickedY+dy, clickedZ+dz
	if posY < world.MinY || posY >= world.MinY+world.WorldHeight {
		return 0, false
	}
	if !s.isHangingCellUnobstructedAt(dim, posX, posY, posZ) {
		return 0, false
	}

	entityID, err := s.SpawnItemFrame(dim, posX, posY, posZ, face, glow)
	if err != nil || entityID == 0 {
		return 0, false
	}

	expectedItem := ItemFrameItemID
	if glow {
		expectedItem = GlowItemFrameItemID
	}
	s.consumeDecorationItemFromPlayer(session, expectedItem)
	return entityID, true
}

// ItemFrameState returns a snapshot of the item frame state for entityID.
func (s *Server) ItemFrameState(entityID int32) (ItemFrameState, bool) {
	if s == nil {
		return ItemFrameState{}, false
	}
	dt := s.decorationTracker()
	dt.mu.RLock()
	defer dt.mu.RUnlock()
	st, ok := dt.itemFrames[entityID]
	if !ok || st == nil {
		return ItemFrameState{}, false
	}
	cp := *st
	cp.ItemMeta = st.ItemMeta.Clone()
	return cp, true
}

// ItemFrameAnalogOutput returns the redstone comparator analog signal (0..8)
// for the item frame with entityID (0 when empty, 1..8 for rotations 0..7).
func (s *Server) ItemFrameAnalogOutput(entityID int32) int {
	st, ok := s.ItemFrameState(entityID)
	if !ok {
		return 0
	}
	return st.AnalogOutput()
}

// ItemFrameComparatorSignalAt returns the maximum comparator analog signal (0..8)
// from any item frame attached to the supporting block at (supportX, supportY, supportZ)
// in dim (or at the frame block position itself).
func (s *Server) ItemFrameComparatorSignalAt(dim string, blockX, blockY, blockZ int) int {
	if s == nil {
		return 0
	}
	dim = world.NormalizeDimension(dim)
	dt := s.decorationTracker()
	dt.mu.RLock()
	defer dt.mu.RUnlock()

	best := 0
	for _, st := range dt.itemFrames {
		if st == nil || world.NormalizeDimension(st.Dimension) != dim {
			continue
		}
		dx, dy, dz := DirectionOffset(st.Direction)
		supX, supY, supZ := st.BlockX-dx, st.BlockY-dy, st.BlockZ-dz
		if (st.BlockX == blockX && st.BlockY == blockY && st.BlockZ == blockZ) ||
			(supX == blockX && supY == blockY && supZ == blockZ) {
			if sig := st.AnalogOutput(); sig > best {
				best = sig
			}
		}
	}
	return best
}

// InteractWithItemFrame handles a player right-clicking an item frame or glow item frame:
//   - If empty and player holds an item in hand: inserts 1 item into the frame (rotation 0).
//   - If already holding an item: increments rotation by 1 modulo 8 (0..7).
func (s *Server) InteractWithItemFrame(session *PlayerSession, entityID int32, hand int32) bool {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator || snap.Health <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || (ent.TypeName != EntityTypeItemFrame && ent.TypeName != EntityTypeGlowItemFrame) {
		return false
	}
	if !isWithinDecorationReach(snap, ent) {
		return false
	}

	slot, held := session.handSlotAndStack(hand)
	heldMapID, heldHasMapID := GetSlotMapID(session, slot)

	dt := s.decorationTracker()
	dt.mu.Lock()
	st := dt.itemFrames[entityID]
	if st == nil || st.Fixed {
		dt.mu.Unlock()
		return false
	}

	var soundName string
	glow := st.Glow
	dim := st.Dimension
	bx, by, bz := st.BlockX, st.BlockY, st.BlockZ
	dir := st.Direction
	framedMapID := int32(0)
	framedHasMap := false

	if st.Item.IsEmpty() {
		if held.IsEmpty() {
			dt.mu.Unlock()
			return false
		}
		inserted := world.NewItemStack(held.ResolvedItemID(), 1)
		if inserted.IsEmpty() {
			inserted = world.NewNamedItemStack(held.ResolvedID(), 1)
		}
		if inserted.IsEmpty() {
			dt.mu.Unlock()
			return false
		}
		st.Item = inserted
		st.ItemMeta = GetSlotItemMeta(session, slot)
		if canonicalResourceName(inserted.ResolvedID()) == FilledMapItemID {
			if !heldHasMapID {
				heldMapID = 0
			}
			st.MapID = heldMapID
			st.HasMapID = true
			framedMapID = heldMapID
			framedHasMap = true
		} else {
			st.MapID = 0
			st.HasMapID = false
		}
		st.Rotation = 0
		dt.mu.Unlock()

		if framedHasMap {
			s.AddItemFrameToMap(framedMapID, entityID, bx, by, bz, dir)
		}

		// Consume 1 item from the player's hand when in survival/adventure, or when stack has 1 item in tests.
		if snap.GameMode != GameModeCreative {
			rem := held.Count - 1
			if rem <= 0 {
				session.SetInventorySlot(slot, world.ItemStack{})
				SetSlotItemMeta(session, slot, ItemMeta{})
				ClearSlotMapID(session, slot)
			} else {
				session.SetInventorySlot(slot, world.NewItemStack(held.ResolvedItemID(), rem))
			}
		}

		soundName = "minecraft:entity.item_frame.add_item"
		if glow {
			soundName = "minecraft:entity.glow_item_frame.add_item"
		}
	} else {
		st.Rotation = (st.Rotation + 1) % ItemFrameRotationSteps
		framedMapID = st.MapID
		framedHasMap = st.HasMapID
		dt.mu.Unlock()

		if framedHasMap {
			s.AddItemFrameToMap(framedMapID, entityID, bx, by, bz, dir)
		}

		soundName = "minecraft:entity.item_frame.rotate_item"
		if glow {
			soundName = "minecraft:entity.glow_item_frame.rotate_item"
		}
	}

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
		s.DecorationEntityDataPacket(entityID))
	if framedHasMap {
		s.broadcastFramedMapPacket(dim, cp.X, cp.Z, framedMapID)
	}
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(soundName, SoundSourceBlocks, ent.X+0.5, ent.Y+0.5, ent.Z+0.5, 1.0, 1.0, 0))
	return true
}

// AttackItemFrame handles a player left-clicking (attacking) an item frame:
//   - If the frame contains an item, pops and drops the item without breaking the frame.
//   - If the frame is empty, breaks the frame and drops item_frame / glow_item_frame.
func (s *Server) AttackItemFrame(session *PlayerSession, entityID int32) (handled bool, broken bool) {
	if s == nil || s.entities == nil {
		return false, false
	}
	if session != nil {
		snap := session.Snapshot()
		if snap.GameMode == GameModeSpectator || snap.Health <= 0 {
			return false, false
		}
	}
	ent := s.entities.Get(entityID)
	if ent == nil || (ent.TypeName != EntityTypeItemFrame && ent.TypeName != EntityTypeGlowItemFrame) {
		return false, false
	}
	if session != nil && !isWithinDecorationReach(session.Snapshot(), ent) {
		return false, false
	}

	dt := s.decorationTracker()
	dt.mu.Lock()
	st := dt.itemFrames[entityID]
	if st == nil || st.Fixed {
		dt.mu.Unlock()
		return false, false
	}

	glow := st.Glow
	dim := st.Dimension
	bx, by, bz := st.BlockX, st.BlockY, st.BlockZ

	if !st.Item.IsEmpty() {
		popped := st.Item
		hadMap := st.HasMapID
		mapID := st.MapID
		st.Item = world.ItemStack{}
		st.ItemMeta = ItemMeta{}
		st.MapID = 0
		st.HasMapID = false
		st.Rotation = 0
		dt.mu.Unlock()

		if hadMap {
			s.RemoveItemFrameFromMap(mapID, entityID, bx, by, bz)
		}

		dropEntID, _ := s.SpawnItemEntityInDimension(dim, float64(bx)+0.5, float64(by)+0.25, float64(bz)+0.5, popped)
		if hadMap && dropEntID != 0 {
			s.AssociateDroppedMapEntity(dropEntID, mapID)
		}
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
			s.DecorationEntityDataPacket(entityID))
		if hadMap {
			s.broadcastFramedMapPacket(dim, cp.X, cp.Z, mapID)
		}
		rmSound := "minecraft:entity.item_frame.remove_item"
		if glow {
			rmSound = "minecraft:entity.glow_item_frame.remove_item"
		}
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(rmSound, SoundSourceBlocks, float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, 1.0, 1.0, 0))
		return true, false
	}

	delete(dt.itemFrames, entityID)
	dt.mu.Unlock()

	s.breakAndRemoveItemFrame(ent, glow, world.ItemStack{}, true)
	return true, true
}

func (s *Server) breakAndRemoveItemFrame(ent *world.Entity, glow bool, contained world.ItemStack, dropFrame bool) {
	if s == nil || ent == nil {
		return
	}
	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	s.entities.Remove(ent.ID)
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
		encodeRemoveEntitiesPacket(nil, []int32{ent.ID}))

	brkSound := "minecraft:entity.item_frame.break"
	frameItemName := ItemFrameItemID
	if glow {
		brkSound = "minecraft:entity.glow_item_frame.break"
		frameItemName = GlowItemFrameItemID
	}
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(brkSound, SoundSourceBlocks, ent.X+0.5, ent.Y+0.5, ent.Z+0.5, 1.0, 1.0, 0))

	if !contained.IsEmpty() {
		s.SpawnItemEntityInDimension(dim, ent.X+0.5, ent.Y+0.25, ent.Z+0.5, contained)
	}
	if dropFrame {
		if frameStack := world.NewNamedItemStack(frameItemName, 1); !frameStack.IsEmpty() {
			s.SpawnItemEntityInDimension(dim, ent.X+0.5, ent.Y+0.25, ent.Z+0.5, frameStack)
		}
	}
}

// PaintingVariantDef describes a vanilla 26.1.2 minecraft:painting_variant entry.
type PaintingVariantDef struct {
	ID            string
	RegistryIndex int
	Width         int
	Height        int
	Placeable     bool
}

// Area returns Width * Height in blocks.
func (v PaintingVariantDef) Area() int {
	return v.Width * v.Height
}

// allPaintingVariants lists all 51 vanilla 26.1.2 minecraft:painting_variant
// entries in exact synced_registries.json order (indices 0..50).
var allPaintingVariants = [51]PaintingVariantDef{
	{ID: "minecraft:alban", RegistryIndex: 0, Width: 1, Height: 1, Placeable: true},
	{ID: "minecraft:aztec", RegistryIndex: 1, Width: 1, Height: 1, Placeable: true},
	{ID: "minecraft:aztec2", RegistryIndex: 2, Width: 1, Height: 1, Placeable: true},
	{ID: "minecraft:backyard", RegistryIndex: 3, Width: 3, Height: 4, Placeable: true},
	{ID: "minecraft:baroque", RegistryIndex: 4, Width: 2, Height: 2, Placeable: true},
	{ID: "minecraft:bomb", RegistryIndex: 5, Width: 1, Height: 1, Placeable: true},
	{ID: "minecraft:bouquet", RegistryIndex: 6, Width: 3, Height: 3, Placeable: true},
	{ID: "minecraft:burning_skull", RegistryIndex: 7, Width: 4, Height: 4, Placeable: true},
	{ID: "minecraft:bust", RegistryIndex: 8, Width: 2, Height: 2, Placeable: true},
	{ID: "minecraft:cavebird", RegistryIndex: 9, Width: 3, Height: 3, Placeable: true},
	{ID: "minecraft:changing", RegistryIndex: 10, Width: 4, Height: 2, Placeable: true},
	{ID: "minecraft:cotan", RegistryIndex: 11, Width: 3, Height: 3, Placeable: true},
	{ID: "minecraft:courbet", RegistryIndex: 12, Width: 2, Height: 1, Placeable: true},
	{ID: "minecraft:creebet", RegistryIndex: 13, Width: 2, Height: 1, Placeable: true},
	{ID: "minecraft:dennis", RegistryIndex: 14, Width: 3, Height: 3, Placeable: true},
	{ID: "minecraft:donkey_kong", RegistryIndex: 15, Width: 4, Height: 3, Placeable: true},
	{ID: "minecraft:earth", RegistryIndex: 16, Width: 2, Height: 2, Placeable: false},
	{ID: "minecraft:endboss", RegistryIndex: 17, Width: 3, Height: 3, Placeable: true},
	{ID: "minecraft:fern", RegistryIndex: 18, Width: 3, Height: 3, Placeable: true},
	{ID: "minecraft:fighters", RegistryIndex: 19, Width: 4, Height: 2, Placeable: true},
	{ID: "minecraft:finding", RegistryIndex: 20, Width: 4, Height: 2, Placeable: true},
	{ID: "minecraft:fire", RegistryIndex: 21, Width: 2, Height: 2, Placeable: false},
	{ID: "minecraft:graham", RegistryIndex: 22, Width: 1, Height: 2, Placeable: true},
	{ID: "minecraft:humble", RegistryIndex: 23, Width: 2, Height: 2, Placeable: true},
	{ID: "minecraft:kebab", RegistryIndex: 24, Width: 1, Height: 1, Placeable: true},
	{ID: "minecraft:lowmist", RegistryIndex: 25, Width: 4, Height: 2, Placeable: true},
	{ID: "minecraft:match", RegistryIndex: 26, Width: 2, Height: 2, Placeable: true},
	{ID: "minecraft:meditative", RegistryIndex: 27, Width: 1, Height: 1, Placeable: true},
	{ID: "minecraft:orb", RegistryIndex: 28, Width: 4, Height: 4, Placeable: true},
	{ID: "minecraft:owlemons", RegistryIndex: 29, Width: 3, Height: 3, Placeable: true},
	{ID: "minecraft:passage", RegistryIndex: 30, Width: 4, Height: 2, Placeable: true},
	{ID: "minecraft:pigscene", RegistryIndex: 31, Width: 4, Height: 4, Placeable: true},
	{ID: "minecraft:plant", RegistryIndex: 32, Width: 1, Height: 1, Placeable: true},
	{ID: "minecraft:pointer", RegistryIndex: 33, Width: 4, Height: 4, Placeable: true},
	{ID: "minecraft:pond", RegistryIndex: 34, Width: 3, Height: 4, Placeable: true},
	{ID: "minecraft:pool", RegistryIndex: 35, Width: 2, Height: 1, Placeable: true},
	{ID: "minecraft:prairie_ride", RegistryIndex: 36, Width: 1, Height: 2, Placeable: true},
	{ID: "minecraft:sea", RegistryIndex: 37, Width: 2, Height: 1, Placeable: true},
	{ID: "minecraft:skeleton", RegistryIndex: 38, Width: 4, Height: 3, Placeable: true},
	{ID: "minecraft:skull_and_roses", RegistryIndex: 39, Width: 2, Height: 2, Placeable: true},
	{ID: "minecraft:stage", RegistryIndex: 40, Width: 2, Height: 2, Placeable: true},
	{ID: "minecraft:sunflowers", RegistryIndex: 41, Width: 3, Height: 3, Placeable: true},
	{ID: "minecraft:sunset", RegistryIndex: 42, Width: 2, Height: 1, Placeable: true},
	{ID: "minecraft:tides", RegistryIndex: 43, Width: 3, Height: 3, Placeable: true},
	{ID: "minecraft:unpacked", RegistryIndex: 44, Width: 4, Height: 4, Placeable: true},
	{ID: "minecraft:void", RegistryIndex: 45, Width: 2, Height: 2, Placeable: true},
	{ID: "minecraft:wanderer", RegistryIndex: 46, Width: 1, Height: 2, Placeable: true},
	{ID: "minecraft:wasteland", RegistryIndex: 47, Width: 1, Height: 1, Placeable: true},
	{ID: "minecraft:water", RegistryIndex: 48, Width: 2, Height: 2, Placeable: false},
	{ID: "minecraft:wind", RegistryIndex: 49, Width: 2, Height: 2, Placeable: false},
	{ID: "minecraft:wither", RegistryIndex: 50, Width: 2, Height: 2, Placeable: true},
}

// AllPaintingVariants returns all 51 vanilla 26.1.2 painting variants.
func AllPaintingVariants() []PaintingVariantDef {
	out := make([]PaintingVariantDef, len(allPaintingVariants))
	copy(out, allPaintingVariants[:])
	return out
}

// PlaceablePaintingVariants returns the 47 painting variants in #minecraft:placeable.
func PlaceablePaintingVariants() []PaintingVariantDef {
	out := make([]PaintingVariantDef, 0, 47)
	for _, v := range allPaintingVariants {
		if v.Placeable {
			out = append(out, v)
		}
	}
	return out
}

// LookupPaintingVariant looks up a painting variant by resource ID (e.g. "minecraft:kebab" or "kebab").
func LookupPaintingVariant(id string) (PaintingVariantDef, bool) {
	norm := canonicalResourceName(id)
	for _, v := range allPaintingVariants {
		if v.ID == norm {
			if regIdx := registry.Index("minecraft:painting_variant", norm); regIdx >= 0 {
				v.RegistryIndex = regIdx
			}
			return v, true
		}
	}
	return PaintingVariantDef{}, false
}

// PaintingVariantByIndex looks up a painting variant by its registry index (0..50).
func PaintingVariantByIndex(idx int) (PaintingVariantDef, bool) {
	if idx < 0 || idx >= len(allPaintingVariants) {
		return PaintingVariantDef{}, false
	}
	return allPaintingVariants[idx], true
}

// PaintingCoveredBlocks returns the list of (x, y, z) attachment air blocks covered
// by a painting of (width, height) anchored at (anchorX, anchorY, anchorZ) facing
// direction (2..5), matching vanilla Painting.calculateBoundingBox.
func PaintingCoveredBlocks(anchorX, anchorY, anchorZ, direction, width, height int) [][3]int {
	if width < 1 {
		width = 1
	}
	if height < 1 {
		height = 1
	}
	ccw := CounterClockWiseDirection(direction)
	ccwDX, _, ccwDZ := DirectionOffset(ccw)
	startW := -(width - 1) / 2
	startH := -(height - 1) / 2

	blocks := make([][3]int, 0, width*height)
	for h := 0; h < height; h++ {
		by := anchorY + startH + h
		for w := 0; w < width; w++ {
			offW := startW + w
			bx := anchorX + ccwDX*offW
			bz := anchorZ + ccwDZ*offW
			blocks = append(blocks, [3]int{bx, by, bz})
		}
	}
	return blocks
}

// SpawnPainting spawns a specific painting variant at (blockX, blockY, blockZ)
// facing direction (2..5: NORTH, SOUTH, WEST, EAST) in dim.
func (s *Server) SpawnPainting(dim string, blockX, blockY, blockZ, direction int, variantID string) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	if !IsHorizontalDirection(direction) {
		return 0, errors.New("server: painting direction must be horizontal (2..5)")
	}
	variant, ok := LookupPaintingVariant(variantID)
	if !ok {
		return 0, errors.New("server: unknown painting variant " + variantID)
	}
	dim = world.NormalizeDimension(dim)

	cells := PaintingCoveredBlocks(blockX, blockY, blockZ, direction, variant.Width, variant.Height)
	dt := s.decorationTracker()
	dt.mu.Lock()
	if s.hasConflictingHangingLocked(dt, 0, dim, direction, cells) {
		dt.mu.Unlock()
		return 0, errors.New("server: painting overlaps existing hanging entity")
	}

	hasSupport := s.doesPaintingSurviveOnWall(dim, blockX, blockY, blockZ, direction, variant.Width, variant.Height)
	typeID := ResolveEntityTypeID(EntityTypePainting)
	if typeID < 0 {
		typeID = EntityTypePaintingID
	}
	yaw, pitch := HangingDirectionYawPitch(direction)
	ent := &world.Entity{
		TypeID:    typeID,
		TypeName:  EntityTypePainting,
		Dimension: dim,
		X:         float64(blockX),
		Y:         float64(blockY),
		Z:         float64(blockZ),
		Yaw:       yaw,
		Pitch:     pitch,
		HeadYaw:   yaw,
		OnGround:  false,
	}
	entityID := s.entities.Add(ent)
	dt.paintings[entityID] = &PaintingState{
		EntityID:       entityID,
		Dimension:      dim,
		BlockX:         blockX,
		BlockY:         blockY,
		BlockZ:         blockZ,
		Direction:      direction,
		Variant:        variant,
		hadWallSupport: hasSupport,
	}
	dt.mu.Unlock()

	if spawned := s.entities.Get(entityID); spawned != nil {
		cp := spawned.ChunkPos()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayAddEntity,
			s.EncodeDecorationAddEntityPacket(nil, spawned))
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
			s.DecorationEntityDataPacket(entityID))
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket("minecraft:entity.painting.place", SoundSourceBlocks, float64(blockX)+0.5, float64(blockY)+0.5, float64(blockZ)+0.5, 1.0, 1.0, 0))
	}
	return entityID, nil
}

// doesPaintingSurviveOnWall checks whether every block in the width x height
// footprint of a painting at (anchorX, anchorY, anchorZ) facing direction has a
// solid supporting wall block behind it and an unobstructed air space in front.
func (s *Server) doesPaintingSurviveOnWall(dim string, anchorX, anchorY, anchorZ, direction, width, height int) bool {
	if !IsHorizontalDirection(direction) {
		return false
	}
	dx, dy, dz := DirectionOffset(direction)
	cells := PaintingCoveredBlocks(anchorX, anchorY, anchorZ, direction, width, height)
	for _, c := range cells {
		bx, by, bz := c[0], c[1], c[2]
		if by < world.MinY || by >= world.MinY+world.WorldHeight {
			return false
		}
		if !s.isHangingCellUnobstructedAt(dim, bx, by, bz) {
			return false
		}
		supX, supY, supZ := bx-dx, by-dy, bz-dz
		if !s.isSupportBlockSolidAt(dim, supX, supY, supZ) {
			return false
		}
	}
	return true
}

// SelectFittingPaintingVariants evaluates all 47 placeable vanilla 26.1.2
// painting variants at attachment position (posX, posY, posZ) facing direction
// (2..5) in dim, filters to those whose width x height footprint fits on the
// solid wall without overlapping existing hanging entities, and keeps only the
// largest fitting area (maxArea = width * height), matching Painting.create.
func (s *Server) SelectFittingPaintingVariants(dim string, posX, posY, posZ, direction int) []PaintingVariantDef {
	if s == nil || !IsHorizontalDirection(direction) {
		return nil
	}
	dim = world.NormalizeDimension(dim)
	dt := s.decorationTracker()
	dt.mu.RLock()
	defer dt.mu.RUnlock()

	var fitting []PaintingVariantDef
	maxArea := 0
	for _, v := range allPaintingVariants {
		if !v.Placeable {
			continue
		}
		if !s.doesPaintingSurviveOnWall(dim, posX, posY, posZ, direction, v.Width, v.Height) {
			continue
		}
		cells := PaintingCoveredBlocks(posX, posY, posZ, direction, v.Width, v.Height)
		if s.hasConflictingHangingLocked(dt, 0, dim, direction, cells) {
			continue
		}
		fitting = append(fitting, v)
		if area := v.Area(); area > maxArea {
			maxArea = area
		}
	}
	if len(fitting) == 0 {
		return nil
	}

	largest := make([]PaintingVariantDef, 0, len(fitting))
	for _, v := range fitting {
		if v.Area() >= maxArea {
			largest = append(largest, v)
		}
	}
	return largest
}

// PlacePainting places a painting when session right-clicks the wall block at
// (clickedX, clickedY, clickedZ) on horizontal face (2..5), choosing randomly
// among the largest-area fitting 26.1.2 variants as in vanilla Painting.create.
func (s *Server) PlacePainting(session *PlayerSession, clickedX, clickedY, clickedZ, face int) (int32, PaintingVariantDef, bool) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return 0, PaintingVariantDef{}, false
	}
	if !IsHorizontalDirection(face) {
		return 0, PaintingVariantDef{}, false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator || snap.GameMode == GameModeAdventure {
		return 0, PaintingVariantDef{}, false
	}
	dim := world.NormalizeDimension(snap.Dimension)

	dx, dy, dz := DirectionOffset(face)
	posX, posY, posZ := clickedX+dx, clickedY+dy, clickedZ+dz
	candidates := s.SelectFittingPaintingVariants(dim, posX, posY, posZ, face)
	if len(candidates) == 0 {
		return 0, PaintingVariantDef{}, false
	}

	dt := s.decorationTracker()
	dt.mu.Lock()
	chosen := candidates[dt.rng.Intn(len(candidates))]
	dt.mu.Unlock()

	entityID, err := s.SpawnPainting(dim, posX, posY, posZ, face, chosen.ID)
	if err != nil || entityID == 0 {
		return 0, PaintingVariantDef{}, false
	}
	s.consumeDecorationItemFromPlayer(session, PaintingItemID)
	return entityID, chosen, true
}

// PaintingState returns a snapshot of the painting state for entityID.
func (s *Server) PaintingState(entityID int32) (PaintingState, bool) {
	if s == nil {
		return PaintingState{}, false
	}
	dt := s.decorationTracker()
	dt.mu.RLock()
	defer dt.mu.RUnlock()
	pt, ok := dt.paintings[entityID]
	if !ok || pt == nil {
		return PaintingState{}, false
	}
	return *pt, true
}

// AttackPainting handles left-clicking (attacking) a painting: breaks the
// painting, removes the entity, plays entity.painting.break, and drops
// minecraft:painting.
func (s *Server) AttackPainting(session *PlayerSession, entityID int32) (handled bool, broken bool) {
	if s == nil || s.entities == nil {
		return false, false
	}
	if session != nil {
		snap := session.Snapshot()
		if snap.GameMode == GameModeSpectator || snap.Health <= 0 {
			return false, false
		}
	}
	ent := s.entities.Get(entityID)
	if ent == nil || ent.TypeName != EntityTypePainting {
		return false, false
	}
	if session != nil && !isWithinDecorationReach(session.Snapshot(), ent) {
		return false, false
	}

	dt := s.decorationTracker()
	dt.mu.Lock()
	_, ok := dt.paintings[entityID]
	if !ok {
		dt.mu.Unlock()
		return false, false
	}
	delete(dt.paintings, entityID)
	dt.mu.Unlock()

	s.breakAndRemovePainting(ent, true)
	return true, true
}

func (s *Server) breakAndRemovePainting(ent *world.Entity, dropItem bool) {
	if s == nil || ent == nil {
		return
	}
	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	s.entities.Remove(ent.ID)
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
		encodeRemoveEntitiesPacket(nil, []int32{ent.ID}))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:entity.painting.break", SoundSourceBlocks, ent.X+0.5, ent.Y+0.5, ent.Z+0.5, 1.0, 1.0, 0))
	if dropItem {
		if stack := world.NewNamedItemStack(PaintingItemID, 1); !stack.IsEmpty() {
			s.SpawnItemEntityInDimension(dim, ent.X+0.5, ent.Y+0.25, ent.Z+0.5, stack)
		}
	}
}
