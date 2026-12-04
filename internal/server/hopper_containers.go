// Hopper container adapters and block-entity state for chiseled bookshelves,
// crafters, composters, chests, barrels, shulker boxes, and furnaces.

package server

import (
	"strconv"
	"strings"

	"regionio/internal/nbt"
	"regionio/internal/world"
)

// --- Chiseled Bookshelf (`minecraft:chiseled_bookshelf`) State & Hopper API ---

// IsChiseledBookshelfBlock reports whether state is a `minecraft:chiseled_bookshelf`.
func IsChiseledBookshelfBlock(state uint16) bool {
	return world.BlockName(state) == "minecraft:chiseled_bookshelf"
}

// IsChiseledBookshelfBook reports whether stack is in the vanilla 26.1.2
// `#minecraft:bookshelf_books` item tag (book, enchanted_book, writable_book,
// written_book, knowledge_book).
func IsChiseledBookshelfBook(stack world.ItemStack) bool {
	if stack.IsEmpty() || stack.Count <= 0 {
		return false
	}
	switch canonicalResourceName(stack.ResolvedID()) {
	case "minecraft:book",
		"minecraft:enchanted_book",
		"minecraft:writable_book",
		"minecraft:written_book",
		"minecraft:knowledge_book":
		return true
	default:
		return false
	}
}

func (s *Server) getOrCreateChiseledBookshelfLocked(hs *serverHopperState, dim string, cache *world.Cache, x, y, z int) *ChiseledBookshelfBlockEntity {
	normDim := normalizeHopperDim(dim)
	key := hopperBlockKey{dim: normDim, x: x, y: y, z: z}
	cb := hs.bookshelves[key]
	if cb == nil {
		cb = &ChiseledBookshelfBlockEntity{
			Dimension:          normDim,
			X:                  x,
			Y:                  y,
			Z:                  z,
			LastInteractedSlot: -1,
		}
		if cache != nil {
			st := cache.GetBlock(x, y, z)
			if IsChiseledBookshelfBlock(st) {
				props := world.BlockProperties(st)
				for i := 0; i < ChiseledBookshelfSlotCount; i++ {
					propName := "slot_" + strconv.Itoa(i) + "_occupied"
					if props[propName] == "true" {
						cb.Slots[i] = world.NewNamedItemStack("minecraft:book", 1)
						cb.LastInteractedSlot = i
					}
				}
			}
		}
		hs.bookshelves[key] = cb
	}
	return cb
}

// GetChiseledBookshelfAt returns a snapshot of the ChiseledBookshelfBlockEntity at (dim, x, y, z).
func (s *Server) GetChiseledBookshelfAt(dim string, x, y, z int) (*ChiseledBookshelfBlockEntity, bool) {
	if s == nil {
		return nil, false
	}
	normDim := normalizeHopperDim(dim)
	cache := s.DimensionChunks(normDim)
	hs := s.hopperState()
	hs.mu.Lock()
	cb, ok := hs.bookshelves[hopperBlockKey{dim: normDim, x: x, y: y, z: z}]
	if !ok && cache != nil && IsChiseledBookshelfBlock(cache.GetBlock(x, y, z)) {
		cb = s.getOrCreateChiseledBookshelfLocked(hs, normDim, cache, x, y, z)
		ok = true
	}
	var cp *ChiseledBookshelfBlockEntity
	if ok && cb != nil {
		cp = cb.Clone()
	}
	hs.mu.Unlock()
	return cp, cp != nil
}

// SetChiseledBookshelfSlot sets slot (0..5) of a `minecraft:chiseled_bookshelf`
// at (dim, x, y, z), updates `slot_<i>_occupied` on the block state, sets
// `LastInteractedSlot = slot`, and updates adjacent comparators.
func (s *Server) SetChiseledBookshelfSlot(dim string, x, y, z, slot int, stack world.ItemStack, meta ItemMeta) bool {
	if s == nil || slot < 0 || slot >= ChiseledBookshelfSlotCount {
		return false
	}
	if !stack.IsEmpty() && !IsChiseledBookshelfBook(stack) {
		return false
	}
	normDim := normalizeHopperDim(dim)
	cache := s.BindNoteBlockAndJukeboxRedstone(normDim)
	hs := s.hopperState()
	hs.mu.Lock()
	cb := s.getOrCreateChiseledBookshelfLocked(hs, normDim, cache, x, y, z)
	occupiedStr := "false"
	if stack.IsEmpty() || stack.Count <= 0 {
		cb.Slots[slot] = world.ItemStack{}
		cb.SlotMeta[slot] = ItemMeta{}
	} else {
		cb.Slots[slot] = world.NewNamedItemStack(stack.ResolvedID(), 1)
		cb.SlotMeta[slot] = meta.Clone()
		occupiedStr = "true"
	}
	cb.LastInteractedSlot = slot
	hs.mu.Unlock()

	if cache != nil {
		st := cache.GetBlock(x, y, z)
		if IsChiseledBookshelfBlock(st) {
			propName := "slot_" + strconv.Itoa(slot) + "_occupied"
			if nextSt, ok := world.WithBlockProperty(st, propName, occupiedStr); ok && nextSt != st {
				_, res := cache.ApplyBlockWithUpdates(x, y, z, nextSt)
				s.broadcastBlockUpdateInDim(normDim, x, y, z, nextSt)
				for _, ch := range res.Changes {
					s.broadcastBlockUpdateInDim(normDim, ch.Pos.X, ch.Pos.Y, ch.Pos.Z, ch.NewState)
				}
			}
		}
	}
	s.syncShowcaseChunkInMemory(normDim, x, z)
	s.updateHopperComparatorsAndBroadcast(normDim, x, y, z)
	return true
}

