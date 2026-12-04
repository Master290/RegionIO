package server

import (
	"errors"
	"math"
	"math/rand"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// ============================================================================
// 3. SQUID (minecraft:squid) & GLOW SQUID (minecraft:glow_squid)
// ============================================================================

// SpawnSquid spawns a `minecraft:squid` at `(x, y, z)` in `dimension`.
func (s *Server) SpawnSquid(dimension string, x, y, z float64) (int32, error) {
	return s.spawnSquidInternal(dimension, x, y, z, false)
}

// SpawnGlowSquid spawns a `minecraft:glow_squid` at `(x, y, z)` in `dimension`.
func (s *Server) SpawnGlowSquid(dimension string, x, y, z float64) (int32, error) {
	return s.spawnSquidInternal(dimension, x, y, z, true)
}

func (s *Server) spawnSquidInternal(dimension string, x, y, z float64, glow bool) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	typeName := MobTypeSquid
	maxHP := DefaultSquidMaxHealth
	if glow {
		typeName = MobTypeGlowSquid
		maxHP = DefaultGlowSquidMaxHealth
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    ResolveEntityTypeID(typeName),
		TypeName:  typeName,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  false,
	})
	s.SetMobHealth(id, maxHP)

	mgr := s.aquaticManager()
	mgr.mu.Lock()
	mgr.squids[id] = &SquidBehaviorState{
		EntityID:    id,
		IsGlowSquid: glow,
	}
	mgr.mu.Unlock()

	ent := s.entities.Get(id)
	if ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		if glow {
			s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB,
				EncodeGlowSquidDataPacket(id, 0))
		}
	}
	return id, nil
}

// GetSquidState returns a snapshot of the SquidBehaviorState for entityID.
func (s *Server) GetSquidState(entityID int32) (SquidBehaviorState, bool) {
	if s == nil {
		return SquidBehaviorState{}, false
	}
	mgr := s.aquaticManager()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	st, ok := mgr.squids[entityID]
	if !ok || st == nil {
		return SquidBehaviorState{}, false
	}
	return *st, true
}

// OnSquidDamaged handles a `minecraft:squid` or `minecraft:glow_squid` taking
// damage:
//   - Squirts an ink cloud (`SoundSquidSquirt` / `SoundGlowSquidSquirt`) and
//     propels the squid away from the attacker.
//   - Applies `EffectBlindness` (`80` ticks) to a survival/adventure attacker
//     within `SquidInkBlindnessRadius` (`3.5` blocks).
//   - If `minecraft:glow_squid`, extinguishes its luminescence for `100` ticks
//     (`5s`, `GlowSquid.DATA_DARK_TICKS_REMAINING = 100`) and broadcasts metadata.
func (s *Server) OnSquidDamaged(entityID int32, attacker *PlayerSession) {
	if s == nil || s.entities == nil {
		return
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return
	}
	norm := canonicalResourceName(ent.TypeName)
	if norm != MobTypeSquid && norm != MobTypeGlowSquid {
		return
	}
	isGlow := norm == MobTypeGlowSquid

	fleeX, fleeY, fleeZ := 0.25, 0.1, 0.0
	if attacker != nil {
		snap := attacker.Snapshot()
		dx := ent.X - snap.X
		dz := ent.Z - snap.Z
		dist := math.Hypot(dx, dz)
		if dist > 1e-4 {
			fleeX = (dx / dist) * (SquidJetSpeed * 2.2)
			fleeZ = (dz / dist) * (SquidJetSpeed * 2.2)
		}
		if snap.GameMode != GameModeCreative && snap.GameMode != GameModeSpectator {
			dist3D := math.Sqrt(dx*dx + (ent.Y-snap.Y)*(ent.Y-snap.Y) + dz*dz)
			if dist3D <= SquidInkBlindnessRadius {
				s.ApplyPlayerEffect(attacker, NewStatusEffectInstance(EffectBlindness, SquidInkBlindnessTicks, 0))
			}
		}
	}

	mgr := s.aquaticManager()
	mgr.mu.Lock()
	st := mgr.squids[entityID]
	if st == nil {
		st = &SquidBehaviorState{
			EntityID:    entityID,
			IsGlowSquid: isGlow,
		}
		mgr.squids[entityID] = st
	}
	st.SwimDirX = fleeX
	st.SwimDirY = fleeY
	st.SwimDirZ = fleeZ
	st.SwimTimer = 20
	if isGlow {
		st.DarkTicksRemaining = GlowSquidDarkDurationTicks
	}
	mgr.mu.Unlock()

	s.entities.Update(entityID, func(e *world.Entity) {
		e.VelocityX = clampVelocityShort(fleeX)
		e.VelocityY = clampVelocityShort(fleeY)
		e.VelocityZ = clampVelocityShort(fleeZ)
		e.X += fleeX
		e.Y += fleeY
		e.Z += fleeZ
	})

	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	squirtSound := SoundSquidSquirt
	if isGlow {
		squirtSound = SoundGlowSquidSquirt
	}
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(squirtSound, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	if isGlow {
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeGlowSquidDataPacket(entityID, GlowSquidDarkDurationTicks))
	}
}

