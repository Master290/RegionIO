package server

import (
	"fmt"
	"math/rand"
	"strconv"
	"strings"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// BeehiveHoneyLevelAt returns the `honey_level` (0..5) of a beehive or bee_nest at (x, y, z) in dimension.
func (s *Server) BeehiveHoneyLevelAt(dimension string, x, y, z int) int {
	if s == nil {
		return 0
	}
	cache := s.DimensionChunks(world.NormalizeDimension(dimension))
	if cache == nil {
		return 0
	}
	return BeehiveHoneyLevelState(cache.GetBlock(x, y, z))
}

// BeehiveHoneyLevelState parses the `honey_level` property (0..5) from a beehive or bee_nest block state ID.
func BeehiveHoneyLevelState(state uint16) int {
	if !IsBeehiveOrNestBlockState(state) {
		return 0
	}
	props := world.BlockProperties(state)
	lvl, err := strconv.Atoi(props["honey_level"])
	if err != nil {
		return 0
	}
	if lvl < 0 {
		return 0
	}
	if lvl > BeeMaxHoneyLevel {
		return BeeMaxHoneyLevel
	}
	return lvl
}

// SetBeehiveHoneyLevel updates the `honey_level` property (0..5) of a beehive or bee_nest at (x, y, z)
// and notifies adjacent comparators (comparator output = honey_level).
func (s *Server) SetBeehiveHoneyLevel(dimension string, x, y, z, honeyLevel int) bool {
	if s == nil {
		return false
	}
	normDim := world.NormalizeDimension(dimension)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return false
	}
	curState := cache.GetBlock(x, y, z)
	if !IsBeehiveOrNestBlockState(curState) {
		return false
	}
	if honeyLevel < 0 {
		honeyLevel = 0
	}
	if honeyLevel > BeeMaxHoneyLevel {
		honeyLevel = BeeMaxHoneyLevel
	}
	nextState, ok := world.WithBlockProperty(curState, "honey_level", strconv.Itoa(honeyLevel))
	if !ok {
		return false
	}
	s.setDispenserWorldBlock(normDim, cache, x, y, z, nextState)
	s.updateHopperComparatorsAndBroadcast(normDim, x, y, z)
	return true
}

// ComparatorOutputForBeehive returns the redstone comparator signal (0..5) for a beehive or bee_nest.
func (s *Server) ComparatorOutputForBeehive(dimension string, x, y, z int) (int, bool) {
	if s == nil {
		return 0, false
	}
	cache := s.DimensionChunks(world.NormalizeDimension(dimension))
	if cache == nil {
		return 0, false
	}
	st := cache.GetBlock(x, y, z)
	if !IsBeehiveOrNestBlockState(st) {
		return 0, false
	}
	return BeehiveHoneyLevelState(st), true
}

// IsBeehiveSmokedByCampfire implements vanilla `CampfireBlock.isSmokeyPos(Level, BlockPos)` in 26.1.2:
// scans `dy = 1..5` below `(x, y, z)`; returns true if `isLitCampfire(pos.below(dy))`;
// if `pos.below(dy)` has a center collision shape (`!isPassableBlock`), checks ONLY `isLitCampfire(pos.below(dy+1))` and stops.
func (s *Server) IsBeehiveSmokedByCampfire(dimension string, x, y, z int) bool {
	if s == nil {
		return false
	}
	cache := s.DimensionChunks(world.NormalizeDimension(dimension))
	if cache == nil {
		return false
	}
	for dy := 1; dy <= BeeCampfireSmokeMaxDistance; dy++ {
		by := y - dy
		if by < world.MinY {
			break
		}
		st := cache.GetBlock(x, by, z)
		if st == world.StateAir {
			continue
		}
		if isLitCampfireState2612(st) {
			return true
		}
		if !isPassableBlock(st) {
			if by-1 < world.MinY {
				return false
			}
			return isLitCampfireState2612(cache.GetBlock(x, by-1, z))
		}
	}
	return false
}

