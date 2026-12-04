// Dispenser direction, position, velocity, effect, random-slot, insertion,
// consumption, tool-durability, item-entity, hopper, and generic_3x3 UI helpers.

package server

import (
	"errors"
	"math"
	"math/rand"
	"strings"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// --- Direction, Position, Smoke Data, and Spread Helpers ---

// DispenserFacingAt returns the `facing` property ("north", "south", "west",
// "east", "up", "down") of a dispenser or dropper at (dim, x, y, z).
func (s *Server) DispenserFacingAt(dim string, x, y, z int) string {
	normDim := normalizeDispenserDim(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return "north"
	}
	props := world.BlockProperties(cache.GetBlock(x, y, z))
	if f := props["facing"]; f != "" {
		return f
	}
	return "north"
}

// DispenserFacingVector returns the unit step vector (dx, dy, dz) for a
// dispenser/dropper `facing` string.
func DispenserFacingVector(facing string) (dx, dy, dz int) {
	switch strings.ToLower(facing) {
	case "down":
		return 0, -1, 0
	case "up":
		return 0, 1, 0
	case "north":
		return 0, 0, -1
	case "south":
		return 0, 0, 1
	case "west":
		return -1, 0, 0
	case "east":
		return 1, 0, 0
	default:
		return 0, 0, -1
	}
}

// DispenserSmokeDirectionData returns the vanilla 3D direction index (0..5)
// used as the data parameter of LevelEvent.PARTICLES_SHOOT_SMOKE (2000) in 26.1.2:
// 0=down, 1=up, 2=north, 3=south, 4=west, 5=east.
func DispenserSmokeDirectionData(facing string) int32 {
	switch strings.ToLower(facing) {
	case "down":
		return 0
	case "up":
		return 1
	case "north":
		return 2
	case "south":
		return 3
	case "west":
		return 4
	case "east":
		return 5
	default:
		return 2
	}
}

// DispenserDispensePosition returns the vanilla world coordinates (px, py, pz)
// where a dispenser/dropper at (x, y, z) facing `facing` spawns items or
// projectiles, matching DispenserBlock.getDispensePosition:
//   - px = x + 0.5 + 0.7 * stepX
//   - py = y + 0.5 + 0.7 * stepY - (stepY == 0 ? 0.15625 : 0) for dropped items,
//     or y + 0.5 + 0.7 * stepY - 0.1 for projectiles
//   - pz = z + 0.5 + 0.7 * stepZ
func DispenserDispensePosition(x, y, z int, facing string, isProjectile bool) (px, py, pz float64) {
	dx, dy, dz := DispenserFacingVector(facing)
	px = float64(x) + 0.5 + 0.7*float64(dx)
	py = float64(y) + 0.5 + 0.7*float64(dy)
	pz = float64(z) + 0.5 + 0.7*float64(dz)
	if isProjectile {
		py -= 0.1
	} else if dy == 0 {
		py -= 0.15625
	}
	return px, py, pz
}

// DispenserItemVelocity computes the initial velocity (vx, vy, vz) with vanilla
// random Gaussian spread for an item dropped by a dispenser or dropper
// (DefaultDispenseItemBehavior.spawnItem with speed = 6).
func DispenserItemVelocity(facing string, rng *rand.Rand) (vx, vy, vz float64) {
	dx, dy, dz := DispenserFacingVector(facing)
	g := 0.25
	if rng != nil {
		g = rng.Float64()*0.1 + 0.2
	}
	vx = float64(dx) * g
	vy = 0.2
	if dy != 0 {
		vy = float64(dy) * g
	}
	vz = float64(dz) * g
	if rng != nil {
		const spread = 0.0075 * 6.0
		vx += rng.NormFloat64() * spread
		vy += rng.NormFloat64() * spread
		vz += rng.NormFloat64() * spread
	}
	return vx, vy, vz
}

// DispenserProjectileVelocity computes the initial velocity (vx, vy, vz) with
// vanilla Gaussian inaccuracy for a projectile fired from a dispenser
// (ProjectileDispenseBehavior: power = 1.1, uncertainty = 6.0).
func DispenserProjectileVelocity(facing string, power, uncertainty float64, rng *rand.Rand) (vx, vy, vz float64) {
	dx, dy, dz := DispenserFacingVector(facing)
	dirX := float64(dx)
	dirY := float64(dy) + 0.1
	dirZ := float64(dz)
	length := math.Sqrt(dirX*dirX + dirY*dirY + dirZ*dirZ)
	if length > 1e-6 {
		dirX /= length
		dirY /= length
		dirZ /= length
	}
	if rng != nil && uncertainty > 0 {
		const spreadScale = 0.0172275
		dirX += rng.NormFloat64() * spreadScale * uncertainty
		dirY += rng.NormFloat64() * spreadScale * uncertainty
		dirZ += rng.NormFloat64() * spreadScale * uncertainty
	}
	return dirX * power, dirY * power, dirZ * power
}

func (s *Server) broadcastDispenserEffects(dim string, x, y, z int, facing string, soundEvent int32, emitSmoke bool) {
	if s == nil {
		return
	}
	normDim := normalizeDispenserDim(dim)
	cx, cz := int32(x>>4), int32(z>>4)
	if soundEvent != 0 {
		s.BroadcastDimensionChunk(normDim, cx, cz, PlayLevelEventCB,
			EncodeLevelEventPacket(soundEvent, x, y, z, 0, false))
	}
	if emitSmoke {
		dirData := DispenserSmokeDirectionData(facing)
		s.BroadcastDimensionChunk(normDim, cx, cz, PlayLevelEventCB,
			EncodeLevelEventPacket(LevelEventParticlesShootSmoke, x, y, z, dirData, false))
	}
	var soundName string
	switch soundEvent {
	case LevelEventSoundDispense:
		soundName = "minecraft:block.dispenser.dispense"
	case LevelEventSoundFailDispense:
		soundName = "minecraft:block.dispenser.fail"
	case LevelEventSoundLaunchProjectile:
		soundName = "minecraft:block.dispenser.launch"
	case LevelEventSoundFireworkShoot:
		soundName = "minecraft:entity.firework_rocket.launch"
	case LevelEventSoundFireChargeShoot:
		soundName = "minecraft:item.firecharge.use"
	}
	if soundName != "" {
		s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket(soundName, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))
	}
}

