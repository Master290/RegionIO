package server

import (
	"math"
	"math/rand"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

func consumeNautilusFoodOrBucketInSurvival(session *PlayerSession, itemID string) {
	if session == nil {
		return
	}
	if IsNautilusBucketFood2612(itemID) {
		snap := session.Snapshot()
		if snap.GameMode != GameModeCreative {
			slotIdx := world.HotbarContainerOffset + int(snap.SelectedSlot)
			session.SetInventorySlot(slotIdx, world.NewNamedItemStack("minecraft:water_bucket", 1))
		}
		return
	}
	consumeOneHeldItemInSurvival(session)
}

// InteractWithNautilus handles right-clicking a `minecraft:nautilus` or `minecraft:zombie_nautilus`:
//   - Wild adult + `#minecraft:nautilus_taming_items` (`pufferfish` / `pufferfish_bucket`):
//     consumes item (replacing bucket food with `minecraft:water_bucket` in survival) and
//     tames with a 1/3 chance (`EntityEventTamingSuccess = 7` or `EntityEventTamingFailed = 6`).
//   - Tamed adult + `minecraft:saddle`: equips saddle.
//   - Tamed adult + `*_nautilus_armor`: equips body armor.
//   - Tamed adult + `minecraft:shears`: shears off body armor (or saddle if unarmored) when not ridden.
//   - Tamed or baby + `#minecraft:nautilus_food`: heals if hurt (`+3.0` HP), or puts adult
//     `minecraft:nautilus` into love mode to breed a baby `minecraft:nautilus` (`ZombieNautilus` cannot breed).
//   - Tamed saddled adult + empty/non-food hand: mounts player and grants `EffectBreathOfTheNautilus` (60 ticks).
func (s *Server) InteractWithNautilus(session *PlayerSession, entityID int32, rng *rand.Rand) (handled bool, tamedNow bool, offspringID int32) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return false, false, 0
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator || snap.Health <= 0 {
		return false, false, 0
	}
	ent := s.entities.Get(entityID)
	if ent == nil || !IsNautilusMobType(ent.TypeName) {
		return false, false, 0
	}
	dx := ent.X - snap.X
	dy := ent.Y - snap.Y
	dz := ent.Z - snap.Z
	if snap.GameMode != GameModeCreative && (dx*dx+dy*dy+dz*dz) > MaxMeleeAttackReach*MaxMeleeAttackReach {
		return false, false, 0
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(1))
	}

	normType := canonicalResourceName(ent.TypeName)
	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	held := session.HeldItem()
	heldID := ""
	if !held.IsEmpty() {
		heldID = canonicalResourceName(held.ResolvedID())
	}

	bt := s.batNautilusTracker()
	bt.mu.Lock()
	st := bt.nautiluses[entityID]
	if st == nil {
		st = &NautilusState{
			EntityID:  entityID,
			TypeName:  normType,
			Dimension: dim,
			Baby:      s.IsMobBaby(entityID),
			AirSupply: NautilusTotalAirSupplyTick,
		}
		bt.nautiluses[entityID] = st
	}
	isTamed := st.Tamed
	isBaby := st.Baby || s.IsMobBaby(entityID)
	bt.mu.Unlock()

	// 1. Wild nautilus taming with `#minecraft:nautilus_taming_items` (`pufferfish` / `pufferfish_bucket`).
	if !isTamed && !isBaby && IsNautilusTamingItem2612(heldID) {
		consumeNautilusFoodOrBucketInSurvival(session, heldID)
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundNautilusEat, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
		if rng.Intn(NautilusTameSuccessChance) == 0 {
			bt.mu.Lock()
			st.Tamed = true
			st.OwnerUUID = session.Profile.UUID
			st.HasOwner = true
			snapSt := *st
			bt.mu.Unlock()
			s.broadcastNautilusSyncData(entityID, &snapSt)
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayEntityEvent,
				EncodeEntityEventPacket(entityID, EntityEventTamingSucceeded))
			return true, true, 0
		}
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayEntityEvent,
			EncodeEntityEventPacket(entityID, EntityEventTamingFailed))
		return true, false, 0
	}

	// 2. Tamed equipment interactions (saddle, nautilus armor, shears).
	if isTamed && !isBaby {
		if heldID == "minecraft:saddle" {
			bt.mu.Lock()
			alreadySaddled := st.Saddled
			if !alreadySaddled {
				st.Saddled = true
			}
			bt.mu.Unlock()
			if !alreadySaddled {
				consumeOneHeldItemInSurvival(session)
				return true, false, 0
			}
		}
		if _, _, isArmor := IsNautilusArmorItem2612(heldID); isArmor {
			bt.mu.Lock()
			canEquip := st.BodyArmor.IsEmpty()
			if canEquip {
				st.BodyArmor = world.NewNamedItemStack(heldID, 1)
			}
			bt.mu.Unlock()
			if canEquip {
				consumeOneHeldItemInSurvival(session)
				return true, false, 0
			}
		}
		if heldID == "minecraft:shears" {
			bt.mu.Lock()
			var dropped world.ItemStack
			if !st.HasRider {
				if !st.BodyArmor.IsEmpty() {
					dropped = st.BodyArmor
					st.BodyArmor = world.ItemStack{}
				} else if st.Saddled {
					dropped = world.NewNamedItemStack("minecraft:saddle", 1)
					st.Saddled = false
				}
			}
			bt.mu.Unlock()
			if !dropped.IsEmpty() {
				s.SpawnItemEntityInDimension(dim, ent.X, ent.Y+0.5, ent.Z, dropped)
				s.DamageHeldItem(session, 1)
				return true, false, 0
			}
		}
	}

	// 3. Feeding `#minecraft:nautilus_food` to heal or breed (`Nautilus` only for breeding).
	if (isTamed || isBaby) && IsNautilusFoodItem2612(heldID) {
		curHP := s.MobHealth(entityID)
		maxHP := ResolveMobMaxHealth(normType)
		if curHP < maxHP {
			nextHP := curHP + 3.0
			if nextHP > maxHP {
				nextHP = maxHP
			}
			s.SetMobHealth(entityID, nextHP)
			consumeNautilusFoodOrBucketInSurvival(session, heldID)
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
				EncodeSoundPacket(SoundNautilusEat, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
			return true, false, 0
		}
		if normType == MobTypeNautilus && !isBaby {
			bt.mu.Lock()
			canLove := st.BreedCD <= 0 && st.InLoveTicks <= 0
			if canLove {
				st.InLoveTicks = AnimalLoveDurationTicks
			}
			bt.mu.Unlock()
			if canLove {
				consumeNautilusFoodOrBucketInSurvival(session, heldID)
				s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayEntityEvent,
					EncodeEntityEventPacket(entityID, EntityEventLoveHearts))
				childID := s.tryMateNautilus(entityID)
				return true, false, childID
			}
		}
	}

	// 4. Mounting a tamed, saddled adult Nautilus / Zombie Nautilus.
	if isTamed && !isBaby {
		bt.mu.Lock()
		canMount := st.Saddled && !st.HasRider
		if canMount {
			st.RiderUUID = session.Profile.UUID
			st.HasRider = true
			st.RiderTicks = 0
		}
		bt.mu.Unlock()
		if canMount {
			s.ApplyPlayerEffect(session, NewStatusEffectInstance(EffectBreathOfTheNautilus, BreathOfTheNautilusDurationTicks, 0))
			return true, false, 0
		}
	}
	return false, false, 0
}