// HarvestBeehiveWithShears harvests `3x minecraft:honeycomb` from a beehive/bee_nest at `honey_level=5`,
// resets `honey_level` to 0, damages shears by 1 (in Survival/Adventure), and angers bees if not smoked by a campfire.
func (s *Server) HarvestBeehiveWithShears(session *PlayerSession, dimension string, x, y, z int, hand int32, rng *rand.Rand) (bool, []world.ItemStack) {
	if s == nil {
		return false, nil
	}
	ensureBeeAdvancementsRegistered()
	normDim := world.NormalizeDimension(dimension)
	if s.BeehiveHoneyLevelAt(normDim, x, y, z) < BeeMaxHoneyLevel {
		return false, nil
	}
	smoked := s.IsBeehiveSmokedByCampfire(normDim, x, y, z)
	s.SetBeehiveHoneyLevel(normDim, x, y, z, 0)

	drop := world.NewNamedItemStack("minecraft:honeycomb", 3)
	s.SpawnItemEntityInDimension(normDim, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, drop)

	cx, cz := int32(x>>4), int32(z>>4)
	s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundBeehiveShear, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))
	s.EmitVibration(VibrationEvent{
		Dimension: normDim,
		Type:      GameEventShear,
		X:         float64(x) + 0.5,
		Y:         float64(y) + 0.5,
		Z:         float64(z) + 0.5,
		Player:    session,
	})

	if session != nil {
		snap := session.Snapshot()
		if snap.GameMode != GameModeCreative {
			invSlot := world.HotbarContainerOffset + int(snap.SelectedSlot)
			if hand == 1 {
				invSlot = 45
			}
			slotItem := session.InventorySlot(invSlot)
			if canonicalResourceName(slotItem.ResolvedID()) == "minecraft:shears" && !slotItem.IsEmpty() {
				meta := GetSlotItemMeta(session, invSlot)
				newStack, newMeta, _ := DamageItem(slotItem, meta, 1, rng)
				session.SetInventorySlot(invSlot, newStack)
				SetSlotItemMeta(session, invSlot, newMeta)
			}
		}
		if smoked {
			s.GrantCriterion(session, AdvancementSafelyHarvestHoney, CriterionSafelyHarvestHoney)
		} else if s.Difficulty() != DifficultyPeaceful {
			s.ReleaseBeesFromHive(normDim, x, y, z, session, true, rng)
			s.AngerBeesNear(normDim, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, BeeSwarmAlertRadius, session, rng)
		}
	}
	return true, []world.ItemStack{drop}
}

// DispenserShearBeehive is the dispenser hook for shearing a `honey_level=5` beehive/bee_nest
// without angering bees. Returns (harvested, toolBroken).
func (s *Server) DispenserShearBeehive(dimension string, x, y, z int, shearsStack *world.ItemStack, shearsMeta *ItemMeta, rng *rand.Rand) (bool, bool) {
	if s == nil {
		return false, false
	}
	normDim := world.NormalizeDimension(dimension)
	if s.BeehiveHoneyLevelAt(normDim, x, y, z) < BeeMaxHoneyLevel {
		return false, false
	}
	s.SetBeehiveHoneyLevel(normDim, x, y, z, 0)
	s.SpawnItemEntityInDimension(normDim, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5,
		world.NewNamedItemStack("minecraft:honeycomb", 3))
	cx, cz := int32(x>>4), int32(z>>4)
	s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundBeehiveShear, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))
	s.EmitVibration(VibrationEvent{
		Dimension: normDim,
		Type:      GameEventShear,
		X:         float64(x) + 0.5,
		Y:         float64(y) + 0.5,
		Z:         float64(z) + 0.5,
	})

	broken := false
	if shearsStack != nil {
		var m ItemMeta
		if shearsMeta != nil {
			m = *shearsMeta
		}
		ns, nm, broke := DamageItem(*shearsStack, m, 1, rng)
		*shearsStack = ns
		if shearsMeta != nil {
			*shearsMeta = nm
		}
		broken = broke
	}
	return true, broken
}

