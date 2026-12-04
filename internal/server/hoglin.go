// Hoglin and Zoglin state, wire packet codecs, spawning, zombification,
// combat, death loot, repellents, interaction, and per-tick AI.
package server

import (
	"errors"
	"math"
	"math/rand"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// HoglinState holds per-entity AI, zombification, panic, and combat state for a
// `minecraft:hoglin` or `minecraft:zoglin`.
type HoglinState struct {
	EntityID              int32
	TypeName              string
	Dimension             string
	Baby                  bool
	ImmuneToZombification bool
	TimeInOverworld       int
	CannotBeHunted        bool
	Panicking             bool
	RepellentX            float64
	RepellentZ            float64
	TargetPlayer          *PlayerSession
	TargetMobID           int32
	AttackCooldown        int
	AttackAnimationTicks  int
	RiderEntityIDs        []int32
}

// EncodeHoglinEntityDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating a hoglin's ImmuneToZombification (17) flag for protocol 775.
func EncodeHoglinEntityDataPacket(entityID int32, immuneToZombification bool) []byte {
	w := protocol.NewWriter(12)
	w.VarInt(entityID)
	w.Byte(EntityDataHoglinImmuneZombificationID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(immuneToZombification)
	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeHoglinEntityDataPacket decodes a ClientboundSetEntityDataPacket (0x63)
// produced by EncodeHoglinEntityDataPacket.
func DecodeHoglinEntityDataPacket(data []byte) (entityID int32, immuneToZombification bool, err error) {
	r := protocol.NewReader(data)
	entityID, err = r.VarInt()
	if err != nil {
		return 0, false, err
	}
	idx, err := r.ReadByte()
	if err != nil || idx != EntityDataHoglinImmuneZombificationID {
		return 0, false, errors.New("hoglin: unexpected entity data index")
	}
	ser, err := r.VarInt()
	if err != nil || ser != EntityDataSerializerBool {
		return 0, false, errors.New("hoglin: unexpected entity data serializer")
	}
	immuneToZombification, err = r.Bool()
	if err != nil {
		return 0, false, err
	}
	term, err := r.ReadByte()
	if err != nil || term != 0xFF {
		return 0, false, errors.New("hoglin: missing 0xFF terminator")
	}
	return entityID, immuneToZombification, nil
}

// EncodeZoglinEntityDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating a zoglin's Baby (16) flag for protocol 775.
func EncodeZoglinEntityDataPacket(entityID int32, baby bool) []byte {
	w := protocol.NewWriter(12)
	w.VarInt(entityID)
	w.Byte(EntityDataZoglinIsBabyID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(baby)
	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeZoglinEntityDataPacket decodes a ClientboundSetEntityDataPacket (0x63)
// produced by EncodeZoglinEntityDataPacket.
func DecodeZoglinEntityDataPacket(data []byte) (entityID int32, baby bool, err error) {
	r := protocol.NewReader(data)
	entityID, err = r.VarInt()
	if err != nil {
		return 0, false, err
	}
	idx, err := r.ReadByte()
	if err != nil || idx != EntityDataZoglinIsBabyID {
		return 0, false, errors.New("zoglin: unexpected entity data index")
	}
	ser, err := r.VarInt()
	if err != nil || ser != EntityDataSerializerBool {
		return 0, false, errors.New("zoglin: unexpected entity data serializer")
	}
	baby, err = r.Bool()
	if err != nil {
		return 0, false, err
	}
	term, err := r.ReadByte()
	if err != nil || term != 0xFF {
		return 0, false, errors.New("zoglin: missing 0xFF terminator")
	}
	return entityID, baby, nil
}

// SpawnHoglin spawns a `minecraft:hoglin` (ID 64, 40.0 HP) at (x, y, z) in dimension.
func (s *Server) SpawnHoglin(dimension string, x, y, z float64, baby bool) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	typeID := ResolveEntityTypeID(MobTypeHoglin)
	if typeID < 0 {
		typeID = EntityTypeHoglinID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  MobTypeHoglin,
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
	mem.health = DefaultHoglinMaxHealth
	mem.lastHealth = DefaultHoglinMaxHealth
	if baby {
		mem.ageTicks = BabyMobGrowthTicks
	}
	tr.mu.Unlock()

	nm := s.netherMobs()
	nm.mu.Lock()
	nm.hoglins[id] = &HoglinState{
		EntityID:  id,
		TypeName:  MobTypeHoglin,
		Dimension: normDim,
		Baby:      baby,
	}
	nm.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		if baby {
			s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB, EncodeAgeableMobDataPacket(id, true))
		}
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB, EncodeHoglinEntityDataPacket(id, false))
	}
	return id, nil
}

// SpawnZoglin spawns a `minecraft:zoglin` (ID 149, 40.0 HP) at (x, y, z) in dimension.
func (s *Server) SpawnZoglin(dimension string, x, y, z float64, baby bool) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	typeID := ResolveEntityTypeID(MobTypeZoglin)
	if typeID < 0 {
		typeID = EntityTypeZoglinID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  MobTypeZoglin,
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
	mem.health = DefaultZoglinMaxHealth
	mem.lastHealth = DefaultZoglinMaxHealth
	if baby {
		mem.ageTicks = BabyMobGrowthTicks
	}
	tr.mu.Unlock()

	nm := s.netherMobs()
	nm.mu.Lock()
	nm.hoglins[id] = &HoglinState{
		EntityID:  id,
		TypeName:  MobTypeZoglin,
		Dimension: normDim,
		Baby:      baby,
	}
	nm.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB, EncodeZoglinEntityDataPacket(id, baby))
	}
	return id, nil
}