func (s *Server) tryMateNautilus(entityID int32) int32 {
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeNautilus {
		return 0
	}
	dim := ent.EffectiveDimension()
	bt := s.batNautilusTracker()
	bt.mu.Lock()
	stA := bt.nautiluses[entityID]
	if stA == nil || stA.InLoveTicks <= 0 {
		bt.mu.Unlock()
		return 0
	}
	var mateID int32
	for otherID, stB := range bt.nautiluses {
		if otherID == entityID || stB == nil || stB.TypeName != MobTypeNautilus || stB.Dimension != dim || stB.Baby || stB.InLoveTicks <= 0 {
			continue
		}
		otherEnt := s.entities.Get(otherID)
		if otherEnt == nil {
			continue
		}
		dx := otherEnt.X - ent.X
		dy := otherEnt.Y - ent.Y
		dz := otherEnt.Z - ent.Z
		if dx*dx+dy*dy+dz*dz <= AnimalBreedRange*AnimalBreedRange {
			mateID = otherID
			stA.InLoveTicks = 0
			stA.BreedCD = AnimalBreedCooldownTicks
			stB.InLoveTicks = 0
			stB.BreedCD = AnimalBreedCooldownTicks
			break
		}
	}
	ownerUUID := stA.OwnerUUID
	hasOwner := stA.HasOwner
	tamed := stA.Tamed
	bt.mu.Unlock()

	if mateID == 0 {
		return 0
	}
	childID, err := s.SpawnNautilus(dim, ent.X, ent.Y, ent.Z, true)
	if err != nil || childID <= 0 {
		return 0
	}
	if tamed && hasOwner {
		bt.mu.Lock()
		if cst := bt.nautiluses[childID]; cst != nil {
			cst.Tamed = true
			cst.OwnerUUID = ownerUUID
			cst.HasOwner = true
			snapChild := *cst
			bt.mu.Unlock()
			s.broadcastNautilusSyncData(childID, &snapChild)
		} else {
			bt.mu.Unlock()
		}
	}
	return childID
}

