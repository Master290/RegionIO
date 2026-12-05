package server

import (
	"math"
	"strings"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// IsFireImmuneMob reports whether a mob type is naturally immune to fire and
// campfire contact damage in vanilla 26.1.2.
func IsFireImmuneMob(typeName string) bool {
	switch canonicalResourceName(typeName) {
	case MobTypeWither, MobTypeWitherSkeleton, MobTypeEnderDragon, MobTypeWarden,
		MobTypeMagmaCube, "minecraft:blaze", "minecraft:ghast", "minecraft:strider",
		"minecraft:zombified_piglin", MobTypeCreaking:
		return true
	default:
		return false
	}
}

// FireDamageAtPosition checks the block footprint of an entity AABB centered at
// (x, z) from y to y+height in dimension and returns the highest fire contact
// damage (1.0 for `minecraft:fire`, 2.0 for `minecraft:soul_fire`) when gamerule
// fireDamage is enabled.
func (s *Server) FireDamageAtPosition(dimension string, x, y, z, width, height float64) (float32, bool) {
	if s == nil || !s.FireDamage() {
		return 0, false
	}
	normDim := world.NormalizeDimension(dimension)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return 0, false
	}
	if width <= 0 {
		width = 0.6
	}
	if height <= 0 {
		height = 1.8
	}
	half := width * 0.5
	minX := int(math.Floor(x - half + 1e-4))
	maxX := int(math.Floor(x + half - 1e-4))
	minY := int(math.Floor(y + 1e-4))
	maxY := int(math.Floor(y + height - 1e-4))
	minZ := int(math.Floor(z - half + 1e-4))
	maxZ := int(math.Floor(z + half - 1e-4))

	var best float32
	for by := minY; by <= maxY; by++ {
		if by < world.MinY || by >= world.MinY+world.WorldHeight {
			continue
		}
		for bx := minX; bx <= maxX; bx++ {
			for bz := minZ; bz <= maxZ; bz++ {
				if dmg := world.FireDamageForBlock(cache.GetBlock(bx, by, bz)); dmg > best {
					best = dmg
				}
			}
		}
	}
	return best, best > 0
}

// BoatBubbleColumnSinkTicks is the number of ticks (60 = 3 seconds) a boat or
// raft rocks/wobbles on the surface of a bubble column before sinking.
const BoatBubbleColumnSinkTicks = 60

var boatBubbleColumnTicks sync.Map // map[serverEntityKey]int

func isBoatOrRaftEntityType(typeName string) bool {
	norm := canonicalResourceName(typeName)
	return strings.HasSuffix(norm, "_boat") || strings.HasSuffix(norm, "_raft")
}

// EntitySubmergedFluidDepth computes the fluid height (`cache.FluidHeightAt`)
// at `(x, y, z)` in `dimension` and returns the immersion depth (`surfaceY - y`),
// the block's fluid height (`0..1`), the `world.FluidKind`, and whether the
// entity's feet are submerged (`depth > 0`).
func (s *Server) EntitySubmergedFluidDepth(dimension string, x, y, z float64) (submergedDepth float64, fluidHeight float32, kind world.FluidKind, submerged bool) {
	if s == nil {
		return 0, 0, world.FluidNone, false
	}
	normDim := world.NormalizeDimension(dimension)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return 0, 0, world.FluidNone, false
	}
	bx := int(math.Floor(x))
	by := int(math.Floor(y))
	bz := int(math.Floor(z))
	fh := cache.FluidHeightAt(bx, by, bz)
	if fh <= 0 {
		return 0, 0, world.FluidNone, false
	}
	k, _, _, _, _, ok := world.ClassifyFluidState(cache.GetBlock(bx, by, bz))
	if !ok {
		return 0, 0, world.FluidNone, false
	}
	surfaceY := float64(by) + float64(fh)
	depth := surfaceY - y
	if depth <= 0 {
		return 0, fh, k, false
	}
	return depth, fh, k, true
}