func (s *Server) ensureHoglinState(entityID int32) *HoglinState {
	if s == nil || entityID <= 0 {
		return nil
	}
	nm := s.netherMobs()
	nm.mu.Lock()
	defer nm.mu.Unlock()
	hs, ok := nm.hoglins[entityID]
	if !ok || hs == nil {
		tName := MobTypeHoglin
		dim := world.DimensionNether
		if s.entities != nil {
			if ent := s.entities.Get(entityID); ent != nil {
				tName = canonicalResourceName(ent.TypeName)
				dim = ent.EffectiveDimension()
			}
		}
		hs = &HoglinState{
			EntityID:  entityID,
			TypeName:  tName,
			Dimension: dim,
		}
		nm.hoglins[entityID] = hs
	}
	return hs
}

// GetHoglinState returns a snapshot of the HoglinState for entityID.
func (s *Server) GetHoglinState(entityID int32) (HoglinState, bool) {
	if s == nil || entityID <= 0 {
		return HoglinState{}, false
	}
	nm := s.netherMobs()
	nm.mu.RLock()
	hs, ok := nm.hoglins[entityID]
	var out HoglinState
	if ok && hs != nil {
		out = *hs
	}
	nm.mu.RUnlock()
	return out, ok && hs != nil
}

// SetHoglinImmuneToZombification sets whether the hoglin with entityID is
// immune to zombification outside the Nether (`DATA_IMMUNE_TO_ZOMBIFICATION`).
func (s *Server) SetHoglinImmuneToZombification(entityID int32, immune bool) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeHoglin {
		return false
	}
	hs := s.ensureHoglinState(entityID)
	nm := s.netherMobs()
	nm.mu.Lock()
	hs.ImmuneToZombification = immune
	if immune {
		hs.TimeInOverworld = 0
	}
	nm.mu.Unlock()

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeHoglinEntityDataPacket(entityID, immune))
	return true
}

