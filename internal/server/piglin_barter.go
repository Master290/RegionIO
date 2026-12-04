// Piglin bartering loot table, gold and guarded-block classification,
// bartering and gold pickup interactions, and guarded-block/gold-mining anger.
package server

import (
	"math/rand"
	"strings"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// PiglinBarterEntry describes one weighted entry in the vanilla 26.1.2
// `gameplay/piglin_bartering` loot table (total weight = 469 across 19 entries).
type PiglinBarterEntry struct {
	ItemID        string
	Weight        int
	MinCount      int
	MaxCount      int
	SoulSpeedBook bool
	SoulSpeedBoot bool
	FireResPotion bool
	SplashFireRes bool
	WaterBottle   bool
}

var vanillaPiglinBarterTable = []PiglinBarterEntry{
	{ItemID: "minecraft:enchanted_book", Weight: 5, MinCount: 1, MaxCount: 1, SoulSpeedBook: true},
	{ItemID: "minecraft:iron_boots", Weight: 8, MinCount: 1, MaxCount: 1, SoulSpeedBoot: true},
	{ItemID: "minecraft:potion", Weight: 8, MinCount: 1, MaxCount: 1, FireResPotion: true},
	{ItemID: "minecraft:splash_potion", Weight: 8, MinCount: 1, MaxCount: 1, SplashFireRes: true},
	{ItemID: "minecraft:potion", Weight: 10, MinCount: 1, MaxCount: 1, WaterBottle: true},
	{ItemID: "minecraft:iron_nugget", Weight: 10, MinCount: 10, MaxCount: 36},
	{ItemID: "minecraft:ender_pearl", Weight: 10, MinCount: 2, MaxCount: 4},
	{ItemID: "minecraft:dried_ghast", Weight: 10, MinCount: 1, MaxCount: 1},
	{ItemID: "minecraft:string", Weight: 20, MinCount: 3, MaxCount: 9},
	{ItemID: "minecraft:quartz", Weight: 20, MinCount: 5, MaxCount: 12},
	{ItemID: "minecraft:obsidian", Weight: 40, MinCount: 1, MaxCount: 1},
	{ItemID: "minecraft:crying_obsidian", Weight: 40, MinCount: 1, MaxCount: 3},
	{ItemID: "minecraft:fire_charge", Weight: 40, MinCount: 1, MaxCount: 1},
	{ItemID: "minecraft:leather", Weight: 40, MinCount: 2, MaxCount: 4},
	{ItemID: "minecraft:soul_sand", Weight: 40, MinCount: 2, MaxCount: 8},
	{ItemID: "minecraft:nether_brick", Weight: 40, MinCount: 2, MaxCount: 8},
	{ItemID: "minecraft:spectral_arrow", Weight: 40, MinCount: 6, MaxCount: 12},
	{ItemID: "minecraft:gravel", Weight: 40, MinCount: 8, MaxCount: 16},
	{ItemID: "minecraft:blackstone", Weight: 40, MinCount: 8, MaxCount: 16},
}

// PiglinBarterLootTable returns a copy of the 19-entry vanilla 26.1.2
// `gameplay/piglin_bartering` loot table (total weight 469).
func PiglinBarterLootTable() []PiglinBarterEntry {
	out := make([]PiglinBarterEntry, len(vanillaPiglinBarterTable))
	copy(out, vanillaPiglinBarterTable)
	return out
}

// RollPiglinBarterLootByWeightRoll selects and rolls the bartered item stack and
// ItemMeta for a deterministic weight roll in `[0, PiglinBarterTotalWeight)`.
func RollPiglinBarterLootByWeightRoll(weightRoll int, rng *rand.Rand) (stack world.ItemStack, meta ItemMeta, entry PiglinBarterEntry) {
	if weightRoll < 0 {
		weightRoll = 0
	}
	weightRoll %= PiglinBarterTotalWeight
	acc := 0
	chosen := vanillaPiglinBarterTable[len(vanillaPiglinBarterTable)-1]
	for _, e := range vanillaPiglinBarterTable {
		acc += e.Weight
		if weightRoll < acc {
			chosen = e
			break
		}
	}
	count := chosen.MinCount
	if chosen.MaxCount > chosen.MinCount && rng != nil {
		count += rng.Intn(chosen.MaxCount - chosen.MinCount + 1)
	}
	stack = world.NewNamedItemStack(chosen.ItemID, int32(count))
	if chosen.SoulSpeedBook || chosen.SoulSpeedBoot {
		lvl := 1
		if rng != nil {
			lvl = 1 + rng.Intn(3) // Soul Speed I..III
		}
		meta.SetEnchantment(EnchantSoulSpeed, lvl)
	}
	return stack, meta, chosen
}

// RollPiglinBarterLoot rolls one random outcome from the vanilla 26.1.2
// `gameplay/piglin_bartering` loot table.
func RollPiglinBarterLoot(rng *rand.Rand) (stack world.ItemStack, meta ItemMeta, entry PiglinBarterEntry) {
	roll := 0
	if rng != nil {
		roll = rng.Intn(PiglinBarterTotalWeight)
	}
	return RollPiglinBarterLootByWeightRoll(roll, rng)
}

// IsGoldArmorItem reports whether itemID is a piece of golden player armor that
// pacifies standard piglins in vanilla 26.1.2.
func IsGoldArmorItem(itemID string) bool {
	switch canonicalResourceName(itemID) {
	case "minecraft:golden_helmet", "minecraft:golden_chestplate",
		"minecraft:golden_leggings", "minecraft:golden_boots":
		return true
	default:
		return false
	}
}

// IsPlayerWearingGoldArmor reports whether session is wearing at least one piece
// of golden armor in slots 5..8 (helmet, chestplate, leggings, boots).
func IsPlayerWearingGoldArmor(session *PlayerSession) bool {
	if session == nil {
		return false
	}
	for slot := 5; slot <= 8; slot++ {
		st := session.InventorySlot(slot)
		if !st.IsEmpty() && IsGoldArmorItem(st.ResolvedID()) {
			return true
		}
	}
	return false
}

// IsPiglinLovedGoldItem reports whether itemID belongs to `#minecraft:piglin_loved`
// in Minecraft 26.1.2 (`data/minecraft/tags/item/piglin_loved.json`).
func IsPiglinLovedGoldItem(itemID string) bool {
	switch canonicalResourceName(itemID) {
	case "minecraft:gold_ingot", "minecraft:gold_block", "minecraft:raw_gold",
		"minecraft:raw_gold_block", "minecraft:gold_ore",
		"minecraft:deepslate_gold_ore", "minecraft:nether_gold_ore",
		"minecraft:gilded_blackstone", "minecraft:golden_apple",
		"minecraft:enchanted_golden_apple", "minecraft:golden_carrot",
		"minecraft:glistering_melon_slice", "minecraft:golden_helmet",
		"minecraft:golden_chestplate", "minecraft:golden_leggings",
		"minecraft:golden_boots", "minecraft:golden_sword",
		"minecraft:golden_spear", "minecraft:golden_pickaxe",
		"minecraft:golden_axe", "minecraft:golden_shovel",
		"minecraft:golden_hoe", "minecraft:golden_horse_armor",
		"minecraft:golden_nautilus_armor", "minecraft:golden_dandelion",
		"minecraft:light_weighted_pressure_plate", "minecraft:bell",
		"minecraft:clock":
		return true
	default:
		return false
	}
}

// IsPiglinGuardedBlock reports whether blockName is a container or gold block
// guarded by Piglins in vanilla 26.1.2 (`#minecraft:guarded_by_piglins`).
func IsPiglinGuardedBlock(blockName string) bool {
	norm := canonicalResourceName(blockName)
	if strings.HasSuffix(norm, "shulker_box") || strings.Contains(norm, "copper_chest") {
		return true
	}
	switch norm {
	case "minecraft:chest", "minecraft:trapped_chest", "minecraft:ender_chest",
		"minecraft:barrel", "minecraft:gold_block", "minecraft:raw_gold_block",
		"minecraft:gold_ore", "minecraft:deepslate_gold_ore",
		"minecraft:nether_gold_ore", "minecraft:gilded_blackstone":
		return true
	default:
		return false
	}
}

// StartPiglinBartering starts a piglin bartering (or admiring a `#piglin_loved`
// item) for `PiglinBarterAdmireTicks` (120 ticks = 6s). Only adult `minecraft:piglin`
// barters `minecraft:gold_ingot` (`Bartering = true`); baby piglins also pick up
// and admire `#piglin_loved` items (including dropped `gold_ingot`) in offhand
// without rolling barter loot.
func (s *Server) StartPiglinBartering(entityID int32, player *PlayerSession, itemStack world.ItemStack) bool {
	if s == nil || s.entities == nil || entityID <= 0 || itemStack.IsEmpty() {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypePiglin {
		return false
	}
	itemID := canonicalResourceName(itemStack.ResolvedID())
	if !IsPiglinLovedGoldItem(itemID) {
		return false
	}
	ps := s.ensurePiglinState(entityID)
	nm := s.netherMobs()
	nm.mu.Lock()
	if ps.AdmiringDisabledTicks > 0 && (player != nil || ps.AngerTarget != nil || ps.AngerMobID != 0) {
		nm.mu.Unlock()
		return false
	}
	if !ps.OffHandItem.IsEmpty() {
		nm.mu.Unlock()
		return false
	}
	if ps.Baby || s.IsMobBaby(entityID) {
		ps.OffHandItem = world.NewItemStack(itemStack.ResolvedItemID(), 1)
		ps.AdmireTicks = PiglinBarterAdmireTicks
		ps.Bartering = false
		ps.BarterPlayer = nil
		mainH := ps.MainHandItem
		offH := ps.OffHandItem
		nm.mu.Unlock()
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, protocol.PlaySetEquipment,
			EncodePiglinEquipmentPacket(entityID, mainH, offH))
		return true
	}
	wasAngryAtPlayer := player != nil && (ps.AngerTarget == player || !IsPlayerWearingGoldArmor(player))
	ps.OffHandItem = world.NewItemStack(itemStack.ResolvedItemID(), 1)
	ps.AdmireTicks = PiglinBarterAdmireTicks
	ps.Bartering = itemID == "minecraft:gold_ingot"
	ps.BarterPlayer = player
	// Distracting an angry piglin with gold calms its immediate aggro while admiring.
	if ps.AngerTarget == player {
		ps.AngerTarget = nil
		ps.AngerTicks = 0
	}
	mainH := ps.MainHandItem
	offH := ps.OffHandItem
	nm.mu.Unlock()

	if player != nil && wasAngryAtPlayer {
		ensurePiglinAdvancementsRegistered()
		s.GrantCriterion(player, "minecraft:nether/distract_piglin", "distract_piglin")
	}
	cp := ent.ChunkPos()
	dim := ent.EffectiveDimension()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEquipment,
		EncodePiglinEquipmentPacket(entityID, mainH, offH))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundPiglinAdmiringItem, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	return true
}

