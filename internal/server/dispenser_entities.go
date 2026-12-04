// Entity-targeted dispenser behaviors and state: armor/skull/pumpkin equipping,
// golem/wither summoning, animal equipment, minecarts and boats, spawn eggs,
// armor stands, shearing and brushing, and entity bounding-box lookup helpers.

package server

import (
	"math/rand"
	"strings"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// --- Equipping Armor, Elytra, Shield, Heads/Skulls, and Carved Pumpkin ---

func isSkullOrHeadItem(itemID string) bool {
	switch canonicalResourceName(itemID) {
	case "minecraft:skeleton_skull", "minecraft:wither_skeleton_skull",
		"minecraft:zombie_head", "minecraft:player_head",
		"minecraft:creeper_head", "minecraft:dragon_head", "minecraft:piglin_head":
		return true
	default:
		return false
	}
}

func isDispenserEquippableOrSkullOrPumpkin(itemID string) bool {
	norm := canonicalResourceName(itemID)
	if norm == "minecraft:carved_pumpkin" || norm == "minecraft:elytra" || norm == "minecraft:shield" || norm == "minecraft:turtle_helmet" {
		return true
	}
	if isSkullOrHeadItem(norm) {
		return true
	}
	return strings.HasSuffix(norm, "_helmet") ||
		strings.HasSuffix(norm, "_chestplate") ||
		strings.HasSuffix(norm, "_leggings") ||
		strings.HasSuffix(norm, "_boots")
}

// DispenserEquipmentSlotForItem returns the EquipmentSlot (EquipmentSlotHead..EquipmentSlotOffHand)
// and player inventory slot index (5..8 or 45) for an equippable item.
func DispenserEquipmentSlotForItem(itemID string) (equipSlot int, playerInvSlot int, ok bool) {
	norm := canonicalResourceName(itemID)
	switch {
	case norm == "minecraft:carved_pumpkin" || norm == "minecraft:turtle_helmet" || isSkullOrHeadItem(norm) || strings.HasSuffix(norm, "_helmet"):
		return EquipmentSlotHead, 5, true
	case norm == "minecraft:elytra" || strings.HasSuffix(norm, "_chestplate"):
		return EquipmentSlotChest, 6, true
	case strings.HasSuffix(norm, "_leggings"):
		return EquipmentSlotLegs, 7, true
	case strings.HasSuffix(norm, "_boots"):
		return EquipmentSlotFeet, 8, true
	case norm == "minecraft:shield":
		return EquipmentSlotOffHand, 45, true
	default:
		return 0, 0, false
	}
}

func (s *Server) dispenseEquipOntoEntity(dim string, fx, fy, fz int, itemID string, meta ItemMeta) bool {
	equipSlot, playerInvSlot, ok := DispenserEquipmentSlotForItem(itemID)
	if !ok {
		return false
	}
	single := world.NewNamedItemStack(itemID, 1)

	// 1. Try equipping onto a Player in [fx, fx+1) x [fy, fy+1) x [fz, fz+1).
	for _, sess := range s.playersInBlockBox(dim, fx, fy, fz) {
		if sess.InventorySlot(playerInvSlot).IsEmpty() {
			sess.SetInventorySlot(playerInvSlot, single)
			SetSlotItemMeta(sess, playerInvSlot, meta.Clone())
			s.syncPlayerInventorySlot(sess, playerInvSlot)
			return true
		}
	}

	// 2. Try equipping onto an Armor Stand in [fx, fx+1) x [fy, fy+1) x [fz, fz+1).
	for _, ent := range s.armorStandsInBlockBox(dim, fx, fy, fz) {
		st, exists := s.ArmorStandState(ent.ID)
		if !exists || st.IsMarker() || IsArmorStandSlotDisabled(st.DisabledSlots, equipSlot, false, false) {
			continue
		}
		if st.Equipment[equipSlot].IsEmpty() {
			if s.SetArmorStandEquipment(ent.ID, equipSlot, single) {
				return true
			}
		}
	}

	// 3. Try equipping onto a humanoid mob in [fx, fx+1) x [fy, fy+1) x [fz, fz+1).
	for _, ent := range s.mobsInBlockBox(dim, fx, fy, fz) {
		if !canMobEquipArmorFromDispenser(ent.TypeName) {
			continue
		}
		cur := s.MobEquipment(ent.ID, equipSlot)
		if cur.IsEmpty() {
			s.SetMobEquipment(ent.ID, equipSlot, single)
			return true
		}
	}
	return false
}

func copperGolemBaseChestAndStage(state uint16) (chestName string, stage world.CopperOxidationStage, ok bool) {
	switch world.BlockName(state) {
	case "minecraft:copper_block":
		return "minecraft:copper_chest", world.CopperStageUnaffected, true
	case "minecraft:exposed_copper":
		return "minecraft:exposed_copper_chest", world.CopperStageExposed, true
	case "minecraft:weathered_copper":
		return "minecraft:weathered_copper_chest", world.CopperStageWeathered, true
	case "minecraft:oxidized_copper":
		return "minecraft:oxidized_copper_chest", world.CopperStageOxidized, true
	case "minecraft:waxed_copper_block":
		return "minecraft:waxed_copper_chest", world.CopperStageUnaffected, true
	case "minecraft:waxed_exposed_copper":
		return "minecraft:waxed_exposed_copper_chest", world.CopperStageExposed, true
	case "minecraft:waxed_weathered_copper":
		return "minecraft:waxed_weathered_copper_chest", world.CopperStageWeathered, true
	case "minecraft:waxed_oxidized_copper":
		return "minecraft:waxed_oxidized_copper_chest", world.CopperStageOxidized, true
	default:
		return "", world.CopperStageUnaffected, false
	}
}

func (s *Server) tryDispenseCarvedPumpkinGolem(dim string, cache *world.Cache, fx, fy, fz int) bool {
	if cache == nil || fy < world.MinY || fy >= world.MinY+world.WorldHeight || !isDispenserAirBlock(cache.GetBlock(fx, fy, fz)) {
		return false
	}
	pumpkinSt, ok := world.BlockStateByName("minecraft:carved_pumpkin", map[string]string{"facing": "north"})
	if !ok || pumpkinSt == world.StateAir {
		pumpkinSt, _ = world.BlockStateByName("minecraft:carved_pumpkin", nil)
	}
	if pumpkinSt == world.StateAir {
		return false
	}
	prev := cache.GetBlock(fx, fy, fz)
	cache.SetBlock(fx, fy, fz, pumpkinSt)

	if _, ok := FindSnowGolemPatternAt(cache, fx, fy, fz); ok {
		if _, summoned := s.TrySummonSnowGolemAt(dim, fx, fy, fz, nil); summoned {
			return true
		}
	}
	if _, ok := FindIronGolemPatternAt(cache, fx, fy, fz); ok {
		if _, summoned := s.TrySummonIronGolemAt(dim, fx, fy, fz, nil); summoned {
			return true
		}
	}
	copperDirs := [6][3]int{{0, -1, 0}, {0, 1, 0}, {0, 0, -1}, {0, 0, 1}, {-1, 0, 0}, {1, 0, 0}}
	for _, off := range copperDirs {
		cx, cy, cz := fx+off[0], fy+off[1], fz+off[2]
		if cy < world.MinY || cy >= world.MinY+world.WorldHeight {
			continue
		}
		chestName, stage, isCopper := copperGolemBaseChestAndStage(cache.GetBlock(cx, cy, cz))
		if !isCopper {
			continue
		}
		chestSt, hasChest := world.BlockStateByName(chestName, map[string]string{
			"facing":      "north",
			"type":        "single",
			"waterlogged": "false",
		})
		if !hasChest {
			chestSt, _ = world.BlockStateByName(chestName, nil)
		}
		s.setDispenserWorldBlock(dim, cache, fx, fy, fz, world.StateAir)
		if chestSt != world.StateAir {
			s.setDispenserWorldBlock(dim, cache, cx, cy, cz, chestSt)
		}
		if golemID, err := s.SpawnCopperGolem(dim, float64(fx)+0.5, float64(fy)+0.05, float64(fz)+0.5, "north"); err == nil && golemID > 0 {
			s.SetCopperGolemState(golemID, stage, false, "standing")
			return true
		}
		return true
	}

	cache.SetBlock(fx, fy, fz, prev)
	return false
}

func (s *Server) tryDispenseWitherSkullSummon(dim string, cache *world.Cache, fx, fy, fz int, facing string) bool {
	if cache == nil || fy < world.MinY || fy >= world.MinY+world.WorldHeight || !isDispenserAirBlock(cache.GetBlock(fx, fy, fz)) {
		return false
	}
	if s.Difficulty() == DifficultyPeaceful {
		return false
	}
	var skullSt uint16
	if facing == "up" {
		skullSt, _ = world.BlockStateByName("minecraft:wither_skeleton_skull", map[string]string{"rotation": "0"})
	} else if facing != "down" {
		skullSt, _ = world.BlockStateByName("minecraft:wither_skeleton_wall_skull", map[string]string{"facing": facing})
	}
	if skullSt == world.StateAir {
		skullSt, _ = world.BlockStateByName("minecraft:wither_skeleton_skull", map[string]string{"rotation": "0"})
	}
	if skullSt == world.StateAir {
		return false
	}
	prev := cache.GetBlock(fx, fy, fz)
	cache.SetBlock(fx, fy, fz, skullSt)
	if _, ok := FindWitherPatternAt(cache, fx, fy, fz); ok {
		if _, summoned := s.TrySummonWitherAt(dim, fx, fy, fz, nil); summoned {
			return true
		}
	}
	cache.SetBlock(fx, fy, fz, prev)
	return false
}

func (s *Server) dispenseEquipOrPlaceHeadPumpkin(
	dim string,
	cache *world.Cache,
	x, y, z, fx, fy, fz int,
	facing string,
	itemID string,
	meta ItemMeta,
	rng *rand.Rand,
) (handled bool, isOptionalFail bool) {
	if itemID == "minecraft:carved_pumpkin" {
		if s.tryDispenseCarvedPumpkinGolem(dim, cache, fx, fy, fz) {
			return true, false
		}
		if s.dispenseEquipOntoEntity(dim, fx, fy, fz, itemID, meta) {
			return true, false
		}
		return false, true
	}
	if itemID == "minecraft:wither_skeleton_skull" {
		if s.tryDispenseWitherSkullSummon(dim, cache, fx, fy, fz, facing) {
			return true, false
		}
		if s.dispenseEquipOntoEntity(dim, fx, fy, fz, itemID, meta) {
			return true, false
		}
		return false, true
	}
	if s.dispenseEquipOntoEntity(dim, fx, fy, fz, itemID, meta) {
		return true, false
	}
	return false, false
}

func canMobEquipArmorFromDispenser(typeName string) bool {
	switch canonicalResourceName(typeName) {
	case "minecraft:zombie", "minecraft:husk", "minecraft:drowned", "minecraft:zombified_piglin",
		"minecraft:skeleton", "minecraft:stray", "minecraft:bogged", "minecraft:wither_skeleton",
		"minecraft:parched", "minecraft:piglin", "minecraft:piglin_brute", "minecraft:pillager",
		"minecraft:vindicator", "minecraft:evoker", "minecraft:villager":
		return true
	default:
		return false
	}
}

// MobEquipment returns the item equipped in `equipSlot` (0..5) on mob `entityID`.
func (s *Server) MobEquipment(entityID int32, equipSlot int) world.ItemStack {
	if s == nil || equipSlot < 0 || equipSlot >= EquipmentSlotCount {
		return world.ItemStack{}
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	defer ds.mu.Unlock()
	eq := ds.mobEquipment[entityID]
	return eq[equipSlot]
}

// SetMobEquipment sets the item equipped in `equipSlot` (0..5) on mob `entityID`
// and broadcasts ClientboundSetEquipmentPacket to nearby players.
func (s *Server) SetMobEquipment(entityID int32, equipSlot int, stack world.ItemStack) bool {
	if s == nil || equipSlot < 0 || equipSlot >= EquipmentSlotCount {
		return false
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	eq := ds.mobEquipment[entityID]
	eq[equipSlot] = stack
	ds.mobEquipment[entityID] = eq
	ds.mu.Unlock()

	if s.entities != nil {
		if ent := s.entities.Get(entityID); ent != nil {
			cp := ent.ChunkPos()
			s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, protocol.PlaySetEquipment,
				EncodeArmorStandEquipmentPacket(entityID, eq))
		}
	}
	return true
}

// --- Saddles, Horse Armor, Wolf Armor, Nautilus Armor, Harnesses, Llama Carpets, and Equine Chests ---

// AttachEquineChest attaches a chest onto a tamed adult donkey, mule, llama, or trader_llama.
func (s *Server) AttachEquineChest(entityID int32) bool {
	return s.EquipEquineChest(entityID)
}

func isDispenserAnimalEquipment(itemID string) bool {
	norm := canonicalResourceName(itemID)
	if norm == "minecraft:saddle" || norm == "minecraft:wolf_armor" || norm == "minecraft:chest" ||
		IsHorseArmorItem(norm) || strings.HasSuffix(norm, "_nautilus_armor") || IsHarnessItem2612(norm) {
		return true
	}
	_, isWoolCarpet := CarpetColorByItemName(norm)
	return isWoolCarpet
}

func (s *Server) dispenseAnimalEquipment(dim string, fx, fy, fz int, itemID string, meta ItemMeta) bool {
	norm := canonicalResourceName(itemID)
	mobs := s.mobsInBlockBox(dim, fx, fy, fz)
	for _, ent := range mobs {
		mobType := canonicalResourceName(ent.TypeName)
		switch {
		case norm == "minecraft:saddle":
			if mobType == MobTypeHorse || mobType == MobTypeDonkey || mobType == MobTypeMule || mobType == MobTypeSkeletonHorse || mobType == MobTypeZombieHorse {
				if s.IsMobTamed(ent.ID) && !s.IsMobBaby(ent.ID) && !s.IsEquineSaddled(ent.ID) {
					if s.EquipEquineSaddle(ent.ID, true) {
						return true
					}
				}
			} else if mobType == "minecraft:camel" {
				st := s.ensureTamedMobState(ent.ID, mobType)
				mgr := s.tamedManager()
				mgr.mu.Lock()
				canSaddle := st.Tamed && !st.Saddled && !s.IsMobBaby(ent.ID)
				if canSaddle {
					st.Saddled = true
				}
				snap := *st
				mgr.mu.Unlock()
				if canSaddle {
					s.broadcastTamedMobMetadata(ent, snap)
					return true
				}
			} else if IsNautilusMobType(mobType) {
				bt := s.batNautilusTracker()
				bt.mu.Lock()
				nst := bt.nautiluses[ent.ID]
				canSaddle := nst != nil && nst.Tamed && !nst.Baby && !s.IsMobBaby(ent.ID) && !nst.Saddled
				if canSaddle {
					nst.Saddled = true
				}
				bt.mu.Unlock()
				if canSaddle {
					return true
				}
			} else if (mobType == MobTypePig || mobType == "minecraft:strider") && !s.IsMobBaby(ent.ID) {
				st := s.ensureTamedMobState(ent.ID, mobType)
				mgr := s.tamedManager()
				mgr.mu.Lock()
				canSaddle := !st.Saddled
				if canSaddle {
					st.Saddled = true
				}
				mgr.mu.Unlock()
				if canSaddle {
					return true
				}
			}

		case IsHorseArmorItem(norm):
			if (mobType == MobTypeHorse || mobType == MobTypeZombieHorse) && s.IsMobTamed(ent.ID) && !s.IsMobBaby(ent.ID) && s.HorseArmor(ent.ID) == "" {
				stack := world.NewNamedItemStack(norm, 1)
				if s.EquipHorseArmor(ent.ID, stack) {
					s.SetHorseArmor(ent.ID, norm)
					return true
				}
			}

		case norm == "minecraft:wolf_armor":
			if mobType == MobTypeWolf && s.IsMobTamed(ent.ID) && !s.IsMobBaby(ent.ID) && s.WolfArmor(ent.ID).IsEmpty() {
				stack := world.NewNamedItemStack("minecraft:wolf_armor", 1)
				if s.EquipWolfArmor(ent.ID, stack, meta) {
					return true
				}
				s.SetWolfArmor(ent.ID, stack)
				return true
			}

		case strings.HasSuffix(norm, "_nautilus_armor"):
			if _, _, valid := IsNautilusArmorItem2612(norm); valid && IsNautilusMobType(mobType) {
				bt := s.batNautilusTracker()
				bt.mu.Lock()
				nst := bt.nautiluses[ent.ID]
				canEquip := nst != nil && nst.Tamed && !nst.Baby && !s.IsMobBaby(ent.ID) && nst.BodyArmor.IsEmpty()
				if canEquip {
					nst.BodyArmor = world.NewNamedItemStack(norm, 1)
				}
				bt.mu.Unlock()
				if canEquip {
					return true
				}
			}

		case IsHarnessItem2612(norm):
			if mobType == MobTypeHappyGhast && !s.IsMobBaby(ent.ID) {
				mgr := s.happyGhastParchedMgr()
				mgr.mu.Lock()
				hst := mgr.happyGhasts[ent.ID]
				if hst == nil {
					hst = &HappyGhastBehaviorState{EntityID: ent.ID, Baby: false}
					mgr.happyGhasts[ent.ID] = hst
				}
				canEquip := !hst.Baby && hst.HarnessItem == ""
				if canEquip {
					hst.HarnessItem = norm
				}
				mgr.mu.Unlock()
				if canEquip {
					return true
				}
			}

		case strings.HasSuffix(norm, "_carpet"):
			if (mobType == MobTypeLlama || mobType == MobTypeTraderLlama) && s.IsMobTamed(ent.ID) && !s.IsMobBaby(ent.ID) && s.LlamaCarpet(ent.ID) == "" {
				if color, ok := CarpetColorByItemName(norm); ok {
					if s.EquipLlamaCarpet(ent.ID, color) {
						s.SetLlamaCarpet(ent.ID, norm)
						return true
					}
				}
			}

		case norm == "minecraft:chest":
			if IsChestedEquineMob(mobType) && s.IsMobTamed(ent.ID) && !s.IsMobBaby(ent.ID) && !s.IsAnimalChested(ent.ID) {
				if s.AttachEquineChest(ent.ID) {
					s.SetAnimalChested(ent.ID, true)
					return true
				}
			}
		}
	}
	return false
}

// HorseArmor returns the equipped horse armor item ID on entityID (or "" if none).
func (s *Server) HorseArmor(entityID int32) string {
	if s == nil {
		return ""
	}
	if item := s.HorseArmorItem(entityID); item != "" {
		return item
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	defer ds.mu.Unlock()
	return ds.horseArmor[entityID]
}

// SetHorseArmor sets the equipped horse armor item ID on entityID.
func (s *Server) SetHorseArmor(entityID int32, armorItemID string) {
	if s == nil {
		return
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	if armorItemID == "" {
		delete(ds.horseArmor, entityID)
	} else {
		ds.horseArmor[entityID] = canonicalResourceName(armorItemID)
	}
	ds.mu.Unlock()
}

// WolfArmor returns the equipped wolf armor stack on entityID.
func (s *Server) WolfArmor(entityID int32) world.ItemStack {
	if s == nil {
		return world.ItemStack{}
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	stack := ds.wolfArmor[entityID]
	ds.mu.Unlock()
	return stack
}

// SetWolfArmor sets the equipped wolf armor stack on entityID and synchronizes
// the wolf detail state.
func (s *Server) SetWolfArmor(entityID int32, stack world.ItemStack) {
	if s == nil {
		return
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	if stack.IsEmpty() {
		delete(ds.wolfArmor, entityID)
	} else {
		ds.wolfArmor[entityID] = stack
	}
	ds.mu.Unlock()

	if entityID > 0 {
		ws := s.ensureWolfDetailState(entityID)
		if ws != nil {
			pm := s.petDetails()
			pm.mu.Lock()
			if stack.IsEmpty() {
				ws.HasArmor = false
				ws.ArmorStack = world.ItemStack{}
				ws.ArmorMeta = ItemMeta{}
				ws.DyedRGB = DefaultWolfArmorRGB
			} else {
				ws.HasArmor = true
				ws.ArmorStack = stack
			}
			pm.mu.Unlock()
		}
	}
}

// LlamaCarpet returns the carpet item ID equipped on llama entityID.
func (s *Server) LlamaCarpet(entityID int32) string {
	if s == nil {
		return ""
	}
	if item := s.LlamaCarpetItem(entityID); item != "" {
		return item
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	defer ds.mu.Unlock()
	return ds.llamaCarpet[entityID]
}

// SetLlamaCarpet sets the carpet item ID equipped on llama entityID.
func (s *Server) SetLlamaCarpet(entityID int32, carpetItemID string) {
	if s == nil {
		return
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	if carpetItemID == "" {
		delete(ds.llamaCarpet, entityID)
	} else {
		ds.llamaCarpet[entityID] = carpetItemID
	}
	ds.mu.Unlock()
}

// IsAnimalChested reports whether a donkey, mule, or llama has a chest equipped.
func (s *Server) IsAnimalChested(entityID int32) bool {
	if s == nil {
		return false
	}
	if s.HasEquineChest(entityID) {
		return true
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	defer ds.mu.Unlock()
	return ds.chestedAnimal[entityID]
}

// SetAnimalChested sets whether a donkey, mule, or llama has a chest equipped.
func (s *Server) SetAnimalChested(entityID int32, chested bool) {
	if s == nil {
		return
	}
	ds := s.dispenserState()
	ds.mu.Lock()
	ds.chestedAnimal[entityID] = chested
	ds.mu.Unlock()
}

// IsEntitySaddled reports whether entityID (horse, donkey, mule, camel, pig, or strider) has a saddle.
func (s *Server) IsEntitySaddled(entityID int32) bool {
	if s.IsEquineSaddled(entityID) {
		return true
	}
	if st, ok := s.GetTamedMobState(entityID); ok {
		return st.Saddled
	}
	return false
}

// --- Minecarts & Boats ---

func isMinecartItem(itemID string) bool {
	switch canonicalResourceName(itemID) {
	case "minecraft:minecart", "minecraft:chest_minecart", "minecraft:furnace_minecart",
		"minecraft:tnt_minecart", "minecraft:hopper_minecart", "minecraft:command_block_minecart":
		return true
	default:
		return false
	}
}

func isRailBlock(state uint16) bool {
	switch world.BlockName(state) {
	case "minecraft:rail", "minecraft:powered_rail", "minecraft:detector_rail", "minecraft:activator_rail":
		return true
	default:
		return false
	}
}

func isAscendingRail(state uint16) bool {
	if !isRailBlock(state) {
		return false
	}
	return strings.HasPrefix(world.BlockProperties(state)["shape"], "ascending_")
}

func hasDispenserWaterFluid(state uint16) bool {
	if state == world.StateAir {
		return false
	}
	switch world.BlockName(state) {
	case "minecraft:water", "minecraft:bubble_column",
		"minecraft:kelp", "minecraft:kelp_plant",
		"minecraft:seagrass", "minecraft:tall_seagrass":
		return true
	}
	return world.BlockProperties(state)["waterlogged"] == "true"
}

func (s *Server) dispenseMinecart(dim string, cache *world.Cache, x, y, z, fx, fy, fz int, facing, itemID string) bool {
	if cache == nil || fy < world.MinY || fy >= world.MinY+world.WorldHeight {
		return false
	}
	frontState := cache.GetBlock(fx, fy, fz)
	var yOffset float64
	if isRailBlock(frontState) {
		if isAscendingRail(frontState) {
			yOffset = 0.6
		} else {
			yOffset = 0.1
		}
	} else if isDispenserAirBlock(frontState) && fy-1 >= world.MinY && isRailBlock(cache.GetBlock(fx, fy-1, fz)) {
		belowState := cache.GetBlock(fx, fy-1, fz)
		if !strings.EqualFold(facing, "down") && isAscendingRail(belowState) {
			yOffset = -0.4
		} else {
			yOffset = -0.9
		}
	} else {
		return false
	}
	dx, _, dz := DispenserFacingVector(facing)
	spawnX := float64(x) + 0.5 + float64(dx)*1.125
	spawnY := float64(fy) + yOffset
	spawnZ := float64(z) + 0.5 + float64(dz)*1.125
	entID, _ := s.SpawnVehicle(dim, itemID, spawnX, spawnY, spawnZ, 0)
	if entID == 0 {
		entID = s.spawnDispenserProjectileEntity(dim, itemID, spawnX, spawnY, spawnZ, 0, 0, 0)
	}
	return entID != 0
}

func isBoatOrRaftItem(itemID string) bool {
	norm := canonicalResourceName(itemID)
	return strings.HasSuffix(norm, "_boat") || strings.HasSuffix(norm, "_raft")
}

func (s *Server) dispenseBoat(dim string, cache *world.Cache, x, y, z, fx, fy, fz int, facing, itemID string) bool {
	if cache == nil || fy < world.MinY || fy >= world.MinY+world.WorldHeight {
		return false
	}
	frontState := cache.GetBlock(fx, fy, fz)
	var yOffset float64
	switch {
	case hasDispenserWaterFluid(frontState):
		yOffset = 1.0
	case isDispenserAirBlock(frontState) && fy-1 >= world.MinY && hasDispenserWaterFluid(cache.GetBlock(fx, fy-1, fz)):
		yOffset = 0.0
	default:
		// Vanilla 26.1.2 BoatDispenseItemBehavior: on dry land, falls back to DefaultDispenseItemBehavior!
		return false
	}
	dx, dy, dz := DispenserFacingVector(facing)
	spawnX := float64(x) + 0.5 + float64(dx)*1.25
	spawnY := float64(y) + 0.5 + float64(dy)*1.125 + yOffset
	spawnZ := float64(z) + 0.5 + float64(dz)*1.25
	entID, _ := s.SpawnVehicle(dim, itemID, spawnX, spawnY, spawnZ, 0)
	if entID == 0 {
		entID = s.spawnDispenserProjectileEntity(dim, itemID, spawnX, spawnY, spawnZ, 0, 0, 0)
	}
	return entID != 0
}

func isDispenserSpawnEgg(itemID string) bool {
	return strings.HasSuffix(canonicalResourceName(itemID), "_spawn_egg")
}

// MobTypeForSpawnEgg resolves a `minecraft:*_spawn_egg` item ID to its spawned
// entity resource location (e.g. `"minecraft:pig_spawn_egg"` -> `"minecraft:pig"`).
func MobTypeForSpawnEgg(itemID string) (string, bool) {
	norm := canonicalResourceName(itemID)
	if !strings.HasSuffix(norm, "_spawn_egg") {
		return "", false
	}
	mobName := strings.TrimSuffix(norm, "_spawn_egg")
	if mobName == "" || mobName == "minecraft:" {
		return "", false
	}
	return mobName, true
}

func (s *Server) dispenseSpawnEgg(dim string, fx, fy, fz int, facing, itemID string) int32 {
	if s == nil || s.entities == nil || fy < world.MinY || fy >= world.MinY+world.WorldHeight {
		return 0
	}
	mobType, ok := MobTypeForSpawnEgg(itemID)
	if !ok {
		return 0
	}
	normDim := normalizeDispenserDim(dim)
	spawnX := float64(fx) + 0.5
	spawnY := float64(fy)
	if facing == "down" {
		spawnY -= 0.5
	}
	spawnZ := float64(fz) + 0.5
	if id, err := s.SpawnMobInDimension(normDim, spawnX, spawnY, spawnZ, mobType); err == nil && id > 0 {
		s.EmitGameEvent(normDim, GameEventEntityPlace, spawnX, spawnY, spawnZ, VibrationSource{EntityID: id})
		return id
	}
	typeID := ResolveEntityTypeID(mobType)
	if typeID < 0 {
		typeID = EntityTypePigID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  mobType,
		Dimension: normDim,
		X:         spawnX,
		Y:         spawnY,
		Z:         spawnZ,
		OnGround:  true,
	})
	s.SetMobHealth(id, 20.0)
	if spawned := s.entities.Get(id); spawned != nil {
		cp := spawned.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, spawned))
	}
	s.EmitGameEvent(normDim, GameEventEntityPlace, spawnX, spawnY, spawnZ, VibrationSource{EntityID: id})
	return id
}

func (s *Server) dispenseArmorStand(dim string, cache *world.Cache, fx, fy, fz int, facing string) int32 {
	if s == nil || s.entities == nil || cache == nil || fy < world.MinY || fy+1 >= world.MinY+world.WorldHeight {
		return 0
	}
	if !isDispenserFluidReplaceable(cache.GetBlock(fx, fy, fz)) || !isDispenserFluidReplaceable(cache.GetBlock(fx, fy+1, fz)) {
		return 0
	}
	if len(s.mobsInBlockBox(dim, fx, fy, fz)) > 0 || len(s.mobsInBlockBox(dim, fx, fy+1, fz)) > 0 ||
		len(s.armorStandsInBlockBox(dim, fx, fy, fz)) > 0 || len(s.armorStandsInBlockBox(dim, fx, fy+1, fz)) > 0 {
		return 0
	}
	normDim := normalizeDispenserDim(dim)
	var yaw float32
	switch facing {
	case "north":
		yaw = 0 // faces south (180 degrees opposite north)
	case "south":
		yaw = 180 // faces north
	case "west":
		yaw = -90 // faces east
	case "east":
		yaw = 90 // faces west
	}
	typeID := ResolveEntityTypeID(EntityTypeArmorStand)
	if typeID < 0 {
		typeID = EntityTypeArmorStandID
	}
	spawnX := float64(fx) + 0.5
	spawnY := float64(fy)
	spawnZ := float64(fz) + 0.5
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  EntityTypeArmorStand,
		Dimension: normDim,
		X:         spawnX,
		Y:         spawnY,
		Z:         spawnZ,
		Yaw:       yaw,
		HeadYaw:   yaw,
		OnGround:  true,
	})
	s.SetMobHealth(id, 20.0)
	if spawned := s.entities.Get(id); spawned != nil {
		cp := spawned.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, spawned))
	}
	s.EmitGameEvent(normDim, GameEventEntityPlace, spawnX, spawnY, spawnZ, VibrationSource{EntityID: id})
	return id
}

// --- Shears, Glass Bottles, and Honeycomb ---

func (s *Server) dispenseShears(dim string, cache *world.Cache, fx, fy, fz int, facing string, rng *rand.Rand) bool {
	if cache == nil || fy < world.MinY || fy >= world.MinY+world.WorldHeight {
		return false
	}
	targetState := cache.GetBlock(fx, fy, fz)
	targetName := world.BlockName(targetState)
	props := world.BlockProperties(targetState)

	// 1. Beehive / Bee Nest at honey_level == 5 -> drop 3 honeycombs and reset honey_level to 0.
	if (targetName == "minecraft:beehive" || targetName == "minecraft:bee_nest") && props["honey_level"] == "5" {
		if nextSt, ok := world.WithBlockProperty(targetState, "honey_level", "0"); ok {
			s.setDispenserWorldBlock(dim, cache, fx, fy, fz, nextSt)
			hc := world.NewNamedItemStack("minecraft:honeycomb", 3)
			s.SpawnItemEntityInDimension(dim, float64(fx)+0.5, float64(fy)+0.5, float64(fz)+0.5, hc)
			s.BroadcastDimensionChunk(dim, int32(fx>>4), int32(fz>>4), PlaySoundPacketID,
				EncodeSoundPacket("minecraft:block.beehive.shear", SoundSourceBlocks, float64(fx)+0.5, float64(fy)+0.5, float64(fz)+0.5, 1.0, 1.0, 0))
			s.EmitGameEvent(dim, GameEventShear, float64(fx)+0.5, float64(fy)+0.5, float64(fz)+0.5, VibrationSource{})
			return true
		}
	}

	// 2. Shearable entities in [fx, fx+1) x [fy, fy+1) x [fz, fz+1) (Sheep, Snow Golem, Mooshroom, Bogged, Copper Golem, Wolf/Nautilus/HappyGhast equipment).
	// Note: Vanilla 26.1.2 ShearsDispenseItemBehavior does NOT carve `minecraft:pumpkin` blocks!
	for _, ent := range s.mobsInBlockBox(dim, fx, fy, fz) {
		mobType := canonicalResourceName(ent.TypeName)
		switch {
		case mobType == MobTypeSheep:
			if _, sheared := s.ShearSheepColored(nil, ent.ID, rng); sheared {
				return true
			}
		case mobType == MobTypeSnowGolem:
			tr := s.entityTracker()
			tr.mu.Lock()
			mem := tr.mobStateFor(ent.ID, tr.aiTickID)
			alreadySheared := mem.sheared
			if !alreadySheared {
				mem.sheared = true
			}
			tr.mu.Unlock()
			if !alreadySheared {
				s.SpawnItemEntityInDimension(dim, ent.X, ent.Y+0.5, ent.Z, world.NewNamedItemStack("minecraft:carved_pumpkin", 1))
				s.EmitGameEvent(dim, GameEventShear, ent.X, ent.Y, ent.Z, VibrationSource{EntityID: ent.ID})
				return true
			}
		case mobType == MobTypeBogged:
			if _, sheared := s.ShearBogged(nil, ent.ID, rng); sheared {
				return true
			}
		case mobType == MobTypeMooshroom:
			if s.dispenseShearMooshroom(dim, ent) {
				return true
			}
		case mobType == MobTypeCopperGolem:
			if s.dispenseShearCopperGolem(dim, ent) {
				return true
			}
		case mobType == MobTypeWolf:
			if _, _, sheared := s.RemoveWolfArmorWithShears(nil, ent.ID); sheared {
				s.EmitGameEvent(dim, GameEventShear, ent.X, ent.Y, ent.Z, VibrationSource{EntityID: ent.ID})
				return true
			}
		case IsNautilusMobType(mobType):
			bt := s.batNautilusTracker()
			bt.mu.Lock()
			nst := bt.nautiluses[ent.ID]
			var dropped world.ItemStack
			if nst != nil && !nst.HasRider {
				if !nst.BodyArmor.IsEmpty() {
					dropped = nst.BodyArmor
					nst.BodyArmor = world.ItemStack{}
				} else if nst.Saddled {
					dropped = world.NewNamedItemStack("minecraft:saddle", 1)
					nst.Saddled = false
				}
			}
			bt.mu.Unlock()
			if !dropped.IsEmpty() {
				s.SpawnItemEntityInDimension(dim, ent.X, ent.Y+0.5, ent.Z, dropped)
				s.EmitGameEvent(dim, GameEventShear, ent.X, ent.Y, ent.Z, VibrationSource{EntityID: ent.ID})
				return true
			}
		case mobType == MobTypeHappyGhast:
			mgr := s.happyGhastParchedMgr()
			mgr.mu.Lock()
			hst := mgr.happyGhasts[ent.ID]
			var removedHarness string
			if hst != nil && hst.HarnessItem != "" && len(hst.Passengers) == 0 {
				removedHarness = hst.HarnessItem
				hst.HarnessItem = ""
			}
			mgr.mu.Unlock()
			if removedHarness != "" {
				s.SpawnItemEntityInDimension(dim, ent.X, ent.Y+1.0, ent.Z, world.NewNamedItemStack(removedHarness, 1))
				s.EmitGameEvent(dim, GameEventShear, ent.X, ent.Y, ent.Z, VibrationSource{EntityID: ent.ID})
				return true
			}
		}
	}

	return false
}

func (s *Server) dispenseBrush(dim string, fx, fy, fz int, rng *rand.Rand) bool {
	if fy < world.MinY || fy >= world.MinY+world.WorldHeight {
		return false
	}
	for _, ent := range s.mobsInBlockBox(dim, fx, fy, fz) {
		if canonicalResourceName(ent.TypeName) != MobTypeArmadillo {
			continue
		}
		dummySess := &PlayerSession{
			gameMode: GameModeCreative,
			health:   20,
		}
		dummySess.SetInventorySlot(world.HotbarContainerOffset, world.NewNamedItemStack(BrushItemID, 1))
		if _, brushed := s.BrushArmadillo(dummySess, ent.ID, rng); brushed {
			return true
		}
	}
	return false
}

// IsSheepSheared reports whether the sheep entity with entityID is currently sheared.
func (s *Server) IsSheepSheared(entityID int32) bool {
	if s == nil {
		return false
	}
	tr := s.entityTracker()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	mem := tr.mobStates[entityID]
	return mem != nil && mem.sheared
}

func (s *Server) dispenseShearMooshroom(dim string, ent *world.Entity) bool {
	if s == nil || ent == nil || s.IsMobBaby(ent.ID) {
		return false
	}
	normDim := normalizeDispenserDim(dim)
	curHP := s.MobHealth(ent.ID)
	if curHP <= 0 {
		curHP = 10.0
	}
	if s.entities != nil {
		s.entities.Remove(ent.ID)
	}
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayRemoveEntities, encodeRemoveEntitiesPacket(nil, []int32{ent.ID}))

	// Spawn 5 red_mushroom items and convert to a `minecraft:cow` at the same position.
	s.SpawnItemEntityInDimension(normDim, ent.X, ent.Y+0.5, ent.Z, world.NewNamedItemStack("minecraft:red_mushroom", 5))
	cowID, err := s.SpawnMobInDimension(normDim, ent.X, ent.Y, ent.Z, MobTypeCow)
	if err != nil || cowID <= 0 {
		cowTypeID := ResolveEntityTypeID(MobTypeCow)
		if cowTypeID < 0 {
			cowTypeID = 28
		}
		cowID = s.entities.Add(&world.Entity{
			TypeID:    cowTypeID,
			TypeName:  MobTypeCow,
			Dimension: normDim,
			X:         ent.X,
			Y:         ent.Y,
			Z:         ent.Z,
			Yaw:       ent.Yaw,
			Pitch:     ent.Pitch,
			HeadYaw:   ent.HeadYaw,
			OnGround:  ent.OnGround,
		})
	}
	s.SetMobHealth(cowID, curHP)
	s.EmitGameEvent(normDim, GameEventShear, ent.X, ent.Y, ent.Z, VibrationSource{EntityID: cowID})
	return true
}

func (s *Server) dispenseShearCopperGolem(dim string, ent *world.Entity) bool {
	if s == nil || ent == nil {
		return false
	}
	normDim := normalizeDispenserDim(dim)
	ex := s.ensureCopperGolemExtra(ent.ID)
	bt := s.batNautilusTracker()
	bt.mu.Lock()
	ant := ex.AntennaItem
	if !ant.IsEmpty() {
		ex.AntennaItem = world.ItemStack{}
	}
	bt.mu.Unlock()
	if ant.IsEmpty() {
		return false
	}
	s.SpawnItemEntityInDimension(normDim, ent.X, ent.Y+1.5, ent.Z, ant)
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundCopperGolemShear, SoundSourceBlocks, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	s.EmitGameEvent(normDim, GameEventShear, ent.X, ent.Y, ent.Z, VibrationSource{EntityID: ent.ID})
	return true
}

// --- Entity Bounding-Box Lookup Helpers ---

func (s *Server) playersInBlockBox(dim string, bx, by, bz int) []*PlayerSession {
	if s == nil {
		return nil
	}
	normDim := normalizeDispenserDim(dim)
	minX, maxX := float64(bx), float64(bx+1)
	minY, maxY := float64(by), float64(by+1)
	minZ, maxZ := float64(bz), float64(bz+1)

	s.playersMu.RLock()
	defer s.playersMu.RUnlock()
	var out []*PlayerSession
	for _, sess := range s.players {
		if sess == nil || sess.IsDead() {
			continue
		}
		snap := sess.Snapshot()
		if normalizeDispenserDim(snap.Dimension) != normDim {
			continue
		}
		// Player AABB is 0.6 wide x 1.8 tall centered at (X, Z) with feet at Y.
		if snap.X+0.3 >= minX && snap.X-0.3 <= maxX &&
			snap.Y+1.8 >= minY && snap.Y <= maxY &&
			snap.Z+0.3 >= minZ && snap.Z-0.3 <= maxZ {
			out = append(out, sess)
		}
	}
	return out
}

func (s *Server) armorStandsInBlockBox(dim string, bx, by, bz int) []*world.Entity {
	if s == nil || s.entities == nil {
		return nil
	}
	normDim := normalizeDispenserDim(dim)
	minX, maxX := float64(bx), float64(bx+1)
	minY, maxY := float64(by), float64(by+1)
	minZ, maxZ := float64(bz), float64(bz+1)

	all := s.entities.AppendAll(nil)
	var out []*world.Entity
	for i := range all {
		e := &all[i]
		if canonicalResourceName(e.TypeName) != EntityTypeArmorStand {
			continue
		}
		if normalizeDispenserDim(e.EffectiveDimension()) != normDim {
			continue
		}
		if e.X+0.25 >= minX && e.X-0.25 <= maxX &&
			e.Y+1.975 >= minY && e.Y <= maxY &&
			e.Z+0.25 >= minZ && e.Z-0.25 <= maxZ {
			cp := *e
			out = append(out, &cp)
		}
	}
	return out
}

func (s *Server) mobsInBlockBox(dim string, bx, by, bz int) []*world.Entity {
	if s == nil || s.entities == nil {
		return nil
	}
	normDim := normalizeDispenserDim(dim)
	minX, maxX := float64(bx), float64(bx+1)
	minY, maxY := float64(by), float64(by+1)
	minZ, maxZ := float64(bz), float64(bz+1)

	all := s.entities.AppendAll(nil)
	var out []*world.Entity
	for i := range all {
		e := &all[i]
		typeName := canonicalResourceName(e.TypeName)
		if e.IsItem() || typeName == EntityTypeArmorStand ||
			typeName == EntityTypeItemFrame ||
			typeName == EntityTypeGlowItemFrame ||
			typeName == EntityTypePainting ||
			typeName == MobTypeArrow ||
			typeName == EntityTypeSpectralArrow ||
			typeName == EntityTypeSmallFireball ||
			typeName == EntityTypeExperienceBottle ||
			typeName == "minecraft:snowball" ||
			typeName == "minecraft:egg" ||
			typeName == "minecraft:wind_charge" ||
			typeName == "minecraft:firework_rocket" ||
			typeName == "minecraft:splash_potion" ||
			typeName == "minecraft:lingering_potion" {
			continue
		}
		if normalizeDispenserDim(e.EffectiveDimension()) != normDim {
			continue
		}
		if e.X+0.4 >= minX && e.X-0.4 <= maxX &&
			e.Y+1.8 >= minY && e.Y <= maxY &&
			e.Z+0.4 >= minZ && e.Z-0.4 <= maxZ {
			cp := *e
			out = append(out, &cp)
		}
	}
	return out
}

func maxFloat32(a, b float32) float32 {
	if a > b {
		return a
	}
	return b
}
