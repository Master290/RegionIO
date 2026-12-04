package server

import (
	"math"
	"math/rand"
	"strconv"
	"strings"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// IsBeeFlowerBlockState reports whether state is a flower or flowering block that bees can pollinate in 26.1.2
// (`Bee.attractsBees(BlockState)`: in `#minecraft:bee_attractive`, `waterlogged != "true"`, and for `minecraft:sunflower` `half == "upper"`).
func IsBeeFlowerBlockState(state uint16) bool {
	if state == world.StateAir {
		return false
	}
	name := world.BlockName(state)
	if !IsBeeFlowerBlock(name) {
		return false
	}
	props := world.BlockProperties(state)
	if props["waterlogged"] == "true" {
		return false
	}
	if canonicalResourceName(name) == "minecraft:sunflower" && props["half"] != "upper" {
		return false
	}
	return true
}

// IsTallBeeFlowerBlock reports whether stateName is a 2-block-tall flower whose upper half bees pollinate.
func IsTallBeeFlowerBlock(stateName string) bool {
	base := canonicalResourceName(strings.SplitN(stateName, "[", 2)[0])
	switch base {
	case "minecraft:sunflower", "minecraft:lilac", "minecraft:rose_bush", "minecraft:peony", "minecraft:pitcher_plant":
		return true
	default:
		return false
	}
}

// IsBeeFlowerBlock returns true if stateName is a flower or flowering block that bees can pollinate in 26.1.2.
// Note: `minecraft:closed_eyeblossom` is NOT pollinated by bees in 26.1.2 (only `minecraft:open_eyeblossom` is).
func IsBeeFlowerBlock(stateName string) bool {
	base := canonicalResourceName(strings.SplitN(stateName, "[", 2)[0])
	switch base {
	case "minecraft:dandelion",
		"minecraft:poppy",
		"minecraft:blue_orchid",
		"minecraft:allium",
		"minecraft:azure_bluet",
		"minecraft:red_tulip",
		"minecraft:orange_tulip",
		"minecraft:white_tulip",
		"minecraft:pink_tulip",
		"minecraft:oxeye_daisy",
		"minecraft:cornflower",
		"minecraft:lily_of_the_valley",
		"minecraft:wither_rose",
		"minecraft:torchflower",
		"minecraft:open_eyeblossom",
		"minecraft:sunflower",
		"minecraft:lilac",
		"minecraft:rose_bush",
		"minecraft:peony",
		"minecraft:pitcher_plant",
		"minecraft:pink_petals",
		"minecraft:wildflowers",
		"minecraft:cactus_flower",
		"minecraft:flowering_azalea",
		"minecraft:flowering_azalea_leaves",
		"minecraft:mangrove_propagule",
		"minecraft:cherry_leaves",
		"minecraft:spore_blossom",
		"minecraft:chorus_flower":
		return true
	}
	return false
}

// IsBeeBreedItem returns true if itemName is a flower item that can breed bees and accelerate baby bee growth.
func IsBeeBreedItem(itemName string) bool {
	return IsBeeFlowerBlock(canonicalResourceName(itemName))
}

// IsBeeFertilizableCropState checks whether block state can be fertilized (+1 age) by a bee carrying nectar.
func IsBeeFertilizableCropState(state uint16) (nextState uint16, canGrow bool) {
	if state == world.StateAir {
		return 0, false
	}
	base := canonicalResourceName(world.BlockName(state))
	props := world.BlockProperties(state)
	switch base {
	case "minecraft:wheat", "minecraft:carrots", "minecraft:potatoes",
		"minecraft:melon_stem", "minecraft:pumpkin_stem":
		age, _ := strconv.Atoi(props["age"])
		if age < 7 {
			return world.WithBlockProperty(state, "age", strconv.Itoa(age+1))
		}
	case "minecraft:beetroots", "minecraft:sweet_berry_bush":
		age, _ := strconv.Atoi(props["age"])
		if age < 3 {
			return world.WithBlockProperty(state, "age", strconv.Itoa(age+1))
		}
	case "minecraft:torchflower_crop":
		age, _ := strconv.Atoi(props["age"])
		if age <= 0 {
			return world.WithBlockProperty(state, "age", "1")
		}
		if age == 1 {
			return world.BlockStateIDByProperties("minecraft:torchflower", nil)
		}
	case "minecraft:pitcher_crop":
		age, _ := strconv.Atoi(props["age"])
		if age < 4 {
			return world.WithBlockProperty(state, "age", strconv.Itoa(age+1))
		}
	case "minecraft:cave_vines", "minecraft:cave_vines_plant":
		if props["berries"] != "true" {
			return world.WithBlockProperty(state, "berries", "true")
		}
	}
	return 0, false
}

func randomBeeAngerTicks(rng *rand.Rand) int {
	if rng == nil {
		return 600
	}
	return BeeAngerMinTicks + rng.Intn(BeeAngerMaxTicks-BeeAngerMinTicks+1)
}

// AngerBeeAtPlayer makes a single bee angry at targetSession (unless the bee already stung or difficulty is Peaceful).
func (s *Server) AngerBeeAtPlayer(beeEntityID int32, targetSession *PlayerSession, rng *rand.Rand) bool {
	if s == nil || targetSession == nil || s.Difficulty() == DifficultyPeaceful {
		return false
	}
	snap := targetSession.Snapshot()
	if snap.GameMode == GameModeCreative || snap.GameMode == GameModeSpectator || snap.Health <= 0 {
		return false
	}
	ent := s.entities.Get(beeEntityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeBee {
		return false
	}
	st := s.ensureBeeState(beeEntityID)
	gt, _ := s.WorldTime()
	mgr := s.BeeStates()
	mgr.mu.Lock()
	if st.HasStung {
		mgr.mu.Unlock()
		return false
	}
	st.AngerTicks = randomBeeAngerTicks(rng)
	st.AngerEndTime = gt + int64(st.AngerTicks)
	st.AngryAtUUID = targetSession.Profile.UUID
	st.HasAngryAtUUID = true
	st.TargetSession = targetSession
	st.TargetMobID = 0
	st.IsRolling = false
	st.PollinatingTicks = 0
	st.PollinateAttemptTicks = 0
	mgr.mu.Unlock()
	s.broadcastBeeMetadata(ent)
	return true
}

// AngerBeeAtMob makes a single bee angry at another mob entity.
func (s *Server) AngerBeeAtMob(beeEntityID, targetMobID int32, rng *rand.Rand) bool {
	if s == nil || targetMobID <= 0 || beeEntityID == targetMobID || s.Difficulty() == DifficultyPeaceful {
		return false
	}
	ent := s.entities.Get(beeEntityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeBee {
		return false
	}
	st := s.ensureBeeState(beeEntityID)
	gt, _ := s.WorldTime()
	mgr := s.BeeStates()
	mgr.mu.Lock()
	if st.HasStung {
		mgr.mu.Unlock()
		return false
	}
	st.AngerTicks = randomBeeAngerTicks(rng)
	st.AngerEndTime = gt + int64(st.AngerTicks)
	st.TargetMobID = targetMobID
	st.TargetSession = nil
	st.IsRolling = false
	st.PollinatingTicks = 0
	st.PollinateAttemptTicks = 0
	mgr.mu.Unlock()
	s.broadcastBeeMetadata(ent)
	return true
}

// AngerBeesNear alerts all bees within `radius` (vanilla 22.0 blocks) in dimension to attack targetSession.
func (s *Server) AngerBeesNear(dimension string, x, y, z, radius float64, targetSession *PlayerSession, rng *rand.Rand) int {
	if s == nil || s.entities == nil || targetSession == nil || s.Difficulty() == DifficultyPeaceful {
		return 0
	}
	normDim := world.NormalizeDimension(dimension)
	rSq := radius * radius
	count := 0
	allEnts := s.entities.AppendAll(nil)
	for i := range allEnts {
		ent := &allEnts[i]
		if canonicalResourceName(ent.TypeName) != MobTypeBee || ent.EffectiveDimension() != normDim {
			continue
		}
		dx := ent.X - x
		dy := ent.Y - y
		dz := ent.Z - z
		if dx*dx+dy*dy+dz*dz <= rSq {
			if s.AngerBeeAtPlayer(ent.ID, targetSession, rng) {
				count++
			}
		}
	}
	return count
}

// AngerBeesNearAtMob alerts all bees within `radius` in dimension to attack targetMobID.
func (s *Server) AngerBeesNearAtMob(dimension string, x, y, z, radius float64, targetMobID int32, rng *rand.Rand) int {
	if s == nil || s.entities == nil || targetMobID <= 0 || s.Difficulty() == DifficultyPeaceful {
		return 0
	}
	normDim := world.NormalizeDimension(dimension)
	rSq := radius * radius
	count := 0
	allEnts := s.entities.AppendAll(nil)
	for i := range allEnts {
		ent := &allEnts[i]
		if canonicalResourceName(ent.TypeName) != MobTypeBee || ent.EffectiveDimension() != normDim || ent.ID == targetMobID {
			continue
		}
		dx := ent.X - x
		dy := ent.Y - y
		dz := ent.Z - z
		if dx*dx+dy*dy+dz*dz <= rSq {
			if s.AngerBeeAtMob(ent.ID, targetMobID, rng) {
				count++
			}
		}
	}
	return count
}

func randomBeePostStingDeathTicks(rng *rand.Rand) int {
	if rng == nil {
		return 1100
	}
	return BeePostStingDeathMinTicks + rng.Intn(BeePostStingDeathMaxTicks-BeePostStingDeathMinTicks+1)
}

// PerformBeeSting executes a bee's sting attack on targetSession:
//   - Deals 2.0 base melee damage (scaled by server difficulty)
//   - On Normal (10s = 200 ticks) or Hard (18s = 360 ticks), applies Poison I (`minecraft:poison`)
//   - Sets `HasStung = true`, clears `AngerTicks` & `HasNectar`, and starts the 50..60s (1000..1200 ticks) death timer.
func (s *Server) PerformBeeSting(bee *world.Entity, targetSession *PlayerSession, rng *rand.Rand) bool {
	if s == nil || bee == nil || targetSession == nil || canonicalResourceName(bee.TypeName) != MobTypeBee {
		return false
	}
	mgr := s.BeeStates()
	if mgr == nil {
		return false
	}
	st := s.ensureBeeState(bee.ID)
	mgr.mu.Lock()
	if st.HasStung {
		mgr.mu.Unlock()
		return false
	}
	mgr.mu.Unlock()

	dealt := s.AttackPlayerFromMob(bee.ID, MobTypeBee, bee.X, bee.Z, targetSession, BeeBaseAttackDamage)
	cp := bee.ChunkPos()
	s.BroadcastDimensionChunk(bee.EffectiveDimension(), cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundBeeSting, SoundSourceNeutral, bee.X, bee.Y, bee.Z, 1.0, 1.0, 0))

	if dealt > 0 || !targetSession.IsBlockingWithShield() {
		switch s.Difficulty() {
		case DifficultyNormal:
			s.ApplyPlayerEffect(targetSession, StatusEffectInstance{
				ID:            EffectPoison,
				Amplifier:     0,
				Duration:      BeePoisonDurationNormalTicks,
				ShowParticles: true,
				ShowIcon:      true,
			})
		case DifficultyHard:
			s.ApplyPlayerEffect(targetSession, StatusEffectInstance{
				ID:            EffectPoison,
				Amplifier:     0,
				Duration:      BeePoisonDurationHardTicks,
				ShowParticles: true,
				ShowIcon:      true,
			})
		}
		mgr.mu.Lock()
		st.HasStung = true
		st.IsRolling = false
		st.AngerTicks = 0
		st.AngerEndTime = -1
		st.HasAngryAtUUID = false
		st.TargetSession = nil
		st.TargetMobID = 0
		st.TimeSinceSting = 0
		st.DeathAfterStingTicks = BeeStingDeathCountdownTicks
		mgr.mu.Unlock()
		s.broadcastBeeMetadata(bee)
	}
	return true
}

// PerformBeeStingOnMob executes a bee's sting attack against another mob entity.
func (s *Server) PerformBeeStingOnMob(bee, targetMob *world.Entity, rng *rand.Rand) bool {
	if s == nil || bee == nil || targetMob == nil || canonicalResourceName(bee.TypeName) != MobTypeBee {
		return false
	}
	mgr := s.BeeStates()
	if mgr == nil {
		return false
	}
	st := s.ensureBeeState(bee.ID)
	mgr.mu.Lock()
	if st.HasStung {
		mgr.mu.Unlock()
		return false
	}
	mgr.mu.Unlock()

	dmg := ScaleDamageByDifficulty(BeeBaseAttackDamage, s.Difficulty())
	if dmg <= 0 {
		return false
	}
	s.applyDamageToMob(targetMob, dmg, nil, 0.3, false, true)
	switch s.Difficulty() {
	case DifficultyNormal:
		s.ApplyEntityEffectScaled(targetMob.ID, StatusEffectInstance{
			ID:            EffectPoison,
			Amplifier:     0,
			Duration:      BeePoisonDurationNormalTicks,
			ShowParticles: true,
			ShowIcon:      true,
		}, 1.0)
	case DifficultyHard:
		s.ApplyEntityEffectScaled(targetMob.ID, StatusEffectInstance{
			ID:            EffectPoison,
			Amplifier:     0,
			Duration:      BeePoisonDurationHardTicks,
			ShowParticles: true,
			ShowIcon:      true,
		}, 1.0)
	}
	cp := bee.ChunkPos()
	s.BroadcastDimensionChunk(bee.EffectiveDimension(), cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundBeeSting, SoundSourceNeutral, bee.X, bee.Y, bee.Z, 1.0, 1.0, 0))

	mgr.mu.Lock()
	st.HasStung = true
	st.IsRolling = false
	st.AngerTicks = 0
	st.AngerEndTime = -1
	st.HasAngryAtUUID = false
	st.TargetSession = nil
	st.TargetMobID = 0
	st.TimeSinceSting = 0
	st.DeathAfterStingTicks = BeeStingDeathCountdownTicks
	mgr.mu.Unlock()
	s.broadcastBeeMetadata(bee)
	return true
}

// TryFertilizeCropUnderBee attempts to advance the growth stage (+1 age) of a fertilizable crop
// 0..2 blocks below a bee that has `HasNectar == true` and `CropsGrownSincePollination < 10`.
func (s *Server) TryFertilizeCropUnderBee(beeEntityID int32) bool {
	if s == nil || s.entities == nil {
		return false
	}
	ent := s.entities.Get(beeEntityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeBee {
		return false
	}
	mgr := s.BeeStates()
	if mgr == nil {
		return false
	}
	mgr.mu.RLock()
	st := mgr.bees[beeEntityID]
	if st == nil || !st.HasNectar || st.CropsGrownSincePollination >= BeeMaxCropsGrownPerPollination {
		mgr.mu.RUnlock()
		return false
	}
	mgr.mu.RUnlock()

	dim := ent.EffectiveDimension()
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return false
	}
	bx := int(math.Floor(ent.X))
	by := int(math.Floor(ent.Y))
	bz := int(math.Floor(ent.Z))
	for dy := 0; dy <= 2; dy++ {
		cy := by - dy
		if cy < world.MinY || cy >= world.MinY+world.WorldHeight {
			continue
		}
		curState := cache.GetBlock(bx, cy, bz)
		nextState, canGrow := IsBeeFertilizableCropState(curState)
		if !canGrow {
			continue
		}
		base := canonicalResourceName(world.BlockName(curState))
		if base == "minecraft:pitcher_crop" {
			props := world.BlockProperties(curState)
			age, _ := strconv.Atoi(props["age"])
			targetAge := age + 1
			lowerY := cy
			if props["half"] == "upper" {
				lowerY = cy - 1
			}
			ageStr := strconv.Itoa(targetAge)
			lowerState, okLower := world.BlockStateIDByProperties("minecraft:pitcher_crop", map[string]string{
				"age":  ageStr,
				"half": "lower",
			})
			if !okLower {
				continue
			}
			cache.SetBlock(bx, lowerY, bz, lowerState)
			wLower := protocol.NewWriter(12)
			wLower.Position(bx, lowerY, bz)
			wLower.VarInt(int32(lowerState))
			s.BroadcastDimensionChunk(dim, int32(bx>>4), int32(bz>>4), protocol.PlayBlockUpdate, wLower.Bytes())
			if targetAge >= 2 && lowerY+1 < world.MinY+world.WorldHeight {
				if upperState, okUpper := world.BlockStateIDByProperties("minecraft:pitcher_crop", map[string]string{
					"age":  ageStr,
					"half": "upper",
				}); okUpper {
					cache.SetBlock(bx, lowerY+1, bz, upperState)
					wUpper := protocol.NewWriter(12)
					wUpper.Position(bx, lowerY+1, bz)
					wUpper.VarInt(int32(upperState))
					s.BroadcastDimensionChunk(dim, int32(bx>>4), int32(bz>>4), protocol.PlayBlockUpdate, wUpper.Bytes())
				}
			}
		} else {
			cache.SetBlock(bx, cy, bz, nextState)
			w := protocol.NewWriter(12)
			w.Position(bx, cy, bz)
			w.VarInt(int32(nextState))
			s.BroadcastDimensionChunk(dim, int32(bx>>4), int32(bz>>4), protocol.PlayBlockUpdate, w.Bytes())
		}
		mgr.mu.Lock()
		if st2 := mgr.bees[beeEntityID]; st2 != nil {
			st2.CropsGrownSincePollination++
		}
		mgr.mu.Unlock()
		s.EmitVibration(VibrationEvent{
			Dimension:      dim,
			Type:           GameEventBlockChange,
			X:              float64(bx) + 0.5,
			Y:              float64(cy) + 0.5,
			Z:              float64(bz) + 0.5,
			SourceEntityID: beeEntityID,
		})
		return true
	}
	return false
}

func (s *Server) findNearbyBeeFlower(cache *world.Cache, cx, cy, cz, radius int) (int, int, int, bool) {
	if cache == nil {
		return 0, 0, 0, false
	}
	bestDistSq := math.MaxInt32
	var fx, fy, fz int
	found := false
	for dy := -5; dy <= 5; dy++ {
		y := cy + dy
		if y < world.MinY || y >= world.MinY+world.WorldHeight {
			continue
		}
		for dx := -radius; dx <= radius; dx++ {
			for dz := -radius; dz <= radius; dz++ {
				distSq := dx*dx + dy*dy + dz*dz
				if distSq >= bestDistSq {
					continue
				}
				bx, bz := cx+dx, cz+dz
				blk := cache.GetBlock(bx, y, bz)
				if !IsBeeFlowerBlockState(blk) {
					continue
				}
				targetY := y
				if IsTallBeeFlowerBlock(world.BlockName(blk)) {
					props := world.BlockProperties(blk)
					if props["half"] == "lower" && y+1 < world.MinY+world.WorldHeight {
						above := cache.GetBlock(bx, y+1, bz)
						if IsTallBeeFlowerBlock(world.BlockName(above)) {
							targetY = y + 1
						}
					}
				}
				bestDistSq = distSq
				fx, fy, fz = bx, targetY, bz
				found = true
			}
		}
	}
	return fx, fy, fz, found
}

func (s *Server) findNearbyAvailableBeehive(dimension string, cache *world.Cache, cx, cy, cz, radius int) (int, int, int, bool) {
	if cache == nil {
		return 0, 0, 0, false
	}
	bestDistSq := math.MaxInt32
	var hx, hy, hz int
	found := false
	for dy := -4; dy <= 4; dy++ {
		y := cy + dy
		if y < world.MinY || y >= world.MinY+world.WorldHeight {
			continue
		}
		for dx := -radius; dx <= radius; dx++ {
			for dz := -radius; dz <= radius; dz++ {
				distSq := dx*dx + dy*dy + dz*dz
				if distSq >= bestDistSq {
					continue
				}
				x, z := cx+dx, cz+dz
				if !IsBeehiveOrNestBlockState(cache.GetBlock(x, y, z)) {
					continue
				}
				if s.BeehiveOccupantCount(dimension, x, y, z) >= BeeMaxHiveOccupants {
					continue
				}
				bestDistSq = distSq
				hx, hy, hz = x, y, z
				found = true
			}
		}
	}
	return hx, hy, hz, found
}

func (s *Server) flyBeeToward(ent *world.Entity, tx, ty, tz, speed float64) {
	if s == nil || ent == nil {
		return
	}
	dx := tx - ent.X
	dy := ty - ent.Y
	dz := tz - ent.Z
	dist := math.Sqrt(dx*dx + dy*dy + dz*dz)
	if dist < 1e-4 {
		return
	}
	step := speed
	if dist < step {
		step = dist
	}
	nx := ent.X + (dx/dist)*step
	ny := ent.Y + (dy/dist)*step
	nz := ent.Z + (dz/dist)*step
	yaw := yawToward(dx, dz)

	s.entities.Update(ent.ID, func(e *world.Entity) {
		e.X = nx
		e.Y = ny
		e.Z = nz
		e.Yaw = yaw
		e.HeadYaw = yaw
		e.OnGround = false
	})
}

func (s *Server) flyBeeIdleWander(ent *world.Entity, cache *world.Cache, st *BeeState, rng *rand.Rand) {
	if s == nil || ent == nil || st == nil || rng == nil {
		return
	}
	mgr := s.BeeStates()
	if mgr == nil {
		return
	}
	mgr.mu.Lock()
	if st.WanderTicks <= 0 || math.Hypot(st.WanderX-ent.X, st.WanderZ-ent.Z) < 0.5 {
		dx := float64(rng.Intn(9)-4) + (rng.Float64() - 0.5)
		dy := float64(rng.Intn(3)-1) * 0.5
		dz := float64(rng.Intn(9)-4) + (rng.Float64() - 0.5)
		wx := ent.X + dx
		wy := ent.Y + dy
		wz := ent.Z + dz
		if cache != nil {
			bx, by, bz := int(math.Floor(wx)), int(math.Floor(wy)), int(math.Floor(wz))
			if by <= world.MinY+1 {
				wy = float64(world.MinY + 2)
			} else if by < world.MinY+world.WorldHeight && !isPassableBlock(cache.GetBlock(bx, by, bz)) {
				wy = ent.Y + 0.5
			}
		}
		st.WanderX, st.WanderY, st.WanderZ = wx, wy, wz
		st.WanderTicks = 40 + rng.Intn(40)
	}
	st.WanderTicks--
	wx, wy, wz := st.WanderX, st.WanderY, st.WanderZ
	mgr.mu.Unlock()
	s.flyBeeToward(ent, wx, wy, wz, BeeFlySpeed*0.5)
}

func (s *Server) findNearbyBeeInLove(bee *world.Entity, maxRange float64) (mate *world.Entity, ok bool) {
	if s == nil || s.entities == nil || bee == nil {
		return nil, false
	}
	dim := bee.EffectiveDimension()
	maxSq := maxRange * maxRange
	bestSq := maxSq
	allEnts := s.entities.AppendAll(nil)
	for i := range allEnts {
		other := &allEnts[i]
		if other.ID == bee.ID || canonicalResourceName(other.TypeName) != MobTypeBee || other.EffectiveDimension() != dim {
			continue
		}
		if s.IsMobBaby(other.ID) || s.MobInLoveTicks(other.ID) <= 0 || s.MobBreedCooldown(other.ID) > 0 {
			continue
		}
		dx := other.X - bee.X
		dy := other.Y - bee.Y
		dz := other.Z - bee.Z
		dSq := dx*dx + dy*dy + dz*dz
		if dSq <= bestSq {
			bestSq = dSq
			cp := *other
			mate = &cp
		}
	}
	return mate, mate != nil
}

// TickBeeAI advances one tick of AI for a `minecraft:bee` entity:
//   - Water submersion damage (`UnderWaterTicks`: 1.0 damage every 20 ticks in water)
//   - Leash constraint (`StepLeashConstraintForMob`)
//   - Post-sting countdown (`HasStung == true` -> dies after 1000..1200 ticks)
//   - Swarm anger pursuit & sting attack (`PerformBeeSting` / `PerformBeeStingOnMob`)
//   - Love-mode mating flight (`TryBreedMobWithNearbyMate`)
//   - Temptation by player holding a flower
//   - Crop fertilization while flying home with nectar (`TryFertilizeCropUnderBee`)
//   - Returning to `beehive` / `bee_nest` at night, in rain, or with nectar (`HasNectar == true`)
//   - Flower search & 400-tick pollination (`BeePollinateTargetTicks`)
func (s *Server) TickBeeAI(ent *world.Entity, cache *world.Cache, targets []playerTarget, rng *rand.Rand) {
	if s == nil || ent == nil || canonicalResourceName(ent.TypeName) != MobTypeBee {
		return
	}
	st := s.ensureBeeState(ent.ID)
	mgr := s.BeeStates()
	if st == nil || mgr == nil {
		return
	}
	dim := ent.EffectiveDimension()
	if cache == nil {
		cache = s.DimensionChunks(dim)
	}

	// 0. Water submersion check (vanilla Bee.customServerAiStep: `if (this.underWaterTicks > 20)` -> 1.0 drown damage every tick).
	inWater := isEntityTouchingWaterAt2612(s, dim, ent.X, ent.Y, ent.Z)
	dealWaterDmg := false
	mgr.mu.Lock()
	if inWater {
		st.UnderWaterTicks++
		if st.UnderWaterTicks > BeeUnderWaterDrownThresholdTicks {
			dealWaterDmg = true
		}
	} else {
		st.UnderWaterTicks = 0
	}
	mgr.mu.Unlock()
	if dealWaterDmg {
		s.applyDamageToMob(ent, 1.0, nil, 0, false, false)
		if s.entities.Get(ent.ID) == nil {
			return
		}
	}

	// 1. Cooldowns, `ticksWithoutNectarSinceExitingHive`, and exact `Bee.customServerAiStep` post-sting death curve:
	//    `if (timeSinceSting % 5 == 0 && random.nextInt(Mth.clamp(1200 - timeSinceSting, 1, 1200)) == 0) hurtServer(generic, getHealth())`.
	mgr.mu.Lock()
	if st.StayOutOfHiveCountdown > 0 {
		st.StayOutOfHiveCountdown--
	}
	if st.CannotEnterHiveTicks > 0 {
		st.CannotEnterHiveTicks--
	}
	if st.PollinateCooldown > 0 {
		st.PollinateCooldown--
	}
	if st.AttackCooldown > 0 {
		st.AttackCooldown--
	}
	if !st.HasNectar {
		st.TicksSincePollination++
	}
	if st.HasStung {
		st.TimeSinceSting++
		shouldDie := false
		if st.TimeSinceSting%5 == 0 {
			bound := BeeStingDeathCountdownTicks - st.TimeSinceSting
			if bound < 1 {
				bound = 1
			} else if bound > BeeStingDeathCountdownTicks {
				bound = BeeStingDeathCountdownTicks
			}
			var roll int
			if rng != nil {
				roll = rng.Intn(bound)
			} else {
				roll = rand.Intn(bound)
			}
			if roll == 0 {
				shouldDie = true
			}
		}
		if shouldDie {
			mgr.mu.Unlock()
			s.applyDamageToMob(ent, s.MobHealth(ent.ID)+100.0, nil, 0, false, false)
			return
		}
		mgr.mu.Unlock()
		s.flyBeeIdleWander(ent, cache, st, rng)
		return
	}

	// 2. Angry bee pursuit & sting.
	if s.Difficulty() == DifficultyPeaceful && st.AngerTicks > 0 {
		st.AngerTicks = 0
		st.AngerEndTime = -1
		st.HasAngryAtUUID = false
		st.TargetSession = nil
		st.TargetMobID = 0
		mgr.mu.Unlock()
		s.broadcastBeeMetadata(ent)
		return
	}
	if st.AngerTicks > 0 {
		st.AngerTicks--
		targetSess := st.TargetSession
		targetMobID := st.TargetMobID
		cooldown := st.AttackCooldown
		stillAngry := st.AngerTicks > 0
		if !stillAngry {
			st.AngerEndTime = -1
			st.HasAngryAtUUID = false
			st.TargetSession = nil
			st.TargetMobID = 0
		}
		mgr.mu.Unlock()
		if !stillAngry {
			s.broadcastBeeMetadata(ent)
			return
		}
		if targetSess != nil {
			snap := targetSess.Snapshot()
			if targetSess.IsDead() || snap.Health <= 0 || snap.Dimension != dim || snap.GameMode == GameModeCreative || snap.GameMode == GameModeSpectator {
				mgr.mu.Lock()
				st.AngerTicks = 0
				st.AngerEndTime = -1
				st.HasAngryAtUUID = false
				st.TargetSession = nil
				mgr.mu.Unlock()
				s.broadcastBeeMetadata(ent)
				return
			}
			s.flyBeeToward(ent, snap.X, snap.Y+1.0, snap.Z, BeeAngryFlySpeed)
			updated := s.entities.Get(ent.ID)
			if updated == nil {
				return
			}
			dx := snap.X - updated.X
			dy := (snap.Y + 0.9) - updated.Y
			dz := snap.Z - updated.Z
			if dx*dx+dy*dy+dz*dz <= BeeAttackReach*BeeAttackReach && cooldown <= 0 {
				mgr.mu.Lock()
				st.AttackCooldown = 20
				mgr.mu.Unlock()
				s.PerformBeeSting(updated, targetSess, rng)
			}
			return
		}
		if targetMobID > 0 {
			targetMob := s.entities.Get(targetMobID)
			if targetMob == nil || targetMob.EffectiveDimension() != dim || s.MobHealth(targetMobID) <= 0 {
				mgr.mu.Lock()
				st.AngerTicks = 0
				st.AngerEndTime = -1
				st.TargetMobID = 0
				mgr.mu.Unlock()
				s.broadcastBeeMetadata(ent)
				return
			}
			s.flyBeeToward(ent, targetMob.X, targetMob.Y+0.5, targetMob.Z, BeeAngryFlySpeed)
			updated := s.entities.Get(ent.ID)
			if updated == nil {
				return
			}
			dx := targetMob.X - updated.X
			dy := targetMob.Y - updated.Y
			dz := targetMob.Z - updated.Z
			if dx*dx+dy*dy+dz*dz <= BeeAttackReach*BeeAttackReach && cooldown <= 0 {
				mgr.mu.Lock()
				st.AttackCooldown = 20
				mgr.mu.Unlock()
				s.PerformBeeStingOnMob(updated, targetMob, rng)
			}
			return
		}
		return
	}
	mgr.mu.Unlock()

	// 2.5. Love-mode mating flight for adult bees in love.
	if !s.IsMobBaby(ent.ID) && s.MobInLoveTicks(ent.ID) > 0 {
		if offspringID, bred := s.TryBreedMobWithNearbyMate(ent.ID, AnimalMateCloseDist, rng); bred {
			if offspringID > 0 {
				s.ensureBeeState(offspringID)
				if babyEnt := s.entities.Get(offspringID); babyEnt != nil {
					s.broadcastBeeMetadata(babyEnt)
				}
			}
			return
		}
		if mate, ok := s.findNearbyBeeInLove(ent, 16.0); ok {
			s.flyBeeToward(ent, mate.X, mate.Y, mate.Z, BeeFlySpeed)
			if offspringID, bred := s.TryBreedMobWithNearbyMate(ent.ID, AnimalMateCloseDist, rng); bred && offspringID > 0 {
				s.ensureBeeState(offspringID)
				if babyEnt := s.entities.Get(offspringID); babyEnt != nil {
					s.broadcastBeeMetadata(babyEnt)
				}
			}
			return
		}
	}

	// 3. Temptation by player holding a flower within 10 blocks.
	if temptTarget, ok := findTemptingPlayer(targets, MobTypeBee, ent.X, ent.Y, ent.Z); ok {
		if math.Hypot(temptTarget.x-ent.X, temptTarget.z-ent.Z) > 1.8 {
			s.flyBeeToward(ent, temptTarget.x, temptTarget.y+1.2, temptTarget.z, BeeFlySpeed)
		}
		return
	}

	// 4. If carrying nectar, fertilize crops below while flying.
	mgr.mu.RLock()
	hasNectar := st.HasNectar
	stayOut := st.StayOutOfHiveCountdown
	cannotEnter := st.CannotEnterHiveTicks
	ticksWithoutNectar := st.TicksSincePollination
	isPollinating := st.IsRolling
	mgr.mu.RUnlock()

	if hasNectar && (rng == nil || rng.Float64() < BeeCropGrowChance) {
		s.TryFertilizeCropUnderBee(ent.ID)
	}

	// 5. Return to hive (`Bee.wantsToEnterHive`):
	//    `!isPollinating && !hasStung && stayOutOfHiveCountdown <= 0 && !isHiveNearFire && (hasNectar || ticksWithoutNectarSinceExitingHive > 3600 || IsBeeNightOrRain)`.
	wantsHive := !isPollinating && (hasNectar || ticksWithoutNectar > BeeTicksWithoutNectarBeforeGoingHome || s.IsBeeNightOrRain(dim)) && stayOut <= 0 && cannotEnter <= 0
	if wantsHive && cache != nil {
		mgr.mu.RLock()
		hasHive := st.HasHivePos && st.HiveDimension == dim
		hx, hy, hz := st.HiveX, st.HiveY, st.HiveZ
		mgr.mu.RUnlock()

		if hasHive {
			if !IsBeehiveOrNestBlockState(cache.GetBlock(hx, hy, hz)) || s.BeehiveOccupantCount(dim, hx, hy, hz) >= BeeMaxHiveOccupants {
				hasHive = false
				mgr.mu.Lock()
				st.HasHivePos = false
				mgr.mu.Unlock()
			}
		}
		if !hasHive {
			if fx, fy, fz, ok := s.findNearbyAvailableBeehive(dim, cache, int(math.Floor(ent.X)), int(math.Floor(ent.Y)), int(math.Floor(ent.Z)), BeeHiveSearchRadius); ok {
				hasHive = true
				hx, hy, hz = fx, fy, fz
				mgr.mu.Lock()
				st.HiveDimension = dim
				st.HasHivePos = true
				st.HiveX, st.HiveY, st.HiveZ = hx, hy, hz
				mgr.mu.Unlock()
			}
		}
		if hasHive && !s.IsBeehiveFireNearby(dim, hx, hy, hz) {
			tx, ty, tz := float64(hx)+0.5, float64(hy)+0.5, float64(hz)+0.5
			dist := math.Sqrt((tx-ent.X)*(tx-ent.X) + (ty-ent.Y)*(ty-ent.Y) + (tz-ent.Z)*(tz-ent.Z))
			if dist <= 1.75 {
				if s.TryEnterBeehive(ent.ID, dim, hx, hy, hz) {
					return
				}
				mgr.mu.Lock()
				st.CannotEnterHiveTicks = BeePollinateCooldownTicks
				mgr.mu.Unlock()
			} else {
				s.flyBeeToward(ent, tx, ty, tz, BeeFlySpeed)
				return
			}
		}
	}

	// 6. Flower pollination (`BeePollinateGoal`: `MIN_FIND_FLOWER_RETRY_COOLDOWN=20..60`, `hasPollinatedLongEnough`: `successfulPollinatingTicks > 400` + `20%` continue chance up to `600`).
	if !hasNectar && !s.IsBeeNightOrRain(dim) && cache != nil {
		mgr.mu.RLock()
		hasFlower := st.HasFlowerPos
		fx, fy, fz := st.FlowerX, st.FlowerY, st.FlowerZ
		cooldown := st.PollinateCooldown
		mgr.mu.RUnlock()

		if hasFlower {
			if !IsBeeFlowerBlockState(cache.GetBlock(fx, fy, fz)) {
				hasFlower = false
				mgr.mu.Lock()
				st.HasFlowerPos = false
				st.PollinatingTicks = 0
				st.PollinateAttemptTicks = 0
				if st.IsRolling {
					st.IsRolling = false
					mgr.mu.Unlock()
					s.broadcastBeeMetadata(ent)
				} else {
					mgr.mu.Unlock()
				}
			}
		}
		if !hasFlower && cooldown <= 0 {
			if nfx, nfy, nfz, ok := s.findNearbyBeeFlower(cache, int(math.Floor(ent.X)), int(math.Floor(ent.Y)), int(math.Floor(ent.Z)), 8); ok {
				hasFlower = true
				fx, fy, fz = nfx, nfy, nfz
				mgr.mu.Lock()
				st.HasFlowerPos = true
				st.FlowerX, st.FlowerY, st.FlowerZ = fx, fy, fz
				st.PollinateAttemptTicks = 0
				mgr.mu.Unlock()
			} else {
				retryCooldown := BeeMinFindFlowerRetryCooldown
				span := BeeMaxFindFlowerRetryCooldown - BeeMinFindFlowerRetryCooldown + 1
				if rng != nil {
					retryCooldown += rng.Intn(span)
				} else {
					retryCooldown += rand.Intn(span)
				}
				mgr.mu.Lock()
				st.PollinateCooldown = retryCooldown
				mgr.mu.Unlock()
			}
		}
		if hasFlower {
			tx, ty, tz := float64(fx)+0.5, float64(fy)+0.6, float64(fz)+0.5
			dist := math.Sqrt((tx-ent.X)*(tx-ent.X) + (ty-ent.Y)*(ty-ent.Y) + (tz-ent.Z)*(tz-ent.Z))
			if dist <= 1.2 {
				flowerBlockName := canonicalResourceName(world.BlockName(cache.GetBlock(fx, fy, fz)))
				if flowerBlockName == "minecraft:wither_rose" {
					s.ApplyWitherRoseContact(nil, ent.ID)
				} else if flowerBlockName == "minecraft:open_eyeblossom" && s.Difficulty() != DifficultyPeaceful && !s.HasEntityEffect(ent.ID, EffectPoison) {
					s.ApplyEntityEffectScaled(ent.ID, StatusEffectInstance{
						ID:            EffectPoison,
						Amplifier:     0,
						Duration:      25,
						ShowParticles: true,
						ShowIcon:      true,
					}, 1.0)
				}
				mgr.mu.Lock()
				wasRolling := st.IsRolling
				if !wasRolling {
					st.TicksSincePollination = 0
				}
				st.IsRolling = true
				st.PollinatingTicks++
				st.PollinateAttemptTicks++
				longEnough := st.PollinatingTicks > BeePollinateTargetTicks
				done := false
				if longEnough {
					if st.PollinateAttemptTicks >= BeePollinateMaxDurationTicks || rng == nil || rng.Float32() >= 0.2 {
						done = true
					}
				}
				timedOut := !done && st.PollinateAttemptTicks >= BeePollinateMaxDurationTicks
				if done {
					st.HasNectar = true
					st.IsRolling = false
					st.PollinatingTicks = 0
					st.PollinateAttemptTicks = 0
					st.TicksSincePollination = 0
					st.CropsGrownSincePollination = 0
					st.PollinateCooldown = BeePollinateCooldownTicks
				} else if timedOut {
					st.IsRolling = false
					st.PollinatingTicks = 0
					st.PollinateAttemptTicks = 0
					st.HasFlowerPos = false
					st.PollinateCooldown = BeePollinateCooldownTicks
				}
				mgr.mu.Unlock()
				if !wasRolling || done || timedOut {
					s.broadcastBeeMetadata(ent)
				}
				return
			}
			mgr.mu.Lock()
			st.PollinateAttemptTicks++
			if st.PollinateAttemptTicks >= BeePollinateMaxDurationTicks {
				st.HasFlowerPos = false
				st.PollinatingTicks = 0
				st.PollinateAttemptTicks = 0
				st.PollinateCooldown = BeePollinateCooldownTicks
				mgr.mu.Unlock()
				return
			}
			mgr.mu.Unlock()
			s.flyBeeToward(ent, tx, ty, tz, BeeFlySpeed)
			return
		}
	}

	// 7. Idle wandering flight when no active goal is running.
	s.flyBeeIdleWander(ent, cache, st, rng)
}

// TickBees advances one tick of AI for all living `minecraft:bee` entities across all dimensions.
func (s *Server) TickBees(rng *rand.Rand) {
	if s == nil || s.entities == nil {
		return
	}
	targets := s.appendPlayerTargets(nil)
	allEnts := s.entities.AppendAll(nil)
	for i := range allEnts {
		ent := allEnts[i]
		if canonicalResourceName(ent.TypeName) != MobTypeBee {
			continue
		}
		cache := s.DimensionChunks(ent.EffectiveDimension())
		s.TickBeeAI(&ent, cache, targets, rng)
	}
}