// StepEntityFluidAndBubbleColumn applies `cache.BubbleColumnVelocityAt` and
// `cache.FluidHeightAt` physics to a mob, item, or boat/raft entity:
//   - Mobs and items inside or directly above a `minecraft:bubble_column` receive
//     the vanilla upward/whirlpool vertical velocity from `BubbleColumnVelocityAt`.
//   - Boats/rafts on the surface of a `minecraft:bubble_column` wobble for
//     `BoatBubbleColumnSinkTicks` (60 ticks) and then sink (`boatSunk = true`).
func (s *Server) StepEntityFluidAndBubbleColumn(entityID int32) (vx, vy, vz float64, inBubbleColumn bool, boatSunk bool) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return 0, 0, 0, false, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return 0, 0, 0, false, false
	}
	dim := ent.EffectiveDimension()
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return 0, 0, 0, false, false
	}
	bx := int(math.Floor(ent.X))
	by := int(math.Floor(ent.Y))
	bz := int(math.Floor(ent.Z))
	yBelow := int(math.Floor(ent.Y - 0.1))

	curVX := float64(ent.VelocityX) / 8000.0
	curVY := float64(ent.VelocityY) / 8000.0
	curVZ := float64(ent.VelocityZ) / 8000.0

	colY := by
	nvx, nvy, nvz, ok := cache.BubbleColumnVelocityAt(bx, by, bz, curVX, curVY, curVZ)
	if !ok && yBelow != by {
		nvx, nvy, nvz, ok = cache.BubbleColumnVelocityAt(bx, yBelow, bz, curVX, curVY, curVZ)
		if ok {
			colY = yBelow
		}
	}

	isBoat := isBoatOrRaftEntityType(ent.TypeName)
	if ok {
		if isBoat {
			onSurface := colY+1 >= world.MinY+world.WorldHeight || cache.GetBlock(bx, colY+1, bz) == world.StateAir
			if onSurface {
				boatKey := serverEntityKey{srv: s, entityID: entityID}
				ticks := 1
				if prev, loaded := boatBubbleColumnTicks.Load(boatKey); loaded {
					ticks = prev.(int) + 1
				}
				boatBubbleColumnTicks.Store(boatKey, ticks)
				if ticks < BoatBubbleColumnSinkTicks {
					wobblePitch := float32(math.Sin(float64(ticks)*0.5) * 6.0)
					s.entities.Update(entityID, func(e *world.Entity) {
						e.Pitch = wobblePitch
					})
					return curVX, 0, curVZ, true, false
				}
				// After 60 ticks of rocking on a bubble column, the boat sinks!
				boatBubbleColumnTicks.Delete(boatKey)
				if nvy > -0.7 {
					nvy = -0.7
				}
				s.entities.Update(entityID, func(e *world.Entity) {
					e.Pitch = 0
					e.VelocityX = clampVelocityShort(nvx)
					e.VelocityY = clampVelocityShort(nvy)
					e.VelocityZ = clampVelocityShort(nvz)
					e.Y += nvy
					e.OnGround = false
				})
				cp := ent.ChunkPos()
				s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEntityMotion,
					EncodeSetEntityMotionPacket(entityID, nvx, nvy, nvz))
				return nvx, nvy, nvz, true, true
			}
		}

		s.entities.Update(entityID, func(e *world.Entity) {
			e.VelocityX = clampVelocityShort(nvx)
			e.VelocityY = clampVelocityShort(nvy)
			e.VelocityZ = clampVelocityShort(nvz)
			e.Y += nvy
			e.OnGround = false
		})
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEntityMotion,
			EncodeSetEntityMotionPacket(entityID, nvx, nvy, nvz))
		return nvx, nvy, nvz, true, false
	}

	if isBoat {
		boatBubbleColumnTicks.Delete(serverEntityKey{srv: s, entityID: entityID})
	}
	return curVX, curVY, curVZ, false, false
}

// TickMobsInCauldrons checks all mob/item/boat entities each tick and invokes:
//   - s.StepEntityFluidAndBubbleColumn(mob.ID) for bubble_column velocity and boat wobble/sinking
//   - s.HandleEntityInsideCauldron(dim, mob.ID, bx, by, bz, s.IsEntityOnFire(mob.ID))
//   - s.OnEntityStepTripwire(dim, bx, by, bz)
//   - s.CampfireContactDamageAt(dim, bx, by, bz) and s.FireDamageAtPosition for living non-fire-immune mobs
func (s *Server) TickMobsInCauldrons() {
	if s == nil || s.entities == nil {
		return
	}
	allEnts := s.entities.AppendAll(nil)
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
		cache := s.DimensionChunks(dim)
		if cache == nil {
			continue
		}
		bx := int(math.Floor(mob.X))
		by := int(math.Floor(mob.Y))
		bz := int(math.Floor(mob.Z))
		if by < world.MinY || by >= world.MinY+world.WorldHeight {
			continue
		}
		blk := cache.GetBlock(bx, by, bz)
		if IsCauldronBlock(blk) {
			s.HandleEntityInsideCauldron(dim, mob.ID, bx, by, bz, s.IsEntityOnFire(mob.ID))
		}
		if world.BlockName(blk) == "minecraft:tripwire" {
			s.OnEntityStepTripwire(dim, bx, by, bz)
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
			tr := s.entityTracker()
			tr.mu.Lock()
			if mm := tr.mobStateFor(mob.ID, tr.aiTickID); mm != nil {
				mm.hazardHurtCooldown = MobHazardHurtCooldownTicks
			}
			tr.mu.Unlock()
			continue
		}
		s.StepMobEnvironmentalHazards(mob.ID)
	}
}

// IsSlowFallingMob reports whether typeName naturally descends slowly (gliding
// or flapping) instead of accelerating to standard terminal velocity.
func IsSlowFallingMob(typeName string) bool {
	switch canonicalNameFast(typeName) {
	case MobTypeChicken, MobTypeParrot, MobTypeBee, MobTypeGhast, MobTypeHappyGhast,
		MobTypeBlaze, MobTypePhantom, MobTypeBat, MobTypeAllay, MobTypeVex,
		MobTypeWither, MobTypeEnderDragon:
		return true
	default:
		return false
	}
}

// IsFallImmuneMob reports whether typeName takes zero fall damage in vanilla 26.1.2.
func IsFallImmuneMob(typeName string) bool {
	switch canonicalNameFast(typeName) {
	case MobTypeChicken, MobTypeCat, MobTypeOcelot, MobTypeIronGolem, MobTypeSnowGolem,
		MobTypeCopperGolem, MobTypeBlaze, MobTypeGhast, MobTypeHappyGhast, MobTypePhantom,
		MobTypeBee, MobTypeBat, MobTypeParrot, MobTypeAllay, MobTypeBreeze, MobTypeMagmaCube,
		MobTypeWither, MobTypeEnderDragon, MobTypeVex, MobTypeShulker:
		return true
	default:
		return false
	}
}

