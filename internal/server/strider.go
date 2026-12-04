// Strider state, wire packet codecs, lava walking, spawning, jockeys,
// saddling, riding, steering, fungus boosting, interaction, death loot, and per-tick AI.
package server

import (
	"errors"
	"math"
	"math/rand"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// StriderState holds per-entity lava-walking, shivering, saddle, water-damage,
// and fungus-boost state for a `minecraft:strider`.
type StriderState struct {
	EntityID         int32
	Dimension        string
	Saddled          bool
	Shivering        bool
	Boosting         bool
	BoostElapsed     int32
	BoostTicks       int32
	TotalBoostTime   int32
	FloatVY          float64
	RiderEntityID    int32
	WaterDamageTimer int
}

// EncodeStriderEntityDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating Strider.DATA_BOOST_TIME (17, INT), Strider.DATA_SUFFOCATING (18, BOOL),
// and Strider.DATA_SADDLE_ID (19, BOOL) for protocol 775.
func EncodeStriderEntityDataPacket(entityID int32, boostTime int32, shivering, saddled bool) []byte {
	w := protocol.NewWriter(24)
	w.VarInt(entityID)

	w.Byte(EntityDataStriderBoostTimeID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(boostTime)

	w.Byte(EntityDataStriderSuffocatingID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(shivering)

	w.Byte(EntityDataStriderSaddleID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(saddled)

	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeStriderEntityDataPacket decodes a ClientboundSetEntityDataPacket (0x63)
// produced by EncodeStriderEntityDataPacket.
func DecodeStriderEntityDataPacket(data []byte) (entityID, boostTime int32, shivering, saddled bool, err error) {
	r := protocol.NewReader(data)
	entityID, err = r.VarInt()
	if err != nil {
		return 0, 0, false, false, err
	}
	for {
		idx, err := r.ReadByte()
		if err != nil {
			return 0, 0, false, false, err
		}
		if idx == 0xFF {
			return entityID, boostTime, shivering, saddled, nil
		}
		ser, err := r.VarInt()
		if err != nil {
			return 0, 0, false, false, err
		}
		switch idx {
		case EntityDataStriderBoostTimeID:
			if ser != EntityDataSerializerInt {
				return 0, 0, false, false, errors.New("strider: unexpected boost_time serializer")
			}
			boostTime, err = r.VarInt()
		case EntityDataStriderSuffocatingID:
			if ser != EntityDataSerializerBool {
				return 0, 0, false, false, errors.New("strider: unexpected suffocating serializer")
			}
			shivering, err = r.Bool()
		case EntityDataStriderSaddleID:
			if ser != EntityDataSerializerBool {
				return 0, 0, false, false, errors.New("strider: unexpected saddle serializer")
			}
			saddled, err = r.Bool()
		default:
			return 0, 0, false, false, errors.New("strider: unexpected entity data index")
		}
		if err != nil {
			return 0, 0, false, false, err
		}
	}
}

// IsStriderOnLava reports whether the strider at (x, y, z) in cache is standing
// on or inside `#minecraft:strider_warm_blocks` (`minecraft:lava`, source or flowing,
// or `minecraft:lava_cauldron`).
func IsStriderOnLava(cache *world.Cache, x, y, z float64) bool {
	if cache == nil {
		return false
	}
	bx := int(math.Floor(x))
	by := int(math.Floor(y))
	bz := int(math.Floor(z))
	for _, checkY := range []int{by, int(math.Floor(y - 0.2)), by - 1} {
		if checkY < world.MinY || checkY >= world.MinY+world.WorldHeight {
			continue
		}
		if IsStriderWarmBlock2612(cache.GetBlock(bx, checkY, bz)) {
			return true
		}
	}
	return false
}

// SpawnStrider spawns a `minecraft:strider` (ID 129, 20.0 HP) at (x, y, z) in dimension.
func (s *Server) SpawnStrider(dimension string, x, y, z float64, baby bool) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	typeID := ResolveEntityTypeID(MobTypeStrider)
	if typeID < 0 {
		typeID = EntityTypeStriderID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  MobTypeStrider,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  true,
	})

	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(id, tr.aiTickID)
	mem.healthInit = true
	mem.health = DefaultStriderMaxHealth
	mem.lastHealth = DefaultStriderMaxHealth
	if baby {
		mem.ageTicks = BabyMobGrowthTicks
	}
	tr.mu.Unlock()

	cache := s.DimensionChunks(normDim)
	shivering := !IsStriderOnLava(cache, x, y, z)

	nm := s.netherMobs()
	nm.mu.Lock()
	nm.striders[id] = &StriderState{
		EntityID:  id,
		Dimension: normDim,
		Shivering: shivering,
	}
	nm.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		if baby {
			s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB, EncodeAgeableMobDataPacket(id, true))
		}
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeStriderEntityDataPacket(id, 0, shivering, false))
	}
	return id, nil
}

