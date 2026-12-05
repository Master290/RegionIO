// Hopper item push/pull transfer engine: hopper-to-hopper transfers, generic
// block push/pull dispatch, and hopper minecart / vehicle container transfers.

package server

import (
	"math"
	"slices"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// --- Hopper <-> Hopper Direct Transfer ---

// HopperInsertIntoHopper attempts to insert 1 item into the `minecraft:hopper`
// at (dim, x, y, z). If the target hopper was completely empty before insertion,
// its TransferCooldown is set to 8 ticks (matching vanilla HopperBlockEntity.tryTakeInItemFromSlot).
func (s *Server) HopperInsertIntoHopper(dim string, x, y, z int, stack world.ItemStack, meta ItemMeta, potionType string) bool {
	if s == nil || stack.IsEmpty() || stack.Count <= 0 {
		return false
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	cache := s.hopperRedstoneCache(hs, normDim)
	return s.hopperInsertIntoHopperWithCtx(hs, normDim, cache, x, y, z, stack, meta, potionType, nil)
}

func (s *Server) hopperInsertIntoHopperWithCtx(
	hs *serverHopperState,
	normDim string,
	cache *world.Cache,
	x, y, z int,
	stack world.ItemStack,
	meta ItemMeta,
	potionType string,
	ctx *hopperTickContext,
) bool {
	if s == nil || stack.IsEmpty() || stack.Count <= 0 {
		return false
	}
	maxStack := hopperItemMaxStackSize(stack)
	itemID := stack.ResolvedItemID()

	hasPlayers := s.hasConnectedPlayers()
	if ctx != nil {
		hasPlayers = ctx.hasPlayers
	}

	hs.mu.Lock()
	be := s.getOrCreateHopperLockedNormalized(hs, normDim, x, y, z)
	wasEmpty := be.IsEmpty()

	// 1. Try merging into an existing matching slot.
	if maxStack > 1 && meta.IsEmpty() && potionType == "" {
		for i := 0; i < HopperBlockSlotCount; i++ {
			cur := be.Slots[i]
			if !cur.IsEmpty() && cur.ResolvedItemID() == itemID &&
				be.SlotMeta[i].IsEmpty() && be.SlotPotions[i] == "" &&
				cur.Count < maxStack {
				be.Slots[i] = hopperStackWithCount(cur, cur.Count+1)
				if wasEmpty && be.TransferCooldown <= 0 {
					be.TransferCooldown = HopperTransferCooldownTicks
				}
				hs.mu.Unlock()
				s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, x, y, z, ctx)
				if hasPlayers {
					_ = s.SyncHopperViewers(nil, x, y, z)
				}
				return true
			}
		}
	}

	// 2. Place into the first empty slot.
	for i := 0; i < HopperBlockSlotCount; i++ {
		if be.Slots[i].IsEmpty() || be.Slots[i].Count <= 0 {
			be.Slots[i] = hopperSingleStack(stack)
			be.SlotMeta[i] = meta.Clone()
			be.SlotPotions[i] = potionType
			if wasEmpty && be.TransferCooldown <= 0 {
				be.TransferCooldown = HopperTransferCooldownTicks
			}
			hs.mu.Unlock()
			s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, x, y, z, ctx)
			if hasPlayers {
				_ = s.SyncHopperViewers(nil, x, y, z)
			}
			return true
		}
	}
	hs.mu.Unlock()
	return false
}

// HopperExtractFromHopper extracts 1 item from the first non-empty slot (0..4)
// of the `minecraft:hopper` at (dim, x, y, z).
func (s *Server) HopperExtractFromHopper(dim string, x, y, z int) (world.ItemStack, ItemMeta, string, bool) {
	if s == nil {
		return world.ItemStack{}, ItemMeta{}, "", false
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	hs.mu.Lock()
	be := hs.hoppers[hopperBlockKey{dim: normDim, x: x, y: y, z: z}]
	if be == nil {
		hs.mu.Unlock()
		return world.ItemStack{}, ItemMeta{}, "", false
	}
	for i := 0; i < HopperBlockSlotCount; i++ {
		cur := be.Slots[i]
		if cur.IsEmpty() || cur.Count <= 0 {
			continue
		}
		out := hopperSingleStack(cur)
		meta := be.SlotMeta[i].Clone()
		pot := be.SlotPotions[i]
		if cur.Count <= 1 {
			be.Slots[i] = world.ItemStack{}
			be.SlotMeta[i] = ItemMeta{}
			be.SlotPotions[i] = ""
			be.SlotShulker[i] = nil
		} else {
			be.Slots[i] = hopperStackWithCount(cur, cur.Count-1)
		}
		hs.mu.Unlock()
		cache := s.hopperRedstoneCache(hs, normDim)
		s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, x, y, z, nil)
		if s.hasConnectedPlayers() {
			_ = s.SyncHopperViewers(nil, x, y, z)
		}
		return out, meta, pot, true
	}
	hs.mu.Unlock()
	return world.ItemStack{}, ItemMeta{}, "", false
}

// --- Generic Block Container Push & Pull Dispatch ---