// ComputeMobFallDamage calculates vanilla 26.1.2 fall damage for a mob of
// typeName landing after falling fallDist blocks onto landingBlock:
//   - Immune mobs and falls <= 3.0 blocks take 0 damage.
//   - Water, bubble_column, slime_block, cobweb, powder_snow, vines, ladders,
//     scaffolding, and sweet_berry_bush reset/negate fall damage.
//   - hay_block and honey_block reduce fall damage by 80% (x0.2).
//   - Beds (*_bed) reduce fall damage by 50% (x0.5).
//   - Frog reduces by 5 HP, Goat reduces by 10 HP, Horse/Camel/Llama/Wolf take reduced fall damage.
func ComputeMobFallDamage(typeName string, fallDist float64, landingBlock uint16) float32 {
	if fallDist <= FallDamageThreshold || IsFallImmuneMob(typeName) {
		return 0
	}
	blockMult := float32(1.0)
	if landingBlock != world.StateAir {
		if m, matched := fallDamageBlockMultiplier(landingBlock, false); matched {
			blockMult = m
		}
	}
	if blockMult <= 0 {
		return 0
	}

	norm := canonicalNameFast(typeName)
	var raw float32
	switch norm {
	case MobTypeFrog:
		raw = float32(math.Ceil(fallDist-FallDamageThreshold)) - FrogFallDamageReduction
	case MobTypeGoat:
		raw = float32(math.Ceil(fallDist-FallDamageThreshold)) - GoatFallDamageReduction
	case MobTypeHorse, MobTypeDonkey, MobTypeMule, MobTypeSkeletonHorse, MobTypeZombieHorse,
		MobTypeCamel, MobTypeCamelHusk, MobTypeLlama, MobTypeTraderLlama, MobTypeWolf:
		raw = float32(math.Ceil((fallDist - FallDamageThreshold) * 0.5))
	default:
		raw = float32(math.Ceil(fallDist - FallDamageThreshold))
	}
	if raw <= 0 {
		return 0
	}
	return raw * blockMult
}

// IsDrownExemptMob reports whether typeName cannot drown underwater (aquatic
// mobs, undead mobs, and constructs in vanilla 26.1.2).
func IsDrownExemptMob(typeName string) bool {
	norm := canonicalNameFast(typeName)
	switch norm {
	case MobTypeCod, MobTypeSalmon, MobTypeTropicalFish, MobTypePufferfish,
		MobTypeSquid, MobTypeGlowSquid, MobTypeDolphin, MobTypeAxolotl,
		MobTypeGuardian, MobTypeElderGuardian, MobTypeTurtle, MobTypeTadpole,
		MobTypeNautilus, MobTypeZombieNautilus,
		MobTypeDrowned, MobTypeZombie, MobTypeZombieVillager, MobTypeHusk, MobTypeZombifiedPiglin,
		MobTypeSkeleton, MobTypeStray, MobTypeBogged, MobTypeWitherSkeleton, MobTypeParched,
		MobTypeWither, MobTypePhantom, MobTypeSkeletonHorse, MobTypeZombieHorse, MobTypeCamelHusk,
		MobTypeZoglin, MobTypeIronGolem, MobTypeSnowGolem, MobTypeCopperGolem,
		MobTypeWarden, MobTypeCreaking, MobTypeVex, MobTypeAllay, MobTypeBreeze:
		return true
	default:
		return false
	}
}

// SuffocatesOutOfWaterMob reports whether typeName is a water-breathing aquatic
// mob that suffocates when kept out of water (fish, squid, glow_squid, dolphin, tadpole).
func SuffocatesOutOfWaterMob(typeName string) bool {
	switch canonicalNameFast(typeName) {
	case MobTypeCod, MobTypeSalmon, MobTypeTropicalFish, MobTypePufferfish,
		MobTypeSquid, MobTypeGlowSquid, MobTypeDolphin, MobTypeTadpole:
		return true
	default:
		return false
	}
}

// mobColliderTopHeight returns the solid collision height (in blocks, 0..1.5)
// of block state st for mob AABB collision and auto-step-up resolution.
func mobColliderTopHeight(st uint16) float64 {
	if st == world.StateAir || st == world.StateWater || st == world.StateLava || st == world.StatePowderSnow {
		return 0
	}
	if !isColliderBlockState2612(st) {
		return 0
	}
	name := world.BlockName(st)
	if strings.HasSuffix(name, "_fence") || strings.HasSuffix(name, "_wall") {
		return 1.5
	}
	if strings.HasSuffix(name, "_fence_gate") {
		if world.BlockProperties(st)["open"] == "true" {
			return 0
		}
		return 1.5
	}
	if world.IsSlabBlock(st) {
		if world.BlockProperties(st)["type"] == "bottom" {
			return 0.5
		}
		return 1.0
	}
	if strings.HasSuffix(name, "_carpet") || name == "minecraft:snow" {
		return 0
	}
	return 1.0
}

// aabbCollidesSolidLoaded checks whether an entity AABB centered horizontally at
// (x, z) with bottom y and size (width, height) overlaps any solid collider in
// loaded chunks. Returns (collided, unloadedChunkHit, highestTopY).
func aabbCollidesSolidLoaded(cache *world.Cache, x, y, z, width, height float64) (collided bool, unloaded bool, maxTopY float64) {
	if cache == nil {
		return false, false, y
	}
	half := width * 0.5
	minX := int(math.Floor(x - half + 1e-4))
	maxX := int(math.Floor(x + half - 1e-4))
	minZ := int(math.Floor(z - half + 1e-4))
	maxZ := int(math.Floor(z + half - 1e-4))
	minY := int(math.Floor(y - 0.5))
	maxY := int(math.Floor(y + height - 1e-4))

	topY := y
	for bx := minX; bx <= maxX; bx++ {
		cx := int32(bx >> 4)
		for bz := minZ; bz <= maxZ; bz++ {
			cz := int32(bz >> 4)
			if !cache.IsChunkLoaded(cx, cz) {
				return true, true, y
			}
			for by := minY; by <= maxY; by++ {
				if by < world.MinY || by >= world.MinY+world.WorldHeight {
					continue
				}
				st := cache.GetBlock(bx, by, bz)
				if st == world.StateAir {
					continue
				}
				h := mobColliderTopHeight(st)
				if h <= 0 {
					continue
				}
				blkMinY := float64(by)
				blkMaxY := float64(by) + h
				if blkMaxY > y+1e-4 && blkMinY < y+height-1e-4 {
					collided = true
					if blkMaxY > topY {
						topY = blkMaxY
					}
				}
			}
		}
	}
	return collided, false, topY
}

