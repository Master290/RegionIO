package server

import (
	"math"
	"math/rand"
	"sync"

	"regionio/internal/world"
)

type deferredProjectileHit2612 struct {
	kind              uint8 // 1 = snowball->blaze, 2 = projectile->fireball
	projectileID      int32
	targetID          int32
	vx, vy, vz        float64
	consumeProjectile bool
}

type deferredCreeperExplosion struct {
	id      int32
	x, y, z float64
}

var cauldronEntitiesPool = sync.Pool{
	New: func() any {
		buf := make([]world.Entity, 0, 128)
		return &buf
	},
}

func (s *Server) hasManagedAquaticState(entityID int32) bool {
	if s == nil {
		return false
	}
	mgr := s.mobManagers.aquatic.Load()
	if mgr == nil {
		return false
	}
	mgr.mu.RLock()
	_, isFish := mgr.fish[entityID]
	_, isSquid := mgr.squids[entityID]
	_, isDolphin := mgr.dolphins[entityID]
	mgr.mu.RUnlock()
	return isFish || isSquid || isDolphin
}

func isCommonSafeMobFloor(st uint16) bool {
	return st == world.StateGrass || st == world.StateDirt || st == world.StateStone ||
		st == world.StateSand || st == world.StateBedrock
}

func (s *Server) tickMobsInCauldronsFast() {
	if s == nil || s.entities == nil {
		return
	}

	// Drain any pending fall damage and A* companion pet path overrides under a single lock.
	type pendingFall struct {
		id  int32
		dmg float32
	}
	type petOverride struct {
		id      int32
		x, y, z float64
		yaw     float32
	}
	var fallBuf [8]pendingFall
	var petBuf [8]petOverride
	falls := fallBuf[:0]
	pets := petBuf[:0]
	tr := s.entityTracker()
	tr.mu.Lock()
	for id, m := range tr.mobStates {
		if m == nil {
			continue
		}
		if m.pendingFallDamage > 0 {
			falls = append(falls, pendingFall{id: id, dmg: m.pendingFallDamage})
			m.pendingFallDamage = 0
		}
		if m.petPathOverride {
			pets = append(pets, petOverride{id: id, x: m.petOverrideX, y: m.petOverrideY, z: m.petOverrideZ, yaw: m.petOverrideYaw})
			m.petPathOverride = false
		}
	}
	tr.mu.Unlock()
	for _, po := range pets {
		s.entities.Update(po.id, func(e *world.Entity) {
			e.X, e.Y, e.Z = po.x, po.y, po.z
			e.Yaw, e.HeadYaw = po.yaw, po.yaw
			e.OnGround = true
		})
	}
	for _, pf := range falls {
		s.DamageMobWithSource(pf.id, pf.dmg, "fall", 0)
	}

	bufPtr := cauldronEntitiesPool.Get().(*[]world.Entity)
	allEnts := s.entities.AppendAll((*bufPtr)[:0])
	defer func() {
		clear(allEnts)
		*bufPtr = allEnts[:0]
		cauldronEntitiesPool.Put(bufPtr)
	}()

	for i := range allEnts {
		mob := &allEnts[i]
		if mob.IsItem() || isBoatOrRaftEntityType(mob.TypeName) {
			s.StepEntityFluidAndBubbleColumn(mob.ID)
			continue
		}
		if mob.IsExperienceOrb() || mob.TypeName == EntityTypeFishingBobber || IsDecorationEntity(mob.TypeName) ||
			IsStandardProjectileEntityType(mob.TypeName) || IsWindChargeEntityType(mob.TypeName) ||
			mob.TypeName == EntityTypeLlamaSpit || mob.TypeName == EntityTypeLightning || IsVehicleEntity(mob.TypeName) {
			continue
		}
		s.StepEntityFluidAndBubbleColumn(mob.ID)
		dim := mob.EffectiveDimension()
		cache := s.chunksForDim(dim)
		if cache == nil {
			continue
		}
		dimMinY := cache.MinY()
		if mob.Y < float64(dimMinY-64) {
			_, _, _ = s.stepMobHazardsAndDrowning(mob.ID, false)
			continue
		}
		bx := int(math.Floor(mob.X))
		by := int(math.Floor(mob.Y))
		bz := int(math.Floor(mob.Z))
		if by < world.MinY || by >= world.MinY+world.WorldHeight {
			continue
		}
		if !cache.IsChunkLoaded(int32(bx>>4), int32(bz>>4)) {
			continue
		}
		blk := cache.GetBlock(bx, by, bz)
		if blk != world.StateAir {
			if IsCauldronBlock(blk) {
				s.HandleEntityInsideCauldron(dim, mob.ID, bx, by, bz, s.IsEntityOnFire(mob.ID))
			}
			if world.BlockName(blk) == "minecraft:tripwire" {
				s.OnEntityStepTripwire(dim, bx, by, bz)
			}
		}
		var fireDamaged bool
		if !IsFireImmuneMob(mob.TypeName) && !s.HasEntityEffect(mob.ID, EffectFireResistance) {
			if dmg, ok := s.CampfireContactDamageAt(dim, bx, by, bz); ok && dmg > 0 {
				s.applyEnvironmentalPanicDamageToMob(mob, dmg)
				fireDamaged = true
			} else if fDmg, fOK := s.FireDamageAtPosition(dim, mob.X, mob.Y, mob.Z, 0.6, 1.8); fOK && fDmg > 0 {
				s.applyEnvironmentalPanicDamageToMob(mob, fDmg)
				fireDamaged = true
			}
		}
		if fireDamaged {
			tr.mu.Lock()
			if mm := tr.mobStateFor(mob.ID, tr.aiTickID); mm != nil {
				mm.hazardHurtCooldown = MobHazardHurtCooldownTicks
			}
			tr.mu.Unlock()
		}

		// Zero-alloc fast-path skip for mobs standing safely in open air on normal solid ground.
		if blk == world.StateAir && mob.OnGround && !s.IsEntityOnFire(mob.ID) && !SuffocatesOutOfWaterMob(mob.TypeName) {
			eyeY := by + 1
			belowY := by - 1
			if eyeY < world.MinY+world.WorldHeight && belowY >= world.MinY &&
				cache.GetBlock(bx, eyeY, bz) == world.StateAir &&
				isCommonSafeMobFloor(cache.GetBlock(bx, belowY, bz)) {
				// Only enter full hazard pass if an adjacent horizontal block overlapping AABB+0.05 is non-air (e.g. cactus).
				fx := mob.X - float64(bx)
				fz := mob.Z - float64(bz)
				nearNonAir := false
				if fx < 0.45 && cache.IsChunkLoaded(int32((bx-1)>>4), int32(bz>>4)) && cache.GetBlock(bx-1, by, bz) != world.StateAir {
					nearNonAir = true
				} else if fx > 0.55 && cache.IsChunkLoaded(int32((bx+1)>>4), int32(bz>>4)) && cache.GetBlock(bx+1, by, bz) != world.StateAir {
					nearNonAir = true
				} else if fz < 0.45 && cache.IsChunkLoaded(int32(bx>>4), int32((bz-1)>>4)) && cache.GetBlock(bx, by, bz-1) != world.StateAir {
					nearNonAir = true
				} else if fz > 0.55 && cache.IsChunkLoaded(int32(bx>>4), int32((bz+1)>>4)) && cache.GetBlock(bx, by, bz+1) != world.StateAir {
					nearNonAir = true
				}
				if !nearNonAir {
					continue
				}
			}
		}
		checkOutOfWater := SuffocatesOutOfWaterMob(mob.TypeName) && !s.hasManagedAquaticState(mob.ID)
		_, _, _ = s.stepMobHazardsAndDrowning(mob.ID, checkOutOfWater)
	}
}