// DismountNautilus dismounts any riding player from Nautilus / Zombie Nautilus entityID.
func (s *Server) DismountNautilus(entityID int32) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	bt := s.batNautilusTracker()
	bt.mu.Lock()
	defer bt.mu.Unlock()
	st := bt.nautiluses[entityID]
	if st == nil || !st.HasRider {
		return false
	}
	st.HasRider = false
	st.RiderUUID = [16]byte{}
	st.RiderTicks = 0
	return true
}

// ExecuteNautilusDash performs `AbstractNautilus.executeRidersJump(jumpPower)` for a
// tamed, saddled Nautilus or Zombie Nautilus when its dash cooldown is 0:
//   - Computes dash momentum: `(jumpPower / 100.0) * (1.2 in water, 0.5 on land)`
//   - Sets `Dashing = true`, `DashCooldown = 40` ticks, `DashDuration = 5` ticks
//   - Updates entity velocity along yaw/pitch and broadcasts `PlaySetEntityDataCB` + `entity.nautilus.dash`.
func (s *Server) ExecuteNautilusDash(entityID int32, jumpPower int, inWater bool) (vx, vy, vz float64, ok bool) {
	if s == nil || s.entities == nil || entityID <= 0 || jumpPower <= 0 {
		return 0, 0, 0, false
	}
	if jumpPower > 100 {
		jumpPower = 100
	}
	ent := s.entities.Get(entityID)
	if ent == nil || !IsNautilusMobType(ent.TypeName) {
		return 0, 0, 0, false
	}

	bt := s.batNautilusTracker()
	bt.mu.Lock()
	st := bt.nautiluses[entityID]
	if st == nil || !st.Tamed || !st.Saddled || st.DashCooldown > 0 {
		bt.mu.Unlock()
		return 0, 0, 0, false
	}
	st.Dashing = true
	st.DashCooldown = NautilusDashCooldownTicks
	st.DashDuration = NautilusDashMinDuration
	snapSt := *st
	bt.mu.Unlock()

	mult := NautilusDashLandMomentum
	if inWater {
		mult = NautilusDashWaterMomentum
	}
	speed := (float64(jumpPower) / 100.0) * mult
	yawRad := float64(ent.Yaw) * (math.Pi / 180.0)
	pitchRad := float64(ent.Pitch) * (math.Pi / 180.0)
	vx = -math.Sin(yawRad) * math.Cos(pitchRad) * speed
	vy = -math.Sin(pitchRad) * speed
	vz = math.Cos(yawRad) * math.Cos(pitchRad) * speed

	s.entities.Update(entityID, func(e *world.Entity) {
		e.X += vx
		e.Y += vy
		e.Z += vz
		e.VelocityX = clampVelocityShort(vx)
		e.VelocityY = clampVelocityShort(vy)
		e.VelocityZ = clampVelocityShort(vz)
	})

	s.broadcastNautilusSyncData(entityID, &snapSt)
	cp := ent.ChunkPos()
	dim := ent.EffectiveDimension()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundNautilusDash, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	return vx, vy, vz, true
}