func (s *Server) tickSquids(rng *rand.Rand) {
	mgr := s.aquaticManager()
	mgr.mu.RLock()
	if len(mgr.squids) == 0 {
		mgr.mu.RUnlock()
		return
	}
	ids := make([]int32, 0, len(mgr.squids))
	for id := range mgr.squids {
		ids = append(ids, id)
	}
	mgr.mu.RUnlock()

	for _, id := range ids {
		ent := s.entities.Get(id)
		if ent == nil {
			mgr.mu.Lock()
			delete(mgr.squids, id)
			mgr.mu.Unlock()
			continue
		}
		dim := ent.EffectiveDimension()
		inWater := s.isEntityInWater(dim, ent.X, ent.Y, ent.Z)

		mgr.mu.Lock()
		st := mgr.squids[id]
		if st == nil {
			mgr.mu.Unlock()
			continue
		}
		var broadcastRestoredGlow bool
		if st.IsGlowSquid && st.DarkTicksRemaining > 0 {
			st.DarkTicksRemaining--
			if st.DarkTicksRemaining == 0 {
				broadcastRestoredGlow = true
			}
		}
		if inWater {
			st.OutOfWaterTicks = 0
			if st.SwimTimer <= 0 {
				angle := 0.0
				vy := 0.02
				if rng != nil {
					angle = rng.Float64() * 2.0 * math.Pi
					vy = (rng.Float64() - 0.45) * 0.08
				}
				st.SwimDirX = math.Cos(angle) * SquidJetSpeed
				st.SwimDirY = vy
				st.SwimDirZ = math.Sin(angle) * SquidJetSpeed
				st.SwimTimer = 40
			} else {
				st.SwimTimer--
			}
		} else {
			st.OutOfWaterTicks++
		}
		outTicks := st.OutOfWaterTicks
		vx, vy, vz := st.SwimDirX, st.SwimDirY, st.SwimDirZ
		mgr.mu.Unlock()

		if broadcastRestoredGlow {
			cp := ent.ChunkPos()
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
				EncodeGlowSquidDataPacket(id, 0))
		}
		if inWater {
			s.entities.Update(id, func(e *world.Entity) {
				e.X += vx * 0.25
				e.Y += vy * 0.25
				e.Z += vz * 0.25
				e.VelocityX = clampVelocityShort(vx)
				e.VelocityY = clampVelocityShort(vy)
				e.VelocityZ = clampVelocityShort(vz)
			})
		} else if outTicks > SquidMaxOutOfWaterTicks && (outTicks-SquidMaxOutOfWaterTicks)%20 == 0 {
			s.applyDamageToMob(ent, 2.0, nil, 0, false, false)
		}
	}
}

// ============================================================================
// 4. FISH (cod, salmon, tropical_fish, pufferfish) & BUCKET HOOKS
// ============================================================================