// ZombifyHoglin converts a `minecraft:hoglin` into a `minecraft:zoglin` at the
// same position, preserving baby state, yaw/pitch, CustomName, and PersistenceRequired,
// and applying Nausea (`200` ticks).
func (s *Server) ZombifyHoglin(entityID int32) (zoglinID int32, ok bool) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return 0, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeHoglin {
		return 0, false
	}
	hs, _ := s.GetHoglinState(entityID)
	baby := hs.Baby || s.IsMobBaby(entityID)
	dim := ent.EffectiveDimension()
	x, y, z := ent.X, ent.Y, ent.Z
	yaw, pitch := ent.Yaw, ent.Pitch
	cp := ent.ChunkPos()
	customName := s.GetMobCustomName2612(entityID)
	persist := s.IsMobPersistenceRequired2612(entityID)

	nm := s.netherMobs()
	nm.mu.Lock()
	delete(nm.hoglins, entityID)
	nm.mu.Unlock()

	tr := s.entityTracker()
	tr.mu.Lock()
	delete(tr.mobStates, entityID)
	tr.mu.Unlock()

	s.entities.Remove(entityID)
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
		encodeRemoveEntitiesPacket(nil, []int32{entityID}))

	zoglinID, err := s.SpawnZoglin(dim, x, y, z, baby)
	if err != nil || zoglinID <= 0 {
		return 0, false
	}
	s.entities.Update(zoglinID, func(e *world.Entity) {
		e.Yaw = yaw
		e.HeadYaw = yaw
		e.Pitch = pitch
	})
	if customName != "" {
		s.SetMobCustomName2612(zoglinID, customName)
	}
	if persist {
		s.SetMobPersistenceRequired2612(zoglinID, true)
	}
	s.ApplyEntityEffectScaled(zoglinID, NewStatusEffectInstance(EffectNausea, 200, 0), 1.0)
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundHoglinConvertedToZombified, SoundSourceHostile, x, y, z, 1.0, 1.0, 0))
	return zoglinID, true
}

// OnHoglinOrZoglinDamaged handles retaliation or baby-panic when a Hoglin or
// Zoglin takes damage.
func (s *Server) OnHoglinOrZoglinDamaged(entityID int32, attacker *PlayerSession, attackerMobID int32) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return
	}
	hs := s.ensureHoglinState(entityID)
	if hs == nil {
		return
	}
	nm := s.netherMobs()
	nm.mu.Lock()
	hs.TargetPlayer = attacker
	hs.TargetMobID = attackerMobID
	if hs.TypeName == MobTypeHoglin && hs.Baby {
		hs.Panicking = true
	}
	nm.mu.Unlock()
}

// OnHoglinOrZoglinKilled cleans up state when a Hoglin or Zoglin dies and
// triggers `StartPiglinVictoryDance` on any Piglins that were hunting it!
func (s *Server) OnHoglinOrZoglinKilled(entityID int32) {
	if s == nil || entityID <= 0 {
		return
	}
	nm := s.netherMobs()
	nm.mu.Lock()
	delete(nm.hoglins, entityID)
	var celebratingPiglins []int32
	for pid, ps := range nm.piglins {
		if ps != nil && ps.TypeName == MobTypePiglin && ps.AngerMobID == entityID {
			ps.AngerMobID = 0
			ps.AngerTicks = 0
			celebratingPiglins = append(celebratingPiglins, pid)
		}
	}
	nm.mu.Unlock()

	for _, pid := range celebratingPiglins {
		s.StartPiglinVictoryDance(pid)
	}
}

// RollHoglinDeathLoot rolls vanilla 26.1.2 `minecraft:hoglin` death loot:
//   - `2..4` `minecraft:porkchop` (or `minecraft:cooked_porkchop` if `onFire == true`) + `0..lootingLevel`
//   - `0..1` `minecraft:leather` + `0..lootingLevel`
func RollHoglinDeathLoot(rng *rand.Rand, lootingLevel int, onFire bool) []world.ItemStack {
	if lootingLevel < 0 {
		lootingLevel = 0
	}
	porkCount := int32(2)
	leatherCount := int32(1)
	if rng != nil {
		porkCount = int32(2 + rng.Intn(3)) // 2..4
		leatherCount = int32(rng.Intn(2))  // 0..1
		if lootingLevel > 0 {
			porkCount += int32(rng.Intn(lootingLevel + 1))
			leatherCount += int32(rng.Intn(lootingLevel + 1))
		}
	}
	porkItem := "minecraft:porkchop"
	if onFire {
		porkItem = "minecraft:cooked_porkchop"
	}
	var out []world.ItemStack
	if s1 := world.NewNamedItemStack(porkItem, porkCount); !s1.IsEmpty() {
		out = append(out, s1)
	}
	if leatherCount > 0 {
		if s2 := world.NewNamedItemStack("minecraft:leather", leatherCount); !s2.IsEmpty() {
			out = append(out, s2)
		}
	}
	return out
}