// HarvestBeehiveWithBottle harvests `1x minecraft:honey_bottle` from a beehive/bee_nest at `honey_level=5`,
// resets `honey_level` to 0, consumes 1 `minecraft:glass_bottle` (in Survival/Adventure), grants
// `"minecraft:husbandry/safely_harvest_honey"` if calmed by campfire smoke, or angers bees if un-smoked.
func (s *Server) HarvestBeehiveWithBottle(session *PlayerSession, dimension string, x, y, z int, hand int32, rng *rand.Rand) (bool, world.ItemStack) {
	if s == nil {
		return false, world.ItemStack{}
	}
	ensureBeeAdvancementsRegistered()
	normDim := world.NormalizeDimension(dimension)
	if s.BeehiveHoneyLevelAt(normDim, x, y, z) < BeeMaxHoneyLevel {
		return false, world.ItemStack{}
	}
	smoked := s.IsBeehiveSmokedByCampfire(normDim, x, y, z)
	s.SetBeehiveHoneyLevel(normDim, x, y, z, 0)

	honeyBottle := world.NewNamedItemStack("minecraft:honey_bottle", 1)
	cx, cz := int32(x>>4), int32(z>>4)
	s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundBottleFillCauldron, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))
	s.EmitVibration(VibrationEvent{
		Dimension: normDim,
		Type:      GameEventFluidPickup,
		X:         float64(x) + 0.5,
		Y:         float64(y) + 0.5,
		Z:         float64(z) + 0.5,
		Player:    session,
	})

	if session != nil {
		snap := session.Snapshot()
		if snap.GameMode != GameModeCreative {
			invSlot := world.HotbarContainerOffset + int(snap.SelectedSlot)
			if hand == 1 {
				invSlot = 45
			}
			slotItem := session.InventorySlot(invSlot)
			if canonicalResourceName(slotItem.ResolvedID()) == "minecraft:glass_bottle" && !slotItem.IsEmpty() {
				if slotItem.Count <= 1 {
					session.SetInventorySlot(invSlot, honeyBottle)
				} else {
					session.SetInventorySlot(invSlot, world.NewItemStack(slotItem.ResolvedItemID(), slotItem.Count-1))
					if rem, _ := session.AddItemToInventory(honeyBottle); rem > 0 {
						s.SpawnItemEntityInDimension(normDim, snap.X, snap.Y+0.5, snap.Z, honeyBottle)
					}
				}
			} else if rem, _ := session.AddItemToInventory(honeyBottle); rem > 0 {
				s.SpawnItemEntityInDimension(normDim, snap.X, snap.Y+0.5, snap.Z, honeyBottle)
			}
		} else {
			_, _ = session.AddItemToInventory(honeyBottle)
		}

		if smoked {
			s.GrantCriterion(session, AdvancementSafelyHarvestHoney, CriterionSafelyHarvestHoney)
		} else if s.Difficulty() != DifficultyPeaceful {
			s.ReleaseBeesFromHive(normDim, x, y, z, session, true, rng)
			s.AngerBeesNear(normDim, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, BeeSwarmAlertRadius, session, rng)
		}
	}
	return true, honeyBottle
}

