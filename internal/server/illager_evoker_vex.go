package server

import (
	"errors"
	"math"
	"math/rand"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// EvokerFangsState tracks a summoned `minecraft:evoker_fangs` entity.
type EvokerFangsState struct {
	EntityID           int32
	Dimension          string
	OwnerID            int32
	WarmupDelayTicks   int
	LifeTicks          int
	LifeTicksRemaining int
	SentSpikeEvent     bool
	HasDealtDamage     bool
}

// VexBehaviorState tracks a `minecraft:vex` entity (including its summoner
// `OwnerEvokerID`, charging flag, bound origin, and limited life decay timer).
type VexBehaviorState struct {
	EntityID         int32
	OwnerEvokerID    int32
	Charging         bool
	LifeTicks        int
	MaxLifeTicks     int
	LimitedLifeTicks int
	HasLimitedLife   bool
	HasBoundOrigin   bool
	BoundOriginX     int
	BoundOriginY     int
	BoundOriginZ     int
	AttackCooldown   int
}

// SheepWoolColor returns the current DyeColor byte (0..15, default 0 = White)
// of a sheep entity.
func (s *Server) SheepWoolColor(entityID int32) byte {
	if s == nil {
		return 0
	}
	mgr := s.illagerManager()
	mgr.mu.RLock()
	col := mgr.sheepWoolColors[entityID]
	mgr.mu.RUnlock()
	return col & 0x0F
}

// SetSheepWoolColor updates the DyeColor byte (0..15) of a sheep entity and
// broadcasts `EncodeSheepWoolDataPacket`.
func (s *Server) SetSheepWoolColor(entityID int32, color byte) {
	if s == nil {
		return
	}
	col := color & 0x0F
	mgr := s.illagerManager()
	mgr.mu.Lock()
	mgr.sheepWoolColors[entityID] = col
	mgr.mu.Unlock()
	if s.entities != nil {
		if ent := s.entities.Get(entityID); ent != nil {
			cp := ent.ChunkPos()
			s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetEntityDataCB,
				EncodeSheepWoolDataPacket(entityID, col, s.IsSheepSheared(entityID)))
		}
	}
}

// EncodeSpellcasterDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating `Raider.IS_CELEBRATING` (index 16, BOOLEAN) and
// `SpellcasterIllager.DATA_SPELL_CASTING_ID` (index 17, BYTE: 0..5).
func EncodeSpellcasterDataPacket(entityID int32, celebrating bool, spellID byte) []byte {
	w := protocol.NewWriter(16)
	w.VarInt(entityID)
	w.Byte(EntityDataRaiderCelebratingID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(celebrating)
	w.Byte(EntityDataSpellcasterSpellID)
	w.VarInt(EntityDataSerializerByte)
	w.Byte(spellID)
	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeSpellcasterDataPacket decodes a ClientboundSetEntityDataPacket produced
// by EncodeSpellcasterDataPacket.
func DecodeSpellcasterDataPacket(r *protocol.Reader) (entityID int32, celebrating bool, spellID byte, err error) {
	entityID, err = r.VarInt()
	if err != nil {
		return 0, false, 0, err
	}
	for {
		idx, err := r.ReadByte()
		if err != nil {
			return 0, false, 0, err
		}
		if idx == 0xFF {
			break
		}
		ser, err := r.VarInt()
		if err != nil {
			return 0, false, 0, err
		}
		switch idx {
		case EntityDataRaiderCelebratingID:
			if ser != EntityDataSerializerBool {
				return 0, false, 0, errors.New("illager: unexpected celebrating serializer")
			}
			celebrating, err = r.Bool()
		case EntityDataSpellcasterSpellID:
			if ser != EntityDataSerializerByte {
				return 0, false, 0, errors.New("illager: unexpected spell ID serializer")
			}
			spellID, err = r.ReadByte()
		default:
			return 0, false, 0, errors.New("illager: unexpected spellcaster data index")
		}
		if err != nil {
			return 0, false, 0, err
		}
	}
	return entityID, celebrating, spellID, nil
}

// EncodeVexDataPacket encodes a ClientboundSetEntityDataPacket (0x63) updating
// `Vex.DATA_FLAGS_ID` (index 16, BYTE: 0x01 = charging).
func EncodeVexDataPacket(entityID int32, charging bool) []byte {
	var flags byte
	if charging {
		flags = VexFlagCharging
	}
	w := protocol.NewWriter(12)
	w.VarInt(entityID)
	w.Byte(EntityDataVexFlagsID)
	w.VarInt(EntityDataSerializerByte)
	w.Byte(flags)
	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeVexDataPacket decodes a ClientboundSetEntityDataPacket produced by
// EncodeVexDataPacket.
func DecodeVexDataPacket(r *protocol.Reader) (entityID int32, charging bool, err error) {
	entityID, err = r.VarInt()
	if err != nil {
		return 0, false, err
	}
	idx, err := r.ReadByte()
	if err != nil {
		return 0, false, err
	}
	if idx != EntityDataVexFlagsID {
		return 0, false, errors.New("vex: unexpected data index")
	}
	ser, err := r.VarInt()
	if err != nil {
		return 0, false, err
	}
	if ser != EntityDataSerializerByte {
		return 0, false, errors.New("vex: unexpected serializer")
	}
	flags, err := r.ReadByte()
	if err != nil {
		return 0, false, err
	}
	end, err := r.ReadByte()
	if err != nil || end != 0xFF {
		return 0, false, errors.New("vex: missing SynchedEntityData end byte")
	}
	return entityID, (flags & VexFlagCharging) != 0, nil
}

// ============================================================================
// 3. EVOKER, EVOKER FANGS, WOLOLO & VEX
// ============================================================================

// SpawnVex spawns a `minecraft:vex` (`14.0 HP`) at `(x, y, z)` in `dimension`,
// optionally summoned by `ownerEvokerID` (with limited life decay after
// `VexLifeDecayStartTicks` ticks).
func (s *Server) SpawnVex(dimension string, x, y, z float64, ownerEvokerID int32) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	id := s.entities.Add(&world.Entity{
		TypeID:    ResolveEntityTypeID(MobTypeVex),
		TypeName:  MobTypeVex,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  false,
	})
	s.SetMobHealth(id, DefaultVexMaxHealth)

	mgr := s.illagerManager()
	mgr.mu.Lock()
	mgr.vexes[id] = &VexBehaviorState{
		EntityID:         id,
		OwnerEvokerID:    ownerEvokerID,
		MaxLifeTicks:     VexLifeDecayStartTicks,
		LimitedLifeTicks: VexLifeDecayStartTicks,
		HasLimitedLife:   ownerEvokerID > 0,
		HasBoundOrigin:   ownerEvokerID > 0,
		BoundOriginX:     int(math.Floor(x)),
		BoundOriginY:     int(math.Floor(y)),
		BoundOriginZ:     int(math.Floor(z)),
	}
	mgr.mu.Unlock()

	defSword := DefaultIllagerMainHandWeapon(MobTypeVex)
	if !defSword.IsEmpty() {
		ds := s.dispenserState()
		ds.mu.Lock()
		eq := ds.mobEquipment[id]
		eq[EquipmentSlotMainHand] = defSword
		ds.mobEquipment[id] = eq
		ds.mu.Unlock()
	}

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB, EncodeVexDataPacket(id, false))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlaySetEquipment,
			EncodeIllagerEquipmentPacket(id, defSword, false))
	}
	return id, nil
}

// GetVexState returns a snapshot of the VexBehaviorState for entityID.
func (s *Server) GetVexState(entityID int32) (VexBehaviorState, bool) {
	if s == nil {
		return VexBehaviorState{}, false
	}
	mgr := s.illagerManager()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	st, ok := mgr.vexes[entityID]
	if !ok || st == nil {
		return VexBehaviorState{}, false
	}
	return *st, true
}

// SetVexCharging updates a Vex's red glowing lunge state (`VexFlagCharging = 0x01`)
// and broadcasts `EncodeVexDataPacket`.
func (s *Server) SetVexCharging(entityID int32, charging bool) bool {
	if s == nil || s.entities == nil {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeVex {
		return false
	}
	mgr := s.illagerManager()
	mgr.mu.Lock()
	st := mgr.vexes[entityID]
	if st == nil {
		st = &VexBehaviorState{EntityID: entityID}
		mgr.vexes[entityID] = st
	}
	prev := st.Charging
	st.Charging = charging
	mgr.mu.Unlock()

	if prev != charging {
		dim := ent.EffectiveDimension()
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB, EncodeVexDataPacket(entityID, charging))
		if charging {
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
				EncodeSoundPacket(SoundVexCharge, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
		}
	}
	return true
}

// SpawnEvokerFangs spawns a `minecraft:evoker_fangs` entity at `(x, y, z)` in
// `dimension` with `warmupDelayTicks` before snapping shut and dealing `6.0 HP`
// damage.
func (s *Server) SpawnEvokerFangs(dimension string, x, y, z float64, warmupDelayTicks int, ownerID int32) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	if warmupDelayTicks < 0 {
		warmupDelayTicks = 0
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    ResolveEntityTypeID(EntityTypeEvokerFangs),
		TypeName:  EntityTypeEvokerFangs,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  true,
	})
	mgr := s.illagerManager()
	mgr.mu.Lock()
	mgr.fangs[id] = &EvokerFangsState{
		EntityID:           id,
		Dimension:          normDim,
		OwnerID:            ownerID,
		WarmupDelayTicks:   warmupDelayTicks,
		LifeTicksRemaining: EvokerFangsInitialLifeTicks2612,
	}
	mgr.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
	}
	return id, nil
}