// TryHopperInsertIntoBlock attempts to push 1 item (`single`, `meta`, `potionType`)
// from a hopper facing `hopperFacing` ("down", "north", "south", "west", "east")
// into the target block (or vehicle container entity) at (dim, tx, ty, tz).
func (s *Server) TryHopperInsertIntoBlock(
	dim string,
	tx, ty, tz int,
	hopperFacing string,
	single world.ItemStack,
	meta ItemMeta,
	potionType string,
) bool {
	if s == nil || single.IsEmpty() || single.Count <= 0 {
		return false
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	cache := s.hopperRedstoneCache(hs, normDim)
	if cache == nil {
		return false
	}
	if single.Count > 1 {
		single = hopperSingleStack(single)
	}
	initHopperLookupTables()
	targetState := cache.GetBlock(tx, ty, tz)
	targetKind := hopperContainerKindTable[targetState]
	return s.tryHopperInsertIntoBlockWithCache(hs, normDim, cache, tx, ty, tz, targetState, targetKind, hopperFacing, single, meta, potionType, nil)
}

func (s *Server) tryHopperInsertIntoBlockWithCache(
	hs *serverHopperState,
	normDim string,
	cache *world.Cache,
	tx, ty, tz int,
	targetState uint16,
	targetKind uint8,
	hopperFacing string,
	single world.ItemStack,
	meta ItemMeta,
	potionType string,
	ctx *hopperTickContext,
) bool {
	switch targetKind {
	case hopperKindHopper:
		return s.hopperInsertIntoHopperWithCtx(hs, normDim, cache, tx, ty, tz, single, meta, potionType, ctx)

	case hopperKindChest, hopperKindBarrel:
		return s.hopperInsertIntoChestOrBarrelWithMetaCtx(normDim, cache, tx, ty, tz, targetState, single, meta, potionType, nil, nil, ctx)

	case hopperKindFurnace:
		return s.hopperInsertIntoFurnaceWithCtx(normDim, cache, tx, ty, tz, hopperFacing, single, ctx)

	case hopperKindBrewingStand:
		entryFace := oppositeDropperDirection(hopperFacing)
		inserted, _ := s.HopperTryInsertIntoBrewingStand(normDim, tx, ty, tz, entryFace, single, potionType)
		return inserted

	case hopperKindShulkerBox:
		if IsShulkerBoxItemOrBlock(single.ResolvedID()) {
			return false
		}
		return s.hopperInsertIntoChestOrBarrelWithMetaCtx(normDim, cache, tx, ty, tz, targetState, single, meta, potionType, nil, nil, ctx)

	case hopperKindJukebox:
		if !IsMusicDiscItem(single) {
			return false
		}
		inserted, _, _ := s.HopperTryInsertIntoJukebox(normDim, tx, ty, tz, single)
		return inserted

	case hopperKindComposter:
		entryFace := oppositeDropperDirection(hopperFacing)
		return s.HopperInsertIntoComposter(normDim, tx, ty, tz, entryFace, single)

	case hopperKindChiseledBookshelf:
		return s.HopperInsertIntoChiseledBookshelf(normDim, tx, ty, tz, single, meta)

	case hopperKindCrafter:
		return s.HopperInsertIntoCrafter(normDim, tx, ty, tz, single, meta)

	case hopperKindDecoratedPot:
		return s.HopperInsertIntoDecoratedPot(normDim, tx, ty, tz, single, meta)

	case hopperKindDispenserDropper:
		return s.HopperInsertIntoDispenser(normDim, tx, ty, tz, single, meta, potionType)
	}

	// If no block container is at (tx, ty, tz), check for a container vehicle
	// entity (chest_minecart, hopper_minecart, *_chest_boat) in that block box.
	return s.tryInsertIntoVehicleContainerAtWithCtx(hs, normDim, tx, ty, tz, single, ctx)
}

// TryHopperExtractFromBlockAbove attempts to pull 1 item from the container
// block (or container vehicle entity) at (dim, sx, sy, sz) into a hopper or
// hopper minecart below it, using `canAccept` to verify that the extracted item
// can fit into the destination slots before mutating the source container.
func (s *Server) TryHopperExtractFromBlockAbove(
	dim string,
	sx, sy, sz int,
	canAccept func(stack world.ItemStack, meta ItemMeta, potionType string) bool,
) (stack world.ItemStack, meta ItemMeta, potionType string, isContainerBlock bool, ok bool) {
	if s == nil {
		return world.ItemStack{}, ItemMeta{}, "", false, false
	}
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	cache := s.hopperRedstoneCache(hs, normDim)
	if cache == nil {
		return world.ItemStack{}, ItemMeta{}, "", false, false
	}
	initHopperLookupTables()
	srcState := cache.GetBlock(sx, sy, sz)
	srcKind := hopperContainerKindTable[srcState]
	return s.tryHopperExtractFromBlockAboveWithCache(hs, normDim, cache, sx, sy, sz, srcState, srcKind, canAccept, nil)
}

func (s *Server) tryHopperExtractFromBlockAboveWithCache(
	hs *serverHopperState,
	normDim string,
	cache *world.Cache,
	sx, sy, sz int,
	srcState uint16,
	srcKind uint8,
	canAccept func(stack world.ItemStack, meta ItemMeta, potionType string) bool,
	ctx *hopperTickContext,
) (stack world.ItemStack, meta ItemMeta, potionType string, isContainerBlock bool, ok bool) {
	if srcKind != hopperKindNone && srcKind != hopperKindComparator {
		switch srcKind {
		case hopperKindHopper:
			// Peek slots first without holding hs.mu across canAccept, so a hopper
			// pulling from another hopper above it never self-deadlocks.
			hs.mu.Lock()
			s.ensureChunkHoppersLoadedNormalizedLocked(hs, normDim, int32(sx>>4), int32(sz>>4))
			be := hs.hoppers[hopperBlockKey{dim: normDim, x: sx, y: sy, z: sz}]
			if be == nil {
				hs.mu.Unlock()
				return world.ItemStack{}, ItemMeta{}, "", true, false
			}
			if canAccept == nil {
				for i := 0; i < HopperBlockSlotCount; i++ {
					cur := be.Slots[i]
					if cur.IsEmpty() || cur.Count <= 0 {
						continue
					}
					single := hopperSingleStack(cur)
					m := be.SlotMeta[i].Clone()
					p := be.SlotPotions[i]
					if cur.Count <= 1 {
						be.Slots[i] = world.ItemStack{}
						be.SlotMeta[i] = ItemMeta{}
						be.SlotPotions[i] = ""
						be.SlotShulker[i] = nil
					} else {
						be.Slots[i] = hopperStackWithCount(cur, cur.Count-1)
					}
					hs.mu.Unlock()
					s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, sx, sy, sz, ctx)
					if (ctx != nil && ctx.hasPlayers) || (ctx == nil && s.hasConnectedPlayers()) {
						_ = s.SyncHopperViewers(nil, sx, sy, sz)
					}
					return single, m, p, true, true
				}
				hs.mu.Unlock()
				return world.ItemStack{}, ItemMeta{}, "", true, false
			}
			snapSlots := be.Slots
			var snapMeta [HopperBlockSlotCount]ItemMeta
			for i := 0; i < HopperBlockSlotCount; i++ {
				snapMeta[i] = be.SlotMeta[i].Clone()
			}
			snapPotions := be.SlotPotions
			hs.mu.Unlock()

			for i := 0; i < HopperBlockSlotCount; i++ {
				cur := snapSlots[i]
				if cur.IsEmpty() || cur.Count <= 0 {
					continue
				}
				single := hopperSingleStack(cur)
				m := snapMeta[i]
				p := snapPotions[i]
				if !canAccept(single, m, p) {
					continue
				}
				hs.mu.Lock()
				live := hs.hoppers[hopperBlockKey{dim: normDim, x: sx, y: sy, z: sz}]
				if live == nil || live.Slots[i].IsEmpty() || live.Slots[i].Count <= 0 {
					hs.mu.Unlock()
					continue
				}
				if live.Slots[i].Count <= 1 {
					live.Slots[i] = world.ItemStack{}
					live.SlotMeta[i] = ItemMeta{}
					live.SlotPotions[i] = ""
					live.SlotShulker[i] = nil
				} else {
					live.Slots[i] = hopperStackWithCount(live.Slots[i], live.Slots[i].Count-1)
				}
				hs.mu.Unlock()
				s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, sx, sy, sz, ctx)
				if (ctx != nil && ctx.hasPlayers) || (ctx == nil && s.hasConnectedPlayers()) {
					_ = s.SyncHopperViewers(nil, sx, sy, sz)
				}
				return single, m, p, true, true
			}
			return world.ItemStack{}, ItemMeta{}, "", true, false

		case hopperKindChest, hopperKindBarrel:
			st, extracted := s.hopperExtractFromChestOrBarrelCtx(normDim, cache, sx, sy, sz, srcState, canAccept, ctx)
			return st, ItemMeta{}, "", true, extracted

		case hopperKindFurnace:
			st, extracted := s.hopperExtractFromFurnaceWithCtx(normDim, cache, sx, sy, sz, canAccept, ctx)
			return st, ItemMeta{}, "", true, extracted

		case hopperKindBrewingStand:
			if canAccept != nil {
				if stand, exists := s.BrewingStandAtInDim(normDim, sx, sy, sz); exists {
					canAny := false
					for _, slotIdx := range [4]int{0, 1, 2, BrewingStandSlotIngredient} {
						cur := stand.Items[slotIdx]
						if cur.IsEmpty() {
							continue
						}
						if slotIdx == BrewingStandSlotIngredient && (IsBrewingIngredient(cur) || IsBrewingFuel(cur)) {
							continue
						}
						pType := ""
						if slotIdx < 3 {
							pType = stand.PotionTypes[slotIdx]
						}
						single := hopperSingleStack(cur)
						if canAccept(single, ItemMeta{}, pType) {
							canAny = true
							break
						}
					}
					if !canAny {
						return world.ItemStack{}, ItemMeta{}, "", true, false
					}
				}
			}
			st, pot, extracted := s.HopperTryExtractFromBrewingStand(normDim, sx, sy, sz)
			return st, ItemMeta{}, pot, true, extracted

		case hopperKindShulkerBox:
			st, extracted := s.hopperExtractFromShulkerBox(normDim, sx, sy, sz, canAccept)
			return st, ItemMeta{}, "", true, extracted

		case hopperKindJukebox:
			if canAccept != nil {
				if jb, exists := s.GetJukeboxAt(normDim, sx, sy, sz); exists && jb.HasRecord() {
					if !canAccept(jb.RecordItem, ItemMeta{}, "") {
						return world.ItemStack{}, ItemMeta{}, "", true, false
					}
				}
			}
			st, extracted, _ := s.HopperTryExtractFromJukebox(normDim, sx, sy, sz)
			return st, ItemMeta{}, "", true, extracted

		case hopperKindComposter:
			if canAccept != nil {
				bm := world.ItemStack{ItemID: hopperBoneMealItemID, ID: "minecraft:bone_meal", Count: 1}
				if bm.ItemID <= 0 {
					bm = world.NewNamedItemStack("minecraft:bone_meal", 1)
				}
				if !canAccept(bm, ItemMeta{}, "") {
					return world.ItemStack{}, ItemMeta{}, "", true, false
				}
			}
			st, extracted := s.HopperExtractFromComposter(normDim, sx, sy, sz)
			return st, ItemMeta{}, "", true, extracted

		case hopperKindChiseledBookshelf:
			if canAccept != nil {
				if cb, exists := s.GetChiseledBookshelfAt(normDim, sx, sy, sz); exists {
					canAny := false
					for i := 0; i < ChiseledBookshelfSlotCount; i++ {
						if !cb.Slots[i].IsEmpty() {
							if canAccept(cb.Slots[i], cb.SlotMeta[i], "") {
								canAny = true
								break
							}
						}
					}
					if !canAny {
						return world.ItemStack{}, ItemMeta{}, "", true, false
					}
				}
			}
			st, m, extracted := s.HopperExtractFromChiseledBookshelf(normDim, sx, sy, sz)
			return st, m, "", true, extracted

		case hopperKindCrafter:
			if canAccept != nil {
				if cr, exists := s.GetCrafterAt(normDim, sx, sy, sz); exists {
					canAny := false
					for i := 0; i < CrafterSlotCount; i++ {
						if !cr.Slots[i].IsEmpty() {
							single := hopperSingleStack(cr.Slots[i])
							if canAccept(single, cr.SlotMeta[i], "") {
								canAny = true
								break
							}
						}
					}
					if !canAny {
						return world.ItemStack{}, ItemMeta{}, "", true, false
					}
				}
			}
			st, m, extracted := s.HopperExtractFromCrafter(normDim, sx, sy, sz)
			return st, m, "", true, extracted

		case hopperKindDecoratedPot:
			if canAccept != nil {
				if dp, exists := s.GetDecoratedPotAt(normDim, sx, sy, sz); exists && !dp.Item.IsEmpty() {
					single := hopperSingleStack(dp.Item)
					if !canAccept(single, dp.Meta, "") {
						return world.ItemStack{}, ItemMeta{}, "", true, false
					}
				}
			}
			st, m, extracted := s.HopperExtractFromDecoratedPot(normDim, sx, sy, sz)
			return st, m, "", true, extracted

		case hopperKindDispenserDropper:
			ds := s.dispenserState()
			ds.mu.Lock()
			s.ensureChunkDispensersLoadedLocked(ds, normDim, int32(sx>>4), int32(sz>>4))
			be := ds.blocks[dispenserBlockKey{dim: normDim, x: sx, y: sy, z: sz}]
			if be == nil {
				ds.mu.Unlock()
				return world.ItemStack{}, ItemMeta{}, "", true, false
			}
			_ = s.unpackDispenserLootTableLocked(be)
			for i := 0; i < DispenserSlotCount; i++ {
				cur := be.Slots[i]
				if cur.IsEmpty() || cur.Count <= 0 {
					continue
				}
				single := hopperSingleStack(cur)
				m := be.SlotMeta[i].Clone()
				p := be.SlotPotions[i]
				if canAccept != nil && !canAccept(single, m, p) {
					continue
				}
				decrementDispenserSlotLocked(be, i)
				ds.mu.Unlock()
				_ = s.SaveChunkDispensers(normDim, int32(sx>>4), int32(sz>>4))
				s.updateHopperComparatorsAndBroadcastWithCache(normDim, cache, sx, sy, sz, ctx)
				if (ctx != nil && ctx.hasPlayers) || (ctx == nil && s.hasConnectedPlayers()) {
					_ = s.SyncDispenserViewers(nil, sx, sy, sz)
				}
				return single, m, p, true, true
			}
			ds.mu.Unlock()
			return world.ItemStack{}, ItemMeta{}, "", true, false
		}
	}

	// No container block at (sx, sy, sz); check for a container vehicle entity
	// (chest_minecart, hopper_minecart, *_chest_boat) at (sx, sy, sz).
	if st, extracted := s.tryExtractFromVehicleContainerAtWithCtx(hs, normDim, sx, sy, sz, canAccept, ctx); extracted {
		return st, ItemMeta{}, "", false, true
	}
	return world.ItemStack{}, ItemMeta{}, "", false, false
}

