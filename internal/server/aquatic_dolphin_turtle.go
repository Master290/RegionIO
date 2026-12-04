package server

import (
	"errors"
	"math"
	"math/rand"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// ============================================================================
// 1. DOLPHINS (minecraft:dolphin)
// ============================================================================

// SpawnDolphin spawns a `minecraft:dolphin` at `(x, y, z)` in `dimension` with
// full air supply (4800 ticks) and moistness (2400 ticks).
func (s *Server) SpawnDolphin(dimension string, x, y, z float64) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	id := s.entities.Add(&world.Entity{
		TypeID:    ResolveEntityTypeID(MobTypeDolphin),
		TypeName:  MobTypeDolphin,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  false,
	})
	s.SetMobHealth(id, DefaultDolphinMaxHealth)

	mgr := s.aquaticManager()
	mgr.mu.Lock()
	mgr.dolphins[id] = &DolphinBehaviorState{
		EntityID:       id,
		AirSupplyTicks: DolphinMaxAirSupplyTicks,
		MoistnessTicks: DolphinMaxMoistnessTicks,
	}
	mgr.mu.Unlock()

	ent := s.entities.Get(id)
	if ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
	}
	return id, nil
}

// GetDolphinState returns a snapshot of the DolphinBehaviorState for entityID.
func (s *Server) GetDolphinState(entityID int32) (DolphinBehaviorState, bool) {
	if s == nil {
		return DolphinBehaviorState{}, false
	}
	mgr := s.aquaticManager()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	st, ok := mgr.dolphins[entityID]
	if !ok || st == nil {
		return DolphinBehaviorState{}, false
	}
	return *st, true
}

// SetDolphinTreasureTarget configures the target buried treasure / shipwreck /
// ocean ruin coordinates that a fed dolphin escorts players toward.
func (s *Server) SetDolphinTreasureTarget(entityID int32, tx, ty, tz int) bool {
	if s == nil {
		return false
	}
	mgr := s.aquaticManager()
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	st := mgr.dolphins[entityID]
	if st == nil {
		return false
	}
	st.TreasureX = tx
	st.TreasureY = ty
	st.TreasureZ = tz
	st.HasTreasurePos = true
	return true
}

// SetDolphinAirAndMoistness sets a dolphin's current air supply and moistness
// ticks (used by tests and NBT restore).
func (s *Server) SetDolphinAirAndMoistness(entityID int32, airTicks, moistnessTicks int) bool {
	if s == nil {
		return false
	}
	mgr := s.aquaticManager()
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	st := mgr.dolphins[entityID]
	if st == nil {
		return false
	}
	st.AirSupplyTicks = airTicks
	st.MoistnessTicks = moistnessTicks
	return true
}

// InteractWithDolphin handles feeding a `minecraft:dolphin` raw fish
// (`minecraft:cod` or `minecraft:salmon`), setting `GotFish = true` and
// `CanFindTreasure = true`, selecting a treasure/shipwreck escort target if not
// already set, and granting `EffectDolphinsGrace` to the player.
func (s *Server) InteractWithDolphin(session *PlayerSession, entityID int32) (fed bool) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeDolphin {
		return false
	}
	held := session.HeldItem()
	if held.IsEmpty() || !IsDolphinFoodItem(held.ResolvedID()) {
		return false
	}

	mgr := s.aquaticManager()
	mgr.mu.Lock()
	st := mgr.dolphins[entityID]
	if st == nil {
		st = &DolphinBehaviorState{
			EntityID:       entityID,
			AirSupplyTicks: DolphinMaxAirSupplyTicks,
			MoistnessTicks: DolphinMaxMoistnessTicks,
		}
		mgr.dolphins[entityID] = st
	}
	st.GotFish = true
	st.CanFindTreasure = true
	if !st.HasTreasurePos {
		// Default nearest shipwreck/buried treasure target along chunk grid if none set.
		bx := (int(math.Floor(ent.X))>>4)*16 + 9
		bz := (int(math.Floor(ent.Z))>>4)*16 + 64
		st.TreasureX = bx
		st.TreasureY = int(math.Floor(ent.Y))
		st.TreasureZ = bz
		st.HasTreasurePos = true
	}
	mgr.mu.Unlock()

	consumeOneHeldItemInSurvival(session)
	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundDolphinEat, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayEntityEvent,
		EncodeEntityEventPacket(entityID, EntityEventVillagerHappy))

	// Grant Dolphin's Grace immediately to the feeding player.
	s.ApplyPlayerEffect(session, NewStatusEffectInstance(EffectDolphinsGrace, DolphinGraceDurationTicks, 0))
	return true
}