// CompletePiglinBarter finishes an active adult piglin barter (or forces immediate
// completion), consuming the held `minecraft:gold_ingot`, rolling an item from
// `gameplay/piglin_bartering`, and throwing the item entity via exact vanilla
// `PiglinAi.throwItems` + `BehaviorUtils.throwItem` (`getEyeY() - 0.3F`, speed `0.3`).
func (s *Server) CompletePiglinBarter(entityID int32, rng *rand.Rand) (barteredStack world.ItemStack, barteredMeta ItemMeta, droppedEntityID int32, ok bool) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return world.ItemStack{}, ItemMeta{}, 0, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypePiglin {
		return world.ItemStack{}, ItemMeta{}, 0, false
	}
	ps := s.ensurePiglinState(entityID)
	nm := s.netherMobs()
	nm.mu.Lock()
	if ps.Baby || (!ps.Bartering && canonicalResourceName(ps.OffHandItem.ResolvedID()) != "minecraft:gold_ingot") {
		nm.mu.Unlock()
		return world.ItemStack{}, ItemMeta{}, 0, false
	}
	barterPlayer := ps.BarterPlayer
	mainH := ps.MainHandItem
	ps.OffHandItem = world.ItemStack{}
	ps.AdmireTicks = 0
	ps.Bartering = false
	ps.BarterPlayer = nil
	nm.mu.Unlock()

	dim := ent.EffectiveDimension()
	cache := s.DimensionChunks(dim)
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEquipment,
		EncodePiglinEquipmentPacket(entityID, mainH, world.ItemStack{}))

	// Find `NEAREST_VISIBLE_PLAYER` within 16 blocks (preferring `barterPlayer` if visible & in range).
	hasTargetPos := false
	var targetX, targetY, targetZ float64
	const maxPlayerSq = PiglinAggroRange * PiglinAggroRange
	if barterPlayer != nil && !barterPlayer.IsDead() {
		pSnap := barterPlayer.Snapshot()
		if pSnap.GameMode != GameModeSpectator && world.NormalizeDimension(pSnap.Dimension) == dim {
			dx, dy, dz := pSnap.X-ent.X, pSnap.Y-ent.Y, pSnap.Z-ent.Z
			if dx*dx+dy*dy+dz*dz <= maxPlayerSq &&
				hasColliderLineOfSight2612(cache, ent.X, ent.Y+PiglinEyeHeightAdult2612, ent.Z, pSnap.X, pSnap.Y+1.62, pSnap.Z) {
				hasTargetPos = true
				targetX, targetY, targetZ = pSnap.X, pSnap.Y, pSnap.Z
			}
		}
	}
	if !hasTargetPos {
		bestSq := maxPlayerSq + 1.0
		for _, p := range s.onlinePlayersSnapshot() {
			if p == nil || p.IsDead() {
				continue
			}
			pSnap := p.Snapshot()
			if pSnap.GameMode == GameModeSpectator || world.NormalizeDimension(pSnap.Dimension) != dim {
				continue
			}
			dx, dy, dz := pSnap.X-ent.X, pSnap.Y-ent.Y, pSnap.Z-ent.Z
			dSq := dx*dx + dy*dy + dz*dz
			if dSq <= maxPlayerSq && dSq < bestSq &&
				hasColliderLineOfSight2612(cache, ent.X, ent.Y+PiglinEyeHeightAdult2612, ent.Z, pSnap.X, pSnap.Y+1.62, pSnap.Z) {
				bestSq = dSq
				hasTargetPos = true
				targetX, targetY, targetZ = pSnap.X, pSnap.Y, pSnap.Z
			}
		}
	}

	barteredStack, barteredMeta, _ = RollPiglinBarterLoot(rng)
	spawnX, spawnY, spawnZ, vx, vy, vz := ComputePiglinThrowVelocity2612(
		ent.X, ent.Y, ent.Z, PiglinEyeHeightAdult2612, hasTargetPos, targetX, targetY, targetZ, rng,
	)
	droppedEntityID, _ = s.SpawnItemEntityInDimension(dim, spawnX, spawnY, spawnZ, barteredStack)
	if droppedEntityID > 0 {
		s.entities.Update(droppedEntityID, func(e *world.Entity) {
			e.PickupDelay = PiglinDefaultPickupDelayTicks2612
			e.VelocityX = clampVelocityShort(vx)
			e.VelocityY = clampVelocityShort(vy)
			e.VelocityZ = clampVelocityShort(vz)
		})
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEntityMotion,
			EncodeSetEntityMotionPacket(droppedEntityID, vx, vy, vz))
	}
	return barteredStack, barteredMeta, droppedEntityID, droppedEntityID > 0
}