// DispenserBottleBeehive is the dispenser hook for filling a `minecraft:glass_bottle` from a `honey_level=5`
// beehive/bee_nest without angering bees.
func (s *Server) DispenserBottleBeehive(dimension string, x, y, z int) (world.ItemStack, bool) {
	if s == nil {
		return world.ItemStack{}, false
	}
	normDim := world.NormalizeDimension(dimension)
	if s.BeehiveHoneyLevelAt(normDim, x, y, z) < BeeMaxHoneyLevel {
		return world.ItemStack{}, false
	}
	s.SetBeehiveHoneyLevel(normDim, x, y, z, 0)
	cx, cz := int32(x>>4), int32(z>>4)
	s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundBottleFillCauldron, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))
	s.EmitVibration(VibrationEvent{
		Dimension: normDim,
		Type:      GameEventFluidPickup,
		X:         float64(x) + 0.5,
		Y:         float64(y) + 0.5,
		Z:         float64(z) + 0.5,
	})
	return world.NewNamedItemStack("minecraft:honey_bottle", 1), true
}

// ConsumeHoneyBottle applies the vanilla 26.1.2 effects of drinking `minecraft:honey_bottle`:
// restores 6 hunger + 1.2 saturation, clears `minecraft:poison`, and returns `1x minecraft:glass_bottle`.
func (s *Server) ConsumeHoneyBottle(session *PlayerSession) world.ItemStack {
	if session != nil {
		session.mu.Lock()
		food := session.foodLevel + 6
		if food > MaxFoodLevel {
			food = MaxFoodLevel
		}
		sat := session.foodSaturation + 1.2
		if sat > float32(food) {
			sat = float32(food)
		}
		session.foodLevel = food
		session.foodSaturation = sat
		hp := session.health
		send := session.send
		session.mu.Unlock()
		if send != nil {
			_ = send(protocol.PlaySetHealth, EncodeSetHealth(hp, food, sat))
		}
		if s != nil {
			s.RemovePlayerEffect(session, EffectPoison)
		}
	}
	return world.NewNamedItemStack("minecraft:glass_bottle", 1)
}

// SerializeBeehiveItemMeta encodes a beehive's honey_level and occupants into a compact metadata string
// for Silk Touch drops (`honey_level=<n>;bees=<hasNectar>,<ticks>,<minTicks>,<isBaby>[,<ageTicks>,<customName>]|...`).
func SerializeBeehiveItemMeta(honeyLevel int, occupants []BeehiveOccupant) string {
	var parts []string
	if honeyLevel > 0 {
		parts = append(parts, fmt.Sprintf("honey_level=%d", honeyLevel))
	}
	if len(occupants) > 0 {
		beeStrs := make([]string, 0, len(occupants))
		for _, occ := range occupants {
			nFlag := 0
			if occ.HasNectar {
				nFlag = 1
			}
			bFlag := 0
			if occ.IsBaby {
				bFlag = 1
			}
			safeName := strings.NewReplacer(";", "_", "|", "_", ",", "_").Replace(occ.CustomName)
			if occ.AgeTicks != 0 || safeName != "" {
				beeStrs = append(beeStrs, fmt.Sprintf("%d,%d,%d,%d,%d,%s", nFlag, occ.TicksInHive, occ.MinOccupationTicks, bFlag, occ.AgeTicks, safeName))
			} else {
				beeStrs = append(beeStrs, fmt.Sprintf("%d,%d,%d,%d", nFlag, occ.TicksInHive, occ.MinOccupationTicks, bFlag))
			}
		}
		parts = append(parts, "bees="+strings.Join(beeStrs, "|"))
	}
	return strings.Join(parts, ";")
}