func (t *EntityTracker) currentAITickID() uint64 {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	id := t.aiTickID
	t.mu.Unlock()
	return id
}

func (t *EntityTracker) findNearestFelineLocked(dim string, x, y, z, radius float64) (fx, fz float64, found bool) {
	if len(t.felineBuf) == 0 || radius <= 0 {
		return 0, 0, false
	}
	maxDistSq := radius * radius
	bestDistSq := maxDistSq + 1.0
	for i := range t.felineBuf {
		f := &t.felineBuf[i]
		if f.dim != dim {
			continue
		}
		dx := f.x - x
		dy := f.y - y
		dz := f.z - z
		dSq := dx*dx + dy*dy + dz*dz
		if dSq <= maxDistSq && dSq < bestDistSq {
			bestDistSq = dSq
			fx, fz = f.x, f.z
			found = true
		}
	}
	return fx, fz, found
}

func (t *EntityTracker) findNearestUnrolledArmadilloLocked(s *Server, dim string, x, y, z, radius float64) (ax, az float64, found bool) {
	if len(t.armadilloBuf) == 0 || radius <= 0 {
		return 0, 0, false
	}
	maxDistSq := radius * radius
	bestDistSq := maxDistSq + 1.0
	for i := range t.armadilloBuf {
		a := &t.armadilloBuf[i]
		if a.dim != dim {
			continue
		}
		if s.IsArmadilloRolledUp(a.id) {
			continue
		}
		dx := a.x - x
		dy := a.y - y
		dz := a.z - z
		dSq := dx*dx + dy*dy + dz*dz
		if dSq <= maxDistSq && dSq < bestDistSq {
			bestDistSq = dSq
			ax, az = a.x, a.z
			found = true
		}
	}
	return ax, az, found
}