// --- Hopper Minecart & Vehicle Container Transfer Logic (Hook for B) ---

type hopperVehicleInventoryAccess interface {
	VehicleContainerSlotCount(entityID int32) int
	VehicleContainerSlot(entityID int32, slot int) world.ItemStack
	SetVehicleContainerSlot(entityID int32, slot int, stack world.ItemStack) bool
}

type hopperMinecartEnabledChecker interface {
	IsHopperMinecartEnabled(entityID int32) bool
}

func (s *Server) getVehicleInventorySlotCount(entityID int32) int {
	if s == nil || entityID <= 0 {
		return 0
	}
	if cnt := s.VehicleContainerSlotCount(entityID); cnt > 0 {
		return cnt
	}
	if s.ensureVehicleState(entityID) != nil {
		if cnt := s.VehicleContainerSlotCount(entityID); cnt > 0 {
			return cnt
		}
	}
	hs := s.hopperState()
	hs.mu.Lock()
	_, hasFallback := hs.minecartFallback[entityID]
	hs.mu.Unlock()
	if hasFallback {
		return HopperBlockSlotCount
	}
	return 0
}

func (s *Server) getVehicleInventorySlot(entityID int32, slot int) world.ItemStack {
	if s == nil || entityID <= 0 {
		return world.ItemStack{}
	}
	if s.VehicleContainerSlotCount(entityID) > 0 || s.ensureVehicleState(entityID) != nil {
		if s.VehicleContainerSlotCount(entityID) > 0 {
			return s.VehicleContainerSlot(entityID, slot)
		}
	}
	if slot < 0 || slot >= HopperBlockSlotCount {
		return world.ItemStack{}
	}
	hs := s.hopperState()
	hs.mu.Lock()
	defer hs.mu.Unlock()
	if arr := hs.minecartFallback[entityID]; arr != nil {
		return arr[slot]
	}
	return world.ItemStack{}
}