// ParseBeehiveItemMeta parses `honey_level` and `[]BeehiveOccupant` from a serialized beehive metadata string.
func ParseBeehiveItemMeta(meta string) (int, []BeehiveOccupant) {
	meta = strings.TrimSpace(meta)
	if meta == "" {
		return 0, nil
	}
	var honeyLevel int
	var occupants []BeehiveOccupant
	for _, token := range strings.Split(meta, ";") {
		token = strings.TrimSpace(token)
		if strings.HasPrefix(token, "honey_level=") {
			lvl, _ := strconv.Atoi(strings.TrimPrefix(token, "honey_level="))
			if lvl < 0 {
				lvl = 0
			}
			if lvl > BeeMaxHoneyLevel {
				lvl = BeeMaxHoneyLevel
			}
			honeyLevel = lvl
		} else if strings.HasPrefix(token, "bees=") {
			rawBees := strings.TrimPrefix(token, "bees=")
			for _, entry := range strings.Split(rawBees, "|") {
				if entry == "" {
					continue
				}
				fields := strings.Split(entry, ",")
				occ := BeehiveOccupant{
					TypeName:           MobTypeBee,
					MinOccupationTicks: BeeMinOccupationTicksNoNectar,
					Health:             DefaultBeeMaxHealth,
				}
				if len(fields) >= 1 && fields[0] == "1" {
					occ.HasNectar = true
					occ.MinOccupationTicks = BeeMinOccupationTicksNectar
				}
				if len(fields) >= 2 {
					occ.TicksInHive, _ = strconv.Atoi(fields[1])
				}
				if len(fields) >= 3 {
					if m, err := strconv.Atoi(fields[2]); err == nil && m > 0 {
						occ.MinOccupationTicks = m
					}
				}
				if len(fields) >= 4 && fields[3] == "1" {
					occ.IsBaby = true
					occ.AgeTicks = BabyMobGrowthTicks
				}
				if len(fields) >= 5 {
					if age, err := strconv.Atoi(fields[4]); err == nil && age != 0 {
						occ.AgeTicks = age
					}
				}
				if len(fields) >= 6 {
					occ.CustomName = fields[5]
				}
				if len(occupants) < BeeMaxHiveOccupants {
					occupants = append(occupants, occ)
				}
			}
		}
	}
	return honeyLevel, occupants
}

// OnBeehivePlaced restores `honey_level` and stored bees from `itemMetaStr` (or `ItemMeta.CustomName`)
// when a player places a beehive or bee_nest.
func (s *Server) OnBeehivePlaced(dimension string, x, y, z int, itemMetaStr string) {
	if s == nil {
		return
	}
	normDim := world.NormalizeDimension(dimension)
	honeyLevel, occupants := ParseBeehiveItemMeta(itemMetaStr)
	if honeyLevel > 0 {
		s.SetBeehiveHoneyLevel(normDim, x, y, z, honeyLevel)
	}
	if len(occupants) > 0 {
		be := s.GetOrCreateBeehive(normDim, x, y, z)
		if be != nil {
			mgr := s.BeeStates()
			mgr.mu.Lock()
			be.Occupants = append(be.Occupants[:0], occupants...)
			mgr.mu.Unlock()
		}
	}
}