// TryDolphinPlayWithItem checks for floating/submerged item entities within
// `DolphinPlayItemRange` of dolphin `entityID` and nudges/tosses one with a
// velocity impulse (`SoundDolphinPlay`).
func (s *Server) TryDolphinPlayWithItem(entityID int32, rng *rand.Rand) (itemEntityID int32, played bool) {
	if s == nil || s.entities == nil {
		return 0, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeDolphin {
		return 0, false
	}
	mgr := s.aquaticManager()
	mgr.mu.Lock()
	st := mgr.dolphins[entityID]
	if st == nil || st.PlayItemCooldown > 0 {
		mgr.mu.Unlock()
		return 0, false
	}
	mgr.mu.Unlock()

	dim := ent.EffectiveDimension()
	maxDistSq := DolphinPlayItemRange * DolphinPlayItemRange
	allEnts := s.entities.AppendAll(nil)
	for i := range allEnts {
		it := &allEnts[i]
		if !it.IsItem() || it.EffectiveDimension() != dim {
			continue
		}
		dx := it.X - ent.X
		dy := it.Y - ent.Y
		dz := it.Z - ent.Z
		if dx*dx+dy*dy+dz*dz > maxDistSq {
			continue
		}
		// Compute a playful toss velocity away from the dolphin and slightly upward.
		yawRad := float64(ent.Yaw) * (math.Pi / 180.0)
		vx := -math.Sin(yawRad) * 0.25
		vy := 0.22
		vz := math.Cos(yawRad) * 0.25
		if rng != nil {
			vx += (rng.Float64() - 0.5) * 0.1
			vz += (rng.Float64() - 0.5) * 0.1
		}
		s.entities.Update(it.ID, func(e *world.Entity) {
			e.VelocityX = clampVelocityShort(vx)
			e.VelocityY = clampVelocityShort(vy)
			e.VelocityZ = clampVelocityShort(vz)
			e.X += vx
			e.Y += vy
			e.Z += vz
			e.PickupDelay = 40
		})
		mgr.mu.Lock()
		if st := mgr.dolphins[entityID]; st != nil {
			st.PlayItemCooldown = DolphinPlayItemCooldownTicks
		}
		mgr.mu.Unlock()

		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundDolphinPlay, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEntityMotion,
			EncodeSetEntityMotionPacket(it.ID, vx, vy, vz))
		return it.ID, true
	}
	return 0, false
}