// SpawnFish spawns one of the 4 vanilla fish mobs (`minecraft:cod`,
// `minecraft:salmon`, `minecraft:tropical_fish`, or `minecraft:pufferfish`) at
// `(x, y, z)` in `dimension`.
func (s *Server) SpawnFish(dimension string, x, y, z float64, fishType string, fromBucket bool, rng *rand.Rand) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	norm := canonicalResourceName(fishType)
	if !IsFishMobType(norm) {
		return 0, errors.New("aquatic: unsupported fish type " + fishType)
	}
	normDim := world.NormalizeDimension(dimension)
	id := s.entities.Add(&world.Entity{
		TypeID:    ResolveEntityTypeID(norm),
		TypeName:  norm,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  false,
	})
	s.SetMobHealth(id, ResolveMobMaxHealth(norm))

	salmonSize := SalmonVariantMedium
	if norm == MobTypeSalmon && rng != nil {
		r := rng.Intn(3)
		if r == 0 {
			salmonSize = SalmonVariantSmall
		} else if r == 2 {
			salmonSize = SalmonVariantLarge
		}
	}
	var tropVariant int32
	if norm == MobTypeTropicalFish {
		if rng != nil {
			tropVariant = PackTropicalFishVariant(rng.Intn(2), rng.Intn(6), rng.Intn(16), rng.Intn(16))
		} else {
			tropVariant = PackTropicalFishVariant(0, 0, 1, 0) // Kob (orange/white)
		}
	}

	mgr := s.aquaticManager()
	mgr.mu.Lock()
	mgr.fish[id] = &FishBehaviorState{
		EntityID:        id,
		FishType:        norm,
		FromBucket:      fromBucket,
		SalmonSize:      salmonSize,
		TropicalVariant: tropVariant,
		PuffState:       PufferfishDeflated,
	}
	mgr.mu.Unlock()

	ent := s.entities.Get(id)
	if ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		if norm == MobTypePufferfish {
			s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB,
				EncodePufferfishDataPacket(id, fromBucket, PufferfishDeflated))
		}
	}
	return id, nil
}

// GetFishState returns a snapshot of the FishBehaviorState for entityID.
func (s *Server) GetFishState(entityID int32) (FishBehaviorState, bool) {
	if s == nil {
		return FishBehaviorState{}, false
	}
	mgr := s.aquaticManager()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	st, ok := mgr.fish[entityID]
	if !ok || st == nil {
		return FishBehaviorState{}, false
	}
	return *st, true
}

// LinkFishToSchoolLeader assigns schooling fish `followerID` to follow
// `leaderID` (must be the same species of `cod`, `salmon`, or `tropical_fish`
// and within `FishMaxSchoolSize`).
func (s *Server) LinkFishToSchoolLeader(followerID, leaderID int32) bool {
	if s == nil || followerID == leaderID || followerID <= 0 || leaderID <= 0 {
		return false
	}
	mgr := s.aquaticManager()
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	follower := mgr.fish[followerID]
	leader := mgr.fish[leaderID]
	if follower == nil || leader == nil || follower.FishType != leader.FishType {
		return false
	}
	if !IsSchoolingFishType(follower.FishType) || leader.SchoolLeaderID != 0 {
		return false
	}
	count := 1
	for _, f := range mgr.fish {
		if f != nil && f.SchoolLeaderID == leaderID {
			count++
		}
	}
	if count >= FishMaxSchoolSize {
		return false
	}
	follower.SchoolLeaderID = leaderID
	return true
}