// RollZoglinDeathLoot rolls vanilla 26.1.2 `minecraft:zoglin` death loot:
// `1..3` `minecraft:rotten_flesh` (+ `0..lootingLevel`).
func RollZoglinDeathLoot(rng *rand.Rand, lootingLevel int) []world.ItemStack {
	if lootingLevel < 0 {
		lootingLevel = 0
	}
	count := int32(1)
	if rng != nil {
		count = int32(1 + rng.Intn(3)) // 1..3
		if lootingLevel > 0 {
			count += int32(rng.Intn(lootingLevel + 1))
		}
	}
	if s1 := world.NewNamedItemStack("minecraft:rotten_flesh", count); !s1.IsEmpty() {
		return []world.ItemStack{s1}
	}
	return nil
}

// IsHoglinRepellentBlock reports whether blockName repels hoglins in vanilla 26.1.2
// (`minecraft:warped_fungus`, `minecraft:potted_warped_fungus`,
// `minecraft:nether_portal`, `minecraft:respawn_anchor`).
func IsHoglinRepellentBlock(blockName string) bool {
	switch canonicalResourceName(blockName) {
	case "minecraft:warped_fungus", "minecraft:potted_warped_fungus",
		"minecraft:nether_portal", "minecraft:respawn_anchor":
		return true
	default:
		return false
	}
}

// HasHoglinRepellentNear implements `HoglinSpecificSensor.findNearestRepellent`
// (`BlockPos.findClosestMatch(blockPosition(), 8, 4, state -> state.is(HOGLIN_REPELLENTS))`),
// checking `#minecraft:hoglin_repellents` (`warped_fungus`, `potted_warped_fungus`,
// `nether_portal`, `respawn_anchor`) within `[-radius..+radius] x [-4..+4] x [-radius..+radius]`.
func (s *Server) HasHoglinRepellentNear(dimension string, x, y, z float64, radius int) (rx, ry, rz float64, found bool) {
	if s == nil {
		return 0, 0, 0, false
	}
	if radius <= 0 {
		radius = HoglinRepellentRadius
	}
	normDim := world.NormalizeDimension(dimension)
	cache := s.DimensionChunks(normDim)
	bestDistSq := 1e18

	if cache != nil {
		cx, cy, cz := int(math.Floor(x)), int(math.Floor(y)), int(math.Floor(z))
		for dy := -HoglinRepellentRangeV2612; dy <= HoglinRepellentRangeV2612; dy++ {
			by := cy + dy
			if by < world.MinY || by >= world.MinY+world.WorldHeight {
				continue
			}
			for dx := -radius; dx <= radius; dx++ {
				bx := cx + dx
				for dz := -radius; dz <= radius; dz++ {
					bz := cz + dz
					if !IsHoglinRepellentBlock(world.BlockName(cache.GetBlock(bx, by, bz))) {
						continue
					}
					fx, fy, fz := float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5
					dSq := (fx-x)*(fx-x) + (fy-y)*(fy-y) + (fz-z)*(fz-z)
					if dSq < bestDistSq {
						bestDistSq = dSq
						rx, ry, rz = fx, fy, fz
						found = true
					}
				}
			}
		}
	}
	return rx, ry, rz, found
}