// ChooseRandomDispenserSlot selects a uniformly random non-empty slot index
// (0..8) from slots, matching vanilla DispenserBlockEntity.getRandomSlot.
// Returns -1 when all 9 slots are empty.
func ChooseRandomDispenserSlot(slots [DispenserSlotCount]world.ItemStack, rng *rand.Rand) int {
	chosen := -1
	nonEmptyCount := 0
	for i := 0; i < DispenserSlotCount; i++ {
		if slots[i].IsEmpty() || slots[i].Count <= 0 {
			continue
		}
		nonEmptyCount++
		if rng == nil || rng.Intn(nonEmptyCount) == 0 {
			chosen = i
		}
	}
	return chosen
}

// TryInsertIntoDispenser attempts to merge `stack` (with optional `meta` and
// `potionType`) into the 9 slots of the dispenser/dropper at (dim, x, y, z).
// Returns the uninserted remainder stack.
func (s *Server) TryInsertIntoDispenser(
	dim string,
	x, y, z int,
	stack world.ItemStack,
	meta ItemMeta,
	potionType string,
) world.ItemStack {
	if s == nil || stack.IsEmpty() || stack.Count <= 0 {
		return world.ItemStack{}
	}
	normDim := normalizeDispenserDim(dim)
	ds := s.dispenserState()
	ds.mu.Lock()
	be := s.getOrCreateDispenserLocked(ds, normDim, x, y, z)
	unpacked := s.unpackDispenserLootTableLocked(be)
	rem := mergeIntoDispenserFullLocked(be, stack, meta, potionType, nil, nil)
	changed := rem.Count != stack.Count
	ds.mu.Unlock()
	if changed || unpacked {
		_ = s.SaveChunkDispensers(normDim, int32(x>>4), int32(z>>4))
	}
	if changed {
		s.updateDispenserComparatorsAndBroadcast(normDim, x, y, z)
		_ = s.SyncDispenserViewers(nil, x, y, z)
	}
	return rem
}