// CastEvokerFangsSpell casts the Evoker's Fangs attack toward `(targetX, targetY, targetZ)`:
//   - If `distanceToSqr < 9.0` (`< 3.0` blocks), spawns 2 concentric rings
//     (5 inner fangs at radius 1.5 with warmup 0 + 8 outer fangs at radius 2.5 with warmup 3).
//   - Otherwise spawns a straight line of `16` fangs (`warmupDelayTicks = 0..15`) stretching
//     from the Evoker toward `(targetX, targetZ)` snapped to ground support via `createSpellEntity`.
func (s *Server) CastEvokerFangsSpell(evokerID int32, targetX, targetY, targetZ float64) (fangIDs []int32) {
	if s == nil || s.entities == nil {
		return nil
	}
	ent := s.entities.Get(evokerID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeEvoker {
		return nil
	}
	s.ensureIllagerOrRaiderState(evokerID, MobTypeEvoker, false)
	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()

	mgr := s.illagerManager()
	mgr.mu.Lock()
	if st := mgr.illagers[evokerID]; st != nil {
		st.ActiveSpell = IllagerSpellFangs
		st.SpellCastTicks = EvokerFangsSpellCastTicks2612
		st.FangsCooldown = EvokerFangsSpellIntervalTicks2612
	}
	mgr.mu.Unlock()

	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeSpellcasterDataPacket(evokerID, false, IllagerSpellFangs))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundEvokerPrepareAttack, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))

	return s.performEvokerFangsSpellEntities2612(evokerID, ent, targetX, targetY, targetZ)
}

// CastEvokerSummonVexSpell summons `3` (`EvokerSummonVexCount`) `minecraft:vex`
// entities around Evoker `evokerID` and broadcasts `IllagerSpellSummonVex`.
func (s *Server) CastEvokerSummonVexSpell(evokerID int32) (vexIDs []int32) {
	if s == nil || s.entities == nil {
		return nil
	}
	ent := s.entities.Get(evokerID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeEvoker {
		return nil
	}
	s.ensureIllagerOrRaiderState(evokerID, MobTypeEvoker, false)
	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()

	mgr := s.illagerManager()
	mgr.mu.Lock()
	if st := mgr.illagers[evokerID]; st != nil {
		st.ActiveSpell = IllagerSpellSummonVex
		st.SpellCastTicks = EvokerSummonVexSpellCastTicks2612
		st.SummonVexCooldown = EvokerSummonVexSpellIntervalTicks2612
	}
	mgr.mu.Unlock()

	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeSpellcasterDataPacket(evokerID, false, IllagerSpellSummonVex))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundEvokerPrepareSummon, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))

	return s.performEvokerSummonVexEntities2612(evokerID, ent, nil)
}

// TryEvokerWololoSheep searches within `EvokerWololoRange` (`16.0` horiz, `4.0` vert) of
// Evoker `evokerID` for an adult `minecraft:sheep` with Blue wool (`color == 11`) when
// `GameRules.MOB_GRIEFING` is enabled, and converts its wool color to Red (`color == 14`)!
func (s *Server) TryEvokerWololoSheep(evokerID int32) (convertedSheepID int32, converted bool) {
	if s == nil || s.entities == nil || !s.MobGriefing() {
		return 0, false
	}
	ent := s.entities.Get(evokerID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeEvoker {
		return 0, false
	}
	s.ensureIllagerOrRaiderState(evokerID, MobTypeEvoker, false)
	dim := ent.EffectiveDimension()
	sheepID, found := s.findEvokerWololoBlueSheep2612(dim, ent.X, ent.Y, ent.Z, nil)
	if !found {
		return 0, false
	}
	s.SetSheepWoolColor(sheepID, 14)
	mgr := s.illagerManager()
	mgr.mu.Lock()
	if st := mgr.illagers[evokerID]; st != nil {
		st.ActiveSpell = IllagerSpellWololo
		st.SpellCastTicks = EvokerWololoSpellCastTicks2612
		st.WololoCooldown = EvokerWololoSpellIntervalTicks2612
		st.WololoSheepID = sheepID
	}
	mgr.mu.Unlock()

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeSpellcasterDataPacket(evokerID, false, IllagerSpellWololo))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundEvokerPrepareWololo, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	return sheepID, true
}