// ChiseledBookshelfComparatorSignalAt returns the redstone comparator output
// (0..6, equal to LastInteractedSlot + 1) for a `minecraft:chiseled_bookshelf`
// at (dim, x, y, z), matching vanilla ChiseledBookshelfBlock.getAnalogOutputSignal.
func (s *Server) ChiseledBookshelfComparatorSignalAt(dim string, x, y, z int) int {
	if s == nil {
		return 0
	}
	normDim := normalizeHopperDim(dim)
	if cache := s.DimensionChunks(normDim); cache != nil {
		st := cache.GetBlock(x, y, z)
		if st != world.StateAir && !IsChiseledBookshelfBlock(st) {
			return 0
		}
	}
	hs := s.hopperState()
	hs.mu.Lock()
	cb := hs.bookshelves[hopperBlockKey{dim: normDim, x: x, y: y, z: z}]
	if cb == nil {
		hs.mu.Unlock()
		return 0
	}
	last := cb.LastInteractedSlot
	hs.mu.Unlock()
	if last < 0 || last >= ChiseledBookshelfSlotCount {
		return 0
	}
	return last + 1
}

// HopperInsertIntoChiseledBookshelf inserts 1 book item into the first unoccupied
// slot (0..5) of the `minecraft:chiseled_bookshelf` at (dim, x, y, z).
func (s *Server) HopperInsertIntoChiseledBookshelf(dim string, x, y, z int, stack world.ItemStack, meta ItemMeta) bool {
	if s == nil || !IsChiseledBookshelfBook(stack) {
		return false
	}
	normDim := normalizeHopperDim(dim)
	cache := s.BindNoteBlockAndJukeboxRedstone(normDim)
	hs := s.hopperState()
	hs.mu.Lock()
	cb := s.getOrCreateChiseledBookshelfLocked(hs, normDim, cache, x, y, z)
	targetSlot := -1
	for i := 0; i < ChiseledBookshelfSlotCount; i++ {
		if cb.Slots[i].IsEmpty() {
			targetSlot = i
			break
		}
	}
	hs.mu.Unlock()
	if targetSlot < 0 {
		return false
	}
	return s.SetChiseledBookshelfSlot(normDim, x, y, z, targetSlot, world.NewNamedItemStack(stack.ResolvedID(), 1), meta)
}

// HopperExtractFromChiseledBookshelf extracts 1 book item from the first occupied
// slot (0..5) of the `minecraft:chiseled_bookshelf` at (dim, x, y, z).
func (s *Server) HopperExtractFromChiseledBookshelf(dim string, x, y, z int) (world.ItemStack, ItemMeta, bool) {
	if s == nil {
		return world.ItemStack{}, ItemMeta{}, false
	}
	normDim := normalizeHopperDim(dim)
	cache := s.BindNoteBlockAndJukeboxRedstone(normDim)
	hs := s.hopperState()
	hs.mu.Lock()
	cb := s.getOrCreateChiseledBookshelfLocked(hs, normDim, cache, x, y, z)
	targetSlot := -1
	var extracted world.ItemStack
	var meta ItemMeta
	for i := 0; i < ChiseledBookshelfSlotCount; i++ {
		if !cb.Slots[i].IsEmpty() && cb.Slots[i].Count > 0 {
			targetSlot = i
			extracted = cb.Slots[i]
			meta = cb.SlotMeta[i].Clone()
			break
		}
	}
	hs.mu.Unlock()
	if targetSlot < 0 {
		return world.ItemStack{}, ItemMeta{}, false
	}
	s.SetChiseledBookshelfSlot(normDim, x, y, z, targetSlot, world.ItemStack{}, ItemMeta{})
	return extracted, meta, true
}

// --- Crafter (`minecraft:crafter`) State & Hopper API ---

// IsCrafterBlock reports whether state is a `minecraft:crafter`.
func IsCrafterBlock(state uint16) bool {
	return world.BlockName(state) == "minecraft:crafter"
}

func isCrafterBlockEntityID(id string) bool {
	return canonicalResourceName(id) == "minecraft:crafter"
}

func (s *Server) ensureCraftersLoadedLocked(hs *serverHopperState) {
	if hs.loadedCrafterStore {
		return
	}
	hs.loadedCrafterStore = true
	if s == nil {
		return
	}
	tm := s.crafterTimers()
	for _, dim := range []string{world.DimensionOverworld, world.DimensionNether, world.DimensionEnd} {
		var store *world.Store
		if dim == world.DimensionOverworld {
			store = s.activeFurnaceStore()
		}
		if store == nil {
			if cache := s.loadedDimensionCache(dim); cache != nil {
				store = cache.Store()
			}
		}
		if store == nil {
			continue
		}
		comps, err := store.LoadAllBlockEntities(isCrafterBlockEntityID)
		if err != nil {
			continue
		}
		for _, comp := range comps {
			cr, ok := DecodeCrafterBlockEntityNBT(comp, dim)
			if !ok || cr == nil {
				continue
			}
			key := hopperBlockKey{dim: cr.Dimension, x: cr.X, y: cr.Y, z: cr.Z}
			if _, exists := hs.crafters[key]; !exists {
				hs.crafters[key] = cr
				if cr.CraftingTicksRemaining > 0 {
					tm.mu.Lock()
					tm.timers[key] = cr.CraftingTicksRemaining
					tm.mu.Unlock()
				}
			}
			hs.loadedCrafterChunk[hopperChunkKey{dim: cr.Dimension, cx: int32(cr.X >> 4), cz: int32(cr.Z >> 4)}] = true
		}
	}
}