// SpawnStriderJockey spawns a `minecraft:strider` with a vanilla passenger
// (`riderType == MobTypeZombifiedPiglin` holding `minecraft:warped_fungus_on_a_stick`
// on a saddled Strider, or `riderType == MobTypeStrider` baby Strider passenger).
func (s *Server) SpawnStriderJockey(dimension string, x, y, z float64, riderType string, _ *rand.Rand) (striderID, riderID int32, err error) {
	striderID, err = s.SpawnStrider(dimension, x, y, z, false)
	if err != nil || striderID <= 0 {
		return 0, 0, err
	}
	normRider := canonicalResourceName(riderType)
	switch normRider {
	case MobTypeZombifiedPiglin:
		s.EquipStriderSaddle(striderID, true)
		riderID, err = s.SpawnZombifiedPiglin(dimension, x, y+1.1, z, false)
		if err != nil {
			return striderID, 0, err
		}
		stick := world.NewNamedItemStack("minecraft:warped_fungus_on_a_stick", 1)
		nm := s.netherMobs()
		nm.mu.Lock()
		if zp, ok := nm.zombifiedPiglins[riderID]; ok && zp != nil {
			zp.MainHandItem = stick
		}
		if st, ok := nm.striders[striderID]; ok && st != nil {
			st.RiderEntityID = riderID
		}
		nm.mu.Unlock()
		if rEnt := s.entities.Get(riderID); rEnt != nil {
			cp := rEnt.ChunkPos()
			s.BroadcastDimensionChunk(rEnt.EffectiveDimension(), cp.X, cp.Z, protocol.PlaySetEquipment,
				EncodePiglinEquipmentPacket(riderID, stick, world.ItemStack{}))
			s.BroadcastDimensionChunk(rEnt.EffectiveDimension(), cp.X, cp.Z, PlaySetPassengersCB,
				EncodeSetPassengersPacket(striderID, []int32{riderID}))
		}
		mgr := s.vehicleManager()
		mgr.mu.Lock()
		mgr.byPassengerEntity[riderID] = striderID
		mgr.mu.Unlock()
	case MobTypeStrider:
		riderID, err = s.SpawnStrider(dimension, x, y+1.1, z, true)
		if err != nil {
			return striderID, 0, err
		}
		nm := s.netherMobs()
		nm.mu.Lock()
		if st, ok := nm.striders[striderID]; ok && st != nil {
			st.RiderEntityID = riderID
		}
		nm.mu.Unlock()
		mgr := s.vehicleManager()
		mgr.mu.Lock()
		mgr.byPassengerEntity[riderID] = striderID
		mgr.mu.Unlock()
		if rEnt := s.entities.Get(riderID); rEnt != nil {
			cp := rEnt.ChunkPos()
			s.BroadcastDimensionChunk(rEnt.EffectiveDimension(), cp.X, cp.Z, PlaySetPassengersCB,
				EncodeSetPassengersPacket(striderID, []int32{riderID}))
		}
		s.UpdateStriderEnvironment(riderID)
	default:
		return striderID, 0, errors.New("strider: unsupported jockey rider type " + riderType)
	}
	return striderID, riderID, nil
}

func (s *Server) ensureStriderState(entityID int32) *StriderState {
	if s == nil || entityID <= 0 {
		return nil
	}
	nm := s.netherMobs()
	nm.mu.Lock()
	defer nm.mu.Unlock()
	st, ok := nm.striders[entityID]
	if !ok || st == nil {
		dim := world.DimensionNether
		if s.entities != nil {
			if ent := s.entities.Get(entityID); ent != nil {
				dim = ent.EffectiveDimension()
			}
		}
		st = &StriderState{
			EntityID:  entityID,
			Dimension: dim,
		}
		nm.striders[entityID] = st
	}
	return st
}

