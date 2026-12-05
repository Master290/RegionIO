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
		if !IsFireImmuneMob(mob.TypeName) && !s.HasEntityEffect(mob.ID, EffectFireResistance) {
			if dmg, ok := s.CampfireContactDamageAt(dim, bx, by, bz); ok && dmg > 0 {
				s.applyEnvironmentalPanicDamageToMob(mob, dmg)
			} else if fDmg, fOK := s.FireDamageAtPosition(dim, mob.X, mob.Y, mob.Z, 0.6, 1.8); fOK && fDmg > 0 {
				s.applyEnvironmentalPanicDamageToMob(mob, fDmg)
			}
		}
	}
}
