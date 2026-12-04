package server

import (
	"math"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// RavagerBehaviorState tracks a `minecraft:ravager` entity's shield-stun timer,
// roar state, and mounted illager rider.
type RavagerBehaviorState struct {
	EntityID       int32
	AttackTicks    int
	StunnedTicks   int
	RoarTicks      int
	RiderEntityID  int32
	AttackCooldown int
}

// RavagerBlockBreakHook is an optional callback for Agent C invoked when a
// Ravager tramples/breaks a leaf or crop block at (x, y, z) in dimension.
type RavagerBlockBreakHook func(dimension string, x, y, z int, blockState uint16) bool

// ============================================================================
// 6. RAVAGER (minecraft:ravager, ID 109) — SHIELD STUN, ROAR & BLOCK BREAKING
// ============================================================================

// GetRavagerState returns a snapshot of the RavagerBehaviorState for entityID.
func (s *Server) GetRavagerState(entityID int32) (RavagerBehaviorState, bool) {
	if s == nil {
		return RavagerBehaviorState{}, false
	}
	mgr := s.illagerManager()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	st, ok := mgr.ravagers[entityID]
	if !ok || st == nil {
		return RavagerBehaviorState{}, false
	}
	return *st, true
}

// SetRavagerBlockBreakHook registers an optional block-breaking callback for
// Agent C invoked when a Ravager tramples leaves or crops.
func (s *Server) SetRavagerBlockBreakHook(hook RavagerBlockBreakHook) {
	if s == nil {
		return
	}
	mgr := s.illagerManager()
	mgr.mu.Lock()
	mgr.ravagerBreakHook = hook
	mgr.mu.Unlock()
}

// MountIllagerOnRavager mounts an Illager (`riderID`: Pillager, Vindicator, or
// Evoker) onto Ravager `ravagerID` and broadcasts `ClientboundSetPassengersPacket`.
func (s *Server) MountIllagerOnRavager(ravagerID, riderID int32) bool {
	if s == nil || s.entities == nil || ravagerID <= 0 || riderID <= 0 {
		return false
	}
	ravEnt := s.entities.Get(ravagerID)
	riderEnt := s.entities.Get(riderID)
	if ravEnt == nil || riderEnt == nil || canonicalResourceName(ravEnt.TypeName) != MobTypeRavager {
		return false
	}
	s.ensureIllagerOrRaiderState(ravagerID, MobTypeRavager, false)
	mgr := s.illagerManager()
	mgr.mu.Lock()
	if st := mgr.ravagers[ravagerID]; st != nil {
		st.RiderEntityID = riderID
	}
	mgr.mu.Unlock()

	s.entities.Update(riderID, func(e *world.Entity) {
		e.X = ravEnt.X
		e.Y = ravEnt.Y + RavagerPassengerOffsetY2612
		e.Z = ravEnt.Z
	})
	_, _ = s.MountEntityOnVehicle(riderID, ravagerID)
	cp := ravEnt.ChunkPos()
	s.BroadcastDimensionChunk(ravEnt.EffectiveDimension(), cp.X, cp.Z, protocol.PlaySetPassengers,
		EncodeSetPassengersPacket(ravagerID, []int32{riderID}))
	return true
}

// OnRavagerBlockedByShield stuns Ravager `ravagerID` for `RavagerStunDurationTicks`
// (`40` ticks = 2 seconds) when its melee attack is blocked by a player's shield,
// playing `SoundRavagerStunned` and broadcasting `EntityEventRavagerStunned` (39).
// When the 40-tick stun expires, the Ravager automatically unleashes `PerformRavagerRoar`!
func (s *Server) OnRavagerBlockedByShield(ravagerID int32) bool {
	if s == nil || s.entities == nil {
		return false
	}
	ent := s.entities.Get(ravagerID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeRavager {
		return false
	}
	s.ensureIllagerOrRaiderState(ravagerID, MobTypeRavager, false)
	mgr := s.illagerManager()
	mgr.mu.Lock()
	st := mgr.ravagers[ravagerID]
	st.StunnedTicks = RavagerStunDurationTicks
	mgr.mu.Unlock()

	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundRavagerStunned, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayEntityEvent,
		EncodeEntityEventPacket(ravagerID, EntityEventRavagerStunned))
	return true
}

// PerformRavagerRoar unleashes the Ravager's AoE Roar after recovering from a
// shield stun:
//   - Plays `SoundRavagerRoar` and broadcasts `EntityEventRavagerRoar` (69).
//   - Deals `6.0 HP` (`RavagerRoarDamage`) and applies `1.6` radial knockback to
//     all nearby survival/adventure players and non-illager mobs within `4.0` blocks.
func (s *Server) PerformRavagerRoar(ravagerID int32) (hitCount int) {
	if s == nil || s.entities == nil {
		return 0
	}
	ent := s.entities.Get(ravagerID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeRavager {
		return 0
	}
	s.ensureIllagerOrRaiderState(ravagerID, MobTypeRavager, false)
	mgr := s.illagerManager()
	mgr.mu.Lock()
	if st := mgr.ravagers[ravagerID]; st != nil {
		st.StunnedTicks = 0
		if st.RoarTicks <= 0 {
			st.RoarTicks = RavagerRoarShockwaveTick2612
		}
	}
	mgr.mu.Unlock()

	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundRavagerRoar, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayEntityEvent,
		EncodeEntityEventPacket(ravagerID, EntityEventRavagerRoar))
	s.EmitVibration(VibrationEvent{
		Dimension:      dim,
		Type:           GameEventEntityAction,
		X:              ent.X,
		Y:              ent.Y,
		Z:              ent.Z,
		SourceEntityID: ravagerID,
	})

	// Ravager.roar() scans `this.getBoundingBox().inflate(4.0D)` (`halfW = 0.975 + 4.0 = 4.975`, `Y in [Y-4.0, Y+6.2]`).
	ravHalfW := RavagerHitboxWidth2612*0.5 + RavagerRoarRange
	ravMinY := ent.Y - RavagerRoarRange
	ravMaxY := ent.Y + RavagerHitboxHeight2612 + RavagerRoarRange
	mobGriefing := s.MobGriefing()

	for _, p := range s.onlinePlayersSnapshot() {
		if p == nil || p.IsDead() {
			continue
		}
		snap := p.Snapshot()
		if world.NormalizeDimension(snap.Dimension) != dim || snap.GameMode == GameModeSpectator {
			continue
		}
		if math.Abs(snap.X-ent.X) <= ravHalfW+0.3 && math.Abs(snap.Z-ent.Z) <= ravHalfW+0.3 &&
			snap.Y+1.8 >= ravMinY && snap.Y <= ravMaxY {
			if snap.GameMode != GameModeCreative {
				scaled := ScaleDamageByDifficulty(RavagerRoarDamage, s.Difficulty())
				s.DamagePlayerWithArmor(p, scaled, "mob")
			}
			vx, vy, vz := ComputeRavagerStrongKnockback2612(ent.X, ent.Z, snap.X, snap.Z)
			if p.send != nil {
				_ = p.send(protocol.PlaySetEntityMotion, EncodeSetEntityMotionPacket(p.EntityID, vx, vy, vz))
			}
			hitCount++
		}
	}

	allEnts := s.entities.AppendAll(nil)
	for i := range allEnts {
		other := &allEnts[i]
		if other.ID == ravagerID || other.EffectiveDimension() != dim || other.IsItem() || other.IsExperienceOrb() {
			continue
		}
		otherNorm := canonicalResourceName(other.TypeName)
		if otherNorm == MobTypeRavager {
			continue
		}
		if !mobGriefing && otherNorm == "minecraft:armor_stand" {
			continue
		}
		if math.Abs(other.X-ent.X) <= ravHalfW+0.4 && math.Abs(other.Z-ent.Z) <= ravHalfW+0.4 &&
			other.Y+1.8 >= ravMinY && other.Y <= ravMaxY {
			// Ravager.roar(): `if (!(livingEntity instanceof AbstractIllager)) { hurtServer(mobAttack, 6.0F); }`
			if !IsIllagerMob(otherNorm) {
				s.applyDamageToMob(other, RavagerRoarDamage, nil, 0, false, false)
			}
			// `strongKnockback` applies to all matched non-Ravager entities (including AbstractIllager)!
			if curEnt := s.entities.Get(other.ID); curEnt != nil {
				vx, vy, vz := ComputeRavagerStrongKnockback2612(ent.X, ent.Z, curEnt.X, curEnt.Z)
				kbRes := ResolveMobKnockbackResistance2612(s, curEnt)
				scale := 1.0 - kbRes
				if scale < 0 {
					scale = 0
				}
				vx *= scale
				vz *= scale
				nx, ny, nz := curEnt.X+vx*0.25, curEnt.Y, curEnt.Z+vz*0.25
				if cache := s.DimensionChunks(dim); cache != nil {
					feetY := int(math.Floor(curEnt.Y + 0.01))
					if sx, sy, sz, ok := tryApplyHorizontalStep(cache, curEnt.X, feetY, curEnt.Z, nx, nz); ok {
						nx, ny, nz = sx, float64(sy), sz
					} else {
						nx, nz = curEnt.X, curEnt.Z
					}
				}
				s.entities.Update(other.ID, func(e *world.Entity) {
					e.X, e.Y, e.Z = nx, ny, nz
					e.VelocityX = clampVelocityShort(vx)
					e.VelocityY = clampVelocityShort(vy)
					e.VelocityZ = clampVelocityShort(vz)
				})
				ocp := curEnt.ChunkPos()
				s.BroadcastDimensionChunk(dim, ocp.X, ocp.Z, protocol.PlaySetEntityMotion,
					EncodeSetEntityMotionPacket(other.ID, vx, vy, vz))
			}
			hitCount++
		}
	}
	return hitCount
}

// IsRavagerBreakableBlock reports whether `blockState` is a block that a
// moving Ravager destroys when `mobGriefing` is enabled (all `#minecraft:leaves`
// per `Ravager.aiStep`, plus crops, stems, bamboo, sweet berry bushes, and chorus flowers).
func IsRavagerBreakableBlock(blockState uint16) bool {
	if blockState == world.StateAir {
		return false
	}
	if IsRavagerLeafBlock2612(blockState) || world.IsChorusFlowerBlock(blockState) {
		return true
	}
	name := canonicalResourceName(world.BlockName(blockState))
	switch name {
	case "minecraft:wheat", "minecraft:carrots", "minecraft:potatoes", "minecraft:beetroots",
		"minecraft:melon_stem", "minecraft:attached_melon_stem",
		"minecraft:pumpkin_stem", "minecraft:attached_pumpkin_stem",
		"minecraft:sweet_berry_bush", "minecraft:bamboo", "minecraft:torchflower_crop", "minecraft:pitcher_crop":
		return true
	default:
		return false
	}
}

// RavagerDestroyBlocksAround checks blocks intersecting Ravager `ravagerID`'s
// `getBoundingBox().inflate(0.2D)` (`width=1.95 -> ±1.175`, `height=2.2 -> [-0.2, +2.4]`)
// and breaks any `IsRavagerBreakableBlock` blocks when BOTH `s.MobGriefing()` and
// `s.CreeperBlockGriefing()` are enabled (`Ravager.aiStep` in `26.1.2.jar`).
func (s *Server) RavagerDestroyBlocksAround(ravagerID int32) (brokenBlocks [][3]int) {
	if s == nil || s.entities == nil || !s.MobGriefing() || !s.CreeperBlockGriefing() {
		return nil
	}
	ent := s.entities.Get(ravagerID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeRavager {
		return nil
	}
	dim := ent.EffectiveDimension()
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return nil
	}
	mgr := s.illagerManager()
	mgr.mu.RLock()
	hook := mgr.ravagerBreakHook
	mgr.mu.RUnlock()

	halfW := RavagerHitboxWidth2612*0.5 + RavagerLeavesInflate2612 // 0.975 + 0.2 = 1.175
	minX := int(math.Floor(ent.X - halfW))
	maxX := int(math.Floor(ent.X + halfW))
	minY := int(math.Floor(ent.Y - RavagerLeavesInflate2612))
	maxY := int(math.Floor(ent.Y + RavagerHitboxHeight2612 + RavagerLeavesInflate2612))
	minZ := int(math.Floor(ent.Z - halfW))
	maxZ := int(math.Floor(ent.Z + halfW))

	tileDrops := s.DoTileDrops()
	for by := minY; by <= maxY; by++ {
		if by < world.MinY || by >= world.MinY+world.WorldHeight {
			continue
		}
		for bx := minX; bx <= maxX; bx++ {
			for bz := minZ; bz <= maxZ; bz++ {
				blk := cache.GetBlock(bx, by, bz)
				if !IsRavagerBreakableBlock(blk) {
					continue
				}
				if hook != nil && hook(dim, bx, by, bz, blk) {
					brokenBlocks = append(brokenBlocks, [3]int{bx, by, bz})
					continue
				}
				if tileDrops {
					if drop, ok := world.BlockDropItem(blk); ok && !drop.IsEmpty() {
						_, _ = s.SpawnItemEntityInDimension(dim, float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, drop)
					}
				}
				_, res := cache.BreakBlockWithUpdates(bx, by, bz)
				for _, ch := range res.Changes {
					s.broadcastMobBlockUpdate(dim, ch.Pos.X, ch.Pos.Y, ch.Pos.Z, ch.NewState)
				}
				s.broadcastMobBlockUpdate(dim, bx, by, bz, world.StateAir)
				brokenBlocks = append(brokenBlocks, [3]int{bx, by, bz})
			}
		}
	}
	return brokenBlocks
}

func (s *Server) tickRavagers() {
	mgr := s.illagerManager()
	mgr.mu.RLock()
	if len(mgr.ravagers) == 0 {
		mgr.mu.RUnlock()
		return
	}
	ids := make([]int32, 0, len(mgr.ravagers))
	for id := range mgr.ravagers {
		ids = append(ids, id)
	}
	mgr.mu.RUnlock()

	for _, id := range ids {
		ent := s.entities.Get(id)
		if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeRavager {
			mgr.mu.Lock()
			delete(mgr.ravagers, id)
			mgr.mu.Unlock()
			continue
		}
		// Exact `Ravager.aiStep()` tick order (`26.1.2.jar` lines 2119..2164):
		//  1) if `roarTick > 0`: `--roarTick`; if `roarTick == 10`: `roar()`.
		//  2) if `attackTick > 0`: `--attackTick`.
		//  3) if `stunnedTick > 0`: `--stunnedTick`; if `stunnedTick == 0`: playSound(RAVAGER_ROAR) and `roarTick = 20`.
		mgr.mu.Lock()
		st := mgr.ravagers[id]
		if st == nil {
			mgr.mu.Unlock()
			continue
		}
		wasImmobile := IsRavagerImmobile2612(*st)
		var triggerRoarShockwave, playRoarStartSound bool
		if st.RoarTicks > 0 {
			st.RoarTicks--
			if st.RoarTicks == RavagerRoarShockwaveTick2612 {
				triggerRoarShockwave = true
			}
		}
		if st.AttackTicks > 0 {
			st.AttackTicks--
		}
		if st.AttackCooldown > 0 {
			st.AttackCooldown--
		}
		if st.StunnedTicks > 0 {
			st.StunnedTicks--
			if st.StunnedTicks == 0 {
				st.RoarTicks = RavagerRoarTotalTicks2612
				playRoarStartSound = true
			}
		}
		isImmobile := wasImmobile || IsRavagerImmobile2612(*st)
		riderID := st.RiderEntityID
		mgr.mu.Unlock()

		dim := ent.EffectiveDimension()
		cp := ent.ChunkPos()
		if playRoarStartSound {
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
				EncodeSoundPacket(SoundRavagerRoar, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
		}
		if triggerRoarShockwave {
			s.PerformRavagerRoar(id)
		}
		if riderID > 0 {
			if riderEnt := s.entities.Get(riderID); riderEnt != nil && s.MobHealth(riderID) > 0 {
				s.entities.Update(riderID, func(e *world.Entity) {
					e.X = ent.X
					e.Y = ent.Y + RavagerPassengerOffsetY2612
					e.Z = ent.Z
				})
			} else {
				mgr.mu.Lock()
				if cur := mgr.ravagers[id]; cur != nil && cur.RiderEntityID == riderID {
					cur.RiderEntityID = 0
				}
				mgr.mu.Unlock()
			}
		}
		if !isImmobile {
			_ = s.RavagerDestroyBlocksAround(id)
		}
	}
}