func (s *Server) hopperInsertIntoDispenserFull(
	dim string,
	x, y, z int,
	stack world.ItemStack,
	meta ItemMeta,
	potionType string,
	shulkerData *ShulkerBoxItemData,
	rawComp *nbt.Compound,
) bool {
	if s == nil || stack.IsEmpty() || stack.Count <= 0 {
		return false
	}
	single := world.NewItemStack(stack.ResolvedItemID(), 1)
	if single.IsEmpty() {
		single = world.NewNamedItemStack(stack.ResolvedID(), 1)
	}
	normDim := normalizeDispenserDim(dim)
	ds := s.dispenserState()
	ds.mu.Lock()
	be := s.getOrCreateDispenserLocked(ds, normDim, x, y, z)
	unpacked := s.unpackDispenserLootTableLocked(be)
	rem := mergeIntoDispenserFullLocked(be, single, meta, potionType, shulkerData, rawComp)
	inserted := rem.IsEmpty()
	ds.mu.Unlock()
	if inserted || unpacked {
		_ = s.SaveChunkDispensers(normDim, int32(x>>4), int32(z>>4))
	}
	if inserted {
		s.updateDispenserComparatorsAndBroadcast(normDim, x, y, z)
		_ = s.SyncDispenserViewers(nil, x, y, z)
	}
	return inserted
}

func mergeIntoDispenserLocked(
	be *DispenserBlockEntity,
	stack world.ItemStack,
	meta ItemMeta,
	potionType string,
) world.ItemStack {
	return mergeIntoDispenserFullLocked(be, stack, meta, potionType, nil, nil)
}

func mergeIntoDispenserFullLocked(
	be *DispenserBlockEntity,
	stack world.ItemStack,
	meta ItemMeta,
	potionType string,
	shulkerData *ShulkerBoxItemData,
	rawComp *nbt.Compound,
) world.ItemStack {
	if be == nil || stack.IsEmpty() || stack.Count <= 0 {
		return world.ItemStack{}
	}
	maxStack := DispenserItemMaxStackSize(stack)
	remaining := stack.Count
	itemID := stack.ResolvedItemID()

	// 1. Merge into existing matching non-full stacks if stackable and metadata-compatible.
	if maxStack > 1 && shulkerData == nil && rawComp == nil {
		for i := 0; i < DispenserSlotCount && remaining > 0; i++ {
			cur := be.Slots[i]
			if cur.IsEmpty() || cur.ResolvedItemID() != itemID || cur.Count >= maxStack {
				continue
			}
			if be.SlotPotions[i] != potionType || !dispenserItemMetaEqual(be.SlotMeta[i], meta) || be.SlotComponents[i] != nil {
				continue
			}
			space := maxStack - cur.Count
			take := remaining
			if take > space {
				take = space
			}
			be.Slots[i].Count += take
			remaining -= take
		}
	}

	// 2. Place into empty slots.
	for i := 0; i < DispenserSlotCount && remaining > 0; i++ {
		if !be.Slots[i].IsEmpty() {
			continue
		}
		take := remaining
		if take > maxStack {
			take = maxStack
		}
		placed := world.NewItemStack(itemID, take)
		if placed.IsEmpty() {
			placed = world.NewNamedItemStack(stack.ResolvedID(), take)
		}
		be.Slots[i] = placed
		be.SlotMeta[i] = meta.Clone()
		be.SlotPotions[i] = potionType
		be.SlotFireworks[i] = FireworksComponent{}
		if shulkerData != nil && !shulkerData.IsEmpty() {
			be.SlotShulkerData[i] = shulkerData.Clone()
			be.SlotShulkerItems[i] = shulkerData.Slots
		} else {
			be.SlotShulkerData[i] = nil
			be.SlotShulkerItems[i] = [ChestSlotCount]world.ItemStack{}
		}
		be.SlotComponents[i] = world.CloneNBTCompound(rawComp)
		remaining -= take
	}

	if remaining <= 0 {
		return world.ItemStack{}
	}
	out := world.NewItemStack(itemID, remaining)
	if out.IsEmpty() {
		out = world.NewNamedItemStack(stack.ResolvedID(), remaining)
	}
	return out
}

func dispenserItemMetaEqual(a, b ItemMeta) bool {
	if a.Damage != b.Damage || a.CustomName != b.CustomName || a.RepairCost != b.RepairCost {
		return false
	}
	if len(a.Enchantments) != len(b.Enchantments) {
		return false
	}
	for k, v := range a.Enchantments {
		if b.EnchantmentLevel(k) != v {
			return false
		}
	}
	return true
}