func (s *Server) setVehicleInventorySlot(entityID int32, slot int, stack world.ItemStack) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	if s.SetVehicleContainerSlot(entityID, slot, stack) {
		return true
	}
	if slot < 0 || slot >= HopperBlockSlotCount {
		return false
	}
	hs := s.hopperState()
	hs.mu.Lock()
	arr := hs.minecartFallback[entityID]
	if arr == nil {
		arr = &[HopperBlockSlotCount]world.ItemStack{}
		hs.minecartFallback[entityID] = arr
	}
	if stack.IsEmpty() || stack.Count <= 0 {
		arr[slot] = world.ItemStack{}
	} else {
		arr[slot] = world.NewItemStack(stack.ResolvedItemID(), stack.Count)
	}
	hs.mu.Unlock()
	return true
}

func (s *Server) isHopperMinecartEntityEnabled(entityID int32) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	if _, ok := s.VehicleStateByID(entityID); ok {
		return s.IsHopperMinecartEnabled(entityID)
	}
	if s.ensureVehicleState(entityID) != nil {
		return s.IsHopperMinecartEnabled(entityID)
	}
	hs := s.hopperState()
	hs.mu.Lock()
	enabled, exists := hs.minecartEnabled[entityID]
	hs.mu.Unlock()
	if exists {
		return enabled
	}
	return true
}

// HasMinecartOnRail reports whether any minecart entity is currently on the rail
// at (dimension, x, y, z) (or at y+1 above a sloped rail).
func (s *Server) HasMinecartOnRail(dimension string, x, y, z int) bool {
	if s == nil {
		return false
	}
	return s.hasMinecartOnRailAt(dimension, x, y, z)
}

// DetectorRailComparatorSignal returns the redstone comparator signal (0..15)
// for a `minecraft:detector_rail` at (dimension, x, y, z):
//   - 0 if the block is not a powered detector_rail or has no minecart on it.
//   - Container fullness signal (0..15) for chest_minecart / hopper_minecart.
//   - 15 for a rideable minecart with a passenger.
func (s *Server) DetectorRailComparatorSignal(dimension string, x, y, z int) int {
	if s == nil {
		return 0
	}
	normDim := normalizeHopperDim(dimension)
	if cache := s.DimensionChunks(normDim); cache != nil {
		st := cache.GetBlock(x, y, z)
		if st != world.StateAir && world.BlockName(st) != "minecraft:detector_rail" {
			return 0
		}
	}
	return s.DetectorRailComparatorOutput(normDim, x, y, z)
}