// ResolveMobHorizontalAABB resolves horizontal movement from (curX, curY, curZ)
// toward (targetX, targetZ) for a mob with bounding box (width, height) against
// solid block colliders strictly inside loaded chunks. Supports axis-separated
// wall sliding and 1-block auto-step-up onto stairs/slabs/1-block ledges (never
// stepping over 1.5-tall fences/walls).
func ResolveMobHorizontalAABB(
	cache *world.Cache,
	curX, curY, curZ float64,
	targetX, targetZ float64,
	width, height float64,
	onGround bool,
) (newX, newY, newZ float64, collidedX, collidedZ, steppedUp bool) {
	newX, newY, newZ = curX, curY, curZ
	if cache == nil {
		return targetX, curY, targetZ, false, false, false
	}
	if width <= 0 {
		width = 0.6
	}
	if height <= 0 {
		height = 1.8
	}

	// Fast path: check full destination first.
	fullHit, fullUnloaded, fullTopY := aabbCollidesSolidLoaded(cache, targetX, curY, targetZ, width, height)
	if !fullHit {
		return targetX, curY, targetZ, false, false, false
	}

	// Try 1-block auto-step-up when on ground and the obstacle top is within 1.0 block.
	if onGround && !fullUnloaded && fullTopY > curY+1e-4 && fullTopY-curY <= 1.001 {
		stepHit, _, _ := aabbCollidesSolidLoaded(cache, targetX, fullTopY, targetZ, width, height)
		if !stepHit {
			return targetX, fullTopY, targetZ, false, false, true
		}
	}

	// Axis-separated resolution: X first, then Z (allowing smooth wall sliding).
	if targetX != curX {
		hitX, unloadedX, topX := aabbCollidesSolidLoaded(cache, targetX, newY, newZ, width, height)
		if !hitX {
			newX = targetX
		} else if onGround && !unloadedX && topX > newY+1e-4 && topX-newY <= 1.001 {
			if stepHit, _, _ := aabbCollidesSolidLoaded(cache, targetX, topX, newZ, width, height); !stepHit {
				newX = targetX
				newY = topX
				steppedUp = true
			} else {
				collidedX = true
			}
		} else {
			collidedX = true
		}
	}

	if targetZ != curZ {
		hitZ, unloadedZ, topZ := aabbCollidesSolidLoaded(cache, newX, newY, targetZ, width, height)
		if !hitZ {
			newZ = targetZ
		} else if onGround && !unloadedZ && topZ > newY+1e-4 && topZ-newY <= 1.001 {
			if stepHit, _, _ := aabbCollidesSolidLoaded(cache, newX, topZ, targetZ, width, height); !stepHit {
				newZ = targetZ
				newY = topZ
				steppedUp = true
			} else {
				collidedZ = true
			}
		} else {
			collidedZ = true
		}
	}

	return newX, newY, newZ, collidedX, collidedZ, steppedUp
}

// MobPhysicsResult summarizes one physics tick of a mob entity.
type MobPhysicsResult struct {
	OnGround     bool
	InWater      bool
	InBubbleCol  bool
	FallDamage   float32
	HazardDamage float32
	DrownDamage  float32
	Killed       bool
	Skipped      bool // true if entity missing or chunk unloaded
}

// MobAirSupply returns the tracked air supply (0..300) for entityID.
func (s *Server) MobAirSupply(entityID int32) int {
	if s == nil {
		return MobAirSupplyMax
	}
	tr := s.entityTracker()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if mem := tr.mobStates[entityID]; mem != nil && mem.airInit {
		return mem.airSupply
	}
	return MobAirSupplyMax
}

// MobFallDistance returns the currently accumulated airborne fall distance for entityID.
func (s *Server) MobFallDistance(entityID int32) float64 {
	if s == nil {
		return 0
	}
	tr := s.entityTracker()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if mem := tr.mobStates[entityID]; mem != nil {
		return mem.fallDistance
	}
	return 0
}