func clampDispenserFloat(v, minV, maxV float64) float64 {
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

// consumeWithRemainderLocked decrements 1 item from `slot` in `be` and places
// `remainder` (with `remPotion`) into `slot` if it became empty, or merges it
// into another slot of `be` (returning any overflow stack to be ejected into the world).
func consumeWithRemainderLocked(
	be *DispenserBlockEntity,
	slot int,
	remainder world.ItemStack,
	remPotion string,
) (overflow world.ItemStack) {
	if be == nil || slot < 0 || slot >= DispenserSlotCount {
		return remainder
	}
	cur := be.Slots[slot]
	if cur.Count <= 1 {
		be.Slots[slot] = remainder
		be.SlotMeta[slot] = ItemMeta{}
		be.SlotPotions[slot] = remPotion
		be.SlotFireworks[slot] = FireworksComponent{}
		be.SlotShulkerItems[slot] = [ChestSlotCount]world.ItemStack{}
		be.SlotShulkerData[slot] = nil
		be.SlotComponents[slot] = nil
		return world.ItemStack{}
	}
	be.Slots[slot].Count--
	if remainder.IsEmpty() {
		return world.ItemStack{}
	}
	return mergeIntoDispenserLocked(be, remainder, ItemMeta{}, remPotion)
}

func decrementDispenserSlotLocked(be *DispenserBlockEntity, slot int) {
	if be == nil || slot < 0 || slot >= DispenserSlotCount {
		return
	}
	if be.Slots[slot].Count <= 1 {
		be.Slots[slot] = world.ItemStack{}
		be.SlotMeta[slot] = ItemMeta{}
		be.SlotPotions[slot] = ""
		be.SlotFireworks[slot] = FireworksComponent{}
		be.SlotShulkerItems[slot] = [ChestSlotCount]world.ItemStack{}
		be.SlotShulkerData[slot] = nil
		be.SlotComponents[slot] = nil
	} else {
		be.Slots[slot].Count--
	}
}

func damageDispenserToolSlotLocked(be *DispenserBlockEntity, slot int, maxDurability int32, rng *rand.Rand) (broke bool) {
	return damageDispenserToolSlotByAmountLocked(be, slot, 1, maxDurability, rng)
}

func damageDispenserToolSlotByAmountLocked(be *DispenserBlockEntity, slot int, wearAmount, maxDurability int32, rng *rand.Rand) (broke bool) {
	if be == nil || slot < 0 || slot >= DispenserSlotCount || be.Slots[slot].IsEmpty() {
		return false
	}
	if wearAmount <= 0 {
		wearAmount = 1
	}
	meta := be.SlotMeta[slot]
	unbreaking := meta.EnchantmentLevel("minecraft:unbreaking")
	var actualWear int32
	for i := int32(0); i < wearAmount; i++ {
		if unbreaking > 0 && rng != nil {
			// Vanilla tool Unbreaking formula: 1 / (level + 1) chance to consume durability.
			if rng.Intn(int(unbreaking)+1) != 0 {
				continue
			}
		}
		actualWear++
	}
	if actualWear == 0 {
		return false
	}
	meta.Damage += actualWear
	if meta.Damage >= maxDurability {
		decrementDispenserSlotLocked(be, slot)
		return true
	}
	be.SlotMeta[slot] = meta
	return false
}

// spawnDispensedItemEntity spawns a dropped item entity in front of the
// dispenser/dropper at (x, y, z) with vanilla velocity and Gaussian spread.
func (s *Server) spawnDispensedItemEntity(dim string, x, y, z int, facing string, stack world.ItemStack, rng *rand.Rand) int32 {
	return s.spawnDispensedItemEntityFull(dim, x, y, z, facing, stack, ItemMeta{}, "", nil, rng)
}

func (s *Server) spawnDispensedItemEntityFull(
	dim string,
	x, y, z int,
	facing string,
	stack world.ItemStack,
	meta ItemMeta,
	potionType string,
	shulkerData *ShulkerBoxItemData,
	rng *rand.Rand,
) int32 {
	if s == nil || stack.IsEmpty() {
		return 0
	}
	normDim := normalizeDispenserDim(dim)
	px, py, pz := DispenserDispensePosition(x, y, z, facing, false)
	vx, vy, vz := DispenserItemVelocity(facing, rng)
	entID, ent := s.SpawnItemEntityInDimension(normDim, px, py, pz, stack)
	if ent != nil {
		ent.VelocityX = int16(clampDispenserFloat(vx*8000, -32767, 32767))
		ent.VelocityY = int16(clampDispenserFloat(vy*8000, -32767, 32767))
		ent.VelocityZ = int16(clampDispenserFloat(vz*8000, -32767, 32767))
	}
	if entID > 0 {
		if !meta.IsEmpty() {
			ft := s.fishingTracker()
			ft.mu.Lock()
			ft.droppedMeta[entID] = meta.Clone()
			ft.mu.Unlock()
		}
		if potionType != "" && IsPotionOrTippedArrowItem(stack) {
			s.AssociateDroppedPotionEntity(entID, potionType)
		}
		if shulkerData != nil && !shulkerData.IsEmpty() && IsShulkerBoxItemOrBlock(stack.ResolvedID()) {
			s.AssociateDroppedShulkerBoxEntity(entID, shulkerData)
		}
	}
	return entID
}

// --- Hopper & UI Hooks for Dispenser / Dropper (for Agent B's containers.go) ---

// HopperInsertIntoDispenser attempts to insert 1 item from a hopper into the
// dispenser or dropper at (dim, x, y, z).
func (s *Server) HopperInsertIntoDispenser(dim string, x, y, z int, stack world.ItemStack, meta ItemMeta, potionType string) bool {
	if s == nil || stack.IsEmpty() {
		return false
	}
	single := world.NewItemStack(stack.ResolvedItemID(), 1)
	if single.IsEmpty() {
		single = world.NewNamedItemStack(stack.ResolvedID(), 1)
	}
	rem := s.TryInsertIntoDispenser(dim, x, y, z, single, meta, potionType)
	return rem.IsEmpty()
}

// HopperExtractFromDispenser extracts 1 item from the first non-empty slot
// (0..8) of the dispenser or dropper at (dim, x, y, z).
func (s *Server) HopperExtractFromDispenser(dim string, x, y, z int) (stack world.ItemStack, meta ItemMeta, potionType string, ok bool) {
	if s == nil {
		return world.ItemStack{}, ItemMeta{}, "", false
	}
	normDim := normalizeDispenserDim(dim)
	ds := s.dispenserState()
	ds.mu.Lock()
	s.ensureChunkDispensersLoadedLocked(ds, normDim, int32(x>>4), int32(z>>4))
	be := ds.blocks[dispenserBlockKey{dim: normDim, x: x, y: y, z: z}]
	if be == nil {
		ds.mu.Unlock()
		return world.ItemStack{}, ItemMeta{}, "", false
	}
	unpacked := s.unpackDispenserLootTableLocked(be)
	foundSlot := -1
	for i := 0; i < DispenserSlotCount; i++ {
		if !be.Slots[i].IsEmpty() && be.Slots[i].Count > 0 {
			foundSlot = i
			break
		}
	}
	if foundSlot < 0 {
		ds.mu.Unlock()
		if unpacked {
			_ = s.SaveChunkDispensers(normDim, int32(x>>4), int32(z>>4))
		}
		return world.ItemStack{}, ItemMeta{}, "", false
	}
	cur := be.Slots[foundSlot]
	stack = world.NewItemStack(cur.ResolvedItemID(), 1)
	if stack.IsEmpty() {
		stack = world.NewNamedItemStack(cur.ResolvedID(), 1)
	}
	meta = be.SlotMeta[foundSlot].Clone()
	potionType = be.SlotPotions[foundSlot]
	decrementDispenserSlotLocked(be, foundSlot)
	ds.mu.Unlock()

	_ = s.SaveChunkDispensers(normDim, int32(x>>4), int32(z>>4))
	s.updateDispenserComparatorsAndBroadcast(normDim, x, y, z)
	_ = s.SyncDispenserViewers(nil, x, y, z)
	return stack, meta, potionType, true
}

// OpenDispenserOrDropper opens the 3x3 Dispenser or Dropper screen
// (`MenuTypeGeneric3x3`) at (x, y, z) for session.
func (s *Server) OpenDispenserOrDropper(session *PlayerSession, x, y, z int) (int32, error) {
	if s == nil || session == nil {
		return 0, errors.New("server: nil session")
	}
	_ = s.CloseContainer(session, 0, false)

	dim := normalizeDispenserDim(session.Dimension())
	title := "Dispenser"
	if cache := s.DimensionChunks(dim); cache != nil {
		if world.BlockName(cache.GetBlock(x, y, z)) == "minecraft:dropper" {
			title = "Dropper"
		}
	}

	tr := getContainerTracker(session)
	tr.mu.Lock()
	tr.nextWindow = (tr.nextWindow % 100) + 1
	cid := tr.nextWindow
	tr.open = &OpenContainerState{
		ContainerID: cid,
		MenuType:    MenuTypeGeneric3x3,
		BlockX:      x,
		BlockY:      y,
		BlockZ:      z,
	}
	carried := tr.carried
	tr.mu.Unlock()

	s.EmitGameEvent(dim, GameEventContainerOpen, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, VibrationSource{Player: session})

	if session.send != nil {
		if err := session.send(protocol.PlayOpenScreen, EncodeOpenScreen(cid, MenuTypeGeneric3x3, title)); err != nil {
			return cid, err
		}
		slots := s.BuildDispenserMenuSlots(session, x, y, z)
		stateID := session.NextContainerStateID()
		if err := session.send(protocol.PlayContainerSetContent, EncodeContainerContent(cid, stateID, slots, carried)); err != nil {
			return cid, err
		}
	}
	return cid, nil
}

// BuildDispenserMenuSlots builds the 45-slot slice (9 dispenser/dropper slots +
// 27 main inventory + 9 hotbar) for the generic_3x3 screen at (x, y, z).
func (s *Server) BuildDispenserMenuSlots(session *PlayerSession, x, y, z int) []world.ItemStack {
	dim := world.DimensionOverworld
	if session != nil && session.Dimension() != "" {
		dim = session.Dimension()
	}
	dispSlots := s.DispenserSlotsInDimension(dim, x, y, z)
	out := make([]world.ItemStack, DispenserMenuSlotCount)
	copy(out[:DispenserSlotCount], dispSlots[:])
	if session != nil {
		for i := 0; i < 27; i++ {
			out[DispenserSlotCount+i] = session.InventorySlot(9 + i)
		}
		for i := 0; i < 9; i++ {
			out[DispenserSlotCount+27+i] = session.InventorySlot(36 + i)
		}
	}
	return out
}

// ApplyDispenserOrDropperClickLocked processes a container click on an open
// `MenuTypeGeneric3x3` dispenser/dropper screen while `tr.mu` is held.
func (s *Server) ApplyDispenserOrDropperClickLocked(
	session *PlayerSession,
	tr *playerContainerTracker,
	bx, by, bz, slot int,
	button int8,
	mode int32,
) {
	if s == nil || session == nil || tr == nil || slot < 0 || slot >= DispenserMenuSlotCount {
		return
	}
	dim := normalizeDispenserDim(session.Dimension())
	slots := s.BuildDispenserMenuSlots(session, bx, by, bz)

	switch mode {
	case ContainerInputPickup:
		slots[slot], tr.carried = applyPickupSlot(slots[slot], tr.carried, button)
	case ContainerInputQuickMove:
		if slot < DispenserSlotCount {
			slots[slot] = mergeIntoSlotSlice(slots, slots[slot], DispenserSlotCount, DispenserMenuSlotCount)
		} else {
			slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 0, DispenserSlotCount)
		}
	}

	for i := 0; i < DispenserSlotCount; i++ {
		s.SetDispenserSlotInDimension(dim, bx, by, bz, i, slots[i])
	}
	for i := 0; i < 27; i++ {
		session.SetInventorySlot(9+i, slots[DispenserSlotCount+i])
	}
	for i := 0; i < 9; i++ {
		session.SetInventorySlot(36+i, slots[DispenserSlotCount+27+i])
	}
}

// SyncDispenserViewers synchronizes the open generic_3x3 container screen for
// any players viewing the dispenser/dropper at (bx, by, bz).
func (s *Server) SyncDispenserViewers(actor *PlayerSession, bx, by, bz int) error {
	if s == nil {
		return nil
	}
	s.playersMu.RLock()
	sessions := make([]*PlayerSession, 0, len(s.players))
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	var firstErr error
	for _, sess := range sessions {
		open := sess.OpenContainer()
		if open != nil && open.MenuType == MenuTypeGeneric3x3 &&
			open.BlockX == bx && open.BlockY == by && open.BlockZ == bz {
			if err := s.syncOpenContainer(sess); err != nil && firstErr == nil {
				firstErr = err
			}
		} else if sess == actor {
			if err := s.syncOpenContainer(sess); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}