// NudgeMinecartsOnPoweredRail launches or boosts any minecart resting on a
// newly powered `minecraft:powered_rail` at (dimension, x, y, z) away from an
// adjacent solid block along the rail's axis.
func (s *Server) NudgeMinecartsOnPoweredRail(dimension string, x, y, z int) {
	if s == nil || s.entities == nil {
		return
	}
	normDim := normalizeHopperDim(dimension)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return
	}
	railState := cache.GetBlock(x, y, z)
	if world.BlockName(railState) != "minecraft:powered_rail" || !railPoweredProperty(railState) {
		return
	}
	shape := railShapeProperty(railState)

	ids := s.FindVehiclesInBox(normDim, float64(x)-0.49, float64(y)-0.49, float64(z)-0.49, float64(x+1)+0.49, float64(y+2)+0.49, float64(z+1)+0.49)
	for _, id := range ids {
		ent := s.entities.Get(id)
		if ent == nil || !IsMinecartEntity(ent.TypeName) {
			continue
		}
		vx := float64(ent.VelocityX) / 8000.0
		vz := float64(ent.VelocityZ) / 8000.0
		speed := math.Hypot(vx, vz)
		if speed > 0.01 {
			vx += (vx / speed) * MinecartPoweredRailBoost
			vz += (vz / speed) * MinecartPoweredRailBoost
		} else {
			switch shape {
			case "east_west", "ascending_east", "ascending_west":
				if !isPassableBlock(cache.GetBlock(x-1, y, z)) {
					vx = MinecartPoweredRailLaunch
				} else if !isPassableBlock(cache.GetBlock(x+1, y, z)) {
					vx = -MinecartPoweredRailLaunch
				}
			case "north_south", "ascending_north", "ascending_south":
				if !isPassableBlock(cache.GetBlock(x, y, z-1)) {
					vz = MinecartPoweredRailLaunch
				} else if !isPassableBlock(cache.GetBlock(x, y, z+1)) {
					vz = -MinecartPoweredRailLaunch
				}
			}
		}
		if vx != 0 || vz != 0 {
			s.entities.Update(id, func(e *world.Entity) {
				e.VelocityX = clampVelocityShort(vx)
				e.VelocityZ = clampVelocityShort(vz)
			})
		}
	}
}

// OnActivatorRailPowerChange evaluates activator rail effects (dismounting
// passengers on rideable minecarts, priming TNT minecarts, or toggling
// hopper_minecart enabled state) for all minecarts on the activator rail at
// (dimension, x, y, z) when its redstone powered state changes.
func (s *Server) OnActivatorRailPowerChange(dimension string, x, y, z int, powered bool) {
	if s == nil || s.entities == nil {
		return
	}
	normDim := normalizeHopperDim(dimension)
	ids := s.FindVehiclesInBox(normDim, float64(x)-0.49, float64(y)-0.49, float64(z)-0.49, float64(x+1)+0.49, float64(y+2)+0.49, float64(z+1)+0.49)
	for _, id := range ids {
		ent := s.entities.Get(id)
		if ent == nil || !IsMinecartEntity(ent.TypeName) {
			continue
		}
		if canonicalResourceName(ent.TypeName) == EntityTypeHopperMinecart {
			s.SetHopperMinecartEnabled(id, !powered)
		}
		s.evaluateMinecartRailTriggers(id)
	}
}