// GetStriderState returns a snapshot of the StriderState for entityID,
// synchronizing with any saddle equipped via a dispenser.
func (s *Server) GetStriderState(entityID int32) (StriderState, bool) {
	if s == nil || entityID <= 0 {
		return StriderState{}, false
	}
	st := s.ensureStriderState(entityID)
	if st == nil {
		return StriderState{}, false
	}
	dispSaddled := s.IsEntitySaddled(entityID)
	nm := s.netherMobs()
	nm.mu.Lock()
	if dispSaddled && !st.Saddled {
		st.Saddled = true
	}
	out := *st
	nm.mu.Unlock()
	return out, true
}

// IsStriderSaddled reports whether the strider with entityID has a saddle equipped.
func (s *Server) IsStriderSaddled(entityID int32) bool {
	st, ok := s.GetStriderState(entityID)
	return ok && st.Saddled
}

// IsStriderShivering reports whether the strider with entityID is currently
// cold / shivering outside lava (`Strider.DATA_SUFFOCATING`).
func (s *Server) IsStriderShivering(entityID int32) bool {
	st, ok := s.GetStriderState(entityID)
	return ok && st.Shivering
}

// EquipStriderSaddle equips or removes a saddle on an adult `minecraft:strider`,
// synchronizing with `taming.go` so `IsEntitySaddled` also reflects the change.
func (s *Server) EquipStriderSaddle(entityID int32, saddled bool) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeStrider {
		return false
	}
	if saddled && s.IsMobBaby(entityID) {
		return false
	}
	st := s.ensureStriderState(entityID)
	nm := s.netherMobs()
	nm.mu.Lock()
	st.Saddled = saddled
	boost := st.BoostTicks
	shiver := st.Shivering
	nm.mu.Unlock()

	tst := s.ensureTamedMobState(entityID, MobTypeStrider)
	mgr := s.tamedManager()
	mgr.mu.Lock()
	tst.Saddled = saddled
	mgr.mu.Unlock()

	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeStriderEntityDataPacket(entityID, boost, shiver, saddled))
	if saddled {
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundStriderSaddle, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	}
	return true
}

// UpdateStriderEnvironment updates a strider's lava-walking support and shivering
// (`DATA_SUFFOCATING`) flag based on the blocks at its current position (or any
// warm strider vehicle it is riding).
func (s *Server) UpdateStriderEnvironment(entityID int32) (onLava bool, shivering bool) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeStrider {
		return false, false
	}
	dim := ent.EffectiveDimension()
	cache := s.DimensionChunks(dim)
	st := s.ensureStriderState(entityID)
	onLava = IsStriderOnLava(cache, ent.X, ent.Y, ent.Z)
	if onLava {
		s.stepFloatStrider2612(cache, ent, st)
	} else {
		st.FloatVY = 0
	}

	// A baby/rider strider riding on top of a warm adult strider does not shiver (`Strider.tick()` line 3271-3285)!
	ridingWarmStrider := false
	if vehID := s.EntityMountedVehicle(entityID); vehID > 0 {
		if vEnt := s.entities.Get(vehID); vEnt != nil && canonicalResourceName(vEnt.TypeName) == MobTypeStrider {
			if !s.IsStriderShivering(vehID) {
				ridingWarmStrider = true
			}
		}
	}
	shivering = !onLava && !ridingWarmStrider

	nm := s.netherMobs()
	nm.mu.Lock()
	changed := st.Shivering != shivering
	st.Shivering = shivering
	boost := st.TotalBoostTime
	if !st.Boosting {
		boost = st.BoostTicks
	}
	saddled := st.Saddled
	nm.mu.Unlock()

	if changed {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeStriderEntityDataPacket(entityID, boost, shivering, saddled))
	}
	return onLava, shivering
}