// ============================================================================
// 4. ILLUSIONER (minecraft:illusioner, ID 68)
// ============================================================================

// SpawnIllusioner spawns a `minecraft:illusioner` (`32.0 HP`) at `(x, y, z)` in
// `dimension` equipped with a bow.
func (s *Server) SpawnIllusioner(dimension string, x, y, z float64) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	id := s.entities.Add(&world.Entity{
		TypeID:    ResolveEntityTypeID(MobTypeIllusioner),
		TypeName:  MobTypeIllusioner,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  true,
	})
	s.SetMobHealth(id, DefaultIllusionerMaxHealth)
	s.ensureIllagerOrRaiderState(id, MobTypeIllusioner, false)

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlaySetEquipment,
			EncodeIllagerEquipmentPacket(id, DefaultIllagerMainHandWeapon(MobTypeIllusioner), false))
	}
	return id, nil
}

// CastIllusionerBlindnessSpell casts the Illusioner's Blindness spell on
// `target`, applying `EffectBlindness` for `400` ticks (`20s`) and broadcasting
// `IllagerSpellBlindness`.
func (s *Server) CastIllusionerBlindnessSpell(illusionerID int32, target *PlayerSession) bool {
	if s == nil || s.entities == nil || target == nil || target.IsDead() {
		return false
	}
	ent := s.entities.Get(illusionerID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeIllusioner {
		return false
	}
	s.ensureIllagerOrRaiderState(illusionerID, MobTypeIllusioner, false)
	mgr := s.illagerManager()
	mgr.mu.Lock()
	if st := mgr.illagers[illusionerID]; st != nil {
		st.ActiveSpell = IllagerSpellBlindness
		st.BlindnessCastOnID = target.EntityID
	}
	mgr.mu.Unlock()

	s.ApplyPlayerEffect(target, NewStatusEffectInstance(EffectBlindness, IllusionerBlindnessDurationTicks, 0))
	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeSpellcasterDataPacket(illusionerID, false, IllagerSpellBlindness))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundIllusionerPrepareBlindness, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	return true
}

// CastIllusionerMirrorSpell casts the Illusioner's Mirror / Disappear spell,
// applying `EffectInvisibility` (`1200` ticks = 60s) to the Illusioner and
// generating 4 illusory clone offsets around it (`SoundIllusionerMirrorMove`).
func (s *Server) CastIllusionerMirrorSpell(illusionerID int32, rng *rand.Rand) bool {
	if s == nil || s.entities == nil {
		return false
	}
	ent := s.entities.Get(illusionerID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeIllusioner {
		return false
	}
	s.ensureIllagerOrRaiderState(illusionerID, MobTypeIllusioner, false)
	var offsets [IllusionerCloneCount][3]float64
	for i := 0; i < IllusionerCloneCount; i++ {
		angle := float64(i) * (2.0 * math.Pi / float64(IllusionerCloneCount))
		if rng != nil {
			angle += (rng.Float64() - 0.5) * 0.4
		}
		offsets[i] = [3]float64{
			math.Cos(angle) * 2.5,
			0,
			math.Sin(angle) * 2.5,
		}
	}

	mgr := s.illagerManager()
	mgr.mu.Lock()
	if st := mgr.illagers[illusionerID]; st != nil {
		st.ActiveSpell = IllagerSpellDisappear
		st.MirrorCloneOffsets = offsets
		st.HasMirrorClones = true
	}
	mgr.mu.Unlock()

	s.ApplyEntityEffectScaled(illusionerID, NewStatusEffectInstance(EffectInvisibility, IllusionerInvisibilityDurationTicks, 0), 1.0)
	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeSpellcasterDataPacket(illusionerID, false, IllagerSpellDisappear))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundIllusionerMirrorMove, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	return true
}

