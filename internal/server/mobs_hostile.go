package server

import (
	"math"
	"math/rand"
	"strings"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// CreeperBlockGriefing reports whether creeper explosions destroy nearby
// non-indestructible blocks (true by default).
func (s *Server) CreeperBlockGriefing() bool {
	return !creeperGriefingDisabled.Load()
}

// SetCreeperBlockGriefing enables or disables block destruction by creeper explosions.
func (s *Server) SetCreeperBlockGriefing(enabled bool) {
	creeperGriefingDisabled.Store(!enabled)
}

// CreeperFuseState returns the current fuse tick counter (0..30) and swell
// direction (-1, 0, or 1) for a creeper entity.
func (s *Server) CreeperFuseState(entityID int32) (fuseTicks int, swellDir int8) {
	if s == nil {
		return 0, 0
	}
	tr := s.entityTracker()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	mem := tr.mobStates[entityID]
	if mem == nil {
		return 0, 0
	}
	return mem.creeperFuseTicks, mem.creeperSwellDir
}

// ProvokeSpider marks a spider entity as provoked so it chases and attacks
// players even in bright daylight.
func (s *Server) ProvokeSpider(entityID int32) {
	if s == nil {
		return
	}
	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(entityID, tr.aiTickID)
	mem.provoked = true
	tr.mu.Unlock()
}

// EncodeCreeperSwellDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating a creeper's DATA_SWELL_DIR (-1 defusing, 0 idle, 1 swelling) and
// DATA_IS_IGNITED flag.
func EncodeCreeperSwellDataPacket(entityID int32, swellDir int32, ignited bool) []byte {
	w := protocol.NewWriter(16)
	w.VarInt(entityID)
	w.Byte(EntityDataCreeperSwellDirID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(swellDir)
	w.Byte(EntityDataCreeperIgnitedID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(ignited)
	w.Byte(0xFF)
	return w.Bytes()
}

// IsSpiderHostile reports whether a spider at (x, feetY, z) is currently
// hostile toward players: true when provoked by an attack or when effective
// ambient light at its position is <= SpiderHostileMaxLight (11).
func (s *Server) IsSpiderHostile(x float64, feetY int, z float64, provoked bool) bool {
	if provoked {
		return true
	}
	if s == nil || s.chunks == nil {
		return true
	}
	bx := int(math.Floor(x))
	bz := int(math.Floor(z))
	_, _, internalLight := s.EffectiveLightAt(bx, feetY, bz)
	return internalLight <= SpiderHostileMaxLight
}

// selectTargetWithinRange finds the nearest valid player within aggroRange of (x, y, z).
// Survival and Adventure players take priority over Creative players; dead and
// Spectator players are ignored.
func selectTargetWithinRange(targets []playerTarget, x, y, z, aggroRange float64) (playerTarget, bool) {
	maxDistSq := aggroRange * aggroRange
	bestSurvivalIdx := -1
	bestSurvivalDistSq := maxDistSq
	bestFallbackIdx := -1
	bestFallbackDistSq := maxDistSq

	for i := range targets {
		pt := &targets[i]
		if pt.session == nil || pt.health <= 0 || pt.gameMode == GameModeSpectator || pt.session.IsDead() {
			continue
		}
		dx := pt.x - x
		dy := pt.y - y
		dz := pt.z - z
		distSq := dx*dx + dy*dy + dz*dz
		if distSq > maxDistSq {
			continue
		}
		if pt.gameMode == GameModeSurvival || pt.gameMode == GameModeAdventure {
			if bestSurvivalIdx < 0 || distSq < bestSurvivalDistSq {
				bestSurvivalIdx = i
				bestSurvivalDistSq = distSq
			}
		} else if bestFallbackIdx < 0 || distSq < bestFallbackDistSq {
			bestFallbackIdx = i
			bestFallbackDistSq = distSq
		}
	}
	if bestSurvivalIdx >= 0 {
		return targets[bestSurvivalIdx], true
	}
	if bestFallbackIdx >= 0 {
		return targets[bestFallbackIdx], true
	}
	return playerTarget{}, false
}

// stepHostileChaseToward advances a mob along a path or direct line toward
// target at chaseSpeed, stopping when horizontal distance <= stopDist.
func stepHostileChaseToward(
	chunks *world.Cache,
	mem *mobMemory,
	x float64,
	feetY int,
	z float64,
	yaw float32,
	targetX, targetY, targetZ float64,
	chaseSpeed, stopDist float64,
) (nextX, nextY, nextZ float64, nextYaw float32) {
	dx := targetX - x
	dz := targetZ - z
	horizDist := math.Hypot(dx, dz)

	nextYaw = yawToward(dx, dz)
	if math.IsNaN(float64(nextYaw)) {
		nextYaw = yaw
	}
	nextX = x
	nextY = float64(feetY)
	nextZ = z

	if horizDist <= stopDist {
		return nextX, nextY, nextZ, nextYaw
	}

	targetFeetY := int(math.Floor(targetY + 0.01))
	directOK := math.Abs(float64(targetFeetY-feetY)) <= 1 &&
		hasDirectWalkableLine(chunks, x, feetY, z, targetX, targetZ)

	var moveGoalX, moveGoalZ float64
	if directOK {
		mem.waypoints = mem.waypoints[:0]
		mem.waypointIdx = 0
		moveGoalX = targetX
		moveGoalZ = targetZ
	} else {
		needRepath := mem.repathCooldown <= 0 || mem.waypointIdx >= len(mem.waypoints)
		if !needRepath && len(mem.waypoints) > 0 {
			last := mem.waypoints[len(mem.waypoints)-1]
			if absInt(last.X-int(math.Floor(targetX))) > 2 || absInt(last.Z-int(math.Floor(targetZ))) > 2 {
				needRepath = true
			}
		}
		if needRepath {
			startX := int(math.Floor(x))
			startZ := int(math.Floor(z))
			goalBX := int(math.Floor(targetX))
			goalBZ := int(math.Floor(targetZ))
			mem.waypoints = FindPath(chunks, startX, feetY, startZ, goalBX, targetFeetY, goalBZ, MaxPathSearchNodes)
			mem.waypointIdx = 0
			mem.repathCooldown = PathRepathIntervalTicks
		}
		for mem.waypointIdx < len(mem.waypoints) {
			wp := mem.waypoints[mem.waypointIdx]
			wx := float64(wp.X) + 0.5
			wz := float64(wp.Z) + 0.5
			if math.Hypot(wx-x, wz-z) <= waypointAdvanceDist {
				mem.waypointIdx++
				continue
			}
			break
		}
		if mem.waypointIdx < len(mem.waypoints) {
			wp := mem.waypoints[mem.waypointIdx]
			moveGoalX = float64(wp.X) + 0.5
			moveGoalZ = float64(wp.Z) + 0.5
		} else {
			moveGoalX = targetX
			moveGoalZ = targetZ
		}
	}

	stepDX := moveGoalX - x
	stepDZ := moveGoalZ - z
	stepDist := math.Hypot(stepDX, stepDZ)
	if stepDist > 1e-5 {
		stepLen := chaseSpeed
		if stepLen > stepDist {
			stepLen = stepDist
		}
		if horizDist-stepLen < stopDist {
			stepLen = math.Max(0, horizDist-stopDist)
		}
		if stepLen > 0 {
			candX := x + (stepDX/stepDist)*stepLen
			candZ := z + (stepDZ/stepDist)*stepLen
			if nx, ny, nz, ok := tryApplyHorizontalStep(chunks, x, feetY, z, candX, candZ); ok {
				nextX, nextY, nextZ = nx, float64(ny), nz
			} else {
				mem.repathCooldown = 0
			}
		}
	}
	return nextX, nextY, nextZ, nextYaw
}

// stepHostileSkeletonAI advances a skeleton by one tick: chases players up to
// bow range (8..15 blocks) and fires ranged arrow attacks on a 40-tick cooldown.
func stepHostileSkeletonAI(
	chunks *world.Cache,
	rng *rand.Rand,
	mem *mobMemory,
	targets []playerTarget,
	x float64,
	feetY int,
	z float64,
	yaw float32,
) (nextX, nextY, nextZ float64, nextYaw float32, shootTarget *PlayerSession) {
	if mem.attackCooldown > 0 {
		mem.attackCooldown--
	}
	if mem.repathCooldown > 0 {
		mem.repathCooldown--
	}

	target, found := selectTargetWithinRange(targets, x, float64(feetY), z, SkeletonAggroRange)
	if !found {
		if mem.state == mobStateChase {
			mem.state = mobStateIdle
			mem.stateTicks = 20
			mem.waypoints = mem.waypoints[:0]
			mem.waypointIdx = 0
		}
		nextX, nextY, nextZ, nextYaw = stepWanderAI(chunks, rng, mem, x, feetY, z, yaw, SkeletonWanderSpeed)
		return nextX, nextY, nextZ, nextYaw, nil
	}

	mem.state = mobStateChase
	nextX, nextY, nextZ, nextYaw = stepHostileChaseToward(
		chunks, mem, x, feetY, z, yaw,
		target.x, target.y, target.z,
		SkeletonChaseSpeed, SkeletonIdealStopDist,
	)

	dist3D := math.Sqrt((target.x-nextX)*(target.x-nextX) + (target.y-nextY)*(target.y-nextY) + (target.z-nextZ)*(target.z-nextZ))
	if dist3D <= SkeletonBowRange && mem.attackCooldown <= 0 {
		shootTarget = target.session
		mem.attackCooldown = SkeletonShootCooldownTicks
	}
	return nextX, nextY, nextZ, nextYaw, shootTarget
}

// ShootSkeletonArrowAtPlayer fires a skeleton arrow at target, broadcasting the
// bow shoot sound and applying ranged arrow damage and knockback.
func (s *Server) ShootSkeletonArrowAtPlayer(skeletonID int32, skelX, skelY, skelZ float64, target *PlayerSession) float32 {
	if s == nil || target == nil || target.IsDead() {
		return 0
	}
	cx := int32(int64(math.Floor(skelX)) >> 4)
	cz := int32(int64(math.Floor(skelZ)) >> 4)
	s.BroadcastChunk(cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:entity.skeleton.shoot", SoundSourceHostile, skelX, skelY, skelZ, 1.0, 1.0, 0))
	return s.AttackPlayerFromMob(skeletonID, MobTypeSkeleton, skelX, skelZ, target, SkeletonArrowBaseDamage)
}

// stepHostileCreeperAI advances a creeper by one tick: chases players within
// 32 blocks, starts its 30-tick fuse when within 3 blocks (stopping movement
// while swelling), defuses if the player moves past 7 blocks, and explodes when
// the fuse reaches 30 ticks.
func stepHostileCreeperAI(
	chunks *world.Cache,
	rng *rand.Rand,
	mem *mobMemory,
	targets []playerTarget,
	x float64,
	feetY int,
	z float64,
	yaw float32,
) (nextX, nextY, nextZ float64, nextYaw float32, swellChanged bool, exploded bool) {
	if mem.repathCooldown > 0 {
		mem.repathCooldown--
	}

	maxSwell := CreeperFuseDurationTicks
	if mem.creeperMaxSwell > 0 {
		maxSwell = mem.creeperMaxSwell
	}

	if mem.creeperIgnited {
		if mem.creeperSwellDir != 1 {
			mem.creeperSwellDir = 1
			swellChanged = true
		}
		mem.creeperFuseTicks++
		if mem.creeperFuseTicks >= maxSwell {
			return x, float64(feetY), z, yaw, swellChanged, true
		}
		return x, float64(feetY), z, yaw, swellChanged, false
	}

	target, found := selectTargetWithinRange(targets, x, float64(feetY), z, CreeperAggroRange)
	if !found {
		if mem.creeperFuseTicks > 0 {
			if mem.creeperSwellDir != -1 {
				mem.creeperSwellDir = -1
				swellChanged = true
			}
			mem.creeperFuseTicks--
			if mem.creeperFuseTicks <= 0 {
				mem.creeperFuseTicks = 0
				mem.creeperSwellDir = 0
				swellChanged = true
			}
		}
		if mem.state == mobStateChase {
			mem.state = mobStateIdle
			mem.stateTicks = 20
			mem.waypoints = mem.waypoints[:0]
			mem.waypointIdx = 0
		}
		nextX, nextY, nextZ, nextYaw = stepWanderAI(chunks, rng, mem, x, feetY, z, yaw, CreeperWanderSpeed)
		return nextX, nextY, nextZ, nextYaw, swellChanged, false
	}

	mem.state = mobStateChase
	dx := target.x - x
	dy := target.y - float64(feetY)
	dz := target.z - z
	dist := math.Sqrt(dx*dx + dy*dy + dz*dz)

	nextYaw = yawToward(dx, dz)
	if math.IsNaN(float64(nextYaw)) {
		nextYaw = yaw
	}

	// Determine swell direction: ignite at <= 3.0 blocks, continue swelling while <= 7.0 blocks with line of sight.
	hasLOS := hasCreeperLineOfSight(chunks, x, float64(feetY), z, target.x, target.y, target.z)
	if hasLOS && (dist <= CreeperIgniteRange || (mem.creeperSwellDir > 0 && dist <= CreeperCancelRange)) {
		if mem.creeperSwellDir != 1 {
			mem.creeperSwellDir = 1
			swellChanged = true
		}
		mem.creeperFuseTicks++
		if mem.creeperFuseTicks >= maxSwell {
			return x, float64(feetY), z, nextYaw, swellChanged, true
		}
		// Creepers stand still while actively swelling.
		return x, float64(feetY), z, nextYaw, swellChanged, false
	}

	// Target is beyond ignite/cancel range: defuse if fuse was partially charged.
	if mem.creeperFuseTicks > 0 {
		if mem.creeperSwellDir != -1 {
			mem.creeperSwellDir = -1
			swellChanged = true
		}
		mem.creeperFuseTicks--
		if mem.creeperFuseTicks <= 0 {
			mem.creeperFuseTicks = 0
			mem.creeperSwellDir = 0
			swellChanged = true
		}
	}

	nextX, nextY, nextZ, nextYaw = stepHostileChaseToward(
		chunks, mem, x, feetY, z, yaw,
		target.x, target.y, target.z,
		CreeperChaseSpeed, 1.5,
	)
	return nextX, nextY, nextZ, nextYaw, swellChanged, false
}

// ComputeCreeperExplosionDamage calculates the base (Normal difficulty)
// explosion damage at distance dist from an explosion of radius, matching
// vanilla's linear falloff formula inside 2*radius.
func ComputeCreeperExplosionDamage(dist, radius float64) float32 {
	maxDiameter := radius * 2.0
	if maxDiameter <= 0 || dist >= maxDiameter {
		return 0
	}
	impact := 1.0 - (dist / maxDiameter)
	if impact <= 0 {
		return 0
	}
	raw := (impact*impact+impact)/2.0*7.0*maxDiameter + 1.0
	if raw > float64(CreeperMaxBaseDamage) {
		raw = float64(CreeperMaxBaseDamage)
	}
	return float32(raw)
}

var creeperChargedMap sync.Map // map[serverEntityKey]bool

// SetCreeperCharged sets whether the creeper with entityID is charged (explosion radius 6.0 instead of 3.0)
// and broadcasts Creeper.DATA_IS_POWERED (index 18) to nearby viewers.
func (s *Server) SetCreeperCharged(entityID int32, charged bool) {
	if entityID <= 0 {
		return
	}
	key := serverEntityKey{srv: s, entityID: entityID}
	if charged {
		creeperChargedMap.Store(key, true)
	} else {
		creeperChargedMap.Delete(key)
	}
	if s != nil && s.entities != nil {
		if ent := s.entities.Get(entityID); ent != nil && canonicalResourceName(ent.TypeName) == MobTypeCreeper {
			_, swellDir := s.CreeperFuseState(entityID)
			ignited := s.IsCreeperIgnited(entityID)
			cp := ent.ChunkPos()
			s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, protocol.PlaySetEntityData,
				EncodeCreeperEntityDataPacket(entityID, int32(swellDir), charged, ignited))
		}
	}
}

// IsCreeperCharged reports whether the creeper with entityID is charged.
func (s *Server) IsCreeperCharged(entityID int32) bool {
	if entityID <= 0 {
		return false
	}
	v, ok := creeperChargedMap.Load(serverEntityKey{srv: s, entityID: entityID})
	return ok && v == true
}

// ExplodeMob executes a mob-caused explosion at (x, y, z) in dimension with the
// given radius, createFire flag, and mobGriefing flag, delegating to DetonateExplosion.
func (s *Server) ExplodeMob(dimension string, x, y, z, radius float64, createFire, mobGriefing bool, attackerEntityID int32) ExplosionResult {
	if s == nil || radius <= 0 {
		return ExplosionResult{}
	}
	normDim := world.NormalizeDimension(dimension)
	sourceType := ""
	if s.entities != nil && attackerEntityID > 0 {
		if ent := s.entities.Get(attackerEntityID); ent != nil {
			sourceType = ent.TypeName
		}
	}
	cause := "explosion"
	if sourceType != "" {
		cause = mobAttackCauseName(sourceType)
	}
	breakBlocks := mobGriefing
	return s.DetonateExplosion(ExplosionOptions{
		Dimension:      normDim,
		X:              x,
		Y:              y,
		Z:              z,
		Radius:         radius,
		Category:       ExplosionSourceMob,
		DamageCause:    cause,
		SourceEntityID: attackerEntityID,
		SourceMobType:  sourceType,
		CausesFire:     createFire,
		BreakBlocks:    &breakBlocks,
	})
}

// DetonateGhastFireball detonates a Ghast fireball at (x, y, z) in dimension
// with vanilla radius 1.0 and createFire=true via ExplodeMob.
func (s *Server) DetonateGhastFireball(dimension string, x, y, z float64, fireballEntityID int32) ExplosionResult {
	if s == nil {
		return ExplosionResult{}
	}
	return s.ExplodeMob(dimension, x, y, z, GhastFireballExplosionRadius, true, s.MobGriefing() && s.CreeperBlockGriefing(), fireballEntityID)
}

// TriggerCreeperExplosion detonates the creeper with entityID at (x, y, z):
// removes the creeper entity and delegates to s.ExplodeMob (radius 3.0 normal,
// 6.0 if charged) for raycast shielding, blast damage/knockback, and block drops.
func (s *Server) TriggerCreeperExplosion(entityID int32, x, y, z float64) (playersDamaged int) {
	if s == nil {
		return 0
	}
	cx := int32(int64(math.Floor(x)) >> 4)
	cz := int32(int64(math.Floor(z)) >> 4)

	_, baseRadius := s.GetCreeperCustomConfig(entityID)
	radius := float64(baseRadius)
	wasCharged := s.IsCreeperCharged(entityID)
	if wasCharged {
		radius *= float64(CreeperChargedRadiusMultiplier)
	}
	s.SetCreeperCharged(entityID, false)

	var activeEffects []StatusEffectInstance
	if entityID > 0 {
		activeEffects = s.EntityEffects(entityID)
	}

	dim := world.DimensionOverworld
	if s.entities != nil && entityID > 0 {
		if ent := s.entities.Get(entityID); ent != nil {
			dim = ent.EffectiveDimension()
		}
		s.entities.Remove(entityID)
		s.BroadcastChunk(cx, cz, protocol.PlayRemoveEntities, encodeRemoveEntitiesPacket(nil, []int32{entityID}))
	}
	if len(activeEffects) > 0 {
		s.SpawnCreeperLingeringCloud(dim, x, y, z, activeEffects)
	}

	type preMobSnap struct {
		id       int32
		typeName string
		x, y, z  float64
	}
	var preMobs []preMobSnap
	if s.entities != nil {
		maxDiam := radius * 2.0
		for _, m := range s.entities.All() {
			if m.ID == entityID || m.IsItem() || m.IsExperienceOrb() || m.EffectiveDimension() != dim {
				continue
			}
			if s.MobHealth(m.ID) <= 0 {
				continue
			}
			if math.Hypot(m.X-x, m.Z-z) <= maxDiam+2.0 {
				preMobs = append(preMobs, preMobSnap{id: m.ID, typeName: m.TypeName, x: m.X, y: m.Y, z: m.Z})
			}
		}
	}

	canGrief := s.MobGriefing() && s.CreeperBlockGriefing()
	res := s.DetonateExplosion(ExplosionOptions{
		Dimension:      dim,
		X:              x,
		Y:              y,
		Z:              z,
		Radius:         radius,
		Category:       ExplosionSourceMob,
		DamageCause:    "creeper",
		SourceEntityID: entityID,
		SourceMobType:  MobTypeCreeper,
		CausesFire:     false,
		BreakBlocks:    &canGrief,
	})

	if s.entities != nil {
		for _, pm := range preMobs {
			if s.MobHealth(pm.id) <= 0 {
				s.entities.Remove(pm.id)
				mcpX := int32(int64(math.Floor(pm.x)) >> 4)
				mcpZ := int32(int64(math.Floor(pm.z)) >> 4)
				s.BroadcastDimensionChunk(dim, mcpX, mcpZ, protocol.PlayRemoveEntities,
					encodeRemoveEntitiesPacket(nil, []int32{pm.id}))
				if wasCharged && s.DoMobLoot() {
					if skullID, ok := CreeperHeadDropForVictim(pm.typeName); ok && skullID != "" {
						if stack := world.NewNamedItemStack(skullID, 1); !stack.IsEmpty() {
							_, _ = s.SpawnItemEntityInDimension(dim, pm.x, pm.y+0.25, pm.z, stack)
						}
					}
				}
			}
		}
	}
	return res.PlayersDamaged
}

// stepHostileSpiderAI advances a spider by one tick: neutral in bright daylight
// unless provoked, hostile in darkness/night (light <= 11), leaps toward target
// at 2..4 blocks, and bites within melee reach.
func (s *Server) stepHostileSpiderAI(
	chunks *world.Cache,
	rng *rand.Rand,
	mem *mobMemory,
	targets []playerTarget,
	x float64,
	feetY int,
	z float64,
	yaw float32,
) (nextX, nextY, nextZ float64, nextYaw float32, attackTarget *PlayerSession, leaped bool) {
	return s.stepHostileSpiderFamilyAI(MobTypeSpider, chunks, rng, mem, targets, x, feetY, z, yaw)
}

func (s *Server) stepHostileSpiderFamilyAI(
	spiderType string,
	chunks *world.Cache,
	rng *rand.Rand,
	mem *mobMemory,
	targets []playerTarget,
	x float64,
	feetY int,
	z float64,
	yaw float32,
) (nextX, nextY, nextZ float64, nextYaw float32, attackTarget *PlayerSession, leaped bool) {
	return s.stepHostileSpiderFamilyAIInDimension(world.DimensionOverworld, spiderType, chunks, rng, mem, targets, x, feetY, z, yaw)
}

func (s *Server) stepHostileSpiderFamilyAIInDimension(
	dimension string,
	spiderType string,
	chunks *world.Cache,
	rng *rand.Rand,
	mem *mobMemory,
	targets []playerTarget,
	x float64,
	feetY int,
	z float64,
	yaw float32,
) (nextX, nextY, nextZ float64, nextYaw float32, attackTarget *PlayerSession, leaped bool) {
	width, height, _ := SpiderDimensionsForType2612(spiderType)
	if mem.attackCooldown > 0 {
		mem.attackCooldown--
	}
	if mem.leapCooldown > 0 {
		mem.leapCooldown--
	}
	if mem.repathCooldown > 0 {
		mem.repathCooldown--
	}

	if s != nil {
		if _, ax, _, az, armOK := s.HasUnrolledArmadilloNearSpider(dimension, x, float64(feetY), z, SpiderArmadilloAvoidRange); armOK {
			awayX := x - ax
			awayZ := z - az
			dist := math.Hypot(awayX, awayZ)
			if dist < 1e-4 {
				awayX, dist = 1.0, 1.0
			}
			tx := x + (awayX/dist)*SpiderChaseSpeed
			tz := z + (awayZ/dist)*SpiderChaseSpeed
			nextYaw = yawToward(awayX, awayZ)
			if chunks != nil {
				if nx, ny, nz, stepOK := tryApplyHorizontalStepSized2612(chunks, x, feetY, z, tx, tz, width, height); stepOK {
					return nx, float64(ny), nz, nextYaw, nil, false
				}
			}
			return tx, float64(feetY), tz, nextYaw, nil, false
		}
	}

	// In vanilla Spider.SpiderAttackGoal.canContinueToUse(), a spider chasing in
	// bright daylight (`getLightLevelDependentMagicValue() >= 0.5F`, light >= 12)
	// has a 1/100 (`random.nextInt(100) == 0`) chance per tick to lose its target.
	if mem.provoked && mem.state == mobStateChase && !s.IsSpiderHostile(x, feetY, z, false) {
		if rng != nil && rng.Intn(SpiderDaylightDeaggroDenominator) == 0 {
			mem.provoked = false
		}
	}
	if !s.IsSpiderHostile(x, feetY, z, mem.provoked) {
		if mem.state == mobStateChase {
			mem.state = mobStateIdle
			mem.stateTicks = 20
			mem.waypoints = mem.waypoints[:0]
			mem.waypointIdx = 0
		}
		nextX, nextY, nextZ, nextYaw = stepWanderAI(chunks, rng, mem, x, feetY, z, yaw, SpiderWanderSpeed)
		return nextX, nextY, nextZ, nextYaw, nil, false
	}

	target, found := selectTargetWithinRange(targets, x, float64(feetY), z, SpiderAggroRange)
	if !found {
		if mem.state == mobStateChase {
			mem.state = mobStateIdle
			mem.stateTicks = 20
			mem.waypoints = mem.waypoints[:0]
			mem.waypointIdx = 0
		}
		nextX, nextY, nextZ, nextYaw = stepWanderAI(chunks, rng, mem, x, feetY, z, yaw, SpiderWanderSpeed)
		return nextX, nextY, nextZ, nextYaw, nil, false
	}

	mem.state = mobStateChase
	dx := target.x - x
	dz := target.z - z
	horizDist := math.Hypot(dx, dz)

	// Spider leap/pounce when 2..4 blocks away and leapCooldown == 0.
	speed := SpiderChaseSpeed
	if horizDist >= SpiderLeapMinDist && horizDist <= SpiderLeapMaxDist && mem.leapCooldown <= 0 {
		speed = SpiderLeapSpeed
		mem.leapCooldown = SpiderLeapCooldownTicks
		leaped = true
	}

	nextX, nextY, nextZ, nextYaw = stepHostileChaseTowardSized2612(
		chunks, mem, x, feetY, z, yaw,
		target.x, target.y, target.z,
		speed, SpiderAttackStopDist, width, height,
	)

	finalDX := target.x - nextX
	finalDY := math.Abs(target.y - nextY)
	finalDZ := target.z - nextZ
	finalHoriz := math.Hypot(finalDX, finalDZ)
	if finalHoriz <= SpiderAttackReach && finalDY <= SpiderAttackVerticalReach && mem.attackCooldown <= 0 {
		attackTarget = target.session
		mem.attackCooldown = SpiderAttackCooldownTicks
	}
	return nextX, nextY, nextZ, nextYaw, attackTarget, leaped
}

func mobAttackCauseName(mobType string) string {
	short := strings.TrimPrefix(canonicalResourceName(mobType), "minecraft:")
	if short == "" {
		return "mob"
	}
	return short
}

// stepHostileSkeletonAI3D advances a skeleton using bounded 3D A* pathfinding
// around walls and hazards while maintaining ranged bow distance.
func (s *Server) stepHostileSkeletonAI3D(
	dim string,
	chunks *world.Cache,
	rng *rand.Rand,
	mem *mobMemory,
	targets []playerTarget,
	x float64,
	feetY int,
	z float64,
	yaw float32,
) (nextX, nextY, nextZ float64, nextYaw float32, shootTarget *PlayerSession) {
	if mem.attackCooldown > 0 {
		mem.attackCooldown--
	}
	if mem.repathCooldown > 0 {
		mem.repathCooldown--
	}
	mem.cachedPath.TickCooldown()

	target, found := selectTargetWithinRangeInDim(targets, dim, x, float64(feetY), z, SkeletonAggroRange)
	if !found {
		if mem.state == mobStateChase {
			mem.state = mobStateIdle
			mem.stateTicks = 20
			mem.cachedPath.Clear()
			mem.waypoints = mem.waypoints[:0]
			mem.waypointIdx = 0
		}
		nextX, nextY, nextZ, nextYaw = s.stepWanderAI3D(dim, MobTypeSkeleton, chunks, rng, mem, x, feetY, z, yaw, SkeletonWanderSpeed)
		return nextX, nextY, nextZ, nextYaw, nil
	}

	mem.state = mobStateChase
	targetFeetY := int(math.Floor(target.y + 0.01))
	nextX, nextY, nextZ, nextYaw, _ = s.moveMobToward3D(
		dim, MobTypeSkeleton, chunks, mem,
		x, feetY, z,
		target.x, targetFeetY, target.z,
		SkeletonChaseSpeed, SkeletonIdealStopDist,
	)

	dist3D := math.Sqrt((target.x-nextX)*(target.x-nextX) + (target.y-nextY)*(target.y-nextY) + (target.z-nextZ)*(target.z-nextZ))
	if dist3D <= SkeletonBowRange && mem.attackCooldown <= 0 {
		shootTarget = target.session
		mem.attackCooldown = SkeletonShootCooldownTicks
	}
	return nextX, nextY, nextZ, nextYaw, shootTarget
}

// stepHostileCreeperAI3D advances a creeper using bounded 3D A* pathfinding
// around walls and hazards while managing fuse swell/defuse and detonation.
func (s *Server) stepHostileCreeperAI3D(
	dim string,
	chunks *world.Cache,
	rng *rand.Rand,
	mem *mobMemory,
	targets []playerTarget,
	x float64,
	feetY int,
	z float64,
	yaw float32,
) (nextX, nextY, nextZ float64, nextYaw float32, swellChanged bool, exploded bool) {
	if mem.repathCooldown > 0 {
		mem.repathCooldown--
	}
	mem.cachedPath.TickCooldown()

	maxSwell := CreeperFuseDurationTicks
	if mem.creeperMaxSwell > 0 {
		maxSwell = mem.creeperMaxSwell
	}

	if mem.creeperIgnited {
		if mem.creeperSwellDir != 1 {
			mem.creeperSwellDir = 1
			swellChanged = true
		}
		mem.creeperFuseTicks++
		if mem.creeperFuseTicks >= maxSwell {
			return x, float64(feetY), z, yaw, swellChanged, true
		}
		return x, float64(feetY), z, yaw, swellChanged, false
	}

	target, found := selectTargetWithinRangeInDim(targets, dim, x, float64(feetY), z, CreeperAggroRange)
	if !found {
		if mem.creeperFuseTicks > 0 {
			if mem.creeperSwellDir != -1 {
				mem.creeperSwellDir = -1
				swellChanged = true
			}
			mem.creeperFuseTicks--
			if mem.creeperFuseTicks <= 0 {
				mem.creeperFuseTicks = 0
				mem.creeperSwellDir = 0
				swellChanged = true
			}
		}
		if mem.state == mobStateChase {
			mem.state = mobStateIdle
			mem.stateTicks = 20
			mem.cachedPath.Clear()
			mem.waypoints = mem.waypoints[:0]
			mem.waypointIdx = 0
		}
		nextX, nextY, nextZ, nextYaw = s.stepWanderAI3D(dim, MobTypeCreeper, chunks, rng, mem, x, feetY, z, yaw, CreeperWanderSpeed)
		return nextX, nextY, nextZ, nextYaw, swellChanged, false
	}

	mem.state = mobStateChase
	dx := target.x - x
	dy := target.y - float64(feetY)
	dz := target.z - z
	dist := math.Sqrt(dx*dx + dy*dy + dz*dz)

	nextYaw = yawToward(dx, dz)
	if math.IsNaN(float64(nextYaw)) {
		nextYaw = yaw
	}

	hasLOS := hasCreeperLineOfSight(chunks, x, float64(feetY), z, target.x, target.y, target.z)
	if hasLOS && (dist <= CreeperIgniteRange || (mem.creeperSwellDir > 0 && dist <= CreeperCancelRange)) {
		if mem.creeperSwellDir != 1 {
			mem.creeperSwellDir = 1
			swellChanged = true
		}
		mem.creeperFuseTicks++
		if mem.creeperFuseTicks >= maxSwell {
			return x, float64(feetY), z, nextYaw, swellChanged, true
		}
		return x, float64(feetY), z, nextYaw, swellChanged, false
	}

	if mem.creeperFuseTicks > 0 {
		if mem.creeperSwellDir != -1 {
			mem.creeperSwellDir = -1
			swellChanged = true
		}
		mem.creeperFuseTicks--
		if mem.creeperFuseTicks <= 0 {
			mem.creeperFuseTicks = 0
			mem.creeperSwellDir = 0
			swellChanged = true
		}
	}

	targetFeetY := int(math.Floor(target.y + 0.01))
	nextX, nextY, nextZ, nextYaw, _ = s.moveMobToward3D(
		dim, MobTypeCreeper, chunks, mem,
		x, feetY, z,
		target.x, targetFeetY, target.z,
		CreeperChaseSpeed, 1.5,
	)
	return nextX, nextY, nextZ, nextYaw, swellChanged, false
}

func selectTargetWithinRangeInDim(targets []playerTarget, dim string, x, y, z, aggroRange float64) (playerTarget, bool) {
	maxDistSq := aggroRange * aggroRange
	bestSurvivalIdx := -1
	bestSurvivalDistSq := maxDistSq
	bestFallbackIdx := -1
	bestFallbackDistSq := maxDistSq

	for i := range targets {
		pt := &targets[i]
		if pt.session == nil || pt.health <= 0 || pt.gameMode == GameModeSpectator || pt.session.IsDead() {
			continue
		}
		if dim != "" && pt.dim != "" && pt.dim != dim {
			continue
		}
		dx := pt.x - x
		dy := pt.y - y
		dz := pt.z - z
		distSq := dx*dx + dy*dy + dz*dz
		if distSq > maxDistSq {
			continue
		}
		if pt.gameMode == GameModeSurvival || pt.gameMode == GameModeAdventure {
			if bestSurvivalIdx < 0 || distSq < bestSurvivalDistSq {
				bestSurvivalIdx = i
				bestSurvivalDistSq = distSq
			}
		} else if bestFallbackIdx < 0 || distSq < bestFallbackDistSq {
			bestFallbackIdx = i
			bestFallbackDistSq = distSq
		}
	}
	if bestSurvivalIdx >= 0 {
		return targets[bestSurvivalIdx], true
	}
	if bestFallbackIdx >= 0 {
		return targets[bestFallbackIdx], true
	}
	return playerTarget{}, false
}