// InteractWithHoglin handles feeding a `minecraft:hoglin` with
// `minecraft:crimson_fungus` to breed or accelerate baby growth (only when not
// panicking from a nearby repellent), setting `PersistenceRequired` per `Hoglin.mobInteract`.
func (s *Server) InteractWithHoglin(session *PlayerSession, entityID int32, rng *rand.Rand) (handled bool, offspringID int32) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return false, 0
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeHoglin {
		return false, 0
	}
	held := session.HeldItem()
	if held.IsEmpty() || canonicalResourceName(held.ResolvedID()) != "minecraft:crimson_fungus" {
		return false, 0
	}
	if _, _, _, repelled := s.HasHoglinRepellentNear(ent.EffectiveDimension(), ent.X, ent.Y, ent.Z, HoglinRepellentRadius); repelled {
		return false, 0
	}
	if s.IsMobBaby(entityID) {
		fed, _ := s.FeedBabyMob(session, entityID, "minecraft:crimson_fungus")
		if fed {
			s.SetMobPersistenceRequired2612(entityID, true)
		}
		return fed, 0
	}
	if s.MobBreedCooldown(entityID) <= 0 && s.MobInLoveTicks(entityID) <= 0 {
		consumeOneHeldItemInSurvival(session)
		s.SetMobPersistenceRequired2612(entityID, true)
		s.SetMobInLove(entityID, AnimalLoveDurationTicks, session)
		offspringID, _ = s.TryBreedMobWithNearbyMate(entityID, AnimalBreedRange, rng)
		if offspringID > 0 {
			s.SetMobPersistenceRequired2612(offspringID, true)
		}
		return true, offspringID
	}
	return false, 0
}