func (s *Server) tickEvokerFangs() {
	mgr := s.illagerManager()
	mgr.mu.RLock()
	if len(mgr.fangs) == 0 {
		mgr.mu.RUnlock()
		return
	}
	ids := make([]int32, 0, len(mgr.fangs))
	for id := range mgr.fangs {
		ids = append(ids, id)
	}
	mgr.mu.RUnlock()

	for _, id := range ids {
		ent := s.entities.Get(id)
		if ent == nil {
			mgr.mu.Lock()
			delete(mgr.fangs, id)
			mgr.mu.Unlock()
			continue
		}
		mgr.mu.Lock()
		st := mgr.fangs[id]
		if st == nil {
			mgr.mu.Unlock()
			continue
		}
		if st.LifeTicksRemaining == 0 && st.LifeTicks == 0 {
			st.LifeTicksRemaining = EvokerFangsInitialLifeTicks2612
		}
		// Exact `EvokerFangs.tick()` (`26.1.2.jar`):
		//   `--this.warmupDelayTicks`:
		//   if `warmupDelayTicks < 0`:
		//     send event 4 once, `--this.lifeTicks`:
		//     if `this.lifeTicks == 14` (`warmupDelayTicks == -8`) -> deal 6.0 magic damage!
		//     if `this.lifeTicks < 0` -> discard!
		st.WarmupDelayTicks--
		if st.WarmupDelayTicks >= 0 {
			mgr.mu.Unlock()
			continue
		}
		sendSpikeEvent := !st.SentSpikeEvent
		if sendSpikeEvent {
			st.SentSpikeEvent = true
		}
		st.LifeTicks++
		st.LifeTicksRemaining--
		dealDamageNow := st.LifeTicksRemaining == EvokerFangsDamageLifeTick2612 && !st.HasDealtDamage
		if dealDamageNow {
			st.HasDealtDamage = true
		}
		expired := st.LifeTicksRemaining < 0
		ownerID := st.OwnerID
		dim := st.Dimension
		mgr.mu.Unlock()

		cp := ent.ChunkPos()
		if sendSpikeEvent {
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayEntityEvent,
				EncodeEntityEventPacket(id, EntityEventEvokerFangsAttack))
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
				EncodeSoundPacket(SoundEvokerFangsAttack, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
		}
		if dealDamageNow {
			// `getBoundingBox().inflate(0.2, 0.0, 0.2)` around 0.5x0.8 EvokerFangs -> horiz half-extent 0.45 + target halfW (~0.75..1.15).
			for _, p := range s.onlinePlayersSnapshot() {
				if p == nil || p.IsDead() {
					continue
				}
				ps := p.Snapshot()
				if world.NormalizeDimension(ps.Dimension) != dim || ps.GameMode == GameModeCreative || ps.GameMode == GameModeSpectator {
					continue
				}
				if math.Abs(ps.X-ent.X) <= 0.75 && math.Abs(ps.Z-ent.Z) <= 0.75 &&
					ps.Y <= ent.Y+0.8 && ps.Y+1.8 >= ent.Y {
					s.DamagePlayerWithArmor(p, EvokerFangsDamage, "magic")
				}
			}
			allEnts := s.entities.AppendAll(nil)
			for i := range allEnts {
				other := &allEnts[i]
				if other.ID == id || other.ID == ownerID || other.EffectiveDimension() != dim || !IsAttackableLivingMobEntity2612(other) {
					continue
				}
				if s.IsEvokerAlliedToEntity2612(ownerID, other) {
					continue
				}
				if math.Abs(other.X-ent.X) <= 0.95 && math.Abs(other.Z-ent.Z) <= 0.95 &&
					other.Y <= ent.Y+0.8 && other.Y+1.8 >= ent.Y {
					dmg := EvokerFangsDamage
					if canonicalResourceName(other.TypeName) == MobTypeWitch {
						dmg = ComputeWitchDamageAfterMagicAbsorb2612(other.ID, ownerID, "indirect_magic", dmg)
					}
					if dmg > 0 {
						s.applyDamageToMob(other, dmg, nil, 0.1, false, false)
					}
				}
			}
		}

		if expired {
			mgr.mu.Lock()
			delete(mgr.fangs, id)
			mgr.mu.Unlock()
			s.entities.Remove(id)
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
				encodeRemoveEntitiesPacket(nil, []int32{id}))
		}
	}
}