// SetPufferfishPuffState sets a pufferfish's inflation state (`0..2`) and
// broadcasts `EncodePufferfishDataPacket`.
func (s *Server) SetPufferfishPuffState(entityID, puffState int32) bool {
	if s == nil || s.entities == nil {
		return false
	}
	if puffState < PufferfishDeflated {
		puffState = PufferfishDeflated
	} else if puffState > PufferfishFullyPuffed {
		puffState = PufferfishFullyPuffed
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypePufferfish {
		return false
	}
	mgr := s.aquaticManager()
	mgr.mu.Lock()
	st := mgr.fish[entityID]
	if st == nil {
		st = &FishBehaviorState{
			EntityID: entityID,
			FishType: MobTypePufferfish,
		}
		mgr.fish[entityID] = st
	}
	prev := st.PuffState
	st.PuffState = puffState
	fromBucket := st.FromBucket
	mgr.mu.Unlock()

	if prev != puffState {
		dim := ent.EffectiveDimension()
		cp := ent.ChunkPos()
		sound := SoundPufferfishBlowUp
		if puffState < prev {
			sound = SoundPufferfishBlowOut
		}
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(sound, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodePufferfishDataPacket(entityID, fromBucket, puffState))
	}
	return true
}

// ApplyPufferfishFoodEffects applies the vanilla 26.1.2 status effects when a
// player eats raw `minecraft:pufferfish`:
//   - Poison II (amplifier 1) for 1200 ticks (60s)
//   - Hunger III (amplifier 2) for 300 ticks (15s)
//   - Nausea I (amplifier 0) for 300 ticks (15s)
func (s *Server) ApplyPufferfishFoodEffects(session *PlayerSession) {
	if s == nil || session == nil || session.IsDead() {
		return
	}
	s.ApplyPlayerEffect(session, NewStatusEffectInstance(EffectPoison, 1200, 1))
	s.ApplyPlayerEffect(session, NewStatusEffectInstance(EffectHunger, 300, 2))
	s.ApplyPlayerEffect(session, NewStatusEffectInstance(EffectNausea, 300, 0))
}

// FishBucketItemForMob returns the corresponding `<fish>_bucket` item ID for a
// bucketable fish entity type.
func FishBucketItemForMob(typeName string) (string, bool) {
	switch canonicalResourceName(typeName) {
	case MobTypeCod:
		return CodBucketItemID, true
	case MobTypeSalmon:
		return SalmonBucketItemID, true
	case MobTypeTropicalFish:
		return TropicalFishBucketItemID, true
	case MobTypePufferfish:
		return PufferfishBucketItemID, true
	default:
		return "", false
	}
}

// FishMobForBucketItem returns the fish entity type for a `<fish>_bucket` item.
func FishMobForBucketItem(itemName string) (string, bool) {
	switch canonicalResourceName(itemName) {
	case CodBucketItemID:
		return MobTypeCod, true
	case SalmonBucketItemID:
		return MobTypeSalmon, true
	case TropicalFishBucketItemID:
		return MobTypeTropicalFish, true
	case PufferfishBucketItemID:
		return MobTypePufferfish, true
	default:
		return "", false
	}
}

// CatchAquaticMobInBucket captures a `cod`, `salmon`, `tropical_fish`, or
// `pufferfish` with a `minecraft:water_bucket`, despawning the entity, giving
// the player the corresponding `<fish>_bucket`, and granting the
// `minecraft:husbandry/tactical_fishing` advancement.
func (s *Server) CatchAquaticMobInBucket(session *PlayerSession, entityID int32) (bucketItem string, caught bool) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return "", false
	}
	held := session.HeldItem()
	if canonicalResourceName(held.ResolvedID()) != WaterBucketItemID {
		return "", false
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return "", false
	}
	norm := canonicalResourceName(ent.TypeName)
	bItem, ok := FishBucketItemForMob(norm)
	if !ok {
		return "", false
	}

	hp := s.MobHealth(entityID)
	mgr := s.aquaticManager()
	mgr.mu.Lock()
	st := mgr.fish[entityID]
	info := bucketedFishInfo{
		FishType:   norm,
		SalmonSize: SalmonVariantMedium,
		Health:     hp,
	}
	if st != nil {
		info.SalmonSize = st.SalmonSize
		info.TropicalVariant = st.TropicalVariant
	}
	mgr.bucketedFish[session] = info
	delete(mgr.fish, entityID)
	mgr.mu.Unlock()

	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	s.entities.Remove(entityID)
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
		encodeRemoveEntitiesPacket(nil, []int32{entityID}))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundBucketFillFish, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))

	snap := session.Snapshot()
	if snap.GameMode != GameModeCreative {
		slotIdx := world.HotbarContainerOffset + int(snap.SelectedSlot)
		bStack := world.NewNamedItemStack(bItem, 1)
		if !bStack.IsEmpty() {
			session.SetInventorySlot(slotIdx, bStack)
		}
	}
	s.GrantCriterion(session, "minecraft:husbandry/tactical_fishing", norm)
	return bItem, true
}