func (s *Server) tickSingleHoglinOrZoglin(entityID int32, rng *rand.Rand) {
	ent := s.entities.Get(entityID)
	nm := s.netherMobs()
	nm.mu.Lock()
	hs, ok := nm.hoglins[entityID]
	if !ok || hs == nil || ent == nil {
		delete(nm.hoglins, entityID)
		nm.mu.Unlock()
		return
	}
	if hs.AttackCooldown > 0 {
		hs.AttackCooldown--
	}
	if hs.AttackAnimationTicks > 0 {
		hs.AttackAnimationTicks--
	}

	dim := ent.EffectiveDimension()
	hs.Dimension = dim

	// 1. Hoglin zombification into Zoglin outside `piglinSafe` dimensions after 300 ticks (15s).
	if hs.TypeName == MobTypeHoglin && !IsDimensionPiglinSafe2612(dim) && !hs.ImmuneToZombification {
		hs.TimeInOverworld++
		if hs.TimeInOverworld >= HoglinZombificationTicks {
			nm.mu.Unlock()
			s.ZombifyHoglin(entityID)
			return
		}
	} else {
		hs.TimeInOverworld = 0
	}
	snap := *hs
	nm.mu.Unlock()

	cache := s.DimensionChunks(dim)
	feetY := int(math.Floor(ent.Y + 0.01))

	// 2. Hoglin panic / retreat from `#hoglin_repellents` (`warped_fungus`, `potted_warped_fungus`,
	//    `nether_portal`, `respawn_anchor`) within 8x4x8 (`HoglinSpecificSensor`).
	if snap.TypeName == MobTypeHoglin {
		if rx, _, rz, repelled := s.HasHoglinRepellentNear(dim, ent.X, ent.Y, ent.Z, HoglinRepellentRadius); repelled {
			nm.mu.Lock()
			hs.Panicking = true
			hs.TargetPlayer = nil
			hs.TargetMobID = 0
			hs.RepellentX = rx
			hs.RepellentZ = rz
			nm.mu.Unlock()

			awayX := ent.X - rx
			awayZ := ent.Z - rz
			dist := math.Hypot(awayX, awayZ)
			if dist < 1e-4 {
				awayX = 1.0
				dist = 1.0
			}
			goalX := ent.X + (awayX/dist)*4.0
			goalZ := ent.Z + (awayZ/dist)*4.0
			s.stepEntityTowardPoint(ent, cache, feetY, goalX, ent.Y, goalZ, HoglinRetreatSpeed, 0.2)
			return
		}
		nm.mu.Lock()
		hs.Panicking = false
		nm.mu.Unlock()

		// `HoglinAi.findNearestValidAttackTarget`: breeding Hoglins do not acquire attack targets.
		if s.MobInLoveTicks(entityID) > 0 {
			return
		}
	}

	eyeH := 1.19
	if snap.Baby {
		eyeH = 0.60
	}

	// 3. Target selection (`Zoglin`: closest attackable non-creeper, non-zoglin living mob OR player;
	//    `Hoglin`: closest survival/adventure player within 16 blocks with LOS).
	bestDistSq := 256.0 + 1.0
	var bestPlayer *PlayerSession
	var bestMob *world.Entity

	for _, p := range s.onlinePlayersSnapshot() {
		if p == nil || p.IsDead() {
			continue
		}
		pSnap := p.Snapshot()
		if pSnap.GameMode == GameModeCreative || pSnap.GameMode == GameModeSpectator || world.NormalizeDimension(pSnap.Dimension) != dim {
			continue
		}
		dx := pSnap.X - ent.X
		dy := pSnap.Y - ent.Y
		dz := pSnap.Z - ent.Z
		dSq := dx*dx + dy*dy + dz*dz
		if dSq <= 256.0 && dSq < bestDistSq &&
			(snap.TargetPlayer == p || hasColliderLineOfSight2612(cache, ent.X, ent.Y+eyeH, ent.Z, pSnap.X, pSnap.Y+1.62, pSnap.Z)) {
			bestDistSq = dSq
			bestPlayer = p
			bestMob = nil
		}
	}

	if snap.TypeName == MobTypeZoglin {
		allEnts := s.entities.AppendAll(nil)
		for i := range allEnts {
			other := &allEnts[i]
			if other.ID == entityID || other.EffectiveDimension() != dim || !IsValidZoglinAttackTargetEntity2612(other) {
				continue
			}
			dx := other.X - ent.X
			dy := other.Y - ent.Y
			dz := other.Z - ent.Z
			dSq := dx*dx + dy*dy + dz*dz
			if dSq <= 256.0 && dSq < bestDistSq &&
				(snap.TargetMobID == other.ID || hasColliderLineOfSight2612(cache, ent.X, ent.Y+eyeH, ent.Z, other.X, other.Y+0.9, other.Z)) {
				bestDistSq = dSq
				cpMob := *other
				bestMob = &cpMob
				bestPlayer = nil
			}
		}
	}

	chaseSpeed := HoglinChaseSpeed
	atkSound := SoundHoglinAttack
	if snap.TypeName == MobTypeZoglin {
		chaseSpeed = ZoglinChaseSpeed
		atkSound = SoundZoglinAttack
	}
	meleeCD := HoglinAdultMeleeCooldown2612
	if snap.Baby {
		meleeCD = HoglinBabyMeleeCooldown2612
	}

	if bestMob != nil {
		s.stepEntityTowardPoint(ent, cache, feetY, bestMob.X, bestMob.Y, bestMob.Z, chaseSpeed, 1.3)
		curEnt := s.entities.Get(entityID)
		if curEnt == nil {
			return
		}
		dx := bestMob.X - curEnt.X
		dy := bestMob.Y - curEnt.Y
		dz := bestMob.Z - curEnt.Z
		if dx*dx+dy*dy+dz*dz <= 4.5 && snap.AttackCooldown <= 0 {
			nm.mu.Lock()
			hs.AttackCooldown = meleeCD
			hs.AttackAnimationTicks = HoglinAttackAnimDuration2612
			nm.mu.Unlock()

			cp := curEnt.ChunkPos()
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayEntityEvent,
				EncodeEntityEventPacket(entityID, EntityEventHoglinZoglinAttack2612))
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
				EncodeSoundPacket(atkSound, SoundSourceHostile, curEnt.X, curEnt.Y, curEnt.Z, 1.0, 1.0, 0))

			dmg := RollHoglinBaseAttackDamage2612(ZoglinAttackDamage, snap.Baby, rng)
			kbRes := MobKnockbackResistance2612(bestMob.TypeName)
			killed := s.applyDamageToMob(bestMob, dmg, nil, 0, false, false)
			if !killed {
				baseKB := BaseKnockbackStrength * (1.0 - kbRes)
				var bvx, bvy, bvz float64
				if baseKB > 0 {
					bvx, bvy, bvz = ComputeKnockback(curEnt.X, curEnt.Z, 0, bestMob.X, bestMob.Z, baseKB)
				}
				tvx, tvy, tvz, thrown := ComputeHoglinThrowImpulse2612(
					curEnt.X, curEnt.Z, bestMob.X, bestMob.Z, HoglinBaseAttackKnockback2612, kbRes, snap.Baby, rng,
				)
				if baseKB > 0 || thrown {
					fvx, fvy, fvz := bvx+tvx, bvy+tvy, bvz+tvz
					s.entities.Update(bestMob.ID, func(e *world.Entity) {
						e.VelocityX = clampVelocityShort(fvx)
						e.VelocityY = clampVelocityShort(fvy)
						e.VelocityZ = clampVelocityShort(fvz)
						if fvy > 0 {
							e.OnGround = false
						}
					})
					mcp := bestMob.ChunkPos()
					s.BroadcastDimensionChunk(dim, mcp.X, mcp.Z, protocol.PlaySetEntityMotion,
						EncodeSetEntityMotionPacket(bestMob.ID, fvx, fvy, fvz))
				}
			}
		}
		return
	}

	if bestPlayer != nil {
		pSnap := bestPlayer.Snapshot()
		s.stepEntityTowardPoint(ent, cache, feetY, pSnap.X, pSnap.Y, pSnap.Z, chaseSpeed, 1.3)
		curEnt := s.entities.Get(entityID)
		if curEnt == nil {
			return
		}
		dx := pSnap.X - curEnt.X
		dy := pSnap.Y - curEnt.Y
		dz := pSnap.Z - curEnt.Z
		if dx*dx+dy*dy+dz*dz <= 4.5 && snap.AttackCooldown <= 0 {
			nm.mu.Lock()
			hs.AttackCooldown = meleeCD
			hs.AttackAnimationTicks = HoglinAttackAnimDuration2612
			nm.mu.Unlock()

			cp := curEnt.ChunkPos()
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayEntityEvent,
				EncodeEntityEventPacket(entityID, EntityEventHoglinZoglinAttack2612))
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
				EncodeSoundPacket(atkSound, SoundSourceHostile, curEnt.X, curEnt.Y, curEnt.Z, 1.0, 1.0, 0))

			dmg := RollHoglinBaseAttackDamage2612(HoglinAttackDamage, snap.Baby, rng)
			dealt := s.AttackPlayerFromMob(entityID, snap.TypeName, curEnt.X, curEnt.Z, bestPlayer, dmg)
			if dealt > 0 && !snap.Baby && bestPlayer.send != nil {
				kbRes := s.PlayerKnockbackResistance(bestPlayer)
				tvx, tvy, tvz, thrown := ComputeHoglinThrowImpulse2612(
					curEnt.X, curEnt.Z, pSnap.X, pSnap.Z, HoglinBaseAttackKnockback2612, kbRes, false, rng,
				)
				if thrown {
					baseKB := BaseKnockbackStrength * (1.0 - kbRes)
					bvx, bvy, bvz := ComputeKnockback(curEnt.X, curEnt.Z, 0, pSnap.X, pSnap.Z, baseKB)
					_ = bestPlayer.send(protocol.PlaySetEntityMotion,
						EncodeSetEntityMotionPacket(bestPlayer.EntityID, bvx+tvx, bvy+tvy, bvz+tvz))
				}
			}
		}
	}
}