// MountPlayerOnStrider mounts `session` onto a saddled adult strider.
func (s *Server) MountPlayerOnStrider(session *PlayerSession, striderID int32) bool {
	if s == nil || s.entities == nil || session == nil || session.IsDead() || striderID <= 0 {
		return false
	}
	ent := s.entities.Get(striderID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeStrider || s.IsMobBaby(striderID) || !s.IsStriderSaddled(striderID) {
		return false
	}
	st := s.ensureStriderState(striderID)
	nm := s.netherMobs()
	nm.mu.Lock()
	if st.RiderEntityID > 0 && st.RiderEntityID != session.EntityID {
		nm.mu.Unlock()
		return false
	}
	st.RiderEntityID = session.EntityID
	nm.mu.Unlock()

	_, _ = s.MountEntityOnVehicle(session.EntityID, striderID)
	return true
}

// SteerStriderWithWarpedFungusOnAStick moves a mounted, saddled strider in the
// rider's look direction when the rider is holding `minecraft:warped_fungus_on_a_stick`.
func (s *Server) SteerStriderWithWarpedFungusOnAStick(rider *PlayerSession, striderID int32) (moved bool, nextX, nextY, nextZ float64) {
	if s == nil || s.entities == nil || rider == nil || rider.IsDead() || striderID <= 0 {
		return false, 0, 0, 0
	}
	ent := s.entities.Get(striderID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeStrider || !s.IsStriderSaddled(striderID) {
		return false, 0, 0, 0
	}
	held := rider.HeldItem()
	off := rider.InventorySlot(45)
	holdingStick := (!held.IsEmpty() && canonicalResourceName(held.ResolvedID()) == "minecraft:warped_fungus_on_a_stick") ||
		(!off.IsEmpty() && canonicalResourceName(off.ResolvedID()) == "minecraft:warped_fungus_on_a_stick")
	if !holdingStick {
		return false, ent.X, ent.Y, ent.Z
	}

	onLava, shivering := s.UpdateStriderEnvironment(striderID)
	curEnt := s.entities.Get(striderID)
	if curEnt != nil {
		ent = curEnt
	}
	st, _ := s.GetStriderState(striderID)
	speed := StriderRiddenSpeed2612(shivering, st.Boosting, st.BoostElapsed, st.TotalBoostTime)

	rSnap := rider.Snapshot()
	yawRad := float64(rSnap.Yaw) * (math.Pi / 180.0)
	dx := -math.Sin(yawRad) * speed
	dz := math.Cos(yawRad) * speed
	nextX = ent.X + dx
	nextY = ent.Y
	nextZ = ent.Z + dz

	s.entities.Update(striderID, func(e *world.Entity) {
		e.X = nextX
		e.Y = nextY
		e.Z = nextZ
		e.Yaw = rSnap.Yaw
		e.Pitch = rSnap.Pitch * 0.5
		e.HeadYaw = rSnap.Yaw
		e.OnGround = true
	})

	dim := ent.EffectiveDimension()
	distCm := int32(math.Round(math.Hypot(dx, dz) * 100.0))
	if distCm > 0 {
		s.AwardCustomStat(rider, StatStriderOneCm, distCm)
	}
	if dim == world.DimensionOverworld && onLava {
		s.GrantCriterion(rider, "minecraft:nether/ride_strider_in_overworld_lava", "ride_entity_distance")
	}
	return true, nextX, nextY, nextZ
}

// BoostStrider triggers a speed boost on a saddled strider when its rider uses
// `minecraft:warped_fungus_on_a_stick`, matching `ItemBasedSteering.boost` +
// `FoodOnAStickItem.use` in `26.1.2.jar`:
//   - Returns `(0, false)` immediately if already `Boosting == true`!
//   - Sets `DATA_BOOST_TIME` = `140 + random.nextInt(841)` (`140..980` ticks);
//   - Damages the stick by 1 durability in Survival (`MaxDamage = 100`), converting
//     it to `minecraft:fishing_rod` on break (`hurtAndConvertOnBreak`);
//   - Grants `minecraft:nether/ride_strider`.
func (s *Server) BoostStrider(rider *PlayerSession, striderID int32, rng *rand.Rand) (boostTicks int32, ok bool) {
	if s == nil || s.entities == nil || striderID <= 0 {
		return 0, false
	}
	ent := s.entities.Get(striderID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeStrider || !s.IsStriderSaddled(striderID) {
		return 0, false
	}
	st := s.ensureStriderState(striderID)
	nm := s.netherMobs()
	nm.mu.Lock()
	if st.Boosting {
		nm.mu.Unlock()
		return 0, false
	}
	boostTicks = StriderMinBoostTicks
	if rng != nil {
		boostTicks += int32(rng.Intn(int(StriderMaxBoostTicks - StriderMinBoostTicks + 1)))
	}
	st.Boosting = true
	st.BoostElapsed = 0
	st.BoostTicks = boostTicks
	st.TotalBoostTime = boostTicks
	shiver := st.Shivering
	saddled := st.Saddled
	nm.mu.Unlock()

	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeStriderEntityDataPacket(striderID, boostTicks, shiver, saddled))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundStriderHappy, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	if rider != nil {
		stickSlot := -1
		if hs := rider.HeldInventorySlot(); hs >= 0 {
			if held := rider.InventorySlot(hs); !held.IsEmpty() && canonicalResourceName(held.ResolvedID()) == "minecraft:warped_fungus_on_a_stick" {
				stickSlot = hs
			}
		}
		if stickSlot < 0 {
			if off := rider.InventorySlot(45); !off.IsEmpty() && canonicalResourceName(off.ResolvedID()) == "minecraft:warped_fungus_on_a_stick" {
				stickSlot = 45
			}
		}
		if stickSlot >= 0 {
			prevMeta := GetSlotItemMeta(rider, stickSlot).Clone()
			if s.DamagePlayerItemWithRand(rider, stickSlot, 1, rng) {
				rod := world.NewNamedItemStack(ItemFishingRod, 1)
				prevMeta.Damage = 0
				rider.SetInventorySlot(stickSlot, rod)
				SetSlotItemMeta(rider, stickSlot, prevMeta)
				if rider.send != nil {
					stateID := rider.NextContainerStateID()
					_ = rider.send(protocol.PlayContainerSetSlot, EncodeContainerSlot(0, stateID, stickSlot, rod))
				}
			}
		}
		s.RecordItemUsed(rider, "minecraft:warped_fungus_on_a_stick", 1)
		s.GrantCriterion(rider, "minecraft:nether/ride_strider", "used_warped_fungus_on_a_stick")
	}
	return boostTicks, true
}

// InteractWithStrider handles right-clicking a `minecraft:strider`:
//   - Holding `minecraft:warped_fungus` -> baby growth or love mode (`minecraft:husbandry/breed_an_animal`).
//   - Holding `minecraft:saddle` on unsaddled adult -> equips saddle.
//   - Holding `minecraft:shears` on saddled unmounted strider -> removes and drops saddle.
//   - Holding `minecraft:warped_fungus_on_a_stick` while riding -> triggers speed boost.
//   - Otherwise on a saddled adult strider -> mounts the player onto the strider.
func (s *Server) InteractWithStrider(session *PlayerSession, entityID int32, rng *rand.Rand) (handled bool, offspringID int32) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return false, 0
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeStrider {
		return false, 0
	}
	held := session.HeldItem()
	heldID := ""
	if !held.IsEmpty() {
		heldID = canonicalResourceName(held.ResolvedID())
	}

	// 1. Breeding or feeding baby strider with warped_fungus.
	if heldID == "minecraft:warped_fungus" {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundStriderEat, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
		if s.IsMobBaby(entityID) {
			fed, _ := s.FeedBabyMob(session, entityID, heldID)
			return fed, 0
		}
		if s.MobBreedCooldown(entityID) <= 0 && s.MobInLoveTicks(entityID) <= 0 {
			consumeOneHeldItemInSurvival(session)
			s.SetMobInLove(entityID, AnimalLoveDurationTicks, session)
			offspringID, _ = s.TryBreedMobWithNearbyMate(entityID, AnimalBreedRange, rng)
			return true, offspringID
		}
		return true, 0
	}

	// 2. Equipping saddle on adult strider.
	if heldID == "minecraft:saddle" && !s.IsMobBaby(entityID) && !s.IsStriderSaddled(entityID) {
		if s.EquipStriderSaddle(entityID, true) {
			consumeOneHeldItemInSurvival(session)
			return true, 0
		}
	}

	// 3. Removing saddle with shears.
	if heldID == "minecraft:shears" && s.IsStriderSaddled(entityID) {
		if s.EquipStriderSaddle(entityID, false) {
			s.SpawnItemEntityInDimension(ent.EffectiveDimension(), ent.X, ent.Y+0.5, ent.Z, world.NewNamedItemStack("minecraft:saddle", 1))
			return true, 0
		}
	}

	// 4. Boosting strider with warped_fungus_on_a_stick.
	if heldID == "minecraft:warped_fungus_on_a_stick" && s.IsStriderSaddled(entityID) {
		if _, ok := s.BoostStrider(session, entityID, rng); ok {
			return true, 0
		}
	}

	// 5. Mounting a saddled adult strider.
	if s.IsStriderSaddled(entityID) && !s.IsMobBaby(entityID) {
		if s.MountPlayerOnStrider(session, entityID) {
			return true, 0
		}
	}
	return false, 0
}

// OnStriderKilled cleans up state when a Strider dies, dismounting any passenger
// and returning `minecraft:saddle` if the Strider was saddled.
func (s *Server) OnStriderKilled(entityID int32) []world.ItemStack {
	if s == nil || entityID <= 0 {
		return nil
	}
	saddled := s.IsStriderSaddled(entityID)
	nm := s.netherMobs()
	nm.mu.Lock()
	st, ok := nm.striders[entityID]
	var riderID int32
	if ok && st != nil {
		riderID = st.RiderEntityID
		if st.Saddled {
			saddled = true
		}
	}
	delete(nm.striders, entityID)
	nm.mu.Unlock()

	if riderID > 0 {
		_ = s.DismountEntityFromVehicle(riderID)
	}
	if saddled {
		if stack := world.NewNamedItemStack("minecraft:saddle", 1); !stack.IsEmpty() {
			return []world.ItemStack{stack}
		}
	}
	return nil
}

// RollStriderDeathLoot rolls vanilla 26.1.2 `minecraft:strider` death loot:
// `2..5` `minecraft:string` (+ `0..lootingLevel` bonus) + `1` `minecraft:saddle` if `saddled == true`.
func RollStriderDeathLoot(rng *rand.Rand, lootingLevel int, saddled bool) []world.ItemStack {
	if lootingLevel < 0 {
		lootingLevel = 0
	}
	stringsCount := int32(2)
	if rng != nil {
		stringsCount = int32(2 + rng.Intn(4)) // 2..5
		if lootingLevel > 0 {
			stringsCount += int32(rng.Intn(lootingLevel + 1))
		}
	}
	var out []world.ItemStack
	if s1 := world.NewNamedItemStack("minecraft:string", stringsCount); !s1.IsEmpty() {
		out = append(out, s1)
	}
	if saddled {
		if s2 := world.NewNamedItemStack("minecraft:saddle", 1); !s2.IsEmpty() {
			out = append(out, s2)
		}
	}
	return out
}

func (s *Server) tickSingleStrider(entityID int32, _ *rand.Rand) {
	ent := s.entities.Get(entityID)
	nm := s.netherMobs()
	nm.mu.Lock()
	st, ok := nm.striders[entityID]
	if !ok || st == nil || ent == nil {
		delete(nm.striders, entityID)
		nm.mu.Unlock()
		return
	}
	// `ItemBasedSteering.tickBoost()`: stops when `this.boostTime++ > this.boostTimeTotal()`!
	if st.Boosting {
		if st.BoostElapsed > st.TotalBoostTime {
			st.Boosting = false
			st.BoostElapsed = 0
			st.BoostTicks = 0
		} else {
			st.BoostElapsed++
			if st.BoostTicks > 0 {
				st.BoostTicks--
			}
			if st.BoostElapsed > st.TotalBoostTime {
				st.Boosting = false
				st.BoostElapsed = 0
				st.BoostTicks = 0
			}
		}
	} else if st.BoostTicks > 0 {
		st.BoostTicks--
	}
	if st.WaterDamageTimer > 0 {
		st.WaterDamageTimer--
	}
	waterTimer := st.WaterDamageTimer
	riderID := st.RiderEntityID
	nm.mu.Unlock()

	// `EntityType.STRIDER.fireImmune()` & `Strider.isOnFire() == false`:
	s.SetEntityFireTicks(entityID, 0)

	dim := ent.EffectiveDimension()
	// `Strider.isSensitiveToWater()` in `LivingEntity.aiStep()` -> `hurtServer(drown, 1.0F)` every tick,
	// landing on ticks 1, 11, 21, ... (`invulnerableTime <= 10` -> 10-tick cadence!).
	if s.IsEndermanInWaterOrRain(dim, ent.X, ent.Y, ent.Z) && waterTimer <= 0 {
		nm.mu.Lock()
		if cur, ok := nm.striders[entityID]; ok && cur != nil {
			cur.WaterDamageTimer = StriderWaterDamageIntervalTicks
		}
		nm.mu.Unlock()
		if s.applyDamageToMob(ent, StriderWaterDamage, nil, 0, false, false) {
			return
		}
	}

	s.UpdateStriderEnvironment(entityID)
	if riderID > 0 {
		if rider := s.playerByEntityID(riderID); rider != nil && !rider.IsDead() {
			s.SteerStriderWithWarpedFungusOnAStick(rider, entityID)
			return
		}
	}
	if s.EntityMountedVehicle(entityID) == 0 {
		if curEnt := s.entities.Get(entityID); curEnt != nil {
			cache := s.DimensionChunks(dim)
			stSnap, hasSt := s.GetStriderState(entityID)
			if hasSt {
				s.stepStriderUnmountedGoals2612(curEnt, cache, &stSnap)
			}
		}
	}
}