func (s *Server) ensureChunkCraftersLoadedLocked(hs *serverHopperState, dim string, cx, cz int32) {
	s.ensureCraftersLoadedLocked(hs)
	normDim := normalizeHopperDim(dim)
	ck := hopperChunkKey{dim: normDim, cx: cx, cz: cz}
	if hs.loadedCrafterChunk[ck] {
		return
	}
	hs.loadedCrafterChunk[ck] = true
	if s == nil {
		return
	}
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return
	}
	tm := s.crafterTimers()
	if comps, err := cache.LoadChunkBlockEntities(cx, cz, isCrafterBlockEntityID); err == nil {
		for _, comp := range comps {
			cr, ok := DecodeCrafterBlockEntityNBT(comp, normDim)
			if !ok || cr == nil {
				continue
			}
			key := hopperBlockKey{dim: normDim, x: cr.X, y: cr.Y, z: cr.Z}
			if _, exists := hs.crafters[key]; !exists {
				hs.crafters[key] = cr
				if cr.CraftingTicksRemaining > 0 {
					tm.mu.Lock()
					tm.timers[key] = cr.CraftingTicksRemaining
					tm.mu.Unlock()
				}
			}
		}
	}
	for _, sbe := range cache.LoadedChunkStructureBlockEntities(cx, cz) {
		if !isCrafterBlockEntityID(sbe.ID) {
			continue
		}
		key := hopperBlockKey{dim: normDim, x: sbe.X, y: sbe.Y, z: sbe.Z}
		if _, exists := hs.crafters[key]; exists {
			continue
		}
		cr := &CrafterBlockEntity{
			Dimension:     normDim,
			X:             sbe.X,
			Y:             sbe.Y,
			Z:             sbe.Z,
			LootTable:     canonicalResourceName(sbe.LootTable),
			LootTableSeed: sbe.LootTableSeed,
		}
		if sbe.LootTable == "" {
			for _, item := range sbe.Items {
				if item.Slot >= 0 && int(item.Slot) < CrafterSlotCount && item.ItemID != "" && item.Count > 0 {
					cr.Slots[item.Slot] = world.NewNamedItemStack(item.ItemID, int32(item.Count))
					if item.PotionID != "" {
						cr.SlotPotions[item.Slot] = strings.TrimPrefix(canonicalResourceName(item.PotionID), "minecraft:")
					}
				}
			}
		}
		hs.crafters[key] = cr
	}
}

func (s *Server) getOrCreateCrafterLocked(hs *serverHopperState, dim string, x, y, z int) *CrafterBlockEntity {
	normDim := normalizeHopperDim(dim)
	s.ensureChunkCraftersLoadedLocked(hs, normDim, int32(x>>4), int32(z>>4))
	key := hopperBlockKey{dim: normDim, x: x, y: y, z: z}
	cr := hs.crafters[key]
	if cr == nil {
		triggered := false
		if cache := s.DimensionChunks(normDim); cache != nil {
			triggered = CrafterTriggered(cache.GetBlock(x, y, z))
		}
		cr = &CrafterBlockEntity{
			Dimension: normDim,
			X:         x,
			Y:         y,
			Z:         z,
			Triggered: triggered,
		}
		hs.crafters[key] = cr
	}
	return cr
}