// PlaceAquaticMobFromBucket spawns a fish from a player's held `<fish>_bucket`
// at `(x, y, z)` in `dimension` with `FromBucket = true` and replaces the bucket
// with `minecraft:water_bucket`.
func (s *Server) PlaceAquaticMobFromBucket(session *PlayerSession, dimension string, x, y, z float64) (entityID int32, placed bool) {
	if s == nil || session == nil || session.IsDead() {
		return 0, false
	}
	held := session.HeldItem()
	fishType, ok := FishMobForBucketItem(held.ResolvedID())
	if !ok {
		return 0, false
	}
	id, err := s.SpawnFish(dimension, x, y, z, fishType, true, nil)
	if err != nil {
		return 0, false
	}

	mgr := s.aquaticManager()
	mgr.mu.Lock()
	if info, hasInfo := mgr.bucketedFish[session]; hasInfo && info.FishType == fishType {
		if st := mgr.fish[id]; st != nil {
			st.SalmonSize = info.SalmonSize
			st.TropicalVariant = info.TropicalVariant
		}
		if info.Health > 0 {
			s.SetMobHealth(id, info.Health)
		}
		delete(mgr.bucketedFish, session)
	}
	mgr.mu.Unlock()

	snap := session.Snapshot()
	if snap.GameMode != GameModeCreative {
		slotIdx := world.HotbarContainerOffset + int(snap.SelectedSlot)
		wb := world.NewNamedItemStack(WaterBucketItemID, 1)
		if !wb.IsEmpty() {
			session.SetInventorySlot(slotIdx, wb)
		}
	}
	normDim := world.NormalizeDimension(dimension)
	cx := int32(int(math.Floor(x)) >> 4)
	cz := int32(int(math.Floor(z)) >> 4)
	s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundBucketEmptyFish, SoundSourceNeutral, x, y, z, 1.0, 1.0, 0))
	return id, true
}