func (s *Server) tickDolphins(rng *rand.Rand) {
	mgr := s.aquaticManager()
	mgr.mu.RLock()
	if len(mgr.dolphins) == 0 {
		mgr.mu.RUnlock()
		return
	}
	ids := make([]int32, 0, len(mgr.dolphins))
	for id := range mgr.dolphins {
		ids = append(ids, id)
	}
	mgr.mu.RUnlock()

	for _, id := range ids {
		ent := s.entities.Get(id)
		if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeDolphin {
			mgr.mu.Lock()
			delete(mgr.dolphins, id)
			mgr.mu.Unlock()
			continue
		}
		dim := ent.EffectiveDimension()
		inWater := s.isEntityInWater(dim, ent.X, ent.Y, ent.Z)
		eyesSubmerged := s.isEntityEyesUnderWater(dim, ent.X, ent.Y, ent.Z, 0.3)

		mgr.mu.Lock()
		st := mgr.dolphins[id]
		if st == nil {
			mgr.mu.Unlock()
			continue
		}
		if st.PlayItemCooldown > 0 {
			st.PlayItemCooldown--
		}
		// Moistness: replenished in water, decreases on land (dries out at <= 0).
		if inWater {
			st.MoistnessTicks = DolphinMaxMoistnessTicks
		} else {
			st.MoistnessTicks--
		}
		// AirSupply: decreases when eyes are submerged in water without air above, replenishes in air.
		if eyesSubmerged {
			st.AirSupplyTicks--
		} else {
			st.AirSupplyTicks = DolphinMaxAirSupplyTicks
		}
		moistness := st.MoistnessTicks
		airSupply := st.AirSupplyTicks
		canEscort := st.GotFish && st.CanFindTreasure && st.HasTreasurePos
		tx, ty, tz := st.TreasureX, st.TreasureY, st.TreasureZ
		canPlay := inWater && st.PlayItemCooldown == 0
		mgr.mu.Unlock()

		// Dry-out damage on land every 20 ticks once Moistness <= 0.
		if moistness <= 0 && (-moistness)%20 == 0 {
			s.applyDamageToMob(ent, 1.0, nil, 0, false, false)
			if s.entities.Get(id) == nil {
				continue
			}
		}
		// Drowning damage if stuck underwater with AirSupply <= -20.
		if airSupply <= -20 {
			mgr.mu.Lock()
			if st := mgr.dolphins[id]; st != nil {
				st.AirSupplyTicks = 0
			}
			mgr.mu.Unlock()
			s.applyDamageToMob(ent, 2.0, nil, 0, false, false)
			if s.entities.Get(id) == nil {
				continue
			}
		}

		if inWater {
			// Grant Dolphin's Grace to nearby sprinting/swimming players in water.
			graceRangeSq := DolphinGraceRange * DolphinGraceRange
			for _, p := range s.onlinePlayersSnapshot() {
				if p == nil || p.IsDead() {
					continue
				}
				snap := p.Snapshot()
				if world.NormalizeDimension(snap.Dimension) != dim {
					continue
				}
				if snap.GameMode == GameModeSpectator {
					continue
				}
				dx := snap.X - ent.X
				dy := snap.Y - ent.Y
				dz := snap.Z - ent.Z
				if dx*dx+dy*dy+dz*dz <= graceRangeSq && (p.IsSprinting() || s.isEntityInWater(dim, snap.X, snap.Y, snap.Z)) {
					s.ApplyPlayerEffect(p, NewStatusEffectInstance(EffectDolphinsGrace, DolphinGraceDurationTicks, 0))
				}
			}

			// Escort toward treasure if fed raw fish.
			if canEscort {
				dx := (float64(tx) + 0.5) - ent.X
				dz := (float64(tz) + 0.5) - ent.Z
				dist := math.Hypot(dx, dz)
				if dist > DolphinTreasureStopDist {
					stepX := (dx / dist) * DolphinSwimSpeed
					stepZ := (dz / dist) * DolphinSwimSpeed
					yaw := yawToward(dx, dz)
					s.entities.Update(id, func(e *world.Entity) {
						e.X += stepX
						e.Z += stepZ
						e.Yaw = yaw
						e.HeadYaw = yaw
						e.VelocityX = clampVelocityShort(stepX)
						e.VelocityZ = clampVelocityShort(stepZ)
					})
				} else {
					mgr.mu.Lock()
					if st := mgr.dolphins[id]; st != nil {
						st.GotFish = false
						st.CanFindTreasure = false
					}
					mgr.mu.Unlock()
					_ = ty
				}
			} else if canPlay {
				_, _ = s.TryDolphinPlayWithItem(id, rng)
			}
		}
	}
}

// ============================================================================
// 2. TURTLES (minecraft:turtle) & TURTLE EGGS
// ============================================================================

// SpawnTurtle spawns a `minecraft:turtle` at `(x, y, z)` in `dimension` and
// records its initial `HomePos` (`floor(x), floor(y), floor(z)`).
func (s *Server) SpawnTurtle(dimension string, x, y, z float64, isBaby bool) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	id := s.entities.Add(&world.Entity{
		TypeID:    ResolveEntityTypeID(MobTypeTurtle),
		TypeName:  MobTypeTurtle,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  true,
	})
	s.SetMobHealth(id, DefaultTurtleMaxHealth)

	hx := int(math.Floor(x))
	hy := int(math.Floor(y))
	hz := int(math.Floor(z))
	mgr := s.aquaticManager()
	mgr.mu.Lock()
	mgr.turtles[id] = &TurtleBehaviorState{
		EntityID: id,
		HomeX:    hx,
		HomeY:    hy,
		HomeZ:    hz,
		IsBaby:   isBaby,
	}
	mgr.mu.Unlock()

	if isBaby {
		s.SetMobAge(id, BabyMobGrowthTicks)
	}
	ent := s.entities.Get(id)
	if ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
	}
	return id, nil
}