// InteractWithPiglin handles a player right-clicking an adult `minecraft:piglin`
// with `minecraft:gold_ingot` to initiate bartering (`PiglinAi.mobInteract` + `canAdmire`).
func (s *Server) InteractWithPiglin(session *PlayerSession, entityID int32) bool {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator || snap.Health <= 0 {
		return false
	}
	held := session.HeldItem()
	if held.IsEmpty() || canonicalResourceName(held.ResolvedID()) != "minecraft:gold_ingot" {
		return false
	}
	ps, ok := s.GetPiglinState(entityID)
	if ok && (ps.Baby || s.IsMobBaby(entityID) || ps.AdmiringDisabledTicks > 0 || !ps.OffHandItem.IsEmpty() || ps.AdmireTicks > 0) {
		return false
	}
	if !s.StartPiglinBartering(entityID, session, held) {
		return false
	}
	consumeOneHeldItemInSurvival(session)
	return true
}

// TryPiglinPickUpGoldItem attempts to make a piglin pick up a `#piglin_loved`
// item (or `minecraft:gold_nugget`) stack from the ground.
func (s *Server) TryPiglinPickUpGoldItem(entityID int32, stack world.ItemStack, thrower *PlayerSession) bool {
	if s == nil || entityID <= 0 || stack.IsEmpty() {
		return false
	}
	itemID := canonicalResourceName(stack.ResolvedID())
	if itemID == "minecraft:gold_nugget" {
		ent := s.entities.Get(entityID)
		if ent == nil || canonicalResourceName(ent.TypeName) != MobTypePiglin {
			return false
		}
		ps := s.ensurePiglinState(entityID)
		nm := s.netherMobs()
		nm.mu.Lock()
		defer nm.mu.Unlock()
		if len(ps.Inventory) >= PiglinInventorySlots {
			return false
		}
		ps.Inventory = append(ps.Inventory, stack)
		return true
	}
	if !IsPiglinLovedGoldItem(itemID) {
		return false
	}
	return s.StartPiglinBartering(entityID, thrower, stack)
}