// StepMobPhysics runs a full single-tick vanilla physics, collision, gravity,
// water buoyancy, fall damage, drowning, and environmental hazard pass for
// entityID using loaded chunks ONLY (never force-generating unloaded chunks).
func (s *Server) StepMobPhysics(entityID int32) MobPhysicsResult {
	if s == nil || s.entities == nil || entityID <= 0 {
		return MobPhysicsResult{Skipped: true}
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return MobPhysicsResult{Skipped: true}
	}
	dim := ent.EffectiveDimension()
	cache := s.chunksForDim(dim)
	if cache == nil {
		return MobPhysicsResult{Skipped: true}
	}
	cx := int32(int(math.Floor(ent.X)) >> 4)
	cz := int32(int(math.Floor(ent.Z)) >> 4)
	if !cache.IsChunkLoaded(cx, cz) {
		return MobPhysicsResult{Skipped: true}
	}

	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(entityID, tr.aiTickID)
	if !mem.healthInit {
		mem.healthInit = true
		mem.health = ResolveMobMaxHealth(ent.TypeName)
		mem.lastHealth = mem.health
	}
	if !mem.airInit {
		mem.airInit = true
		mem.airSupply = MobAirSupplyMax
	}
	fallDist := mem.fallDistance
	tr.mu.Unlock()

	normType := canonicalNameFast(ent.TypeName)
	width, height := MobBoundingBox(normType, s.IsMobBaby(entityID))
	vx := float64(ent.VelocityX) / 8000.0
	vy := float64(ent.VelocityY) / 8000.0
	vz := float64(ent.VelocityZ) / 8000.0
	x, y, z := ent.X, ent.Y, ent.Z
	onGround := ent.OnGround

	var res MobPhysicsResult

	// 1. Horizontal AABB collision & 1-block auto-step-up.
	if math.Abs(vx) > 1e-5 || math.Abs(vz) > 1e-5 {
		nx, ny, nz, colX, colZ, stepped := ResolveMobHorizontalAABB(cache, x, y, z, x+vx, z+vz, width, height, onGround)
		x, y, z = nx, ny, nz
		if colX {
			vx = 0
		}
		if colZ {
			vz = 0
		}
		if stepped {
			onGround = true
			vy = 0
			fallDist = 0
		}
	}

	bx := int(math.Floor(x))
	by := int(math.Floor(y))
	bz := int(math.Floor(z))
	feetSt := world.StateAir
	if by >= world.MinY && by < world.MinY+world.WorldHeight && cache.IsChunkLoaded(int32(bx>>4), int32(bz>>4)) {
		feetSt = cache.GetBlock(bx, by, bz)
	}

	// Reset fall distance inside fall-reset blocks (water, cobweb, powder_snow, vines, ladder, etc.).
	if isFallResetBlockState(feetSt) {
		fallDist = 0
	}

	// 2. Bubble column & fluid / buoyancy / gravity vertical integration.
	inBubble := false
	if by >= world.MinY && by < world.MinY+world.WorldHeight && cache.IsChunkLoaded(int32(bx>>4), int32(bz>>4)) {
		if nvx, nvy, nvz, ok := cache.BubbleColumnVelocityAt(bx, by, bz, vx, vy, vz); ok {
			vx, vy, vz = nvx, nvy, nvz
			y += vy
			onGround = false
			fallDist = 0
			inBubble = true
			res.InBubbleCol = true
			res.InWater = true
		}
	}

	if !inBubble {
		inWater := isWaterOrBubbleOrWaterloggedState(feetSt)
		if !inWater {
			midY := int(math.Floor(y + height*0.5))
			if midY >= world.MinY && midY < world.MinY+world.WorldHeight && cache.IsChunkLoaded(int32(bx>>4), int32(bz>>4)) {
				inWater = isWaterOrBubbleOrWaterloggedState(cache.GetBlock(bx, midY, bz))
			}
		}
		res.InWater = inWater

		if inWater {
			fallDist = 0
			opts := MobPathOptionsForMob(normType, s.Difficulty())
			if opts.Aquatic {
				// Aquatic mobs have neutral buoyancy with water drag.
				vx *= MobWaterDrag
				vy *= MobWaterDrag
				vz *= MobWaterDrag
			} else if opts.CanSwim {
				// Swimming land mobs experience water drag + gentle upward buoyancy so they float.
				vy = (vy + MobWaterBuoyancyPerTick) * MobWaterDrag
				if vy > 0.12 {
					vy = 0.12
				}
				vx *= MobWaterDrag
				vz *= MobWaterDrag
			} else {
				vy = (vy - 0.02) * MobWaterDrag
				vx *= MobWaterDrag
				vz *= MobWaterDrag
			}
			candY := y + vy
			if vy < 0 {
				if landed, landY, _ := findLandingFloorLoaded(cache, x, y, candY, z, width, height); landed {
					y = landY
					vy = 0
					onGround = true
				} else {
					y = candY
					onGround = false
				}
			} else {
				// Prevent head clipping through ceiling while swimming upward.
				if hit, _, _ := aabbCollidesSolidLoaded(cache, x, candY, z, width, height); !hit {
					y = candY
				} else {
					vy = 0
				}
				onGround = false
			}
		} else {
			// Airborne / ground gravity (-0.08/tick with 0.98 vertical drag).
			prevY := y
			if normType == MobTypeStrider {
				belowY := int(math.Floor(y - 0.1))
				if belowY >= world.MinY && belowY < world.MinY+world.WorldHeight && cache.IsChunkLoaded(int32(bx>>4), int32(bz>>4)) {
					if IsLavaFluidBlock2612(cache.GetBlock(bx, belowY, bz)) {
						y = float64(belowY + 1)
						vy = 0
						onGround = true
						fallDist = 0
						goto postVertical
					}
				}
			}

			// Check if already supported on solid floor and not moving upward.
			if vy <= 0 {
				if landed, landY, landBlk := findLandingFloorLoaded(cache, x, y, y-0.08, z, width, height); landed && math.Abs(y-landY) <= 0.09 {
					// Already standing on floor.
					if !onGround && fallDist > 0 {
						effLanding := landBlk
						if isFallResetBlockState(feetSt) {
							effLanding = feetSt
						}
						if fd := ComputeMobFallDamage(normType, fallDist, effLanding); fd > 0 && s.FallDamage() {
							res.FallDamage = fd
						}
					}
					y = landY
					vy = 0
					onGround = true
					fallDist = 0
					vx *= 0.6
					vz *= 0.6
					goto postVertical
				}
			}

			// Apply gravity & vertical drag.
			vy = (vy - MobGravityPerTick) * MobVerticalDrag
			if IsSlowFallingMob(normType) && vy < MobSlowFallTerminalVY {
				vy = MobSlowFallTerminalVY
				fallDist = 0
			}
			vx *= MobAirHorizontalDrag
			vz *= MobAirHorizontalDrag

			candY := y + vy
			if vy < 0 {
				if landed, landY, landBlk := findLandingFloorLoaded(cache, x, prevY, candY, z, width, height); landed {
					if prevY > landY && !IsSlowFallingMob(normType) && !isFallResetBlockState(feetSt) {
						fallDist += prevY - landY
					}
					effLanding := landBlk
					landFeetY := int(math.Floor(landY))
					if landFeetY >= world.MinY && landFeetY < world.MinY+world.WorldHeight && cache.IsChunkLoaded(int32(bx>>4), int32(bz>>4)) {
						lfSt := cache.GetBlock(bx, landFeetY, bz)
						if isFallResetBlockState(lfSt) {
							effLanding = lfSt
						}
					}
					if fd := ComputeMobFallDamage(normType, fallDist, effLanding); fd > 0 && s.FallDamage() {
						res.FallDamage = fd
					}
					y = landY
					vy = 0
					onGround = true
					fallDist = 0
				} else {
					y = candY
					onGround = false
					if !IsSlowFallingMob(normType) && !isFallResetBlockState(feetSt) {
						fallDist += prevY - candY
					}
				}
			} else {
				if hit, _, _ := aabbCollidesSolidLoaded(cache, x, candY, z, width, height); !hit {
					y = candY
				} else {
					vy = 0
				}
				onGround = false
			}
		}
	}

postVertical:
	res.OnGround = onGround
	s.entities.Update(entityID, func(e *world.Entity) {
		e.X = x
		e.Y = y
		e.Z = z
		e.VelocityX = clampVelocityShort(vx)
		e.VelocityY = clampVelocityShort(vy)
		e.VelocityZ = clampVelocityShort(vz)
		e.OnGround = onGround
	})

	tr.mu.Lock()
	if m := tr.mobStates[entityID]; m != nil {
		m.fallDistance = fallDist
	}
	tr.mu.Unlock()

	if res.FallDamage > 0 {
		dealt, killed := s.DamageMobWithSource(entityID, res.FallDamage, "fall", 0)
		res.FallDamage = dealt
		if killed {
			res.Killed = true
			return res
		}
	}

	// 3. Drowning, out-of-water suffocation, and environmental hazards.
	drownDmg, hazDmg, killed := s.stepMobHazardsAndDrowning(entityID, true)
	res.DrownDamage = drownDmg
	res.HazardDamage = hazDmg
	res.Killed = killed
	return res
}