func (s *Server) tickFish(rng *rand.Rand) {
	mgr := s.aquaticManager()
	mgr.mu.RLock()
	if len(mgr.fish) == 0 {
		mgr.mu.RUnlock()
		return
	}
	ids := make([]int32, 0, len(mgr.fish))
	for id := range mgr.fish {
		ids = append(ids, id)
	}
	mgr.mu.RUnlock()

	for _, id := range ids {
		ent := s.entities.Get(id)
		if ent == nil || !IsFishMobType(ent.TypeName) {
			mgr.mu.Lock()
			delete(mgr.fish, id)
			mgr.mu.Unlock()
			continue
		}
		dim := ent.EffectiveDimension()
		inWater := s.isEntityInWater(dim, ent.X, ent.Y, ent.Z)

		mgr.mu.Lock()
		st := mgr.fish[id]
		if st == nil {
			mgr.mu.Unlock()
			continue
		}
		if st.StingCooldownTicks > 0 {
			st.StingCooldownTicks--
		}
		if inWater {
			st.OutOfWaterTicks = 0
		} else {
			st.OutOfWaterTicks++
		}
		fishType := st.FishType
		leaderID := st.SchoolLeaderID
		outTicks := st.OutOfWaterTicks
		mgr.mu.Unlock()

		if !inWater {
			// Flop on land every 10 ticks and suffocate after 300 ticks out of water!
			if outTicks%10 == 1 {
				flopSound := SoundCodFlop
				switch fishType {
				case MobTypeSalmon:
					flopSound = SoundSalmonFlop
				case MobTypeTropicalFish:
					flopSound = SoundTropicalFishFlop
				case MobTypePufferfish:
					flopSound = SoundPufferfishFlop
				}
				s.entities.Update(id, func(e *world.Entity) {
					e.VelocityY = clampVelocityShort(FishFlopVelocityY)
					e.OnGround = false
				})
				cp := ent.ChunkPos()
				s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
					EncodeSoundPacket(flopSound, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
			}
			if outTicks > FishMaxOutOfWaterTicks && (outTicks-FishMaxOutOfWaterTicks)%20 == 0 {
				s.applyDamageToMob(ent, 1.0, nil, 0, false, false)
				if s.entities.Get(id) == nil {
					continue
				}
			}
		} else if IsSchoolingFishType(fishType) && leaderID != 0 {
			// Follow school leader in water.
			if leaderEnt := s.entities.Get(leaderID); leaderEnt != nil && leaderEnt.EffectiveDimension() == dim {
				dx := leaderEnt.X - ent.X
				dy := leaderEnt.Y - ent.Y
				dz := leaderEnt.Z - ent.Z
				dist := math.Hypot(dx, dz)
				if dist > 1.25 && dist <= FishSchoolRange*2 {
					stepX := (dx / dist) * FishSwimSpeed
					stepZ := (dz / dist) * FishSwimSpeed
					stepY := math.Max(-0.05, math.Min(0.05, dy*0.2))
					yaw := yawToward(dx, dz)
					s.entities.Update(id, func(e *world.Entity) {
						e.X += stepX
						e.Y += stepY
						e.Z += stepZ
						e.Yaw = yaw
						e.HeadYaw = yaw
					})
				}
			} else {
				mgr.mu.Lock()
				if st := mgr.fish[id]; st != nil {
					st.SchoolLeaderID = 0
				}
				mgr.mu.Unlock()
			}
		}

		if fishType == MobTypePufferfish {
			s.stepPufferfishDefense(id, ent, dim)
		}
	}
}

func (s *Server) stepPufferfishDefense(entityID int32, ent *world.Entity, dim string) {
	if s.Difficulty() == DifficultyPeaceful {
		return
	}
	detectSq := PufferfishDetectRange * PufferfishDetectRange
	var nearbyPlayers []*PlayerSession
	for _, p := range s.onlinePlayersSnapshot() {
		if p == nil || p.IsDead() {
			continue
		}
		snap := p.Snapshot()
		if world.NormalizeDimension(snap.Dimension) != dim {
			continue
		}
		if snap.GameMode == GameModeCreative || snap.GameMode == GameModeSpectator {
			continue
		}
		dx := snap.X - ent.X
		dy := snap.Y - ent.Y
		dz := snap.Z - ent.Z
		if dx*dx+dy*dy+dz*dz <= detectSq {
			nearbyPlayers = append(nearbyPlayers, p)
		}
	}

	mgr := s.aquaticManager()
	mgr.mu.Lock()
	st := mgr.fish[entityID]
	if st == nil {
		mgr.mu.Unlock()
		return
	}
	curPuff := st.PuffState
	canSting := st.StingCooldownTicks == 0
	var nextPuff = curPuff
	if len(nearbyPlayers) > 0 {
		st.DeflateTimer = PufferfishDeflateDelayTicks
		if curPuff < PufferfishFullyPuffed {
			nextPuff = curPuff + 1
		}
	} else if curPuff > PufferfishDeflated {
		if st.DeflateTimer > 0 {
			st.DeflateTimer--
		} else {
			nextPuff = curPuff - 1
			st.DeflateTimer = PufferfishDeflateDelayTicks
		}
	}
	if len(nearbyPlayers) > 0 && nextPuff > PufferfishDeflated && canSting {
		st.StingCooldownTicks = PufferfishStingCooldown
	}
	mgr.mu.Unlock()

	if nextPuff != curPuff {
		s.SetPufferfishPuffState(entityID, nextPuff)
	}
	if len(nearbyPlayers) > 0 && nextPuff > PufferfishDeflated && canSting {
		stingDmg := float32(nextPuff + 1) // 2.0 at half-puffed, 3.0 at fully puffed
		poisonTicks := PufferfishPoisonBaseTicks * nextPuff
		cp := ent.ChunkPos()
		for _, p := range nearbyPlayers {
			s.DamagePlayerWithArmor(p, stingDmg, "mob")
			s.ApplyPlayerEffect(p, NewStatusEffectInstance(EffectPoison, poisonTicks, 0))
		}
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundPufferfishSting, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	}
}