func (s *Server) angerNearbyPiglins2612(dimension string, x, y, z int, player *PlayerSession, requireVisibility bool) int {
	if s == nil || s.entities == nil || player == nil || player.IsDead() {
		return 0
	}
	pSnap := player.Snapshot()
	if pSnap.GameMode == GameModeCreative || pSnap.GameMode == GameModeSpectator {
		return 0
	}
	normDim := world.NormalizeDimension(dimension)
	cache := s.DimensionChunks(normDim)
	const maxDistSq = PiglinAggroRange * PiglinAggroRange
	bx, by, bz := float64(x)+0.5, float64(y)+0.5, float64(z)+0.5
	alerted := 0

	nm := s.netherMobs()
	nm.mu.Lock()
	for id, ps := range nm.piglins {
		if ps == nil || ps.Baby {
			continue
		}
		ent := s.entities.Get(id)
		if ent == nil || ent.EffectiveDimension() != normDim {
			continue
		}
		dxP, dyP, dzP := ent.X-pSnap.X, ent.Y-pSnap.Y, ent.Z-pSnap.Z
		dxB, dyB, dzB := ent.X-bx, ent.Y-by, ent.Z-bz
		inRange := (dxP*dxP+dyP*dyP+dzP*dzP <= maxDistSq) || (dxB*dxB+dyB*dyB+dzB*dzB <= maxDistSq)
		if !inRange {
			continue
		}
		if requireVisibility && !hasColliderLineOfSight2612(cache, ent.X, ent.Y+PiglinEyeHeightAdult2612, ent.Z, pSnap.X, pSnap.Y+1.62, pSnap.Z) {
			continue
		}
		ps.AngerTarget = player
		ps.AngerTicks = PiglinAngerDurationTicks
		alerted++
	}
	nm.mu.Unlock()
	return alerted
}

// NotifyPiglinsPlayerOpenedGuardedBlock implements `PiglinAi.angerNearbyPiglins(level, player, true)`
// when a player opens a guarded container (`chest`, `trapped_chest`, `copper_chest`,
// `barrel`, `shulker_box`, `ender_chest`), requiring line-of-sight (`BehaviorUtils.canSee`)
// and angering visible adult Piglins/Brutes within 16 blocks for 600 ticks even through gold armor!
func (s *Server) NotifyPiglinsPlayerOpenedGuardedBlock(dimension string, x, y, z int, player *PlayerSession) int {
	return s.angerNearbyPiglins2612(dimension, x, y, z, player, true)
}

// NotifyPiglinsPlayerMinedGoldBlock implements `PiglinAi.angerNearbyPiglins(level, player, false)`
// (`Block.playerWillDestroy`) when a player breaks a `#minecraft:guarded_by_piglins`
// block — does NOT require line-of-sight!
func (s *Server) NotifyPiglinsPlayerMinedGoldBlock(dimension string, x, y, z int, player *PlayerSession) int {
	return s.angerNearbyPiglins2612(dimension, x, y, z, player, false)
}