// GetTurtleState returns a snapshot of the TurtleBehaviorState for entityID.
func (s *Server) GetTurtleState(entityID int32) (TurtleBehaviorState, bool) {
	if s == nil {
		return TurtleBehaviorState{}, false
	}
	mgr := s.aquaticManager()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	st, ok := mgr.turtles[entityID]
	if !ok || st == nil {
		return TurtleBehaviorState{}, false
	}
	return *st, true
}

// SetTurtleHomePos updates the home beach block coordinates for turtle entityID.
func (s *Server) SetTurtleHomePos(entityID int32, hx, hy, hz int) bool {
	if s == nil {
		return false
	}
	mgr := s.aquaticManager()
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	st := mgr.turtles[entityID]
	if st == nil {
		return false
	}
	st.HomeX = hx
	st.HomeY = hy
	st.HomeZ = hz
	return true
}

// SetTurtleHasEgg marks turtle entityID as carrying fertilized eggs (`HasEgg`)
// so it travels back to its `HomePos` beach to dig and lay eggs.
func (s *Server) SetTurtleHasEgg(entityID int32, hasEgg bool) bool {
	if s == nil {
		return false
	}
	mgr := s.aquaticManager()
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	st := mgr.turtles[entityID]
	if st == nil {
		return false
	}
	st.HasEgg = hasEgg
	st.TravellingHome = hasEgg
	if !hasEgg {
		st.LayingEgg = false
		st.LayEggCounter = 0
	}
	return true
}

// SetTurtleEggPlaceHook registers an optional block-layer hook (for Agent C)
// called when a turtle finishes digging on sand and lays 1..4 turtle eggs.
func (s *Server) SetTurtleEggPlaceHook(hook TurtleEggPlaceHook) {
	if s == nil {
		return
	}
	mgr := s.aquaticManager()
	mgr.mu.Lock()
	mgr.turtleEggHook = hook
	mgr.mu.Unlock()
}

// InteractWithTurtle handles feeding `minecraft:seagrass` to a turtle:
//   - If baby (`IsMobBaby(entityID)`), accelerates remaining baby growth by 10%.
//   - If adult and not carrying eggs (`!HasEgg`), places the turtle into love mode
//     and mates with a nearby adult turtle in love (setting `HasEgg = true` on
//     one parent rather than spawning an immediate baby).
func (s *Server) InteractWithTurtle(session *PlayerSession, entityID int32, rng *rand.Rand) (handled bool, hasEggNow bool) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return false, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeTurtle {
		return false, false
	}
	held := session.HeldItem()
	if held.IsEmpty() || !IsTurtleBreedingFoodItem(held.ResolvedID()) {
		return false, false
	}
	if s.IsMobBaby(entityID) {
		fed, newAge := s.FeedBabyMob(session, entityID, held.ResolvedID())
		if fed && newAge >= 0 {
			s.OnBabyTurtleGrownUp(entityID)
		}
		return fed, false
	}

	mgr := s.aquaticManager()
	mgr.mu.RLock()
	st := mgr.turtles[entityID]
	alreadyHasEgg := st != nil && st.HasEgg
	mgr.mu.RUnlock()
	if alreadyHasEgg || s.MobInLoveTicks(entityID) > 0 || s.MobBreedCooldown(entityID) > 0 {
		return false, alreadyHasEgg
	}

	if !s.SetMobInLove(entityID, AnimalLoveDurationTicks, session) {
		return false, false
	}
	consumeOneHeldItemInSurvival(session)
	pregnantID, mated := s.TryMateTurtles(entityID, AnimalBreedRange, rng)
	return true, mated && pregnantID != 0
}