// GetCrafterAt returns a snapshot of the CrafterBlockEntity at (dim, x, y, z).
func (s *Server) GetCrafterAt(dim string, x, y, z int) (*CrafterBlockEntity, bool) {
	if s == nil {
		return nil, false
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	hs.mu.Lock()
	s.ensureChunkCraftersLoadedLocked(hs, normDim, int32(x>>4), int32(z>>4))
	key := hopperBlockKey{dim: normDim, x: x, y: y, z: z}
	cr, ok := hs.crafters[key]
	var cp *CrafterBlockEntity
	if ok && cr != nil {
		cp = cr.Clone()
	}
	hs.mu.Unlock()
	if cp != nil {
		tm := s.crafterTimers()
		tm.mu.Lock()
		if rem, active := tm.timers[key]; active && rem > 0 {
			cp.CraftingTicksRemaining = rem
		}
		tm.mu.Unlock()
	}
	return cp, cp != nil
}

// SetCrafterSlot sets slot (0..8) in the `minecraft:crafter` at (dim, x, y, z).
func (s *Server) SetCrafterSlot(dim string, x, y, z, slot int, stack world.ItemStack, meta ItemMeta) bool {
	if s == nil || slot < 0 || slot >= CrafterSlotCount {
		return false
	}
	normDim := normalizeHopperDim(dim)
	s.BindNoteBlockAndJukeboxRedstone(normDim)
	hs := s.hopperState()
	hs.mu.Lock()
	cr := s.getOrCreateCrafterLocked(hs, normDim, x, y, z)
	_ = s.unpackCrafterLootTableLocked(cr)
	if stack.IsEmpty() || stack.Count <= 0 {
		cr.Slots[slot] = world.ItemStack{}
		cr.SlotMeta[slot] = ItemMeta{}
		cr.SlotPotions[slot] = ""
		cr.SlotShulker[slot] = nil
		cr.SlotComponents[slot] = nil
	} else {
		if cr.Disabled[slot] {
			cr.Disabled[slot] = false
		}
		if stack.ItemID <= 0 && stack.ID != "" {
			stack = world.NewNamedItemStack(stack.ID, stack.Count)
		} else {
			stack = world.NewItemStack(stack.ResolvedItemID(), stack.Count)
		}
		cr.Slots[slot] = stack
		cr.SlotMeta[slot] = meta.Clone()
	}
	hs.mu.Unlock()
	_ = s.SaveChunkCrafters(normDim, int32(x>>4), int32(z>>4))
	s.syncShowcaseChunkInMemory(normDim, x, z)
	s.updateHopperComparatorsAndBroadcast(normDim, x, y, z)
	return true
}

// SetCrafterSlotDisabled sets whether slot (0..8) of the `minecraft:crafter` at
// (dim, x, y, z) is disabled (locked against item insertion), and updates
// adjacent comparators.
func (s *Server) SetCrafterSlotDisabled(dim string, x, y, z, slot int, disabled bool) bool {
	if s == nil || slot < 0 || slot >= CrafterSlotCount {
		return false
	}
	normDim := normalizeHopperDim(dim)
	s.BindNoteBlockAndJukeboxRedstone(normDim)
	hs := s.hopperState()
	hs.mu.Lock()
	cr := s.getOrCreateCrafterLocked(hs, normDim, x, y, z)
	cr.Disabled[slot] = disabled
	hs.mu.Unlock()
	_ = s.SaveChunkCrafters(normDim, int32(x>>4), int32(z>>4))
	s.syncShowcaseChunkInMemory(normDim, x, z)
	s.updateHopperComparatorsAndBroadcast(normDim, x, y, z)
	return true
}

// CrafterComparatorSignalAt returns the redstone comparator signal (0..9) for
// a `minecraft:crafter` at (dim, x, y, z), equal to the number of slots (0..8)
// that are either non-empty or disabled (matching vanilla CrafterBlockEntity.getRedstoneSignal).
func (s *Server) CrafterComparatorSignalAt(dim string, x, y, z int) int {
	if s == nil {
		return 0
	}
	normDim := normalizeHopperDim(dim)
	if cache := s.DimensionChunks(normDim); cache != nil {
		st := cache.GetBlock(x, y, z)
		if st != world.StateAir && !IsCrafterBlock(st) {
			return 0
		}
	}
	hs := s.hopperState()
	hs.mu.Lock()
	s.ensureChunkCraftersLoadedLocked(hs, normDim, int32(x>>4), int32(z>>4))
	cr := hs.crafters[hopperBlockKey{dim: normDim, x: x, y: y, z: z}]
	if cr == nil {
		hs.mu.Unlock()
		return 0
	}
	unpacked := s.unpackCrafterLootTableLocked(cr)
	sig := 0
	for i := 0; i < CrafterSlotCount; i++ {
		if (!cr.Slots[i].IsEmpty() && cr.Slots[i].Count > 0) || cr.Disabled[i] {
			sig++
		}
	}
	hs.mu.Unlock()
	if unpacked {
		_ = s.SaveChunkCrafters(normDim, int32(x>>4), int32(z>>4))
	}
	return sig
}

// HopperInsertIntoCrafter inserts 1 item into the `minecraft:crafter` at
// (dim, x, y, z) following vanilla CrafterBlockEntity.canPlaceItem:
//   - Disabled slots are skipped.
//   - If any enabled slot is empty, inserts into the first empty enabled slot.
//   - Otherwise, inserts into the enabled slot containing the same item (with
//     count < maxStackSize) that currently has the smallest stack count.
func (s *Server) HopperInsertIntoCrafter(dim string, x, y, z int, stack world.ItemStack, meta ItemMeta) bool {
	if s == nil || stack.IsEmpty() || stack.Count <= 0 {
		return false
	}
	normDim := normalizeHopperDim(dim)
	s.BindNoteBlockAndJukeboxRedstone(normDim)
	maxStack := DispenserItemMaxStackSize(stack)
	itemID := stack.ResolvedItemID()
	single := world.NewItemStack(itemID, 1)
	if single.IsEmpty() {
		single = world.NewNamedItemStack(stack.ResolvedID(), 1)
	}

	hs := s.hopperState()
	hs.mu.Lock()
	cr := s.getOrCreateCrafterLocked(hs, normDim, x, y, z)
	_ = s.unpackCrafterLootTableLocked(cr)

	// 1. Prefer the first empty enabled slot.
	for i := 0; i < CrafterSlotCount; i++ {
		if cr.Disabled[i] {
			continue
		}
		if cr.Slots[i].IsEmpty() || cr.Slots[i].Count <= 0 {
			cr.Slots[i] = single
			cr.SlotMeta[i] = meta.Clone()
			hs.mu.Unlock()
			_ = s.SaveChunkCrafters(normDim, int32(x>>4), int32(z>>4))
			s.updateHopperComparatorsAndBroadcast(normDim, x, y, z)
			return true
		}
	}

	// 2. Otherwise, merge into the matching enabled slot with the smallest stack count.
	bestSlot := -1
	bestCount := int32(maxStack)
	if maxStack > 1 {
		for i := 0; i < CrafterSlotCount; i++ {
			if cr.Disabled[i] {
				continue
			}
			cur := cr.Slots[i]
			if cur.ResolvedItemID() == itemID && dispenserItemMetaEqual(cr.SlotMeta[i], meta) && cur.Count < bestCount {
				bestCount = cur.Count
				bestSlot = i
			}
		}
	}
	if bestSlot >= 0 {
		next := world.NewItemStack(itemID, cr.Slots[bestSlot].Count+1)
		if next.IsEmpty() {
			next = world.NewNamedItemStack(stack.ResolvedID(), cr.Slots[bestSlot].Count+1)
		}
		cr.Slots[bestSlot] = next
		hs.mu.Unlock()
		_ = s.SaveChunkCrafters(normDim, int32(x>>4), int32(z>>4))
		s.updateHopperComparatorsAndBroadcast(normDim, x, y, z)
		return true
	}
	hs.mu.Unlock()
	return false
}

// HopperExtractFromCrafter extracts 1 item from the first non-empty slot (0..8)
// of the `minecraft:crafter` at (dim, x, y, z).
func (s *Server) HopperExtractFromCrafter(dim string, x, y, z int) (world.ItemStack, ItemMeta, bool) {
	if s == nil {
		return world.ItemStack{}, ItemMeta{}, false
	}
	normDim := normalizeHopperDim(dim)
	s.BindNoteBlockAndJukeboxRedstone(normDim)
	hs := s.hopperState()
	hs.mu.Lock()
	s.ensureChunkCraftersLoadedLocked(hs, normDim, int32(x>>4), int32(z>>4))
	cr := hs.crafters[hopperBlockKey{dim: normDim, x: x, y: y, z: z}]
	if cr == nil {
		hs.mu.Unlock()
		return world.ItemStack{}, ItemMeta{}, false
	}
	_ = s.unpackCrafterLootTableLocked(cr)
	for i := 0; i < CrafterSlotCount; i++ {
		cur := cr.Slots[i]
		if cur.IsEmpty() || cur.Count <= 0 {
			continue
		}
		out := world.NewItemStack(cur.ResolvedItemID(), 1)
		if out.IsEmpty() {
			out = world.NewNamedItemStack(cur.ResolvedID(), 1)
		}
		meta := cr.SlotMeta[i].Clone()
		if cur.Count <= 1 {
			cr.Slots[i] = world.ItemStack{}
			cr.SlotMeta[i] = ItemMeta{}
			cr.SlotPotions[i] = ""
			cr.SlotShulker[i] = nil
			cr.SlotComponents[i] = nil
		} else {
			next := world.NewItemStack(cur.ResolvedItemID(), cur.Count-1)
			if next.IsEmpty() {
				next = world.NewNamedItemStack(cur.ResolvedID(), cur.Count-1)
			}
			cr.Slots[i] = next
		}
		hs.mu.Unlock()
		_ = s.SaveChunkCrafters(normDim, int32(x>>4), int32(z>>4))
		s.updateHopperComparatorsAndBroadcast(normDim, x, y, z)
		return out, meta, true
	}
	hs.mu.Unlock()
	return world.ItemStack{}, ItemMeta{}, false
}

// --- Composter (`minecraft:composter`) Hopper & Dropper API ---

// CompostChanceForItem returns the vanilla 26.1.2 composting probability
// (0.30, 0.50, 0.65, 0.85, or 1.00) for itemID, or 0 if not compostable.
func CompostChanceForItem(itemID string) float32 {
	return world.CompostChanceForItem(itemID)
}

// HopperInsertIntoComposter attempts to insert 1 compostable item into the
// `minecraft:composter` at (dim, x, y, z) from `entryFace` ("up" when pushed by
// a hopper above facing "down").
// In vanilla ComposterBlock, hoppers can only insert from the top ("up"), and
// only when level < 7. Reaching level 7 schedules maturation to level 8.
func (s *Server) HopperInsertIntoComposter(dim string, x, y, z int, entryFace string, stack world.ItemStack) bool {
	if s == nil || stack.IsEmpty() || stack.Count <= 0 {
		return false
	}
	if strings.ToLower(entryFace) != "up" {
		return false
	}
	chance := CompostChanceForItem(stack.ResolvedID())
	if chance <= 0 {
		return false
	}
	normDim := normalizeHopperDim(dim)
	cache := s.BindNoteBlockAndJukeboxRedstone(normDim)
	if cache == nil {
		return false
	}
	state := cache.GetBlock(x, y, z)
	if world.BlockName(state) != "minecraft:composter" {
		return false
	}
	props := world.BlockProperties(state)
	lvl, _ := strconv.Atoi(props["level"])
	if lvl >= 7 {
		return false
	}

	ds := s.dispenserState()
	ds.mu.Lock()
	roll := ds.rng.Float64()
	ds.mu.Unlock()

	nextLvl := lvl
	if lvl == 0 || roll < float64(chance) {
		nextLvl = lvl + 1
	}
	if nextLvl > lvl {
		if nextSt, ok := world.WithBlockProperty(state, "level", strconv.Itoa(nextLvl)); ok {
			s.setDispenserWorldBlock(normDim, cache, x, y, z, nextSt)
		}
		if nextLvl == 7 {
			hs := s.hopperState()
			hs.mu.Lock()
			hs.composterPending[hopperBlockKey{dim: normDim, x: x, y: y, z: z}] = 1
			hs.mu.Unlock()
		}
	}
	s.BroadcastDimensionChunk(normDim, int32(x>>4), int32(z>>4), PlayLevelEventCB,
		EncodeLevelEventPacket(LevelEventComposterFill, x, y, z, boolToInt32(nextLvl > lvl), false))
	return true
}

func boolToInt32(b bool) int32 {
	if b {
		return 1
	}
	return 0
}

// HopperExtractFromComposter attempts to extract 1 `minecraft:bone_meal` from
// the bottom of a ready `minecraft:composter` (level == 8, or level == 7 whose
// maturation timer has elapsed) at (dim, x, y, z), resetting its level to 0.
func (s *Server) HopperExtractFromComposter(dim string, x, y, z int) (world.ItemStack, bool) {
	if s == nil {
		return world.ItemStack{}, false
	}
	normDim := normalizeHopperDim(dim)
	cache := s.BindNoteBlockAndJukeboxRedstone(normDim)
	if cache == nil {
		return world.ItemStack{}, false
	}
	state := cache.GetBlock(x, y, z)
	if world.BlockName(state) != "minecraft:composter" {
		return world.ItemStack{}, false
	}
	props := world.BlockProperties(state)
	lvl, _ := strconv.Atoi(props["level"])
	if lvl == 7 {
		hs := s.hopperState()
		hs.mu.Lock()
		key := hopperBlockKey{dim: normDim, x: x, y: y, z: z}
		rem, exists := hs.composterPending[key]
		if !exists || rem <= 0 {
			delete(hs.composterPending, key)
			lvl = 8
		}
		hs.mu.Unlock()
	}
	if lvl != 8 {
		return world.ItemStack{}, false
	}
	if nextSt, ok := world.WithBlockProperty(state, "level", "0"); ok {
		s.setDispenserWorldBlock(normDim, cache, x, y, z, nextSt)
	}
	return world.NewNamedItemStack("minecraft:bone_meal", 1), true
}

// --- Generic Container Push & Pull (All 26.1.2 Containers) ---

// IsHopperContainerBlock reports whether state is any container block that a
// hopper can push items into or pull items from.
func IsHopperContainerBlock(state uint16) bool {
	if state == world.StateAir {
		return false
	}
	if world.IsCopperChestBlock(state) {
		return true
	}
	name := world.BlockName(state)
	switch name {
	case "minecraft:hopper",
		"minecraft:chest", "minecraft:trapped_chest", "minecraft:barrel",
		"minecraft:furnace", "minecraft:blast_furnace", "minecraft:smoker",
		"minecraft:brewing_stand",
		"minecraft:dispenser", "minecraft:dropper",
		"minecraft:jukebox",
		"minecraft:composter",
		"minecraft:chiseled_bookshelf",
		"minecraft:crafter",
		"minecraft:decorated_pot":
		return true
	}
	return IsShulkerBoxItemOrBlock(name)
}

// doubleChestPartnerPos returns the coordinates of the paired second chest block
// when state is a `type="left"` or `type="right"` double chest, and whether this
// half is the first (upper) 27 slots of the combined 54-slot double chest.
func doubleChestPartnerPos(cache *world.Cache, x, y, z int, state uint16) (px, py, pz int, thisFirst bool, ok bool) {
	if cache == nil {
		return 0, 0, 0, false, false
	}
	name := world.BlockName(state)
	isCopperChest := world.IsCopperChestBlock(state)
	if name != "minecraft:chest" && name != "minecraft:trapped_chest" && !isCopperChest {
		return 0, 0, 0, false, false
	}
	props := world.BlockProperties(state)
	chestType := props["type"]
	if chestType != "left" && chestType != "right" {
		return 0, 0, 0, false, false
	}
	facing := props["facing"]
	var dx, dz int
	// In vanilla ChestBlock.getConnectedDirection:
	// "left" connects clockwise of facing; "right" connects counter-clockwise.
	switch facing {
	case "north":
		if chestType == "left" {
			dx = 1 // east
		} else {
			dx = -1 // west
		}
	case "south":
		if chestType == "left" {
			dx = -1 // west
		} else {
			dx = 1 // east
		}
	case "west":
		if chestType == "left" {
			dz = -1 // north
		} else {
			dz = 1 // south
		}
	case "east":
		if chestType == "left" {
			dz = 1 // south
		} else {
			dz = -1 // north
		}
	default:
		return 0, 0, 0, false, false
	}
	nx, ny, nz := x+dx, y, z+dz
	nState := cache.GetBlock(nx, ny, nz)
	if world.BlockName(nState) != name && !(isCopperChest && world.IsCopperChestBlock(nState)) {
		return 0, 0, 0, false, false
	}
	nProps := world.BlockProperties(nState)
	if nProps["facing"] != facing || nProps["type"] == chestType || nProps["type"] == "single" {
		return 0, 0, 0, false, false
	}
	// In vanilla ChestBlock.DOUBLE_COMBINER, "right" is the first (top 27 slots) container.
	return nx, ny, nz, chestType == "right", true
}

func (s *Server) hopperInsertIntoChestOrBarrel(dim string, cache *world.Cache, x, y, z int, state uint16, single world.ItemStack) bool {
	return s.hopperInsertIntoChestOrBarrelWithMeta(dim, cache, x, y, z, state, single, ItemMeta{}, "", nil, nil)
}

func (s *Server) hopperInsertIntoChestOrBarrelWithMeta(
	dim string,
	cache *world.Cache,
	x, y, z int,
	state uint16,
	single world.ItemStack,
	meta ItemMeta,
	potionType string,
	shulker *[ChestSlotCount]world.ItemStack,
	rawComp *nbt.Compound,
) bool {
	normDim := normalizeHopperDim(dim)
	type chestCoord struct{ x, y, z int }
	var targets []chestCoord
	if pX, pY, pZ, thisFirst, isDouble := doubleChestPartnerPos(cache, x, y, z, state); isDouble {
		if thisFirst {
			targets = []chestCoord{{x, y, z}, {pX, pY, pZ}}
		} else {
			targets = []chestCoord{{pX, pY, pZ}, {x, y, z}}
		}
	} else {
		targets = []chestCoord{{x, y, z}}
	}

	maxStack := DispenserItemMaxStackSize(single)
	itemID := single.ResolvedItemID()
	if maxStack > 1 {
		for _, h := range targets {
			slots := s.ChestSlotsInDim(normDim, h.x, h.y, h.z)
			for i := 0; i < ChestSlotCount; i++ {
				cur := slots[i]
				if cur.IsEmpty() || cur.ResolvedItemID() != itemID || cur.Count >= maxStack {
					continue
				}
				curMeta, curPot, curComp := s.GetChestSlotMeta(normDim, h.x, h.y, h.z, i)
				if !dispenserItemMetaEqual(curMeta, meta) || curPot != potionType || (curComp != nil) != (rawComp != nil) {
					continue
				}
				next := world.NewItemStack(itemID, cur.Count+1)
				if next.IsEmpty() {
					next = world.NewNamedItemStack(single.ResolvedID(), cur.Count+1)
				}
				s.SetChestSlotWithMeta(normDim, h.x, h.y, h.z, i, next, meta, potionType, rawComp)
				_ = s.SaveChunkStorageContainers(normDim, int32(h.x>>4), int32(h.z>>4))
				s.updateHopperComparatorsAndBroadcast(normDim, h.x, h.y, h.z)
				_ = s.syncChestViewers(nil, h.x, h.y, h.z)
				return true
			}
		}
	}
	for _, h := range targets {
		slots := s.ChestSlotsInDim(normDim, h.x, h.y, h.z)
		for i := 0; i < ChestSlotCount; i++ {
			if slots[i].IsEmpty() {
				s.setStorageSlotMetaAndComponents(normDim, h.x, h.y, h.z, i, single, meta, ArmorTrim{}, potionType, shulker, rawComp)
				_ = s.SaveChunkStorageContainers(normDim, int32(h.x>>4), int32(h.z>>4))
				s.updateHopperComparatorsAndBroadcast(normDim, h.x, h.y, h.z)
				_ = s.syncChestViewers(nil, h.x, h.y, h.z)
				return true
			}
		}
	}
	return false
}

func (s *Server) hopperExtractFromChestOrBarrel(dim string, cache *world.Cache, x, y, z int, state uint16, canAccept func(world.ItemStack, ItemMeta, string) bool) (world.ItemStack, bool) {
	normDim := normalizeHopperDim(dim)
	if pX, pY, pZ, thisFirst, isDouble := doubleChestPartnerPos(cache, x, y, z, state); isDouble {
		type chestCoord struct{ x, y, z int }
		halves := [2]chestCoord{{x, y, z}, {pX, pY, pZ}}
		if !thisFirst {
			halves = [2]chestCoord{{pX, pY, pZ}, {x, y, z}}
		}
		for _, h := range halves {
			slots := s.ChestSlotsInDim(normDim, h.x, h.y, h.z)
			for i := 0; i < ChestSlotCount; i++ {
				cur := slots[i]
				if cur.IsEmpty() || cur.Count <= 0 {
					continue
				}
				single := world.NewItemStack(cur.ResolvedItemID(), 1)
				if canAccept != nil && !canAccept(single, ItemMeta{}, "") {
					continue
				}
				if cur.Count <= 1 {
					s.SetChestSlotInDim(normDim, h.x, h.y, h.z, i, world.ItemStack{})
				} else {
					s.SetChestSlotInDim(normDim, h.x, h.y, h.z, i, world.NewItemStack(cur.ResolvedItemID(), cur.Count-1))
				}
				s.updateHopperComparatorsAndBroadcast(normDim, h.x, h.y, h.z)
				_ = s.syncChestViewers(nil, h.x, h.y, h.z)
				return single, true
			}
		}
		return world.ItemStack{}, false
	}

	slots := s.ChestSlotsInDim(normDim, x, y, z)
	for i := 0; i < ChestSlotCount; i++ {
		cur := slots[i]
		if cur.IsEmpty() || cur.Count <= 0 {
			continue
		}
		single := world.NewItemStack(cur.ResolvedItemID(), 1)
		if canAccept != nil && !canAccept(single, ItemMeta{}, "") {
			continue
		}
		if cur.Count <= 1 {
			s.SetChestSlotInDim(normDim, x, y, z, i, world.ItemStack{})
		} else {
			s.SetChestSlotInDim(normDim, x, y, z, i, world.NewItemStack(cur.ResolvedItemID(), cur.Count-1))
		}
		s.updateHopperComparatorsAndBroadcast(normDim, x, y, z)
		_ = s.syncChestViewers(nil, x, y, z)
		return single, true
	}
	return world.ItemStack{}, false
}

func (s *Server) hopperExtractFromShulkerBox(dim string, x, y, z int, canAccept func(world.ItemStack, ItemMeta, string) bool) (world.ItemStack, bool) {
	normDim := normalizeHopperDim(dim)
	slots := s.ShulkerBoxSlots(normDim, x, y, z)
	hasAny := false
	for i := 0; i < ChestSlotCount; i++ {
		if !slots[i].IsEmpty() && slots[i].Count > 0 {
			hasAny = true
			break
		}
	}
	if !hasAny && normDim == world.DimensionOverworld {
		slots = s.ChestSlots(x, y, z)
	}
	for i := 0; i < ChestSlotCount; i++ {
		cur := slots[i]
		if cur.IsEmpty() || cur.Count <= 0 {
			continue
		}
		single := world.NewItemStack(cur.ResolvedItemID(), 1)
		if canAccept != nil && !canAccept(single, ItemMeta{}, "") {
			continue
		}
		if cur.Count <= 1 {
			slots[i] = world.ItemStack{}
		} else {
			slots[i] = world.NewItemStack(cur.ResolvedItemID(), cur.Count-1)
		}
		s.SetShulkerBoxSlots(normDim, x, y, z, slots)
		if normDim == world.DimensionOverworld {
			s.SetChestSlot(x, y, z, i, slots[i])
		}
		return single, true
	}
	return world.ItemStack{}, false
}

// hopperInsertIntoFurnace inserts 1 item into a furnace, blast_furnace, or smoker
// following vanilla AbstractFurnaceBlockEntity WorldlyContainer rules:
//   - Hopper facing "down" (entering UP face of furnace) -> Slot 0 (input).
//   - Hopper facing horizontal (entering side of furnace) -> Slot 1 (fuel),
//     only if CanPlaceInFurnaceFuelSlot(single) is true (fuel items, or 1 empty bucket).
func (s *Server) hopperInsertIntoFurnace(dim string, x, y, z int, hopperFacing string, single world.ItemStack) bool {
	if s == nil || single.IsEmpty() {
		return false
	}
	slots := s.FurnaceSlots(x, y, z)
	targetSlot := world.FurnaceSlotFuel
	maxStack := DispenserItemMaxStackSize(single)
	if strings.EqualFold(hopperFacing, "down") {
		targetSlot = world.FurnaceSlotInput
	} else {
		if !CanPlaceInFurnaceFuelSlot(single) {
			return false
		}
		// Vanilla AbstractFurnaceBlockEntity.canPlaceItem(1, stack):
		// An empty bucket can only be placed into the fuel slot if the fuel slot
		// does not already contain a bucket (max 1 empty bucket).
		if canonicalResourceName(single.ResolvedID()) == "minecraft:bucket" {
			maxStack = 1
		}
	}
	cur := slots[targetSlot]
	if cur.IsEmpty() {
		if s.SetFurnaceSlot(x, y, z, targetSlot, single) {
			s.updateHopperComparatorsAndBroadcast(dim, x, y, z)
			_ = s.syncFurnaceViewers(nil, x, y, z)
			return true
		}
		return false
	}
	if cur.ResolvedItemID() == single.ResolvedItemID() && cur.Count < maxStack {
		if s.SetFurnaceSlot(x, y, z, targetSlot, world.NewItemStack(cur.ResolvedItemID(), cur.Count+1)) {
			s.updateHopperComparatorsAndBroadcast(dim, x, y, z)
			_ = s.syncFurnaceViewers(nil, x, y, z)
			return true
		}
	}
	return false
}

// hopperExtractFromFurnace extracts 1 item from the bottom (DOWN face) of a
// furnace, blast_furnace, or smoker at (x, y, z) following vanilla
// AbstractFurnaceBlockEntity.SLOTS_FOR_DOWN = {2, 1} and canTakeItemThroughFace:
//   - Slot 2 (output): any item can be extracted.
//   - Slot 1 (fuel): ONLY an empty bucket (`minecraft:bucket`, left over after
//     burning a lava_bucket) can be extracted from the bottom!
func (s *Server) hopperExtractFromFurnace(dim string, x, y, z int, canAccept func(world.ItemStack, ItemMeta, string) bool) (world.ItemStack, bool) {
	slots := s.FurnaceSlots(x, y, z)
	// 1. Check Slot 2 (FurnaceSlotOutput).
	out := slots[world.FurnaceSlotOutput]
	if !out.IsEmpty() && out.Count > 0 {
		single := world.NewItemStack(out.ResolvedItemID(), 1)
		if canAccept == nil || canAccept(single, ItemMeta{}, "") {
			if out.Count <= 1 {
				s.SetFurnaceSlot(x, y, z, world.FurnaceSlotOutput, world.ItemStack{})
			} else {
				s.SetFurnaceSlot(x, y, z, world.FurnaceSlotOutput, world.NewItemStack(out.ResolvedItemID(), out.Count-1))
			}
			s.updateHopperComparatorsAndBroadcast(dim, x, y, z)
			_ = s.syncFurnaceViewers(nil, x, y, z)
			return single, true
		}
	}
	// 2. Check Slot 1 (FurnaceSlotFuel) for an empty bucket ("minecraft:bucket").
	fuel := slots[world.FurnaceSlotFuel]
	if !fuel.IsEmpty() && fuel.Count > 0 && canonicalResourceName(fuel.ResolvedID()) == "minecraft:bucket" {
		single := world.NewItemStack(fuel.ResolvedItemID(), 1)
		if canAccept == nil || canAccept(single, ItemMeta{}, "") {
			if fuel.Count <= 1 {
				s.SetFurnaceSlot(x, y, z, world.FurnaceSlotFuel, world.ItemStack{})
			} else {
				s.SetFurnaceSlot(x, y, z, world.FurnaceSlotFuel, world.NewItemStack(fuel.ResolvedItemID(), fuel.Count-1))
			}
			s.updateHopperComparatorsAndBroadcast(dim, x, y, z)
			_ = s.syncFurnaceViewers(nil, x, y, z)
			return single, true
		}
	}
	return world.ItemStack{}, false
}