func (s *Server) tickVexes() {
	mgr := s.illagerManager()
	mgr.mu.RLock()
	if len(mgr.vexes) == 0 {
		mgr.mu.RUnlock()
		return
	}
	ids := make([]int32, 0, len(mgr.vexes))
	for id := range mgr.vexes {
		ids = append(ids, id)
	}
	mgr.mu.RUnlock()

	peaceful := s.Difficulty() == DifficultyPeaceful
	for _, id := range ids {
		ent := s.entities.Get(id)
		if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeVex {
			mgr.mu.Lock()
			delete(mgr.vexes, id)
			mgr.mu.Unlock()
			continue
		}
		if peaceful {
			cp := ent.ChunkPos()
			s.entities.Remove(id)
			s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, protocol.PlayRemoveEntities,
				encodeRemoveEntitiesPacket(nil, []int32{id}))
			mgr.mu.Lock()
			delete(mgr.vexes, id)
			mgr.mu.Unlock()
			continue
		}

		mgr.mu.Lock()
		st := mgr.vexes[id]
		if st == nil {
			mgr.mu.Unlock()
			continue
		}
		st.LifeTicks++
		if st.AttackCooldown > 0 {
			st.AttackCooldown--
		}
		takeStarve := false
		if st.HasLimitedLife {
			if st.LimitedLifeTicks > 0 {
				st.LimitedLifeTicks--
				if st.LimitedLifeTicks <= 0 {
					st.LimitedLifeTicks = VexStarveDamageIntervalTicks2612
					takeStarve = true
				}
			}
			// Preserve legacy MaxLifeTicks test hook if LifeTicks was bumped directly.
			if !takeStarve && st.MaxLifeTicks > 0 && st.LifeTicks >= st.MaxLifeTicks && st.LifeTicks%VexStarveDamageIntervalTicks2612 == 0 {
				takeStarve = true
			}
		}
		canAttack := st.AttackCooldown <= 0
		mgr.mu.Unlock()

		// Vex limited-life starvation decay (`Vex.tick()`: `--limitedLifeTicks <= 0` -> `limitedLifeTicks = 20; hurt(starve, 1.0F)`).
		if takeStarve {
			if s.applyDamageToMob(ent, 1.0, nil, 0, false, false) {
				mgr.mu.Lock()
				delete(mgr.vexes, id)
				mgr.mu.Unlock()
				continue
			}
		}

		// Fly through blocks (NoClip) toward nearest survival player within 16 blocks.
		dim := ent.EffectiveDimension()
		var bestPlayer *PlayerSession
		bestDistSq := 16.0 * 16.0
		for _, p := range s.onlinePlayersSnapshot() {
			if p == nil || p.IsDead() {
				continue
			}
			ps := p.Snapshot()
			if world.NormalizeDimension(ps.Dimension) != dim || ps.GameMode == GameModeCreative || ps.GameMode == GameModeSpectator {
				continue
			}
			dx := ps.X - ent.X
			dy := ps.Y - ent.Y
			dz := ps.Z - ent.Z
			dSq := dx*dx + dy*dy + dz*dz
			if dSq <= bestDistSq {
				bestDistSq = dSq
				bestPlayer = p
			}
		}

		if bestPlayer != nil {
			s.SetVexCharging(id, true)
			ps := bestPlayer.Snapshot()
			dx := ps.X - ent.X
			dy := (ps.Y + 0.5) - ent.Y
			dz := ps.Z - ent.Z
			dist := math.Sqrt(dx*dx + dy*dy + dz*dz)
			if dist > 0.01 {
				stepX := (dx / dist) * VexFlySpeed
				stepY := (dy / dist) * VexFlySpeed
				stepZ := (dz / dist) * VexFlySpeed
				yaw := yawToward(dx, dz)
				s.entities.Update(id, func(e *world.Entity) {
					e.X += stepX
					e.Y += stepY
					e.Z += stepZ
					e.Yaw = yaw
					e.HeadYaw = yaw
				})
			}
			if dist <= 1.8 && canAttack {
				mgr.mu.Lock()
				if st := mgr.vexes[id]; st != nil {
					st.AttackCooldown = 20
				}
				mgr.mu.Unlock()
				s.AttackPlayerFromMob(id, MobTypeVex, ent.X, ent.Z, bestPlayer, VexAttackDamage)
			}
		} else {
			s.SetVexCharging(id, false)
		}
	}
}