// TryMateTurtles checks if adult turtle `entityID` (in love) has a nearby mate
// in love within `maxDist`; if so, instead of spawning an immediate baby, sets
// `HasEgg = true` on one parent, spawns 1..7 XP orbs, and grants
// `minecraft:husbandry/breed_an_animal`.
func (s *Server) TryMateTurtles(entityID int32, maxDist float64, rng *rand.Rand) (pregnantTurtleID int32, mated bool) {
	if s == nil || s.entities == nil {
		return 0, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeTurtle {
		return 0, false
	}
	dim := ent.EffectiveDimension()
	maxDistSq := maxDist * maxDist

	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStates[entityID]
	if mem == nil || mem.ageTicks < 0 || mem.inLoveTicks <= 0 || mem.breedCooldown > 0 {
		tr.mu.Unlock()
		return 0, false
	}

	var mateEnt *world.Entity
	var causePlayer *PlayerSession
	allEnts := s.entities.AppendAll(nil)
	for i := range allEnts {
		other := &allEnts[i]
		if other.ID == entityID || other.EffectiveDimension() != dim || canonicalResourceName(other.TypeName) != MobTypeTurtle {
			continue
		}
		dx := other.X - ent.X
		dy := other.Y - ent.Y
		dz := other.Z - ent.Z
		if dx*dx+dy*dy+dz*dz > maxDistSq {
			continue
		}
		otherMem := tr.mobStates[other.ID]
		if otherMem == nil || otherMem.ageTicks < 0 || otherMem.inLoveTicks <= 0 || otherMem.breedCooldown > 0 {
			continue
		}
		mateEnt = other
		causePlayer = mem.loveCause
		if causePlayer == nil {
			causePlayer = otherMem.loveCause
		}
		mem.inLoveTicks = 0
		mem.breedCooldown = AnimalBreedCooldownTicks
		mem.loveCause = nil
		otherMem.inLoveTicks = 0
		otherMem.breedCooldown = AnimalBreedCooldownTicks
		otherMem.loveCause = nil
		break
	}
	tr.mu.Unlock()

	if mateEnt == nil {
		return 0, false
	}

	s.SetTurtleHasEgg(entityID, true)
	xp := int32(BreedingMinXP)
	if rng != nil {
		xp += int32(rng.Intn(BreedingMaxXP - BreedingMinXP + 1))
	} else {
		xp = 4
	}
	s.SpawnExperienceOrbsInDimension(dim, ent.X, ent.Y+0.25, ent.Z, xp)
	if causePlayer != nil {
		s.GrantCriterion(causePlayer, "minecraft:husbandry/breed_an_animal", "bred")
	}
	return entityID, true
}

// isSandBeachBelow reports whether the block below `(bx, by, bz)` is sand
// (`minecraft:sand`, `minecraft:red_sand`, or `minecraft:suspicious_sand`).
func isSandBeachBlockName(blockName string) bool {
	switch canonicalResourceName(blockName) {
	case "minecraft:sand", "minecraft:red_sand", "minecraft:suspicious_sand":
		return true
	default:
		return false
	}
}

// TryLayTurtleEggsAt places `1..4` `minecraft:turtle_egg` blocks at `(bx, by, bz)`
// in `dimension` when a pregnant turtle finishes digging on its home sand beach.
func (s *Server) TryLayTurtleEggsAt(entityID int32, dimension string, bx, by, bz int, rng *rand.Rand) (eggCount int, laid bool) {
	if s == nil {
		return 0, false
	}
	eggCount = 1
	if rng != nil {
		eggCount = 1 + rng.Intn(TurtleMaxEggsPerBlock) // 1..4 eggs
	}
	normDim := world.NormalizeDimension(dimension)

	mgr := s.aquaticManager()
	mgr.mu.Lock()
	if st := mgr.turtles[entityID]; st != nil {
		st.HasEgg = false
		st.TravellingHome = false
		st.LayingEgg = false
		st.LayEggCounter = 0
	}
	hook := mgr.turtleEggHook
	mgr.mu.Unlock()

	if hook != nil {
		_ = hook(normDim, bx, by, bz, eggCount)
	} else if cache := s.DimensionChunks(normDim); cache != nil {
		props := map[string]string{
			"eggs":  itoaSmall(eggCount),
			"hatch": "0",
		}
		if st, ok := world.BlockStateByName(TurtleEggBlockName, props); ok {
			cache.SetBlock(bx, by, bz, st)
			s.broadcastMobBlockUpdate(normDim, bx, by, bz, st)
		} else if defSt, ok := world.BlockStateIDByProperties(TurtleEggBlockName, nil); ok && defSt != world.StateAir {
			cache.SetBlock(bx, by, bz, defSt)
			s.broadcastMobBlockUpdate(normDim, bx, by, bz, defSt)
		}
	}

	cx := int32(bx >> 4)
	cz := int32(bz >> 4)
	s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundTurtleLayEgg, SoundSourceBlocks, float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, 1.0, 1.0, 0))
	return eggCount, true
}

func itoaSmall(n int) string {
	switch n {
	case 0:
		return "0"
	case 1:
		return "1"
	case 2:
		return "2"
	case 3:
		return "3"
	case 4:
		return "4"
	default:
		return "1"
	}
}