// findLandingFloorLoaded searches for the highest solid collider top surface
// intersected while moving vertically from prevY down to candY inside loaded chunks.
func findLandingFloorLoaded(cache *world.Cache, x, prevY, candY, z, width, height float64) (landed bool, landY float64, landBlock uint16) {
	if cache == nil {
		return false, candY, world.StateAir
	}
	half := width * 0.5
	minX := int(math.Floor(x - half + 1e-4))
	maxX := int(math.Floor(x + half - 1e-4))
	minZ := int(math.Floor(z - half + 1e-4))
	maxZ := int(math.Floor(z + half - 1e-4))
	topCheckY := int(math.Floor(prevY))
	botCheckY := int(math.Floor(candY - 1.0))

	bestY := -math.MaxFloat64
	for bx := minX; bx <= maxX; bx++ {
		cx := int32(bx >> 4)
		for bz := minZ; bz <= maxZ; bz++ {
			cz := int32(bz >> 4)
			if !cache.IsChunkLoaded(cx, cz) {
				continue
			}
			for by := topCheckY; by >= botCheckY; by-- {
				if by < world.MinY || by >= world.MinY+world.WorldHeight {
					continue
				}
				st := cache.GetBlock(bx, by, bz)
				if st == world.StateAir {
					continue
				}
				h := mobColliderTopHeight(st)
				if h <= 0 {
					continue
				}
				surfY := float64(by) + h
				if surfY <= prevY+0.05 && surfY >= candY-1e-4 {
					if surfY > bestY {
						bestY = surfY
						landBlock = st
						landed = true
					}
					break
				}
			}
		}
	}
	if landed {
		return true, bestY, landBlock
	}
	return false, candY, world.StateAir
}

// StepMobEnvironmentalHazards evaluates drowning, void, lava, fire, cactus,
// magma_block, sweet_berry_bush, and solid-block suffocation for entityID.
func (s *Server) StepMobEnvironmentalHazards(entityID int32) (damageDealt float32, killed bool) {
	drownDmg, hazDmg, k := s.stepMobHazardsAndDrowning(entityID, true)
	return drownDmg + hazDmg, k
}

