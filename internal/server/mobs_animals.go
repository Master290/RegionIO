package server

import (
	"math"
	"math/rand"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// SetChickenEggTimer sets the remaining ticks until a chicken entity lays its
// next egg.
func (s *Server) SetChickenEggTimer(entityID int32, ticks int) {
	if s == nil {
		return
	}
	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(entityID, tr.aiTickID)
	mem.eggTimer = ticks
	tr.mu.Unlock()
}

// EncodeSheepWoolDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating a sheep's DATA_WOOL_ID byte (low 4 bits = color 0..15, 0x10 = sheared).
func EncodeSheepWoolDataPacket(entityID int32, color byte, sheared bool) []byte {
	flags := color & 0x0F
	if sheared {
		flags |= 0x10
	}
	w := protocol.NewWriter(12)
	w.VarInt(entityID)
	w.Byte(EntityDataSheepWoolID)
	w.VarInt(EntityDataSerializerByte)
	w.Byte(flags)
	w.Byte(0xFF)
	return w.Bytes()
}

// IsAnimalBreedingFood reports whether itemName is a valid temptation and
// breeding food for a passive animal of typeName in vanilla 26.1.2.
func IsAnimalBreedingFood(typeName, itemName string) bool {
	mob := canonicalResourceName(typeName)
	item := canonicalResourceName(itemName)
	switch mob {
	case MobTypeCow, MobTypeMooshroom, MobTypeSheep:
		return item == "minecraft:wheat"
	case MobTypePig:
		return item == "minecraft:carrot" || item == "minecraft:potato" || item == "minecraft:beetroot"
	case MobTypeChicken:
		switch item {
		case "minecraft:wheat_seeds", "minecraft:beetroot_seeds",
			"minecraft:melon_seeds", "minecraft:pumpkin_seeds",
			"minecraft:torchflower_seeds", "minecraft:pitcher_pod":
			return true
		}
	case MobTypeSniffer:
		return item == TorchflowerSeedsItemID
	case MobTypeArmadillo:
		return item == SpiderEyeItemID
	case MobTypeCamel:
		return item == CactusItemID
	case MobTypeFrog:
		return item == SlimeBallItemID
	case MobTypeAxolotl:
		return item == TropicalFishBucketItemID
	case MobTypeGoat:
		return item == GoatBreedingFoodItemID
	case MobTypeBee:
		return IsBeeBreedItem(item)
	}
	return false
}

// stepPassiveAnimalAI advances a passive animal (cow, sheep, chicken, pig) or
// villager by one tick: handles panic fleeing when hurt, food temptation toward
// nearby players, sheep wool regrowth, chicken egg laying, and idle wandering.
func (s *Server) stepPassiveAnimalAI(
	entityID int32,
	typeName string,
	chunks *world.Cache,
	rng *rand.Rand,
	mem *mobMemory,
	targets []playerTarget,
	x float64,
	feetY int,
	z float64,
	yaw float32,
) (nextX, nextY, nextZ float64, nextYaw float32) {
	if mem.repathCooldown > 0 {
		mem.repathCooldown--
	}
	if mem.breedCooldown > 0 {
		mem.breedCooldown--
	}
	if mem.inLoveTicks > 0 {
		mem.inLoveTicks--
	}

	norm := canonicalResourceName(typeName)
	baseSpeed := animalWanderSpeed(norm)

	// Chicken egg-laying timer (skipped for chicken jockeys).
	if norm == MobTypeChicken && !s.IsChickenJockey(entityID) {
		if mem.eggTimer <= 0 {
			mem.eggTimer = ChickenEggMinTicks
			if rng != nil {
				mem.eggTimer += rng.Intn(ChickenEggMaxTicks - ChickenEggMinTicks + 1)
			}
		}
		mem.eggTimer--
		if mem.eggTimer <= 0 {
			if rng != nil {
				mem.eggTimer = ChickenEggMinTicks + rng.Intn(ChickenEggMaxTicks-ChickenEggMinTicks+1)
			} else {
				mem.eggTimer = ChickenEggMinTicks
			}
			if s != nil {
				eggItemID := ChickenEggItemForVariant(s.ChickenVariant(entityID))
				eggStack := world.NewNamedItemStack(eggItemID, 1)
				if !eggStack.IsEmpty() {
					s.SpawnItemEntity(x, float64(feetY)+0.25, z, eggStack)
					cx := int32(int64(math.Floor(x)) >> 4)
					cz := int32(int64(math.Floor(z)) >> 4)
					s.BroadcastChunk(cx, cz, PlaySoundPacketID,
						EncodeSoundPacket("minecraft:entity.chicken.egg", SoundSourceNeutral, x, float64(feetY), z, 1.0, 1.0, 0))
				}
			}
		}
	}

	// Sheep wool regrowth timer when standing on grass.
	if norm == MobTypeSheep && mem.sheared {
		mem.woolRegrowTimer++
		if mem.woolRegrowTimer >= SheepWoolRegrowTicks {
			mem.sheared = false
			mem.woolRegrowTimer = 0
			if s != nil {
				cx := int32(int64(math.Floor(x)) >> 4)
				cz := int32(int64(math.Floor(z)) >> 4)
				s.BroadcastChunk(cx, cz, PlaySetEntityDataCB, EncodeSheepWoolDataPacket(entityID, s.SheepColor(entityID), false))
			}
		}
	}

	// 1. Panic flee state when recently hurt.
	if mem.panicTicks > 0 {
		mem.panicTicks--
		return stepWanderAI(chunks, rng, mem, x, feetY, z, yaw, baseSpeed*AnimalPanicSpeedMult)
	}

	// 2. Temptation: follow nearest player within AnimalTemptRange holding breeding food.
	if IsPassiveAnimal(norm) {
		if temptTarget, ok := findTemptingPlayer(targets, norm, x, float64(feetY), z); ok {
			return stepHostileChaseToward(
				chunks, mem, x, feetY, z, yaw,
				temptTarget.x, temptTarget.y, temptTarget.z,
				baseSpeed*1.1, AnimalTemptStopDist,
			)
		}
	}

	// 3. Default passive wander.
	return stepWanderAI(chunks, rng, mem, x, feetY, z, yaw, baseSpeed)
}

func findTemptingPlayer(targets []playerTarget, animalType string, x, y, z float64) (playerTarget, bool) {
	maxDistSq := AnimalTemptRange * AnimalTemptRange
	bestIdx := -1
	bestDistSq := maxDistSq
	for i := range targets {
		pt := &targets[i]
		if pt.session == nil || pt.health <= 0 || pt.gameMode == GameModeSpectator || pt.session.IsDead() {
			continue
		}
		held := pt.session.HeldItem()
		if held.IsEmpty() || !IsAnimalBreedingFood(animalType, held.ResolvedID()) {
			continue
		}
		dx := pt.x - x
		dy := pt.y - y
		dz := pt.z - z
		distSq := dx*dx + dy*dy + dz*dz
		if distSq <= bestDistSq {
			bestIdx = i
			bestDistSq = distSq
		}
	}
	if bestIdx >= 0 {
		return targets[bestIdx], true
	}
	return playerTarget{}, false
}

// InteractWithAnimal handles right-clicking a passive farm animal (cow, sheep,
// pig, chicken):
//   - Cow + bucket -> fills milk_bucket
//   - Sheep + shears -> shears 1..3 white_wool
//   - Animal + breeding food -> enters love mode (600 ticks), and if another
//     same-species animal nearby is also in love, spawns an offspring!
func (s *Server) InteractWithAnimal(session *PlayerSession, entityID int32) (handled bool, offspringID int32) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return false, 0
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator || snap.Health <= 0 {
		return false, 0
	}
	ent := s.entities.Get(entityID)
	if ent == nil || !IsPassiveAnimal(ent.TypeName) {
		return false, 0
	}
	dx := ent.X - snap.X
	dy := ent.Y - snap.Y
	dz := ent.Z - snap.Z
	if snap.GameMode != GameModeCreative && (dx*dx+dy*dy+dz*dz) > MaxMeleeAttackReach*MaxMeleeAttackReach {
		return false, 0
	}

	held := session.HeldItem()
	if held.IsEmpty() {
		return false, 0
	}
	heldID := canonicalResourceName(held.ResolvedID())
	mobType := canonicalResourceName(ent.TypeName)
	cp := ent.ChunkPos()

	// 1. Cow milking with an empty bucket.
	if mobType == MobTypeCow && heldID == "minecraft:bucket" {
		milk := world.NewNamedItemStack("minecraft:milk_bucket", 1)
		if !milk.IsEmpty() {
			slotIdx := world.HotbarContainerOffset + int(snap.SelectedSlot)
			if snap.GameMode != GameModeCreative {
				if held.Count <= 1 {
					session.SetInventorySlot(slotIdx, milk)
				} else {
					session.SetInventorySlot(slotIdx, world.NewItemStack(held.ResolvedItemID(), held.Count-1))
					_, _ = session.AddItemToInventory(milk)
				}
			} else {
				_, _ = session.AddItemToInventory(milk)
			}
			s.BroadcastChunk(cp.X, cp.Z, PlaySoundPacketID,
				EncodeSoundPacket("minecraft:entity.cow.milk", SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
			return true, 0
		}
	}

	// 2. Sheep shearing with shears or dyeing with a dye item.
	if mobType == MobTypeSheep && heldID == "minecraft:shears" {
		_, sheared := s.ShearSheepColored(session, entityID, nil)
		return sheared, 0
	}
	if mobType == MobTypeSheep {
		if _, isDye := DyeColorIndexByItemName(heldID); isDye {
			return s.DyeSheep(session, entityID, heldID), 0
		}
	}

	// 2b. Mooshroom interactions (bowl, bucket, shears, small flowers on brown mooshroom).
	if mobType == MobTypeMooshroom && heldID != "minecraft:wheat" {
		return s.InteractWithMooshroom(session, entityID, heldID), 0
	}

	// 2c. Pig saddle equipping and carrot_on_a_stick speed boost.
	if mobType == MobTypePig && heldID == "minecraft:saddle" {
		return s.EquipPigSaddle(session, entityID), 0
	}
	if mobType == MobTypePig && heldID == CarrotOnAStickItemID {
		_, ok := s.BoostPig(session, entityID, nil)
		return ok, 0
	}

	// 3. Breeding food -> feed baby to speed up growth by 10%, or enter love mode for adults.
	if !IsAnimalBreedingFood(mobType, heldID) {
		return false, 0
	}
	if s.IsMobBaby(entityID) {
		fed, _ := s.FeedBabyMob(session, entityID, heldID)
		return fed, 0
	}

	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(entityID, tr.aiTickID)
	if mem.ageTicks < 0 || mem.breedCooldown > 0 || mem.inLoveTicks > 0 {
		tr.mu.Unlock()
		return false, 0
	}
	mem.inLoveTicks = AnimalLoveDurationTicks
	mem.loveCause = session

	// Search for a nearby adult mate of the same species that is also in love.
	var mateID int32
	var mateX, mateY, mateZ float64
	allEnts := s.entities.AppendAll(nil)
	for i := range allEnts {
		other := &allEnts[i]
		if other.ID == entityID || canonicalResourceName(other.TypeName) != mobType {
			continue
		}
		odx := other.X - ent.X
		ody := other.Y - ent.Y
		odz := other.Z - ent.Z
		if odx*odx+ody*ody+odz*odz > AnimalBreedRange*AnimalBreedRange {
			continue
		}
		otherMem := tr.mobStates[other.ID]
		if otherMem != nil && otherMem.ageTicks >= 0 && otherMem.inLoveTicks > 0 && otherMem.breedCooldown <= 0 {
			mateID = other.ID
			mateX, mateY, mateZ = other.X, other.Y, other.Z
			otherMem.inLoveTicks = 0
			otherMem.breedCooldown = AnimalBreedCooldownTicks
			otherMem.loveCause = nil
			mem.inLoveTicks = 0
			mem.breedCooldown = AnimalBreedCooldownTicks
			mem.loveCause = nil
			break
		}
	}
	tr.mu.Unlock()

	if snap.GameMode != GameModeCreative {
		slotIdx := world.HotbarContainerOffset + int(snap.SelectedSlot)
		rem := held.Count - 1
		if rem <= 0 {
			session.SetInventorySlot(slotIdx, world.ItemStack{})
		} else {
			session.SetInventorySlot(slotIdx, world.NewItemStack(held.ResolvedItemID(), rem))
		}
	}

	dim := ent.EffectiveDimension()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayEntityEvent, EncodeEntityEventPacket(entityID, EntityEventLoveHearts))
	if mateID > 0 {
		midX := (ent.X + mateX) * 0.5
		midY := math.Max(ent.Y, mateY)
		midZ := (ent.Z + mateZ) * 0.5
		offspringID, _ = s.SpawnBabyMob(dim, midX, midY, midZ, mobType)
		if offspringID > 0 {
			switch mobType {
			case MobTypeSheep:
				babyColor := MixSheepBreedColor(s.SheepColor(entityID), s.SheepColor(mateID), nil)
				s.SetSheepColor(offspringID, babyColor)
			case MobTypeMooshroom:
				babyVariant := BreedMooshroomOffspringVariant(s.MooshroomVariant(entityID), s.MooshroomVariant(mateID), nil)
				s.SetMooshroomVariant(offspringID, babyVariant)
			}
		}
		s.GrantCriterion(session, "minecraft:husbandry/breed_an_animal", "bred")
	}
	return true, offspringID
}