// OnBeehiveBroken handles breaking a `minecraft:beehive` or `minecraft:bee_nest` at (x, y, z):
//   - With Silk Touch: keeps all bees inside the dropped item (`droppedMetaStr`),
//     does NOT anger bees, and grants `"minecraft:husbandry/silk_touch_nest"` ("Total Beelocation")
//     when a `minecraft:bee_nest` or `minecraft:beehive` with 3 bees is broken with Silk Touch.
//   - Without Silk Touch: releases all stored bees and angers them + nearby bees within 22 blocks
//     at the player (even if a campfire is underneath!). `bee_nest` drops nothing without Silk Touch;
//     `beehive` drops `1x minecraft:beehive`.
func (s *Server) OnBeehiveBroken(session *PlayerSession, dimension string, x, y, z int, blockState uint16, toolMeta ItemMeta, rng *rand.Rand) (drops []world.ItemStack, droppedMetaStr string) {
	if s == nil {
		return nil, ""
	}
	ensureBeeAdvancementsRegistered()
	normDim := world.NormalizeDimension(dimension)
	base := canonicalResourceName(world.BlockName(blockState))
	if base != "minecraft:beehive" && base != "minecraft:bee_nest" {
		base = "minecraft:beehive"
	}
	honeyLevel := BeehiveHoneyLevelState(blockState)
	occupants := s.BeehiveOccupants(normDim, x, y, z)

	if HasSilkTouch(toolMeta) {
		mgr := s.BeeStates()
		if mgr != nil {
			mgr.mu.Lock()
			delete(mgr.hives, beeHivePosKey{Dimension: normDim, X: x, Y: y, Z: z})
			mgr.mu.Unlock()
		}
		if session != nil && (base == "minecraft:bee_nest" || base == "minecraft:beehive") && len(occupants) == BeeMaxHiveOccupants {
			s.GrantCriterion(session, AdvancementSilkTouchNest, CriterionSilkTouchNest)
		}
		droppedMetaStr = SerializeBeehiveItemMeta(honeyLevel, occupants)
		drop := world.NewNamedItemStack(base, 1)
		return []world.ItemStack{drop}, droppedMetaStr
	}

	// Broken without Silk Touch: release all bees and anger swarm!
	s.ReleaseBeesFromHive(normDim, x, y, z, session, true, rng)
	mgr := s.BeeStates()
	if mgr != nil {
		mgr.mu.Lock()
		delete(mgr.hives, beeHivePosKey{Dimension: normDim, X: x, Y: y, Z: z})
		mgr.mu.Unlock()
	}
	if session != nil && s.Difficulty() != DifficultyPeaceful {
		s.AngerBeesNear(normDim, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, BeeSwarmAlertRadius, session, rng)
	}
	if base == "minecraft:bee_nest" {
		return nil, ""
	}
	return []world.ItemStack{world.NewNamedItemStack("minecraft:beehive", 1)}, ""
}

// InteractWithBee handles a player right-clicking a `minecraft:bee`:
//   - With a named `minecraft:name_tag`: sets the bee's CustomName (preserved across hive entry/exit)
//   - With a flower item (`IsBeeBreedItem`): accelerates baby growth by 10% (`FeedBabyMob`)
//     or enters love mode on adults to breed a baby bee (`InteractWithAnimal`),
//     and applies `FlowerBlock.getBeeInteractionEffect()` (`wither_rose` -> Wither, `open_eyeblossom` -> Poison 25t).
func (s *Server) InteractWithBee(session *PlayerSession, entityID int32) (handled bool, offspringID int32) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return false, 0
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeBee {
		return false, 0
	}
	held := session.HeldItem()
	if held.IsEmpty() {
		return false, 0
	}
	heldID := canonicalResourceName(held.ResolvedID())
	if heldID == "minecraft:name_tag" {
		snap := session.Snapshot()
		slotIdx := world.HotbarContainerOffset + int(snap.SelectedSlot)
		meta := GetSlotItemMeta(session, slotIdx)
		if strings.TrimSpace(meta.CustomName) != "" {
			s.SetBeeCustomName(entityID, meta.CustomName)
			consumeOneHeldItemInSurvival(session)
			return true, 0
		}
		return false, 0
	}
	if !IsBeeBreedItem(heldID) {
		return false, 0
	}
	handled, offspringID = s.InteractWithAnimal(session, entityID)
	if handled {
		if heldID == "minecraft:wither_rose" {
			s.ApplyWitherRoseContact(nil, entityID)
		} else if heldID == "minecraft:open_eyeblossom" && s.Difficulty() != DifficultyPeaceful {
			s.ApplyEntityEffectScaled(entityID, StatusEffectInstance{
				ID:            EffectPoison,
				Amplifier:     0,
				Duration:      25,
				ShowParticles: true,
				ShowIcon:      true,
			}, 1.0)
		}
		if offspringID > 0 {
			s.ensureBeeState(offspringID)
			if babyEnt := s.entities.Get(offspringID); babyEnt != nil {
				s.broadcastBeeMetadata(babyEnt)
				s.SpawnExperienceOrbsInDimension(babyEnt.EffectiveDimension(), babyEnt.X, babyEnt.Y+0.25, babyEnt.Z, 4)
			}
		}
	}
	return handled, offspringID
}