func (s *Server) stepMobHazardsAndDrowning(entityID int32, checkOutOfWater bool) (drownDmg float32, hazardDmg float32, killed bool) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return 0, 0, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return 0, 0, false
	}
	dim := ent.EffectiveDimension()
	cache := s.chunksForDim(dim)
	if cache == nil {
		return 0, 0, false
	}

	normType := canonicalNameFast(ent.TypeName)
	dimMinY := cache.MinY()

	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(entityID, tr.aiTickID)
	if !mem.healthInit {
		mem.healthInit = true
		mem.health = ResolveMobMaxHealth(ent.TypeName)
		mem.lastHealth = mem.health
	}
	if !mem.airInit {
		mem.airInit = true
		mem.airSupply = MobAirSupplyMax
	}
	if mem.hazardHurtCooldown > 0 {
		mem.hazardHurtCooldown--
	}

	// 1. Void damage (y < dimMinY - 64): 4 HP every 10 ticks.
	if ent.Y < float64(dimMinY-64) {
		mem.voidTickTimer++
		shouldVoidDmg := mem.voidTickTimer == 1 || (mem.voidTickTimer-1)%MobVoidDamageIntervalTicks == 0
		tr.mu.Unlock()
		if shouldVoidDmg {
			dealt, k := s.DamageMobWithSource(entityID, MobVoidDamage, "out_of_world", 0)
			return 0, dealt, k
		}
		return 0, 0, false
	}
	mem.voidTickTimer = 0
	tr.mu.Unlock()

	bx := int(math.Floor(ent.X))
	by := int(math.Floor(ent.Y))
	bz := int(math.Floor(ent.Z))
	if !cache.IsChunkLoaded(int32(bx>>4), int32(bz>>4)) {
		return 0, 0, false
	}

	width, height := MobBoundingBox(normType, s.IsMobBaby(entityID))
	eyeY := int(math.Floor(ent.Y + height*0.85))
	belowY := int(math.Floor(ent.Y - 0.05))

	getLoaded := func(x, y, z int) (uint16, bool) {
		if y < world.MinY || y >= world.MinY+world.WorldHeight {
			return world.StateAir, false
		}
		if !cache.IsChunkLoaded(int32(x>>4), int32(z>>4)) {
			return world.StateAir, false
		}
		return cache.GetBlock(x, y, z), true
	}

	feetSt, _ := getLoaded(bx, by, bz)
	eyeSt, _ := getLoaded(bx, eyeY, bz)
	belowSt, _ := getLoaded(bx, belowY, bz)

	inWaterAtFeet := isWaterOrBubbleOrWaterloggedState(feetSt)
	inWaterAtEyes := isWaterOrBubbleOrWaterloggedState(eyeSt)
	inBubbleAtEyes := world.IsBubbleColumnBlock(eyeSt)
	inWaterBody := inWaterAtFeet || inWaterAtEyes

	// 2. Water drowning (non-exempt mobs) & out-of-water suffocation (fish/squid/dolphin/tadpole).
	if checkOutOfWater && SuffocatesOutOfWaterMob(normType) {
		tr.mu.Lock()
		m := tr.mobStates[entityID]
		var dealDryOut bool
		if m != nil {
			if inWaterBody {
				m.airSupply = MobAirSupplyMax
				m.drownTickTimer = 0
			} else {
				if m.airSupply > 0 {
					m.airSupply--
				} else {
					m.drownTickTimer++
					if m.drownTickTimer >= MobDrownIntervalTicks {
						m.drownTickTimer = 0
						dealDryOut = true
					}
				}
			}
		}
		tr.mu.Unlock()
		if dealDryOut {
			dealt, k := s.DamageMobWithSource(entityID, MobDrownDamage, "dry_out", 0)
			drownDmg += dealt
			if k {
				return drownDmg, 0, true
			}
		}
	} else if !IsDrownExemptMob(normType) && !s.HasEntityEffect(entityID, EffectWaterBreathing) && !s.HasEntityEffect(entityID, EffectConduitPower) {
		tr.mu.Lock()
		m := tr.mobStates[entityID]
		var dealDrown bool
		if m != nil {
			if inWaterAtEyes && !inBubbleAtEyes {
				if m.airSupply > 0 {
					m.airSupply--
				} else {
					m.drownTickTimer++
					if m.drownTickTimer >= MobDrownIntervalTicks {
						m.drownTickTimer = 0
						dealDrown = true
					}
				}
			} else {
				if m.airSupply < MobAirSupplyMax {
					m.airSupply += 4
					if m.airSupply > MobAirSupplyMax {
						m.airSupply = MobAirSupplyMax
					}
				}
				m.drownTickTimer = 0
			}
		}
		tr.mu.Unlock()
		if dealDrown {
			dealt, k := s.DamageMobWithSource(entityID, MobDrownDamage, "drown", 0)
			drownDmg += dealt
			if k {
				return drownDmg, 0, true
			}
		}
	}

	// Extinguish burning mobs when entering water or powder snow.
	if (inWaterBody || world.IsPowderSnowBlock(feetSt)) && s.IsEntityOnFire(entityID) {
		s.SetEntityFireTicks(entityID, 0)
	}

	// Track movement for sweet_berry_bush damage.
	tr.mu.Lock()
	m := tr.mobStates[entityID]
	movedInBush := false
	canTakeHazard := true
	if m != nil {
		if m.hasLastEnvPos && (math.Abs(ent.X-m.lastEnvX) >= 0.003 || math.Abs(ent.Y-m.lastEnvY) >= 0.003 || math.Abs(ent.Z-m.lastEnvZ) >= 0.003) {
			movedInBush = true
		}
		m.lastEnvX, m.lastEnvY, m.lastEnvZ = ent.X, ent.Y, ent.Z
		m.hasLastEnvPos = true
		canTakeHazard = m.hazardHurtCooldown <= 0
	}
	tr.mu.Unlock()

	fireImmune := IsFireImmuneMob(normType) || s.HasEntityEffect(entityID, EffectFireResistance)

	applyHazard := func(dmg float32, cause string) bool {
		if dmg <= 0 {
			return false
		}
		tr.mu.Lock()
		if mm := tr.mobStates[entityID]; mm != nil {
			mm.hazardHurtCooldown = MobHazardHurtCooldownTicks
			if IsPassiveAnimal(normType) || IsEquineOrLlamaMob(normType) || normType == MobTypeArmadillo || normType == MobTypeGoat || normType == MobTypeCamel || normType == MobTypeSniffer || normType == MobTypePanda || normType == MobTypeTurtle {
				if mm.panicTicks < AnimalPanicDurationTicks {
					mm.panicTicks = AnimalPanicDurationTicks
				}
			}
		}
		tr.mu.Unlock()
		dealt, k := s.DamageMobWithSource(entityID, dmg, cause, 0)
		hazardDmg += dealt
		return k
	}

	// 3. Lava contact: 4 HP + 15s (300 ticks) fire, exempt fire-immune mobs.
	inLava := IsLavaFluidBlock2612(feetSt) || IsLavaFluidBlock2612(eyeSt)
	if inLava && !fireImmune {
		if s.EntityFireTicks(entityID) < MobLavaFireTicks {
			s.SetEntityFireTicks(entityID, MobLavaFireTicks)
		}
		if canTakeHazard {
			if applyHazard(MobLavaDamage, "lava") {
				return drownDmg, hazardDmg, true
			}
			canTakeHazard = false
		}
	}

	// 4. Fire / Soul Fire / Campfire contact (exempt fire-immune).
	if !fireImmune && !inLava {
		feetName := world.BlockName(feetSt)
		if feetName == "minecraft:fire" || feetName == "minecraft:soul_fire" {
			if s.EntityFireTicks(entityID) < MobFireContactTicks {
				s.SetEntityFireTicks(entityID, MobFireContactTicks)
			}
			if canTakeHazard {
				dmg := float32(1.0)
				if feetName == "minecraft:soul_fire" {
					dmg = 2.0
				}
				if applyHazard(dmg, "in_fire") {
					return drownDmg, hazardDmg, true
				}
				canTakeHazard = false
			}
		} else if world.IsCampfireBlockState(feetSt) && world.BlockProperties(feetSt)["lit"] != "false" {
			if canTakeHazard {
				dmg := float32(1.0)
				if world.IsSoulCampfireBlockState(feetSt) {
					dmg = 2.0
				}
				if applyHazard(dmg, "campfire") {
					return drownDmg, hazardDmg, true
				}
				canTakeHazard = false
			}
		}
	}

	// Active fire burn ticks (1 HP every 20 ticks).
	if ft := s.EntityFireTicks(entityID); ft > 0 {
		if fireImmune {
			s.SetEntityFireTicks(entityID, 0)
		} else {
			nextFT := ft - 1
			s.SetEntityFireTicks(entityID, nextFT)
			shouldBurn := !inLava && nextFT > 0 && nextFT%20 == 0
			if shouldBurn && canTakeHazard && s.FireDamage() {
				dealt, k := s.DamageMobWithSource(entityID, 1.0, "on_fire", 0)
				hazardDmg += dealt
				if k {
					return drownDmg, hazardDmg, true
				}
			}
		}
	}

	// 5. Magma block (1 HP hot_floor, exempt fire-immune).
	if canTakeHazard && !fireImmune && ent.OnGround && world.BlockName(belowSt) == "minecraft:magma_block" {
		if applyHazard(1.0, "hot_floor") {
			return drownDmg, hazardDmg, true
		}
		canTakeHazard = false
	}

	// 6. Cactus contact (1 HP cactus).
	if canTakeHazard && isMobTouchingCactusLoaded(cache, ent.X, ent.Y, ent.Z, width, height) {
		if applyHazard(1.0, "cactus") {
			return drownDmg, hazardDmg, true
		}
		canTakeHazard = false
	}

	// 7. Sweet berry bush (1 HP when moving inside, exempt fox & bee).
	if canTakeHazard && movedInBush && !isImmuneToSweetBerry(normType) &&
		(world.BlockName(feetSt) == "minecraft:sweet_berry_bush" || world.BlockName(eyeSt) == "minecraft:sweet_berry_bush") {
		if applyHazard(1.0, "sweet_berry_bush") {
			return drownDmg, hazardDmg, true
		}
		canTakeHazard = false
	}

	// 8. Suffocation inside a full opaque solid block at eye level (1 HP in_wall).
	if canTakeHazard && isSuffocatingBlock(eyeSt) {
		if applyHazard(1.0, "in_wall") {
			return drownDmg, hazardDmg, true
		}
	}

	return drownDmg, hazardDmg, false
}

func isMobTouchingCactusLoaded(cache *world.Cache, x, y, z, width, height float64) bool {
	if cache == nil {
		return false
	}
	half := width*0.5 + 0.05
	minX := int(math.Floor(x - half))
	maxX := int(math.Floor(x + half))
	minY := int(math.Floor(y + 1e-4))
	maxY := int(math.Floor(y + height - 1e-4))
	minZ := int(math.Floor(z - half))
	maxZ := int(math.Floor(z + half))
	for bx := minX; bx <= maxX; bx++ {
		cx := int32(bx >> 4)
		for bz := minZ; bz <= maxZ; bz++ {
			cz := int32(bz >> 4)
			if !cache.IsChunkLoaded(cx, cz) {
				continue
			}
			for by := minY; by <= maxY; by++ {
				if by < world.MinY || by >= world.MinY+world.WorldHeight {
					continue
				}
				st := cache.GetBlock(bx, by, bz)
				if st != world.StateAir && world.BlockName(st) == "minecraft:cactus" {
					return true
				}
			}
		}
	}
	return false
}
