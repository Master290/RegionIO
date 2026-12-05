package server

import (
	"errors"
	"math"
	"math/rand"
	"strings"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// ============================================================================
// 3. MAGMA CUBE & SLIME (SIZE SPLIT, FIRE/LAVA IMMUNE, ARMOR, LAVA JUMP AI)
// ============================================================================

// MagmaCubeState tracks jump delay, lava swimming, and melee cooldown for an
// active `minecraft:magma_cube` or `minecraft:slime`.
type MagmaCubeState struct {
	EntityID          int32
	TypeName          string
	Dimension         string
	JumpDelay         int
	AttackCooldown    int
	InLava            bool
	JumpCount         int
	WantedYaw         float32
	NextRandomizeTime int
	GrowTiredTimer    int
	TargetPlayer      *PlayerSession
	TickCounter       int
}

// EncodeSlimeSizeDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating Slime/MagmaCube.ID_SIZE (index 16, INT).
func EncodeSlimeSizeDataPacket(entityID, size int32) []byte {
	w := protocol.NewWriter(12)
	w.VarInt(entityID)
	w.Byte(EntityDataSlimeSizeID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(size)
	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeSlimeSizeDataPacket decodes a ClientboundSetEntityDataPacket (0x63)
// produced by EncodeSlimeSizeDataPacket.
func DecodeSlimeSizeDataPacket(data []byte) (entityID, size int32, err error) {
	r := protocol.NewReader(data)
	entityID, err = r.VarInt()
	if err != nil {
		return 0, 0, err
	}
	idx, err := r.ReadByte()
	if err != nil || idx != EntityDataSlimeSizeID {
		return 0, 0, errors.New("slime: unexpected entity data index")
	}
	ser, err := r.VarInt()
	if err != nil || ser != EntityDataSerializerInt {
		return 0, 0, errors.New("slime: unexpected entity data serializer")
	}
	size, err = r.VarInt()
	if err != nil {
		return 0, 0, err
	}
	term, err := r.ReadByte()
	if err != nil || term != 0xFF {
		return 0, 0, errors.New("slime: missing 0xFF terminator")
	}
	return entityID, size, nil
}

// MagmaCubeAttackDamage returns the base melee contact damage dealt by a
// `minecraft:magma_cube` of the given size (`size + 2`: size 1 -> 3.0, size 2 -> 4.0, size 4 -> 6.0).
func MagmaCubeAttackDamage(size int) float32 {
	if size < 1 {
		size = 1
	}
	return float32(size + 2)
}

// SlimeAttackDamage returns the base melee contact damage dealt by a
// `minecraft:slime` of the given size (size 1 deals 0 damage; size > 1 deals `float32(size)`).
func SlimeAttackDamage(size int) float32 {
	if size <= 1 {
		return 0
	}
	return float32(size)
}

// MagmaCubeArmorPoints returns the vanilla intrinsic armor points of a
// `minecraft:magma_cube` of the given size (`3 * size`: size 1 -> 3, size 2 -> 6, size 4 -> 12).
func MagmaCubeArmorPoints(size int) int {
	if size < 1 {
		size = 1
	}
	pts := size * MagmaCubeArmorPerSize
	if pts > 20 {
		pts = 20
	}
	return pts
}

// ReduceMagmaCubeDamageByArmor applies a Magma Cube's intrinsic `3 * size`
// armor reduction to incoming physical damage using `DamageAfterArmor`.
func (s *Server) ReduceMagmaCubeDamageByArmor(entityID int32, rawDamage float32) float32 {
	if s == nil || rawDamage <= 0 {
		return rawDamage
	}
	size := s.SlimeSize(entityID)
	armor := float32(MagmaCubeArmorPoints(size))
	return DamageAfterArmor(rawDamage, armor, 0)
}

// IsMagmaCubeImmuneToDamageCause reports whether a `minecraft:magma_cube` is
// completely immune to the given damage cause (`fire`, `in_fire`, `on_fire`,
// `lava`, `hot_floor`, `fall`).
func IsMagmaCubeImmuneToDamageCause(cause string) bool {
	norm := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(cause)), "minecraft:")
	switch norm {
	case "fire", "in_fire", "on_fire", "lava", "hot_floor", "fall", "campfire":
		return true
	default:
		return false
	}
}

func (s *Server) ensureMagmaOrSlimeState(entityID int32, typeName, dimension string) *MagmaCubeState {
	mgr := s.netherHostileManager()
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	if st, ok := mgr.magmaCubes[entityID]; ok && st != nil {
		return st
	}
	canon := canonicalResourceName(typeName)
	initDelay := 15
	if canon == MobTypeMagmaCube {
		initDelay = 60
	}
	st := &MagmaCubeState{
		EntityID:  entityID,
		TypeName:  canon,
		Dimension: world.NormalizeDimension(dimension),
		JumpDelay: initDelay,
	}
	mgr.magmaCubes[entityID] = st
	return st
}

// GetMagmaCubeState returns a snapshot of the MagmaCubeState for entityID.
func (s *Server) GetMagmaCubeState(entityID int32) (MagmaCubeState, bool) {
	if s == nil {
		return MagmaCubeState{}, false
	}
	mgr := s.netherHostileManager()
	mgr.mu.RLock()
	st, ok := mgr.magmaCubes[entityID]
	var out MagmaCubeState
	if ok && st != nil {
		out = *st
	}
	mgr.mu.RUnlock()
	return out, ok && st != nil
}

func (s *Server) tickSingleMagmaCubeOrSlime(entityID int32, rng *rand.Rand) {
	ent := s.entities.Get(entityID)
	mgr := s.netherHostileManager()
	mgr.mu.Lock()
	st, ok := mgr.magmaCubes[entityID]
	if !ok || st == nil || ent == nil {
		delete(mgr.magmaCubes, entityID)
		mgr.mu.Unlock()
		return
	}
	_, noAI, silent, _ := s.GetSlimeOrMagmaCubeCustomProps2612(entityID)
	if noAI {
		mgr.mu.Unlock()
		return
	}
	st.TickCounter++
	if st.JumpDelay > 0 {
		st.JumpDelay--
	}
	if st.AttackCooldown > 0 {
		st.AttackCooldown--
	}
	if st.GrowTiredTimer > 0 {
		st.GrowTiredTimer--
	}
	snap := *st
	mgr.mu.Unlock()

	dim := ent.EffectiveDimension()
	isMagma := snap.TypeName == MobTypeMagmaCube
	size := s.SlimeSize(entityID)

	// 1. Check lava / water immersion (`SlimeFloatGoal` 80% per-tick jump + `MagmaCube.jumpInLiquid(LAVA)` = `0.22 + 0.05*size`).
	cache := s.DimensionChunks(dim)
	inLava := false
	inWater := false
	if cache != nil {
		bx, by, bz := int(math.Floor(ent.X)), int(math.Floor(ent.Y)), int(math.Floor(ent.Z))
		blk := cache.GetBlock(bx, by, bz)
		blkName := canonicalResourceName(world.BlockName(blk))
		if blkName == "minecraft:lava" {
			inLava = true
		} else if blk == world.StateWater || cache.FluidHeightAt(bx, by, bz) > 0 {
			inWater = true
		}
	}
	if isMagma && inLava {
		if !snap.InLava || rng == nil || rng.Float32() < SlimeFloatGoalJumpChance2612 {
			vy := ComputeMagmaCubeLavaJumpVelocity2612(size)
			s.entities.Update(entityID, func(e *world.Entity) {
				e.Y += vy
				e.VelocityY = clampVelocityShort(vy)
				e.OnGround = false
			})
		}
	} else if inWater {
		if rng == nil || rng.Float32() < SlimeFloatGoalJumpChance2612 {
			vy := SlimeWaterJumpDeltaY2612
			s.entities.Update(entityID, func(e *world.Entity) {
				e.Y += vy
				e.VelocityY = clampVelocityShort(vy)
				e.OnGround = false
			})
		}
	}
	mgr.mu.Lock()
	if cur, ok := mgr.magmaCubes[entityID]; ok && cur != nil {
		cur.InLava = inLava
	}
	mgr.mu.Unlock()

	ent = s.entities.Get(entityID)
	if ent == nil {
		return
	}

	// 2. Acquire nearest survival/adventure target player within 16 blocks with `|player.Y - slime.Y| <= 4.0`
	//    (`Slime.registerGoals` selector + `SlimeAttackGoal.growTiredTimer = 300`).
	target := snap.TargetPlayer
	if target != nil {
		if target.IsDead() || world.NormalizeDimension(target.Dimension()) != dim {
			target = nil
		} else {
			ts := target.Snapshot()
			dx, dy, dz := ts.X-ent.X, ts.Y-ent.Y, ts.Z-ent.Z
			if ts.GameMode == GameModeCreative || ts.GameMode == GameModeSpectator ||
				dx*dx+dy*dy+dz*dz > MagmaCubeAggroRange*MagmaCubeAggroRange || snap.GrowTiredTimer <= 0 {
				target = nil
			}
		}
	}
	if target == nil {
		bestDistSq := MagmaCubeAggroRange * MagmaCubeAggroRange
		for _, p := range s.onlinePlayersSnapshot() {
			if p == nil || p.IsDead() {
				continue
			}
			ps := p.Snapshot()
			if world.NormalizeDimension(ps.Dimension) != dim || ps.GameMode == GameModeCreative || ps.GameMode == GameModeSpectator {
				continue
			}
			if math.Abs(ps.Y-ent.Y) > SlimeTargetMaxVerticalDiff2612 {
				continue
			}
			dx, dy, dz := ps.X-ent.X, ps.Y-ent.Y, ps.Z-ent.Z
			dSq := dx*dx + dy*dy + dz*dz
			if dSq <= bestDistSq {
				bestDistSq = dSq
				target = p
			}
		}
		mgr.mu.Lock()
		if cur, ok := mgr.magmaCubes[entityID]; ok && cur != nil {
			cur.TargetPlayer = target
			if target != nil {
				cur.GrowTiredTimer = SlimeAttackGrowTiredTicks2612
			}
		}
		mgr.mu.Unlock()
	}

	// 2b. Rotation (`SlimeAttackGoal`: `lookAt(target, 10.0F, 10.0F)` vs `SlimeRandomDirectionGoal` + `SlimeMoveControl` `rotlerp 90.0F`).
	curYaw := ent.Yaw
	if target != nil && !target.IsDead() {
		tSnap := target.Snapshot()
		dx := tSnap.X - ent.X
		dz := tSnap.Z - ent.Z
		if math.Hypot(dx, dz) > 1e-4 {
			goalYaw := yawToward(dx, dz)
			curYaw = RotlerpDegrees2612(ent.Yaw, goalYaw, SlimeAttackLookMaxTurnDeg2612)
		}
		mgr.mu.Lock()
		if cur, ok := mgr.magmaCubes[entityID]; ok && cur != nil {
			cur.WantedYaw = curYaw
		}
		mgr.mu.Unlock()
	} else {
		nextRand := snap.NextRandomizeTime - 1
		wantedYaw := snap.WantedYaw
		if nextRand <= 0 {
			if rng != nil {
				nextRand = SlimeRandomDirMinTicks2612 + rng.Intn(SlimeRandomDirMaxTicks2612-SlimeRandomDirMinTicks2612+1)
				wantedYaw = float32(rng.Intn(360)) - 180.0
			} else {
				nextRand = 60
			}
		}
		curYaw = RotlerpDegrees2612(ent.Yaw, wantedYaw, SlimeMoveControlMaxTurnDeg2612)
		mgr.mu.Lock()
		if cur, ok := mgr.magmaCubes[entityID]; ok && cur != nil {
			cur.WantedYaw = wantedYaw
			cur.NextRandomizeTime = nextRand
		}
		mgr.mu.Unlock()
	}
	s.entities.Update(entityID, func(e *world.Entity) {
		e.Yaw = curYaw
		e.HeadYaw = curYaw
	})
	ent = s.entities.Get(entityID)
	if ent == nil {
		return
	}

	// 3. Hop/jump along facing yaw when JumpDelay reaches 0 (`SlimeMoveControl.tick` + `jumpFromGround`).
	if snap.JumpDelay <= 0 {
		hasTarget := target != nil && !target.IsDead()
		nextDelay := RollSlimeJumpDelay2612(isMagma, size, hasTarget, rng)
		_, hopSpeed, _, _, _ := SlimeAttributesBySize2612(isMagma, size)
		if inLava || inWater {
			hopSpeed *= SlimeFloatSpeedModifier2612
		}
		if hasTarget {
			tSnap := target.Snapshot()
			hDist := math.Hypot(tSnap.X-ent.X, tSnap.Z-ent.Z)
			if hopSpeed > hDist {
				hopSpeed = hDist
			}
		}
		rad := float64(curYaw) * (math.Pi / 180.0)
		stepX := -math.Sin(rad) * hopSpeed
		stepZ := math.Cos(rad) * hopSpeed
		jumpVY := ComputeSlimeJumpVelocityY2612(isMagma, size)
		nextX := ent.X + stepX
		nextZ := ent.Z + stepZ
		nextY := ent.Y
		curFeetY := int(math.Floor(ent.Y + 0.01))
		if cache != nil {
			if nx, ny, nz, stepOK := tryApplyHorizontalStep(cache, ent.X, curFeetY, ent.Z, nextX, nextZ); stepOK {
				nextX, nextY, nextZ = nx, float64(ny), nz
			}
		}
		s.entities.Update(entityID, func(e *world.Entity) {
			e.X = nextX
			e.Y = nextY
			e.Z = nextZ
			e.Yaw = curYaw
			e.HeadYaw = curYaw
			e.VelocityX = clampVelocityShort(stepX)
			e.VelocityY = clampVelocityShort(jumpVY)
			e.VelocityZ = clampVelocityShort(stepZ)
		})
		if !silent {
			_, _, _, jumpSnd := SlimeSoundSet2612(isMagma, size)
			vol := float32(0.4 * float64(size))
			cp := ent.ChunkPos()
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
				EncodeSoundPacket(jumpSnd, SoundSourceHostile, nextX, nextY, nextZ, vol, 1.0, 0))
		}
		mgr.mu.Lock()
		if cur, ok := mgr.magmaCubes[entityID]; ok && cur != nil {
			cur.JumpDelay = nextDelay
			cur.JumpCount++
		}
		mgr.mu.Unlock()
	}

	// 4. Melee contact damage (`Slime.dealDamage`: requires `isDealsDamage()` + melee range + `hasLineOfSight`!).
	if target != nil && !target.IsDead() && snap.AttackCooldown <= 0 {
		ent = s.entities.Get(entityID)
		if ent == nil {
			return
		}
		var dmg float32
		if isMagma {
			dmg = MagmaCubeAttackDamage(size)
		} else {
			dmg = SlimeAttackDamage(size)
		}
		if dmg > 0 {
			tSnap := target.Snapshot()
			reach := 0.8 + float64(size)*0.35
			dx := tSnap.X - ent.X
			dy := tSnap.Y - ent.Y
			dz := tSnap.Z - ent.Z
			if dx*dx+dy*dy+dz*dz <= reach*reach &&
				hasColliderLineOfSight2612(cache, ent.X, ent.Y+SlimeBaseEyeHeight2612*float64(size), ent.Z, tSnap.X, tSnap.Y+1.62, tSnap.Z) {
				s.AttackPlayerFromMob(entityID, snap.TypeName, ent.X, ent.Z, target, dmg)
				if !silent {
					cp := ent.ChunkPos()
					s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
						EncodeSoundPacket(SoundSlimeAttack, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
				}
				mgr.mu.Lock()
				if cur, ok := mgr.magmaCubes[entityID]; ok && cur != nil {
					cur.AttackCooldown = 20
				}
				mgr.mu.Unlock()
			}
		}
	}
}