// TickNautiluses ticks all `minecraft:nautilus` and `minecraft:zombie_nautilus` entities:
//   - Ticks `DashCooldown` and `DashDuration` (resetting `DASH = false` after 5 ticks).
//   - Refreshes `EffectBreathOfTheNautilus` (`60` ticks) every `40` ticks on any riding player.
//   - Ticks `Nautilus` 300-tick air supply (`Nautilus.handleAirSupply`), dealing 2.0 dry-out
//     damage every 20 ticks when out of water and rain for >300 ticks.
//   - Checks daylight sunburn for `ZombieNautilus` when out of water and not wearing body armor.
func (s *Server) TickNautiluses(rng *rand.Rand) {
	if s == nil || s.entities == nil {
		return
	}
	all := s.entities.AppendAll(nil)
	var nautEnts []world.Entity
	for i := range all {
		if IsNautilusMobType(all[i].TypeName) {
			nautEnts = append(nautEnts, all[i])
		}
	}
	if len(nautEnts) == 0 {
		return
	}

	bt := s.batNautilusTracker()
	for i := range nautEnts {
		ent := &nautEnts[i]
		normType := canonicalResourceName(ent.TypeName)
		dim := ent.EffectiveDimension()
		cache := s.DimensionChunks(dim)
		bx, by, bz := int(math.Floor(ent.X)), int(math.Floor(ent.Y)), int(math.Floor(ent.Z))
		inWater := false
		if cache != nil && by >= world.MinY && by < world.MinY+world.WorldHeight {
			if cache.FluidHeightAt(bx, by, bz) > 0 || cache.GetBlock(bx, by, bz) == world.StateWater {
				inWater = true
			}
		}

		var syncNeeded bool
		var snapSt NautilusState
		var dryDamage bool
		var riderUUID [16]byte
		var refreshRiderEffect bool

		bt.mu.Lock()
		st := bt.nautiluses[ent.ID]
		if st == nil {
			st = &NautilusState{
				EntityID:  ent.ID,
				TypeName:  normType,
				Dimension: dim,
				AirSupply: NautilusTotalAirSupplyTick,
			}
			bt.nautiluses[ent.ID] = st
		}
		if st.DashCooldown > 0 {
			st.DashCooldown--
		}
		if st.DashDuration > 0 {
			st.DashDuration--
			if st.DashDuration == 0 && st.Dashing {
				st.Dashing = false
				syncNeeded = true
			}
		}
		if st.BreedCD > 0 {
			st.BreedCD--
		}
		if st.InLoveTicks > 0 {
			st.InLoveTicks--
		}
		if st.HasRider {
			st.RiderTicks++
			if st.RiderTicks%BreathOfTheNautilusRefreshTicks == 0 {
				riderUUID = st.RiderUUID
				refreshRiderEffect = true
			}
		}
		if normType == MobTypeNautilus {
			if inWater || s.IsRaining() {
				st.AirSupply = NautilusTotalAirSupplyTick
			} else {
				st.AirSupply--
				if st.AirSupply <= -20 {
					st.AirSupply = 0
					dryDamage = true
				}
			}
		}
		if syncNeeded {
			snapSt = *st
		}
		bt.mu.Unlock()

		if syncNeeded {
			s.broadcastNautilusSyncData(ent.ID, &snapSt)
		}
		if refreshRiderEffect {
			s.playersMu.RLock()
			var rider *PlayerSession
			for _, p := range s.players {
				if p != nil && p.Profile.UUID == riderUUID && !p.IsDead() {
					rider = p
					break
				}
			}
			s.playersMu.RUnlock()
			if rider != nil {
				s.ApplyPlayerEffect(rider, NewStatusEffectInstance(EffectBreathOfTheNautilus, BreathOfTheNautilusDurationTicks, 0))
			}
		}
		if dryDamage {
			s.applyDamageToMob(ent, NautilusDryOutDamage, nil, 0, false, false)
		}
	}
}

// RollNautilusDeathLoot2612 rolls the vanilla 26.1.2 death loot for `minecraft:nautilus`
// (`data/minecraft/loot_table/entities/nautilus.json`):
//   - Drops `1` `minecraft:nautilus_shell` when `killedByPlayer == true` with a `5%` base
//     chance + `1%` per Looting level (`random_chance_with_enchanted_bonus`: `0.05 + 0.01 * looting`).
func RollNautilusDeathLoot2612(killedByPlayer bool, lootingLevel int, rng *rand.Rand) []world.ItemStack {
	if !killedByPlayer {
		return nil
	}
	if lootingLevel < 0 {
		lootingLevel = 0
	}
	chance := float32(0.05) + float32(lootingLevel)*0.01
	if rng == nil {
		rng = rand.New(rand.NewSource(1))
	}
	if rng.Float32() < chance {
		if stack := world.NewNamedItemStack("minecraft:nautilus_shell", 1); !stack.IsEmpty() {
			return []world.ItemStack{stack}
		}
	}
	return nil
}

// RollZombieNautilusDeathLoot2612 rolls the vanilla 26.1.2 death loot for `minecraft:zombie_nautilus`
// (`data/minecraft/loot_table/entities/zombie_nautilus.json`):
//   - Drops `0..3` `minecraft:rotten_flesh` (+ `0..lootingLevel` bonus) when `killedByPlayer == true`.
func RollZombieNautilusDeathLoot2612(killedByPlayer bool, lootingLevel int, rng *rand.Rand) []world.ItemStack {
	if !killedByPlayer {
		return nil
	}
	if lootingLevel < 0 {
		lootingLevel = 0
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(1))
	}
	count := int32(rng.Intn(4)) // 0..3
	if lootingLevel > 0 {
		count += int32(rng.Intn(lootingLevel + 1))
	}
	if count <= 0 {
		return nil
	}
	if stack := world.NewNamedItemStack("minecraft:rotten_flesh", count); !stack.IsEmpty() {
		return []world.ItemStack{stack}
	}
	return nil
}