// StepTurtleEggIncubationAt advances the incubation stage (`hatch = 0..2`) of a
// `minecraft:turtle_egg` block at `(x, y, z)` in `dimension` when sited on sand
// (`minecraft:sand` / `minecraft:red_sand`). When `hatch == 2` completes, it
// spawns `eggCount` (`1..4`) baby turtles with `HomePos = (x, y, z)` and returns
// `hatched = true`.
//
// In vanilla 26.1.2, turtle eggs only crack/hatch on sand, and hatch much faster
// during late night (`dayTime` in `[21600, 22550]`).
func (s *Server) StepTurtleEggIncubationAt(dimension string, x, y, z int, currentHatch, eggCount int, forceAdvance bool, rng *rand.Rand) (newHatch int, hatchedIDs []int32, hatched bool) {
	if s == nil {
		return currentHatch, nil, false
	}
	normDim := world.NormalizeDimension(dimension)
	cache := s.DimensionChunks(normDim)
	if cache != nil && !forceAdvance {
		belowName := world.BlockName(cache.GetBlock(x, y-1, z))
		if !isSandBeachBlockName(belowName) {
			return currentHatch, nil, false
		}
		inNightWindow := s.IsNight()
		if !inNightWindow && rng != nil && rng.Intn(500) != 0 {
			return currentHatch, nil, false
		}
	}

	if eggCount < 1 {
		eggCount = 1
	} else if eggCount > TurtleMaxEggsPerBlock {
		eggCount = TurtleMaxEggsPerBlock
	}

	cx := int32(x >> 4)
	cz := int32(z >> 4)
	if currentHatch < TurtleEggMaxHatchStage {
		newHatch = currentHatch + 1
		if cache != nil {
			props := map[string]string{
				"eggs":  itoaSmall(eggCount),
				"hatch": itoaSmall(newHatch),
			}
			if st, ok := world.BlockStateByName(TurtleEggBlockName, props); ok {
				cache.SetBlock(x, y, z, st)
				s.broadcastMobBlockUpdate(normDim, x, y, z, st)
			}
		}
		s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket(SoundTurtleEggCrack, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 0.7, 0.9, 0))
		return newHatch, nil, false
	}

	// Hatch stage 2 -> hatch 1..4 baby turtles and clear the egg block!
	if cache != nil {
		cache.SetBlock(x, y, z, world.StateAir)
		s.broadcastMobBlockUpdate(normDim, x, y, z, world.StateAir)
	}
	s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundTurtleEggHatch, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 0.7, 1.0, 0))

	for i := 0; i < eggCount; i++ {
		offsetX := float64(x) + 0.3 + float64(i)*0.15
		offsetZ := float64(z) + 0.5
		tid, err := s.SpawnTurtle(normDim, offsetX, float64(y), offsetZ, true)
		if err == nil && tid != 0 {
			s.SetTurtleHomePos(tid, x, y, z)
			hatchedIDs = append(hatchedIDs, tid)
		}
	}
	return TurtleEggMaxHatchStage, hatchedIDs, true
}

// CanSilkTouchHarvestTurtleEgg reports whether `toolMeta` has the
// `minecraft:silk_touch` enchantment required to drop a `minecraft:turtle_egg`
// item when broken.
func CanSilkTouchHarvestTurtleEgg(toolMeta ItemMeta) bool {
	return HasSilkTouch(toolMeta)
}

// HarvestTurtleEggBlock handles breaking one or all eggs in a
// `minecraft:turtle_egg` block with `toolMeta`:
//   - If `toolMeta` has `minecraft:silk_touch`, drops `1` `minecraft:turtle_egg` item.
//   - Otherwise plays `SoundTurtleEggBreak` and drops nothing (decrementing egg count by 1).
func (s *Server) HarvestTurtleEggBlock(dimension string, x, y, z int, eggCount int, toolMeta ItemMeta) (remainingEggs int, droppedItem world.ItemStack) {
	if eggCount <= 1 {
		remainingEggs = 0
	} else {
		remainingEggs = eggCount - 1
	}
	if CanSilkTouchHarvestTurtleEgg(toolMeta) {
		droppedItem = world.NewNamedItemStack(TurtleEggItemID, 1)
	}
	if s != nil {
		normDim := world.NormalizeDimension(dimension)
		if !droppedItem.IsEmpty() {
			_, _ = s.SpawnItemEntityInDimension(normDim, float64(x)+0.5, float64(y)+0.2, float64(z)+0.5, droppedItem)
		}
		cx := int32(x >> 4)
		cz := int32(z >> 4)
		s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket(SoundTurtleEggBreak, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 0.7, 0.9, 0))
	}
	return remainingEggs, droppedItem
}