// FindVehiclesInBox returns the entity IDs of all vehicle entities (minecarts
// and boats/rafts) in dimension whose position lies within
// [minX, maxX] x [minY, maxY] x [minZ, maxZ].
func (s *Server) FindVehiclesInBox(dimension string, minX, minY, minZ, maxX, maxY, maxZ float64) []int32 {
	if s == nil || s.entities == nil || s.entities.Count() == 0 {
		return nil
	}
	normDim := normalizeHopperDim(dimension)
	hs := s.hopperState()
	hs.mu.Lock()
	hasFallback := len(hs.minecartFallback) > 0
	hs.mu.Unlock()

	minCX := int32(int(math.Floor(minX)) >> 4)
	maxCX := int32(int(math.Floor(maxX)) >> 4)
	minCZ := int32(int(math.Floor(minZ)) >> 4)
	maxCZ := int32(int(math.Floor(maxZ)) >> 4)
	centerCX := minCX + (maxCX-minCX)/2
	centerCZ := minCZ + (maxCZ-minCZ)/2
	rad := (maxCX - minCX + 1) / 2
	if rz := (maxCZ - minCZ + 1) / 2; rz > rad {
		rad = rz
	}

	var candBuf [4]int32
	cands := candBuf[:0]
	var fallbackBuf [4]int32
	fallbackCands := fallbackBuf[:0]

	s.entities.ForEachInChunkRange(centerCX, centerCZ, rad, func(ent world.Entity) {
		if ent.X < minX || ent.X > maxX || ent.Y < minY || ent.Y > maxY || ent.Z < minZ || ent.Z > maxZ {
			return
		}
		if ent.EffectiveDimension() != normDim {
			return
		}
		if ent.IsVehicle() {
			cands = append(cands, ent.ID)
		} else if hasFallback {
			fallbackCands = append(fallbackCands, ent.ID)
		}
	})

	if len(cands) == 0 && len(fallbackCands) == 0 {
		return nil
	}
	ids := make([]int32, 0, len(cands)+len(fallbackCands))
	ids = append(ids, cands...)
	for _, id := range fallbackCands {
		if s.getVehicleInventorySlotCount(id) > 0 {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if len(ids) > 1 {
		slices.Sort(ids)
	}
	return ids
}

// HopperInsertIntoVehicle inserts items from stack into the container vehicle
// identified by vehicleID (chest_minecart, hopper_minecart, or *_chest_boat),
// returning the uninserted remainder stack and whether any item was inserted.
func (s *Server) HopperInsertIntoVehicle(vehicleID int32, stack world.ItemStack) (remaining world.ItemStack, changed bool) {
	if s == nil || vehicleID <= 0 || stack.IsEmpty() || stack.Count <= 0 {
		return stack, false
	}
	slotCount := s.getVehicleInventorySlotCount(vehicleID)
	if slotCount <= 0 {
		return stack, false
	}
	maxStack := hopperItemMaxStackSize(stack)
	itemID := stack.ResolvedItemID()
	remCount := stack.Count

	// Pass 1: stack onto existing matching slots.
	if maxStack > 1 {
		for i := 0; i < slotCount && remCount > 0; i++ {
			cur := s.getVehicleInventorySlot(vehicleID, i)
			if cur.IsEmpty() || cur.ResolvedItemID() != itemID || cur.Count >= maxStack {
				continue
			}
			space := maxStack - cur.Count
			take := remCount
			if take > space {
				take = space
			}
			if s.setVehicleInventorySlot(vehicleID, i, hopperStackWithCount(cur, cur.Count+take)) {
				remCount -= take
				changed = true
			}
		}
	}

	// Pass 2: place into empty slots.
	for i := 0; i < slotCount && remCount > 0; i++ {
		cur := s.getVehicleInventorySlot(vehicleID, i)
		if !cur.IsEmpty() && cur.Count > 0 {
			continue
		}
		take := remCount
		if take > maxStack {
			take = maxStack
		}
		placed := hopperStackWithCount(stack, take)
		if s.setVehicleInventorySlot(vehicleID, i, placed) {
			remCount -= take
			changed = true
		}
	}

	if changed && s.hasConnectedPlayers() {
		_ = s.syncVehicleContainerViewers(nil, vehicleID)
	}
	if remCount <= 0 {
		return world.ItemStack{}, changed
	}
	return hopperStackWithCount(stack, remCount), changed
}

// HopperExtractFromVehicle extracts 1 item from the first non-empty slot of
// the container vehicle identified by vehicleID.
func (s *Server) HopperExtractFromVehicle(vehicleID int32) (extracted world.ItemStack, ok bool) {
	if s == nil || vehicleID <= 0 {
		return world.ItemStack{}, false
	}
	slotCount := s.getVehicleInventorySlotCount(vehicleID)
	for i := 0; i < slotCount; i++ {
		cur := s.getVehicleInventorySlot(vehicleID, i)
		if cur.IsEmpty() || cur.Count <= 0 {
			continue
		}
		single := hopperSingleStack(cur)
		if cur.Count <= 1 {
			s.setVehicleInventorySlot(vehicleID, i, world.ItemStack{})
		} else {
			s.setVehicleInventorySlot(vehicleID, i, hopperStackWithCount(cur, cur.Count-1))
		}
		if s.hasConnectedPlayers() {
			_ = s.syncVehicleContainerViewers(nil, vehicleID)
		}
		return single, true
	}
	return world.ItemStack{}, false
}

// ActiveHopperMinecarts returns the entity IDs of all active `minecraft:hopper_minecart`
// entities tracked by the server.
func (s *Server) ActiveHopperMinecarts() []int32 {
	if s == nil {
		return nil
	}
	seen := make(map[int32]bool)
	var ids []int32
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	for id, st := range mgr.vehicles {
		if st != nil && canonicalResourceName(st.TypeName) == EntityTypeHopperMinecart {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	mgr.mu.Unlock()

	hs := s.hopperState()
	hs.mu.Lock()
	for id := range hs.minecartFallback {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	hs.mu.Unlock()

	slices.Sort(ids)
	return ids
}

func (s *Server) findVehicleContainersInBlockWithCtx(hs *serverHopperState, dim string, bx, by, bz int, ctx *hopperTickContext, buf []int32) []int32 {
	minX, minY, minZ := float64(bx)-0.49, float64(by)-0.49, float64(bz)-0.49
	maxX, maxY, maxZ := float64(bx+1)+0.49, float64(by+1)+0.49, float64(bz+1)+0.49

	if ctx != nil && ctx.entitiesValid {
		if ctx.noEntities {
			return buf[:0]
		}
		ctx.ensureEntityIndex(s, hs)
		if len(ctx.vehicles) == 0 {
			return buf[:0]
		}
		ids := buf[:0]
		for _, v := range ctx.vehicles {
			if v.dim != dim {
				continue
			}
			if v.x < minX || v.x > maxX || v.y < minY || v.y > maxY || v.z < minZ || v.z > maxZ {
				continue
			}
			if s.getVehicleInventorySlotCount(v.id) > 0 {
				ids = append(ids, v.id)
			}
		}
		return ids
	}

	if s == nil || s.entities == nil || s.entities.Count() == 0 {
		return buf[:0]
	}
	hs.mu.Lock()
	hasFallback := len(hs.minecartFallback) > 0
	hs.mu.Unlock()

	minCX := int32((bx - 1) >> 4)
	maxCX := int32((bx + 1) >> 4)
	minCZ := int32((bz - 1) >> 4)
	maxCZ := int32((bz + 1) >> 4)
	centerCX := minCX + (maxCX-minCX)/2
	centerCZ := minCZ + (maxCZ-minCZ)/2
	rad := (maxCX - minCX + 1) / 2
	if rz := (maxCZ - minCZ + 1) / 2; rz > rad {
		rad = rz
	}

	var candBuf [4]int32
	cands := candBuf[:0]
	s.entities.ForEachInChunkRange(centerCX, centerCZ, rad, func(ent world.Entity) {
		if ent.X < minX || ent.X > maxX || ent.Y < minY || ent.Y > maxY || ent.Z < minZ || ent.Z > maxZ {
			return
		}
		if ent.EffectiveDimension() != dim {
			return
		}
		if ent.IsVehicle() || hasFallback {
			cands = append(cands, ent.ID)
		}
	})
	if len(cands) == 0 {
		return buf[:0]
	}
	if len(cands) > 1 {
		slices.Sort(cands)
	}
	ids := buf[:0]
	for _, id := range cands {
		if s.getVehicleInventorySlotCount(id) > 0 {
			ids = append(ids, id)
		}
	}
	return ids
}

func (s *Server) findVehicleContainersInBlock(dim string, bx, by, bz int) []int32 {
	if s == nil {
		return nil
	}
	hs := s.hopperState()
	out := s.findVehicleContainersInBlockWithCtx(hs, normalizeHopperDim(dim), bx, by, bz, nil, nil)
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *Server) tryInsertIntoVehicleContainerAt(dim string, bx, by, bz int, single world.ItemStack) bool {
	if s == nil {
		return false
	}
	hs := s.hopperState()
	return s.tryInsertIntoVehicleContainerAtWithCtx(hs, normalizeHopperDim(dim), bx, by, bz, single, nil)
}

func (s *Server) tryInsertIntoVehicleContainerAtWithCtx(hs *serverHopperState, dim string, bx, by, bz int, single world.ItemStack, ctx *hopperTickContext) bool {
	if ctx != nil && ctx.entitiesValid {
		if ctx.noEntities {
			return false
		}
		ctx.ensureEntityIndex(s, hs)
		if len(ctx.vehicles) == 0 {
			return false
		}
		minX, minY, minZ := float64(bx)-0.49, float64(by)-0.49, float64(bz)-0.49
		maxX, maxY, maxZ := float64(bx+1)+0.49, float64(by+1)+0.49, float64(bz+1)+0.49
		for _, v := range ctx.vehicles {
			if v.dim != dim || v.x < minX || v.x > maxX || v.y < minY || v.y > maxY || v.z < minZ || v.z > maxZ {
				continue
			}
			if s.getVehicleInventorySlotCount(v.id) <= 0 {
				continue
			}
			if _, changed := s.HopperInsertIntoVehicle(v.id, single); changed {
				return true
			}
		}
		return false
	}
	var idBuf [4]int32
	ids := s.findVehicleContainersInBlockWithCtx(hs, dim, bx, by, bz, nil, idBuf[:0])
	for _, vehID := range ids {
		if _, changed := s.HopperInsertIntoVehicle(vehID, single); changed {
			return true
		}
	}
	return false
}

func (s *Server) tryExtractFromVehicleContainerAtWithCtx(hs *serverHopperState, dim string, bx, by, bz int, canAccept func(world.ItemStack, ItemMeta, string) bool, ctx *hopperTickContext) (world.ItemStack, bool) {
	if ctx != nil && ctx.entitiesValid {
		if ctx.noEntities {
			return world.ItemStack{}, false
		}
		ctx.ensureEntityIndex(s, hs)
		if len(ctx.vehicles) == 0 {
			return world.ItemStack{}, false
		}
		minX, minY, minZ := float64(bx)-0.49, float64(by)-0.49, float64(bz)-0.49
		maxX, maxY, maxZ := float64(bx+1)+0.49, float64(by+1)+0.49, float64(bz+1)+0.49
		for _, v := range ctx.vehicles {
			if v.dim != dim || v.x < minX || v.x > maxX || v.y < minY || v.y > maxY || v.z < minZ || v.z > maxZ {
				continue
			}
			slotCount := s.getVehicleInventorySlotCount(v.id)
			if slotCount <= 0 {
				continue
			}
			if canAccept == nil {
				if st, ok := s.HopperExtractFromVehicle(v.id); ok {
					return st, true
				}
				continue
			}
			for i := 0; i < slotCount; i++ {
				cur := s.getVehicleInventorySlot(v.id, i)
				if cur.IsEmpty() || cur.Count <= 0 {
					continue
				}
				single := hopperSingleStack(cur)
				if !canAccept(single, ItemMeta{}, "") {
					continue
				}
				if cur.Count <= 1 {
					s.setVehicleInventorySlot(v.id, i, world.ItemStack{})
				} else {
					s.setVehicleInventorySlot(v.id, i, hopperStackWithCount(cur, cur.Count-1))
				}
				if ctx.hasPlayers {
					_ = s.syncVehicleContainerViewers(nil, v.id)
				}
				return single, true
			}
		}
		return world.ItemStack{}, false
	}
	var idBuf [4]int32
	ids := s.findVehicleContainersInBlockWithCtx(hs, dim, bx, by, bz, nil, idBuf[:0])
	for _, vehID := range ids {
		if canAccept == nil {
			if st, ok := s.HopperExtractFromVehicle(vehID); ok {
				return st, true
			}
			continue
		}
		slotCount := s.getVehicleInventorySlotCount(vehID)
		for i := 0; i < slotCount; i++ {
			cur := s.getVehicleInventorySlot(vehID, i)
			if cur.IsEmpty() || cur.Count <= 0 {
				continue
			}
			single := hopperSingleStack(cur)
			if !canAccept(single, ItemMeta{}, "") {
				continue
			}
			if cur.Count <= 1 {
				s.setVehicleInventorySlot(vehID, i, world.ItemStack{})
			} else {
				s.setVehicleInventorySlot(vehID, i, hopperStackWithCount(cur, cur.Count-1))
			}
			if s.hasConnectedPlayers() {
				_ = s.syncVehicleContainerViewers(nil, vehID)
			}
			return single, true
		}
	}
	return world.ItemStack{}, false
}

// HopperMinecartTransfer is the exported hook function for Agent B's
// `minecraft:hopper_minecart` tick (matching `HopperMinecartTransferHook`:
// `func(s *Server, entityID int32, dim string, x, y, z float64) bool`).
//
// When invoked for an enabled hopper minecart at (dim, x, y, z):
//  1. Pulls 1 item from any container block (or container entity) at (bx, by+1, bz)
//     above the minecart into the minecart's 5 hopper slots.
//  2. If no container block is at (bx, by+1, bz), sucks in dropped item entities
//     within the hopper minecart's collection box into its 5 slots.
//  3. If an enabled `minecraft:hopper` block is directly below at (bx, by-1, bz)
//     and not on cooldown, transfers 1 item from the hopper minecart into that
//     hopper block and sets the hopper block's TransferCooldown to 8.
func HopperMinecartTransfer(s *Server, entityID int32, dim string, x, y, z float64) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	return s.TickHopperMinecartTransfer(entityID, dim, x, y, z)
}

// TickHopperMinecartTransfer executes one tick of item transfer for the
// `minecraft:hopper_minecart` identified by entityID at (dim, x, y, z).
func (s *Server) TickHopperMinecartTransfer(entityID int32, dim string, x, y, z float64) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	normDim := normalizeHopperDim(dim)

	// Fast path: read VehicleState directly from vehicleManager in a single lock
	// (eliminates ~20 EntityManager.Get allocations per minecart tick).
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	st, ok := mgr.vehicles[entityID]
	if ok && st != nil {
		if !st.HopperEnabled {
			mgr.mu.Unlock()
			return false
		}
		var slots [HopperBlockSlotCount]world.ItemStack
		for i := 0; i < HopperBlockSlotCount; i++ {
			slots[i] = st.Items[i]
		}
		mgr.mu.Unlock()

		transferred := s.TransferHopperMinecartSlots(normDim, x, y, z, true, &slots)
		if transferred {
			mgr.mu.Lock()
			if live := mgr.vehicles[entityID]; live != nil {
				for i := 0; i < HopperBlockSlotCount; i++ {
					live.Items[i] = slots[i]
				}
			}
			mgr.mu.Unlock()
			s.refreshVehicleDetectorRailComparators(entityID)
			if s.hasConnectedPlayers() {
				_ = s.syncVehicleContainerViewers(nil, entityID)
			}
		}
		return transferred
	}
	mgr.mu.Unlock()

	if !s.isHopperMinecartEntityEnabled(entityID) {
		return false
	}
	var slots [HopperBlockSlotCount]world.ItemStack
	for i := 0; i < HopperBlockSlotCount; i++ {
		slots[i] = s.getVehicleInventorySlot(entityID, i)
	}

	transferred := s.TransferHopperMinecartSlots(normDim, x, y, z, true, &slots)
	if transferred {
		for i := 0; i < HopperBlockSlotCount; i++ {
			s.setVehicleInventorySlot(entityID, i, slots[i])
		}
		if s.hasConnectedPlayers() {
			_ = s.syncVehicleContainerViewers(nil, entityID)
		}
	}
	return transferred
}

// TransferHopperMinecartSlots performs hopper minecart item pulling (from
// containers or dropped item entities above) and pushing into a hopper block
// directly below, mutating `slots` (the 5 slots of the hopper minecart) in place.
func (s *Server) TransferHopperMinecartSlots(
	dim string,
	x, y, z float64,
	enabled bool,
	slots *[HopperBlockSlotCount]world.ItemStack,
) bool {
	if s == nil || slots == nil || !enabled {
		return false
	}
	initHopperLookupTables()
	normDim := normalizeHopperDim(dim)
	hs := s.hopperState()
	cache := s.hopperRedstoneCache(hs, normDim)
	bx := int(math.Floor(x))
	by := int(math.Floor(y))
	bz := int(math.Floor(z))

	transferred := false

	// 1. Pull from container at (bx, by+1, bz) if the minecart has space.
	hasEmpty := false
	isFull := true
	for i := 0; i < HopperBlockSlotCount; i++ {
		st := slots[i]
		if st.IsEmpty() || st.Count <= 0 {
			hasEmpty = true
			isFull = false
			break
		}
		if st.Count < hopperItemMaxStackSize(st) {
			isFull = false
		}
	}
	if !isFull && cache != nil {
		var canAccept func(st world.ItemStack, m ItemMeta, p string) bool
		if !hasEmpty {
			canAccept = func(st world.ItemStack, m ItemMeta, p string) bool {
				return canFitIntoHopperSlots(slots, nil, nil, st, m, p)
			}
		}
		aboveState := cache.GetBlock(bx, by+1, bz)
		aboveKind := hopperContainerKindTable[aboveState]
		pulled, _, _, hadContainerBlock, ok := s.tryHopperExtractFromBlockAboveWithCache(hs, normDim, cache, bx, by+1, bz, aboveState, aboveKind, canAccept, nil)
		if ok {
			if insertOneIntoHopperSlots(slots, nil, nil, pulled, ItemMeta{}, "") {
				transferred = true
			}
		} else if !hadContainerBlock && s.entities != nil && s.entities.Count() > 0 {
			// Suck dropped item entities in [x-0.85..x+0.85, y-0.5..y+1.75, z-0.85..z+0.85].
			minX, maxX := x-0.85, x+0.85
			minY, maxY := y-0.5, y+1.75
			minZ, maxZ := z-0.85, z+0.85
			minCX := int32(int(math.Floor(minX)) >> 4)
			maxCX := int32(int(math.Floor(maxX)) >> 4)
			minCZ := int32(int(math.Floor(minZ)) >> 4)
			maxCZ := int32(int(math.Floor(maxZ)) >> 4)
			centerCX := minCX + (maxCX-minCX)/2
			centerCZ := minCZ + (maxCZ-minCZ)/2
			rad := (maxCX - minCX + 1) / 2
			if rz := (maxCZ - minCZ + 1) / 2; rz > rad {
				rad = rz
			}

			var matchBuf [8]int32
			matches := matchBuf[:0]
			s.entities.ForEachInChunkRange(centerCX, centerCZ, rad, func(cand world.Entity) {
				if cand.X < minX || cand.X > maxX || cand.Y < minY || cand.Y > maxY || cand.Z < minZ || cand.Z > maxZ {
					return
				}
				if !cand.IsItem() || cand.IsExperienceOrb() || cand.Item.IsEmpty() || cand.EffectiveDimension() != normDim {
					return
				}
				matches = append(matches, cand.ID)
			})
			if len(matches) > 0 {
				hasPlayers := s.hasConnectedPlayers()
				for _, eid := range matches {
					live := s.entities.Get(eid)
					if live == nil || live.Item.IsEmpty() || live.Item.Count <= 0 {
						continue
					}
					added := mergeStackIntoHopperSlots(slots, nil, nil, live.Item)
					if added > 0 {
						transferred = true
						if added >= live.Item.Count {
							s.entities.Remove(live.ID)
							if hasPlayers {
								cp := live.ChunkPos()
								s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayRemoveEntities,
									encodeRemoveEntitiesPacket(nil, []int32{live.ID}))
							}
						} else {
							rem := hopperStackWithCount(live.Item, live.Item.Count-added)
							s.entities.Update(live.ID, func(e *world.Entity) {
								e.Item = rem
							})
						}
					}
				}
			}
		}
	}

	// 2. If there is an enabled block hopper directly below at (bx, by-1, bz)
	//    with TransferCooldown <= 0, transfer 1 item into it and set its cooldown to 8.
	if cache != nil && by > world.MinY {
		belowState := cache.GetBlock(bx, by-1, bz)
		if hopperContainerKindTable[belowState] == hopperKindHopper && isHopperBlockEnabledWithCache(cache, bx, by-1, bz) {
			hs.mu.Lock()
			s.ensureChunkHoppersLoadedNormalizedLocked(hs, normDim, int32(bx>>4), int32(bz>>4))
			belowBe := hs.hoppers[hopperBlockKey{dim: normDim, x: bx, y: by - 1, z: bz}]
			belowOnCooldown := belowBe != nil && belowBe.TransferCooldown > 0
			hs.mu.Unlock()

			if !belowOnCooldown {
				for i := 0; i < HopperBlockSlotCount; i++ {
					cur := slots[i]
					if cur.IsEmpty() || cur.Count <= 0 {
						continue
					}
					single := hopperSingleStack(cur)
					if s.hopperInsertIntoHopperWithCtx(hs, normDim, cache, bx, by-1, bz, single, ItemMeta{}, "", nil) {
						if cur.Count <= 1 {
							slots[i] = world.ItemStack{}
						} else {
							slots[i] = hopperStackWithCount(cur, cur.Count-1)
						}
						hs.mu.Lock()
						be := s.getOrCreateHopperLockedNormalized(hs, normDim, bx, by-1, bz)
						be.TransferCooldown = HopperTransferCooldownTicks
						hs.mu.Unlock()
						transferred = true
						break
					}
				}
			}
		}
	}

	return transferred
}
