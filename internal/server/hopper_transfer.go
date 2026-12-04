// Hopper item push/pull transfer engine: hopper-to-hopper transfers, generic
// block push/pull dispatch, and hopper minecart / vehicle container transfers.

package server

import (
	"math"
	"sort"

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
	s.BindNoteBlockAndJukeboxRedstone(normDim)
	maxStack := DispenserItemMaxStackSize(stack)
	itemID := stack.ResolvedItemID()
	single := world.NewItemStack(itemID, 1)
	if single.IsEmpty() {
		single = world.NewNamedItemStack(stack.ResolvedID(), 1)
	}

	hs := s.hopperState()
	hs.mu.Lock()
	be := s.getOrCreateHopperLocked(hs, normDim, x, y, z)
	wasEmpty := be.IsEmpty()

	// 1. Try merging into an existing matching slot.
	if maxStack > 1 && meta.IsEmpty() && potionType == "" {
		for i := 0; i < HopperBlockSlotCount; i++ {
			cur := be.Slots[i]
			if !cur.IsEmpty() && cur.ResolvedItemID() == itemID &&
				be.SlotMeta[i].IsEmpty() && be.SlotPotions[i] == "" &&
				cur.Count < maxStack {
				be.Slots[i] = world.NewItemStack(itemID, cur.Count+1)
				if wasEmpty && be.TransferCooldown <= 0 {
					be.TransferCooldown = HopperTransferCooldownTicks
				}
				hs.mu.Unlock()
				s.updateHopperComparatorsAndBroadcast(normDim, x, y, z)
				_ = s.SyncHopperViewers(nil, x, y, z)
				return true
			}
		}
	}

	// 2. Place into the first empty slot.
	for i := 0; i < HopperBlockSlotCount; i++ {
		if be.Slots[i].IsEmpty() || be.Slots[i].Count <= 0 {
			be.Slots[i] = single
			be.SlotMeta[i] = meta.Clone()
			be.SlotPotions[i] = potionType
			if wasEmpty && be.TransferCooldown <= 0 {
				be.TransferCooldown = HopperTransferCooldownTicks
			}
			hs.mu.Unlock()
			s.updateHopperComparatorsAndBroadcast(normDim, x, y, z)
			_ = s.SyncHopperViewers(nil, x, y, z)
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
		out := world.NewItemStack(cur.ResolvedItemID(), 1)
		if out.IsEmpty() {
			out = world.NewNamedItemStack(cur.ResolvedID(), 1)
		}
		meta := be.SlotMeta[i].Clone()
		pot := be.SlotPotions[i]
		if cur.Count <= 1 {
			be.Slots[i] = world.ItemStack{}
			be.SlotMeta[i] = ItemMeta{}
			be.SlotPotions[i] = ""
			be.SlotShulker[i] = nil
		} else {
			be.Slots[i] = world.NewItemStack(cur.ResolvedItemID(), cur.Count-1)
		}
		hs.mu.Unlock()
		s.updateHopperComparatorsAndBroadcast(normDim, x, y, z)
		_ = s.SyncHopperViewers(nil, x, y, z)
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
	cache := s.BindNoteBlockAndJukeboxRedstone(normDim)
	if cache == nil {
		return false
	}
	if single.Count > 1 {
		single = world.NewItemStack(single.ResolvedItemID(), 1)
	}

	targetState := cache.GetBlock(tx, ty, tz)
	targetName := world.BlockName(targetState)

	switch {
	case targetName == "minecraft:hopper":
		return s.HopperInsertIntoHopper(normDim, tx, ty, tz, single, meta, potionType)

	case IsChestBlock(targetState) || world.IsCopperChestBlock(targetState) || targetName == "minecraft:trapped_chest" || targetName == "minecraft:barrel":
		return s.hopperInsertIntoChestOrBarrelWithMeta(normDim, cache, tx, ty, tz, targetState, single, meta, potionType, nil, nil)

	case IsFurnaceBlock(targetState):
		return s.hopperInsertIntoFurnace(normDim, tx, ty, tz, hopperFacing, single)

	case targetName == "minecraft:brewing_stand":
		entryFace := oppositeDropperDirection(hopperFacing)
		inserted, _ := s.HopperTryInsertIntoBrewingStand(normDim, tx, ty, tz, entryFace, single, potionType)
		return inserted

	case IsShulkerBoxItemOrBlock(targetName):
		if IsShulkerBoxItemOrBlock(single.ResolvedID()) {
			return false
		}
		return s.hopperInsertIntoChestOrBarrelWithMeta(normDim, cache, tx, ty, tz, targetState, single, meta, potionType, nil, nil)

	case targetName == "minecraft:jukebox":
		if !IsMusicDiscItem(single) {
			return false
		}
		inserted, _, _ := s.HopperTryInsertIntoJukebox(normDim, tx, ty, tz, single)
		return inserted

	case targetName == "minecraft:composter":
		entryFace := oppositeDropperDirection(hopperFacing)
		return s.HopperInsertIntoComposter(normDim, tx, ty, tz, entryFace, single)

	case targetName == "minecraft:chiseled_bookshelf":
		return s.HopperInsertIntoChiseledBookshelf(normDim, tx, ty, tz, single, meta)

	case targetName == "minecraft:crafter":
		return s.HopperInsertIntoCrafter(normDim, tx, ty, tz, single, meta)

	case targetName == "minecraft:decorated_pot":
		return s.HopperInsertIntoDecoratedPot(normDim, tx, ty, tz, single, meta)

	case targetName == "minecraft:dispenser" || targetName == "minecraft:dropper":
		return s.HopperInsertIntoDispenser(normDim, tx, ty, tz, single, meta, potionType)
	}

	// If no block container is at (tx, ty, tz), check for a container vehicle
	// entity (chest_minecart, hopper_minecart, *_chest_boat) in that block box.
	return s.tryInsertIntoVehicleContainerAt(normDim, tx, ty, tz, single)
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
	cache := s.BindNoteBlockAndJukeboxRedstone(normDim)
	if cache == nil {
		return world.ItemStack{}, ItemMeta{}, "", false, false
	}
	srcState := cache.GetBlock(sx, sy, sz)
	srcName := world.BlockName(srcState)

	if IsHopperContainerBlock(srcState) {
		switch {
		case srcName == "minecraft:hopper":
			// Peek slots first without holding hs.mu across canAccept, so a hopper
			// pulling from another hopper above it never self-deadlocks.
			hs := s.hopperState()
			hs.mu.Lock()
			s.ensureChunkHoppersLoadedLocked(hs, normDim, int32(sx>>4), int32(sz>>4))
			be := hs.hoppers[hopperBlockKey{dim: normDim, x: sx, y: sy, z: sz}]
			if be == nil {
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
				single := world.NewItemStack(cur.ResolvedItemID(), 1)
				if single.IsEmpty() {
					single = world.NewNamedItemStack(cur.ResolvedID(), 1)
				}
				m := snapMeta[i]
				p := snapPotions[i]
				if canAccept != nil && !canAccept(single, m, p) {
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
					live.Slots[i] = world.NewItemStack(live.Slots[i].ResolvedItemID(), live.Slots[i].Count-1)
				}
				hs.mu.Unlock()
				s.updateHopperComparatorsAndBroadcast(normDim, sx, sy, sz)
				_ = s.SyncHopperViewers(nil, sx, sy, sz)
				return single, m, p, true, true
			}
			return world.ItemStack{}, ItemMeta{}, "", true, false

		case IsChestBlock(srcState) || world.IsCopperChestBlock(srcState) || srcName == "minecraft:trapped_chest" || srcName == "minecraft:barrel":
			st, extracted := s.hopperExtractFromChestOrBarrel(normDim, cache, sx, sy, sz, srcState, canAccept)
			return st, ItemMeta{}, "", true, extracted

		case IsFurnaceBlock(srcState):
			st, extracted := s.hopperExtractFromFurnace(normDim, sx, sy, sz, canAccept)
			return st, ItemMeta{}, "", true, extracted

		case srcName == "minecraft:brewing_stand":
			if stand, exists := s.BrewingStandAtInDim(normDim, sx, sy, sz); exists {
				canAny := false
				for _, slotIdx := range []int{0, 1, 2, BrewingStandSlotIngredient} {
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
					single := world.NewItemStack(cur.ResolvedItemID(), 1)
					if canAccept == nil || canAccept(single, ItemMeta{}, pType) {
						canAny = true
						break
					}
				}
				if !canAny {
					return world.ItemStack{}, ItemMeta{}, "", true, false
				}
			}
			st, pot, extracted := s.HopperTryExtractFromBrewingStand(normDim, sx, sy, sz)
			return st, ItemMeta{}, pot, true, extracted

		case IsShulkerBoxItemOrBlock(srcName):
			st, extracted := s.hopperExtractFromShulkerBox(normDim, sx, sy, sz, canAccept)
			return st, ItemMeta{}, "", true, extracted

		case srcName == "minecraft:jukebox":
			if jb, exists := s.GetJukeboxAt(normDim, sx, sy, sz); exists && jb.HasRecord() {
				if canAccept != nil && !canAccept(jb.RecordItem, ItemMeta{}, "") {
					return world.ItemStack{}, ItemMeta{}, "", true, false
				}
			}
			st, extracted, _ := s.HopperTryExtractFromJukebox(normDim, sx, sy, sz)
			return st, ItemMeta{}, "", true, extracted

		case srcName == "minecraft:composter":
			bm := world.NewNamedItemStack("minecraft:bone_meal", 1)
			if canAccept != nil && !canAccept(bm, ItemMeta{}, "") {
				return world.ItemStack{}, ItemMeta{}, "", true, false
			}
			st, extracted := s.HopperExtractFromComposter(normDim, sx, sy, sz)
			return st, ItemMeta{}, "", true, extracted

		case srcName == "minecraft:chiseled_bookshelf":
			if cb, exists := s.GetChiseledBookshelfAt(normDim, sx, sy, sz); exists {
				canAny := false
				for i := 0; i < ChiseledBookshelfSlotCount; i++ {
					if !cb.Slots[i].IsEmpty() {
						if canAccept == nil || canAccept(cb.Slots[i], cb.SlotMeta[i], "") {
							canAny = true
							break
						}
					}
				}
				if !canAny {
					return world.ItemStack{}, ItemMeta{}, "", true, false
				}
			}
			st, m, extracted := s.HopperExtractFromChiseledBookshelf(normDim, sx, sy, sz)
			return st, m, "", true, extracted

		case srcName == "minecraft:crafter":
			if cr, exists := s.GetCrafterAt(normDim, sx, sy, sz); exists {
				canAny := false
				for i := 0; i < CrafterSlotCount; i++ {
					if !cr.Slots[i].IsEmpty() {
						single := world.NewItemStack(cr.Slots[i].ResolvedItemID(), 1)
						if canAccept == nil || canAccept(single, cr.SlotMeta[i], "") {
							canAny = true
							break
						}
					}
				}
				if !canAny {
					return world.ItemStack{}, ItemMeta{}, "", true, false
				}
			}
			st, m, extracted := s.HopperExtractFromCrafter(normDim, sx, sy, sz)
			return st, m, "", true, extracted

		case srcName == "minecraft:decorated_pot":
			if dp, exists := s.GetDecoratedPotAt(normDim, sx, sy, sz); exists && !dp.Item.IsEmpty() {
				single := world.NewNamedItemStack(dp.Item.ResolvedID(), 1)
				if canAccept != nil && !canAccept(single, dp.Meta, "") {
					return world.ItemStack{}, ItemMeta{}, "", true, false
				}
			}
			st, m, extracted := s.HopperExtractFromDecoratedPot(normDim, sx, sy, sz)
			return st, m, "", true, extracted

		case srcName == "minecraft:dispenser" || srcName == "minecraft:dropper":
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
				single := world.NewItemStack(cur.ResolvedItemID(), 1)
				if single.IsEmpty() {
					single = world.NewNamedItemStack(cur.ResolvedID(), 1)
				}
				m := be.SlotMeta[i].Clone()
				p := be.SlotPotions[i]
				if canAccept != nil && !canAccept(single, m, p) {
					continue
				}
				decrementDispenserSlotLocked(be, i)
				ds.mu.Unlock()
				_ = s.SaveChunkDispensers(normDim, int32(sx>>4), int32(sz>>4))
				s.updateDispenserComparatorsAndBroadcast(normDim, sx, sy, sz)
				_ = s.SyncDispenserViewers(nil, sx, sy, sz)
				return single, m, p, true, true
			}
			ds.mu.Unlock()
			return world.ItemStack{}, ItemMeta{}, "", true, false
		}
	}

	// No container block at (sx, sy, sz); check for a container vehicle entity
	// (chest_minecart, hopper_minecart, *_chest_boat) at (sx, sy, sz).
	if st, extracted := s.tryExtractFromVehicleContainerAt(normDim, sx, sy, sz, canAccept); extracted {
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
	if s == nil || s.entities == nil {
		return nil
	}
	normDim := normalizeHopperDim(dimension)
	minCX := int32(int(math.Floor(minX)) >> 4)
	maxCX := int32(int(math.Floor(maxX)) >> 4)
	minCZ := int32(int(math.Floor(minZ)) >> 4)
	maxCZ := int32(int(math.Floor(maxZ)) >> 4)
	centerCX := (minCX + maxCX) / 2
	centerCZ := (minCZ + maxCZ) / 2
	rad := maxCX - minCX + 1
	if rz := maxCZ - minCZ + 1; rz > rad {
		rad = rz
	}
	if rad < 1 {
		rad = 1
	}

	nearby := s.entities.AppendInChunkRange(nil, centerCX, centerCZ, rad)
	if len(nearby) == 0 {
		return nil
	}
	var ids []int32
	for i := range nearby {
		ent := &nearby[i]
		if ent.EffectiveDimension() != normDim {
			continue
		}
		if !IsVehicleEntity(ent.TypeName) && s.getVehicleInventorySlotCount(ent.ID) <= 0 {
			continue
		}
		if ent.X < minX || ent.X > maxX || ent.Y < minY || ent.Y > maxY || ent.Z < minZ || ent.Z > maxZ {
			continue
		}
		ids = append(ids, ent.ID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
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
	maxStack := DispenserItemMaxStackSize(stack)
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
			if s.setVehicleInventorySlot(vehicleID, i, world.NewItemStack(itemID, cur.Count+take)) {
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
		placed := world.NewItemStack(itemID, take)
		if placed.IsEmpty() {
			placed = world.NewNamedItemStack(stack.ResolvedID(), take)
		}
		if s.setVehicleInventorySlot(vehicleID, i, placed) {
			remCount -= take
			changed = true
		}
	}

	if changed {
		_ = s.syncVehicleContainerViewers(nil, vehicleID)
	}
	if remCount <= 0 {
		return world.ItemStack{}, changed
	}
	out := world.NewItemStack(itemID, remCount)
	if out.IsEmpty() {
		out = world.NewNamedItemStack(stack.ResolvedID(), remCount)
	}
	return out, changed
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
		single := world.NewItemStack(cur.ResolvedItemID(), 1)
		if single.IsEmpty() {
			single = world.NewNamedItemStack(cur.ResolvedID(), 1)
		}
		if cur.Count <= 1 {
			s.setVehicleInventorySlot(vehicleID, i, world.ItemStack{})
		} else {
			s.setVehicleInventorySlot(vehicleID, i, world.NewItemStack(cur.ResolvedItemID(), cur.Count-1))
		}
		_ = s.syncVehicleContainerViewers(nil, vehicleID)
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

	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func (s *Server) findVehicleContainersInBlock(dim string, bx, by, bz int) []int32 {
	candidates := s.FindVehiclesInBox(dim,
		float64(bx)-0.49, float64(by)-0.49, float64(bz)-0.49,
		float64(bx+1)+0.49, float64(by+1)+0.49, float64(bz+1)+0.49,
	)
	var ids []int32
	for _, id := range candidates {
		if s.getVehicleInventorySlotCount(id) > 0 {
			ids = append(ids, id)
		}
	}
	return ids
}

func (s *Server) tryInsertIntoVehicleContainerAt(dim string, bx, by, bz int, single world.ItemStack) bool {
	ids := s.findVehicleContainersInBlock(dim, bx, by, bz)
	for _, vehID := range ids {
		if _, changed := s.HopperInsertIntoVehicle(vehID, single); changed {
			return true
		}
	}
	return false
}

func (s *Server) tryExtractFromVehicleContainerAt(dim string, bx, by, bz int, canAccept func(world.ItemStack, ItemMeta, string) bool) (world.ItemStack, bool) {
	ids := s.findVehicleContainersInBlock(dim, bx, by, bz)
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
			single := world.NewItemStack(cur.ResolvedItemID(), 1)
			if !canAccept(single, ItemMeta{}, "") {
				continue
			}
			if cur.Count <= 1 {
				s.setVehicleInventorySlot(vehID, i, world.ItemStack{})
			} else {
				s.setVehicleInventorySlot(vehID, i, world.NewItemStack(cur.ResolvedItemID(), cur.Count-1))
			}
			_ = s.syncVehicleContainerViewers(nil, vehID)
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
	if s == nil || entityID <= 0 || !s.isHopperMinecartEntityEnabled(entityID) {
		return false
	}
	normDim := normalizeHopperDim(dim)
	var slots [HopperBlockSlotCount]world.ItemStack
	for i := 0; i < HopperBlockSlotCount; i++ {
		slots[i] = s.getVehicleInventorySlot(entityID, i)
	}

	transferred := s.TransferHopperMinecartSlots(normDim, x, y, z, true, &slots)
	if transferred {
		for i := 0; i < HopperBlockSlotCount; i++ {
			s.setVehicleInventorySlot(entityID, i, slots[i])
		}
		_ = s.syncVehicleContainerViewers(nil, entityID)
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
	normDim := normalizeHopperDim(dim)
	bx := int(math.Floor(x))
	by := int(math.Floor(y))
	bz := int(math.Floor(z))

	transferred := false

	// 1. Pull from container at (bx, by+1, bz) if the minecart has space.
	isFull := true
	for i := 0; i < HopperBlockSlotCount; i++ {
		if slots[i].IsEmpty() || slots[i].Count < DispenserItemMaxStackSize(slots[i]) {
			isFull = false
			break
		}
	}
	if !isFull {
		canAccept := func(st world.ItemStack, m ItemMeta, p string) bool {
			return canFitIntoHopperSlots(slots, nil, nil, st, m, p)
		}
		pulled, _, _, hadContainerBlock, ok := s.TryHopperExtractFromBlockAbove(normDim, bx, by+1, bz, canAccept)
		if ok {
			if insertOneIntoHopperSlots(slots, nil, nil, pulled, ItemMeta{}, "") {
				transferred = true
			}
		} else if !hadContainerBlock && s.entities != nil {
			// Suck dropped item entities in [x-0.85..x+0.85, y-0.5..y+1.75, z-0.85..z+0.85].
			cx, cz := int32(bx>>4), int32(bz>>4)
			nearby := s.entities.AppendInChunkRange(nil, cx, cz, 1)
			for i := range nearby {
				cand := &nearby[i]
				if !cand.IsItem() || cand.IsExperienceOrb() || cand.Item.IsEmpty() || cand.EffectiveDimension() != normDim {
					continue
				}
				if math.Abs(cand.X-x) <= 0.85 && cand.Y >= y-0.5 && cand.Y <= y+1.75 && math.Abs(cand.Z-z) <= 0.85 {
					live := s.entities.Get(cand.ID)
					if live == nil || live.Item.IsEmpty() || live.Item.Count <= 0 {
						continue
					}
					added := mergeStackIntoHopperSlots(slots, nil, nil, live.Item)
					if added > 0 {
						transferred = true
						if added >= live.Item.Count {
							s.entities.Remove(live.ID)
							cp := live.ChunkPos()
							s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayRemoveEntities,
								encodeRemoveEntitiesPacket(nil, []int32{live.ID}))
						} else {
							rem := world.NewItemStack(live.Item.ResolvedItemID(), live.Item.Count-added)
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
	if cache := s.DimensionChunks(normDim); cache != nil && by > world.MinY {
		belowState := cache.GetBlock(bx, by-1, bz)
		if IsHopperBlock(belowState) && s.IsHopperBlockEnabled(normDim, bx, by-1, bz) &&
			s.HopperTransferCooldown(normDim, bx, by-1, bz) <= 0 {
			for i := 0; i < HopperBlockSlotCount; i++ {
				cur := slots[i]
				if cur.IsEmpty() || cur.Count <= 0 {
					continue
				}
				single := world.NewItemStack(cur.ResolvedItemID(), 1)
				if single.IsEmpty() {
					single = world.NewNamedItemStack(cur.ResolvedID(), 1)
				}
				if s.HopperInsertIntoHopper(normDim, bx, by-1, bz, single, ItemMeta{}, "") {
					if cur.Count <= 1 {
						slots[i] = world.ItemStack{}
					} else {
						slots[i] = world.NewItemStack(cur.ResolvedItemID(), cur.Count-1)
					}
					s.SetHopperTransferCooldown(normDim, bx, by-1, bz, HopperTransferCooldownTicks)
					transferred = true
					break
				}
			}
		}
	}

	return transferred
}