// OnBabyTurtleGrownUp is invoked when a baby `minecraft:turtle` reaches adult
// age (`ageTicks == 0`), dropping `1` `minecraft:turtle_scute` at its position
// (vanilla `Turtle.ageBoundaryReached`).
func (s *Server) OnBabyTurtleGrownUp(entityID int32) (droppedScute world.ItemStack, dropped bool) {
	if s == nil || s.entities == nil {
		return world.ItemStack{}, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeTurtle {
		return world.ItemStack{}, false
	}
	mgr := s.aquaticManager()
	mgr.mu.Lock()
	if st := mgr.turtles[entityID]; st != nil {
		st.IsBaby = false
	}
	mgr.mu.Unlock()

	stack := world.NewNamedItemStack(TurtleScuteItemID, 1)
	if stack.IsEmpty() {
		stack = world.NewNamedItemStack(LegacyScuteItemID, 1)
	}
	if !stack.IsEmpty() {
		_, _ = s.SpawnItemEntityInDimension(ent.EffectiveDimension(), ent.X, ent.Y+0.25, ent.Z, stack)
	}
	return stack, !stack.IsEmpty()
}

func (s *Server) tickTurtles(rng *rand.Rand) {
	mgr := s.aquaticManager()
	mgr.mu.RLock()
	if len(mgr.turtles) == 0 {
		mgr.mu.RUnlock()
		return
	}
	ids := make([]int32, 0, len(mgr.turtles))
	for id := range mgr.turtles {
		ids = append(ids, id)
	}
	mgr.mu.RUnlock()

	for _, id := range ids {
		ent := s.entities.Get(id)
		if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeTurtle {
			mgr.mu.Lock()
			delete(mgr.turtles, id)
			mgr.mu.Unlock()
			continue
		}
		if s.MobInLoveTicks(id) > 0 {
			_, _ = s.TryMateTurtles(id, AnimalBreedRange, rng)
		}

		mgr.mu.Lock()
		st := mgr.turtles[id]
		if st == nil || !st.HasEgg {
			mgr.mu.Unlock()
			continue
		}
		hx, hy, hz := st.HomeX, st.HomeY, st.HomeZ
		laying := st.LayingEgg
		counter := st.LayEggCounter
		mgr.mu.Unlock()

		dim := ent.EffectiveDimension()
		dx := (float64(hx) + 0.5) - ent.X
		dz := (float64(hz) + 0.5) - ent.Z
		dist := math.Hypot(dx, dz)

		if !laying && dist > 1.75 {
			inWater := s.isEntityInWater(dim, ent.X, ent.Y, ent.Z)
			speed := TurtleLandSpeed
			if inWater {
				speed = TurtleSwimSpeed
			}
			stepX := (dx / dist) * speed
			stepZ := (dz / dist) * speed
			yaw := yawToward(dx, dz)
			s.entities.Update(id, func(e *world.Entity) {
				e.X += stepX
				e.Z += stepZ
				e.Yaw = yaw
				e.HeadYaw = yaw
			})
			continue
		}

		// Close to HomePos: check if standing on sand (or if chunk cache is nil in unit tests) and dig!
		bx := int(math.Floor(ent.X))
		by := int(math.Floor(ent.Y))
		bz := int(math.Floor(ent.Z))
		canDig := true
		if cache := s.DimensionChunks(dim); cache != nil {
			belowName := world.BlockName(cache.GetBlock(bx, by-1, bz))
			if belowName != "minecraft:air" && !isSandBeachBlockName(belowName) {
				canDig = false
			}
		}
		if !canDig {
			continue
		}

		counter++
		mgr.mu.Lock()
		if st := mgr.turtles[id]; st != nil {
			st.LayingEgg = true
			st.LayEggCounter = counter
		}
		mgr.mu.Unlock()

		if counter >= TurtleLayEggDigTicks {
			_, _ = s.TryLayTurtleEggsAt(id, dim, bx, by, bz, rng)
		}
		_ = hy
	}
}