func (t *EntityTracker) stepHostileSpiderFamilyLocked(
	s *Server,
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

	if s != nil && len(t.armadilloBuf) > 0 {
		if ax, az, armOK := t.findNearestUnrolledArmadilloLocked(s, dimension, x, float64(feetY), z, SpiderArmadilloAvoidRange); armOK {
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

func (t *EntityTracker) stepEntitiesLocked(s *Server, rng *rand.Rand) ([]deferredProjectileHit2612, []deferredCreeperExplosion, uint32) {
	var projHits []deferredProjectileHit2612
	var creeperExplosions []deferredCreeperExplosion
	t.aiTickID++
	aiTick := t.aiTickID
	t.playerTargets = s.appendPlayerTargets(t.playerTargets[:0])
	t.allEntitiesBuf = s.entities.AppendAll(t.allEntitiesBuf[:0])
	t.felineBuf = t.felineBuf[:0]
	t.armadilloBuf = t.armadilloBuf[:0]

	var present uint32
	villagerCount := 0
	for i := range t.allEntitiesBuf {
		e := &t.allEntitiesBuf[i]
		norm := canonicalNameFast(e.TypeName)
		switch norm {
		case MobTypeIronGolem:
			present |= tickPresIronGolem
		case MobTypeSnowGolem:
			present |= tickPresSnowGolem
		case MobTypeBat:
			present |= tickPresBat
		case MobTypeNautilus, MobTypeZombieNautilus:
			present |= tickPresNautilus
		case MobTypeVillager:
			villagerCount++
		case MobTypeSniffer:
			present |= tickPresSniffer
		case MobTypeArmadillo:
			present |= tickPresArmadillo
			t.armadilloBuf = append(t.armadilloBuf, tickSpatialRef{
				id: e.ID, dim: e.EffectiveDimension(), x: e.X, y: e.Y, z: e.Z,
			})
		case MobTypeCamel, MobTypeCamelHusk:
			present |= tickPresCamel
		case MobTypeBreeze:
			present |= tickPresBreeze
		case MobTypeAllay:
			present |= tickPresAllay
		case MobTypeFrog:
			present |= tickPresFrog
		case MobTypeTadpole:
			present |= tickPresTadpole
		case MobTypeAxolotl:
			present |= tickPresAxolotl
		case MobTypeGoat:
			present |= tickPresGoat
		case MobTypeBee:
			present |= tickPresBee
		case MobTypeCat, MobTypeOcelot:
			t.felineBuf = append(t.felineBuf, tickSpatialRef{
				id: e.ID, dim: e.EffectiveDimension(), x: e.X, y: e.Y, z: e.Z,
			})
		case MobTypeHusk, MobTypeZombie, MobTypeDrowned, MobTypeSkeleton, MobTypeStray, MobTypeWitherSkeleton, MobTypeSilverfish:
			present |= tickPresUndeadOrSilverfish
		default:
			if IsStandardProjectileEntityType(norm) {
				present |= tickPresUndeadOrSilverfish
			}
		}
	}
	if villagerCount >= VillagerGolemPanicCount {
		present |= tickPresVillagerGolemPanic
	}

	for i := range t.allEntitiesBuf {
		snapshot := &t.allEntitiesBuf[i]

		if snapshot.IsItem() {
			yBelow := int(math.Floor(snapshot.Y - 0.1))
			blockBelow := s.chunks.GetBlock(int(math.Floor(snapshot.X)), yBelow, int(math.Floor(snapshot.Z)))
			dim := snapshot.EffectiveDimension()
			cache := s.chunksForDim(dim)
			bx, by, bz := int(math.Floor(snapshot.X)), int(math.Floor(snapshot.Y)), int(math.Floor(snapshot.Z))
			if cache != nil {
				curVX := float64(snapshot.VelocityX) / 8000.0
				curVY := float64(snapshot.VelocityY) / 8000.0
				curVZ := float64(snapshot.VelocityZ) / 8000.0
				if nvx, nvy, nvz, inBC := cache.BubbleColumnVelocityAt(bx, by, bz, curVX, curVY, curVZ); inBC {
					s.entities.Update(snapshot.ID, func(e *world.Entity) {
						e.OnGround = false
						e.VelocityX = clampVelocityShort(nvx)
						e.VelocityY = clampVelocityShort(nvy)
						e.VelocityZ = clampVelocityShort(nvz)
						e.Y += nvy
						if e.PickupDelay > 0 {
							e.PickupDelay--
						}
						e.Age++
					})
					continue
				}
			}
			s.entities.Update(snapshot.ID, func(e *world.Entity) {
				if isPassableBlock(blockBelow) || blockBelow == world.StateWater {
					e.OnGround = false
					if cache != nil && cache.FluidHeightAt(bx, by, bz) > 0 {
						// Items float upward gently when submerged in water.
						e.VelocityY += 40
						if e.VelocityY > 480 {
							e.VelocityY = 480
						}
					} else {
						e.VelocityY -= 80
						if e.VelocityY < -3000 {
							e.VelocityY = -3000
						}
					}
					e.Y += float64(e.VelocityY) / 8000.0
				} else {
					e.OnGround = true
					e.VelocityY = 0
					e.Y = float64(yBelow + 1)
				}
				if e.PickupDelay > 0 {
					e.PickupDelay--
				}
				e.Age++
			})
			continue
		}
		if snapshot.TypeName == EntityTypeFishingBobber || snapshot.IsExperienceOrb() || IsDecorationEntity(snapshot.TypeName) || IsWindChargeEntityType(snapshot.TypeName) || snapshot.TypeName == EntityTypeLlamaSpit || snapshot.TypeName == EntityTypeLightning || snapshot.TypeName == EntityTypeEvokerFangs || IsFireballEntityType(snapshot.TypeName) || snapshot.TypeName == EntityTypeShulkerBullet {
			continue
		}
		if IsStandardProjectileEntityType(snapshot.TypeName) && !s.IsDrownedThrownTrident2612(snapshot.ID) {
			if snapshot.VelocityX != 0 || snapshot.VelocityY != 0 || snapshot.VelocityZ != 0 {
				vx := float64(snapshot.VelocityX) / 8000.0
				vy := float64(snapshot.VelocityY) / 8000.0
				vz := float64(snapshot.VelocityZ) / 8000.0
				nx, ny, nz := snapshot.X+vx, snapshot.Y+vy, snapshot.Z+vz
				dim := snapshot.EffectiveDimension()
				hitProjectileTarget := false
				projCanon := canonicalNameFast(snapshot.TypeName)
				for j := range t.allEntitiesBuf {
					cand := &t.allEntitiesBuf[j]
					if cand.ID == snapshot.ID || cand.EffectiveDimension() != dim {
						continue
					}
					candCanon := canonicalNameFast(cand.TypeName)
					if candCanon == MobTypeEnderman {
						if math.Abs(cand.X-nx) <= 1.0 && ny >= cand.Y-0.2 && ny <= cand.Y+EndermanHeight && math.Abs(cand.Z-nz) <= 1.0 {
							s.TryEndermanDodgeProjectile(cand.ID, snapshot.TypeName, rng)
						}
					} else if candCanon == MobTypeBreeze && CanBreezeDeflectProjectile(projCanon) {
						if math.Abs(cand.X-nx) <= 0.7 && ny >= cand.Y-0.2 && ny <= cand.Y+BreezeHeight+0.2 && math.Abs(cand.Z-nz) <= 0.7 {
							projHits = append(projHits, deferredProjectileHit2612{
								kind:         3,
								projectileID: snapshot.ID,
								targetID:     cand.ID,
								vx:           vx,
								vy:           vy,
								vz:           vz,
							})
							hitProjectileTarget = true
							break
						}
					} else if candCanon == MobTypeBlaze && projCanon == "minecraft:snowball" {
						if math.Abs(cand.X-nx) <= 0.8 && ny >= cand.Y-0.2 && ny <= cand.Y+BlazeHeight2612 && math.Abs(cand.Z-nz) <= 0.8 {
							projHits = append(projHits, deferredProjectileHit2612{
								kind:         1,
								projectileID: snapshot.ID,
								targetID:     cand.ID,
							})
							hitProjectileTarget = true
							break
						}
					} else if candCanon == EntityTypeFireball {
						if math.Abs(cand.X-nx) <= 1.0 && ny >= cand.Y-1.0 && ny <= cand.Y+2.0 && math.Abs(cand.Z-nz) <= 1.0 {
							projHits = append(projHits, deferredProjectileHit2612{
								kind:              2,
								projectileID:      snapshot.ID,
								targetID:          cand.ID,
								vx:                vx,
								vy:                vy,
								vz:                vz,
								consumeProjectile: projCanon == "minecraft:snowball" || projCanon == "minecraft:egg",
							})
							hitProjectileTarget = true
							break
						}
					} else if candCanon == EntityTypeShulkerBullet {
						if math.Abs(cand.X-nx) <= 0.8 && ny >= cand.Y-0.5 && ny <= cand.Y+0.8 && math.Abs(cand.Z-nz) <= 0.8 {
							projHits = append(projHits, deferredProjectileHit2612{
								kind:              4,
								projectileID:      snapshot.ID,
								targetID:          cand.ID,
								consumeProjectile: projCanon != "minecraft:trident",
							})
							hitProjectileTarget = true
							break
						}
					}
				}
				if hitProjectileTarget {
					continue
				}
				if cache := s.chunksForDim(dim); cache != nil {
					bx, by, bz := int(math.Floor(nx)), int(math.Floor(ny)), int(math.Floor(nz))
					if by >= world.MinY && by < world.MinY+world.WorldHeight {
						blk := cache.GetBlock(bx, by, bz)
						if world.IsPowderSnowBlock(blk) && s.IsEntityOnFire(snapshot.ID) {
							if s.ExtinguishBurningProjectileInPowderSnow(dim, bx, by, bz, true, s.MobGriefing()) {
								blk = cache.GetBlock(bx, by, bz)
							}
							s.SetEntityFireTicks(snapshot.ID, 0)
						}
						if (!isPassableBlock(blk) && blk != world.StateWater) || world.IsWoodenButtonBlock(blk) || world.IsBellBlock(blk) || world.IsChorusFlowerBlock(blk) {
							_, _ = s.OnProjectileBlockImpact(dim, bx, by, bz, snapshot.X, snapshot.Y, snapshot.Z, nx, ny, nz, snapshot.ID, snapshot.TypeName)
							s.entities.Update(snapshot.ID, func(e *world.Entity) {
								e.X, e.Y, e.Z = nx, ny, nz
								e.VelocityX, e.VelocityY, e.VelocityZ = 0, 0, 0
								e.OnGround = true
							})
							continue
						}
					}
				}
				vy = (vy - 0.05) * 0.99
				vx *= 0.99
				vz *= 0.99
				s.entities.Update(snapshot.ID, func(e *world.Entity) {
					e.X, e.Y, e.Z = nx, ny, nz
					e.VelocityX = clampVelocityShort(vx)
					e.VelocityY = clampVelocityShort(vy)
					e.VelocityZ = clampVelocityShort(vz)
				})
			}
			continue
		}
		if IsBossOrBossSupportEntity(snapshot.TypeName) {
			if snapshot.TypeName == MobTypeWither || snapshot.TypeName == MobTypeEnderDragon {
				_ = t.mobStateFor(snapshot.ID, aiTick)
			}
			continue
		}
		if snapshot.TypeName == MobTypeWarden || snapshot.TypeName == MobTypeCreaking || snapshot.TypeName == MobTypeRabbit || snapshot.TypeName == MobTypePhantom || snapshot.TypeName == MobTypeBreeze || snapshot.TypeName == MobTypeAllay || snapshot.TypeName == MobTypeBee || snapshot.TypeName == MobTypeVex || snapshot.TypeName == MobTypeEnderman || snapshot.TypeName == MobTypeEndermite || snapshot.TypeName == MobTypeBlaze || snapshot.TypeName == MobTypeGhast || snapshot.TypeName == MobTypeMagmaCube || snapshot.TypeName == MobTypeSlime || snapshot.TypeName == MobTypeBat || snapshot.TypeName == MobTypeNautilus || snapshot.TypeName == MobTypeZombieNautilus || snapshot.TypeName == MobTypeHappyGhast || snapshot.TypeName == MobTypeParched || snapshot.TypeName == MobTypeCamelHusk || snapshot.TypeName == MobTypeGuardian || snapshot.TypeName == MobTypeElderGuardian || snapshot.TypeName == MobTypeShulker || snapshot.TypeName == MobTypeDrowned || snapshot.TypeName == MobTypeHusk || snapshot.TypeName == MobTypeStray || snapshot.TypeName == MobTypeWitherSkeleton || snapshot.TypeName == MobTypeSilverfish || snapshot.TypeName == MobTypeStrider {
			mem := t.mobStateFor(snapshot.ID, aiTick)
			if !mem.healthInit {
				mem.healthInit = true
				if snapshot.TypeName == MobTypeMagmaCube || snapshot.TypeName == MobTypeSlime {
					sz := s.SlimeSize(snapshot.ID)
					mem.health = float32(sz * sz)
				} else {
					mem.health = ResolveMobMaxHealth(snapshot.TypeName)
				}
				mem.lastHealth = mem.health
			} else if mem.health < mem.lastHealth {
				mem.lastHealth = mem.health
				if snapshot.TypeName == MobTypeRabbit || snapshot.TypeName == MobTypeStrider {
					dur := AnimalPanicDurationTicks
					if rng != nil {
						dur += rng.Intn(AnimalPanicMaxDurationTicks - AnimalPanicDurationTicks + 1)
					}
					mem.panicTicks = dur
				}
			}
			if mem.breedCooldown > 0 {
				mem.breedCooldown--
			}
			if mem.inLoveTicks > 0 {
				mem.inLoveTicks--
			}
			// Run PanicGoal / TemptGoal / FollowParentGoal for rabbit, bee, and strider without overriding idle dedicated AI.
			if snapshot.TypeName == MobTypeRabbit || snapshot.TypeName == MobTypeBee || snapshot.TypeName == MobTypeStrider {
				dim := snapshot.EffectiveDimension()
				chunks := s.chunksForDim(dim)
				feetY := int(math.Floor(snapshot.Y + 0.01))
				baseSpeed := animalWanderSpeed(snapshot.TypeName)
				mem.cachedPath.TickCooldown()
				if mem.panicTicks > 0 {
					mem.panicTicks--
					nx, ny, nz, nyaw := s.stepPanicGoal(dim, snapshot.TypeName, snapshot.ID, chunks, rng, mem, snapshot.X, feetY, snapshot.Z, snapshot.Yaw, baseSpeed)
					if nx != snapshot.X || ny != snapshot.Y || nz != snapshot.Z || nyaw != snapshot.Yaw {
						s.entities.Update(snapshot.ID, func(e *world.Entity) {
							e.X, e.Y, e.Z, e.Yaw, e.HeadYaw = nx, ny, nz, nyaw, nyaw
						})
					}
				} else if len(t.playerTargets) > 0 {
					if temptTarget, ok := findTemptingPlayerInDim(t.playerTargets, dim, snapshot.TypeName, snapshot.X, float64(feetY), snapshot.Z); ok {
						targetFeetY := int(math.Floor(temptTarget.y + 0.01))
						nx, ny, nz, nyaw, moved := s.moveMobToward3D(dim, snapshot.TypeName, chunks, mem, snapshot.X, feetY, snapshot.Z, temptTarget.x, targetFeetY, temptTarget.z, baseSpeed*1.1, AnimalTemptStopDist)
						if moved || nyaw != snapshot.Yaw {
							s.entities.Update(snapshot.ID, func(e *world.Entity) {
								e.X, e.Y, e.Z, e.Yaw, e.HeadYaw = nx, ny, nz, nyaw, nyaw
							})
						}
					} else if mem.ageTicks < 0 {
						if nx, ny, nz, nyaw, active := s.stepFollowParentGoal(dim, snapshot.TypeName, snapshot.ID, chunks, mem, t.allEntitiesBuf, t.mobStates, snapshot.X, feetY, snapshot.Z, snapshot.Yaw, baseSpeed); active {
							s.entities.Update(snapshot.ID, func(e *world.Entity) {
								e.X, e.Y, e.Z, e.Yaw, e.HeadYaw = nx, ny, nz, nyaw, nyaw
							})
						}
					}
				} else if mem.ageTicks < 0 {
					if nx, ny, nz, nyaw, active := s.stepFollowParentGoal(dim, snapshot.TypeName, snapshot.ID, chunks, mem, t.allEntitiesBuf, t.mobStates, snapshot.X, feetY, snapshot.Z, snapshot.Yaw, baseSpeed); active {
						s.entities.Update(snapshot.ID, func(e *world.Entity) {
							e.X, e.Y, e.Z, e.Yaw, e.HeadYaw = nx, ny, nz, nyaw, nyaw
						})
					}
				}
			}
			continue
		}

		mem := t.mobStateFor(snapshot.ID, aiTick)
		if !mem.healthInit {
			mem.healthInit = true
			if IsEquineOrLlamaMob(snapshot.TypeName) {
				mem.health = s.EquineMaxHealth(snapshot.ID)
			} else {
				mem.health = ResolveMobMaxHealth(snapshot.TypeName)
			}
			mem.lastHealth = mem.health
		} else if mem.health < mem.lastHealth {
			mem.lastHealth = mem.health
			if IsSpiderFamilyMob(snapshot.TypeName) {
				mem.provoked = true
			} else if IsPassiveAnimal(snapshot.TypeName) || snapshot.TypeName == MobTypeArmadillo || IsEquineOrLlamaMob(snapshot.TypeName) ||
				snapshot.TypeName == MobTypeGoat || snapshot.TypeName == MobTypeCamel || snapshot.TypeName == MobTypeSniffer ||
				snapshot.TypeName == MobTypeTurtle || snapshot.TypeName == MobTypeFrog || snapshot.TypeName == MobTypeAxolotl {
				dur := AnimalPanicDurationTicks
				if rng != nil {
					dur += rng.Intn(AnimalPanicMaxDurationTicks - AnimalPanicDurationTicks + 1)
				}
				mem.panicTicks = dur
			}
		}
		if s.EntityMountedVehicle(snapshot.ID) > 0 {
			continue
		}
		dim := snapshot.EffectiveDimension()
		chunks := s.chunksForDim(dim)
		if chunks == nil {
			chunks = s.chunks
		}
		bx := int(math.Floor(snapshot.X))
		bz := int(math.Floor(snapshot.Z))
		yBelow := int(math.Floor(snapshot.Y - 0.1))
		blockBelow := chunks.GetBlock(bx, yBelow, bz)
		if isPassableBlock(blockBelow) || blockBelow == world.StateWater {
			if snapshot.TypeName == MobTypeStrider && world.BlockName(blockBelow) == "minecraft:lava" {
				// Striders walk on top of lava without sinking!
				mem.fallDistance = 0
				s.entities.Update(snapshot.ID, func(e *world.Entity) {
					e.OnGround = true
					e.VelocityY = 0
					e.Y = float64(yBelow + 1)
				})
			} else {
				if mem.attackCooldown > 0 {
					mem.attackCooldown--
				}
				by := int(math.Floor(snapshot.Y))
				curVX := float64(snapshot.VelocityX) / 8000.0
				curVY := float64(snapshot.VelocityY) / 8000.0
				curVZ := float64(snapshot.VelocityZ) / 8000.0
				if nvx, nvy, nvz, inBC := chunks.BubbleColumnVelocityAt(bx, by, bz, curVX, curVY, curVZ); inBC {
					mem.fallDistance = 0
					s.entities.Update(snapshot.ID, func(e *world.Entity) {
						e.OnGround = false
						e.VelocityX = clampVelocityShort(nvx)
						e.VelocityY = clampVelocityShort(nvy)
						e.VelocityZ = clampVelocityShort(nvz)
						e.Y += nvy
					})
					continue
				}
				feetSt := world.StateAir
				if by >= world.MinY && by < world.MinY+world.WorldHeight {
					feetSt = chunks.GetBlock(bx, by, bz)
				}
				if isFallResetBlockState(feetSt) || isWaterOrBubbleOrWaterloggedState(blockBelow) {
					mem.fallDistance = 0
				}
				if isWaterOrBubbleOrWaterloggedState(feetSt) || isWaterOrBubbleOrWaterloggedState(blockBelow) {
					// Water buoyancy & swimming drag.
					opts := MobPathOptionsForMob(snapshot.TypeName, s.Difficulty())
					nextVY := curVY
					if opts.Aquatic {
						nextVY *= MobWaterDrag
					} else if opts.CanSwim {
						nextVY = (curVY + MobWaterBuoyancyPerTick) * MobWaterDrag
						if nextVY > 0.12 {
							nextVY = 0.12
						}
					} else {
						nextVY = (curVY - 0.02) * MobWaterDrag
					}
					s.entities.Update(snapshot.ID, func(e *world.Entity) {
						e.OnGround = false
						e.VelocityY = clampVelocityShort(nextVY)
						e.Y += nextVY
					})
					continue
				}
				// Vanilla gravity (-0.08/tick with 0.98 drag), slow falling for gliding/flapping mobs.
				nextVY := (curVY - MobGravityPerTick) * MobVerticalDrag
				if IsSlowFallingMob(snapshot.TypeName) && nextVY < MobSlowFallTerminalVY {
					nextVY = MobSlowFallTerminalVY
					mem.fallDistance = 0
				}
				nextY := snapshot.Y + nextVY
				if nextVY < 0 && !IsSlowFallingMob(snapshot.TypeName) && !isFallResetBlockState(feetSt) {
					mem.fallDistance += snapshot.Y - nextY
				}
				s.entities.Update(snapshot.ID, func(e *world.Entity) {
					e.OnGround = false
					e.VelocityY = clampVelocityShort(nextVY)
					e.Y = nextY
				})
				continue
			}
		} else if mem.fallDistance > 0 {
			// Mob just landed on a solid block: queue vanilla fall damage!
			landingSt := blockBelow
			by := int(math.Floor(snapshot.Y))
			if by >= world.MinY && by < world.MinY+world.WorldHeight {
				if feetSt := chunks.GetBlock(bx, by, bz); isFallResetBlockState(feetSt) {
					landingSt = feetSt
				}
			}
			if fd := ComputeMobFallDamage(snapshot.TypeName, mem.fallDistance, landingSt); fd > 0 && s.FallDamage() {
				mem.pendingFallDamage += fd
			}
			mem.fallDistance = 0
		}

		feetY := yBelow + 1
		var (
			nextX        = snapshot.X
			nextY        = float64(feetY)
			nextZ        = snapshot.Z
			nextYaw      = snapshot.Yaw
			attackTarget *PlayerSession
			shootTarget  *PlayerSession
			attackDmg    = ZombieAttackDamage
			swellChanged bool
			swellDir     int8
			exploded     bool
			leaped       bool
		)
		switch snapshot.TypeName {
		case MobTypeZombie:
			nextX, nextY, nextZ, nextYaw, attackTarget = s.stepHostileZombieAI3D(
				dim, MobTypeZombie, chunks, rng, mem, t.playerTargets,
				snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
			)
			attackDmg = ZombieAttackDamage
		case MobTypeSkeleton:
			if !s.IsSkeletonHoldingBow(snapshot.ID) {
				nextX, nextY, nextZ, nextYaw, attackTarget = s.stepHostileZombieAI3D(
					dim, MobTypeSkeleton, chunks, rng, mem, t.playerTargets,
					snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
				)
				attackDmg = ZombieAttackDamage
			} else {
				nextX, nextY, nextZ, nextYaw, shootTarget = s.stepHostileSkeletonAI3D(
					dim, chunks, rng, mem, t.playerTargets,
					snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
				)
				if shootTarget != nil && s.Difficulty() == DifficultyHard {
					mem.attackCooldown = SkeletonHardAttackIntervalTicks
				}
			}
		case MobTypeBogged:
			if !s.IsSkeletonHoldingBow(snapshot.ID) {
				nextX, nextY, nextZ, nextYaw, attackTarget = s.stepHostileZombieAI3D(
					dim, MobTypeBogged, chunks, rng, mem, t.playerTargets,
					snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
				)
				attackDmg = ZombieAttackDamage
			} else {
				nextX, nextY, nextZ, nextYaw, shootTarget = s.stepHostileBoggedAI(
					chunks, rng, mem, t.playerTargets,
					snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
				)
			}
		case MobTypeCreeper:
			if fx, fz, ok := t.findNearestFelineLocked(dim, snapshot.X, float64(feetY), snapshot.Z, CatCreeperRepelRange); ok {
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
					swellDir = mem.creeperSwellDir
				} else if mem.creeperSwellDir != 0 {
					mem.creeperSwellDir = 0
					swellChanged = true
					swellDir = 0
				}
				awayX := snapshot.X - fx
				awayZ := snapshot.Z - fz
				dist := math.Hypot(awayX, awayZ)
				if dist < 1e-4 {
					awayX = 1.0
					dist = 1.0
				}
				speedMod := CreeperAvoidCatWalkSpeedModifier
				if dist*dist < CreeperAvoidCatSprintDistSqThreshold {
					speedMod = CreeperAvoidCatSprintSpeedModifier
				}
				tx := snapshot.X + (awayX/dist)*(CreeperChaseSpeed*speedMod)
				tz := snapshot.Z + (awayZ/dist)*(CreeperChaseSpeed*speedMod)
				nextYaw = yawToward(awayX, awayZ)
				if chunks != nil {
					if nx, ny, nz, stepOK := tryApplyHorizontalStep(chunks, snapshot.X, feetY, snapshot.Z, tx, tz); stepOK {
						nextX, nextY, nextZ = nx, float64(ny), nz
					}
				} else {
					nextX, nextZ = tx, tz
				}
			} else {
				nextX, nextY, nextZ, nextYaw, swellChanged, exploded = s.stepHostileCreeperAI3D(
					dim, chunks, rng, mem, t.playerTargets,
					snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
				)
				swellDir = mem.creeperSwellDir
			}
		case MobTypeSpider, MobTypeCaveSpider:
			nextX, nextY, nextZ, nextYaw, attackTarget, leaped = t.stepHostileSpiderFamilyLocked(
				s, dim, snapshot.TypeName, chunks, rng, mem, t.playerTargets,
				snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
			)
			attackDmg = SpiderAttackDamage
		default:
			if snapshot.TypeName == MobTypeArmadillo && s.IsArmadilloRolledUp(snapshot.ID) {
				if mem.breedCooldown > 0 {
					mem.breedCooldown--
				}
				if mem.inLoveTicks > 0 {
					mem.inLoveTicks--
				}
			} else if snapshot.TypeName == MobTypeCamel && (s.IsCamelSitting(snapshot.ID) || len(s.CamelPassengers(snapshot.ID)) > 0) {
				if mem.breedCooldown > 0 {
					mem.breedCooldown--
				}
				if mem.inLoveTicks > 0 {
					mem.inLoveTicks--
				}
			} else if snapshot.TypeName == MobTypeSniffer {
				if sst, ok := s.GetSnifferState(snapshot.ID); ok && sst.State != SnifferStateIdling {
					if mem.breedCooldown > 0 {
						mem.breedCooldown--
					}
					if mem.inLoveTicks > 0 {
						mem.inLoveTicks--
					}
				} else {
					nextX, nextY, nextZ, nextYaw = s.stepPassiveAnimalAIWithPeers(
						dim, snapshot.ID, snapshot.TypeName, chunks, rng, mem, t.playerTargets, t.allEntitiesBuf, t.mobStates,
						snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
					)
				}
			} else if IsTameableMob(snapshot.TypeName) && (s.IsMobSitting(snapshot.ID) || s.IsMobTamed(snapshot.ID)) {
				if mem.breedCooldown > 0 {
					mem.breedCooldown--
				}
				if mem.inLoveTicks > 0 {
					mem.inLoveTicks--
				}
				if !s.IsMobSitting(snapshot.ID) {
					if px, py, pz, pyaw, handled := s.stepCompanionPetAILocked(snapshot, chunks, mem, t.playerTargets, feetY); handled {
						nextX, nextY, nextZ, nextYaw = px, py, pz, pyaw
					}
				}
			} else if snapshot.TypeName == MobTypeFox && s.IsFoxSleeping(snapshot.ID) {
				if mem.breedCooldown > 0 {
					mem.breedCooldown--
				}
				if mem.inLoveTicks > 0 {
					mem.inLoveTicks--
				}
			} else if snapshot.TypeName == MobTypePanda {
				if pst, ok := s.GetPandaState(snapshot.ID); ok && (pst.Flags&(PandaFlagSitting|PandaFlagRolling|PandaFlagOnBack) != 0 || pst.AngerTicks > 0) {
					if mem.breedCooldown > 0 {
						mem.breedCooldown--
					}
					if mem.inLoveTicks > 0 {
						mem.inLoveTicks--
					}
				} else {
					nextX, nextY, nextZ, nextYaw = s.stepPassiveAnimalAIWithPeers(
						dim, snapshot.ID, snapshot.TypeName, chunks, rng, mem, t.playerTargets, t.allEntitiesBuf, t.mobStates,
						snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
					)
				}
			} else if snapshot.TypeName == MobTypePiglin || snapshot.TypeName == MobTypePiglinBrute || snapshot.TypeName == MobTypeHoglin || snapshot.TypeName == MobTypeZoglin {
				if mem.breedCooldown > 0 {
					mem.breedCooldown--
				}
				if mem.inLoveTicks > 0 {
					mem.inLoveTicks--
				}
				if snapshot.TypeName == MobTypeHoglin && len(t.playerTargets) > 0 {
					if temptTarget, ok := findTemptingPlayerInDim(t.playerTargets, dim, MobTypeHoglin, snapshot.X, float64(feetY), snapshot.Z); ok {
						targetFeetY := int(math.Floor(temptTarget.y + 0.01))
						nx, ny, nz, nyaw, moved := s.moveMobToward3D(dim, MobTypeHoglin, chunks, mem, snapshot.X, feetY, snapshot.Z, temptTarget.x, targetFeetY, temptTarget.z, HoglinWanderSpeed*1.1, AnimalTemptStopDist)
						if moved || nyaw != snapshot.Yaw {
							nextX, nextY, nextZ, nextYaw = nx, ny, nz, nyaw
						}
					}
				}
			} else if snapshot.TypeName == MobTypeIronGolem {
				if gst, ok := s.GetIronGolemState(snapshot.ID); !ok || gst.TargetMobID == 0 {
					nextX, nextY, nextZ, nextYaw = s.stepPassiveAnimalAIWithPeers(
						dim, snapshot.ID, snapshot.TypeName, chunks, rng, mem, t.playerTargets, t.allEntitiesBuf, t.mobStates,
						snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
					)
				}
			} else if (snapshot.TypeName == MobTypeVillager && (s.IsVillagerTrading(snapshot.ID) || s.IsVillagerSleeping(snapshot.ID))) ||
				(snapshot.TypeName == MobTypeWanderingTrader && s.IsVillagerTrading(snapshot.ID)) {
				// Vanilla TradeWithPlayerGoal / sleeping stops villager/trader wandering.
				if mem.breedCooldown > 0 {
					mem.breedCooldown--
				}
				if mem.inLoveTicks > 0 {
					mem.inLoveTicks--
				}
			} else {
				nextX, nextY, nextZ, nextYaw = s.stepPassiveAnimalAIWithPeers(
					dim, snapshot.ID, snapshot.TypeName, chunks, rng, mem, t.playerTargets, t.allEntitiesBuf, t.mobStates,
					snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
				)
			}
		}

		if exploded {
			delete(t.mobStates, snapshot.ID)
			creeperExplosions = append(creeperExplosions, deferredCreeperExplosion{
				id: snapshot.ID, x: nextX, y: nextY, z: nextZ,
			})
			continue
		}

		targetOnGround := !leaped
		targetVelY := int16(0)
		if leaped {
			targetVelY = 3200
		}
		movedOrChanged := nextX != snapshot.X || nextY != snapshot.Y || nextZ != snapshot.Z ||
			nextYaw != snapshot.Yaw || snapshot.HeadYaw != nextYaw ||
			snapshot.OnGround != targetOnGround || snapshot.VelocityY != targetVelY

		var feetBlk uint16
		var feetBlkKnown bool
		var tbx, tby, tbz int
		if s.chunks != nil {
			tbx, tby, tbz = int(math.Floor(nextX)), int(math.Floor(nextY)), int(math.Floor(nextZ))
			if tby >= world.MinY && tby < world.MinY+world.WorldHeight {
				feetBlk = s.chunks.GetBlock(tbx, tby, tbz)
				feetBlkKnown = true
			}
		}

		if movedOrChanged || !feetBlkKnown || feetBlk != world.StateAir || snapshot.EffectiveDimension() != world.DimensionOverworld {
			s.entities.Update(snapshot.ID, func(e *world.Entity) {
				e.OnGround = targetOnGround
				e.VelocityY = targetVelY
				e.X = nextX
				e.Y = nextY
				e.Z = nextZ
				e.Yaw = nextYaw
				e.HeadYaw = nextYaw
			})
			if movedOrChanged {
				if len(t.felineBuf) > 0 && (snapshot.TypeName == MobTypeCat || snapshot.TypeName == MobTypeOcelot) {
					for fi := range t.felineBuf {
						if t.felineBuf[fi].id == snapshot.ID {
							t.felineBuf[fi].x = nextX
							t.felineBuf[fi].y = nextY
							t.felineBuf[fi].z = nextZ
							break
						}
					}
				} else if len(t.armadilloBuf) > 0 && snapshot.TypeName == MobTypeArmadillo {
					for ai := range t.armadilloBuf {
						if t.armadilloBuf[ai].id == snapshot.ID {
							t.armadilloBuf[ai].x = nextX
							t.armadilloBuf[ai].y = nextY
							t.armadilloBuf[ai].z = nextZ
							break
						}
					}
				}
			}
		}
		if feetBlkKnown && feetBlk != world.StateAir && world.BlockName(feetBlk) == "minecraft:tripwire" {
			s.OnEntityStepTripwire(snapshot.EffectiveDimension(), tbx, tby, tbz)
		}

		if swellChanged {
			cx := int32(int64(math.Floor(nextX)) >> 4)
			cz := int32(int64(math.Floor(nextZ)) >> 4)
			s.BroadcastChunk(cx, cz, PlaySetEntityDataCB,
				EncodeCreeperSwellDataPacket(snapshot.ID, int32(swellDir), swellDir > 0))
			if swellDir > 0 {
				s.BroadcastChunk(cx, cz, PlaySoundPacketID,
					EncodeSoundPacket("minecraft:entity.creeper.primed", SoundSourceHostile, nextX, nextY, nextZ, 1.0, 0.5, 0))
			}
		}

		if shootTarget != nil && !shootTarget.IsDead() {
			if snapshot.TypeName == MobTypeBogged {
				s.ShootBoggedArrowAtPlayer(snapshot.ID, nextX, nextY, nextZ, shootTarget)
			} else {
				s.ShootSkeletonArrowAtPlayer(snapshot.ID, nextX, nextY, nextZ, shootTarget)
			}
		}
		if attackTarget != nil && !attackTarget.IsDead() {
			if snapshot.TypeName == MobTypeCaveSpider {
				s.AttackPlayerFromCaveSpider(snapshot.ID, nextX, nextZ, attackTarget)
			} else {
				s.AttackPlayerFromMob(snapshot.ID, snapshot.TypeName, nextX, nextZ, attackTarget, attackDmg)
			}
		}
	}

	t.pruneMobStates(aiTick)
	s.TickFishingBobbers(rng)
	s.TickDecorations()
	return projHits, creeperExplosions, present
}
